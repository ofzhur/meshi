// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sshlogin

import (
	"context"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// Whose login a Shell is, for the audit log and the page.
const (
	// WhoseRescue: the server waits in the ISP's rescue system.
	WhoseRescue = "rescue"
	// WhoseHost: the host has a login of its own (spec.login).
	WhoseHost = "host"
	// WhoseInstalled: the administrator of a system that meshi installed.
	WhoseInstalled = "installed"
	// WhoseAccount: the SSH settings of the host's account.
	WhoseAccount = "account"
)

// Shell is where a terminal on a host logs in: what a person sees, and confirms
// once, before it does.
type Shell struct {
	Whose   string
	User    string
	Address string
	Port    int
	// HostKey is the SHA256 fingerprint of the only host key that the login
	// goes to; "" where meshi knows none, and then there is no login.
	HostKey string
}

// ShellOf is where a terminal on h logs in: where an inspection does, but in the
// rescue system while the server waits there. That comes first: the other logins
// are for the server's own system. acct is an empty account where the host's is
// gone.
func ShellOf(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) Shell {
	if w := h.Status.Waiting; v1alpha1.WaitsInRescue(h) {
		return Shell{Whose: WhoseRescue, User: v1alpha1.DefaultLoginUser, Address: w.Address, Port: v1alpha1.DefaultLoginPort, HostKey: fingerprint(w.HostKey)}
	}
	s := Shell{
		Whose: WhoseAccount, User: v1alpha1.LoginUser(h, acct), Address: h.Status.Addresses.IPv4,
		Port: v1alpha1.LoginPort(h, acct), HostKey: v1alpha1.KnownHostKey(h),
	}
	switch {
	case h.Spec.Login != nil:
		s.Whose = WhoseHost
	case v1alpha1.RunsInstalledSystem(h):
		s.Whose = WhoseInstalled
	}
	return s
}

// fingerprint is the SHA256 fingerprint of a public key as a line of known_hosts
// has it without the address; "" for one that cannot be read.
func fingerprint(line string) string {
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return ""
	}
	return ssh.FingerprintSHA256(key)
}

// Text says which login it is, in the form in which a person confirms it and the
// host's annotation keeps it: "root 22 SHA256:..."; "" without a host key.
func (s Shell) Text() string {
	if s.HostKey == "" {
		return ""
	}
	return fmt.Sprintf("%s %d %s", s.User, s.Port, s.HostKey)
}

// Missing says why meshi has nothing to log in to there with; "" when it has
// something. Whether the Secrets hold what they should shows only at the login.
func (s Shell) Missing(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) string {
	if s.Whose != WhoseRescue && s.Whose != WhoseInstalled {
		return v1alpha1.NoLogin(h, acct)
	}
	if in := acct.Spec.Inspection; in != nil && in.SSHKeyRef != nil {
		return ""
	}
	if s.Whose == WhoseRescue {
		return "the rescue system that the server waits in lets in the account's key only, and the account has none"
	}
	return "the system that meshi installed lets in the account's key only, and the account has none"
}

// ShellTarget is the login of a terminal, with what it logs in with. It goes to the
// host key of s and to no other: without one it is an error, whatever the account
// allows its password.
func (l Logins) ShellTarget(ctx context.Context, s Shell, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) (inspect.Target, error) {
	if s.HostKey == "" {
		return inspect.Target{}, errors.New("meshi knows no host key of the server")
	}
	if why := s.Missing(h, acct); why != "" {
		return inspect.Target{}, errors.New(why)
	}
	if s.Whose != WhoseRescue {
		target, err := l.Target(ctx, h, acct)
		if err != nil {
			return inspect.Target{}, err
		}
		if target.User != s.User || target.Port != s.Port || target.Address != s.Address || target.KnownHostKey != s.HostKey {
			return inspect.Target{}, errors.New("the host's login is another one by now")
		}
		target.PasswordToNewHostKey = false
		return target, nil
	}
	signer, _, err := sshkey.Load(ctx, l.Secrets, acct)
	if err != nil {
		return inspect.Target{}, err
	}
	return inspect.Target{Address: s.Address, Port: s.Port, User: s.User, Signer: signer, KnownHostKey: s.HostKey, Dial: l.Dial}, nil
}

// ErrNoTerminal is the error (errors.Is) of an OpenTerminal whose server gives no
// terminal for this login: "restrict" or "no-pty" beside the key in
// authorized_keys, or PermitTTY no.
var ErrNoTerminal = errors.New("the server gives no terminal")

// terminalKind is what the server's programs learn of the terminal (TERM).
const terminalKind = "xterm-256color"

// Terminal is a shell in a terminal on a server.
//
// It does without x/crypto's Session, which reads the requests of the server only
// once the shell started, and none after an exit status that it cannot read: 16
// more of them, and the library reads nothing of the connection any more, also not
// that it ended. Whoever waits there then waits for good.
type Terminal struct {
	// Input is what is typed; Output and Errors what the shell shows. They are
	// read at the reader's own speed: what is not read stops the server.
	Input          io.Writer
	Output, Errors io.Reader

	login   *inspect.Login
	line    *Line
	channel ssh.Channel
	// over is closed once the shell or the connection ended, and exited says that
	// the server told how the shell did.
	over   chan struct{}
	exited bool
}

// OpenTerminal opens a terminal of that size on the connection of in, whose line is
// line, and a shell in it. It asks for nothing else: no agent, no forwarding, no
// environment. It owns the connection then (Close); after an error it is the
// caller's. It returns when ctx ends, whatever the server does.
func OpenTerminal(ctx context.Context, in *inspect.Login, line *Line, cols, rows int) (*Terminal, error) {
	type result struct {
		terminal *Terminal
		err      error
	}
	done := make(chan result, 1)
	go func() {
		t, err := openTerminal(in, line, cols, rows)
		done <- result{t, err}
	}()
	select {
	case r := <-done:
		return r.terminal, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func openTerminal(in *inspect.Login, line *Line, cols, rows int) (*Terminal, error) {
	ch, requests, err := in.Client.OpenChannel("session", nil)
	if err != nil {
		return nil, fmt.Errorf("opening a session: %w", err)
	}
	t := &Terminal{
		Input: ch, Output: line.output(ch), Errors: line.output(ch.Stderr()),
		login: in, line: line, channel: ch, over: make(chan struct{}),
	}
	go t.answer(requests)
	// RFC 4254, section 6.2, with the pixels of a usual font for programs that ask.
	// What is typed is UTF-8, for the line editor of the terminal itself; a 0 ends
	// the modes.
	ok, err := ch.SendRequest("pty-req", true, ssh.Marshal(struct {
		Kind                      string
		Cols, Rows, Width, Height uint32
		Modes                     string
	}{terminalKind, uint32(cols), uint32(rows), uint32(cols * 8), uint32(rows * 8), string([]byte{ssh.IUTF8, 0, 0, 0, 1, 0})}))
	switch {
	case err != nil:
		return nil, fmt.Errorf("asking for a terminal: %w", err)
	case !ok:
		return nil, ErrNoTerminal
	}
	switch ok, err = ch.SendRequest("shell", true, nil); {
	case err != nil:
		return nil, fmt.Errorf("starting a shell: %w", err)
	case !ok:
		return nil, errors.New("the server starts no shell")
	}
	return t, nil
}

// answer reads the requests of the server until it ends the shell, or the
// connection does. It does nothing for them.
func (t *Terminal) answer(requests <-chan *ssh.Request) {
	defer close(t.over)
	for r := range requests {
		if r.Type == "exit-status" || r.Type == "exit-signal" {
			t.exited = true
		}
		if r.WantReply {
			_ = r.Reply(false, nil)
		}
	}
}

// Resize tells the server the terminal's new size.
func (t *Terminal) Resize(cols, rows int) error {
	_, err := t.channel.SendRequest("window-change", false, ssh.Marshal(struct{ Cols, Rows, Width, Height uint32 }{
		uint32(cols), uint32(rows), uint32(cols * 8), uint32(rows * 8),
	}))
	return err
}

// Wait returns once the shell ended, and says whether it did: false where the
// connection broke, or was closed, instead.
func (t *Terminal) Wait() bool {
	<-t.over
	return t.exited
}

// Alive asks the server for a sign of life, and returns once it answered: any
// answer will do. The error is that of a connection that ended.
func (t *Terminal) Alive() error {
	_, _, err := t.login.Client.SendRequest("keepalive@openssh.com", true, nil)
	return err
}

// Full says that meshi takes nothing from the server until more of what the shell
// showed was read, so that no sign of life can come (Line).
func (t *Terminal) Full() bool { return t.line.Full() }

// Close ends the connection, and with it the shell: it gets the hangup that every
// lost connection gives. Whoever reads or writes there learns it, unless the server
// brought x/crypto to a stop: one way is left to it. After 1 GiB of output (64 GiB
// with AES) the library asks for new keys, and a server that never answers that and
// has the library answer it 64 times more stops it for good.
func (t *Terminal) Close() { t.login.Close() }
