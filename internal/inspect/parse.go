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
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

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

// Where Readings.MemoryFrom says the memory comes from.
const (
	// MemoryFromLsmem: lsmem's online memory, the RAM installed.
	MemoryFromLsmem = "lsmem"
	// MemoryFromMeminfo: MemTotal of /proc/meminfo, a little less than
	// the RAM installed (the kernel's own share is left out).
	MemoryFromMeminfo = "meminfo"
)

// Readings say what an inspection's facts were read from, for checks
// whose answer depends on it.
type Readings struct {
	// Root: the login user is root (id -u is 0), so the DMI serials and
	// UUID and the acquisition mode's checks could be read.
	Root bool
	// MemoryFrom is where Hardware.Memory comes from: MemoryFromLsmem,
	// MemoryFromMeminfo or "" (neither answered).
	MemoryFrom string
	// DisksRead: an lsblk -J section was parsed, so Hardware.Disks are
	// the server's disks (none when it has none); false where lsblk is
	// missing or has no -J (util-linux before 2.27).
	DisksRead bool
	// InMemory: the system that answered runs from memory, as a rescue
	// system does, so its host key lasts until the server's next restart
	// and is not the one of the server's own system. InMemoryUnknown: the
	// system could not tell (rootSection).
	InMemory, InMemoryUnknown bool
}

// Parse reads the hardware from the script's output. Source is ssh;
// CollectedAt is left to the caller. Output without the newer sections
// (id, dmi, firmware, root, bmc, health) parses as before them.
func Parse(out string) (*v1alpha1.HostHardware, error) {
	hw, _, err := parse(out)
	return hw, err
}

// parse is Parse with the Readings.
func parse(out string) (*v1alpha1.HostHardware, Readings, error) {
	var readings Readings
	s := Sections(out)
	if _, ok := s["end"]; !ok {
		return nil, readings, errors.New("the inspection's output is incomplete (no end marker)")
	}
	hw := &v1alpha1.HostHardware{Source: v1alpha1.HardwareSourceSSH, Arch: ParseArch(s["uname"])}
	if hw.Arch == "" {
		return nil, readings, errors.New("the inspection's output has no machine architecture (uname -m)")
	}
	readings.Root = strings.TrimSpace(s["id"]) == "0"
	readings.InMemory, readings.InMemoryUnknown = strings.TrimSpace(s["root"]) == "memory", strings.TrimSpace(s["root"]) == "unsure"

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
	if memory > 0 {
		readings.MemoryFrom = MemoryFromLsmem
	} else if memory = ParseMemInfo(s["meminfo"]); memory > 0 {
		readings.MemoryFrom = MemoryFromMeminfo
	}
	if memory > 0 {
		hw.Memory = resource.NewQuantity(memory, resource.BinarySI)
	}

	disks, err := ParseLsblk(s["lsblk"])
	if err != nil {
		return nil, readings, err
	}
	readings.DisksRead = strings.TrimSpace(s["lsblk"]) != ""
	if section, ok := s["health"]; ok {
		health := ParseHealth(section)
		for i := range disks {
			disks[i].Health, disks[i].HealthMessage = health.Of(disks[i].Name)
		}
	}
	hw.Disks = disks
	hw.NICs = ParseNICs(s["net"])
	hw.DMI = ParseDMI(s["dmi"])
	hw.Firmware = ParseFirmware(s["firmware"])
	hw.BMC = ParseBMC(s["bmc"])
	return hw, readings, nil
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
	WWN    flexString `json:"wwn"`
	Rev    flexString `json:"rev"`
}

// pseudoDisks are kernel names of block devices that are no disks.
var pseudoDisks = []string{"loop", "ram", "zram", "nbd", "sr", "fd", "md", "dm-"}

// ParseLsblk reads the disks of lsblk -J -b -d -o
// NAME,SIZE,ROTA,TYPE,TRAN,MODEL,SERIAL,WWN,REV (WWN and REV where lsblk
// has them): the devices of type disk, but not loop, RAM, zram or
// network block devices, nor empty ones. A disk is nvme (transport nvme
// or an nvme name), else ssd (not rotational) or hdd. The section empty
// is no disks; malformed JSON an error.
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

			WWN:              strings.TrimSpace(string(d.WWN)),
			FirmwareRevision: strings.TrimSpace(string(d.Rev)),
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

// maxDMI is the most bytes of a DMI value that is kept (the CRD's
// MaxLength).
const maxDMI = 256

// dmiFiles are the files of /sys/class/dmi/id the script reads, in
// order, and the field each fills.
var dmiFiles = []struct {
	file string
	set  func(*v1alpha1.HostDMI, string)
}{
	{"sys_vendor", func(d *v1alpha1.HostDMI, v string) { d.SystemVendor = v }},
	{"product_name", func(d *v1alpha1.HostDMI, v string) { d.SystemProduct = v }},
	{"product_serial", func(d *v1alpha1.HostDMI, v string) { d.SystemSerial = v }},
	{"product_uuid", func(d *v1alpha1.HostDMI, v string) { d.SystemUUID = v }},
	{"board_vendor", func(d *v1alpha1.HostDMI, v string) { d.BoardVendor = v }},
	{"board_name", func(d *v1alpha1.HostDMI, v string) { d.BoardProduct = v }},
	{"board_serial", func(d *v1alpha1.HostDMI, v string) { d.BoardSerial = v }},
	{"bios_vendor", func(d *v1alpha1.HostDMI, v string) { d.BIOSVendor = v }},
	{"bios_version", func(d *v1alpha1.HostDMI, v string) { d.BIOSVersion = v }},
	{"bios_date", func(d *v1alpha1.HostDMI, v string) { d.BIOSDate = v }},
}

// dmiPlaceholders are the values makers leave in the SMBIOS tables in
// place of a real one; compared without case.
var dmiPlaceholders = []string{
	"To Be Filled By O.E.M.", "Default string", "Not Specified", "None", "System Serial Number", "0123456789",
}

// ParseDMI reads the dmi section, a name=value line per file of
// /sys/class/dmi/id: each value trimmed and cut to 256 bytes, the
// makers' placeholders left out, the UUID in lower case and left out
// when it is not one (8-4-4-4-12 hex digits) or all zeros or all Fs. A
// file the login user may not read (the serials and the UUID, for
// another user than root) is empty. Nil when nothing is left.
func ParseDMI(section string) *v1alpha1.HostDMI {
	values := map[string]string{}
	for _, line := range strings.Split(section, "\n") {
		name, value, ok := strings.Cut(line, "=")
		if _, seen := values[name]; ok && !seen {
			values[name] = value
		}
	}
	var dmi v1alpha1.HostDMI
	for _, f := range dmiFiles {
		v := cleanDMI(values[f.file])
		if f.file == "product_uuid" {
			v = cleanUUID(v)
		}
		f.set(&dmi, v)
	}
	if dmi == (v1alpha1.HostDMI{}) {
		return nil
	}
	return &dmi
}

// cleanDMI is a DMI value as it is kept: valid UTF-8, trimmed, at most
// maxDMI bytes; "" for a placeholder.
func cleanDMI(v string) string {
	v = strings.TrimSpace(strings.ToValidUTF8(v, ""))
	for _, p := range dmiPlaceholders {
		if strings.EqualFold(v, p) {
			return ""
		}
	}
	return strings.TrimSpace(cutText(v, maxDMI))
}

// cleanUUID is a UUID in lower case, as Linux writes it (8-4-4-4-12
// hex digits); "" for anything else, and for one of all zeros or all
// Fs, which makers leave when they set none.
func cleanUUID(v string) string {
	v = strings.ToLower(v)
	if len(v) != 36 {
		return ""
	}
	for i, c := range v {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return ""
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return ""
			}
		}
	}
	digits := strings.ReplaceAll(v, "-", "")
	if strings.Trim(digits, "0") == "" || strings.Trim(digits, "f") == "" {
		return ""
	}
	return v
}

// cutText cuts s to at most n bytes, at the start of a character.
func cutText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// ParseFirmware reads the firmware section: uefi when the server booted
// by UEFI (/sys/firmware/efi exists), bios otherwise; "" when the
// section says neither.
func ParseFirmware(section string) string {
	switch v := strings.TrimSpace(section); v {
	case v1alpha1.FirmwareUEFI, v1alpha1.FirmwareBIOS:
		return v
	}
	return ""
}

// ParseBMC reads the bmc section of the acquisition mode: the presence
// of an IPMI controller, and its own MAC (lower case) and IPv4 address
// from ipmitool lan print where an IPMI device exists. Only values that
// parse are kept, never the lines as they are: a MAC of six bytes, not
// all zeros; an IPv4 address other than 0.0.0.0. Presence unknown for a
// login user other than root; nil when the section is empty (an
// inspection, which does not look).
func ParseBMC(section string) *v1alpha1.HostBMC {
	var bmc *v1alpha1.HostBMC
	for _, line := range strings.Split(section, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case line == "skipped notroot":
			return &v1alpha1.HostBMC{Present: v1alpha1.BMCPresenceUnknown}
		case strings.HasPrefix(line, "present "):
			switch v := strings.TrimSpace(strings.TrimPrefix(line, "present ")); v {
			case v1alpha1.BMCPresent, v1alpha1.BMCAbsent, v1alpha1.BMCPresenceUnknown:
				bmc = &v1alpha1.HostBMC{Present: v}
			}
		case strings.HasPrefix(line, "> ") && bmc != nil:
			key, value, ok := strings.Cut(strings.TrimPrefix(line, "> "), ":")
			if !ok {
				continue
			}
			value = strings.TrimSpace(value)
			switch strings.TrimSpace(key) {
			case "MAC Address":
				if mac, err := net.ParseMAC(value); err == nil && len(mac) == 6 && !bytes.Equal(mac, make(net.HardwareAddr, 6)) {
					bmc.MAC = mac.String()
				}
			case "IP Address":
				if ip, err := netip.ParseAddr(value); err == nil && ip.Is4() && !ip.IsUnspecified() {
					bmc.IPv4 = ip.String()
				}
			}
		}
	}
	return bmc
}

// The reasons of a disk's health unknown.
const (
	healthNotRoot  = "the login user is not root"
	healthNoLimit  = "timeout or date +%s missing, so no check ran"
	healthBudget   = "the health budget ran out"
	healthTimedOut = "timed out"
	healthNoAnswer = "no answer"
)

// callTimedOut says whether an exit status is that of a call timeout -s KILL
// ended: 124, GNU timeout's status for a command it timed out, or 137
// (128+9), where the KILL that timeout sends its process group ended
// timeout too, as GNU timeout does on many systems and busybox's does.
// A FAILED line or an NVMe critical warning still counts over it.
func callTimedOut(status int) bool {
	return status == 124 || status == 137
}

// smartctlFailing is smartctl's exit status bit 3: the disk is failing
// (SMART status).
const smartctlFailing = 1 << 3

// smartctlAnswered says whether an exit status can be smartctl's own
// answer about the disk: not 0, below 124 (timeout's own failures, a
// command that cannot start or is not found, and a death by a signal
// give 124 and up), and without bits 0 and 1 (a command line that did
// not parse, a device that did not open), which end smartctl before it
// checks anything.
func smartctlAnswered(status int) bool {
	return status > 0 && status < 124 && status&0x3 == 0
}

// nvmeWarnings name the bits of an NVMe critical warning.
var nvmeWarnings = []string{"spare", "temperature", "reliability", "read-only", "volatile memory backup"}

// DiskHealth is a disk's health as the health section says it: Health
// (ok, failed, unknown) and its message.
type DiskHealth struct {
	Health, Message string
}

// HealthReport is what the health section of the acquisition mode says.
type HealthReport struct {
	// Skipped, when set, is why no disk was checked.
	Skipped string
	// Disks are the disks' health, by kernel name.
	Disks map[string]DiskHealth
}

// Of is a disk's health and its message: unknown for a disk the section
// does not name.
func (r HealthReport) Of(name string) (string, string) {
	if r.Skipped != "" {
		return v1alpha1.DiskHealthUnknown, r.Skipped
	}
	if h, ok := r.Disks[name]; ok {
		return h.Health, h.Message
	}
	return v1alpha1.DiskHealthUnknown, healthNoAnswer
}

// healthRecord is a disk's record in the health section.
type healthRecord struct {
	name string
	// tool is smartctl, nvme or none; why, for none: tools, budget or
	// cap, and most, the disk cap.
	tool, why, most string
	lines           []string
	status          int
	ended           bool
}

// ParseHealth reads the health section of the acquisition mode, a
// record per disk checked or not (see acquireSections), into each
// disk's health: ok (PASSED or OK, and an NVMe critical warning of 0),
// failed (FAILED, smartctl's exit status bit 3 in a status smartctl
// gives itself, or a non-zero NVMe critical warning, whose bits the
// message names), or unknown with the reason (in standby, timed out,
// smartctl and nvme missing, the login user is not root, more disks
// than are checked, the health budget ran out, no answer). Its
// messages are meshi's own words and the numbers read, never the lines
// as they are.
func ParseHealth(section string) HealthReport {
	report := HealthReport{Disks: map[string]DiskHealth{}}
	var records []*healthRecord
	var cur *healthRecord
	for _, line := range strings.Split(section, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case line == "skipped notroot":
			report.Skipped = healthNotRoot
		case line == "skipped nolimit":
			report.Skipped = healthNoLimit
		case strings.HasPrefix(line, "disk "):
			f := strings.Fields(line)
			if len(f) < 3 {
				cur = nil
				continue
			}
			cur = &healthRecord{name: f[1], tool: f[2], status: -1}
			if len(f) > 3 {
				cur.why = f[3]
			}
			if len(f) > 4 {
				cur.most = f[4]
			}
			records = append(records, cur)
		case strings.HasPrefix(line, "> ") && cur != nil:
			cur.lines = append(cur.lines, strings.TrimPrefix(line, "> "))
		case strings.HasPrefix(line, "exit ") && cur != nil:
			if n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "exit "))); err == nil {
				cur.status, cur.ended = n, true
			}
		}
	}
	for _, r := range records {
		h, m := r.health()
		report.Disks[r.name] = DiskHealth{Health: h, Message: cutText(m, 256)}
	}
	return report
}

// health is a record's health and message.
func (r *healthRecord) health() (string, string) {
	unknown := v1alpha1.DiskHealthUnknown
	switch r.tool {
	case "none":
		switch r.why {
		case "tools":
			if strings.HasPrefix(r.name, "nvme") {
				return unknown, "smartctl and nvme missing"
			}
			return unknown, "smartctl missing"
		case "budget":
			return unknown, healthBudget
		case "cap":
			if n, err := strconv.Atoi(r.most); err == nil && n >= 0 {
				return unknown, fmt.Sprintf("more than %d disks", n)
			}
			return unknown, "more disks than are checked"
		}
		return unknown, healthNoAnswer
	case "smartctl", "nvme":
	default:
		return unknown, healthNoAnswer
	}
	if !r.ended {
		return unknown, healthNoAnswer
	}
	var passed, standby string
	failed := false
	warning := -1
	for _, l := range r.lines {
		key, value, _ := strings.Cut(l, ":")
		value = strings.TrimSpace(value)
		switch {
		case strings.Contains(l, "Device is in"):
			// smartctl -n standby leaves a disk in STANDBY or SLEEP be
			standby = "in standby"
			if strings.Contains(l, "Device is in SLEEP") {
				standby = "in sleep"
			}
		case strings.Contains(key, "overall-health"):
			switch {
			case strings.Contains(value, "FAILED"):
				failed = true
			case strings.HasPrefix(value, "PASSED"):
				passed = "PASSED"
			}
		case strings.Contains(key, "SMART Health Status"):
			if value == "OK" {
				passed = "OK"
			}
		case strings.Contains(key, "Critical Warning"), strings.Contains(key, "critical_warning"):
			f := strings.Fields(value)
			if len(f) == 0 {
				continue
			}
			if n, err := strconv.ParseUint(f[0], 0, 8); err == nil {
				warning = int(n)
			}
		}
	}
	if warning > 0 {
		var bits []string
		for i := range 8 {
			if warning&(1<<i) == 0 {
				continue
			}
			if i < len(nvmeWarnings) {
				bits = append(bits, nvmeWarnings[i])
			} else {
				bits = append(bits, fmt.Sprintf("bit %d", i))
			}
		}
		return v1alpha1.DiskHealthFailed, fmt.Sprintf("NVMe critical warning 0x%02x: %s", warning, strings.Join(bits, ", "))
	}
	if failed {
		return v1alpha1.DiskHealthFailed, "SMART overall-health: FAILED"
	}
	if callTimedOut(r.status) {
		return unknown, healthTimedOut
	}
	if standby != "" {
		return unknown, standby
	}
	if r.tool == "smartctl" && smartctlAnswered(r.status) && r.status&smartctlFailing != 0 {
		return v1alpha1.DiskHealthFailed, fmt.Sprintf("smartctl exit status %d: the disk is failing", r.status)
	}
	switch {
	case r.tool == "smartctl" && passed != "":
		return v1alpha1.DiskHealthOK, "smartctl: " + passed
	case r.tool == "nvme" && warning == 0:
		return v1alpha1.DiskHealthOK, "nvme smart-log: no critical warning"
	}
	if r.status > 0 {
		return unknown, fmt.Sprintf("%s (exit status %d)", healthNoAnswer, r.status)
	}
	return unknown, healthNoAnswer
}
