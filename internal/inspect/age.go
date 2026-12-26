// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// This file holds the question how old the system is that a server runs, and
// whether anybody used it (docs/design.md, "New servers"): meshi restarts a new
// server by itself, and a server is new only where its system proves that. It is
// asked in a session of its own on the connection of an inspection (Target.Age),
// after the look at the disks, and writes nothing.
//
// The system answers with its own files and its own clock. Whatever is missing,
// is not as expected or cannot be read is a Problem, and no age.

// AgeTimeout is how long the question may take.
const AgeTimeout = 30 * time.Second

// AgeCommand is the command that the question's script runs with; the argument
// names it in the server's process list.
const AgeCommand = "sh -s -- age"

// Age is what a system says of its own age.
type Age struct {
	// Problem says why the system does not prove an age, in meshi's own words; ""
	// where it does. Nothing below counts with one, but Used where the system
	// Answered.
	Problem string
	// Answered says that root was asked, and that the whole answer came.
	Answered bool
	// Asked is when the question went out, by the clock of whoever asked (Target.Now):
	// what somebody does on the system after that, the answer need not have.
	Asked time.Time
	// Clock is the system's clock as it answered.
	Clock time.Time
	// Uptime is how long the system has run since its last start.
	Uptime time.Duration
	// Made is how long ago the oldest of the files was made that a system makes
	// itself at its first start: its SSH host keys, both halves of each, and
	// /etc/machine-id.
	Made time.Duration
	// HostKeys are the SHA256 fingerprints of its SSH host keys.
	HostKeys []string
	// Used says what shows that somebody used the system since it was made, in
	// meshi's own words; "" where nothing does. The logins over SSH are Others'.
	Used string
	// LogBegan is when the system's log begins, by its own clock; zero where the
	// log does not say who logged in, as it lacks the very login that asks.
	LogBegan time.Time
	// logins are the logins over SSH that the log has, in its order, and asks is
	// where the one that asks is among them.
	logins []string
	asks   int
}

// Why a system does not prove its age.
const (
	ageNoAnswer  = "its system did not say how old it is"
	ageNotRoot   = "only root sees how old its system is"
	ageUmp       = "ump installed its system"
	ageNoKeys    = "its system has no SSH host keys in /etc/ssh"
	ageOddKeys   = "an SSH host key in /etc/ssh is no file of its own"
	ageNoMachine = "its system has no /etc/machine-id of its own"
	ageFuture    = "a file that its system made at its first start is from the future, by its own clock"
	ageNoLog     = "its log does not say who has logged in to it since it was made"
)

// UsedLogin is what a login that is not meshi's shows.
const UsedLogin = "somebody has logged in to it"

// What else shows that somebody used a system.
const (
	usedHistory = "somebody has worked on it"
	usedScript  = "it was ordered with a script of its own (cloud-init user data)"
	usedService = "a service answers on its TCP port "
)

// ageScript is the question. Its answer is a line for each thing: key=value. The
// places that it looks at stand first, for the tests.
//
// Who logged in over SSH, with a terminal or without one, the log of the SSH service
// says, and it says so of meshi's own login too: where it does not have that one, or
// begins only after the host keys were made, it says nothing (ageNoLog), unless it
// begins with the first start of all (fromFirstStart): for that, the question asks when
// the place of the logs on the disks was made, and this system's own in it. A login at
// the console is in the log of login, and in what who and last say; those know less
// than the log, or nothing, or are not there at all, so that they only add to it. who
// of a coreutils that asks logind lists meshi's own login too, as one of sshd without
// a terminal.
//
// The ports that every system may have open are left out: SSH, rpcbind, and the name
// service of systemd-resolved. A port may be one more of the SSH service that let the
// question in, as that of Hetzner Cloud's rescue system listens on port 222 too: who
// comes in there is in the same log. That service is one of the processes above the
// question's own, and it holds the sockets that it listens on, so that no other
// service passes for it.
//
// Of a shell's history it says when that was written last: the rescue system of
// Hetzner Cloud comes with one of its own, examples for whoever logs in.
const ageScript = `export LC_ALL=C
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
etc=/etc
root=/root
home=/home
var=/var
proc=/proc
say() { printf '%s=%s\n' "$1" "$2"; }
made() {
  if [ -L "$2" ] || [ ! -f "$2" ]; then say "$1" other; else say "$1" "$(stat -c %Y "$2" 2>/dev/null)"; fi
}
born() {
  if [ ! -L "$2" ] && [ -d "$2" ]; then say "$1" "$(stat -c %W "$2" 2>/dev/null)"; fi
}
say uid "$(id -u 2>/dev/null)"
if [ -e "$etc/ump/install" ] || [ -L "$etc/ump/install" ]; then say ump yes; fi
for f in "$etc"/ssh/ssh_host_*; do
  [ -e "$f" ] || [ -L "$f" ] || continue
  made key "$f"
  case $f in
  *.pub)
    kind= blob= rest=
    read -r kind blob rest <"$f" 2>/dev/null
    say pub "$blob"
    ;;
  esac
done
made machine "$etc/machine-id"
up= rest=
IFS=' .' read -r up rest <"$proc/uptime" 2>/dev/null
say uptime "$up"
if who 2>/dev/null | awk 'NF && !($2 == "sshd" && $3 !~ /^pts/) { found = 1 } END { exit !found }'; then say used login; fi
if last 2>/dev/null | awk 'NF && $1 !~ /^(reboot|shutdown|runlevel)$/ && $0 !~ /begins/ { found = 1 } END { exit !found }'; then say used login; fi
for f in "$root"/.*history "$home"/*/.*history; do
  if [ -s "$f" ]; then made history "$f"; fi
done
if [ -s "$var/lib/cloud/instance/user-data.txt" ]; then say used script; fi
held= pid=$PPID
for i in 1 2 3 4 5 6 7 8; do
  [ -r "$proc/$pid/status" ] || break
  if [ "$(awk '$1 == "Name:" { print $2 }' "$proc/$pid/status")" = sshd ]; then
    for f in "$proc/$pid"/fd/*; do held="$held $(readlink "$f" 2>/dev/null)"; done
  fi
  pid=$(awk '$1 == "PPid:" { print $2 }' "$proc/$pid/status")
done
for f in "$proc/net/tcp" "$proc/net/tcp6"; do
  [ -r "$f" ] || continue
  awk -v held="$held " '$4 == "0A" {
    split($2, at, ":")
    if (at[1] ~ /^(......7F|0000000000000000FFFF0000......7F|00000000000000000000000001000000)$/) next
    print (index(held, " socket:[" $10 "] ") ? "sshd=" : "port=") at[2]
  }' "$f"
done
entries() { timeout 10 journalctl -q --no-pager -o short-unix "$@" 2>/dev/null; }
say log "$(entries | head -n 1 | cut -d. -f1)"
id=
{ read -r id <"$etc/machine-id"; } 2>/dev/null
born journals "$var/log/journal"
if [ -n "$id" ]; then born journal "$var/log/journal/$id"; fi
entries -t sshd -t sshd-session -t login | awk '
  $3 ~ /^login/ && / session opened for user / { print "used=login" }
  $3 ~ /^sshd/ && $4 == "Accepted" {
    from = ""
    for (i = NF - 3; i > 5; i--) if ($i == "from" && $(i + 2) == "port") { from = $(i + 1) " " $(i + 3); break }
    if (++n <= 500) print "login=" $1 " " from
  }'
say asks "$(printf '%s\n' "${SSH_CONNECTION-}" | cut -d' ' -f1,2)"
say now "$(date +%s)"
say end yes
`

// harmlessPorts are the TCP ports that a system has open which nobody uses yet:
// rpcbind's, and LLMNR of systemd-resolved.
var harmlessPorts = []int{111, 5355}

// maxAge is the most of the answer that is kept.
const maxAge = 64 << 10

// askAge asks the system that s is logged in to for its age. port is the SSH port
// of the login, and inMemory says that the system runs from memory. It returns no
// error: what kept it from an answer is a Problem.
func askAge(ctx context.Context, s Session, port int, inMemory bool) *Age {
	ctx, cancel := context.WithTimeout(ctx, AgeTimeout)
	defer cancel()
	out := &limitedBuffer{max: maxAge}
	if status, err := s.Run(ctx, AgeCommand, strings.NewReader(ageScript), out, io.Discard); err != nil || status != 0 || out.cut {
		return &Age{Problem: ageNoAnswer}
	}
	return parseAge(out.String(), port, inMemory)
}

// parseAge reads the answer. Nothing that the server said gets into a Problem or
// Used but the number of a port.
func parseAge(out string, port int, inMemory bool) *Age {
	said := map[string][]string{}
	for line := range strings.Lines(out) {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			said[key] = append(said[key], value)
		}
	}
	one := func(key string) string {
		if v := said[key]; len(v) == 1 {
			return v[0]
		}
		return ""
	}
	now, nowErr := seconds(one("now"))
	up, upErr := seconds(one("uptime"))
	switch {
	case one("end") != "yes" || nowErr != nil || upErr != nil:
		return &Age{Problem: ageNoAnswer}
	case one("uid") != "0":
		return &Age{Problem: ageNotRoot}
	}
	a := &Age{Answered: true, Clock: time.Unix(now, 0), Uptime: time.Duration(up) * time.Second}
	a.readLog(said)
	a.Used = a.used(said, port, inMemory)
	a.Problem = a.made(said, now)
	return a
}

// readLog reads what the system's log says of the logins over SSH.
func (a *Age) readLog(said map[string][]string) {
	a.logins = said["login"]
	asks, began := said["asks"], said["log"]
	if len(asks) != 1 || strings.Count(asks[0], " ") != 1 || len(began) != 1 {
		return
	}
	at, err := seconds(began[0])
	if err != nil {
		return
	}
	for i, login := range slices.Backward(a.logins) {
		if _, from, _ := strings.Cut(login, " "); from == asks[0] {
			a.LogBegan, a.asks = time.Unix(at, 0), i
			return
		}
	}
}

// Others says whether the system's log has a login over SSH that is neither the one
// that asks nor one of those that judged stands for: what an earlier answer returned
// as next, or "" where there was none. A log that does not say, or that lacks one of
// those, counts as one that has another.
func (a *Age) Others(judged string) (others bool, next string) {
	n := 0
	if judged != "" {
		before, _, _ := strings.Cut(judged, " ")
		var err error
		if n, err = strconv.Atoi(before); err != nil || n < 0 || n > len(a.logins) || judged != sumOf(a.logins[:n]) {
			return true, judged
		}
	}
	if a.LogBegan.IsZero() || a.asks != n || len(a.logins) != n+1 {
		return true, judged
	}
	return false, sumOf(a.logins)
}

// sumOf stands for the logins of a log: how many they are, and their hash.
func sumOf(logins []string) string {
	sum := sha256.Sum256([]byte(strings.Join(logins, "\n")))
	return fmt.Sprintf("%d %s", len(logins), hex.EncodeToString(sum[:16]))
}

// logTakes is how long after its start a system may begin its log, and have that on its
// disks.
const logTakes = 2 * time.Minute

// installTakes is how long before its first start an installer may have made a system's
// host keys.
const installTakes = time.Hour

// Tells says whether the system's log has every login over SSH since its last start.
func (a *Age) Tells() bool {
	return !a.LogBegan.IsZero() && a.LogBegan.Before(a.Clock.Add(logTakes-a.Uptime))
}

// made reads how old the files are that the system made at its first start, and its
// host keys; it returns why they prove nothing.
func (a *Age) made(said map[string][]string, now int64) (problem string) {
	switch {
	case len(said["ump"]) > 0:
		return ageUmp
	case len(said["key"]) == 0 || len(said["pub"]) == 0:
		return ageNoKeys
	}
	keys := now // when the first of the host keys was made: nobody logs in before
	problems := map[string]string{"key": ageOddKeys, "machine": ageNoMachine}
	for _, what := range []string{"key", "machine"} {
		if len(said[what]) == 0 {
			return problems[what]
		}
		for _, v := range said[what] {
			at, err := seconds(v)
			switch {
			case err != nil:
				return problems[what]
			case at > now:
				return ageFuture
			}
			if what == "key" {
				keys = min(keys, at)
			}
			a.Made = max(a.Made, time.Duration(now-at)*time.Second)
		}
	}
	for _, blob := range said["pub"] {
		raw, err := base64.StdEncoding.DecodeString(blob)
		if err != nil {
			return ageOddKeys
		}
		// (not ssh.ParsePublicKey: it knows no DSA keys any more, which some systems
		// still make)
		var key struct {
			Type string
			Rest []byte `ssh:"rest"`
		}
		if err := ssh.Unmarshal(raw, &key); err != nil || key.Type == "" || len(key.Rest) == 0 {
			return ageOddKeys
		}
		sum := sha256.Sum256(raw)
		a.HostKeys = append(a.HostKeys, "SHA256:"+base64.RawStdEncoding.EncodeToString(sum[:]))
	}
	if a.LogBegan.IsZero() || a.LogBegan.Unix() > keys && !a.fromFirstStart(said, keys) {
		return ageNoLog
	}
	return ""
}

// fromFirstStart says whether the log begins with the first start that the system ever
// had, although its host keys, of which the first was made at keys, are older: an
// installer that runs in a rescue system, as that of Hetzner Robot, makes them there.
// Nobody can have logged in to the system before it ran for the first time.
//
// systemd's journal keeps its log on the disks where there is a place for that, in a
// folder of the machine-id's name, which it makes as it first writes there. So the place
// has to be older than the host keys: every start of the system wrote to it. And the
// folder has to be from the start that the log begins with: no start was before that.
// A system without the place keeps its log in memory, and its first start cannot be told
// from a later one.
func (a *Age) fromFirstStart(said map[string][]string, keys int64) bool {
	born := func(what string) int64 { // 0: the system does not say, as a file system may not know
		if len(said[what]) != 1 {
			return 0
		}
		at, err := seconds(said[what][0])
		if err != nil {
			return 0
		}
		return at
	}
	began, place, folder := a.LogBegan.Unix(), born("journals"), born("journal")
	return 0 < place && place <= keys && began <= keys+int64(installTakes.Seconds()) &&
		began <= folder && folder <= began+int64(logTakes.Seconds())
}

// used is what shows that somebody used the system. Two things show nothing in one
// that runs from memory, as a provider makes its rescue system so: a second port of the
// SSH service, and a shell's history that is older than the start. On the disks the port
// is a change that somebody made, or an image that is not known to be fresh; the history
// may have come with a copy of another server's disks. A person looks at both.
func (a *Age) used(said map[string][]string, port int, inMemory bool) string {
	switch {
	case slices.Contains(said["used"], "login"):
		return UsedLogin
	case slices.ContainsFunc(said["history"], func(at string) bool { return !inMemory || !a.beforeStart(at) }):
		return usedHistory
	case slices.Contains(said["used"], "script"):
		return usedScript
	}
	for _, who := range []string{"port", "sshd"} {
		for _, hex := range said[who] {
			n, err := strconv.ParseUint(hex, 16, 16)
			if err != nil {
				return usedService + "(unknown)"
			}
			if p := int(n); p != port && p != 22 && !slices.Contains(harmlessPorts, p) && !(who == "sshd" && inMemory) {
				return usedService + strconv.Itoa(p)
			}
		}
	}
	return ""
}

// beforeStart says of the time at which a file was written last whether the system had
// not started then. Its log begins earlier than its clock says that it started where that
// clock was set since.
func (a *Age) beforeStart(written string) bool {
	at, err := seconds(written)
	start := a.Clock.Add(-a.Uptime)
	if !a.LogBegan.IsZero() && a.LogBegan.Before(start) {
		start = a.LogBegan
	}
	return err == nil && time.Unix(at, 0).Before(start)
}

var digits = regexp.MustCompile(`^[0-9]{1,12}$`)

func seconds(s string) (int64, error) {
	if !digits.MatchString(s) {
		return 0, errors.New("no number of seconds")
	}
	return strconv.ParseInt(s, 10, 64)
}
