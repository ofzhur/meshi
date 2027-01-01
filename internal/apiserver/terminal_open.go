// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/sshlogin"
)

// This file is what comes before the shell of a terminal: each thing that has to
// be true, looked at again right before the login and past the cache, and the
// sentence for each that is not. No sentence holds a word of the server's.

// The reasons of a terminal's end.
const (
	endExited       = "exited"
	endClosed       = "closed"
	endServerGone   = "server-gone"
	endIdle         = "idle"
	endTimeLimit    = "time-limit"
	endSessionEnded = "session-ended"
	endNotAllowed   = "not-allowed"
	endTurnedOff    = "turned-off"
	endHostChanged  = "host-changed"
	endNotChecked   = "not-checked"
	endStopping     = "stopping"
	endNotOpened    = "not-opened"
)

// What stood in the way of a terminal that did not open. The first five can be
// known before (terminalProblem).
const (
	problemOperation    = "operation"
	problemHalfWritten  = "half-written"
	problemNoIPv4       = "no-ipv4"
	problemNoSSH        = "no-ssh"
	problemNoLogin      = "no-login"
	problemNoHost       = "no-host"
	problemOwnServer    = "own-server"
	problemNoAnswer     = "no-answer"
	problemNoHostKey    = "no-host-key"
	problemFactor       = "factor"
	problemLoginChanged = "login-changed"
	problemNotLooked    = "not-looked"
	problemConfirm      = "confirm"
	problemCredentials  = "credentials"
	problemHostKey      = "host-key"
	problemRefused      = "refused"
	problemMoreAsked    = "new-password"
	problemNoTerminal   = "no-terminal"
	problemBroken       = "broken"
	problemTooMany      = "too-many"
	problemMessage      = "message"
)

// The two sentences for a server without SSH. meshi knows no field that says that
// somebody else's system has none, so Talos is an example.
const (
	noSSH       = "This server does not accept SSH, so there is no terminal for it."
	noSSHSystem = "Some systems have no SSH at all, Talos for example: use talosctl there."
)

// terminalEnd is the last message of a terminal: why it ended, or did not open.
type terminalEnd struct {
	Type   string `json:"type"`
	Reason string `json:"reason"`
	// Problem says what stood in the way (not-opened, not-allowed).
	Problem string `json:"problem,omitempty"`
	// Message is for the person.
	Message string `json:"message"`
	// Factor is, of the problem factor, how the person proves their second
	// factor (code, sign_in), or why they cannot.
	Factor string `json:"factor,omitempty"`
	// HostKey is, of the problem host-key, the fingerprint that the server
	// showed, and KnownHostKey the one that meshi knows.
	HostKey      string `json:"hostKey,omitempty"`
	KnownHostKey string `json:"knownHostKey,omitempty"`

	// denied says that a right was missing: that is an access.denied.
	denied *apiError
}

// over is the end of a terminal for reason.
func over(reason, message string) *terminalEnd {
	return &terminalEnd{Type: "ended", Reason: reason, Message: message}
}

// notOpened is the end of one that problem keeps from opening.
func notOpened(problem, format string, args ...any) *terminalEnd {
	return &terminalEnd{Type: "ended", Reason: endNotOpened, Problem: problem, Message: fmt.Sprintf(format, args...)}
}

func notChecked() *terminalEnd { return over(endNotChecked, "meshi cannot check your session now.") }

// terminalOpen is the first message of the page.
type terminalOpen struct {
	Type string `json:"type"`
	// Page is the value of the page, where the session needs one with every
	// request (an http address): a browser sends none with a handshake.
	Page string `json:"page"`
	// Ticket is the proof of the second factor (X-Meshi-Factor elsewhere).
	Ticket string `json:"ticket"`
	// Login is the login that the person saw: "root 22 SHA256:...".
	Login string `json:"login"`
	// Looked says that they confirmed its host key now.
	Looked bool `json:"looked"`
	// Confirm is the host's name, typed for one that a cluster claimed.
	Confirm string `json:"confirm"`
	Cols    int    `json:"cols"`
	Rows    int    `json:"rows"`
}

// terminalProblem says why a terminal on h cannot work now, as far as meshi knows
// without asking the server: a problem and its sentence; "" for none. It is the
// same for everybody.
func terminalProblem(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, login sshlogin.Shell) (problem, message string) {
	switch {
	case v1alpha1.StepsActive(h):
		op := h.Status.LastOperation
		return problemOperation, fmt.Sprintf("%s is under way, asked for by %s: wait for it.", operationWords(op.Action), v1alpha1.PersonText(op.RequestedBy))
	case v1alpha1.HalfWritten(h) && h.Spec.ConsumerRef != nil:
		return problemHalfWritten, "An install did not finish: its cluster installs again."
	case v1alpha1.HalfWritten(h):
		return problemHalfWritten, "An install did not finish: install again or release it."
	case !isIPv4(login.Address):
		return problemNoIPv4, "The host has no IPv4 address."
	case v1alpha1.RunsWithoutSSH(h):
		return problemNoSSH, noSSH + " " + noSSHSystem
	}
	if why := login.Missing(h, acct); why != "" {
		return problemNoLogin, "meshi has nothing to log in with: " + why + "."
	}
	return "", ""
}

// operationWords names an operation at the start of a sentence.
func operationWords(action string) string {
	if action == v1alpha1.ActionInstall {
		return "An install"
	}
	return "The operation " + action
}

// isIPv4 says whether an address is one of IPv4: a name would be looked up, and
// lead anywhere.
func isIPv4(address string) bool {
	ip, err := netip.ParseAddr(address)
	return err == nil && ip.Is4()
}

// allowed looks whether the person may have a terminal on this host now: the
// setting, the session and its user, and the right; with live past the cache. The
// error is that nobody can say.
func (t *terminal) allowed(live bool) (*terminalEnd, error) {
	s := t.s
	if !s.terminalsOn() {
		return over(endTurnedOff, "Terminals were turned off."), nil
	}
	ctx, cancel := context.WithTimeout(t.ctx, s.terminalLimits.read)
	defer cancel()
	if err := t.ps.Check(ctx, live); err != nil {
		return sessionEnd(err)
	}
	return t.mayShell(), nil
}

// mayShell looks at the right alone, as the last check of the session found it: in
// the host's namespace, and in all of them for meshi's own server.
func (t *terminal) mayShell() *terminalEnd {
	p := t.ps.Principal()
	switch {
	case !p.Can(authz.HostsShell, t.ns):
		e := over(endNotAllowed, "You may not open terminals on this host any more.")
		e.denied = shellDenied(p, t.ns)
		return e
	case t.own && !p.Can(authz.HostsShell, authz.AllNamespaces):
		e := over(endNotAllowed, "meshi itself runs on this server, as far as it can tell, or --node-addresses names it. Whoever is root there can take any role. "+
			"So a terminal there needs the role admin in all namespaces.")
		e.Problem, e.denied = problemOwnServer, shellDenied(p, authz.AllNamespaces)
		return e
	}
	return nil
}

func shellDenied(p *authz.Principal, ns string) *apiError {
	ae := errForbidden("%s does not hold the permission %s", principalName(p), authz.HostsShell)
	ae.denial = &denial{permission: authz.HostsShell, namespace: ns}
	return ae
}

// sessionEnd is the end for a session that ended, or err itself where nobody can
// say whether it did.
func sessionEnd(err error) (*terminalEnd, error) {
	var ae *authz.AuthError
	if !errors.As(err, &ae) || ae.Status != http.StatusUnauthorized {
		return nil, err
	}
	return over(endSessionEnded, ae.Message), nil
}

// hostNow reads the host and its account, with live past the cache. The account is
// an empty one where it is gone.
func (s *Server) hostNow(ctx context.Context, ns, name string, live bool) (*v1alpha1.MeshiHost, *v1alpha1.MeshiAccount, error) {
	from := client.Reader(s.opts.Client)
	if live {
		from = s.reader
	}
	var h v1alpha1.MeshiHost
	if err := from.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &h); err != nil {
		return nil, nil, err
	}
	var acct v1alpha1.MeshiAccount
	if err := from.Get(ctx, types.NamespacedName{Namespace: ns, Name: h.Spec.AccountRef.Name}, &acct); err != nil {
		if !apierrors.IsNotFound(err) {
			return nil, nil, err
		}
		acct = v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: h.Spec.AccountRef.Name}}
	}
	return &h, &acct, nil
}

// open decides whether the terminal opens, and opens it: a shell on the server, or
// why there is none.
func (t *terminal) open(in *terminalOpen) (*sshlogin.Terminal, *terminalEnd) {
	s := t.s
	ctx, cancel := context.WithTimeout(t.ctx, s.terminalLimits.read)
	defer cancel()
	if err := t.ps.CheckPage(ctx, in.Page); err != nil {
		e, err := sessionEnd(err)
		if err != nil {
			return nil, t.uncertain("the page of a session", err)
		}
		return nil, e
	}
	if e, err := t.allowed(true); err != nil || e != nil {
		if err != nil {
			return nil, t.uncertain("a session", err)
		}
		return nil, e
	}
	h, acct, err := s.hostNow(ctx, t.ns, t.name, true)
	switch {
	case apierrors.IsNotFound(err):
		return nil, notOpened(problemNoHost, "This host is not in meshi any more.")
	case err != nil:
		s.opts.Log.Error(err, "cannot read a host for a terminal", "host", t.ns+"/"+t.name, "id", t.id)
		return nil, notOpened(problemNoHost, "meshi cannot read this host now. Try again in a moment.")
	case h.Spec.Archive != nil:
		return nil, notOpened(problemNoHost, "This host is archived.")
	}
	t.login = sshlogin.ShellOf(h, acct)
	t.address = h.Status.Addresses.IPv4
	t.note("user", t.login.User, "address", t.login.Address, "port", strconv.Itoa(t.login.Port), "login", t.login.Whose, "hostKey", t.login.HostKey)
	t.own = s.ownAddress(t.login.Address) || s.ownAddress(t.address)
	if e := t.mayShell(); e != nil {
		return nil, e
	}
	if problem, message := terminalProblem(h, acct, t.login); problem != "" {
		return nil, notOpened(problem, "%s", message)
	}
	if t.login.HostKey == "" {
		return nil, t.unknownKey()
	}

	proof, err := t.ps.CheckFactor(ctx, in.Ticket)
	if err != nil {
		return nil, t.factorRefused(err)
	}
	t.note("factor", proof.Kind, "factorAt", proof.At.UTC().Format(time.RFC3339))
	text := t.login.Text()
	if in.Login != text {
		return nil, notOpened(problemLoginChanged, "The login of this host is another one than the page showed: it is %s, port %d. Look at its host key.", t.login.User, t.login.Port)
	}
	before := h.Annotations[v1alpha1.AnnotationTerminalLogin] == text
	switch {
	case before:
		t.note("looked", "before")
	case in.Looked:
		t.note("looked", "now")
	default:
		return nil, notOpened(problemNotLooked, "Nobody has confirmed yet that this host key is the server's. Compare it, and say that it is.")
	}
	if h.Spec.ConsumerRef != nil && in.Confirm != h.Name {
		return nil, notOpened(problemConfirm, "This host is claimed by %s: what is on it is the cluster's. Type the host's name (%s) to open a terminal on it.", claimedBy(h), h.Name)
	}
	shell, e := t.logIn(h, acct, in, before)
	if e != nil {
		return nil, e
	}
	s.noteTerminal(t.ctx, h, t.ps.Principal(), t.login.User)
	return shell, nil
}

// uncertain is the end for what nobody can check now, with its cause in the log.
func (t *terminal) uncertain(what string, err error) *terminalEnd {
	if t.ctx.Err() == nil {
		if ok, skipped := t.s.unavailableLog.Allow(t.s.now()); ok {
			t.s.opts.Log.Error(err, "cannot check "+what+" for a terminal", "id", t.id, "skipped", skipped)
		}
	}
	return notChecked()
}

// factorRefused is the end for a ticket that does not hold.
func (t *terminal) factorRefused(err error) *terminalEnd {
	var ae *authz.AuthError
	if errors.As(err, &ae) && ae.Status == http.StatusForbidden {
		e := notOpened(problemFactor, "%s", ae.Message)
		e.Factor = ae.Reason
		return e
	}
	e, err := sessionEnd(err)
	if err != nil {
		return t.uncertain("a second factor", err)
	}
	return e
}

// unknownKey is the end for a server of which meshi knows no host key: what its
// SSH port says to somebody who does not log in.
func (t *terminal) unknownKey() *terminalEnd {
	ctx, cancel := context.WithTimeout(t.ctx, hostKeyWait+inspect.HostKeyTimeout)
	defer cancel()
	_, _, err := t.s.readHostKey(ctx, t.login.Address, t.login.Port)
	switch {
	case err == nil:
		return notOpened(problemNoHostKey, "meshi has not logged in to this server yet. Inspect it first: then the terminal shows you its key to compare.")
	case errors.Is(err, inspect.ErrNoAnswer):
		return notOpened(problemNoAnswer, "No answer on port %d. %s", t.login.Port, noSSHSystem)
	case errors.Is(err, inspect.ErrNoHostKey):
		return notOpened(problemNoSSH, "%s %s", noSSH, noSSHSystem)
	}
	return notOpened(problemBroken, "meshi could not ask the server for its host key now. Try again in a moment.")
}

// logIn logs in to the host's server and starts a shell there. Once the login went
// through, the host remembers that somebody looked at it, unless it does already
// (before).
func (t *terminal) logIn(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, in *terminalOpen, before bool) (*sshlogin.Terminal, *terminalEnd) {
	s, limit := t.s, t.s.terminalLimits.login
	ctx, cancel := context.WithTimeout(t.ctx, limit)
	defer cancel()
	logins := sshlogin.Logins{Accounts: s.opts.Client, Secrets: s.reader, Dial: s.opts.Dial}
	target, err := logins.ShellTarget(ctx, t.login, h, acct)
	if err != nil {
		why := err.Error()
		if inprocess.IsFailure(err) {
			why = inprocess.FailureMessage(err)
		}
		return nil, notOpened(problemCredentials, "meshi could not read what it logs in with: %s.", why)
	}
	dial := target.Dial
	if dial == nil {
		dial = new(net.Dialer).DialContext
	}
	var line *sshlogin.Line
	var dialed error
	target.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			dialed = err
			return nil, err
		}
		line = sshlogin.NewLine(conn)
		return line, nil
	}
	login, err := inspect.LogIn(ctx, target, limit)
	switch {
	case err != nil && line != nil && line.TooMuch():
		return nil, notOpened(problemBroken, "What answers on port %d sent more than a login needs, and meshi hung up.", t.login.Port)
	case err != nil:
		return nil, t.loginRefused(h, err, dialed, timeIsUp(ctx))
	}
	with := "none"
	switch {
	case login.ByPassword:
		with = "password"
	case login.ByKey:
		with = ssh.FingerprintSHA256(target.Signer.PublicKey())
	}
	t.note("with", with, "localAddress", login.Client.LocalAddr().String())
	shell, err := sshlogin.OpenTerminal(ctx, login, line, in.Cols, in.Rows)
	if err != nil {
		login.Close()
	} else {
		// what is written on the host now does not count as time of the login
		login.Release()
	}
	if !before {
		s.rememberLogin(t.ctx, h, t.login.Text())
	}
	switch {
	case err == nil:
		return shell, nil
	case errors.Is(err, sshlogin.ErrNoTerminal) && login.ByKey:
		return nil, notOpened(problemNoTerminal, "The server lets this key open no terminal. Write restrict,pty in its authorized_keys.")
	case errors.Is(err, sshlogin.ErrNoTerminal):
		return nil, notOpened(problemNoTerminal, "The server gives %s no terminal.", t.login.User)
	case timeIsUp(ctx):
		return nil, notOpened(problemNoAnswer, "The server let meshi in, and started no shell in %s.", inWords(limit))
	}
	return nil, notOpened(problemBroken, "The server let meshi in, and ended the connection before a shell started.")
}

// timeIsUp says whether ctx is over. The connection of a login has the same limit, and
// its clock can end it a moment before ctx says so.
func timeIsUp(ctx context.Context) bool {
	limit, ok := ctx.Deadline()
	return ctx.Err() != nil || ok && !time.Now().Before(limit)
}

// loginRefused is the end for a login that did not go through: dialed is what
// connecting came to, and late says that the time ran out.
func (t *terminal) loginRefused(h *v1alpha1.MeshiHost, err, dialed error, late bool) *terminalEnd {
	var otherKey *inspect.HostKeyError
	switch {
	case errors.As(err, &otherKey):
		e := notOpened(problemHostKey, "The server shows another key than the one meshi knows. If you reinstalled it, set its login and confirm the new key. If not, do not go on.")
		if t.login.Whose == sshlogin.WhoseRescue {
			e.Message = "What answers is not the rescue system any more that the server waited in. Inspect it, so that meshi looks again."
		}
		e.HostKey, e.KnownHostKey = otherKey.Shown, otherKey.Known
		return e
	case errors.Is(err, inspect.ErrLoginRefused):
		return t.refused(h, inspect.TriedOf(err))
	case errors.Is(dialed, syscall.ECONNREFUSED):
		// it took SSH before, or meshi knew no host key of it
		return notOpened(problemNoSSH, "Nothing takes SSH on port %d now. If the server is restarting, try again in a moment. If not, look whether sshd runs there, and on which port.", t.login.Port)
	case late, dialed != nil:
		in := ""
		if late {
			in = " in " + inWords(t.s.terminalLimits.login)
		}
		message := fmt.Sprintf("No answer on port %d%s. Is it on, and does a firewall let meshi in?", t.login.Port, in)
		switch h.Status.Power {
		case v1alpha1.PowerOff:
			message += " Its provider last said that it is off."
		case v1alpha1.PowerOn:
			message += " Its provider last said that it is on."
		}
		return notOpened(problemNoAnswer, "%s", message)
	}
	return notOpened(problemBroken, "What answers on port %d ended the connection before meshi was logged in.", t.login.Port)
}

// refused is the end for a login that the server refused: who tried, and with what.
func (t *terminal) refused(h *v1alpha1.MeshiHost, tried inspect.Tried) *terminalEnd {
	if tried.MoreAsked {
		return notOpened(problemMoreAsked, "The server took the password of %s and asked for something else, a new password or a second factor, and meshi answers neither. "+
			"Log in once by hand and set a new password, or put meshi's key on the server.", t.login.User)
	}
	key, password := "the account's key", "the account's password"
	if l := h.Spec.Login; l != nil && t.login.Whose == sshlogin.WhoseHost {
		password = "the password of the host's login"
		if v1alpha1.LoginAuth(l) == v1alpha1.LoginKey {
			key = "the key of the host's login"
		}
	}
	var with []string
	if tried.Key {
		with = append(with, key)
	}
	if tried.Password {
		with = append(with, password)
	}
	const wayOut = "Put meshi's key on the server, or set a login for it."
	if len(with) == 0 {
		return notOpened(problemRefused, "The server takes neither a key nor a password that meshi has for %s. %s", t.login.User, wayOut)
	}
	return notOpened(problemRefused, "The server refused %s with %s. %s", t.login.User, strings.Join(with, " and "), wayOut)
}

// rememberLogin writes on the host that an administrator looked at this login and
// that it went through. Without it the next one is asked again, and nothing else.
func (s *Server) rememberLogin(ctx context.Context, h *v1alpha1.MeshiHost, text string) {
	ctx, cancel := context.WithTimeout(ctx, s.terminalLimits.write)
	defer cancel()
	data, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]any{v1alpha1.AnnotationTerminalLogin: text}}})
	if err == nil {
		out := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: h.Namespace, Name: h.Name}}
		err = s.opts.Client.Patch(ctx, out, client.RawPatch(types.MergePatchType, data), client.FieldOwner(fieldManager))
	}
	if err != nil {
		s.opts.Log.Error(err, "the host may not remember that somebody confirmed its host key for a terminal: the next one is asked again then", "host", h.Namespace+"/"+h.Name)
	}
}

// noteTerminal adds a terminal to the host's history. It keeps no terminal from
// opening: the audit log has it too.
func (s *Server) noteTerminal(ctx context.Context, h *v1alpha1.MeshiHost, p *authz.Principal, user string) {
	ctx, cancel := context.WithTimeout(ctx, s.terminalLimits.write)
	defer cancel()
	entry := v1alpha1.HistoryEntry{Time: metav1.NewTime(s.now()), By: p.Name, Message: "as " + user}
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		// past the cache: the login may just have been written on it
		h, err := s.freshHost(ctx, h.Namespace, h.Name)
		if err != nil {
			return err
		}
		base := h.DeepCopy()
		v1alpha1.AppendTerminal(h, entry)
		return s.opts.Client.Status().Patch(ctx, h, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}), client.FieldOwner(fieldManager))
	})
	if err != nil {
		s.opts.Log.Error(err, "a terminal may be missing in the host's history", "host", h.Namespace+"/"+h.Name)
	}
}
