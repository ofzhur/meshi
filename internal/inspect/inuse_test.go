// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// answering is a session whose system answers each command line with answer.
type answering struct {
	answer   func(command string) (string, error)
	commands []string
	stdin    string
}

func (s *answering) Run(_ context.Context, command string, stdin io.Reader, stdout, _ io.Writer) (int, error) {
	s.commands = append(s.commands, command)
	in, _ := io.ReadAll(stdin)
	s.stdin = string(in)
	out, err := s.answer(command)
	_, _ = io.WriteString(stdout, out)
	return 0, err
}

// TestDiskUseCommands: what each call runs, and that the answers' lines are read
// as they are meant. An answer without its last line says nothing.
func TestDiskUseCommands(t *testing.T) {
	answer := inspecttest.DiskUseAnswer(
		[]string{UseMount, "/dev/mapper/vg0-data", "ext4", `/mnt/old\040data`},
		[]string{UseHidden, "/dev/sda1", "xfs"},
		[]string{UseSwap, "/dev/sdb2"},
		[]string{UseSync, "/dev/md0", "resync"},
		[]string{UseWrite, "/dev/md1"},
		[]string{UseOpen, "/dev/sdb", "e2fsck ", "4711"},
		[]string{UsePool, "tank"},
		[]string{"unclean", "/dev/sda2", "5d1c3f6e0b7a4e529c5df05b8d1a2e34"},
	)
	s := &answering{answer: func(string) (string, error) { return "motd\n" + answer, nil }}
	used, err := LookAtDiskUse(t.Context(), s, false)
	if err != nil {
		t.Fatal(err)
	}
	var says []string
	for _, use := range used.By {
		says = append(says, use.String())
	}
	if want := []string{
		"/dev/mapper/vg0-data is mounted at /mnt/old data (ext4)",
		"the file system on /dev/sda1 (xfs) is still in use, although it is mounted nowhere",
		"the system swaps to /dev/sdb2",
		"/dev/md0 is being worked on (resync)",
		"something writes to /dev/md1",
		"e2fsck (process 4711) has /dev/sdb open for writing",
		"the ZFS pool tank is imported",
	}; !slices.Equal(says, want) {
		t.Errorf("it says %q", says)
	}
	if want := []Unclean{{Device: "/dev/sda2", UUID: "5d1c3f6e-0b7a-4e52-9c5d-f05b8d1a2e34"}}; !slices.Equal(used.Unclean, want) {
		t.Errorf("not unmounted cleanly: %+v", used.Unclean)
	}

	s.answer = func(string) (string, error) { return inspecttest.DiskUseAnswer(), nil }
	if used, err := LookAtDiskUse(t.Context(), s, true); err != nil || len(used.By) != 0 || len(used.Unclean) != 0 {
		t.Errorf("disks that nothing uses: %+v, %v", used, err)
	}
	if err := ReleaseDisks(t.Context(), s); err != nil {
		t.Error(err)
	}
	if want := []string{DiskUseCommand, HoldDisksCommand, ReleaseDisksCommand}; !slices.Equal(s.commands, want) || s.stdin != diskUseScript {
		t.Errorf("it ran %q", s.commands)
	}
	for _, command := range s.commands {
		if !inspecttest.AsksDiskUse(command) {
			t.Errorf("the tests' servers do not answer %q", command)
		}
	}

	for name, cut := range map[string]string{
		"nothing": "", "no last line": strings.TrimSuffix(answer, inspecttest.DiskUseAnswer()), "another text": "sh: not found\n", "a field too few": "meshi-disks\tend\t\t\n",
		"too long": strings.Repeat("x", maxDiskUse) + "\n" + answer,
	} {
		s.answer = func(string) (string, error) { return cut, nil }
		if used, err := LookAtDiskUse(t.Context(), s, false); err == nil {
			t.Errorf("%s: read as %+v", name, used)
		}
		if err := ReleaseDisks(t.Context(), s); err == nil {
			t.Errorf("%s: taken for a release", name)
		}
	}
	lost := errors.New("the connection ended")
	s.answer = func(string) (string, error) { return answer, lost }
	if _, err := LookAtDiskUse(t.Context(), s, false); !errors.Is(err, lost) {
		t.Errorf("a connection that ended: %v", err)
	}
}

// TestDiskUseSecrets: an answer that holds a password of the server is dropped,
// also where the kernel wrote it with escapes, and what the server says of itself
// comes on one line, and short.
func TestDiskUseSecrets(t *testing.T) {
	const password = "correct horse"
	for _, at := range []string{"/mnt/correct horse", `/mnt/correct\040horse`} {
		s := &answering{answer: func(string) (string, error) {
			return inspecttest.DiskUseAnswer([]string{UseMount, "/dev/sda1", "ext4", at}), nil
		}}
		if used, err := LookAtDiskUse(t.Context(), s, false, "", password); !errors.Is(err, ErrPasswordInAnswer) || strings.Contains(err.Error(), password) || used != nil {
			t.Errorf("%s: %+v, %v", at, used, err)
		}
	}
	long := &answering{answer: func(string) (string, error) {
		return inspecttest.DiskUseAnswer([]string{UseMount, "/dev/sda1", "ext4\x1b[2J", "/mnt/" + strings.Repeat("a", 500) + `\012`}), nil
	}}
	used, err := LookAtDiskUse(t.Context(), long, false)
	if err != nil {
		t.Fatal(err)
	}
	if say := used.By[0].String(); len(say) > 2*maxDiskUseField || strings.ContainsAny(say, "\x1b\n") {
		t.Errorf("it says %q", say)
	}
}

// diskBox is a place with the files of the kernel and the devices that
// diskUseScript reads: the script runs with their paths in it.
type diskBox struct {
	t    *testing.T
	root string
	// tools are programs of the system that the script finds others for, by name.
	tools map[string]string
	// files is what ls says of the files that processes have open (opens).
	files string
}

func newDiskBox(t *testing.T) *diskBox {
	b := &diskBox{t: t, root: t.TempDir(), tools: map[string]string{}}
	for _, dir := range []string{"proc", "sys/class/block", "sys/dev/block", "dev", "run"} {
		if err := os.MkdirAll(filepath.Join(b.root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

func (b *diskBox) write(name, text string) {
	b.t.Helper()
	name = filepath.Join(b.root, name)
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
		b.t.Fatal(err)
	}
}

// block adds a block device of this kernel name and number, with first in its
// first bytes, and holders on it.
func (b *diskBox) block(name, number string, first []byte, holders ...string) {
	b.t.Helper()
	b.write("dev/"+strings.ReplaceAll(name, "!", "/"), string(first))
	b.write("sys/class/block/"+name+"/dev", number+"\n")
	for _, h := range holders {
		b.write("sys/class/block/"+name+"/holders/"+h, "")
	}
	if err := os.Symlink("../../devices/virtual/block/"+name, filepath.Join(b.root, "sys/dev/block", number)); err != nil {
		b.t.Fatal(err)
	}
}

// loop has a loop device, and its partition where part names one, stand for the
// file at behind, as losetup does; the partition's place in /sys is in its disk's.
func (b *diskBox) loop(name, number, behind, part, partNumber string) {
	b.t.Helper()
	b.block(name, number, nil)
	b.write("sys/class/block/"+name+"/loop/backing_file", behind+"\n")
	if part == "" {
		return
	}
	b.block(part, partNumber, nil)
	at := filepath.Join(b.root, "sys/class/block")
	if err := errors.Join(os.Rename(filepath.Join(at, part), filepath.Join(at, name, part)), os.Symlink(filepath.Join(name, part), filepath.Join(at, part))); err != nil {
		b.t.Fatal(err)
	}
}

// opens has a process have a file open, for which ls says mode: a link from its
// /proc/PID/fd to the file, which shows as path there.
func (b *diskBox) opens(pid, comm, fd, mode, path, file string) {
	b.t.Helper()
	b.write("proc/"+pid+"/comm", comm+"\n")
	dir := filepath.Join(b.root, "proc", pid, "fd")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(b.root, file), filepath.Join(dir, fd)); err != nil {
		b.t.Fatal(err)
	}
	b.files += fmt.Sprintf("%s:\ntotal 0\n%s------ 1 root root 64 Dec 25 10:00 %s -> %s\n\n", dir, mode, fd, path)
	b.write("open-files", b.files)
	b.tool("ls", `case $1 in
-l) cat "`+b.root+`/open-files" ;;
-ldnL) command ls "$@" >/dev/null || exit
  if [ -f "`+b.root+`/numbers/${2##*/}" ]; then echo "brw-rw---- 1 0 6 $(cat "`+b.root+`/numbers/${2##*/}") Dec 25 10:00 $2"; else command ls "$@"; fi ;;
*) command ls "$@" ;;
esac`)
}

// tool has the script run body for a program: as a function of the shell, for
// busybox prefers programs of its own to those of a PATH.
func (b *diskBox) tool(name, body string) { b.tools[name] = body }

// run runs the script in shell with this command's argument.
func (b *diskBox) run(shell []string, command string) *DisksUsed {
	b.t.Helper()
	script := diskUseScript
	for _, r := range [][2]string{
		{"/proc/", b.root + "/proc/"}, {"/sys/", b.root + "/sys/"}, {"held=/run/", "held=" + b.root + "/run/"},
		{`dd if="$1"`, `dd if="` + b.root + `$1"`}, {`readlink -f "$1"`, `readlink -f "` + b.root + `${1#"` + b.root + `"}"`},
		{`[ -b "$at" ]`, `[ -f "$at" ]`}, {`[ -b "$behind" ]`, `[ -f "` + b.root + `$behind" ]`},
	} {
		if !strings.Contains(script, r[0]) {
			b.t.Fatalf("the script has no %q", r[0])
		}
		script = strings.ReplaceAll(script, r[0], r[1])
	}
	for name, body := range b.tools {
		script = name + "() (\n" + body + "\n)\n" + script
	}
	_, argument, _ := strings.Cut(command, " -- ")
	cmd := exec.Command(shell[0], append(slices.Clone(shell[1:]), "--", argument)...)
	cmd.Stdin = strings.NewReader(script)
	var said strings.Builder
	cmd.Stderr = &said
	out, err := cmd.Output()
	if err != nil || said.Len() > 0 {
		b.t.Fatalf("the script failed: %v\n%s\n%s", err, out, said.String())
	}
	used, err := parseDiskUse(string(out))
	if err != nil {
		b.t.Fatalf("%v:\n%s", err, out)
	}
	return used
}

func (u *DisksUsed) texts() []string {
	var out []string
	for _, use := range u.By {
		out = append(out, use.String())
	}
	slices.Sort(out)
	return out
}

// ext4 is the start of an ext4 file system with this state and these
// incompatible features, xfs and btrfs those of theirs.
func ext4(state uint16, incompat uint32) []byte {
	b := make([]byte, 2048)
	binary.LittleEndian.PutUint16(b[1080:], 0xef53)
	binary.LittleEndian.PutUint16(b[1082:], state)
	binary.LittleEndian.PutUint32(b[1120:], incompat)
	copy(b[1128:], fsUUID("e4"))
	return b
}

func xfs() []byte {
	b := make([]byte, 512)
	copy(b, "XFSB")
	copy(b[32:], fsUUID("f5"))
	return b
}

func btrfs(logRoot uint64) []byte {
	b := make([]byte, 65536+4096)
	copy(b[65536+32:], fsUUID("b7"))
	copy(b[65536+64:], "_BHRfS_M")
	binary.LittleEndian.PutUint64(b[65536+96:], logRoot)
	return b
}

func fsUUID(first string) []byte {
	b, _ := hex.DecodeString(first + "1c3f6e0b7a4e529c5df05b8d1a2e34")
	return b
}

// posixShells are the shells that are installed here of those that a rescue
// system may have as sh.
func posixShells(t *testing.T, f func(t *testing.T, shell []string)) {
	for name, args := range map[string][]string{"sh": {"-s"}, "dash": {"-s"}, "bash": {"--posix", "-s"}, "busybox": {"ash", "-s"}} {
		t.Run(name, func(t *testing.T) {
			sh, err := exec.LookPath(name)
			if err != nil {
				t.Skipf("%s is not installed here", name)
			}
			f(t, append([]string{sh}, args...))
		})
	}
}

// TestDiskUseScript: what the script finds in what the kernel says of itself. The
// rescue system's own memory disks, images and network disks are none of the
// server's, nor is a file system that is mounted read-only, or an array that is
// at rest. A loop device is what is behind it, and a program's open device is
// known by its number, whatever path that has in a chroot.
func TestDiskUseScript(t *testing.T) {
	const own = "22 1 0:2 / / rw - rootfs rootfs rw\n" +
		"31 22 7:0 / /run/image ro - squashfs /dev/loop0 ro\n" +
		"32 22 0:25 / /nfs rw - nfs 192.0.2.1:/nfs rw,vers=3\n" +
		"33 22 43:0 / /nbd rw - ext4 /dev/nbd0 rw\n" +
		"34 22 1:0 / /ram rw - ext4 /dev/ram0 rw\n"
	posixShells(t, func(t *testing.T, shell []string) {
		for name, tc := range map[string]struct {
			with    func(*diskBox)
			by      []string
			unclean []string
		}{
			"nothing": {with: func(b *diskBox) {
				b.write("proc/swaps", "Filename Type Size Used Priority\n")
				b.write("sys/class/block/md0/md/sync_action", "idle\n")
				b.write("sys/class/block/md0/md/array_state", "clean\n")
				b.block("sda1", "8:1", ext4(1, 0x2c2))
				b.block("sdb1", "8:17", btrfs(0))
			}},
			"mounted": {with: func(b *diskBox) {
				b.block("sda1", "8:1", ext4(0, 0x2c6))
				b.block("dm-0", "254:0", nil)
				b.write("sys/class/block/dm-0/dm/name", "vg0-data\n")
				b.block("cciss!c0d0p1", "104:1", nil)
				b.write("proc/1/mountinfo", own+
					"40 22 8:1 / /mnt ro,relatime - ext4 /dev/sda1 rw\n"+
					"41 22 254:0 / /mnt/old\\040data rw - xfs /dev/mapper/vg0-data rw,attr2\n"+
					"42 22 104:1 / /ro ro shared:7 - ext4 /dev/cciss/c0d0p1 ro\n")
				// a namespace of its own, as a container has one
				b.block("sdc1", "8:33", nil)
				b.write("proc/77/mountinfo", own+"60 22 8:33 / /data rw master:1 - ext4 /dev/sdc1 rw\n")
			}, by: []string{
				"/dev/mapper/vg0-data is mounted at /mnt/old data (xfs)",
				"/dev/sda1 is mounted at /mnt (ext4)",
				"/dev/sdc1 is mounted at /data (ext4)",
			}},
			"btrfs, whose number is none of a device": {with: func(b *diskBox) {
				b.block("sda2", "8:2", nil)
				b.write("proc/1/mountinfo", own+"40 22 0:44 / /mnt rw - btrfs /dev/sda2 rw,subvol=/\n")
				b.write("sys/fs/btrfs/x/devices/sda2", "")
			}, by: []string{"/dev/sda2 is mounted at /mnt (btrfs)"}},
			"in use, and mounted nowhere": {with: func(b *diskBox) {
				b.block("sda1", "8:1", nil)
				b.block("sda2", "8:2", nil)
				b.block("sda3", "8:3", nil)
				b.block("sda4", "8:4", nil)
				b.write("proc/fs/ext4/sda1/options", "rw\nbsddf\n")
				b.write("proc/fs/ext4/sda4/options", "ro\nbsddf\n")
				b.write("proc/fs/ext4/loop1/options", "rw\n")
				b.write("sys/fs/xfs/sda2/x", "")
				b.write("sys/fs/xfs/stats/stats", "")
				b.write("sys/fs/btrfs/x/devices/sda3", "")
			}, by: []string{
				"the file system on /dev/sda1 (ext4) is still in use, although it is mounted nowhere",
				"the file system on /dev/sda2 (xfs) is still in use, although it is mounted nowhere",
				"the file system on /dev/sda3 (btrfs) is still in use, although it is mounted nowhere",
			}},
			"swap": {with: func(b *diskBox) {
				b.block("sdb2", "8:18", nil)
				b.write("proc/swaps", "Filename Type Size Used Priority\n/dev/sdb2 partition 8388604 0 -2\n/dev/zram0 partition 8388604 0 100\n")
			}, by: []string{"the system swaps to /dev/sdb2"}},
			"a rebuild": {with: func(b *diskBox) {
				b.block("md0", "9:0", nil)
				b.block("md1", "9:1", nil)
				b.block("md2", "9:2", nil)
				b.write("sys/class/block/md0/md/sync_action", "resync\n")
				b.write("sys/class/block/md1/md/sync_action", "idle\n")
				b.write("sys/class/block/md1/md/array_state", "active\n")
				b.write("sys/class/block/md2/md/array_state", "read-auto\n")
				b.tool("dmsetup", `printf '%s\n' "vg0-root: 0 209715200 linear" "vg0-r1: 0 209715200 raid raid1 2 AA 123/209715200 resync 0 0 -" \
  "vg0-r2: 0 209715200 raid raid1 2 AA 209715200/209715200 idle 0 0 -" "vg0-pvmove0: 0 81920 mirror 2 8:1 8:17 12/80 1 AA 1 core" \
  "vg0-old: 0 81920 mirror 2 8:1 8:17 80/80 1 AA 1 core" "vg0-s: 0 81920 snapshot-merge 16/2097152 16"`)
			}, by: []string{
				"/dev/mapper/vg0-pvmove0 is being worked on (mirror)",
				"/dev/mapper/vg0-r1 is being worked on (resync)",
				"/dev/mapper/vg0-s is being worked on (merge)",
				"/dev/md0 is being worked on (resync)",
				"something writes to /dev/md1",
			}},
			"a repair, a copy and an image": {with: func(b *diskBox) {
				b.block("sda1", "8:1", nil)
				b.block("sdb", "8:16", nil)
				b.write("dev/pts/0", "")
				b.opens("301", "fsck.ext4", "0", "lrwx", "/dev/pts/0", "dev/pts/0")
				b.opens("301", "fsck.ext4", "4", "lrwx", "/dev/sda1", "dev/sda1")
				b.opens("301", "fsck.ext4", "5", "l-wx", "/dev/sda1", "dev/sda1")
				b.opens("302", "dd", "0", "lr-x", "/dev/sda1", "dev/sda1")
				b.opens("302", "dd", "1", "l-wx", "/dev/sdb", "dev/sdb")
				b.opens("302", "dd", "2", "lrwx", "socket:[1234]", "none")
			}, by: []string{"dd (process 302) has /dev/sdb open for writing", "fsck.ext4 (process 301) has /dev/sda1 open for writing"}},
			"a restore in a chroot": {with: func(b *diskBox) {
				b.block("dm-1", "254:1", nil)
				b.write("sys/class/block/dm-1/dm/name", "vg0-pg\n")
				b.block("sda2", "8:2", nil)
				b.write("mnt/old/dev/dm-1", "")
				b.opens("401", "pg_restore", "3", "lrwx", "/mnt/old/dev/dm-1", "mnt/old/dev/dm-1")
				// (a node that somebody made there, which only its number tells)
				b.write("mnt/old/disk", "")
				b.write("numbers/7", "8, 2")
				b.opens("402", "e2fsck", "7", "lrwx", "/mnt/old/disk (deleted)", "mnt/old/disk")
			}, by: []string{"e2fsck (process 402) has /dev/sda2 open for writing", "pg_restore (process 401) has /dev/mapper/vg0-pg open for writing"}},
			"loop devices": {with: func(b *diskBox) {
				b.block("dm-0", "254:0", nil)
				b.write("sys/class/block/dm-0/dm/name", "vg0-vm1\n")
				b.loop("loop1", "7:1", "/dev/dm-0", "loop1p1", "259:1") // a volume that is a virtual machine's disk
				b.loop("loop2", "7:2", "/dev/loop1p1", "", "")
				b.write("images/rescue.img", "")
				b.loop("loop3", "7:3", "/images/rescue.img", "loop3p1", "259:2")
				b.loop("loop4", "7:4", "/images/gone.img (deleted)", "", "")
				b.block("loop5", "7:5", nil) // of nothing
				b.write("proc/1/mountinfo", own+
					"40 22 259:1 / /mnt rw - ext4 /dev/loop1p1 rw\n"+
					"41 22 259:2 / /img rw - ext4 /dev/loop3p1 rw\n"+
					"42 22 7:4 / /gone rw - ext4 /dev/loop4 rw\n"+
					"43 22 7:5 / /none rw - ext4 /dev/loop5 rw\n")
				b.write("proc/fs/ext4/loop2/options", "rw\n")
			}, by: []string{
				"/dev/loop1p1 is mounted at /mnt (ext4)",
				"the file system on /dev/loop2 (ext4) is still in use, although it is mounted nowhere",
			}},
			"a pool of ZFS": {with: func(b *diskBox) {
				b.write("proc/spl/kstat/zfs/tank/io", "")
				b.write("proc/spl/kstat/zfs/still/io", "")
				b.write("proc/spl/kstat/zfs/arcstats", "")
				b.tool("zpool", `for last; do :; done; [ "$last" = still ] && echo on || echo off`)
			}, by: []string{"the ZFS pool tank is imported"}},
			"not unmounted cleanly": {with: func(b *diskBox) {
				b.block("sda1", "8:1", ext4(1, 0x2c6)) // its journal holds something
				b.block("sda2", "8:2", ext4(0, 0x2c2)) // never unmounted
				b.block("sda3", "8:3", ext4(3, 0x2c2)) // with errors, and unmounted
				b.block("sda5", "8:5", xfs())
				b.block("sda6", "8:6", btrfs(1<<20))
				b.block("sda7", "8:7", btrfs(0))
				b.block("sda8", "8:8", ext4(0, 0x2c6), "md0") // the array shows it
				b.block("sda9", "8:9", ext4(0, 0x2c6))        // somebody has it mounted
				b.write("proc/1/mountinfo", own+"40 22 8:9 / /mnt ro - ext4 /dev/sda9 ro\n")
				b.tool("xfs_logprint", `printf '%s\n' "xfs_logprint:" "    data device: 0x805" "    log tail: 7 head: 14 state: <DIRTY>"`)
				b.tool("timeout", `shift; "$@"`)
			}, unclean: []string{
				"/dev/sda1 e41c3f6e-0b7a-4e52-9c5d-f05b8d1a2e34", "/dev/sda2 e41c3f6e-0b7a-4e52-9c5d-f05b8d1a2e34",
				"/dev/sda5 f51c3f6e-0b7a-4e52-9c5d-f05b8d1a2e34", "/dev/sda6 b71c3f6e-0b7a-4e52-9c5d-f05b8d1a2e34",
			}},
		} {
			t.Run(name, func(t *testing.T) {
				b := newDiskBox(t)
				b.write("proc/1/mountinfo", own)
				b.tool("dmsetup", "exit 1")
				b.tool("sleep", ":")
				tc.with(b)
				for _, command := range []string{DiskUseCommand, HoldDisksCommand, ReleaseDisksCommand} {
					used := b.run(shell, command)
					by, unclean := tc.by, tc.unclean
					if command == ReleaseDisksCommand {
						by = nil
					}
					if command != DiskUseCommand {
						unclean = nil // (only the look reads them)
					}
					if got := used.texts(); !slices.Equal(got, by) {
						t.Errorf("%s: in use %q", command, got)
					}
					var got []string
					for _, u := range used.Unclean {
						got = append(got, u.Device+" "+u.UUID)
					}
					if !slices.Equal(got, unclean) {
						t.Errorf("%s: not unmounted cleanly %q", command, got)
					}
				}
			})
		}
	})
}

// TestDiskUseHold: disks that nothing uses are held: what was writable is
// read-only afterwards, and a release has it as it was. What was read-only
// before stays so. A second hold, as after a restart of meshi, does not take the
// first one's for that; and where the disks are in use, nothing is held.
func TestDiskUseHold(t *testing.T) {
	posixShells(t, func(t *testing.T, shell []string) {
		b := newDiskBox(t)
		// the tool has the state of each device in a file, and says what it did
		b.tool("blockdev", `f="`+b.root+`/ro$2"; case $1 in
--getro) cat "$f" 2>/dev/null || echo 0 ;;
--setro) mkdir -p "${f%/*}"; echo 1 >"$f" ;;
--setrw) echo 0 >"$f" ;;
esac`)
		b.tool("dmsetup", "exit 1")
		for name, number := range map[string]string{"sda": "8:0", "sda1": "8:1", "sdb": "8:16", "dm-0": "254:0"} {
			b.block(name, number, nil)
		}
		b.block("loop0", "7:0", nil)
		b.loop("loop1", "7:1", "/dev/dm-0", "", "")
		b.write("ro/dev/sdb", "1\n") // somebody made it so
		b.write("proc/1/mountinfo", "")
		readOnly := func() []string {
			var out []string
			for _, name := range []string{"sda", "sda1", "sdb", "dm-0", "loop0", "loop1"} {
				if raw, _ := os.ReadFile(filepath.Join(b.root, "ro/dev", name)); string(raw) == "1\n" {
					out = append(out, name)
				}
			}
			return out
		}
		expect := func(what string, want ...string) {
			t.Helper()
			if got := readOnly(); !slices.Equal(got, want) {
				t.Errorf("%s: read-only are %q", what, got)
			}
		}
		b.run(shell, DiskUseCommand)
		expect("a look", "sdb")
		b.run(shell, HoldDisksCommand)
		expect("held", "sda", "sda1", "sdb", "dm-0", "loop1")
		b.run(shell, HoldDisksCommand)
		b.run(shell, ReleaseDisksCommand)
		expect("released", "sdb")
		b.run(shell, ReleaseDisksCommand)
		expect("released twice", "sdb")

		b.write("proc/1/mountinfo", "40 22 8:1 / /mnt rw - ext4 /dev/sda1 rw\n")
		if used := b.run(shell, HoldDisksCommand); len(used.By) != 1 {
			t.Errorf("in use %q", used.texts())
		}
		expect("in use", "sdb")

		// something begins while the disks are being held
		b.write("proc/1/mountinfo", "")
		b.tool("blockdev", `f="`+b.root+`/ro$2"; case $1 in
--getro) cat "$f" 2>/dev/null || echo 0 ;;
--setro) mkdir -p "${f%/*}"; echo 1 >"$f"; echo "40 22 8:1 / /mnt rw - ext4 /dev/sda1 rw" >"`+b.root+`/proc/1/mountinfo" ;;
--setrw) echo 0 >"$f" ;;
esac`)
		if used := b.run(shell, HoldDisksCommand); len(used.By) != 1 {
			t.Errorf("in use since %q", used.texts())
		}
		expect("in use since", "sdb")
	})
}
