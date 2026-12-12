// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// markerPrefix starts the line before each section of the script's
// output: "==== meshi-inspect: uname ====".
const markerPrefix = "==== meshi-inspect: "

// Sections splits the script's output into its sections, by name. Text
// before the first marker (a login banner) is ignored.
func Sections(out string) map[string]string {
	sections := map[string]string{}
	var name string
	var body strings.Builder
	inSection := false
	flush := func() {
		if inSection {
			sections[name] = body.String()
		}
		body.Reset()
	}
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
	for sc.Scan() {
		line := sc.Text()
		if t := strings.TrimSpace(line); strings.HasPrefix(t, markerPrefix) && strings.HasSuffix(t, " ====") {
			flush()
			name = strings.TrimSuffix(strings.TrimPrefix(t, markerPrefix), " ====")
			inSection = true
			continue
		}
		if inSection {
			body.WriteString(line)
			body.WriteByte('\n')
		}
	}
	flush()
	return sections
}

// Parse reads the hardware from the script's output. Source is ssh;
// CollectedAt is left to the caller.
func Parse(out string) (*v1alpha1.HostHardware, error) {
	s := Sections(out)
	if _, ok := s["end"]; !ok {
		return nil, errors.New("the inspection's output is incomplete (no end marker)")
	}
	hw := &v1alpha1.HostHardware{Source: v1alpha1.HardwareSourceSSH, Arch: ParseArch(s["uname"])}
	if hw.Arch == "" {
		return nil, errors.New("the inspection's output has no machine architecture (uname -m)")
	}

	cpu, ok := ParseLscpu(s["lscpu"])
	if !ok {
		cpu = ParseCPUInfo(s["cpuinfo"])
	} else if cpu.Model == "" {
		cpu.Model = ParseCPUInfo(s["cpuinfo"]).Model
	}
	if cpu.Threads == 0 {
		if n, err := strconv.Atoi(strings.TrimSpace(s["nproc"])); err == nil && n > 0 {
			cpu.Threads = int32(n)
		}
	}
	if cpu.Cores == 0 {
		cpu.Cores = cpu.Threads
	}
	hw.CPU = cpu

	memory := ParseLsmem(s["lsmem"])
	if memory == 0 {
		memory = ParseMemInfo(s["meminfo"])
	}
	if memory > 0 {
		hw.Memory = resource.NewQuantity(memory, resource.BinarySI)
	}

	disks, err := ParseLsblk(s["lsblk"])
	if err != nil {
		return nil, err
	}
	hw.Disks = disks
	hw.NICs = ParseNICs(s["net"])
	return hw, nil
}

// ParseArch maps uname -m to Go's architecture names: x86_64 is amd64,
// aarch64 arm64.
func ParseArch(uname string) string {
	m := strings.TrimSpace(uname)
	switch m {
	case "x86_64", "amd64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	case "i386", "i486", "i586", "i686":
		return "386"
	case "armv7l", "armv6l":
		return "arm"
	}
	return m
}

// trademarks are left out of CPU models.
var trademarks = strings.NewReplacer("(R)", "", "(r)", "", "(TM)", "", "(tm)", "", "®", "", "™", "")

func cleanModel(s string) string {
	return strings.Join(strings.Fields(trademarks.Replace(s)), " ")
}

// lscpuField is an entry of lscpu -J; util-linux 2.38 and later nest
// entries under their section's.
type lscpuField struct {
	Field    string       `json:"field"`
	Data     *string      `json:"data"`
	Children []lscpuField `json:"children"`
}

func flattenLscpu(list []lscpuField, out map[string]string) {
	for _, f := range list {
		key := strings.TrimSuffix(strings.TrimSpace(f.Field), ":")
		if _, seen := out[key]; !seen && f.Data != nil {
			out[key] = strings.TrimSpace(*f.Data)
		}
		flattenLscpu(f.Children, out)
	}
}

// LscpuFields reads lscpu -J into its fields by name, without the colon
// ("Model name", "Core(s) per socket"); false when the section is not
// lscpu's JSON.
func LscpuFields(section string) (map[string]string, bool) {
	var doc struct {
		Lscpu []lscpuField `json:"lscpu"`
	}
	if strings.TrimSpace(section) == "" || json.Unmarshal([]byte(section), &doc) != nil || len(doc.Lscpu) == 0 {
		return nil, false
	}
	fields := map[string]string{}
	flattenLscpu(doc.Lscpu, fields)
	return fields, true
}

func atoi(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// ParseLscpu reads the processor from lscpu -J: the model (on ARM the
// firmware's name of it, "Ampere Altra Processor Q80-30", where lscpu
// has one: its own is the core's design, "Neoverse-N1"), the physical
// cores (per socket or cluster, times the sockets or clusters) and the
// threads (CPU(s)). False when the section is not lscpu's JSON.
func ParseLscpu(section string) (v1alpha1.HostCPU, bool) {
	f, ok := LscpuFields(section)
	if !ok {
		return v1alpha1.HostCPU{}, false
	}
	model := f["Model name"]
	if bios := f["BIOS Model name"]; bios != "" && !strings.EqualFold(bios, "Not Specified") &&
		(model == "" || model == "-" || f["Vendor ID"] == "ARM") {
		model = bios
	}
	if model == "-" {
		model = ""
	}
	cpu := v1alpha1.HostCPU{Model: cleanModel(model), Threads: int32(atoi(f["CPU(s)"]))}
	perSocket, sockets := atoi(f["Core(s) per socket"]), atoi(f["Socket(s)"])
	if perSocket == 0 {
		perSocket, sockets = atoi(f["Core(s) per cluster"]), atoi(f["Cluster(s)"])
	}
	if sockets == 0 {
		sockets = 1
	}
	cpu.Cores = int32(perSocket * sockets)
	if cpu.Cores == 0 && cpu.Threads > 0 {
		if tpc := atoi(f["Thread(s) per core"]); tpc > 0 {
			cpu.Cores = cpu.Threads / int32(tpc)
		}
	}
	return cpu, true
}

// armParts names ARM processors by implementer and part, for a
// /proc/cpuinfo without a model name.
var armParts = map[string]string{
	"0x41/0xd03": "ARM Cortex-A53", "0x41/0xd07": "ARM Cortex-A57", "0x41/0xd08": "ARM Cortex-A72",
	"0x41/0xd0b": "ARM Cortex-A76", "0x41/0xd0c": "ARM Neoverse-N1", "0x41/0xd40": "ARM Neoverse-V1",
	"0x41/0xd49": "ARM Neoverse-N2", "0x41/0xd4f": "ARM Neoverse-V2", "0xc0/0xac3": "Ampere AmpereOne",
}

// ParseCPUInfo reads the processor from /proc/cpuinfo: the model name
// (on ARM the design its implementer and part name), the threads (one
// per processor entry) and the physical cores (distinct physical and
// core IDs; the threads where the kernel gives none).
func ParseCPUInfo(section string) v1alpha1.HostCPU {
	var cpu v1alpha1.HostCPU
	cores := map[string]bool{}
	var physical, implementer, part string
	sc := bufio.NewScanner(strings.NewReader(section))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		key, value, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		switch key {
		case "processor":
			cpu.Threads++
			physical = "0"
		case "model name", "Model Name", "cpu model":
			if cpu.Model == "" {
				cpu.Model = cleanModel(value)
			}
		case "physical id":
			physical = value
		case "core id":
			cores[physical+"/"+value] = true
		case "CPU implementer":
			implementer = value
		case "CPU part":
			part = value
		}
	}
	if cpu.Model == "" && implementer != "" {
		cpu.Model = armParts[implementer+"/"+part]
	}
	cpu.Cores = int32(len(cores))
	if cpu.Cores == 0 {
		cpu.Cores = cpu.Threads
	}
	return cpu
}

// ParseMemInfo reads MemTotal of /proc/meminfo, in bytes: the RAM the
// kernel manages, a little less than what is installed.
func ParseMemInfo(section string) int64 {
	for _, line := range strings.Split(section, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(key) != "MemTotal" {
			continue
		}
		f := strings.Fields(value)
		if len(f) == 0 {
			return 0
		}
		n, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil || n <= 0 {
			return 0
		}
		if len(f) > 1 && strings.EqualFold(f[1], "kB") {
			n *= 1024
		}
		return n
	}
	return 0
}

// ParseLsmem reads the online memory of lsmem -b --summary=only, in
// bytes: the RAM installed, as memory blocks.
func ParseLsmem(section string) int64 {
	for _, line := range strings.Split(section, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(key) != "Total online memory" {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil || n <= 0 {
			return 0
		}
		return n
	}
	return 0
}

// flexString is a JSON string that may be null or a number: lsblk
// writes every value as a string before util-linux 2.33 and typed
// values since.
type flexString string

func (s *flexString) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch {
	case bytes.Equal(b, []byte("null")):
		*s = ""
	case len(b) > 0 && b[0] == '"':
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*s = flexString(v)
	default:
		*s = flexString(b)
	}
	return nil
}

type lsblkDevice struct {
	Name   flexString `json:"name"`
	Size   flexString `json:"size"`
	Rota   flexString `json:"rota"`
	Type   flexString `json:"type"`
	Tran   flexString `json:"tran"`
	Model  flexString `json:"model"`
	Serial flexString `json:"serial"`
}

// pseudoDisks are kernel names of block devices that are no disks.
var pseudoDisks = []string{"loop", "ram", "zram", "nbd", "sr", "fd", "md", "dm-"}

// ParseLsblk reads the disks of lsblk -J -b -d -o
// NAME,SIZE,ROTA,TYPE,TRAN,MODEL,SERIAL: the devices of type disk, but
// not loop, RAM, zram or network block devices, nor empty ones. A disk is
// nvme (transport nvme or an nvme name), else ssd (not rotational) or
// hdd. The section empty is no disks; malformed JSON an error.
func ParseLsblk(section string) ([]v1alpha1.HostDisk, error) {
	if strings.TrimSpace(section) == "" {
		return nil, nil
	}
	var doc struct {
		BlockDevices []lsblkDevice `json:"blockdevices"`
	}
	if err := json.Unmarshal([]byte(section), &doc); err != nil {
		return nil, fmt.Errorf("reading lsblk's output: %w", err)
	}
	var disks []v1alpha1.HostDisk
	for _, d := range doc.BlockDevices {
		name := string(d.Name)
		if string(d.Type) != "disk" || hasAnyPrefix(name, pseudoDisks) {
			continue
		}
		size, err := strconv.ParseInt(strings.TrimSpace(string(d.Size)), 10, 64)
		if err != nil || size <= 0 {
			continue
		}
		disk := v1alpha1.HostDisk{
			Name:   name,
			Size:   *resource.NewQuantity(size, resource.DecimalSI),
			Model:  strings.TrimSpace(string(d.Model)),
			Serial: strings.TrimSpace(string(d.Serial)),
		}
		switch rota := strings.TrimSpace(string(d.Rota)); {
		case string(d.Tran) == "nvme" || strings.HasPrefix(name, "nvme"):
			disk.Type = "nvme"
		case rota == "false" || rota == "0":
			disk.Type = "ssd"
		case rota == "true" || rota == "1":
			disk.Type = "hdd"
		}
		disks = append(disks, disk)
	}
	sort.SliceStable(disks, func(i, j int) bool { return disks[i].Name < disks[j].Name })
	return disks, nil
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// ParseNICs reads the network interfaces of the net section, a line per
// physical interface: its name, MAC address and speed in Mbps (empty or
// -1 when the link is down).
func ParseNICs(section string) []v1alpha1.HostNIC {
	var nics []v1alpha1.HostNIC
	for _, line := range strings.Split(section, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		nic := v1alpha1.HostNIC{Name: f[0]}
		if len(f) > 1 {
			nic.MAC = strings.ToLower(f[1])
		}
		if len(f) > 2 {
			if n, err := strconv.Atoi(f[2]); err == nil && n > 0 {
				nic.SpeedMbps = int32(n)
			}
		}
		nics = append(nics, nic)
	}
	sort.SliceStable(nics, func(i, j int) bool { return nics[i].Name < nics[j].Name })
	return nics
}
