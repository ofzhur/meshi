// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// summary is what a test compares of parsed hardware.
type summary struct {
	Arch    string
	CPU     v1alpha1.HostCPU
	Memory  int64
	Disks   []string // name type bytes model serial
	NICs    []v1alpha1.HostNIC
	Source  string
	Collect bool
	// DiskFacts: name wwn rev, and health: message when checked
	DiskFacts []string
	DMI       *v1alpha1.HostDMI
	Firmware  string
	BMC       *v1alpha1.HostBMC
	Readings  Readings
}

func summarize(hw *v1alpha1.HostHardware) summary {
	s := summary{Arch: hw.Arch, CPU: hw.CPU, NICs: hw.NICs, Source: hw.Source, Collect: hw.CollectedAt != nil, DMI: hw.DMI, Firmware: hw.Firmware, BMC: hw.BMC}
	if hw.Memory != nil {
		s.Memory = hw.Memory.Value()
	}
	for _, d := range hw.Disks {
		s.Disks = append(s.Disks, strings.Join([]string{d.Name, d.Type, d.Size.String(), d.Model, d.Serial}, " "))
		facts := d.Name + " wwn=" + d.WWN + " rev=" + d.FirmwareRevision
		if d.Health != "" || d.HealthMessage != "" {
			facts += " " + d.Health + ": " + d.HealthMessage
		}
		s.DiskFacts = append(s.DiskFacts, facts)
	}
	return s
}

func TestParseRecordings(t *testing.T) {
	amdDMI := &v1alpha1.HostDMI{
		// the system's fields are the maker's placeholders
		SystemUUID:  "a1b2c3d4-0000-1000-8000-d05099000001",
		BoardVendor: "ASRockRack", BoardProduct: "X470D4U", BoardSerial: "M80-C1000100001",
		BIOSVendor: "American Megatrends Inc.", BIOSVersion: "P4.30", BIOSDate: "09/27/2021",
	}
	amdDisks := []string{
		"nvme0n1 nvme 512110190592 SAMSUNG MZVL2512HCJQ-00B00 S675NX0T100001",
		"nvme1n1 nvme 512110190592 SAMSUNG MZVL2512HCJQ-00B00 S675NX0T100002",
	}
	amdCPU := v1alpha1.HostCPU{Model: "AMD Ryzen 5 3600 6-Core Processor", Cores: 6, Threads: 12}
	amdNICs := []v1alpha1.HostNIC{{Name: "enp35s0", MAC: "00:00:5e:00:53:11", SpeedMbps: 1000}}
	intelCPU := v1alpha1.HostCPU{Model: "Intel Xeon CPU E3-1275 v6 @ 3.80GHz", Cores: 4, Threads: 8}
	intelDisks := []string{
		"sda ssd 480103981056 SAMSUNG MZ7LM480HMHQ-00005 S2UJNX0J200001",
		"sdb hdd 4000787030016 HGST HUS726040ALA610 K4K2X001",
	}
	intelNICs := []v1alpha1.HostNIC{{Name: "eno1", MAC: "00:00:5e:00:53:21", SpeedMbps: 1000}, {Name: "eno2", MAC: "00:00:5e:00:53:22"}}
	intelDMI := &v1alpha1.HostDMI{
		// product_serial is a placeholder
		SystemVendor: "FUJITSU", SystemProduct: "D3417-B1", SystemUUID: "4c4c4544-0000-1000-8000-b1c04f000001",
		BoardVendor: "FUJITSU", BoardProduct: "D3417-B1", BoardSerial: "46837410",
		BIOSVendor: "FUJITSU // American Megatrends Inc.", BIOSVersion: "V5.0.0.12 R1.13.0 for D3417-B1x", BIOSDate: "05/09/2017",
	}
	for _, tc := range []struct {
		name   string
		output string
		want   summary
	}{
		{"amd", inspecttest.AMDRyzenNVMe, summary{
			Arch: "amd64", Source: "ssh", CPU: amdCPU, Memory: 64 << 30, Disks: amdDisks, NICs: amdNICs,
			DiskFacts: []string{"nvme0n1 wwn=eui.002538b111b00001 rev=GXA7801Q", "nvme1n1 wwn=eui.002538b111b00002 rev=GXA7801Q"},
			DMI:       amdDMI, Firmware: "bios",
			Readings: Readings{Root: true, MemoryFrom: MemoryFromLsmem, DisksRead: true},
		}},
		{"intel", inspecttest.IntelSATAHDD, summary{
			Arch: "amd64", Source: "ssh", CPU: intelCPU, Memory: 65859040 * 1024, Disks: intelDisks, NICs: intelNICs,
			DiskFacts: []string{"sda wwn=0x5002538c40000001 rev=GXT5404Q", "sdb wwn=0x5000cca24c000001 rev=A5GNT920"},
			DMI:       intelDMI, Firmware: "bios",
			Readings: Readings{Root: true, MemoryFrom: MemoryFromMeminfo, DisksRead: true},
		}},
		{"ampere", inspecttest.AmpereArm64, summary{
			Arch: "arm64", Source: "ssh",
			CPU:    v1alpha1.HostCPU{Model: "Ampere Altra Processor Q80-30 CPU @ 3.0GHz", Cores: 80, Threads: 80},
			Memory: 128 << 30,
			Disks: []string{
				"nvme0n1 nvme 960197124096 SAMSUNG MZQL2960HCJR-00A07 S64FNE0R300001",
				"nvme1n1 nvme 960197124096 SAMSUNG MZQL2960HCJR-00A07 S64FNE0R300002",
			},
			NICs: []v1alpha1.HostNIC{{Name: "enP4p1s0f0", MAC: "00:00:5e:00:53:31", SpeedMbps: 1000}, {Name: "enP4p1s0f1", MAC: "00:00:5e:00:53:32"}},
			DiskFacts: []string{
				"nvme0n1 wwn=eui.36434630529000010025384500000001 rev=GDC5602Q",
				"nvme1n1 wwn=eui.36434630529000020025384500000001 rev=GDC5602Q",
			},
			DMI: &v1alpha1.HostDMI{
				SystemVendor: "GIGABYTE", SystemProduct: "R272-P30-JG", SystemSerial: "GMG1N1000001", SystemUUID: "5e6f7a8b-0000-1000-8000-b42e99000001",
				BoardVendor: "GIGABYTE", BoardProduct: "MP32-AR0-JG", BoardSerial: "JGA1N1000001",
				BIOSVendor: "GIGABYTE", BIOSVersion: "F31L", BIOSDate: "03/22/2023",
			},
			Firmware: "uefi",
			Readings: Readings{Root: true, MemoryFrom: MemoryFromLsmem, DisksRead: true},
		}},

		// the acquisition mode
		{"acquire amd", inspecttest.AcquireAMDRyzenNVMe, summary{
			Arch: "amd64", Source: "ssh", CPU: amdCPU, Memory: 64 << 30, Disks: amdDisks, NICs: amdNICs,
			DiskFacts: []string{
				"nvme0n1 wwn=eui.002538b111b00001 rev=GXA7801Q ok: smartctl: PASSED",
				"nvme1n1 wwn=eui.002538b111b00002 rev=GXA7801Q ok: smartctl: PASSED",
			},
			DMI: amdDMI, Firmware: "bios",
			BMC:      &v1alpha1.HostBMC{Present: "yes", MAC: "00:00:5e:00:53:1a", IPv4: "192.0.2.41"},
			Readings: Readings{Root: true, MemoryFrom: MemoryFromLsmem, DisksRead: true},
		}},
		{"acquire failing disks", inspecttest.AcquireFailingDisks, summary{
			Arch: "amd64", Source: "ssh",
			CPU:    v1alpha1.HostCPU{Model: "Intel Core i7-6700 CPU @ 3.40GHz", Cores: 4, Threads: 8},
			Memory: 64 << 30,
			Disks: []string{
				"nvme0n1 nvme 512110190592 SAMSUNG MZVLB512HAJQ-00000 S3W8NX0M500001",
				"sda ssd 250059350016 Samsung SSD 860 EVO 250GB S3YJNB0K500001",
				"sdb hdd 3000592982016 TOSHIBA DT01ACA300 Z5N0A0001",
			},
			NICs: []v1alpha1.HostNIC{{Name: "eno1", MAC: "00:00:5e:00:53:41", SpeedMbps: 1000}},
			DiskFacts: []string{
				"nvme0n1 wwn=eui.0025388581b00001 rev=EXA7301Q failed: NVMe critical warning 0x04: reliability",
				"sda wwn=0x5002538e40000001 rev=RVT04B6Q failed: SMART overall-health: FAILED",
				"sdb wwn=0x5000039ff4000001 rev=MX6OABB0 unknown: in standby",
			},
			DMI: &v1alpha1.HostDMI{
				SystemVendor: "FUJITSU", SystemProduct: "D3401-H2", SystemSerial: "YLBF000001", SystemUUID: "6b7c8d9e-0000-1000-8000-4c52620e0001",
				BoardVendor: "FUJITSU", BoardProduct: "D3401-H2", BoardSerial: "50000001",
				BIOSVendor: "FUJITSU // American Megatrends Inc.", BIOSVersion: "V5.0.0.12 R1.20.0 for D3401-H2x", BIOSDate: "07/12/2018",
			},
			Firmware: "uefi",
			BMC:      &v1alpha1.HostBMC{Present: "no"},
			Readings: Readings{Root: true, MemoryFrom: MemoryFromLsmem, DisksRead: true},
		}},
		{"acquire cloud vm", inspecttest.AcquireCloudVM, summary{
			Arch: "amd64", Source: "ssh",
			CPU:       v1alpha1.HostCPU{Model: "Intel Xeon Processor (Skylake, IBRS, no TSX)", Cores: 2, Threads: 2},
			Memory:    3900700 * 1024,
			Disks:     []string{"sda hdd 40961572864 QEMU HARDDISK drive-scsi0-0-0-0"},
			NICs:      []v1alpha1.HostNIC{{Name: "eth0", MAC: "00:00:5e:00:53:51"}},
			DiskFacts: []string{"sda wwn= rev=2.5+ unknown: smartctl missing"},
			DMI: &v1alpha1.HostDMI{
				// board_serial is a placeholder
				SystemVendor: "Hetzner", SystemProduct: "vServer", SystemSerial: "52000001", SystemUUID: "0d1e2f3a-0000-4000-8000-000052000001",
				BoardVendor: "KVM", BoardProduct: "Standard PC (i440FX + PIIX, 1996)",
				BIOSVendor: "Hetzner", BIOSVersion: "20171111", BIOSDate: "11/11/2017",
			},
			Firmware: "bios",
			BMC:      &v1alpha1.HostBMC{Present: "no"},
			Readings: Readings{Root: true, MemoryFrom: MemoryFromMeminfo, DisksRead: true},
		}},
		{"acquire util-linux 2.23", inspecttest.AcquireUtilLinux223, summary{
			Arch: "amd64", Source: "ssh",
			CPU:    v1alpha1.HostCPU{Model: "Intel Xeon CPU E3-1270 v3 @ 3.50GHz", Cores: 4, Threads: 8},
			Memory: 32779612 * 1024,
			NICs:   []v1alpha1.HostNIC{{Name: "eno1", MAC: "00:00:5e:00:53:61", SpeedMbps: 1000}, {Name: "eno2", MAC: "00:00:5e:00:53:62"}},
			DMI: &v1alpha1.HostDMI{
				// product_serial is a placeholder
				SystemVendor: "Supermicro", SystemProduct: "X10SLM-F", SystemUUID: "00000000-0000-0000-0000-0cc47a000001",
				BoardVendor: "Supermicro", BoardProduct: "X10SLM-F", BoardSerial: "ZM1AS0000001",
				BIOSVendor: "American Megatrends Inc.", BIOSVersion: "3.2a", BIOSDate: "05/31/2019",
			},
			Firmware: "bios",
			// its address is 0.0.0.0: none
			BMC:      &v1alpha1.HostBMC{Present: "yes", MAC: "00:00:5e:00:53:6a"},
			Readings: Readings{Root: true, MemoryFrom: MemoryFromMeminfo},
		}},
		{"acquire non-root", inspecttest.AcquireNonRoot, summary{
			Arch: "amd64", Source: "ssh", CPU: intelCPU, Memory: 65859040 * 1024, Disks: intelDisks, NICs: intelNICs,
			DiskFacts: []string{
				"sda wwn=0x5002538c40000001 rev=GXT5404Q unknown: the login user is not root",
				"sdb wwn=0x5000cca24c000001 rev=A5GNT920 unknown: the login user is not root",
			},
			DMI: &v1alpha1.HostDMI{
				SystemVendor: "FUJITSU", SystemProduct: "D3417-B1", BoardVendor: "FUJITSU", BoardProduct: "D3417-B1",
				BIOSVendor: "FUJITSU // American Megatrends Inc.", BIOSVersion: "V5.0.0.12 R1.13.0 for D3417-B1x", BIOSDate: "05/09/2017",
			},
			Firmware: "bios",
			BMC:      &v1alpha1.HostBMC{Present: "unknown"},
			Readings: Readings{MemoryFrom: MemoryFromMeminfo, DisksRead: true},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hw, readings, err := parse(tc.output)
			if err != nil {
				t.Fatal(err)
			}
			got := summarize(hw)
			got.Readings = readings
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
				if !reflect.DeepEqual(got.DMI, tc.want.DMI) {
					t.Errorf("DMI %+v, want %+v", got.DMI, tc.want.DMI)
				}
			}
			if hw2, err := Parse(tc.output); err != nil || !reflect.DeepEqual(hw2, hw) {
				t.Errorf("Parse differs from parse: %v", err)
			}
		})
	}
	// the Cloud server's MemTotal is about 93% of its 4 GiB
	hw, _ := Parse(inspecttest.AcquireCloudVM)
	if share := float64(hw.Memory.Value()) / float64(4<<30); share < 0.92 || share > 0.94 {
		t.Errorf("the Cloud server's memory is %.3f of 4 GiB", share)
	}
}

// TestParseWithoutNewSections: output of a script before the id, dmi,
// firmware, bmc and health sections parses as before them.
func TestParseWithoutNewSections(t *testing.T) {
	old := inspecttest.AMDRyzenNVMe
	for _, name := range []string{"id", "dmi", "firmware"} {
		start := strings.Index(old, "==== meshi-inspect: "+name+" ====")
		end := start + strings.Index(old[start+1:], "==== meshi-inspect: ") + 1
		old = old[:start] + old[end:]
	}
	old = strings.NewReplacer(`,
         "wwn": "eui.002538b111b00001",
         "rev": "GXA7801Q"`, "", `,
         "wwn": "eui.002538b111b00002",
         "rev": "GXA7801Q"`, "", `,
         "wwn": null,
         "rev": null`, "").Replace(old)
	if strings.Contains(old, "wwn") || strings.Contains(old, "dmi") {
		t.Fatal("the new sections are still there")
	}
	hw, readings, err := parse(old)
	if err != nil {
		t.Fatal(err)
	}
	if hw.DMI != nil || hw.Firmware != "" || hw.BMC != nil || len(hw.Disks) != 2 || hw.Disks[0].WWN != "" || hw.Disks[0].Health != "" ||
		hw.CPU.Cores != 6 || hw.Memory.Value() != 64<<30 {
		t.Errorf("hardware %+v", hw)
	}
	if readings != (Readings{MemoryFrom: MemoryFromLsmem, DisksRead: true}) {
		t.Errorf("readings %+v", readings)
	}
}

func TestParseDMI(t *testing.T) {
	long := strings.Repeat("x", 255) + "é" + "tail" // the é crosses byte 256
	dmi := ParseDMI("sys_vendor=  Dell Inc.  \nproduct_name=" + long + "\nproduct_serial=\nproduct_uuid=4C4C4544-0042-3010-8051-B2C04F4E3132\n" +
		"board_vendor=Dell Inc.\nboard_name=0X8DXD\nboard_serial=\nbios_vendor=Dell Inc.\nbios_version=2.17.1\nbios_date=06/14/2023\n" +
		"sys_vendor=a second line is ignored\nnot a line\n")
	want := &v1alpha1.HostDMI{
		SystemVendor: "Dell Inc.", SystemProduct: strings.Repeat("x", 255), SystemUUID: "4c4c4544-0042-3010-8051-b2c04f4e3132",
		BoardVendor: "Dell Inc.", BoardProduct: "0X8DXD", BIOSVendor: "Dell Inc.", BIOSVersion: "2.17.1", BIOSDate: "06/14/2023",
	}
	if !reflect.DeepEqual(dmi, want) {
		t.Errorf("got  %+v\nwant %+v", dmi, want)
	}
	if !utf8.ValidString(dmi.SystemProduct) || len(dmi.SystemProduct) > 256 {
		t.Errorf("cut value %q", dmi.SystemProduct)
	}
	// a value of 256 bytes is kept whole
	if d := ParseDMI("bios_version=" + strings.Repeat("v", 256)); d == nil || len(d.BIOSVersion) != 256 {
		t.Errorf("256 bytes: %+v", d)
	}

	// the makers' placeholders, in any case, and UUIDs of all zeros or Fs
	for _, v := range []string{"To Be Filled By O.E.M.", "to be filled by o.e.m.", "Default string", "Not Specified", "NOT SPECIFIED", "None",
		"System Serial Number", "0123456789", "  None  "} {
		if d := ParseDMI("sys_vendor=" + v + "\nproduct_serial=" + v + "\nboard_serial=" + v); d != nil {
			t.Errorf("placeholder %q kept: %+v", v, d)
		}
	}
	for _, v := range []string{"00000000-0000-0000-0000-000000000000", "FFFFFFFF-FFFF-FFFF-FFFF-FFFFFFFFFFFF", "ffffffff-ffff-ffff-ffff-ffffffffffff"} {
		if d := ParseDMI("product_uuid=" + v); d != nil {
			t.Errorf("UUID %q kept: %+v", v, d)
		}
	}
	// a UUID only in the form Linux writes it, trimmed
	if d := ParseDMI("product_uuid= 4C4C4544-0042-3010-8051-B2C04F4E3132 "); d == nil || d.SystemUUID != "4c4c4544-0042-3010-8051-b2c04f4e3132" {
		t.Errorf("UUID with spaces: %+v", d)
	}
	for _, v := range []string{"Not-A-UUID", "4c4c45440042301080 51b2c04f4e3132", "4c4c4544004230108051b2c04f4e3132", "4c4c4544-0042-3010-8051-b2c04f4e313",
		"4c4c4544-0042-3010-8051-b2c04f4e31321", "4c4c4544-0042-3010-8051_b2c04f4e3132", "4c4c4544-0042-3010-8051-b2c04f4e313g", "{4c4c4544-0042-3010-8051-b2c04f4e3132}"} {
		if d := ParseDMI("product_uuid=" + v); d != nil {
			t.Errorf("UUID %q kept: %+v", v, d)
		}
	}
	// a login user other than root reads no serials and no UUID: what is
	// left is the rest
	if d := ParseDMI("sys_vendor=Supermicro\nproduct_name=SYS-5019C-M\nproduct_serial=\nproduct_uuid=\nboard_serial=\n"); !reflect.DeepEqual(d,
		&v1alpha1.HostDMI{SystemVendor: "Supermicro", SystemProduct: "SYS-5019C-M"}) {
		t.Errorf("unprivileged: %+v", d)
	}
	// nothing left: nil
	for _, section := range []string{"", "sys_vendor=\nproduct_name=\n", "sys_vendor=Default string\n", "something else\n"} {
		if d := ParseDMI(section); d != nil {
			t.Errorf("ParseDMI(%q) = %+v", section, d)
		}
	}
}

func TestParseFirmware(t *testing.T) {
	for in, want := range map[string]string{"uefi\n": "uefi", "bios\n": "bios", " bios ": "bios", "": "", "efi\n": "", "UEFI": ""} {
		if got := ParseFirmware(in); got != want {
			t.Errorf("ParseFirmware(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseBMC(t *testing.T) {
	for _, tc := range []struct {
		name, section string
		want          *v1alpha1.HostBMC
	}{
		{"an inspection: no section", "", nil},
		{"a device and its addresses", "present yes\n> IP Address              : 192.0.2.10\n> MAC Address             : 00:00:5E:00:53:AC\nexit 0\n",
			&v1alpha1.HostBMC{Present: "yes", MAC: "00:00:5e:00:53:ac", IPv4: "192.0.2.10"}},
		{"an address of 0.0.0.0", "present yes\n> IP Address : 0.0.0.0\n> MAC Address : 00:00:5e:00:53:ac\nexit 0\n",
			&v1alpha1.HostBMC{Present: "yes", MAC: "00:00:5e:00:53:ac"}},
		{"values that do not parse", "present yes\n> IP Address : 192.0.2.300\n> MAC Address : 00:00:5e:00:53\nexit 0\n",
			&v1alpha1.HostBMC{Present: "yes"}},
		{"an IPv6 address, a MAC of zeros, a long MAC", "present yes\n> IP Address : 2001:db8::1\n> MAC Address : 00:00:00:00:00:00\n",
			&v1alpha1.HostBMC{Present: "yes"}},
		{"a MAC of eight bytes", "present yes\n> MAC Address : 02:00:00:00:00:00:00:01\n", &v1alpha1.HostBMC{Present: "yes"}},
		{"the address source is not the address", "present yes\n> IP Address Source : 192.0.2.10\n", &v1alpha1.HostBMC{Present: "yes"}},
		{"ipmitool failed", "present yes\nexit 1\n", &v1alpha1.HostBMC{Present: "yes"}},
		{"no device", "present no\n", &v1alpha1.HostBMC{Present: "no"}},
		{"no SMBIOS entries to tell", "present unknown\n", &v1alpha1.HostBMC{Present: "unknown"}},
		{"not root", "skipped notroot\n", &v1alpha1.HostBMC{Present: "unknown"}},
		{"addresses before the presence are ignored", "> MAC Address : 00:00:5e:00:53:ac\npresent yes\n", &v1alpha1.HostBMC{Present: "yes"}},
		{"another presence", "present maybe\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseBMC(tc.section); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParseHealth(t *testing.T) {
	section := strings.Join([]string{
		"disk sda smartctl", "> SMART overall-health self-assessment test result: PASSED", "exit 0",
		// PASSED with errors in the logs (bits 2 and 6): ok
		"disk sdb smartctl", "> SMART overall-health self-assessment test result: PASSED", "exit 68",
		"disk sdc smartctl", "> SMART Health Status: OK", "exit 0",
		"disk nvme0n1 smartctl", "> SMART overall-health self-assessment test result: PASSED", "> Critical Warning:                   0x00", "exit 0",
		"disk nvme1n1 nvme", "> critical_warning                        : 0", "exit 0",
		"disk sdd smartctl", "> SMART overall-health self-assessment test result: FAILED!", "exit 24",
		// the disk is failing by its exit status alone
		"disk sde smartctl", "exit 8",
		"disk sdf smartctl", "> SMART Health Status: FAILURE PREDICTION THRESHOLD EXCEEDED: ascq=0x5 [asc=5d, ascq=5]", "exit 8",
		"disk nvme2n1 smartctl", "> SMART overall-health self-assessment test result: FAILED!", "> Critical Warning:                   0x05", "exit 8",
		"disk nvme3n1 nvme", "> critical_warning                        : 18", "exit 0",
		"disk nvme4n1 nvme", "> critical_warning                        : 0x20", "exit 0",
		"disk sdg smartctl", "> Device is in STANDBY mode, exit(2)", "exit 2",
		"disk sdh smartctl", "> Device is in SLEEP mode, exit(2)", "exit 2",
		// ended by timeout -s KILL: 137 where the KILL ended timeout too,
		// 124 where timeout gave its own status; a FAILED line or an NVMe
		// critical warning still counts
		"disk sdi smartctl", "exit 137",
		"disk sdj smartctl", "> SMART overall-health self-assessment test result: PASSED", "exit 137",
		"disk sdr smartctl", "exit 124",
		"disk sdac smartctl", "> SMART overall-health self-assessment test result: FAILED!", "exit 124",
		"disk sdad smartctl", "> SMART overall-health self-assessment test result: FAILED!", "exit 137",
		"disk nvme6n1 nvme", "> critical_warning                        : 0x04", "exit 137",
		"disk sdae smartctl", "> Device is in STANDBY mode, exit(2)", "exit 137",
		"disk nvme5n1 none tools",
		"disk sdk none tools",
		"disk sdl none budget",
		"disk sdm none cap 64",
		"disk sdn smartctl", "exit 2",
		"disk sdo smartctl", "exit 0",
		// the output was cut before the exit status
		"disk sdp smartctl", "> SMART overall-health self-assessment test result: PASSED",
		"disk sdq nvme", "> critical_warning : not a number", "exit 0",
		// statuses smartctl does not give itself, though bit 3 is set:
		// timeout's own failures, a smartctl that cannot start or is not
		// found, a death by a signal (SEGV, FPE)
		"disk sds smartctl", "exit 125",
		"disk sdt smartctl", "exit 126",
		"disk sdu smartctl", "exit 127",
		"disk sdv smartctl", "exit 139",
		"disk sdw smartctl", "exit 136",
		// bits 0 and 1 end smartctl before it checks anything
		"disk sdx smartctl", "exit 9",
		"disk sdy smartctl", "exit 10",
		// FAILED stays failed whatever the status
		"disk sdaa smartctl", "> SMART overall-health self-assessment test result: FAILED!", "exit 139",
		// bit 3 with others smartctl sets (4 and 5: attributes at or
		// below their threshold, now and in the past)
		"disk sdab smartctl", "exit 56",
		"",
	}, "\n")
	report := ParseHealth(section)
	for name, want := range map[string]string{
		"sda":     "ok: smartctl: PASSED",
		"sdb":     "ok: smartctl: PASSED",
		"sdc":     "ok: smartctl: OK",
		"nvme0n1": "ok: smartctl: PASSED",
		"nvme1n1": "ok: nvme smart-log: no critical warning",
		"sdd":     "failed: SMART overall-health: FAILED",
		"sde":     "failed: smartctl exit status 8: the disk is failing",
		"sdf":     "failed: smartctl exit status 8: the disk is failing",
		"nvme2n1": "failed: NVMe critical warning 0x05: spare, reliability",
		"nvme3n1": "failed: NVMe critical warning 0x12: temperature, volatile memory backup",
		"nvme4n1": "failed: NVMe critical warning 0x20: bit 5",
		"sdg":     "unknown: in standby",
		"sdh":     "unknown: in sleep",
		"sdi":     "unknown: timed out",
		"sdj":     "unknown: timed out",
		"nvme5n1": "unknown: smartctl and nvme missing",
		"sdk":     "unknown: smartctl missing",
		"sdl":     "unknown: the health budget ran out",
		"sdm":     "unknown: more than 64 disks",
		"sdn":     "unknown: no answer (exit status 2)",
		"sdo":     "unknown: no answer",
		"sdp":     "unknown: no answer",
		"sdq":     "unknown: no answer",
		"sdr":     "unknown: timed out",
		"sdac":    "failed: SMART overall-health: FAILED",
		"sdad":    "failed: SMART overall-health: FAILED",
		"nvme6n1": "failed: NVMe critical warning 0x04: reliability",
		"sdae":    "unknown: timed out",
		"sds":     "unknown: no answer (exit status 125)",
		"sdt":     "unknown: no answer (exit status 126)",
		"sdu":     "unknown: no answer (exit status 127)",
		"sdv":     "unknown: no answer (exit status 139)",
		"sdw":     "unknown: no answer (exit status 136)",
		"sdx":     "unknown: no answer (exit status 9)",
		"sdy":     "unknown: no answer (exit status 10)",
		"sdaa":    "failed: SMART overall-health: FAILED",
		"sdab":    "failed: smartctl exit status 56: the disk is failing",
		// a disk the section does not name
		"sdz": "unknown: no answer",
	} {
		h, m := report.Of(name)
		if got := h + ": " + m; got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	// a NVMe critical warning names its bits
	report = ParseHealth("disk nvme0n1 nvme\n> critical_warning : 0x1f\nexit 0\n")
	if _, m := report.Of("nvme0n1"); m != "NVMe critical warning 0x1f: spare, temperature, reliability, read-only, volatile memory backup" {
		t.Errorf("all bits: %q", m)
	}

	// skipped for every disk
	for section, want := range map[string]string{
		"skipped notroot\n": "the login user is not root",
		"skipped nolimit\n": "timeout or date +%s missing, so no check ran",
	} {
		r := ParseHealth(section)
		for _, name := range []string{"sda", "nvme0n1"} {
			if h, m := r.Of(name); h != "unknown" || m != want {
				t.Errorf("%q, %s: %s: %s", section, name, h, m)
			}
		}
	}

	// Parse sets the health of the disks lsblk lists, and only with the
	// section: an inspection checks none
	out := strings.Replace(inspecttest.AMDRyzenNVMe, "==== meshi-inspect: end ====",
		"==== meshi-inspect: health ====\ndisk nvme0n1 smartctl\n> SMART overall-health self-assessment test result: FAILED!\nexit 8\ndisk sdx smartctl\nexit 0\n\n==== meshi-inspect: end ====", 1)
	hw, err := Parse(out)
	if err != nil {
		t.Fatal(err)
	}
	if d := hw.Disks; len(d) != 2 || d[0].Health != "failed" || d[1].Health != "unknown" || d[1].HealthMessage != "no answer" {
		t.Errorf("disks %+v", d)
	}
	hw, _ = Parse(inspecttest.AMDRyzenNVMe)
	for _, d := range hw.Disks {
		if d.Health != "" || d.HealthMessage != "" {
			t.Errorf("an inspection set the health of %s: %s %s", d.Name, d.Health, d.HealthMessage)
		}
	}
}
func TestParseCPUFallbacks(t *testing.T) {
	// the Ampere box without lscpu: the core's design from its part number
	s := Sections(inspecttest.AmpereArm64)
	cpu := ParseCPUInfo(s["cpuinfo"])
	if cpu != (v1alpha1.HostCPU{Model: "ARM Neoverse-N1", Cores: 80, Threads: 80}) {
		t.Errorf("arm cpuinfo: %+v", cpu)
	}
	// the AMD box's cpuinfo agrees with its lscpu
	s = Sections(inspecttest.AMDRyzenNVMe)
	if cpu := ParseCPUInfo(s["cpuinfo"]); cpu != (v1alpha1.HostCPU{Model: "AMD Ryzen 5 3600 6-Core Processor", Cores: 6, Threads: 12}) {
		t.Errorf("amd cpuinfo: %+v", cpu)
	}
	// lscpu of util-linux 2.33: flat fields, and two sockets
	flat := `{"lscpu": [{"field": "CPU(s):", "data": "32"}, {"field": "Thread(s) per core:", "data": "2"},
	  {"field": "Core(s) per socket:", "data": "8"}, {"field": "Socket(s):", "data": "2"},
	  {"field": "Vendor ID:", "data": "GenuineIntel"}, {"field": "Model name:", "data": "Intel(R) Xeon(R) Silver 4110 CPU @ 2.10GHz"}]}`
	if cpu, ok := ParseLscpu(flat); !ok || cpu != (v1alpha1.HostCPU{Model: "Intel Xeon Silver 4110 CPU @ 2.10GHz", Cores: 16, Threads: 32}) {
		t.Errorf("flat lscpu: %+v %v", cpu, ok)
	}
	// an arm VM: cores per cluster, no sockets
	cluster := `{"lscpu": [{"field": "CPU(s):", "data": "4"}, {"field": "Vendor ID:", "data": "ARM", "children": [
	  {"field": "Model name:", "data": "Neoverse-N1", "children": [{"field": "Core(s) per cluster:", "data": "4"},
	  {"field": "Socket(s):", "data": "-"}, {"field": "Cluster(s):", "data": "1"}]}]}]}`
	if cpu, ok := ParseLscpu(cluster); !ok || cpu != (v1alpha1.HostCPU{Model: "Neoverse-N1", Cores: 4, Threads: 4}) {
		t.Errorf("cluster lscpu: %+v %v", cpu, ok)
	}
	if _, ok := ParseLscpu("lscpu: invalid option -- 'J'"); ok {
		t.Error("garbage taken for lscpu's JSON")
	}
}

func TestParseMemory(t *testing.T) {
	if n := ParseMemInfo("MemFree: 1 kB\nMemTotal:  2048 kB\n"); n != 2048*1024 {
		t.Errorf("meminfo: %d", n)
	}
	if n := ParseMemInfo("nothing"); n != 0 {
		t.Errorf("no MemTotal: %d", n)
	}
	if n := ParseLsmem("Memory block size: 134217728\nTotal online memory:  8589934592\n"); n != 8<<30 {
		t.Errorf("lsmem: %d", n)
	}
	if n := ParseLsmem(""); n != 0 {
		t.Errorf("empty lsmem: %d", n)
	}
}

func TestParseLsblkWWNAndRevision(t *testing.T) {
	// typed values (util-linux 2.33 and later), with WWN and REV
	disks, err := ParseLsblk(`{"blockdevices": [
	  {"name": "sda", "size": 960197124096, "rota": false, "type": "disk", "tran": "sata", "model": "MZ7LH960HAJR", "serial": "S1", "wwn": "0x5002538e00000001", "rev": " HXT7404Q "},
	  {"name": "nvme0n1", "size": 960197124096, "rota": false, "type": "disk", "tran": "nvme", "model": "MZQL2960", "serial": "S2", "wwn": "eui.36434630529000010025384500000001", "rev": "GDC5602Q"},
	  {"name": "vda", "size": 81604378624, "rota": true, "type": "disk", "tran": null, "model": null, "serial": null, "wwn": null, "rev": null}
	]}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(disks) != 3 || disks[0].Name != "nvme0n1" || disks[0].WWN != "eui.36434630529000010025384500000001" || disks[0].FirmwareRevision != "GDC5602Q" ||
		disks[1].WWN != "0x5002538e00000001" || disks[1].FirmwareRevision != "HXT7404Q" || disks[2].WWN != "" || disks[2].FirmwareRevision != "" {
		t.Errorf("typed: %+v", disks)
	}
	// every value a string (before util-linux 2.33)
	disks, err = ParseLsblk(`{"blockdevices": [
	  {"name": "sda", "size": "480103981056", "rota": "0", "type": "disk", "tran": "sata", "model": "M", "serial": "S", "wwn": "0x5002538c40000001", "rev": "GXT5404Q"}
	]}`)
	if err != nil || len(disks) != 1 || disks[0].WWN != "0x5002538c40000001" || disks[0].FirmwareRevision != "GXT5404Q" || disks[0].Type != "ssd" {
		t.Errorf("strings: %+v %v", disks, err)
	}
	// without the columns (an lsblk that refused them): as before
	disks, err = ParseLsblk(`{"blockdevices": [{"name": "sda", "size": "480103981056", "rota": "0", "type": "disk", "tran": "sata", "model": "M", "serial": "S"}]}`)
	if err != nil || len(disks) != 1 || disks[0].WWN != "" || disks[0].FirmwareRevision != "" || disks[0].Serial != "S" {
		t.Errorf("without WWN and REV: %+v %v", disks, err)
	}
}

func TestParseLsblk(t *testing.T) {
	disks, err := ParseLsblk(`{"blockdevices": [
	  {"name": "vda", "size": 81604378624, "rota": true, "type": "disk", "tran": null, "model": null, "serial": null},
	  {"name": "sr0", "size": 1073741312, "rota": true, "type": "rom", "tran": "sata", "model": "QEMU DVD-ROM", "serial": "QM00003"},
	  {"name": "nbd0", "size": 0, "rota": false, "type": "disk"},
	  {"name": "sdc", "size": "2000398934016", "rota": "1", "type": "disk", "tran": "sas", "model": "ST2000NM0045", "serial": "ZC2001"},
	  {"name": "sdd", "size": 0, "rota": false, "type": "disk"}
	]}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(disks) != 2 || disks[0].Name != "sdc" || disks[0].Type != "hdd" || disks[1].Name != "vda" || disks[1].Type != "hdd" || disks[1].Model != "" {
		t.Errorf("disks %+v", disks)
	}
	if disks, err := ParseLsblk(""); err != nil || disks != nil {
		t.Errorf("empty section: %v %v", disks, err)
	}
	if _, err := ParseLsblk("{not json"); err == nil || !strings.Contains(err.Error(), "lsblk") {
		t.Errorf("malformed: %v", err)
	}
}

func TestParseArchAndNICs(t *testing.T) {
	for in, want := range map[string]string{"x86_64\n": "amd64", "aarch64": "arm64", "i686": "386", "armv7l": "arm", "riscv64": "riscv64", "": ""} {
		if got := ParseArch(in); got != want {
			t.Errorf("ParseArch(%q) = %q, want %q", in, got, want)
		}
	}
	nics := ParseNICs("eth1 AA:BB:CC:00:00:01 10000\n\neth0 aa:bb:cc:00:00:00\n")
	if len(nics) != 2 || nics[0] != (v1alpha1.HostNIC{Name: "eth0", MAC: "aa:bb:cc:00:00:00"}) || nics[1].SpeedMbps != 10000 {
		t.Errorf("nics %+v", nics)
	}
}

func TestParseIncomplete(t *testing.T) {
	cut := inspecttest.AMDRyzenNVMe[:strings.Index(inspecttest.AMDRyzenNVMe, "==== meshi-inspect: lsblk")]
	if _, err := Parse(cut); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Errorf("cut output: %v", err)
	}
	if _, err := Parse("==== meshi-inspect: uname ====\n\n==== meshi-inspect: end ====\n"); err == nil {
		t.Error("output without architecture accepted")
	}
	// the least the script can say: uname, nproc and the end
	hw, err := Parse("==== meshi-inspect: uname ====\nx86_64\n==== meshi-inspect: nproc ====\n4\n==== meshi-inspect: end ====\n")
	if err != nil || hw.CPU.Threads != 4 || hw.CPU.Cores != 4 || hw.Memory != nil || hw.Disks != nil {
		t.Errorf("minimal output: %+v %v", hw, err)
	}
}

func TestScriptSections(t *testing.T) {
	// every section the parser reads is one the script writes
	for _, name := range []string{"id", "uname", "nproc", "lscpu", "cpuinfo", "meminfo", "lsmem", "lsblk", "dmi", "firmware", "net", "bmc", "health", "end"} {
		if !strings.Contains(Script, "section "+name+"\n") {
			t.Errorf("the script has no section %s", name)
		}
	}
	for _, forbidden := range []string{" rm ", ">/dev/sd", "mkfs", "dd ", "reboot", "shutdown", "modprobe", "insmod",
		"dmidecode", "apt", "yum", "dnf", "smartctl -t", "--test", "self-test", "-s on", "ipmitool lan set", "ipmitool user", "chassis"} {
		if strings.Contains(Script, forbidden) {
			t.Errorf("the script contains %q", forbidden)
		}
	}
	// each file of /sys/class/dmi/id the parser reads
	for _, f := range dmiFiles {
		if !strings.Contains(Script, " "+f.file+" ") && !strings.Contains(Script, " "+f.file+";") {
			t.Errorf("the script reads no %s", f.file)
		}
	}
	// every ipmitool, smartctl and nvme call runs under timeout -s KILL,
	// with the limits, and smartctl wakes no disk
	calls := 0
	for _, line := range strings.Split(Script, "\n") {
		for _, tool := range []string{"ipmitool ", "smartctl ", "nvme smart-log"} {
			i := strings.Index(line, tool)
			if i < 0 || strings.Contains(line, "command -v") || strings.Contains(line, "$tool") || strings.Contains(line, "tool=") {
				continue
			}
			calls++
			if !strings.HasSuffix(line[:i], "$(timeout -s KILL 10 ") {
				t.Errorf("a call without the limit: %q", line)
			}
			if !strings.Contains(line, "</dev/null") || !strings.Contains(line, "2>/dev/null") {
				t.Errorf("a call that may read the script or write on its error output: %q", line)
			}
			if tool == "smartctl " && !strings.Contains(line, "smartctl -n standby -H -A ") {
				t.Errorf("a smartctl call that may wake a disk: %q", line)
			}
		}
	}
	if calls != 3 {
		t.Errorf("%d calls of ipmitool, smartctl and nvme, want 3", calls)
	}
	for _, want := range []string{"-ge 60 ]", "-gt 64 ]", "none cap 64"} {
		if !strings.Contains(Script, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
	// the inspection and the acquisition mode run the same script
	if Command != "sh -s" || AcquireCommand != "sh -s -- acquire" || ModeInspect.command() != Command || ModeAcquire.command() != AcquireCommand ||
		Mode(0) != ModeInspect || ModeInspect.timeout() != time.Minute || ModeAcquire.timeout() != 3*time.Minute {
		t.Error("the modes' commands or time limits")
	}
	// and then the look at the disks, with its own time
	if LookTimeout != 75*time.Second || Timeout != 2*time.Minute+15*time.Second || AcquireTimeout != 4*time.Minute+15*time.Second || RescueLookTimeout != 3*time.Minute+15*time.Second {
		t.Error("the time limits with the look at the disks")
	}
	// the limits fit in the acquisition's time: the health budget, a
	// last call, the BMC's call and the rest of the script
	if HealthBudget+2*CallLimit+ModeInspect.timeout() > ModeAcquire.timeout() {
		t.Error("the acquisition mode's limits exceed its time")
	}
}
