// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"reflect"
	"strings"
	"testing"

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
}

func summarize(hw *v1alpha1.HostHardware) summary {
	s := summary{Arch: hw.Arch, CPU: hw.CPU, NICs: hw.NICs, Source: hw.Source, Collect: hw.CollectedAt != nil}
	if hw.Memory != nil {
		s.Memory = hw.Memory.Value()
	}
	for _, d := range hw.Disks {
		s.Disks = append(s.Disks, strings.Join([]string{d.Name, d.Type, d.Size.String(), d.Model, d.Serial}, " "))
	}
	return s
}

func TestParseRecordings(t *testing.T) {
	for _, tc := range []struct {
		name   string
		output string
		want   summary
	}{
		{"amd", inspecttest.AMDRyzenNVMe, summary{
			Arch: "amd64", Source: "ssh",
			CPU:    v1alpha1.HostCPU{Model: "AMD Ryzen 5 3600 6-Core Processor", Cores: 6, Threads: 12},
			Memory: 64 << 30,
			Disks: []string{
				"nvme0n1 nvme 512110190592 SAMSUNG MZVL2512HCJQ-00B00 S675NX0T100001",
				"nvme1n1 nvme 512110190592 SAMSUNG MZVL2512HCJQ-00B00 S675NX0T100002",
			},
			NICs: []v1alpha1.HostNIC{{Name: "enp35s0", MAC: "00:00:5e:00:53:11", SpeedMbps: 1000}},
		}},
		{"intel", inspecttest.IntelSATAHDD, summary{
			Arch: "amd64", Source: "ssh",
			CPU:    v1alpha1.HostCPU{Model: "Intel Xeon CPU E3-1275 v6 @ 3.80GHz", Cores: 4, Threads: 8},
			Memory: 65859040 * 1024,
			Disks: []string{
				"sda ssd 480103981056 SAMSUNG MZ7LM480HMHQ-00005 S2UJNX0J200001",
				"sdb hdd 4000787030016 HGST HUS726040ALA610 K4K2X001",
			},
			NICs: []v1alpha1.HostNIC{{Name: "eno1", MAC: "00:00:5e:00:53:21", SpeedMbps: 1000}, {Name: "eno2", MAC: "00:00:5e:00:53:22"}},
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
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hw, err := Parse(tc.output)
			if err != nil {
				t.Fatal(err)
			}
			if got := summarize(hw); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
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
	for _, name := range []string{"uname", "nproc", "lscpu", "cpuinfo", "meminfo", "lsmem", "lsblk", "net", "end"} {
		if !strings.Contains(Script, "section "+name+"\n") {
			t.Errorf("the script has no section %s", name)
		}
	}
	for _, forbidden := range []string{" rm ", ">/dev/sd", "mkfs", "dd ", "reboot", "shutdown"} {
		if strings.Contains(Script, forbidden) {
			t.Errorf("the script contains %q", forbidden)
		}
	}
}
