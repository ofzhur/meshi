// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

const number = 2345678

// TestMain plays QEMU as well: the tests have qemurobot start themselves.
func TestMain(m *testing.M) {
	if slices.Contains(os.Args, "-qmp") {
		playQEMU()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// playQEMU speaks as much of QEMU's protocol as qemurobot asks for. The system
// shuts down when the button is pressed, and restarts at "test-restart".
func playQEMU() {
	fmt.Println(`{"QMP": {"version": {}, "capabilities": []}}`)
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var q struct {
			Execute   string
			Arguments struct{ Filename string }
		}
		if json.Unmarshal(in.Bytes(), &q) != nil {
			os.Exit(1)
		}
		end := ""
		switch q.Execute {
		case "qmp_capabilities":
		case "screendump":
			if os.WriteFile(q.Arguments.Filename, []byte("a picture"), 0o600) != nil {
				os.Exit(1)
			}
		case "system_powerdown":
			end = "guest-shutdown"
		case "test-restart":
			end = "guest-reset"
		default:
			fmt.Println(`{"error": {"class": "CommandNotFound", "desc": "no such command"}}`)
			continue
		}
		fmt.Println(`{"return": {}}`)
		if end != "" {
			fmt.Printf(`{"event": "SHUTDOWN", "data": {"guest": true, "reason": %q}}`+"\n", end)
			return
		}
	}
}

// datacenter is a qemurobot with one server, which is off.
type datacenter struct {
	*testing.T
	dir          string
	m            *machine
	robot, hands *httptest.Server
}

func newDatacenter(t *testing.T) *datacenter {
	t.Helper()
	d := &datacenter{T: t, dir: t.TempDir()}
	for name, content := range map[string]string{"initrd": "the system", "variables": "", "disk": ""} {
		if err := os.WriteFile(filepath.Join(d.dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Truncate(filepath.Join(d.dir, "disk"), 1<<20); err != nil {
		t.Fatal(err)
	}
	c := config{
		Login: "#ws+AbCdEfGh", Password: "pw", Dir: d.dir, QEMU: os.Args[0], Firmware: "code.fd", Variables: filepath.Join(d.dir, "variables"),
		Rescue:  rescueConfig{Kernel: "vmlinuz", Initrd: filepath.Join(d.dir, "initrd"), Append: "console=ttyS0"},
		Network: networkConfig{Gateway: netip.MustParseAddr("192.0.2.1"), Bits: 24, DNS: []netip.Addr{netip.MustParseAddr("198.51.100.53")}},
		Servers: []serverConfig{{
			Number: number, Name: "web", Product: "EX44", DC: "FSN1-DC14", IPv4: netip.MustParseAddr("192.0.2.11"), MAC: "00:00:5e:00:53:11", Tap: "tap0", UEFI: true, MemoryMB: 512, CPUs: 1,
			Disks: []diskConfig{{File: filepath.Join(d.dir, "disk"), Serial: "A", Bus: "virtio"}},
		}},
	}
	robot, machines, err := fleet(c)
	if err != nil {
		t.Fatal(err)
	}
	d.m, d.robot, d.hands = machines[number], httptest.NewServer(logged(robot)), httptest.NewServer(hands(machines))
	t.Cleanup(func() {
		d.robot.Close()
		d.hands.Close()
		d.m.PowerOff()
	})
	return d
}

// post asks Robot for something, as the account.
func (d *datacenter) post(path string, form url.Values) map[string]any {
	d.Helper()
	r, _ := http.NewRequest(http.MethodPost, d.robot.URL+path, strings.NewReader(form.Encode()))
	r.SetBasicAuth("#ws+AbCdEfGh", "pw")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return d.do(r, http.StatusOK, http.StatusCreated)
}

func (d *datacenter) reset(typ string) {
	d.Helper()
	d.post("/reset/"+strconv.Itoa(number), url.Values{"type": {typ}})
}

func (d *datacenter) do(r *http.Request, want ...int) map[string]any {
	d.Helper()
	a, err := http.DefaultClient.Do(r)
	if err != nil {
		d.Fatal(err)
	}
	defer a.Body.Close()
	b, err := io.ReadAll(a.Body)
	if err != nil || !slices.Contains(want, a.StatusCode) {
		d.Fatalf("%s %s: %s, %v: %s", r.Method, r.URL.Path, a.Status, err, b)
	}
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

func (d *datacenter) hand(method, path, body string, want int) map[string]any {
	d.Helper()
	r, _ := http.NewRequest(method, d.hands.URL+path, strings.NewReader(body))
	return d.do(r, want)
}

// runs waits until the server runs a system (off, rescue, disks) and has been
// started so many times.
func (d *datacenter) runs(system string, starts int) {
	d.Helper()
	var got state
	for range 500 {
		if got = d.m.state(); got.System == system && got.Starts == starts {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	d.Fatalf("it runs %s at its start %d, not %s at %d", got.System, got.Starts, system, starts)
}

// TestPower: what Robot's API, a person and the system itself do to the machine.
func TestPower(t *testing.T) {
	d := newDatacenter(t)
	d.runs("off", 0)
	d.reset("hw")
	d.runs("off", 0) // (a reset starts nothing)
	d.reset("power")
	d.runs("disks", 1)
	d.reset("hw")
	d.runs("disks", 2)
	d.reset("power") // (its system shuts down)
	d.runs("off", 2)

	key := newKey(t)
	d.post("/key", url.Values{"name": {"meshi"}, "data": {key}})
	pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	arm := func() []string {
		t.Helper()
		answer := d.post("/boot/"+strconv.Itoa(number)+"/rescue", url.Values{"os": {"linux"}, "authorized_key[]": {ssh.FingerprintLegacyMD5(pk)}})
		var out []string
		for _, k := range answer["rescue"].(map[string]any)["host_key"].([]any) {
			out = append(out, k.(map[string]any)["key"].(map[string]any)["fingerprint"].(string))
		}
		return out
	}
	first := arm()
	disarm, _ := http.NewRequest(http.MethodDelete, d.robot.URL+"/boot/"+strconv.Itoa(number)+"/rescue", nil)
	disarm.SetBasicAuth("#ws+AbCdEfGh", "pw")
	d.do(disarm, http.StatusOK)
	d.reset("power")
	d.runs("disks", 3)
	d.reset("power_long")
	shown := arm()
	if len(shown) != 2 || slices.Contains(first, shown[0]) {
		t.Errorf("the host keys of two rescue systems: %v, %v", first, shown)
	}
	d.reset("power")
	d.runs("rescue", 4)
	initrd, err := os.ReadFile(d.m.file("initrd"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(initrd, []byte("the system")) {
		t.Error("the system is not behind what the server alone has")
	}
	files := unpack(t, initrd)
	if got := strings.TrimSpace(files["root/.ssh/authorized_keys"]); got != strings.TrimSpace(key) {
		t.Errorf("the rescue system lets in %q", got)
	}
	for _, name := range []string{"ed25519", "ecdsa"} {
		private, err := ssh.ParsePrivateKey([]byte(files["etc/ssh/ssh_host_"+name+"_key"]))
		if err != nil {
			t.Fatal(name, err)
		}
		if !slices.Contains(shown, ssh.FingerprintLegacyMD5(private.PublicKey())) {
			t.Errorf("Robot does not report the key %s", name)
		}
	}
	for name, want := range map[string]string{
		"etc/systemd/network/10-provider.network": "[Match]\nMACAddress=00:00:5e:00:53:11\n\n[Network]\nAddress=192.0.2.11/24\nGateway=192.0.2.1\n",
		"etc/resolv.conf":                         "nameserver 198.51.100.53\n",
	} {
		if files[name] != want {
			t.Errorf("%s: %q", name, files[name])
		}
	}

	// The rescue system was for one start.
	d.m.mu.Lock()
	_, err = d.m.vm.do("test-restart", nil)
	d.m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	d.runs("disks", 5)
	d.reset("power_long")
	d.runs("off", 5)
	d.hand(http.MethodPost, "/2345678/on", "", http.StatusOK)
	d.runs("disks", 6)
	d.hand(http.MethodPost, "/2345678/off", "", http.StatusOK)
	d.runs("off", 6)
	d.hand(http.MethodPost, "/2345679/on", "", http.StatusNotFound)
}

func newKey(t *testing.T) string {
	t.Helper()
	k, err := newHostKeys()
	if err != nil {
		t.Fatal(err)
	}
	return string(ssh.MarshalAuthorizedKey(k.public[0]))
}

// unpack reads the first archive of an initrd.
func unpack(t *testing.T, b []byte) map[string]string {
	t.Helper()
	out := map[string]string{}
	field := func(at, i int) int {
		n, err := strconv.ParseInt(string(b[at+6+8*i:at+14+8*i]), 16, 64)
		if err != nil {
			t.Fatal(err)
		}
		return int(n)
	}
	up := func(n int) int { return (n + 3) / 4 * 4 }
	for at := 0; ; {
		if string(b[at:at+6]) != "070701" {
			t.Fatalf("no entry at %d", at)
		}
		name := string(b[at+110 : at+110+field(at, 11)-1])
		if name == "TRAILER!!!" {
			return out
		}
		content := up(at + 110 + field(at, 11))
		out[name] = string(b[content : content+field(at, 6)])
		if i := strings.LastIndex(name, "/"); i > 0 {
			if _, ok := out[name[:i]]; !ok {
				t.Errorf("%s comes before its directory", name)
			}
		}
		at = up(content + field(at, 6))
	}
}

// TestDisks: a disk comes and goes with a person, and the GUID of its partition
// table is read from outside.
func TestDisks(t *testing.T) {
	d := newDatacenter(t)
	file := filepath.Join(d.dir, "late")
	b := make([]byte, 4096)
	copy(b[512:], "EFI PART")
	copy(b[512+56:], []byte{0x33, 0x22, 0x11, 0x00, 0x55, 0x44, 0x77, 0x66, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff})
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	d.hand(http.MethodPost, "/2345678/disks", `{"file": "`+file+`", "serial": "B", "bus": "sata", "discard": "none"}`, http.StatusOK)
	d.hand(http.MethodPost, "/2345678/disks", `{"file": "`+file+`", "serial": "D", "bus": "virtio", "discard": "lies"}`, http.StatusOK)
	d.hand(http.MethodPost, "/2345678/disks", `{"file": "`+file+`", "serial": "C", "bus": "virtio", "discard": "perhaps"}`, http.StatusInternalServerError)
	d.hand(http.MethodPost, "/2345678/disks", `{"file": "`+file+`", "serial": "C", "bus": "floppy"}`, http.StatusInternalServerError)
	d.hand(http.MethodPost, "/2345678/disks", `{"file": "`+file+`x", "serial": "C", "bus": "sata"}`, http.StatusInternalServerError)
	if got := d.m.state().Disks; len(got) != 3 || got[0].Table != "" || got[1].Table != "00112233-4455-6677-8899-aabbccddeeff" {
		t.Errorf("the disks: %+v", got)
	}
	args, err := d.m.args()
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(args, " ")
	for _, want := range []string{
		"discard=unmap,detect-zeroes=unmap,id=disk0,", "virtio-blk-pci,drive=disk0,serial=A,bootindex=1 ",
		"discard=unmap,detect-zeroes=unmap,id=disk1,", "ide-hd,drive=disk1,serial=B,bootindex=2,rotation_rate=7200,discard_granularity=0 ",
		"discard=ignore,detect-zeroes=on,id=disk2,", "virtio-blk-pci,drive=disk2,serial=D,bootindex=3",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("QEMU does not get %s: %s", want, line)
		}
	}
	if strings.Contains(line, "-kernel") {
		t.Errorf("QEMU gets a kernel: %s", line)
	}
	d.hand(http.MethodDelete, "/2345678/disks/B", "", http.StatusOK)
	d.hand(http.MethodDelete, "/2345678/disks/B", "", http.StatusInternalServerError)
	d.hand(http.MethodDelete, "/2345678/disks/D", "", http.StatusOK)
	if got := d.m.state().Disks; len(got) != 1 {
		t.Errorf("the disks: %+v", got)
	}
}

// TestScreen: a picture while the server is on.
func TestScreen(t *testing.T) {
	d := newDatacenter(t)
	d.hand(http.MethodGet, "/2345678/screen", "", http.StatusInternalServerError)
	d.m.PowerOn()
	d.hand(http.MethodGet, "/2345678/screen", "", http.StatusOK)
}
