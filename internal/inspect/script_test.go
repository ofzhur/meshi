// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// shellBox is a place to run the acquisition mode's sections under
// /bin/sh: bin holds stubs of lsblk, smartctl, nvme and ipmitool and
// links to the system's timeout, date, sleep and cat, and is the shell's
// whole PATH; the stubs write what they were called with to log.
type shellBox struct {
	t        *testing.T
	dir, bin string
	log      string
}

func newShellBox(t *testing.T) *shellBox {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	dir := t.TempDir()
	b := &shellBox{t: t, dir: dir, bin: filepath.Join(dir, "bin"), log: filepath.Join(dir, "calls.log")}
	if err := os.Mkdir(b.bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"timeout", "date", "sleep", "cat"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("no %s on this machine", tool)
		}
		b.link(tool, path)
	}
	if out, err := exec.Command(filepath.Join(b.bin, "date"), "+%N").Output(); err != nil || strings.Contains(string(out), "N") {
		t.Skip("date has no +%N")
	}
	return b
}

func (b *shellBox) link(name, path string) {
	b.t.Helper()
	if err := os.Symlink(path, filepath.Join(b.bin, name)); err != nil {
		b.t.Fatal(err)
	}
}

// stub writes a tool that logs its start ("<seconds> <name> <args>", and
// "stdin <line>" when its standard input has a line), then runs body.
func (b *shellBox) stub(name, body string) {
	b.t.Helper()
	script := "#!/bin/sh\necho \"$(date +%s.%N) " + name + " $*\" >>'" + b.log + "'\n" +
		"if IFS= read -r line; then echo \"stdin $line\" >>'" + b.log + "'; fi\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(b.bin, name), []byte(script), 0o755); err != nil {
		b.t.Fatal(err)
	}
}

// call is a stub's call: when it started, and what it was asked.
type call struct {
	at   float64
	what string
}

// calls are the stubs' calls, and the lines of a standard input that was
// not /dev/null.
func (b *shellBox) calls() ([]call, []string) {
	b.t.Helper()
	raw, err := os.ReadFile(b.log)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		b.t.Fatal(err)
	}
	var calls []call
	var stdin []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.HasPrefix(line, "stdin ") {
			stdin = append(stdin, line)
			continue
		}
		at, what, _ := strings.Cut(line, " ")
		f, err := strconv.ParseFloat(at, 64)
		if err != nil {
			b.t.Fatalf("log line %q", line)
		}
		calls = append(calls, call{at: f, what: what})
	}
	return calls, stdin
}

// run runs the acquisition sections built with l, as the script would
// with uid and these places of a BMC, with the sections on the shell's
// standard input (sh -s) as an acquisition sends them; it returns their
// sections, the time it started and how long it took.
func (b *shellBox) run(l limits, uid, devices, entries string) (map[string]string, time.Time, time.Duration) {
	b.t.Helper()
	var head string
	for _, line := range strings.Split(scriptHead, "\n") {
		if strings.HasPrefix(line, "section()") {
			head = line + "\n"
		}
	}
	head += "uid=" + uid + "\nipmi_devices='" + devices + "'\ndmi_entries='" + entries + "'\n"
	cmd := exec.Command("/bin/sh", "-s")
	// comment lines after the sections, more than a shell reads ahead:
	// a call that reads its standard input gets one of them
	pad := strings.Repeat("# the rest of the script\n", 8192)
	cmd.Stdin = strings.NewReader(head + acquireSections(l) + pad + "section end\n")
	cmd.Env = []string{"PATH=" + b.bin, "LC_ALL=C"}
	start := time.Now()
	out, err := cmd.Output()
	took := time.Since(start)
	if err != nil {
		b.t.Fatalf("the sections failed: %v\n%s", err, out)
	}
	s := Sections(string(out))
	if _, ok := s["end"]; !ok {
		b.t.Fatalf("the sections did not end:\n%s", out)
	}
	return s, start, took
}

// TestAcquireSectionsInShell runs the acquisition mode's sections, built
// with a 1 s call limit and a 3 s health budget, under /bin/sh with stub
// tools: a smartctl that never returns is killed and reads "timed out",
// no check starts after the budget, the section ends in time, and no
// call reads the script.
func TestAcquireSectionsInShell(t *testing.T) {
	b := newShellBox(t)
	l := limits{call: time.Second, budget: 3 * time.Second, disks: 6}
	b.stub("lsblk", `printf '%s\n' "sda disk 1000" "loop0 loop 1000" "sdb disk 1000" "zram0 disk 1000" "sr0 rom 1000" "sdc disk 1000" \
  "sdd disk 1000" "md0 raid1 1000" "sde disk 1000" "sdf disk 1000" "sdg disk 1000" "sdh disk 1000" "sdz disk 0"`)
	b.stub("smartctl", `case "$*" in
*/dev/sda)
  echo "=== START OF READ SMART DATA SECTION ==="
  echo "SMART overall-health self-assessment test result: PASSED"
  echo "  5 Reallocated_Sector_Ct   0x0033   100   100   010    Pre-fail  Always       -       0"
  exit 0 ;;
esac
exec sleep 30`)
	b.stub("nvme", "exit 0")
	b.stub("ipmitool", `printf '%s\n' "Set in Progress         : Set Complete" "IP Address Source       : Static Address" \
  "IP Address              : 192.0.2.9" "Subnet Mask             : 255.255.255.0" "MAC Address             : 00:00:5E:00:53:A9" \
  "Default Gateway IP      : 192.0.2.1"`)
	device := filepath.Join(b.dir, "ipmi0")
	if err := os.WriteFile(device, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	entries := filepath.Join(b.dir, "entries")
	if err := os.Mkdir(entries, 0o755); err != nil {
		t.Fatal(err)
	}

	s, start, took := b.run(l, "0", filepath.Join(b.dir, "no-ipmi")+" "+device, entries)
	if bmc := ParseBMC(s["bmc"]); !reflect.DeepEqual(bmc, &v1alpha1.HostBMC{Present: "yes", MAC: "00:00:5e:00:53:a9", IPv4: "192.0.2.9"}) {
		t.Errorf("bmc %+v", bmc)
	}
	for _, cut := range []string{"Source", "Subnet", "Gateway", "Set in Progress", "Reallocated"} {
		if strings.Contains(s["bmc"]+s["health"], cut) {
			t.Errorf("a line with %q was kept:\n%s%s", cut, s["bmc"], s["health"])
		}
	}
	health := ParseHealth(s["health"])
	if h, m := health.Of("sda"); h != "ok" || m != "smartctl: PASSED" {
		t.Errorf("sda: %s: %s", h, m)
	}
	for _, name := range []string{"sdb", "sdc"} {
		if h, m := health.Of(name); h != "unknown" || m != "timed out" {
			t.Errorf("%s: %s: %s, want unknown: timed out", name, h, m)
		}
	}
	// sdd starts just before the budget or not at all; the next ones
	// never start
	if h, m := health.Of("sdd"); h != "unknown" || (m != "timed out" && m != "the health budget ran out") {
		t.Errorf("sdd: %s: %s", h, m)
	}
	for _, name := range []string{"sde", "sdf"} {
		if h, m := health.Of(name); h != "unknown" || m != "the health budget ran out" {
			t.Errorf("%s: %s: %s, want unknown: the health budget ran out", name, h, m)
		}
	}
	for _, name := range []string{"sdg", "sdh"} {
		if h, m := health.Of(name); h != "unknown" || m != "more than 6 disks" {
			t.Errorf("%s: %s: %s, want unknown: more than 6 disks", name, h, m)
		}
	}
	if len(health.Disks) != 8 {
		t.Errorf("health of %d devices, want the 8 whole disks: %v", len(health.Disks), health.Disks)
	}
	calls, stdin := b.calls()
	if len(stdin) > 0 {
		t.Errorf("calls read the script: %q", stdin)
	}
	smartctl := 0
	budgetEnd := float64(start.Add(l.budget).UnixNano()) / 1e9
	for _, c := range calls {
		switch {
		case strings.HasPrefix(c.what, "smartctl "):
			smartctl++
			if !strings.HasPrefix(c.what, "smartctl -n standby -H -A /dev/sd") {
				t.Errorf("call %q", c.what)
			}
			if c.at > budgetEnd+0.5 {
				t.Errorf("%q started %.2fs after the budget", c.what, c.at-budgetEnd)
			}
		case c.what == "ipmitool lan print", strings.HasPrefix(c.what, "lsblk "):
		default:
			t.Errorf("call %q", c.what)
		}
	}
	if smartctl < 3 || smartctl > 4 {
		t.Errorf("%d smartctl calls, want sda's and those of 2 or 3 disks within the budget", smartctl)
	}
	if limit := l.budget + l.call + 1500*time.Millisecond; took > limit {
		t.Errorf("the sections took %s, more than %s", took, limit)
	}
}

// TestAcquireSectionsWithoutTools: nvme where smartctl is missing; the
// BMC's presence by its SMBIOS entry or none; nothing for another login
// user than root; no call without timeout.
func TestAcquireSectionsWithoutTools(t *testing.T) {
	l := limits{call: time.Second, budget: 3 * time.Second, disks: 64}
	setup := func(t *testing.T) (*shellBox, string) {
		b := newShellBox(t)
		b.stub("lsblk", `printf '%s\n' "nvme0n1 disk 1000" "sda disk 1000"`)
		b.stub("nvme", `echo "Smart Log for NVME device:nvme0n1 namespace-id:ffffffff"
echo "critical_warning                        : 0"
echo "temperature                             : 35 C"`)
		b.stub("ipmitool", "exit 0")
		entries := filepath.Join(b.dir, "entries")
		if err := os.Mkdir(entries, 0o755); err != nil {
			t.Fatal(err)
		}
		return b, entries
	}

	t.Run("nvme, no smartctl, no BMC", func(t *testing.T) {
		b, entries := setup(t)
		if err := os.WriteFile(filepath.Join(entries, "0-0"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		s, _, _ := b.run(l, "0", filepath.Join(b.dir, "no-ipmi"), entries)
		if bmc := ParseBMC(s["bmc"]); !reflect.DeepEqual(bmc, &v1alpha1.HostBMC{Present: "no"}) {
			t.Errorf("bmc %+v", bmc)
		}
		health := ParseHealth(s["health"])
		if h, m := health.Of("nvme0n1"); h != "ok" || m != "nvme smart-log: no critical warning" {
			t.Errorf("nvme0n1: %s: %s", h, m)
		}
		if h, m := health.Of("sda"); h != "unknown" || m != "smartctl missing" {
			t.Errorf("sda: %s: %s", h, m)
		}
		calls, stdin := b.calls()
		if len(stdin) > 0 || len(calls) != 2 || calls[1].what != "nvme smart-log /dev/nvme0n1" {
			t.Errorf("calls %+v, stdin %q", calls, stdin)
		}
	})

	t.Run("an SMBIOS IPMI entry, no device", func(t *testing.T) {
		b, entries := setup(t)
		if err := os.WriteFile(filepath.Join(entries, "38-0"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		s, _, _ := b.run(l, "0", filepath.Join(b.dir, "no-ipmi"), entries)
		if bmc := ParseBMC(s["bmc"]); !reflect.DeepEqual(bmc, &v1alpha1.HostBMC{Present: "yes"}) {
			t.Errorf("bmc %+v", bmc)
		}
		calls, _ := b.calls()
		for _, c := range calls {
			if strings.HasPrefix(c.what, "ipmitool") {
				t.Error("ipmitool ran without an IPMI device")
			}
		}
	})

	t.Run("no SMBIOS entries to tell", func(t *testing.T) {
		b, _ := setup(t)
		s, _, _ := b.run(l, "0", filepath.Join(b.dir, "no-ipmi"), filepath.Join(b.dir, "no-entries"))
		if bmc := ParseBMC(s["bmc"]); !reflect.DeepEqual(bmc, &v1alpha1.HostBMC{Present: "unknown"}) {
			t.Errorf("bmc %+v", bmc)
		}
	})

	t.Run("not root", func(t *testing.T) {
		b, entries := setup(t)
		s, _, _ := b.run(l, "1000", filepath.Join(b.dir, "no-ipmi"), entries)
		if strings.TrimSpace(s["bmc"]) != "skipped notroot" || strings.TrimSpace(s["health"]) != "skipped notroot" {
			t.Errorf("sections %q %q", s["bmc"], s["health"])
		}
		if calls, _ := b.calls(); len(calls) != 0 {
			t.Errorf("calls %+v", calls)
		}
	})

	t.Run("no timeout", func(t *testing.T) {
		b, entries := setup(t)
		if err := os.Remove(filepath.Join(b.bin, "timeout")); err != nil {
			t.Fatal(err)
		}
		device := filepath.Join(b.dir, "ipmi0")
		if err := os.WriteFile(device, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		s, _, _ := b.run(l, "0", device, entries)
		if bmc := ParseBMC(s["bmc"]); !reflect.DeepEqual(bmc, &v1alpha1.HostBMC{Present: "yes"}) {
			t.Errorf("bmc %+v", bmc)
		}
		if h, m := ParseHealth(s["health"]).Of("sda"); h != "unknown" || m != "timeout or date +%s missing, so no check ran" {
			t.Errorf("sda: %s: %s", h, m)
		}
		if calls, _ := b.calls(); len(calls) != 0 {
			t.Errorf("calls %+v", calls)
		}
	})
}

// TestAcquireSectionsBrokenSmartctl: a smartctl that cannot start or
// dies by a signal is no answer, not a failing disk, though bit 3 of its
// status is set; one that says the disk is failing still says so.
func TestAcquireSectionsBrokenSmartctl(t *testing.T) {
	b := newShellBox(t)
	l := limits{call: 5 * time.Second, budget: 10 * time.Second, disks: 64}
	b.stub("lsblk", `printf '%s\n' "sda disk 1000" "sdb disk 1000" "sdc disk 1000" "sdd disk 1000"`)
	b.stub("smartctl", `case "$*" in
*/dev/sda) echo "smartctl: error while loading shared libraries" >&2; exit 127 ;;
*/dev/sdb) ulimit -c 0 2>/dev/null; kill -s SEGV $$ ;;
*/dev/sdc) exit 126 ;;
*/dev/sdd)
  echo "SMART overall-health self-assessment test result: FAILED!"
  exit 24 ;;
esac`)
	s, _, _ := b.run(l, "0", filepath.Join(b.dir, "no-ipmi"), filepath.Join(b.dir, "no-entries"))
	health := ParseHealth(s["health"])
	for name, want := range map[string]string{
		"sda": "unknown: no answer (exit status 127)",
		"sdb": "unknown: no answer (exit status 139)",
		"sdc": "unknown: no answer (exit status 126)",
		"sdd": "failed: SMART overall-health: FAILED",
	} {
		if h, m := health.Of(name); h+": "+m != want {
			t.Errorf("%s: %s: %s, want %s\n%s", name, h, m, want, s["health"])
		}
	}
}

// TestInspectModeRunsNoChecks runs the whole script under /bin/sh as
// root with stub tools: an inspection (no argument) calls no smartctl,
// nvme or ipmitool and has no bmc or health section, while the
// acquisition mode, on the same machine, calls them.
func TestInspectModeRunsNoChecks(t *testing.T) {
	const pathLine = "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	const ipmiLine = "ipmi_devices='/dev/ipmi0 /dev/ipmi/0 /dev/ipmidev/0'"
	src := script(limits{call: time.Second, budget: 3 * time.Second, disks: 4})
	if !strings.Contains(src, pathLine) || !strings.Contains(src, ipmiLine) {
		t.Fatalf("the script's head changed; update this test:\n%s", scriptHead)
	}
	for _, mode := range []string{"inspect", "acquire"} {
		t.Run(mode, func(t *testing.T) {
			b := newShellBox(t)
			b.stub("id", "echo 0")
			b.stub("lsblk", `printf '%s\n' "sda disk 1000" "nvme0n1 disk 1000"`)
			b.stub("smartctl", `echo "SMART overall-health self-assessment test result: PASSED"`)
			b.stub("nvme", "exit 0")
			b.stub("ipmitool", `echo "MAC Address             : 00:00:5E:00:53:A9"`)
			device := filepath.Join(b.dir, "ipmi0")
			if err := os.WriteFile(device, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			s := strings.Replace(src, pathLine, "PATH="+b.bin, 1)
			s = strings.Replace(s, ipmiLine, "ipmi_devices='"+device+"'", 1)
			args := []string{"-s", "--"}
			if mode == "acquire" {
				args = append(args, "acquire")
			}
			cmd := exec.Command("/bin/sh", args...)
			cmd.Stdin = strings.NewReader(s)
			cmd.Env = []string{"PATH=" + b.bin, "LC_ALL=C"}
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("the script failed: %v\n%s", err, out)
			}
			sections := Sections(string(out))
			if _, ok := sections["end"]; !ok {
				t.Fatalf("the script did not end:\n%s", out)
			}
			if _, ok := sections["root"]; !ok {
				t.Errorf("the script has no section root:\n%s", out)
			}
			_, hasBMC := sections["bmc"]
			_, hasHealth := sections["health"]
			calls, _ := b.calls()
			checks := 0
			for _, c := range calls {
				for _, tool := range []string{"smartctl ", "nvme ", "ipmitool "} {
					if strings.HasPrefix(c.what, tool) {
						checks++
						if mode == "inspect" {
							t.Errorf("an inspection called %q", c.what)
						}
					}
				}
			}
			switch mode {
			case "inspect":
				if hasBMC || hasHealth {
					t.Errorf("an inspection has a bmc or health section:\n%s", out)
				}
			case "acquire":
				if !hasBMC || !hasHealth || checks < 3 {
					t.Errorf("the acquisition mode made %d checks, want ipmitool and smartctl for both disks:\n%s", checks, out)
				}
			}
		})
	}
}
