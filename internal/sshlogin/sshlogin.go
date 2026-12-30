// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package sshlogin chooses what meshi logs in to a server with: the host's
// own login where it has one (spec.login, docs/hosts.md, "A server with a
// login of its own"), the administrator of a system that meshi installed, or
// the SSH settings of the host's account. It is the one place that does, so
// that an inspection and whatever else logs in there go to the same user, port
// and host key, and send the same key or password.
//
// The login itself is internal/inspect's (LogIn), which refuses another host
// key and keeps passwords out of its errors.
//
// Secrets are read by name through the API reader: they are not cached. No
// error holds a value of one.
package sshlogin

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostlogin"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// Logins chooses the logins of hosts.
type Logins struct {
	// Accounts lists the accounts of a namespace, for a password that is also
	// the ISP credentials of one of them. A cache will do.
	Accounts client.Reader
	// Secrets reads the Secrets that meshi logs in to servers with, past any
	// cache.
	Secrets client.Reader
	// Dial opens the TCP connections; nil: a net.Dialer.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// OwnSystem is the login to the system on a server's disks, without
// anything to log in with: where it answers, who logs in, and the host key
// it must show.
func (l Logins) OwnSystem(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) (inspect.Target, error) {
	address := h.Status.Addresses.IPv4
	if address == "" {
		return inspect.Target{}, errors.New("the host has no IPv4 address to inspect")
	}
	return inspect.Target{
		Address: address, Port: v1alpha1.LoginPort(h, acct), User: v1alpha1.LoginUser(h, acct), Dial: l.Dial,
		KnownHostKey: v1alpha1.KnownHostKey(h), Confirmed: h.Spec.Login != nil && h.Spec.Login.HostKey != "",
	}, nil
}

// Target is the login to the system a server runs: the host's own login
// where it has one (host), else the account's key, password or both, to
// the host key inspections recorded. A system meshi installed
// (v1alpha1.RunsInstalledSystem) lets in the install's administrator, on port
// 22, with the account's key only: what only root reads stays empty there.
// While the server may run a rescue system that it was left in, the account's
// password goes to no new host key, whatever the account allows: it is meant
// for the server's own system. Where that has no SSH
// (v1alpha1.RunsWithoutSSH), nothing is read and nothing is offered: whatever
// answers there is another system.
func (l Logins) Target(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) (inspect.Target, error) {
	if v1alpha1.RunsWithoutSSH(h) {
		return inspect.Target{}, errors.New(v1alpha1.NoLogin(h, acct))
	}
	spec := acct.Spec.Inspection
	if spec == nil && h.Spec.Login == nil {
		return inspect.Target{}, fmt.Errorf("account %s has no inspection settings (spec.inspection)", acct.Name)
	}
	target, err := l.OwnSystem(h, acct)
	if err != nil {
		return inspect.Target{}, err
	}
	if h.Spec.Login != nil {
		return l.host(ctx, h, acct, target)
	}
	if v1alpha1.RunsInstalledSystem(h) {
		if spec.SSHKeyRef == nil {
			return inspect.Target{}, fmt.Errorf("%s runs a system meshi installed, which lets in %s with the account's key only", v1alpha1.Title(h), target.User)
		}
		signer, _, err := sshkey.Load(ctx, l.Secrets, acct)
		if err != nil {
			return inspect.Target{}, err
		}
		target.Signer = signer
		return target, nil
	}
	target.PasswordToNewHostKey = spec.PasswordToNewHostKey
	if v1alpha1.MayRunRescue(h.Status.Waiting) {
		target.PasswordHeld = "the server may still run the rescue system that it was left in; check again once its own system runs"
	}
	if spec.SSHKeyRef == nil && spec.PasswordRef == nil {
		return inspect.Target{}, fmt.Errorf("account %s has neither a key nor a password for inspections (spec.inspection.sshKeyRef, spec.inspection.passwordRef)", acct.Name)
	}
	if spec.SSHKeyRef != nil {
		signer, _, err := sshkey.Load(ctx, l.Secrets, acct)
		if err != nil {
			return inspect.Target{}, err
		}
		target.Signer = signer
	}
	password, err := l.accountPassword(ctx, acct)
	if err != nil {
		return inspect.Target{}, err
	}
	target.Password = password
	return target, nil
}

// host puts what the host's own login logs in with into target. Of the
// account it takes the key at most: its password, and whether that may go to
// a new host key, do not count here. A password goes to the host key that
// somebody confirmed for it and to no other, and the account's key is tried
// before it where there is one. The server may know the account's password
// all the same, from an earlier login or since its owner uses it there. An
// inspection looks for it in what the server says, and records nothing where
// it cannot: so an account whose password cannot be read ends the login
// before it begins.
func (l Logins) host(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, target inspect.Target) (inspect.Target, error) {
	if problem := v1alpha1.NoLogin(h, acct); problem != "" {
		return inspect.Target{}, errors.New(problem)
	}
	auth := v1alpha1.LoginAuth(h.Spec.Login)
	if auth == v1alpha1.LoginPassword && !target.Confirmed {
		return inspect.Target{}, fmt.Errorf("%w: this host's login names none (spec.login.hostKey)", inspect.ErrPasswordNeedsHostKey)
	}
	signer, password, err := hostlogin.Load(ctx, l.Secrets, h)
	if err != nil {
		return inspect.Target{}, err
	}
	target.Signer, target.Password = signer, password
	other, err := l.accountPassword(ctx, acct)
	if err != nil {
		return inspect.Target{}, &UnknownPassword{whose: "the account's password", err: err}
	}
	target.OtherPasswords = []string{other}
	if in := acct.Spec.Inspection; auth == v1alpha1.LoginKey || in == nil || in.SSHKeyRef == nil {
		return target, nil
	}
	signer, _, err = sshkey.Load(ctx, l.Secrets, acct)
	switch {
	case err == nil:
		target.Signer = signer
	case auth == v1alpha1.LoginAccountKey:
		return inspect.Target{}, err
	default:
		// this server has its password; what is wrong with the account's key
		// is in the account's status
		logf.FromContext(ctx).Info("the login goes without the account's key", "error", err.Error())
	}
	return target, nil
}

// Passwords are those that a host's server may know, whichever of them meshi
// logs in with, if any: the account's, and the one of the host's own login;
// "" for one that is not there. What the server says is searched for both.
func (l Logins) Passwords(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) ([]string, error) {
	password, err := l.accountPassword(ctx, acct)
	if err != nil {
		return nil, &UnknownPassword{whose: "the account's password", err: err}
	}
	own, err := l.hostPassword(ctx, h)
	if err != nil {
		return nil, &UnknownPassword{whose: "the password of the host's own login", err: err}
	}
	return []string{password, own}, nil
}

// UnknownPassword is the error of a password that a server may know and that
// meshi cannot read, so that nothing the server says could be kept.
type UnknownPassword struct {
	whose string
	err   error
}

func (e *UnknownPassword) Error() string {
	return e.whose + " could not be read, so meshi could not tell whether the server's answer holds it: " + e.err.Error()
}

func (e *UnknownPassword) Unwrap() error { return e.err }

// hostPassword is the password of a host's own login; "" where that has
// none.
func (l Logins) hostPassword(ctx context.Context, h *v1alpha1.MeshiHost) (string, error) {
	if h.Spec.Login == nil || v1alpha1.LoginAuth(h.Spec.Login) != v1alpha1.LoginPassword {
		return "", nil
	}
	_, password, err := hostlogin.Load(ctx, l.Secrets, h)
	return password, err
}

// accountPassword is the password the account logs in with; "" when it names
// none (spec.inspection.passwordRef).
func (l Logins) accountPassword(ctx context.Context, acct *v1alpha1.MeshiAccount) (string, error) {
	if acct.Spec.Inspection == nil || acct.Spec.Inspection.PasswordRef == nil {
		return "", nil
	}
	ref := acct.Spec.Inspection.PasswordRef
	if err := l.notCredentials(ctx, acct.Namespace, ref.Name); err != nil {
		return "", err
	}
	value, key, err := l.inspectionSecret(ctx, acct.Namespace, ref.Name, v1alpha1.SSHPassword)
	if err != nil {
		return "", err
	}
	// a file written by echo ends in a line break; the password does not
	password := strings.TrimSuffix(strings.TrimSuffix(string(value), "\n"), "\r")
	if password == "" {
		return "", fmt.Errorf("the %s of secret %s is empty", v1alpha1.SSHPassword, key)
	}
	return password, nil
}

// notCredentials refuses an inspection password Secret that an account
// of the namespace names as its ISP credentials: a Robot web service
// user's Secret holds a password too, and meshi would send it in clear
// to every server it inspects. Its error names the Secret and the
// account, never a value.
func (l Logins) notCredentials(ctx context.Context, namespace, name string) error {
	var list v1alpha1.MeshiAccountList
	if err := l.Accounts.List(ctx, &list, client.InNamespace(namespace)); err != nil {
		return fmt.Errorf("listing the accounts of namespace %s: %w", namespace, err)
	}
	for i := range list.Items {
		if a := &list.Items[i]; a.Spec.CredentialsRef.Name == name {
			return &ispclient.Error{Reason: ispclient.ReasonSecretNotAllowed, Err: fmt.Errorf(
				"the inspection password secret %s/%s holds the ISP credentials of account %s; meshi does not send ISP credentials over SSH",
				namespace, name, a.Name)}
		}
	}
	return nil
}

// inspectionSecret reads the value under dataKey of a Secret an account
// names for its inspection (the password; the key goes through
// sshkey.Load), through the API server (Secrets are not cached), and
// refuses a Secret an account may not read (ispclient.CheckAccountSecret).
// Its errors name the Secret and the key, never a value.
func (l Logins) inspectionSecret(ctx context.Context, namespace, name, dataKey string) ([]byte, types.NamespacedName, error) {
	var secret corev1.Secret
	key := types.NamespacedName{Namespace: namespace, Name: name}
	if err := l.Secrets.Get(ctx, key, &secret); err != nil {
		return nil, key, fmt.Errorf("reading the inspection secret %s: %w", key, err)
	}
	if err := ispclient.CheckAccountSecret(&secret); err != nil {
		return nil, key, &ispclient.Error{Reason: ispclient.ReasonSecretNotAllowed, Err: fmt.Errorf("the inspection secret %s: %w", key, err)}
	}
	value := secret.Data[dataKey]
	if len(value) == 0 {
		return nil, key, fmt.Errorf("the inspection secret %s has no %s", key, dataKey)
	}
	return value, key, nil
}
