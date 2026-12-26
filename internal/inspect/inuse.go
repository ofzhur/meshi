// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"
)

// This file asks a rescue system whether the server's own disks are in use for
// writing there: a kexec out of it ends whatever writes, without a shutdown.
// ump's survey says of a thing that it is mounted, and not whether for writing,
// nor who has it open; and it takes back what it started and mounted itself, so
// that what is found here is somebody else's.

// The command lines that diskUseScript, on its standard input, runs with. The
// argument names the script in the server's process list, and says what to do.
const (
	// DiskUseCommand looks, and changes nothing.
	DiskUseCommand = "sh -s -- disks-look"
	// HoldDisksCommand looks, and has the kernel that runs refuse from then on
	// what would write to the server's disks, partitions, arrays and volumes that
	// are there then: not to a volume that somebody activates later. It lasts until
	// ReleaseDisksCommand, or until that kernel ends; nothing on the disks changes.
	// Where the disks are in use, it takes that back itself.
	HoldDisksCommand = "sh -s -- disks-hold"
	// ReleaseDisksCommand takes back what HoldDisksCommand did, and does nothing
	// where it did nothing.
	ReleaseDisksCommand = "sh -s -- disks-release"
)

const (
	// DiskUseTimeout is how long one of these commands may take.
	DiskUseTimeout = 45 * time.Second
	// maxDiskUse is how long an answer may be, and maxDiskUseField each of its
	// words.
	maxDiskUse      = 64 << 10
	maxDiskUseField = 128
)

// What uses a disk: DiskUse.Kind.
const (
	// UseMount: a file system is mounted for writing; What is its type, At the
	// place.
	UseMount = "mount"
	// UseHidden: a file system is in use for writing and mounted nowhere that
	// can be seen, as after a lazy unmount; What is its type.
	UseHidden = "hidden"
	// UseSwap: the system swaps to it.
	UseSwap = "swap"
	// UseSync: an array or a volume is being synchronized, checked, rebuilt or
	// moved; What says which.
	UseSync = "sync"
	// UseWrite: something writes to the array.
	UseWrite = "write"
	// UseOpen: a program has it open for writing; What is the program, At its
	// process ID.
	UseOpen = "open"
	// UsePool: a pool of ZFS is imported for writing; Device is its name.
	UsePool = "pool"
)

// DiskUse is one use of a server's disks for writing.
type DiskUse struct {
	Kind, Device, What, At string
}

// String says it in a sentence's part.
func (u DiskUse) String() string {
	switch u.Kind {
	case UseMount:
		return fmt.Sprintf("%s is mounted at %s (%s)", u.Device, u.At, u.What)
	case UseHidden:
		return fmt.Sprintf("the file system on %s (%s) is still in use, although it is mounted nowhere", u.Device, u.What)
	case UseSwap:
		return "the system swaps to " + u.Device
	case UseSync:
		return fmt.Sprintf("%s is being worked on (%s)", u.Device, u.What)
	case UseWrite:
		return "something writes to " + u.Device
	case UseOpen:
		return fmt.Sprintf("%s (process %s) has %s open for writing", u.What, u.At, u.Device)
	case UsePool:
		return "the ZFS pool " + u.Device + " is imported"
	}
	return u.Device + " is in use"
}

// Unclean is a file system that was not unmounted cleanly: its journal, or its
// log, holds what the system that wrote it had not finished.
type Unclean struct {
	Device string
	// UUID is the file system's, as blkid writes it.
	UUID string
}

// DisksUsed is what a rescue system answers.
type DisksUsed struct {
	// By is what uses the server's disks for writing; empty for nothing.
	By []DiskUse
	// Unclean are the file systems that were not unmounted cleanly, of those
	// that can be seen: an array or a volume group that is not started hides its
	// own. DiskUseCommand alone reads them.
	Unclean []Unclean
}

// LookAtDiskUse asks whether the server's disks are in use for writing in the
// rescue system of the session, and with hold has its kernel refuse what would
// write to them from then on (HoldDisksCommand), where they are not. passwords
// are those that may be on the server, "" for none: an answer that holds one of
// them is dropped. An error that is the connection's own is wrapped.
func LookAtDiskUse(ctx context.Context, s Session, hold bool, passwords ...string) (*DisksUsed, error) {
	command := DiskUseCommand
	if hold {
		command = HoldDisksCommand
	}
	answer, err := runDiskUse(ctx, s, command)
	if err != nil {
		return nil, err
	}
	plain := unescape(answer, false)
	if slices.ContainsFunc(passwords, func(p string) bool { return p != "" && (holdsFolded(answer, p) || holdsFolded(plain, p)) }) {
		return nil, ErrPasswordInAnswer
	}
	return parseDiskUse(answer)
}

// ReleaseDisks takes back what LookAtDiskUse did with hold.
func ReleaseDisks(ctx context.Context, s Session) error {
	answer, err := runDiskUse(ctx, s, ReleaseDisksCommand)
	if err != nil {
		return err
	}
	_, err = parseDiskUse(answer)
	return err
}

func runDiskUse(ctx context.Context, s Session, command string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, DiskUseTimeout)
	defer cancel()
	out := &cutWriter{left: maxDiskUse}
	if _, err := s.Run(ctx, command, strings.NewReader(diskUseScript), out, io.Discard); err != nil {
		return "", fmt.Errorf("asking whether its disks are in use: %w", err)
	}
	return out.text.String(), nil
}

// cutWriter keeps the first bytes that a server says, and drops the rest.
type cutWriter struct {
	text strings.Builder
	left int
}

func (w *cutWriter) Write(p []byte) (int, error) {
	keep := p[:min(len(p), w.left)]
	w.left -= len(keep)
	_, _ = w.text.Write(keep)
	return len(p), nil
}

// errDiskUse is why an answer cannot be used: without its last line, nobody
// knows what was not said.
var errDiskUse = errors.New("the answer to whether its disks are in use could not be read")

// parseDiskUse reads the script's answer.
func parseDiskUse(answer string) (*DisksUsed, error) {
	used, ended := &DisksUsed{}, false
	for line := range strings.Lines(answer) {
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if f[0] != diskUseMark || len(f) != 5 || ended {
			continue
		}
		for i := range f {
			f[i] = cleanField(f[i])
		}
		switch f[1] {
		case "end":
			ended = true
		case "unclean":
			used.Unclean = append(used.Unclean, Unclean{Device: f[2], UUID: dashed(f[3])})
		default:
			used.By = append(used.By, DiskUse{Kind: f[1], Device: f[2], What: f[3], At: f[4]})
		}
	}
	if !ended {
		return nil, errDiskUse
	}
	return used, nil
}

// cleanField is a field of the answer as a message may repeat it: the blanks
// that the kernel writes as \040 taken back, without blanks around it, without
// control characters, and not longer than maxDiskUseField.
func cleanField(s string) string {
	s = strings.TrimSpace(s)
	runes := []rune(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, strings.ToValidUTF8(unescape(s, false), "?")))
	return string(runes[:min(len(runes), maxDiskUseField)])
}

// dashed writes 32 hexadecimal digits as a UUID; anything else stays.
func dashed(hex string) string {
	if len(hex) != 32 {
		return hex
	}
	return hex[:8] + "-" + hex[8:12] + "-" + hex[12:16] + "-" + hex[16:20] + "-" + hex[20:]
}

// diskUseMark begins each line of the answer, which has five fields.
const diskUseMark = "meshi-disks"

// diskUseScript is the script, for a POSIX shell. It reads what the kernel says
// of itself, in /proc and /sys, and for the file systems that are not mounted
// their first bytes; it starts nothing, and mounts nothing. A disk in memory, an
// image, a CD and a network disk are not the server's (ours), as in ump's survey;
// a mount in the namespace of any process counts. A loop device is an image where
// a file is behind it, whose file system is seen itself; on a disk or a volume of
// the server's, as somebody makes one to get at the partitions in it, it is the
// server's too, and nothing else shows that the volume is in use.
//
// A device is known by its number and not by its name (kernel_name): a program in
// a chroot has it open under another path, and may have a node of its own for it.
//
// What is held is written down first, in that system's memory, and only what was
// writable: a device that somebody made read-only stays so. A read-only device
// takes no mount for writing, no repair and no array that would write, and an
// array on it is read-only as well. What cannot be held, for want of blockdev or
// because its driver does not take that, is looked at alone; and a volume that
// somebody activates later is a new device, which is not held.
const diskUseScript = `set -u
PATH=/usr/sbin:/usr/bin:/sbin:/bin
LC_ALL=C
export PATH LC_ALL
held=/run/meshi-held-disks
tab=$(printf '\t')
say() { printf '` + diskUseMark + `\t%s\t%s\t%s\t%s\n' "$1" "$2" "$3" "$4"; }
ours() {
  case $1 in
  ''|ram*|zram*|sr*|fd[0-9]*|nbd*) return 1 ;;
  loop*)
    behind=$(cat "/sys/class/block/$1/loop/backing_file" "/sys/class/block/$1/../loop/backing_file" 2>/dev/null)
    [ -b "$behind" ] && ours "$(kernel_name "$behind")"
    return ;;
  esac
  [ -e "/sys/class/block/$1" ]
}
node() { printf '/dev/%s\n' "$1" | tr '!' /; }
name() {
  if [ -r "/sys/class/block/$1/dm/name" ]; then
    printf '/dev/mapper/%s\n' "$(cat "/sys/class/block/$1/dm/name")"
  else
    node "$1"
  fi
}
number() {
  ls -ldnL "$1" 2>/dev/null </dev/null | awk '/^b/ && match($0, /[0-9]+, *[0-9]+/) {
    n = substr($0, RSTART, RLENGTH); sub(/, */, ":", n); print n
  }'
}
kernel_name() {
  k=$(number "$1")
  k=$(readlink "/sys/dev/block/${k:-none}" 2>/dev/null) || k=$(readlink -f "$1") || k=$1
  printf '%s\n' "${k##*/}"
}

mounts() {
  cat /proc/[0-9]*/mountinfo 2>/dev/null | awk '{
    for (i = 7; i < NF && $i != "-"; i++);
    print $3 "\t" $(i + 1) "\t" $(i + 2) "\t" $(i + 3) "\t" $5
  }' | sort -u
}
openers() {
  ls -l /proc/[0-9]*/fd 2>/dev/null | awk '
    /fd:$/ { dir = substr($0, 1, length($0) - 1); n = split(dir, p, "/"); next }
    /^l.w/ && / -> \// { for (i = 1; $i != "->"; i++); print p[n - 1] "\t" dir "/" $(i - 1) }
  '
}

in_use() {
  seen=' '
  while IFS=$tab read -r dev type src opts at; do
    [ -n "$dev" ] || continue
    k=$(readlink "/sys/dev/block/$dev" 2>/dev/null)
    k=${k##*/}
    if [ -z "$k" ]; then
      case $src in /dev/*) k=$(kernel_name "$src") ;; *) continue ;; esac
    fi
    ours "$k" || continue
    seen="$seen$k "
    case ",$opts," in *,rw,*) say mount "$(name "$k")" "$type" "$at" ;; esac
  done <<MOUNTS
$(mounts)
MOUNTS
  for f in /proc/fs/ext4/*/options; do
    [ -r "$f" ] || continue
    k=${f%/options}
    k=${k##*/}
    ours "$k" || continue
    case $seen in *" $k "*) continue ;; esac
    [ "$(head -n 1 "$f")" != rw ] || say hidden "$(name "$k")" ext4 ''
    seen="$seen$k "
  done
  for f in /sys/fs/xfs/*; do
    k=${f##*/}
    ours "$k" || continue
    case $seen in *" $k "*) continue ;; esac
    say hidden "$(name "$k")" xfs ''
    seen="$seen$k "
  done
  for f in /sys/fs/btrfs/*/devices; do
    [ -d "$f" ] || continue
    known=
    for k in $(ls "$f"); do case $seen in *" $k "*) known=1 ;; esac; done
    for k in $(ls "$f"); do
      ours "$k" || continue
      [ -n "$known" ] || say hidden "$(name "$k")" btrfs ''
      seen="$seen$k "
    done
  done
  for f in /proc/spl/kstat/zfs/*/; do
    [ -d "$f" ] || continue
    k=${f%/}
    k=${k##*/}
    [ "$(zpool get -H -o value readonly "$k" 2>/dev/null </dev/null)" = on ] || say pool "$k" '' ''
  done
  for f in $(awk 'NR > 1 { print $1 }' /proc/swaps 2>/dev/null); do
    case $f in
    /dev/*) k=$(kernel_name "$f"); ! ours "$k" || say swap "$(name "$k")" '' '' ;;
    *) say swap "$f" '' '' ;;
    esac
  done
  for f in /sys/class/block/md*/md; do
    [ -d "$f" ] || continue
    k=${f%/md}
    k=${k##*/}
    action=$(cat "$f/sync_action" 2>/dev/null)
    case $action in
    ''|idle|frozen) ;;
    *) say sync "$(name "$k")" "$action" ''; continue ;;
    esac
    for i in 1 2 3; do
      case $(cat "$f/array_state" 2>/dev/null) in active|write-pending) ;; *) break ;; esac
      if [ $i = 3 ]; then say write "$(name "$k")" '' ''; else sleep 1; fi
    done
  done
  dmsetup status 2>/dev/null </dev/null | awk '
    $4 == "raid" && $9 != "" && $9 !~ /^(idle|frozen)$/ { print $1 "\t" $9 }
    $4 == "mirror" { for (i = 6; i <= NF; i++) if (split($i, n, "/") == 2 && n[1] != n[2]) { print $1 "\tmirror"; break } }
    $4 == "snapshot-merge" { print $1 "\tmerge" }
  ' | while IFS=$tab read -r k action; do say sync "/dev/mapper/${k%:}" "$action" ''; done
  open=' '
  while IFS=$tab read -r pid at; do
    [ -n "$pid" ] && [ -b "$at" ] || continue
    k=$(kernel_name "$at")
    ours "$k" || continue
    case $open in *" $pid:$k "*) continue ;; esac
    open="$open$pid:$k "
    say open "$(name "$k")" "$(tr '\t\n' '  ' <"/proc/$pid/comm" 2>/dev/null)" "$pid"
  done <<OPENERS
$(openers)
OPENERS
}

bytes() { dd if="$1" bs=1 skip="$2" count="$3" 2>/dev/null </dev/null | od -An -v -tx1 | tr -d ' \n'; }
unclean() {
  for f in /sys/class/block/*; do
    k=${f##*/}
    ours "$k" || continue
    case $seen in *" $k "*) continue ;; esac
    [ -z "$(ls "$f/holders" 2>/dev/null)" ] || continue
    at=$(node "$k")
    if [ "$(bytes "$at" 1080 2)" = 53ef ]; then
      state=$(bytes "$at" 1082 1)
      needs=$(bytes "$at" 1120 1)
      [ $((0x${state:-0} & 1)) = 1 ] && [ $((0x${needs:-0} & 4)) = 0 ] || say unclean "$(name "$k")" "$(bytes "$at" 1128 16)" ''
    elif [ "$(bytes "$at" 0 4)" = 58465342 ]; then
      case $(timeout 10 xfs_logprint -t "$at" 2>/dev/null </dev/null | head -n 20) in
      *'<DIRTY>'*) say unclean "$(name "$k")" "$(bytes "$at" 32 16)" '' ;;
      esac
    elif [ "$(bytes "$at" 65600 8)" = 5f42485266535f4d ]; then
      [ "$(bytes "$at" 65632 8)" = 0000000000000000 ] || say unclean "$(name "$k")" "$(bytes "$at" 65568 16)" ''
    fi
  done
}

hold() {
  command -v blockdev >/dev/null || return 0
  for f in /sys/class/block/*; do
    k=${f##*/}
    ours "$k" || continue
    at=$(node "$k")
    [ "$(blockdev --getro "$at" 2>/dev/null </dev/null)" = 0 ] || continue
    printf '%s\n' "$at" 2>/dev/null >>"$held" || return 0
    blockdev --setro "$at" >/dev/null 2>&1 </dev/null || :
  done
}
release() {
  [ -f "$held" ] || return 0
  while IFS= read -r at; do
    blockdev --setrw "$at" >/dev/null 2>&1 </dev/null || :
  done <"$held"
  rm -f "$held"
}

case ${1:-} in
disks-look)
  in_use
  unclean
  ;;
disks-hold)
  used=$(in_use)
  if [ -z "$used" ]; then
    hold
    used=$(in_use)
    [ -z "$used" ] || release
  fi
  [ -z "$used" ] || printf '%s\n' "$used"
  ;;
disks-release)
  release
  ;;
esac
say end '' '' ''
`
