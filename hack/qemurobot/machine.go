// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/internal/fakehetzner"
)

// machine is a server that is a virtual machine. QEMU runs while it is on: it
// ends where the system restarts (-no-reboot), and is started again, so that
// every start is decided here, as the provider's network decides it.
type machine struct {
	c    config
	s    serverConfig
	logf func(format string, args ...any)

	mu sync.Mutex
	vm *vm // while it is on
	// rescue says that the last start was into the rescue system.
	rescue bool
	starts int

	armed bool
	// allowed are the keys that the next rescue system takes, and own its host
	// keys.
	allowed []string
	own     hostKeys
}

var (
	_ fakehetzner.Machine  = (*machine)(nil)
	_ fakehetzner.Buttoned = (*machine)(nil)
)

// state is what GET / says of a server.
type state struct {
	// System is off, rescue or disks.
	System string `json:"system"`
	Armed  bool   `json:"armed"`
	Starts int    `json:"starts"`
	// Disks are read from outside, whatever the system does.
	Disks []diskState `json:"disks"`
}

type diskState struct {
	File   string `json:"file"`
	Serial string `json:"serial"`
	// Table is the GUID of its partition table (GPT); empty without one.
	Table string `json:"table"`
}

func newMachine(c config, s serverConfig) (*machine, error) {
	m := &machine{c: c, s: s, logf: func(format string, args ...any) {
		log.Printf("server %d: "+format, append([]any{s.Number}, args...)...)
	}}
	for _, d := range s.Disks {
		if err := d.check(); err != nil {
			return nil, err
		}
	}
	if s.UEFI {
		b, err := os.ReadFile(c.Variables)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(m.file("variables"), b, 0o600); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func (m *machine) file(name string) string {
	return filepath.Join(m.c.Dir, name+"-"+strconv.Itoa(m.s.Number))
}

func (m *machine) state() state {
	m.mu.Lock()
	defer m.mu.Unlock()
	return state{System: m.system(), Armed: m.armed, Starts: m.starts, Disks: m.disks()}
}

func (m *machine) disks() []diskState {
	out := []diskState{}
	for _, d := range m.s.Disks {
		table, err := tableGUID(d.File)
		if err != nil {
			m.logf("disk %s: %v", d.Serial, err)
		}
		out = append(out, diskState{File: d.File, Serial: d.Serial, Table: table})
	}
	return out
}

// tableGUID reads the GUID of the partition table in a disk's file.
func tableGUID(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := make([]byte, 92) // the header of a GPT, in the second sector
	if _, err := f.ReadAt(h, 512); err != nil {
		return "", err
	}
	if string(h[:8]) != "EFI PART" {
		return "", nil
	}
	g := h[56:72]
	return fmt.Sprintf("%08x-%04x-%04x-%x-%x", binary.LittleEndian.Uint32(g), binary.LittleEndian.Uint16(g[4:]), binary.LittleEndian.Uint16(g[6:]), g[8:10], g[10:]), nil
}

func (m *machine) system() string {
	switch {
	case m.vm == nil:
		return "off"
	case m.rescue:
		return "rescue"
	}
	return "disks"
}

// System implements fakehetzner.Machine.
func (m *machine) System() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return map[string]string{"off": installtest.SystemOff, "rescue": installtest.SystemRescue, "disks": installtest.SystemRunning}[m.system()]
}

// Power implements fakehetzner.Machine.
func (m *machine) Power() provider.PowerState {
	if m.System() == installtest.SystemOff {
		return provider.PowerOff
	}
	return provider.PowerOn
}

// PowerOn implements fakehetzner.Machine.
func (m *machine) PowerOn() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.vm == nil {
		m.start()
	}
}

// PowerOff implements fakehetzner.Machine: the plug is pulled.
func (m *machine) PowerOff() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.vm != nil {
		m.logf("switched off")
		m.stop()
	}
}

// Reset implements fakehetzner.Machine.
func (m *machine) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.logf("reset")
	m.stop()
	m.start()
}

// PressButton implements fakehetzner.Buttoned: the system hears it, and decides.
func (m *machine) PressButton() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.vm == nil {
		return
	}
	m.logf("the power button is pressed")
	if _, err := m.vm.do("system_powerdown", nil); err != nil {
		m.logf("the power button: %v", err)
	}
}

// Arm implements fakehetzner.Machine.
func (m *machine) Arm(keys []string) ([]ssh.PublicKey, error) {
	own, err := newHostKeys()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.armed, m.allowed, m.own = true, keys, own
	return own.public, nil
}

// Disarm implements fakehetzner.Machine.
func (m *machine) Disarm() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.armed = false
}

// Armed implements fakehetzner.Machine.
func (m *machine) Armed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.armed
}

// HostKeys implements fakehetzner.Machine: those of the rescue system that was
// armed last. Nobody here knows those of another system.
func (m *machine) HostKeys(system string) []ssh.PublicKey {
	m.mu.Lock()
	defer m.mu.Unlock()
	if system != installtest.SystemRescue {
		return nil
	}
	return m.own.public
}

func (m *machine) addDisk(d diskConfig) error {
	if err := d.check(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.s.Disks = append(m.s.Disks, d)
	return nil
}

func (m *machine) takeDisk(serial string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := slices.IndexFunc(m.s.Disks, func(d diskConfig) bool { return d.Serial == serial })
	if i < 0 {
		return fmt.Errorf("there is no disk %s", serial)
	}
	m.s.Disks = slices.Delete(m.s.Disks, i, i+1)
	return nil
}

// screen is a picture of what stands on the screen.
func (m *machine) screen() ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.vm == nil {
		return nil, errors.New("the server is off")
	}
	file := m.file("screen")
	defer os.Remove(file)
	if _, err := m.vm.do("screendump", map[string]any{"filename": file, "format": "png"}); err != nil {
		return nil, err
	}
	return os.ReadFile(file)
}

// stop ends QEMU, as if the plug were pulled. What the system had written is in
// the files of the disks.
func (m *machine) stop() {
	if v := m.vm; v != nil {
		m.vm = nil
		_ = v.cmd.Process.Kill()
		<-v.ended
	}
}

// start starts QEMU. An armed rescue system is for one start.
func (m *machine) start() {
	m.rescue, m.armed = m.armed, false
	m.starts++
	var tables []string
	for _, d := range m.disks() {
		if d.Table != "" {
			tables = append(tables, d.Serial+" "+d.Table)
		}
	}
	args, err := m.args()
	if err == nil {
		m.vm, err = startVM(m.c.QEMU, args, m.file("qemu")+".log")
	}
	if err != nil {
		m.logf("start %d failed: %v", m.starts, err)
		return
	}
	m.logf("start %d: %s; partition tables: %s", m.starts, map[bool]string{true: "the rescue system", false: "its disks"}[m.rescue], cmp.Or(strings.Join(tables, ", "), "none"))
	go m.wait(m.vm)
}

// wait takes note of the end of a run, and starts the server again where its
// system restarted.
func (m *machine) wait(v *vm) {
	<-v.ended
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.vm != v {
		return // (somebody switched it off or reset it)
	}
	m.vm = nil
	switch v.reason {
	case "guest-reset":
		m.logf("its system restarts")
		m.start()
	case "guest-shutdown":
		m.logf("its system switched it off")
	default:
		m.logf("QEMU ended by itself: %s (see %s.log)", v.reason, m.file("qemu"))
	}
}

func (d diskConfig) check() error {
	// (No NVMe: with UEFI, QEMU 10.2 now and then did not start from such a disk,
	// or only after a minute, although all was on it.)
	if d.Bus != "virtio" && d.Bus != "sata" {
		return fmt.Errorf("disk %s: the bus is virtio or sata, not %q", d.Serial, d.Bus)
	}
	if d.Discard != "" && d.Discard != "none" && d.Discard != "lies" {
		return fmt.Errorf("disk %s: discard is none, lies or empty, not %q", d.Serial, d.Discard)
	}
	_, err := os.Stat(d.File)
	return err
}

// args is the command line for QEMU.
func (m *machine) args() ([]string, error) {
	n := strconv.Itoa(m.s.Number)
	args := []string{
		"-name", "server-" + n, "-uuid", fmt.Sprintf("00000000-0000-4000-8000-%012d", m.s.Number),
		"-M", "q35", "-accel", "kvm", "-cpu", "host", "-m", strconv.Itoa(m.s.MemoryMB), "-smp", strconv.Itoa(m.s.CPUs),
		"-display", "none", "-vga", "std", "-no-reboot", "-qmp", "stdio", "-device", "virtio-rng-pci",
		"-chardev", "file,id=console,append=on,path=" + m.file("console") + ".log", "-serial", "chardev:console",
		"-netdev", "tap,id=cable,script=no,downscript=no,ifname=" + m.s.Tap, "-device", "virtio-net-pci,netdev=cable,romfile=,mac=" + m.s.MAC,
	}
	if m.s.UEFI {
		args = append(args, "-drive", "if=pflash,format=raw,readonly=on,file="+m.c.Firmware, "-drive", "if=pflash,format=raw,file="+m.file("variables"))
	}
	for i, d := range m.s.Disks {
		id := "disk" + strconv.Itoa(i)
		// What the system discards takes no room in the file, and neither do
		// zeros that it writes, as a disk without discard is written over from
		// end to end.
		kept := "discard=unmap,detect-zeroes=unmap"
		if d.Discard == "lies" {
			// (QEMU takes a discard and does nothing)
			kept = "discard=ignore,detect-zeroes=on"
		}
		drive := "if=none,format=raw,cache=unsafe," + kept + ",id=" + id + ",file=" + d.File
		device := ",drive=" + id + ",serial=" + d.Serial + ",bootindex=" + strconv.Itoa(i+1)
		switch {
		case d.Bus == "sata" && d.Discard == "none":
			device = "ide-hd" + device + ",rotation_rate=7200,discard_granularity=0"
		case d.Bus == "sata":
			device = "ide-hd" + device + ",rotation_rate=1"
		case d.Discard == "none":
			device = "virtio-blk-pci" + device + ",discard=off,write-zeroes=off"
		default:
			device = "virtio-blk-pci" + device
		}
		args = append(args, "-drive", drive, "-device", device)
	}
	if !m.rescue {
		return args, nil
	}
	initrd, err := m.rescueInitrd()
	if err != nil {
		return nil, err
	}
	return append(args, "-kernel", m.c.Rescue.Kernel, "-initrd", initrd, "-append", m.c.Rescue.Append), nil
}

// vm is a QEMU that runs.
type vm struct {
	cmd *exec.Cmd
	in  io.Writer
	// answers are those to the commands, one each.
	answers chan qmp
	// ended is closed once QEMU is gone; reason is why, in its words.
	ended  chan struct{}
	reason string
}

// qmp is a message of QEMU's protocol for machines.
type qmp struct {
	Return json.RawMessage `json:"return"`
	Error  *struct {
		Desc string `json:"desc"`
	} `json:"error"`
	Event string `json:"event"`
	Data  struct {
		Reason string `json:"reason"`
	} `json:"data"`
}

func startVM(program string, args []string, logFile string) (*vm, error) {
	out, err := os.OpenFile(logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	defer out.Close() // (QEMU has its own)
	cmd := exec.Command(program, args...)
	cmd.Stderr = out
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	from, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	v := &vm{cmd: cmd, in: in, answers: make(chan qmp, 1), ended: make(chan struct{}), reason: "no reason given"}
	go func() {
		defer close(v.ended)
		lines := bufio.NewScanner(from)
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			var q qmp
			if json.Unmarshal(lines.Bytes(), &q) != nil {
				continue
			}
			switch {
			case q.Event == "SHUTDOWN":
				v.reason = q.Data.Reason
			case q.Return != nil || q.Error != nil:
				select {
				case v.answers <- q:
				default: // (nobody waits any more)
				}
			}
		}
		_ = cmd.Wait()
	}()
	if _, err := v.do("qmp_capabilities", nil); err != nil {
		_ = cmd.Process.Kill()
		<-v.ended
		return nil, fmt.Errorf("QEMU did not start: %w (see %s)", err, logFile)
	}
	return v, nil
}

// do has QEMU do something; the machine's lock keeps commands apart.
func (v *vm) do(command string, arguments map[string]any) (json.RawMessage, error) {
	q := map[string]any{"execute": command}
	if arguments != nil {
		q["arguments"] = arguments
	}
	b, err := json.Marshal(q)
	if err != nil {
		return nil, err
	}
	if _, err := v.in.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	select {
	case a := <-v.answers:
		if a.Error != nil {
			return nil, errors.New(a.Error.Desc)
		}
		return a.Return, nil
	case <-v.ended:
		return nil, errors.New("QEMU ended")
	case <-time.After(20 * time.Second):
		return nil, errors.New("QEMU does not answer")
	}
}
