// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	umpscripts "github.com/ofzhur/ump/install"

	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// TestRootOnAsUmp: the function that the script asks with is the one of the
// ump that meshi is built with. When it fails, look at what ump changed, and
// take ump's (root.go).
func TestRootOnAsUmp(t *testing.T) {
	if !strings.Contains(umpscripts.Survey, "\n"+rootOn) {
		t.Errorf("ump's install/survey.sh has another root_on than:\n%s", rootOn)
	}
}

// eachShell runs a test with every shell of a server that is installed here,
// with a PATH that holds awk alone, and for busybox its own awk.
func eachShell(t *testing.T, f func(t *testing.T, shell []string, path string)) {
	for _, name := range []string{"sh", "dash", "bash", "busybox"} {
		t.Run(name, func(t *testing.T) {
			sh, err := exec.LookPath(name)
			if err != nil {
				t.Skipf("%s is not installed here", name)
			}
			shell, awk := []string{sh, "-s"}, sh
			switch name {
			case "bash":
				shell = []string{sh, "--posix", "-s"}
			case "busybox":
				shell = []string{sh, "ash", "-s"}
			}
			if name != "busybox" {
				if awk, err = exec.LookPath("awk"); err != nil {
					t.Skip("awk is not installed here")
				}
			}
			path := t.TempDir()
			if err := os.Symlink(awk, filepath.Join(path, "awk")); err != nil {
				t.Fatal(err)
			}
			f(t, shell, path)
		})
	}
}

// askRoot runs the script's section root in shell as a system answers it
// whose /proc/self/mountinfo and /etc/ump-rescue-version are the files of
// these names in dir. It returns what the section says.
func askRoot(t *testing.T, shell []string, path, dir string) string {
	t.Helper()
	section := rootSection
	for _, file := range []string{"/proc/self/mountinfo", "/etc/ump-rescue-version"} {
		if strings.Count(section, file) != 1 {
			t.Fatalf("the section names %s %d times", file, strings.Count(section, file))
		}
		section = strings.Replace(section, file, filepath.Join(dir, filepath.Base(file)), 1)
	}
	cmd := exec.Command(shell[0], shell[1:]...)
	// comment lines after the section: a program that reads its standard
	// input gets one of them
	cmd.Stdin = strings.NewReader("section() { echo; echo \"==== meshi-inspect: $1 ====\"; }\n" + section +
		strings.Repeat("# the rest of the script\n", 8192) + "section end\n")
	cmd.Env = []string{"PATH=" + path, "LC_ALL=C"}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || stderr.Len() > 0 {
		t.Fatalf("the section failed: %v\n%s%s", err, out, stderr.String())
	}
	s := Sections(string(out))
	answer, ok := s["root"]
	if _, ended := s["end"]; !ok || !ended {
		t.Fatalf("the output has no section root, or no end:\n%s", out)
	}
	return strings.TrimSpace(answer)
}

// The mounts of rescue systems: those of Hetzner Cloud as a server of
// December 2026 had them, with other addresses, and of Hetzner's dedicated
// servers as published (2019).
const (
	cloudRescueMounts = "22 31 0:20 / /proc rw,nosuid,nodev,noexec,relatime shared:2 - proc proc rw\n" +
		"24 31 0:7 / /dev rw,relatime shared:7 - devtmpfs udev rw,size=1949280k,nr_inodes=487320,mode=755\n" +
		"26 31 0:23 / /root/.oldroot/nfs ro,noatime shared:10 - nfs [2001:db8::1]:/nfs ro,vers=3,rsize=8192,wsize=8192,namlen=255,hard,nocto,nolock,proto=tcp6\n" +
		"31 2 0:25 / / rw,relatime shared:1 - overlay overlay rw,lowerdir=/nfsroot,upperdir=/ramfs/root,workdir=/ramfs/work,uuid=on\n" +
		"32 31 0:30 / /run rw,nosuid,nodev shared:11 - tmpfs tmpfs rw,size=785952k,nr_inodes=819200,mode=755\n"
	robotRescueMounts = "22 28 0:6 / /dev rw,relatime - devtmpfs udev rw\n" +
		"24 28 0:19 / /root/.oldroot/nfs ro,noatime - nfs 192.0.2.1:/nfs ro,vers=3,nolock,addr=192.0.2.1\n" +
		"28 1 0:20 / / rw,relatime - overlay overlay rw,lowerdir=/nfsroot,upperdir=/ramfs/root,workdir=/ramfs/work\n" +
		"31 28 0:22 / /run rw,nosuid,nodev - tmpfs tmpfs rw,mode=755\n"
	diskBeside = "90 28 9:2 / /mnt rw,relatime - ext4 /dev/md2 rw\n"
)

// TestRootSection: what the section root says of a system, by its mounts:
// "memory" for a rescue system, "disk" for a system that runs from its disk,
// also where that one writes to memory, and "unsure" where it cannot tell. It
// writes nothing, and needs no root.
func TestRootSection(t *testing.T) {
	const image = "etc/ump-rescue-version"
	for name, c := range map[string]struct {
		mounts, file, says string
	}{
		"ext4":                    {mounts: "25 1 8:1 / / rw - ext4 /dev/sda1 rw\n", says: "disk"},
		"LVM":                     {mounts: "25 1 253:0 / / rw,relatime shared:1 - xfs /dev/mapper/vg0-root rw\n", says: "disk"},
		"btrfs":                   {mounts: "25 1 0:30 /@ / rw - btrfs /dev/sda1 rw,subvol=/@\n", says: "disk"},
		"ZFS":                     {mounts: "25 1 0:30 / / rw - zfs rpool/ROOT/debian rw\n", says: "disk"},
		"a rootfs under the disk": {mounts: "1 1 0:2 / / rw - rootfs rootfs rw\n25 1 8:1 / / rw - ext4 /dev/sda1 rw\n", says: "disk"},

		"tmpfs":                  {mounts: "25 1 0:30 / / rw - tmpfs none rw\n", says: "memory"},
		"the initramfs":          {mounts: "1 1 0:2 / / rw - rootfs none rw\n", says: "memory"},
		"over the network":       {mounts: "25 1 0:30 / / rw - nfs 192.0.2.1:/nfsroot rw\n" + diskBeside, says: "memory"},
		"tmpfs with a disk":      {mounts: "25 1 0:30 / / rw - tmpfs none rw\n" + diskBeside, says: "memory"},
		"tmpfs with /usr":        {mounts: "25 1 0:30 / / rw - tmpfs tmpfs rw\n26 25 8:1 /usr /usr ro - ext4 /dev/sda1 ro\n", says: "disk"},
		"tmpfs with /nix":        {mounts: "25 1 0:30 / / rw - tmpfs none rw\n26 25 259:2 /nix /nix rw - ext4 /dev/nvme0n1p2 rw\n", says: "disk"},
		"Hetzner Cloud's rescue": {mounts: cloudRescueMounts, says: "memory"},
		"Robot's rescue":         {mounts: robotRescueMounts, says: "memory"},

		// somebody mounted a disk there: where the overlay writes to is hidden,
		// and could be on that disk
		"Robot's rescue with a disk": {mounts: robotRescueMounts + diskBeside, says: "unsure"},
		"an overlay, upper in memory": {mounts: "25 1 0:30 / / rw - overlay overlay rw,lowerdir=/ro,upperdir=/run/live/rw\n" +
			"26 25 0:31 / /run/live rw - tmpfs tmpfs rw\n" + diskBeside, says: "memory"},
		"an overlay, upper on a disk": {mounts: "25 1 0:30 / / rw - overlay overlay rw,lowerdir=/ro,upperdir=/media/disk/upper\n" +
			"26 25 8:1 / /media/disk rw - ext4 /dev/sda1 rw\n", says: "disk"},
		"an overlay, lower on a disk": {mounts: "25 1 0:30 / / rw - overlay overlayroot rw,lowerdir=/media/root-ro,upperdir=/media/root-rw/overlay\n" +
			"26 25 8:1 / /media/root-ro ro - ext4 /dev/sda1 ro\n27 25 0:31 / /media/root-rw rw - tmpfs tmpfs-root rw\n", says: "disk"},
		"an overlay that writes nowhere": {mounts: "25 1 0:30 / / ro - overlay overlay ro,lowerdir=/a:/b\n", says: "unsure"},
		"aufs":                           {mounts: "28 1 0:20 / / rw,relatime - aufs aufs rw,si=1\n", says: "unsure"},
		"squashfs":                       {mounts: "25 1 7:0 / / ro - squashfs /dev/loop0 ro\n", says: "unsure"},

		"ump's image with a disk": {mounts: robotRescueMounts + diskBeside, file: image, says: "memory"},
		"ump's image on a disk":   {mounts: "25 1 8:1 / / rw - ext4 /dev/sda1 rw\n", file: image, says: "disk"},

		"no / among the mounts": {mounts: "22 28 0:6 / /dev rw,relatime - devtmpfs udev rw\n", says: "unsure"},
		"no such file":          {says: "unsure"},
	} {
		t.Run(name, func(t *testing.T) {
			eachShell(t, func(t *testing.T, shell []string, path string) {
				dir := t.TempDir()
				if c.mounts != "" {
					if err := os.WriteFile(filepath.Join(dir, "mountinfo"), []byte(c.mounts), 0o400); err != nil {
						t.Fatal(err)
					}
				}
				if c.file != "" {
					if err := os.WriteFile(filepath.Join(dir, filepath.Base(c.file)), []byte("2026.12.16\n"), 0o400); err != nil {
						t.Fatal(err)
					}
				}
				before := tree(t, dir)
				if says := askRoot(t, shell, path, dir); says != c.says {
					t.Errorf("the section says %q, want %q", says, c.says)
				}
				if after := tree(t, dir); after != before {
					t.Errorf("the section changed the files\nfrom %s\nto   %s", before, after)
				}
			})
		})
	}
	t.Run("no awk", func(t *testing.T) {
		eachShell(t, func(t *testing.T, shell []string, path string) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "mountinfo"), []byte(robotRescueMounts), 0o400); err != nil {
				t.Fatal(err)
			}
			if shell[1] == "ash" {
				t.Skip("busybox finds its own awk without a PATH")
			}
			if says := askRoot(t, shell, t.TempDir(), dir); says != "unsure" {
				t.Errorf("without awk the section says %q", says)
			}
		})
	})
}

// tree is what a folder holds, with sizes, modes and times.
func tree(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		i, err := d.Info()
		if err != nil {
			return err
		}
		b.WriteString(fs.FormatFileInfo(i) + " " + i.ModTime().String() + "; ")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// TestParseRootSection: what the section root says is in Readings.InMemory and
// Readings.InMemoryUnknown, and the rest of the output parses with it as without it.
// A recording from before the section says neither.
func TestParseRootSection(t *testing.T) {
	old, oldReadings, err := parse(inspecttest.AcquireCloudVM)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(inspecttest.AcquireCloudVM, "meshi-inspect: root") || oldReadings.InMemory || oldReadings.InMemoryUnknown {
		t.Fatalf("a recording without the section: %+v", oldReadings)
	}
	for name, c := range map[string]struct {
		output           string
		inMemory, unsure bool
	}{
		"memory": {inspecttest.AcquireCloudRescue, true, false},
		"disk":   {inspecttest.AcquireCloudDisk, false, false},
		"unsure": {inspecttest.AcquireCloudUnsure, false, true},
	} {
		if !strings.Contains(c.output, "meshi-inspect: root") {
			t.Fatalf("%s: the recording has no section root", name)
		}
		hw, readings, err := parse(c.output)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want := oldReadings
		want.InMemory, want.InMemoryUnknown = c.inMemory, c.unsure
		if readings != want {
			t.Errorf("%s: readings %+v, want %+v", name, readings, want)
		}
		if !reflect.DeepEqual(hw, old) {
			t.Errorf("%s: hardware %+v, want %+v", name, hw, old)
		}
	}
}
