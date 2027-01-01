// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package inspect reads a server's hardware over SSH: it logs in with a
// key, a password or the key first and then the password, checks the
// server's host key (trust on first use, then only that key; a password
// goes only to a recorded key unless the caller allows otherwise), runs
// one POSIX shell script of read-only commands and parses its output.
// The script has two modes: the inspection's, and the acquisition's,
// which adds the BMC and the disks' health. The parsers are pure
// functions of the script's sections.
//
// HostKey reads a server's host key alone, for a person to confirm
// (hostkey.go).
//
// After it, on the same connection, ump's script (pkg/disks) looks at
// what is on the server's disks (disks.go).
package inspect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ofzhur/ump/pkg/disks"
	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// How long reading the hardware may take, from dialing to the end of the
// script: the acquisition mode has an inspection's sections, then the BMC
// and the disks' health within their limits (CallLimit, HealthBudget).
const (
	inspectHardware = 60 * time.Second
	acquireHardware = 3 * time.Minute
)

// Timeout is how long an inspection may take, from dialing to the end of
// the look at the disks (LookTimeout), which has its own part of it.
const Timeout = inspectHardware + LookTimeout

// AcquireTimeout is how long the acquisition mode may take, from dialing
// to the end of the look at the disks.
const AcquireTimeout = acquireHardware + LookTimeout

// The acquisition mode's limits, which the script is built with.
const (
	// CallLimit is how long each ipmitool, smartctl or nvme call may
	// run; it is killed then.
	CallLimit = 10 * time.Second
	// HealthBudget is how long the disks' health checks may go on: no
	// check starts after it.
	HealthBudget = 60 * time.Second
	// MaxHealthDisks is the most disks whose health is checked.
	MaxHealthDisks = 64
)

// maxOutput is the most of the script's output that is kept.
const maxOutput = 4 << 20

// maxStderr is the most of the script's error output that is kept.
const maxStderr = 4096

// Mode is what a login runs on the server.
type Mode int

const (
	// ModeInspect runs the inspection: read-only commands for the
	// hardware (Command), then the look at the disks, within Timeout.
	ModeInspect Mode = iota
	// ModeAcquire runs the inspection's commands, and as root the BMC's
	// and the disks' health checks (AcquireCommand), then the look at the
	// disks, within AcquireTimeout.
	ModeAcquire
)

// command is the command a mode's SSH session runs.
func (m Mode) command() string {
	if m == ModeAcquire {
		return AcquireCommand
	}
	return Command
}

// timeout is how long a mode may take to read the hardware, from dialing
// to the end of the script.
func (m Mode) timeout() time.Duration {
	if m == ModeAcquire {
		return acquireHardware
	}
	return inspectHardware
}

// name is what a mode's errors call it.
func (m Mode) name() string {
	if m == ModeAcquire {
		return "acquisition"
	}
	return "inspection"
}

// Script is what an inspection runs, with sh, on the server: read-only
// commands, each section after a marker line, the output in the C
// locale. Commands that are missing leave their section empty. Its
// first argument "acquire" (AcquireCommand) adds the acquisition mode's
// sections: the BMC and the disks' health, as root only.
var Script = script(limits{call: CallLimit, budget: HealthBudget, disks: MaxHealthDisks})

// limits are the acquisition mode's limits a script is built with.
type limits struct {
	// call is how long each ipmitool, smartctl or nvme call may run.
	call time.Duration
	// budget is how long the health checks may go on before no more
	// start.
	budget time.Duration
	// disks is the most disks whose health is checked.
	disks int
}

// scriptHead starts the script: the locale, the PATH, the mode (the
// first argument), the places the acquisition mode looks for a BMC, and
// the marker of a section.
const scriptHead = `export LC_ALL=C
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
mode=${1:-inspect}
ipmi_devices='/dev/ipmi0 /dev/ipmi/0 /dev/ipmidev/0'
dmi_entries=/sys/firmware/dmi/entries
section() { echo; echo "==== meshi-inspect: $1 ===="; }
`

// script is the script with these limits.
func script(l limits) string {
	var dmi []string
	for _, f := range dmiFiles {
		dmi = append(dmi, f.file)
	}
	return scriptHead + `section id
uid=$(id -u 2>/dev/null)
echo "$uid"
section uname
uname -m
section nproc
nproc 2>/dev/null || getconf _NPROCESSORS_ONLN 2>/dev/null
section lscpu
lscpu -J 2>/dev/null
section cpuinfo
cat /proc/cpuinfo 2>/dev/null
section meminfo
cat /proc/meminfo 2>/dev/null
section lsmem
lsmem -b --summary=only 2>/dev/null
section lsblk
lsblk -J -b -d -o ` + lsblkColumns + `,WWN,REV 2>/dev/null ||
  lsblk -J -b -d -o ` + lsblkColumns + ` 2>/dev/null
section dmi
for f in ` + strings.Join(dmi, " ") + `; do
  v=
  IFS= read -r v 2>/dev/null <"/sys/class/dmi/id/$f"
  printf '%s=%s\n' "$f" "$v"
done
section firmware
if [ -d /sys/firmware/efi ]; then echo uefi; else echo bios; fi
` + rootSection + `section net
for d in /sys/class/net/*; do
  [ -e "$d/device" ] || continue
  printf '%s %s %s\n' "${d##*/}" "$(cat "$d/address" 2>/dev/null)" "$(cat "$d/speed" 2>/dev/null)"
done
if [ "$mode" = acquire ]; then
` + acquireSections(l) + `fi
section end
`
}

// lsblkColumns are the columns an inspection has always read; the
// script adds WWN and REV where lsblk has them.
const lsblkColumns = "NAME,SIZE,ROTA,TYPE,TRAN,MODEL,SERIAL"

// acquireSections are the acquisition mode's sections, bmc and health,
// for a shell where uid (id -u), ipmi_devices, dmi_entries and section
// are set. They run only as root. Every ipmitool, smartctl and nvme call
// runs under timeout -s KILL, and none where timeout or date +%s is
// missing. No module is loaded, nothing installed, no self-test
// started, no disk woken from standby (smartctl -n standby).
//
// bmc: "present yes|no|unknown", then, where an IPMI device exists, the
// MAC Address and IP Address lines of ipmitool lan print (each after
// "> ") and "exit <status>". health: a record per whole disk lsblk
// lists: "disk <name> smartctl|nvme", the overall-health, SMART Health
// Status, Critical Warning and Device is in lines of the check (each
// after "> ") and "exit <status>"; or "disk <name> none tools|budget|cap
// <most disks>" for a disk not checked. Either section is "skipped
// notroot" for another login user, health "skipped nolimit" without
// timeout or date +%s.
func acquireSections(l limits) string {
	limit := strconv.Itoa(max(int(l.call/time.Second), 1))
	budget := strconv.Itoa(int(l.budget / time.Second))
	most := strconv.Itoa(l.disks)
	var pseudo []string
	for _, p := range pseudoDisks {
		pseudo = append(pseudo, p+"*")
	}
	return `bmc_lines() {
  while IFS= read -r l; do
    case $l in
    "IP Address Source"*) ;;
    "MAC Address"*|"IP Address"*) printf '> %s\n' "$l" ;;
    esac
  done
}
health_lines() {
  while IFS= read -r l; do
    case $l in
    *overall-health*|*"SMART Health Status"*|*"Critical Warning"*|*critical_warning*|*"Device is in"*) printf '> %s\n' "$l" ;;
    esac
  done
}
limited=
if command -v timeout >/dev/null 2>&1; then
  case $(date +%s 2>/dev/null) in
  ''|*[!0-9]*) ;;
  *) limited=yes ;;
  esac
fi
section bmc
if [ "$uid" != 0 ]; then
  echo "skipped notroot"
else
  dev=
  for d in $ipmi_devices; do
    if [ -e "$d" ]; then dev=$d; break; fi
  done
  smbios=
  for e in "$dmi_entries"/38-*; do
    if [ -e "$e" ]; then smbios=yes; fi
  done
  if [ -n "$dev" ] || [ -n "$smbios" ]; then
    echo "present yes"
  elif [ -d "$dmi_entries" ] && [ -r "$dmi_entries" ]; then
    echo "present no"
  else
    echo "present unknown"
  fi
  if [ -n "$dev" ] && [ -n "$limited" ] && command -v ipmitool >/dev/null 2>&1; then
    out=$(timeout -s KILL ` + limit + ` ipmitool lan print 2>/dev/null </dev/null)
    rc=$?
    printf '%s\n' "$out" | bmc_lines
    echo "exit $rc"
  fi
fi
section health
if [ "$uid" != 0 ]; then
  echo "skipped notroot"
elif [ -z "$limited" ]; then
  echo "skipped nolimit"
else
  start=$(date +%s)
  n=0
  set -f
  for d in $(lsblk -d -n -r -b -o NAME,TYPE,SIZE 2>/dev/null </dev/null | while read -r name type size; do
    case $name in ` + strings.Join(pseudo, "|") + `) continue ;; esac
    if [ "$type" = disk ] && [ "${size:-0}" != 0 ]; then echo "$name"; fi
  done); do
    n=$((n + 1))
    if [ "$n" -gt ` + most + ` ]; then echo "disk $d none cap ` + most + `"; continue; fi
    if [ $(($(date +%s) - start)) -ge ` + budget + ` ]; then echo "disk $d none budget"; continue; fi
    tool=
    if command -v smartctl >/dev/null 2>&1; then
      tool=smartctl
    else
      case $d in nvme*) if command -v nvme >/dev/null 2>&1; then tool=nvme; fi ;; esac
    fi
    if [ -z "$tool" ]; then echo "disk $d none tools"; continue; fi
    echo "disk $d $tool"
    if [ "$tool" = smartctl ]; then
      out=$(timeout -s KILL ` + limit + ` smartctl -n standby -H -A "/dev/$d" 2>/dev/null </dev/null)
    else
      out=$(timeout -s KILL ` + limit + ` nvme smart-log "/dev/$d" 2>/dev/null </dev/null)
    fi
    rc=$?
    printf '%s\n' "$out" | health_lines
    echo "exit $rc"
  done
  set +f
fi
`
}

// Command is the command an inspection's SSH session runs; the script
// comes on its standard input, so that the login shell need not be a
// POSIX one.
const Command = "sh -s"

// AcquireCommand is the command of the acquisition mode's SSH session:
// the same script, with the argument acquire.
const AcquireCommand = "sh -s -- acquire"

// ErrHostKeyMismatch is the error (errors.Is) of an inspection refused
// because the server's host key is not the one recorded.
var ErrHostKeyMismatch = errors.New("the SSH host key differs from the recorded one")

// ErrPasswordNeedsHostKey is the error (errors.Is) of an inspection that
// had only a password to log in with and did not send it: no host key is
// recorded for the server, and the target does not allow a password to a
// new one (Target.PasswordToNewHostKey).
var ErrPasswordNeedsHostKey = errors.New("a password goes only to a recorded host key")

// ErrLoginRefused is the error (errors.Is) of an inspection whose login
// the server refused: the key, the password or both, or a server that
// takes none of the ways the target has. It is also that of a server that
// lets the password in and wants it changed before it runs anything. Its
// message names the ways that were tried, never the password.
var ErrLoginRefused = errors.New("the server refused the login")

// ErrKeyRefused is the error (errors.Is) of an ErrLoginRefused login that
// offered the target's key and had it refused: the server does not hold
// it for that user. Not that of a server that takes no key logins, nor of
// one that took the key and asks for more.
var ErrKeyRefused = fmt.Errorf("%w: it does not take the key", ErrLoginRefused)

// HostKeyError is an ErrHostKeyMismatch with both keys, for whoever says it in
// words of their own.
type HostKeyError struct {
	// Shown is the SHA256 fingerprint of the key that the server showed, and
	// Known the one it had to be.
	Shown, Known string

	err error
}

func (e *HostKeyError) Error() string { return e.err.Error() }
func (e *HostKeyError) Unwrap() error { return e.err }

// Tried is what a login that the server refused brought (TriedOf).
type Tried struct {
	// Key says that the target's key was offered, Password that its password
	// was sent.
	Key, Password bool
	// MoreAsked says that the server asked for something else after the
	// password: a second factor, or a new password.
	MoreAsked bool
}

// TriedOf is what the login of an ErrLoginRefused of LogIn brought.
func TriedOf(err error) Tried {
	var refused *refusedError
	if !errors.As(err, &refused) {
		return Tried{}
	}
	return refused.tried
}

// The SSH authentication methods (RFC 4252, RFC 4256).
const (
	methodPublicKey           = "publickey"
	methodPassword            = "password"
	methodKeyboardInteractive = "keyboard-interactive"
)

// standardMethods are the authentication methods the SSH RFCs name (RFC
// 4252, 4256, 4462): of the methods a server offers, the only ones an
// error of a target with a password names.
var standardMethods = []string{"none", methodPublicKey, methodPassword, methodKeyboardInteractive, "hostbased", "gssapi-with-mic", "gssapi-keyex"}

// standardSignals are the signal names of RFC 4254 (section 6.10).
var standardSignals = []string{"ABRT", "ALRM", "FPE", "HUP", "ILL", "INT", "KILL", "PIPE", "QUIT", "SEGV", "TERM", "USR1", "USR2"}

// What ends an error that leaves out what the server said, for a server
// that may know a password.
const (
	// noteNotSent: the password did not go to the server in the
	// connection.
	noteNotSent = "meshi leaves out what the server said: for a login with a password, it shows that only from a connection in which the password went to the server"
	// noteHeld: what the server said holds the password.
	noteHeld = "what the server said holds the password, so meshi does not show it"
	// noteOther: the server may know a password that the login did not
	// send (Target.OtherPasswords).
	noteOther = "meshi leaves out what the server said: it may know a password that this login does not send"
	// noteCut: the error output is longer than meshi keeps.
	noteCut = "the server's error output is longer than meshi keeps, so meshi does not show it"
)

// passwordExpired is what OpenSSH's server writes on the error output
// instead of running a command, when the password must be changed and the
// session has no terminal. meshi asks for none.
const passwordExpired = "Password change required but no TTY available"

// Target is a server to inspect.
type Target struct {
	// Address is the server's host name or IP address.
	Address string
	// Port is the SSH port; 22 when 0.
	Port int
	// User is the login name; root when empty.
	User string
	// Signer is the private key to log in with; nil: none.
	Signer ssh.Signer
	// Password is the password to log in with; "": none. With a key as
	// well, the key is tried first, then the password: by password
	// login, then keyboard-interactive, answering the password to the
	// server's prompts. It is sent only to a server whose host key is
	// KnownHostKey, unless PasswordToNewHostKey is set, and PasswordHeld not.
	Password string
	// PasswordToNewHostKey lets the password go to a server when
	// KnownHostKey is empty: to the host key it presents first, which
	// someone between meshi and the server could present as well.
	PasswordToNewHostKey bool
	// PasswordHeld says why the password goes to a KnownHostKey only, whatever
	// PasswordToNewHostKey allows, and what to do about it: it goes into the
	// errors in place of a word about that setting. Empty: the setting decides.
	PasswordHeld string
	// OtherPasswords are passwords that the server may know and that this
	// login does not send, such as the account's where the host has a login
	// of its own; "" is none. Nothing Run returns holds one of them, and its
	// errors hold nothing at all that the server said (mayShow).
	OtherPasswords []string
	// KnownHostKey is the SHA256 fingerprint of the server's host key
	// that an earlier inspection recorded or somebody confirmed
	// ("SHA256:..."); a server that answers with another key is refused,
	// before any key or password is offered. Empty: the key is trusted on
	// first use and returned in Result.HostKey.
	KnownHostKey string
	// Confirmed says that somebody confirmed KnownHostKey for the host's
	// own login (spec.login.hostKey), so that a server with another key is
	// a matter of setting that login again, not of forgetting a recorded
	// key.
	Confirmed bool
	// Mode is what the login runs: ModeInspect (the zero value) or
	// ModeAcquire.
	Mode Mode
	// Folders has the look at the disks measure the folders two levels
	// deep on each system's root (ump's disks.Options.Folders), not only
	// the known data folders.
	Folders bool
	// Age has the login ask the system how old it is, and whether anybody used it
	// (Result.Age).
	Age bool
	// Now tells the time (Age.Asked); nil: time.Now.
	Now func() time.Time
	// Dial opens the TCP connection; nil: a net.Dialer.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// sendsPassword says whether the target's password may go to the server.
func (t *Target) sendsPassword() bool {
	return t.Password != "" && (t.KnownHostKey != "" || t.PasswordToNewHostKey && t.PasswordHeld == "")
}

// passwords are those that the server may know: the target's, sent or not,
// and the others.
func (t *Target) passwords() []string {
	return slices.DeleteFunc(append([]string{t.Password}, t.OtherPasswords...), func(p string) bool { return p == "" })
}

// knowsOther says whether the server may know a password that the login does
// not send.
func (t *Target) knowsOther() bool {
	return slices.ContainsFunc(t.OtherPasswords, func(p string) bool { return p != "" })
}

// Result is what an inspection found.
type Result struct {
	// Hardware is the server's hardware (source ssh, CollectedAt unset).
	Hardware v1alpha1.HostHardware
	// HostKey is the SHA256 fingerprint of the server's host key.
	HostKey string
	// Readings say what Hardware was read from.
	Readings Readings
	// Disks is what the look at the disks came to; nil when there was
	// none (Collect makes none).
	Disks *Look
	// ByKey says that the target's key let meshi in: it was offered, and no
	// password went to the server.
	ByKey bool
	// Age is what the system said of its age; nil where the target did not ask.
	Age *Age
}

// ErrPasswordInAnswer is the error (errors.Is) of an inspection whose
// answer or facts hold a password of the target, in any letter case: a
// server that knows the password can send it back in its answer, and
// meshi records none of it.
var ErrPasswordInAnswer = errors.New("the server's answer holds the password; meshi records none of it")

// Run inspects a server: it dials the target, checks its host key, runs
// Script in the target's mode and parses its output, then looks at the
// disks (LookAtDisks) on the same connection, within the mode's time
// (Timeout, AcquireTimeout; or ctx's deadline when sooner). A look that
// fails is no error: Result.Disks says why. Where the target asks for it, the
// system's age comes last, within AgeTimeout more.
// LetIn says of its error whether the server had let meshi in before.
// Nothing it returns holds a password that the server may know, the
// target's or one of its OtherPasswords, as Run's errors and facts end up in
// the host's status, its events and the logs. For a target with a password,
// an error holds what the server said (its messages, its error output, login
// methods other than the standard ones) only from a connection in which the
// password went to the server, and then not when it holds the password; for
// one with others, never. An answer whose sections or facts hold one of
// them, in any letter case, is refused, whatever the connection.
func Run(ctx context.Context, t Target) (*Result, error) {
	res, err := run(ctx, t)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(t.passwords(), func(p string) bool { return holdsText(res.Hardware, p) }) {
		return nil, &insideError{fmt.Errorf("inspecting %s: %w", net.JoinHostPort(t.Address, strconv.Itoa(portOf(t))), ErrPasswordInAnswer)}
	}
	return res, nil
}

// insideError is an error of Run that came after the login had gone through.
type insideError struct{ err error }

func (e *insideError) Error() string { return e.err.Error() }
func (e *insideError) Unwrap() error { return e.err }

// LetIn says of an error of Run whether the server let meshi in before it: a system
// runs there that takes the login, and did not say what it was asked.
func LetIn(err error) bool { return errors.As(err, new(*insideError)) }

// portOf is the target's SSH port.
func portOf(t Target) int {
	if t.Port == 0 {
		return 22
	}
	return t.Port
}

// holdsPassword says whether text holds the password as it is, or as
// x/crypto quotes a server's message in its errors (%q).
func holdsPassword(text, password string) bool {
	if strings.Contains(text, password) {
		return true
	}
	quoted := strconv.Quote(password)
	return strings.Contains(text, quoted[1:len(quoted)-1])
}

// holdsFolded is holdsPassword for the password as it is and in any
// letter case: the parsers lower-case some values (a UUID, a MAC
// address). The exact bytes are tried first, as lower-casing turns
// each byte of invalid UTF-8 into U+FFFD, so the lower-cased copies of
// a password that is not valid UTF-8 may not match.
func holdsFolded(text, password string) bool {
	return holdsPassword(text, password) || holdsPassword(strings.ToLower(text), strings.ToLower(password))
}

// words are the words of s with one space between them. The host's status
// has an error on one line, with a space in place of each line break and
// control character: a password with blanks that comes back a word a line
// would stand there as it is.
func words(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
}

// answerHolds says whether a section of the script's output holds the
// password as it is or in any letter case, as the parsers read it,
// before they clean its values: they trim them, cut them to a length,
// drop invalid UTF-8 and lower-case some, so a value recorded may hold
// most of the password but not the whole.
func answerHolds(out, password string) bool {
	for _, text := range Sections(out) {
		if holdsFolded(text, password) || holdsFolded(strings.ToValidUTF8(text, ""), password) {
			return true
		}
	}
	return false
}

// holdsText says whether a value of v, as it is published (its JSON
// form: names, models, serials, quantities), holds the password text
// as it is or in any letter case (holdsFolded).
func holdsText(v any, text string) bool {
	raw, err := json.Marshal(v)
	if err != nil {
		return true
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return true
	}
	var walk func(any) bool
	walk = func(x any) bool {
		switch x := x.(type) {
		case string:
			return holdsFolded(x, text)
		case []any:
			return slices.ContainsFunc(x, walk)
		case map[string]any:
			// the keys are the fields' names
			for _, e := range x {
				if walk(e) {
					return true
				}
			}
		}
		return false
	}
	return walk(doc)
}

// Login is a login that went through (LogIn).
type Login struct {
	// Client runs what comes next on the server.
	Client *ssh.Client
	// HostKey is the SHA256 fingerprint of the host key that the server
	// showed.
	HostKey string
	// ByKey says that the target's key let meshi in: it was offered, and no
	// password went to the server.
	ByKey bool
	// ByPassword says that the password went to the server.
	ByPassword bool

	conn       net.Conn
	addr, user string
	logins     *logins
	// stop ends the hold that the context of the login has on the connection.
	stop func() bool
}

// Release has the connection outlive the context of the login and its
// deadline.
func (in *Login) Release() {
	if in.stop() {
		_ = in.conn.SetDeadline(time.Time{})
	}
}

// Close ends the connection.
func (in *Login) Close() {
	in.stop()
	in.Client.Close()
}

// LogIn logs in to a server: it dials the target, checks its host key before
// anything is sent, and offers the target's key and then its password, as far
// as that may go there. limit is what its context allows it, for its error.
// It returns when ctx ends, whatever the server does, and the connection ends
// with ctx, unless it is released (Release). What Run says of its errors holds
// of these.
func LogIn(ctx context.Context, t Target, limit time.Duration) (*Login, error) {
	if t.Signer == nil && t.Password == "" {
		return nil, errors.New("inspect: no private key and no password to log in with")
	}
	port, user := portOf(t), t.User
	if user == "" {
		user = "root"
	}
	addr := net.JoinHostPort(t.Address, strconv.Itoa(port))
	if t.Signer == nil && !t.sendsPassword() {
		// Nothing to try but a password that must not go out: no
		// connection at all, so no host key is seen or recorded.
		if t.PasswordHeld != "" {
			return nil, fmt.Errorf("inspecting %s: %w, and meshi has recorded none for this server: %s", addr, ErrPasswordNeedsHostKey, t.PasswordHeld)
		}
		return nil, fmt.Errorf("inspecting %s: %w, and meshi has recorded none for this server: set spec.inspection.passwordToNewHostKey on the account to send the password to the key the server presents first (someone between meshi and the server at that moment gets the password), or give the account a key",
			addr, ErrPasswordNeedsHostKey)
	}

	var seen string
	var mismatch error
	logins := &logins{target: &t}
	cfg := &ssh.ClientConfig{
		User:         user,
		Auth:         logins.methods(),
		AuthCallback: logins.observe,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			seen = ssh.FingerprintSHA256(pinned(key))
			switch {
			case t.KnownHostKey == "" || seen == t.KnownHostKey:
				return nil
			case t.Confirmed:
				mismatch = fmt.Errorf("inspecting %s: %w: the server answers with %s, this host's login was set for %s; refusing to log in (if the server was reinstalled or replaced, set the login again)",
					addr, ErrHostKeyMismatch, seen, t.KnownHostKey)
			default:
				mismatch = fmt.Errorf("inspecting %s: %w: the server answers with %s, the first inspection recorded %s; refusing to log in (if the server was reinstalled, make meshi forget the recorded key: with meshi host forget-key, or on Kubernetes by clearing hostKey and loginHostKey in status.inspection of its MeshiHost)",
					addr, ErrHostKeyMismatch, seen, t.KnownHostKey)
			}
			mismatch = &HostKeyError{Shown: seen, Known: t.KnownHostKey, err: mismatch}
			return mismatch
		},
	}

	dial := t.Dial
	if dial == nil {
		dial = new(net.Dialer).DialContext
	}
	conn, err := dial(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("inspecting %s: connecting: %w", addr, err)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	var client *ssh.Client
	ended := ends(ctx, func() {
		var c ssh.Conn
		var chans <-chan ssh.NewChannel
		var reqs <-chan *ssh.Request
		if c, chans, reqs, err = ssh.NewClientConn(conn, addr, cfg); err == nil {
			client = ssh.NewClient(c, chans, reqs)
		}
	})
	if !ended || err != nil { // a login that did not end may still write what is asked below
		stop()
		conn.Close()
		if ended && mismatch != nil {
			return nil, mismatch
		}
		if !ended || timedOut(ctx, err) {
			return nil, fmt.Errorf("inspecting %s: no SSH handshake in time (an %s may take %s)", addr, t.Mode.name(), limit)
		}
		if logins.started {
			return nil, &refusedError{
				msg: fmt.Sprintf("inspecting %s: logging in as %s: %s", addr, user, logins.refusal(err)), key: logins.keyRefused,
				tried: Tried{Key: logins.keyTried, Password: logins.passwordSent, MoreAsked: logins.moreAsked},
			}
		}
		return nil, logins.fail(addr, "logging in as "+user, err)
	}
	return &Login{
		Client: client, HostKey: seen, ByKey: logins.keyTried && !logins.passwordSent, ByPassword: logins.passwordSent,
		conn: conn, addr: addr, user: user, logins: logins, stop: stop,
	}, nil
}

// run is Run before it checks the facts for the passwords (run checks
// the answer they come from).
func run(whole context.Context, t Target) (_ *Result, err error) {
	limit := t.Mode.timeout()
	ctx, cancel := context.WithTimeout(whole, limit)
	defer cancel()
	dial := t.Dial
	if dial == nil {
		dial = new(net.Dialer).DialContext
	}
	var from *intake
	t.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		from = newIntake(conn)
		return from, nil
	}
	in, err := LogIn(ctx, t, limit)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	defer func() {
		if err != nil {
			err = &insideError{err}
		}
	}()
	from.loggedIn()
	server, addr, user, logins := connection{client: in.Client, from: from}, in.addr, in.user, in.logins

	said := ask(t.Mode, func(command string, stdin io.Reader, stdout, stderr io.Writer) error {
		return server.run(ctx, command, stdin, stdout, stderr)
	})
	var notOpened *notOpenedError
	if errors.As(said.err, &notOpened) {
		return nil, logins.fail(addr, "opening a session", notOpened.err)
	}
	if timedOut(ctx, said.err) {
		return nil, fmt.Errorf("inspecting %s: %w", addr, notInTime(t.Mode))
	}

	hw, readings, err := parse(said.stdout.String())
	if err != nil {
		if logins.passwordSent && strings.Contains(said.stderr.String(), passwordExpired) {
			return nil, &refusedError{key: logins.keyRefused, msg: fmt.Sprintf(
				"inspecting %s: logging in as %s: the server wants this password changed at the first login, which meshi does not do: log in once by hand, set a new password, and enter that one",
				addr, user)}
		}
		if said.err != nil {
			msg := fmt.Sprintf("inspecting %s: running the %s script: %s%s", addr, t.Mode.name(), logins.cause(said.err), logins.stderr(said.stderr))
			return nil, errors.New(msg + logins.note())
		}
		if len(t.passwords()) > 0 {
			// lsblk's JSON errors quote the server's output
			var syntax *json.SyntaxError
			var shape *json.UnmarshalTypeError
			switch {
			case errors.As(err, &syntax):
				return nil, fmt.Errorf("inspecting %s: reading lsblk's output: not valid JSON (at byte %d)", addr, syntax.Offset)
			case errors.As(err, &shape):
				return nil, fmt.Errorf("inspecting %s: reading lsblk's output: JSON of another shape (at byte %d)", addr, shape.Offset)
			}
		}
		return nil, fmt.Errorf("inspecting %s: %w", addr, err)
	}
	// the answer as the parsers read it; Run checks the facts as they
	// are recorded
	if slices.ContainsFunc(t.passwords(), func(p string) bool { return answerHolds(said.stdout.String(), p) }) {
		return nil, fmt.Errorf("inspecting %s: %w", addr, ErrPasswordInAnswer)
	}
	// The look has its own time, whatever the hardware took of its own.
	in.Release()
	res := &Result{Hardware: *hw, HostKey: in.HostKey, Readings: readings, ByKey: in.ByKey}
	res.Disks = LookAtDisks(whole, server, disks.Options{Folders: t.Folders}, t.passwords()...)
	if t.Age {
		now := t.Now
		if now == nil {
			now = time.Now
		}
		asked := now()
		res.Age = askAge(whole, server, portOf(t), readings.InMemory)
		res.Age.Asked = asked
	}
	return res, nil
}

// Session runs commands on a server meshi is logged in to, each with its
// exit status, as the Client of ump's library (pkg/install) does: a
// status other than 0 is no error.
type Session interface {
	Run(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
}

// Collect is the part of an inspection after its login: it runs the
// commands of mode in a session somebody else logged in (the provider's
// rescue system) and parses their output, within the mode's time for the
// hardware (or ctx's deadline when sooner). The result has no host key,
// and it does not look at the disks: the session stays open, for that
// (LookAtDisks). An error may quote the server.
func Collect(ctx context.Context, s Session, mode Mode) (*Result, error) {
	ctx, cancel := context.WithTimeout(ctx, mode.timeout())
	defer cancel()
	said := ask(mode, func(command string, stdin io.Reader, stdout, stderr io.Writer) error {
		status, err := s.Run(ctx, command, stdin, stdout, stderr)
		if err == nil && status != 0 {
			err = fmt.Errorf("it ended with exit status %d", status)
		}
		return err
	})
	if timedOut(ctx, said.err) {
		return nil, notInTime(mode)
	}
	hw, readings, err := parse(said.stdout.String())
	switch {
	case err != nil && said.err != nil:
		msg := strings.TrimSpace(said.stderr.String())
		if msg != "" {
			msg = ": " + msg
		}
		return nil, fmt.Errorf("running the %s script: %w%s", mode.name(), said.err, msg)
	case err != nil:
		return nil, err
	}
	return &Result{Hardware: *hw, Readings: readings}, nil
}

// spoken is what the script wrote, within the limits, and why it did not
// end well: its output may read all the same.
type spoken struct {
	stdout, stderr *limitedBuffer
	err            error
}

// ask runs the script of mode with run, which runs a command with its
// input and outputs.
func ask(mode Mode, run func(command string, stdin io.Reader, stdout, stderr io.Writer) error) spoken {
	s := spoken{stdout: &limitedBuffer{max: maxOutput}, stderr: &limitedBuffer{max: maxStderr}}
	s.err = run(mode.command(), strings.NewReader(Script), s.stdout, s.stderr)
	return s
}

// notInTime is the error of a script that ran out of its mode's time.
func notInTime(mode Mode) error {
	return fmt.Errorf("the %s script did not finish in time (an %s may take %s)", mode.name(), mode.name(), mode.timeout())
}

// logins are the ways a target logs in, in order: the key, then the
// password by password login, then by keyboard-interactive. They record
// what the server offered and which ways were tried, for the message of
// a refusal.
type logins struct {
	target *Target
	// started: the server answered the first ("none") attempt with the
	// methods it takes.
	started bool
	// offered are the methods the server took last.
	offered []string
	// keyTried, passwordSent: the key was offered, the password sent.
	keyTried, passwordSent bool
	// keyRefused: the server refused the key.
	keyRefused bool
	// rounds counts the keyboard-interactive rounds that asked
	// something; moreAsked: the server asked again after the password
	// (a second factor, a new password).
	rounds    int
	moreAsked bool
	// notSent, held, other, cut: an error left out what the server said,
	// as the password did not go to the server, as it holds the password,
	// as the server may know another one, as the error output was cut
	// (note).
	notSent, held, other, cut bool
}

func (l *logins) methods() []ssh.AuthMethod {
	var out []ssh.AuthMethod
	if l.target.Signer != nil {
		out = append(out, ssh.PublicKeysCallback(func() ([]ssh.Signer, error) {
			l.keyTried = true
			return []ssh.Signer{l.target.Signer}, nil
		}))
	}
	if l.target.sendsPassword() {
		out = append(out,
			ssh.PasswordCallback(func() (string, error) {
				l.passwordSent = true
				return l.target.Password, nil
			}),
			ssh.KeyboardInteractive(l.answer),
		)
	}
	return out
}

// answer answers the password to every prompt of the first round that
// asks something; a server that asks again (a second factor, a new
// password) gets no second copy of it.
func (l *logins) answer(_, _ string, questions []string, _ []bool) ([]string, error) {
	if len(questions) == 0 {
		return nil, nil
	}
	l.rounds++
	if l.rounds > 1 {
		l.moreAsked = true
		return nil, errors.New("the server asks for more than the password")
	}
	l.passwordSent = true
	answers := make([]string, len(questions))
	for i := range answers {
		answers[i] = l.target.Password
	}
	return answers, nil
}

// observe is the client's AuthCallback: it records the methods the
// server takes and whether it refused the key, and leaves the choice to
// the order of methods().
func (l *logins) observe(ctx *ssh.ClientAuthContext) (ssh.AuthMethod, error) {
	l.started = true
	l.offered = ctx.AllowedMethods
	l.keyRefused = slices.Contains(ctx.TriedMethods, methodPublicKey)
	return nil, nil
}

// mayShow says whether text the server sent may be in an error. For a
// target without any password, always. For one with a password, only from
// a connection in which the password went to the server, and then not
// when the text holds the password, in any letter case and with any blanks
// between its words (words): a server that did not get it in
// this connection may know it all the same (from an earlier one), and
// hiding only the texts that hold it would tell whoever reads the
// host's status whether a text the server chose (or someone between
// meshi and the server, before the host key is checked) holds it. For the
// same reason never where the server may know a password that the login does
// not send. So it looks at the server's words alone, never at meshi's own.
// What it leaves out, note says.
func (l *logins) mayShow(text string) bool {
	switch p := l.target.Password; {
	case l.target.knowsOther():
		l.other = true
		return false
	case p == "":
		return true
	case !l.passwordSent:
		l.notSent = true
		return false
	case holdsFolded(text, p), holdsFolded(words(text), words(p)):
		l.held = true
		return false
	}
	return true
}

// note ends an error that left out what the server said: why; "" when
// nothing was left out.
func (l *logins) note() string {
	var notes []string
	if l.notSent {
		notes = append(notes, noteNotSent)
	}
	if l.held {
		notes = append(notes, noteHeld)
	}
	if l.other {
		notes = append(notes, noteOther)
	}
	if l.cut {
		notes = append(notes, noteCut)
	}
	if len(notes) == 0 {
		return ""
	}
	return "; " + strings.Join(notes, "; ")
}

// fail is the error of a failed step: err wrapped, for a target without
// any password; for one with a password, err's message as cause gives it.
func (l *logins) fail(addr, step string, err error) error {
	if len(l.target.passwords()) == 0 {
		return fmt.Errorf("inspecting %s: %s: %w", addr, step, err)
	}
	return fmt.Errorf("inspecting %s: %s: %s%s", addr, step, l.cause(err), l.note())
}

// disconnectMessage finds x/crypto's message of a server that hung up:
// the reason's number and the server's words, quoted.
var disconnectMessage = regexp.MustCompile(`ssh: disconnect, reason (\d+): ("(?:[^"\\]|\\.)*")`)

// cause is err's message for an error of the target: as it is, for a
// target without any password. For one with a password, the parts the
// server cannot choose (an exit status, a standard signal, the reason
// of a refused channel or of a disconnect, the connection's own
// errors) and the server's words as mayShow lets them.
func (l *logins) cause(err error) string {
	if len(l.target.passwords()) == 0 {
		return err.Error()
	}
	var exit *ssh.ExitError
	var rejected *ssh.OpenChannelError
	var missing *ssh.ExitMissingError
	var connection *net.OpError
	switch {
	case errors.As(err, &exit):
		msg := fmt.Sprintf("Process exited with status %d", exit.ExitStatus())
		if sig := exit.Signal(); sig != "" {
			if slices.Contains(standardSignals, sig) || l.mayShow(sig) {
				msg += fmt.Sprintf(" from signal %q", sig)
			} else {
				msg += " from a signal"
			}
		}
		if m := exit.Msg(); m != "" && l.mayShow(m) {
			msg += fmt.Sprintf(". Reason was: %q", m)
		}
		return msg
	case errors.As(err, &rejected):
		msg := "ssh: rejected: " + rejected.Reason.String()
		if m := rejected.Message; m != "" && l.mayShow(m) {
			msg += fmt.Sprintf(" (%q)", m)
		}
		return msg
	case errors.As(err, &missing):
		return missing.Error()
	}
	if m := disconnectMessage.FindStringSubmatch(err.Error()); m != nil {
		msg := "ssh: disconnect, reason " + m[1]
		text, uerr := strconv.Unquote(m[2])
		if uerr != nil {
			text = m[2]
		}
		if text != "" && l.mayShow(text) {
			msg += ": " + m[2]
		}
		return msg
	}
	switch {
	case errors.As(err, &connection):
		return connection.Error()
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "the server closed the connection"
	case l.mayShow(err.Error()):
		return err.Error()
	}
	return "the SSH connection failed"
}

// stderr is the script's error output for an error: ": <output>", or ""
// when there is none or it may not show (mayShow; for a target with a
// password, not when it was cut either, as a password across the cut
// would show in part).
func (l *logins) stderr(b *limitedBuffer) string {
	out := strings.TrimSpace(b.String())
	switch {
	case out == "":
		return ""
	case l.target.Password != "" && l.passwordSent && b.cut:
		l.cut = true
		return ""
	case !l.mayShow(b.String()):
		return ""
	}
	return ": " + out
}

// refusal says, in a line, why the server let meshi in by none of its
// ways: which were tried and refused, which the server does not take,
// a second question after the password, and a password that was not
// sent. It puts in no password of its own; what the server sent goes in
// as mayShow lets it, and of the methods it offers, for a target with a
// password, only the standard ones.
func (l *logins) refusal(err error) string {
	t := l.target
	takes := func(methods ...string) bool {
		for _, m := range methods {
			if slices.Contains(l.offered, m) {
				return true
			}
		}
		return false
	}
	var refused, notes []string
	if l.keyTried {
		refused = append(refused, "the key")
	}
	if l.passwordSent {
		refused = append(refused, "the password")
	}
	if t.Signer != nil && !l.keyTried && !takes(methodPublicKey) {
		notes = append(notes, "it takes no key logins")
	}
	if t.Password != "" && !l.passwordSent {
		switch {
		case !t.sendsPassword():
			why := "spec.inspection.passwordToNewHostKey sends it to the key the server presents first"
			if t.PasswordHeld != "" {
				why = t.PasswordHeld
			}
			notes = append(notes, "the password was not sent: "+ErrPasswordNeedsHostKey.Error()+
				", and meshi has recorded none for this server ("+why+")")
		case !takes(methodPassword, methodKeyboardInteractive):
			notes = append(notes, "it takes no password logins")
		}
	}
	msg := "the server took none of meshi's ways to log in"
	switch {
	case l.moreAsked:
		// It asked again after the password: whether the password was
		// right, it does not say.
		msg = "the server asks for more than the password (a second factor, or a new password), which meshi does not answer"
		if l.keyTried {
			msg += "; it refused the key"
		}
	case len(refused) > 0:
		msg = "the server refused " + strings.Join(refused, " and ")
	}
	offered := l.offered
	if len(t.passwords()) > 0 {
		offered = slices.DeleteFunc(slices.Clone(offered), func(m string) bool { return !slices.Contains(standardMethods, m) })
	}
	if len(offered) > 0 && !l.moreAsked && (len(refused) == 0 || len(notes) > 0) {
		msg += " (it offers " + strings.Join(offered, ", ") + ")"
	}
	if len(notes) > 0 {
		msg += "; " + strings.Join(notes, "; ")
	}
	if err != nil && !l.moreAsked && !strings.Contains(err.Error(), "unable to authenticate") {
		msg += ": " + l.cause(err)
	}
	return msg + l.note()
}

// refusedError is ErrLoginRefused with its message; key says that the
// server refused the key (ErrKeyRefused), tried what the login brought.
type refusedError struct {
	msg   string
	key   bool
	tried Tried
}

func (e *refusedError) Error() string { return e.msg }

func (e *refusedError) Unwrap() error {
	if e.key {
		return ErrKeyRefused
	}
	return ErrLoginRefused
}

// timedOut says whether err is the end of the inspection's time: its
// context's, or the connection's deadline that is set to it.
func timedOut(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, os.ErrDeadlineExceeded)
}

// limitedBuffer keeps the first max bytes written to it and takes the
// rest without keeping it, so that the server's output is read to its
// end. It has Write alone: io.Copy, with which x/crypto fills a
// session's Stdout and Stderr, would use an io.ReaderFrom (a
// bytes.Buffer's) and skip the limit.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
	// cut: more than max bytes came.
	cut bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if room := b.max - b.buf.Len(); n > room {
		b.cut = true
		p = p[:max(room, 0)]
	}
	b.buf.Write(p)
	return n, nil
}

// String is what the buffer kept.
func (b *limitedBuffer) String() string { return b.buf.String() }

// Len is the number of bytes the buffer kept.
func (b *limitedBuffer) Len() int { return b.buf.Len() }
