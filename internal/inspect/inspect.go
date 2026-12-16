// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package inspect reads a server's hardware over SSH: it logs in with a
// key, a password or the key first and then the password, checks the
// server's host key (trust on first use, then only that key; a password
// goes only to a recorded key unless the caller allows otherwise), runs
// one POSIX shell script of read-only commands and parses its output. The
// parsers are pure functions of the script's sections.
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

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// Timeout is how long an inspection may take, from dialing to the end of
// the script.
const Timeout = 60 * time.Second

// maxOutput is the most of the script's output that is kept.
const maxOutput = 4 << 20

// maxStderr is the most of the script's error output that is kept.
const maxStderr = 4096

// Script is what an inspection runs, with sh, on the server: read-only
// commands, each section after a marker line, the output in the C
// locale. Commands that are missing leave their section empty.
const Script = `export LC_ALL=C
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
section() { echo; echo "==== meshi-inspect: $1 ===="; }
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
lsblk -J -b -d -o NAME,SIZE,ROTA,TYPE,TRAN,MODEL,SERIAL 2>/dev/null
section net
for d in /sys/class/net/*; do
  [ -e "$d/device" ] || continue
  printf '%s %s %s\n' "${d##*/}" "$(cat "$d/address" 2>/dev/null)" "$(cat "$d/speed" 2>/dev/null)"
done
section end
`

// Command is the command the SSH session runs; the script comes on its
// standard input, so that the login shell need not be a POSIX one.
const Command = "sh -s"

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
// takes none of the ways the target has. Its message names the ways that
// were tried, never the password.
var ErrLoginRefused = errors.New("the server refused the login")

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

// What ends an error of a target with a password that leaves out what
// the server said.
const (
	// noteNotSent: the password did not go to the server in the
	// connection.
	noteNotSent = "meshi leaves out what the server said: for an account with a password, it shows that only from a connection in which the password went to the server"
	// noteHeld: what the server said holds the password.
	noteHeld = "what the server said holds the account's password, so meshi does not show it"
	// noteCut: the error output is longer than meshi keeps.
	noteCut = "the server's error output is longer than meshi keeps, so meshi does not show it"
)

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
	// KnownHostKey, unless PasswordToNewHostKey is set.
	Password string
	// PasswordToNewHostKey lets the password go to a server when
	// KnownHostKey is empty: to the host key it presents first, which
	// someone between meshi and the server could present as well.
	PasswordToNewHostKey bool
	// KnownHostKey is the SHA256 fingerprint of the server's host key
	// that an earlier inspection recorded ("SHA256:..."); a server that
	// answers with another key is refused, before any key or password
	// is offered. Empty: the key is trusted on first use and returned in
	// Result.HostKey.
	KnownHostKey string
}

// sendsPassword says whether the target's password may go to the server.
func (t *Target) sendsPassword() bool {
	return t.Password != "" && (t.KnownHostKey != "" || t.PasswordToNewHostKey)
}

// Result is what an inspection found.
type Result struct {
	// Hardware is the server's hardware (source ssh, CollectedAt unset).
	Hardware v1alpha1.HostHardware
	// HostKey is the SHA256 fingerprint of the server's host key.
	HostKey string
}

// ErrPasswordInAnswer is the error (errors.Is) of an inspection whose
// facts hold the target's password: a server that got the password can
// send it back in its answer, and meshi records none of it.
var ErrPasswordInAnswer = errors.New("the server's answer holds the account's password; meshi records none of it")

// Run inspects a server: it dials the target, checks its host key, runs
// Script and parses its output, within Timeout (or ctx's deadline when
// sooner). Nothing it returns holds the target's password, as Run's
// errors and facts end up in the host's status, its events and the
// logs. For a target with a password, an error holds what the server
// said (its messages, its error output, login methods other than the
// standard ones) only from a connection in which the password went to
// the server, and then not when it holds the password; facts that hold
// the password are refused, whatever the connection.
func Run(ctx context.Context, t Target) (*Result, error) {
	res, err := run(ctx, t)
	if err != nil {
		return nil, err
	}
	if t.Password != "" && holdsText(res.Hardware, t.Password) {
		return nil, fmt.Errorf("inspecting %s: %w", net.JoinHostPort(t.Address, strconv.Itoa(portOf(t))), ErrPasswordInAnswer)
	}
	return res, nil
}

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

// holdsText says whether a value of v, as it is published (its JSON
// form: names, models, serials, quantities), holds the password text
// (holdsPassword).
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
			return holdsPassword(x, text)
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

// run is Run before the password is taken out of what it returns.
func run(ctx context.Context, t Target) (*Result, error) {
	if t.Signer == nil && t.Password == "" {
		return nil, errors.New("inspect: no private key and no password to log in with")
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	port, user := portOf(t), t.User
	if user == "" {
		user = "root"
	}
	addr := net.JoinHostPort(t.Address, strconv.Itoa(port))
	if t.Signer == nil && !t.sendsPassword() {
		// Nothing to try but a password that must not go out: no
		// connection at all, so no host key is seen or recorded.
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
			// a host certificate is pinned by its key: a renewed one
			// (another serial, another validity) is the same server
			if cert, ok := key.(*ssh.Certificate); ok {
				key = cert.Key
			}
			seen = ssh.FingerprintSHA256(key)
			if t.KnownHostKey != "" && seen != t.KnownHostKey {
				mismatch = fmt.Errorf("inspecting %s: %w: the server answers with %s, the first inspection recorded %s; refusing to log in (if the server was reinstalled, clear status.inspection.hostKey of its MeshiHost)",
					addr, ErrHostKeyMismatch, seen, t.KnownHostKey)
				return mismatch
			}
			return nil
		},
	}

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("inspecting %s: connecting: %w", addr, err)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		conn.Close()
		if mismatch != nil {
			return nil, mismatch
		}
		if timedOut(ctx, err) {
			return nil, fmt.Errorf("inspecting %s: no SSH handshake in time (an inspection may take %s)", addr, Timeout)
		}
		if logins.started {
			return nil, &refusedError{msg: fmt.Sprintf("inspecting %s: logging in as %s: %s", addr, user, logins.refusal(err))}
		}
		return nil, logins.fail(addr, "logging in as "+user, err)
	}
	client := ssh.NewClient(c, chans, reqs)
	defer client.Close()

	session, err := client.NewSession()
	if err != nil {
		return nil, logins.fail(addr, "opening a session", err)
	}
	defer session.Close()
	stdout := &limitedBuffer{max: maxOutput}
	stderr := &limitedBuffer{max: maxStderr}
	session.Stdin = strings.NewReader(Script)
	session.Stdout, session.Stderr = stdout, stderr
	runErr := session.Run(Command)
	if timedOut(ctx, runErr) {
		return nil, fmt.Errorf("inspecting %s: the inspection script did not finish in time (an inspection may take %s)", addr, Timeout)
	}

	hw, err := Parse(stdout.String())
	if err != nil {
		if runErr != nil {
			msg := fmt.Sprintf("inspecting %s: running the inspection script: %s%s", addr, logins.cause(runErr), logins.stderr(stderr))
			return nil, errors.New(msg + logins.note())
		}
		if t.Password != "" {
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
	return &Result{Hardware: *hw, HostKey: seen}, nil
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
	// rounds counts the keyboard-interactive rounds that asked
	// something; moreAsked: the server asked again after the password
	// (a second factor).
	rounds    int
	moreAsked bool
	// notSent, held, cut: an error left out what the server said, as
	// the password did not go to the server, as it holds the password,
	// as the error output was cut (note).
	notSent, held, cut bool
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
// asks something; a server that asks again (a second factor) gets no
// second copy of it.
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
// server takes and leaves the choice to the order of methods().
func (l *logins) observe(ctx *ssh.ClientAuthContext) (ssh.AuthMethod, error) {
	l.started = true
	l.offered = ctx.AllowedMethods
	return nil, nil
}

// mayShow says whether text the server sent may be in an error. For a
// target without a password, always. For one with a password, only from
// a connection in which the password went to the server, and then not
// when the text holds the password: a server that did not get it in
// this connection may know it all the same (from an earlier one), and
// hiding only the texts that hold it would tell whoever reads the
// host's status whether a text the server chose (or someone between
// meshi and the server, before the host key is checked) holds it. So
// it looks at the server's words alone, never at meshi's own. What it
// leaves out, note says.
func (l *logins) mayShow(text string) bool {
	switch p := l.target.Password; {
	case p == "":
		return true
	case !l.passwordSent:
		l.notSent = true
		return false
	case holdsPassword(text, p):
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
	if l.cut {
		notes = append(notes, noteCut)
	}
	if len(notes) == 0 {
		return ""
	}
	return "; " + strings.Join(notes, "; ")
}

// fail is the error of a failed step: err wrapped, for a target without
// a password; for one with a password, err's message as cause gives it.
func (l *logins) fail(addr, step string, err error) error {
	if l.target.Password == "" {
		return fmt.Errorf("inspecting %s: %s: %w", addr, step, err)
	}
	return fmt.Errorf("inspecting %s: %s: %s%s", addr, step, l.cause(err), l.note())
}

// disconnectMessage finds x/crypto's message of a server that hung up:
// the reason's number and the server's words, quoted.
var disconnectMessage = regexp.MustCompile(`ssh: disconnect, reason (\d+): ("(?:[^"\\]|\\.)*")`)

// cause is err's message for an error of the target: as it is, for a
// target without a password. For one with a password, the parts the
// server cannot choose (an exit status, a standard signal, the reason
// of a refused channel or of a disconnect, the connection's own
// errors) and the server's words as mayShow lets them.
func (l *logins) cause(err error) string {
	if l.target.Password == "" {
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
			notes = append(notes, "the password was not sent: "+ErrPasswordNeedsHostKey.Error()+
				", and meshi has recorded none for this server (spec.inspection.passwordToNewHostKey sends it to the key the server presents first)")
		case !takes(methodPassword, methodKeyboardInteractive):
			notes = append(notes, "it takes no password logins")
		}
	}
	msg := "the server took none of meshi's ways to log in"
	switch {
	case l.moreAsked:
		// It asked again after the password: whether the password was
		// right, it does not say.
		msg = "the server asks for more than the password (a second factor), which meshi does not answer"
		if l.keyTried {
			msg += "; it refused the key"
		}
	case len(refused) > 0:
		msg = "the server refused " + strings.Join(refused, " and ")
	}
	offered := l.offered
	if t.Password != "" {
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

// refusedError is ErrLoginRefused with its message.
type refusedError struct{ msg string }

func (e *refusedError) Error() string { return e.msg }
func (e *refusedError) Unwrap() error { return ErrLoginRefused }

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
