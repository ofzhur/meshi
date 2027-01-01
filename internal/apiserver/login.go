// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"time"
	"unicode"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostlogin"
	"github.com/ofzhur/meshi/internal/inspect"
)

// This file is the API of a host's own login (docs/hosts.md, "A server with
// a login of its own"): the host key that a person confirms, and the login
// that is set, replaced and removed. The user, the port, the kind and the
// host key are in spec.login; the password or the private key goes into the
// Secret <host>-login (internal/hostlogin) and into nothing else. Setting a
// login starts nothing.

// loginAuths are the kinds of login the API takes.
var loginAuths = []string{v1alpha1.LoginAccountKey, v1alpha1.LoginPassword, v1alpha1.LoginKey}

// hostKeyPattern is a fingerprint as spec.login.hostKey takes it.
var hostKeyPattern = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)

// hostKeySlots is how many servers this process asks for their host key at
// once; others wait hostKeyWait for a slot. Each may take
// inspect.HostKeyTimeout, and whoever may change hosts may ask.
const (
	hostKeySlots = 4
	hostKeyWait  = 5 * time.Second
)

// HostLogin is a host's own login (spec.login), with the defaults of what it
// leaves out. That there is a password or a private key shows in Auth; the
// API answers neither.
type HostLogin struct {
	// Auth is AccountKey, Password or Key.
	Auth string `json:"auth"`
	User string `json:"user"`
	Port int32  `json:"port"`
	// HostKey is the SHA256 fingerprint somebody confirmed for the login;
	// "" for none.
	HostKey string `json:"hostKey"`
}

// newHostLogin converts a host's spec.login; nil when it has none.
func newHostLogin(h *v1alpha1.MeshiHost) *HostLogin {
	l := h.Spec.Login
	if l == nil {
		return nil
	}
	return &HostLogin{
		Auth: v1alpha1.LoginAuth(l), User: cmp.Or(l.User, v1alpha1.DefaultLoginUser), Port: cmp.Or(l.Port, v1alpha1.DefaultLoginPort), HostKey: l.HostKey,
	}
}

// hostKeyRequest is the body of POST .../login/host-key; the body itself may
// be left out.
type hostKeyRequest struct {
	Port int32 `json:"port"`
}

// HostKeyAnswer is the host key a server shows on a port, for a person to
// confirm.
type HostKeyAnswer struct {
	Address string `json:"address"`
	Port    int32  `json:"port"`
	// HostKey is the key's SHA256 fingerprint and KeyType its type
	// (ssh-ed25519); "" when none could be read.
	HostKey string `json:"hostKey"`
	KeyType string `json:"keyType"`
	// Known is the key that a person confirmed or a login saw last; "" for
	// none.
	Known string `json:"known"`
	// Problem says why no key could be read, in meshi's words.
	Problem string `json:"problem"`
}

// loginRequest is the body of PUT .../login: the whole login. Password and
// SSHPrivateKey never go back out.
type loginRequest struct {
	Auth          string `json:"auth"`
	User          string `json:"user"`
	Port          int32  `json:"port"`
	Password      string `json:"password"`
	SSHPrivateKey string `json:"sshPrivateKey"`
	HostKey       string `json:"hostKey"`
}

// login is the request's spec.login, the defaults written out, and its
// password or private key.
func (in *loginRequest) login() (*v1alpha1.HostLogin, []byte) {
	l := &v1alpha1.HostLogin{
		Auth: cmp.Or(in.Auth, v1alpha1.LoginAccountKey), User: cmp.Or(in.User, v1alpha1.DefaultLoginUser), Port: cmp.Or(in.Port, v1alpha1.DefaultLoginPort),
		HostKey: in.HostKey,
	}
	return l, []byte(cmp.Or(in.Password, in.SSHPrivateKey))
}

// checkLogin checks a login: each field against what the CRD takes, and
// that the credential is there and is the one of its kind. No message holds
// what was sent: a password may have been typed into the wrong field.
func checkLogin(p *problems, in *loginRequest) {
	l, _ := in.login()
	if utf8.RuneCountInString(l.User) > maxInspectionUser || slices.ContainsFunc([]rune(l.User), func(r rune) bool { return unicode.Is(unicode.Z, r) || unicode.IsControl(r) }) {
		p.add("user", "must be 1 to %d characters without white space and control characters", maxInspectionUser)
	}
	checkPort(p, "port", l.Port)
	if l.HostKey != "" && !hostKeyPattern.MatchString(l.HostKey) {
		p.add("hostKey", "must be a SHA256 fingerprint as ssh-keygen -l shows it (SHA256: and 43 characters)")
	}
	if !slices.Contains(loginAuths, l.Auth) {
		p.add("auth", "must be %s, %s or %s", loginAuths[0], loginAuths[1], loginAuths[2])
		return
	}
	switch {
	case l.Auth != v1alpha1.LoginPassword && in.Password != "":
		p.add("password", "does not belong to auth %s", l.Auth)
	case l.Auth != v1alpha1.LoginPassword:
	case in.Password == "":
		p.add("password", "is required for auth %s", l.Auth)
	default:
		checkPassword(p, "password", in.Password)
	}
	if l.Auth == v1alpha1.LoginPassword && l.HostKey == "" {
		p.add("hostKey", "is required for auth %s: a password goes only to a host key that somebody confirmed", l.Auth)
	}
	switch {
	case l.Auth != v1alpha1.LoginKey && in.SSHPrivateKey != "":
		p.add("sshPrivateKey", "does not belong to auth %s", l.Auth)
	case l.Auth != v1alpha1.LoginKey:
	case in.SSHPrivateKey == "":
		p.add("sshPrivateKey", "is required for auth %s", l.Auth)
	default:
		checkPrivateKey(p, "sshPrivateKey", in.SSHPrivateKey)
	}
}

// checkPort checks an SSH port.
func checkPort(p *problems, field string, port int32) {
	if port < 1 || port > 65535 {
		p.add(field, "must be between 1 and 65535, not %d", port)
	}
}

// checkLoginHost refuses to read the host key of a server for a login, and
// to set one, where the server is not the person's to log in to: an archived
// host's login was removed with it, and at the address of a server that the
// account does not list any more there may be a stranger's, whose key a
// person would confirm and hand it the password.
func checkLoginHost(h *v1alpha1.MeshiHost) error {
	switch v1alpha1.ComputePhase(h) {
	case v1alpha1.HostArchived:
		return errConflict("%s is archived: restore it first", v1alpha1.Title(h))
	case v1alpha1.HostMissing:
		return errConflict("%s is not listed by its account any more, and its address may be another server's by now", v1alpha1.Title(h))
	}
	return nil
}

// checkLoginIdle refuses to change the login of a host with an operation
// requested or under way: that logs in, and may do it more than once.
func checkLoginIdle(h *v1alpha1.MeshiHost) error {
	if busy := underWay(h); busy != "" {
		return errConflict("%s has %s; wait for it", v1alpha1.Title(h), busy)
	}
	return nil
}

// checkLoginClaim refuses to set a login on a host that is being installed for a
// cluster: that confirms a host key, and which key the server of such an install has
// is no person's to say. A claimed host whose install went through, or that has none,
// takes a login as any other.
func checkLoginClaim(h *v1alpha1.MeshiHost) error {
	if v1alpha1.InstallsForConsumer(h) {
		return errConflict("%s is being installed for %s, or such an install did not finish: nobody confirms a host key for it", v1alpha1.Title(h), claimedBy(h))
	}
	return nil
}

// handleHostKey answers the host key that a host's server shows, for a
// person who sets a login. It logs in to nothing, connects to no address but
// the host's own, and changes nothing, so it is no write for the audit log.
func (s *Server) handleHostKey(w http.ResponseWriter, r *http.Request) error {
	setAuditSkipped(w)
	var in hostKeyRequest
	if err := decodeOptionalBody(w, r, &in); err != nil {
		return err
	}
	in.Port = cmp.Or(in.Port, v1alpha1.DefaultLoginPort)
	var p problems
	checkPort(&p, "port", in.Port)
	if err := p.err(); err != nil {
		return err
	}
	h, err := s.getHost(r.Context(), r.PathValue("namespace"), r.PathValue("name"))
	if err != nil {
		return err
	}
	if err := checkLoginHost(h); err != nil {
		return err
	}
	out := HostKeyAnswer{Address: h.Status.Addresses.IPv4, Port: in.Port}
	if known := v1alpha1.HostKeys(h); len(known) > 0 {
		out.Known = known[0]
	}
	// a name would be looked up, and lead anywhere
	if ip, err := netip.ParseAddr(out.Address); err != nil || !ip.Is4() {
		out.Address, out.Problem = "", "the host has no IPv4 address"
		writeJSON(w, http.StatusOK, out)
		return nil
	}
	out.HostKey, out.KeyType, err = s.readHostKey(r.Context(), out.Address, int(in.Port))
	switch {
	case errors.Is(err, inspect.ErrNoHostKey):
		out.Problem = err.Error()
	case err != nil:
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// readHostKey reads a server's host key in one of the slots.
func (s *Server) readHostKey(ctx context.Context, address string, port int) (fingerprint, keyType string, err error) {
	wait, cancel := context.WithTimeout(ctx, hostKeyWait)
	defer cancel()
	select {
	case s.hostKeyReads <- struct{}{}:
		defer func() { <-s.hostKeyReads }()
	case <-wait.Done():
		return "", "", errUnavailableNow("too many host keys are being read at once: try again")
	}
	fingerprint, keyType, err = inspect.HostKey(ctx, address, port, s.opts.Dial)
	if err != nil && ctx.Err() != nil {
		// whoever asked went away, or meshi stops
		return "", "", errUnavailableNow("the request ended before the server showed its host key: try again")
	}
	return fingerprint, keyType, err
}

// handleSetLogin sets a host's own login, or replaces the whole of it. The
// host is written first and the Secret right after it: a Secret names its
// login, so between the two writes, and when the second one fails, meshi
// sends nothing that was not given for the login the host has. Two requests
// at once cannot mix one's password with the other's port and host key
// either.
func (s *Server) handleSetLogin(w http.ResponseWriter, r *http.Request) error {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	var in loginRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	h, err := s.getHost(r.Context(), ns, name)
	if err != nil {
		return err
	}
	var p problems
	checkLogin(&p, &in)
	login, credential := in.login()
	if login.Auth == v1alpha1.LoginAccountKey {
		if err := s.checkAccountKey(r.Context(), &p, h, login); err != nil {
			return err
		}
	}
	if err := p.err(); err != nil {
		return err
	}
	details := map[string]string{"loginAuth": login.Auth, "loginUser": login.User, "loginPort": strconv.Itoa(int(login.Port))}
	if login.HostKey != "" {
		details["hostKey"] = login.HostKey
	}
	setAuditDetails(w, details)
	auditLogin(w, h.Spec.Login, login)
	if err := checkLoginHost(h); err != nil {
		return err
	}
	if err := checkLoginClaim(h); err != nil {
		return err
	}

	ctx, cancel := writeContext(r)
	defer cancel()
	// Read before the host is written: Put replaces this one only, and not
	// one that another request wrote since.
	sec, err := hostlogin.Read(ctx, s.reader, h)
	if err != nil {
		return err
	}
	if err := hostlogin.Check(sec, h); err != nil {
		return errConflict("%s", err.Error())
	}
	err = s.patchHostLocked(ctx, ns, name, h, "spec.login", func(h *v1alpha1.MeshiHost) ([]map[string]any, error) {
		auditLogin(w, h.Spec.Login, login)
		if err := checkLoginHost(h); err != nil {
			return nil, err
		}
		if err := checkLoginClaim(h); err != nil {
			return nil, err
		}
		if err := checkLoginIdle(h); err != nil {
			return nil, err
		}
		// the whole value: a merge patch would keep the host key before
		return []map[string]any{{"op": "add", "path": "/spec/login", "value": login}}, nil
	})
	if err != nil {
		return err
	}
	if err := s.putLoginSecret(ctx, h, sec, credential); err != nil {
		return err
	}
	s.opts.Log.Info("host login set", "host", ns+"/"+name, "auth", login.Auth, "user", login.User, "port", login.Port, "hostKey", login.HostKey, "by", principalOf(r))
	return s.answerHost(ctx, w, h)
}

// checkAccountKey adds a problem when a login with the account's key is for
// a host whose account has none; an account that is gone has none either.
func (s *Server) checkAccountKey(ctx context.Context, p *problems, h *v1alpha1.MeshiHost, login *v1alpha1.HostLogin) error {
	acct, err := s.getAccount(ctx, h.Namespace, h.Spec.AccountRef.Name)
	if err != nil {
		if asAPIError(err).Code != CodeNotFound {
			return err
		}
		acct = &v1alpha1.MeshiAccount{}
	}
	with := h.DeepCopy()
	with.Spec.Login = login
	if why := v1alpha1.NoLogin(with, acct); why != "" {
		p.add("auth", "%s", why)
	}
	return nil
}

// putLoginSecret writes the Secret of a login the host has by now, or
// deletes the one before where the login needs none. Then it looks again at
// both: a request at the same time may have removed or replaced the login
// between the two writes, and found no Secret to delete, or may have
// written one that this request did not know of. Whoever comes last sees
// what the other one wrote, so no password stays that no login asks for,
// and nobody is told of a login that is gone.
func (s *Server) putLoginSecret(ctx context.Context, h *v1alpha1.MeshiHost, sec *corev1.Secret, credential []byte) error {
	changed := errConflict("the login of %s changed meanwhile; ask again", v1alpha1.Title(h))
	ref := []any{"host", h.Namespace + "/" + h.Name, "secret", v1alpha1.HostLoginSecretName(h.Name)}
	err := hostlogin.Put(ctx, s.opts.Client, h, sec, credential)
	switch {
	case err == nil, !hostlogin.NeedsSecret(h):
		// a login is whole without the delete of the Secret before, which
		// Tidy tries again
	case apierrors.IsConflict(err), apierrors.IsAlreadyExists(err), apierrors.IsNotFound(err):
		return changed
	default:
		s.opts.Log.Error(err, "the Secret of a host's login is not written", ref...)
		what := "password"
		if h.Spec.Login.Auth == v1alpha1.LoginKey {
			what = "private key"
		}
		return newError(http.StatusInternalServerError, CodeInternal, "the login of %s is stored, its %s is not: ask again", v1alpha1.Title(h), what)
	}
	switch err := hostlogin.Tidy(ctx, s.reader, s.opts.Client, h); {
	case apierrors.IsConflict(err):
		return changed
	case err != nil:
		// the host controller deletes one that stays
		s.opts.Log.Error(err, "the Secret of a host's login before is not deleted", ref...)
	}
	now, err := s.freshHost(ctx, h.Namespace, h.Name)
	if err != nil {
		return err
	}
	if l := now.Spec.Login; l == nil || v1alpha1.LoginText(l) != v1alpha1.LoginText(h.Spec.Login) {
		return changed
	}
	return nil
}

// handleRemoveLogin removes a host's own login, and with it the password or
// private key that meshi keeps for it: meshi logs in with the account's SSH
// settings again. A host without one is answered as it is. The host is read
// past the cache, which may not have a login yet that was just set.
func (s *Server) handleRemoveLogin(w http.ResponseWriter, r *http.Request) error {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	h, err := s.freshHost(r.Context(), ns, name)
	if err != nil {
		return err
	}
	ctx, cancel := writeContext(r)
	defer cancel()
	var before *v1alpha1.HostLogin
	err = s.patchHostLocked(ctx, ns, name, h, "spec.login", func(h *v1alpha1.MeshiHost) ([]map[string]any, error) {
		if before = h.Spec.Login; before == nil {
			return nil, nil
		}
		if err := checkLoginIdle(h); err != nil {
			return nil, err
		}
		return []map[string]any{{"op": "remove", "path": "/spec/login"}}, nil
	})
	// of the copy looked at last: another request may have removed the login
	// before this one could
	auditLogin(w, before, nil)
	if err != nil {
		return err
	}
	// Also for a host without a login: a request before this one may have
	// stopped halfway. The login is gone whether or not its Secret is, and
	// the host controller deletes one that stays.
	if err := hostlogin.Tidy(ctx, s.reader, s.opts.Client, h); err != nil {
		s.opts.Log.Error(err, "the Secret of a host's removed login is not deleted", "host", ns+"/"+name, "secret", v1alpha1.HostLoginSecretName(name))
	}
	if before != nil {
		s.opts.Log.Info("host login removed", "host", ns+"/"+name, "by", principalOf(r))
	}
	return s.answerHost(ctx, w, h)
}

// auditLogin records in the request's api.write event what it does to a
// host's own login, from the one before to the one after, nil for none: set,
// replaced or removed.
func auditLogin(w http.ResponseWriter, before, after *v1alpha1.HostLogin) {
	text := func(l *v1alpha1.HostLogin) string {
		if l == nil {
			return ""
		}
		return v1alpha1.LoginText(l)
	}
	if change := secretChange(text(before), text(after), true); change != "" {
		setAuditDetails(w, map[string]string{"login": change})
	}
}
