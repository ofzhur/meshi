// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostlogin"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// This file is a host's own login (spec.login, docs/hosts.md, "A server
// with a login of its own"): what meshi logs in with there instead of the
// account's SSH settings, and what removes it.

// ownSystem is the login to the system on a server's disks, without
// anything to log in with: where it answers, who logs in, and the host key
// it must show.
func (r *HostReconciler) ownSystem(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, mode inspect.Mode) (inspect.Target, error) {
	address := h.Status.Addresses.IPv4
	if address == "" {
		return inspect.Target{}, errors.New("the host has no IPv4 address to inspect")
	}
	return inspect.Target{
		Address: address, Port: v1alpha1.LoginPort(h, acct), User: v1alpha1.LoginUser(h, acct), Mode: mode, Dial: r.Options.Dial,
		KnownHostKey: v1alpha1.KnownHostKey(h), Confirmed: h.Spec.Login != nil && h.Spec.Login.HostKey != "",
	}, nil
}

// hostTarget puts what the host's own login logs in with into target. Of the
// account it takes the key at most: its password, and whether that may go to
// a new host key, do not count here. A password goes to the host key that
// somebody confirmed for it and to no other, and the account's key is tried
// before it where there is one. The server may know the account's password
// all the same, from an earlier login or since its owner uses it there. An
// inspection looks for it in what the server says, and records nothing where
// it cannot: so an account whose password cannot be read ends the login
// before it begins.
func (r *HostReconciler) hostTarget(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, target inspect.Target) (inspect.Target, error) {
	if problem := v1alpha1.NoLogin(h, acct); problem != "" {
		return inspect.Target{}, errors.New(problem)
	}
	auth := v1alpha1.LoginAuth(h.Spec.Login)
	if auth == v1alpha1.LoginPassword && !target.Confirmed {
		return inspect.Target{}, fmt.Errorf("%w: this host's login names none (spec.login.hostKey)", inspect.ErrPasswordNeedsHostKey)
	}
	signer, password, err := hostlogin.Load(ctx, r.APIReader, h)
	if err != nil {
		return inspect.Target{}, err
	}
	target.Signer, target.Password = signer, password
	other, err := r.sshPassword(ctx, acct)
	if err != nil {
		return inspect.Target{}, &unknownPassword{whose: "the account's password", err: err}
	}
	target.OtherPasswords = []string{other}
	if in := acct.Spec.Inspection; auth == v1alpha1.LoginKey || in == nil || in.SSHKeyRef == nil {
		return target, nil
	}
	signer, _, err = sshkey.Load(ctx, r.APIReader, acct)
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

// memoryNote ends the message of a login that a system let in which runs
// from memory (inspect.Readings.InMemory): what becomes of its host key.
// target is what meshi logged in with.
func memoryNote(target inspect.Target) string {
	const note = "; the server runs from memory, as a rescue system does: "
	switch {
	case target.Confirmed:
		return note + "this host's login is good only until the server restarts"
	case target.KnownHostKey != "":
		return note + "it has the host key that was recorded before"
	}
	return note + "meshi keeps no host key of it"
}

// unsureNote ends the message of a login that recorded a server's first host
// key, of a system that cannot tell whether it runs from memory
// (inspect.Readings.InMemoryUnknown). If it does, the system that runs next is
// refused until somebody clears that key.
const unsureNote = "; the server cannot tell whether it runs from memory, as a rescue system does: meshi recorded its host key"

// leftUnsureNote ends the message of such a login to a server that may run the
// rescue system that it was left in: its host key is not recorded yet.
const leftUnsureNote = "; the server cannot tell whether it runs from memory, as a rescue system does, and it was left in one: meshi keeps no host key of it yet"

// hostPassword is the password of a host's own login; "" where that has
// none.
func (r *HostReconciler) hostPassword(ctx context.Context, h *v1alpha1.MeshiHost) (string, error) {
	if h.Spec.Login == nil || v1alpha1.LoginAuth(h.Spec.Login) != v1alpha1.LoginPassword {
		return "", nil
	}
	_, password, err := hostlogin.Load(ctx, r.APIReader, h)
	return password, err
}

// passwords are those that a host's server may know, whichever of them meshi
// logs in with, if any: the account's, and the one of the host's own login;
// "" for one that is not there. What the server says is searched for both.
func (r *HostReconciler) passwords(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) ([]string, error) {
	password, err := r.sshPassword(ctx, acct)
	if err != nil {
		return nil, &unknownPassword{whose: "the account's password", err: err}
	}
	own, err := r.hostPassword(ctx, h)
	if err != nil {
		return nil, &unknownPassword{whose: "the password of the host's own login", err: err}
	}
	return []string{password, own}, nil
}

// unknownPassword is the error of a password that a server may know and that
// meshi cannot read, so that nothing the server says could be kept.
type unknownPassword struct {
	whose string
	err   error
}

func (e *unknownPassword) Error() string {
	return e.whose + " could not be read, so meshi could not tell whether the server's answer holds it: " + e.err.Error()
}

func (e *unknownPassword) Unwrap() error { return e.err }

// removeLogin removes a host's own login while when holds of the copy that
// is written, and says whether it did. Its Secret is left to tidyLogin: an
// operation can then end where meshi may not delete Secrets.
func (r *HostReconciler) removeLogin(ctx context.Context, h *v1alpha1.MeshiHost, why string, when func(*v1alpha1.MeshiHost) bool) (bool, error) {
	var was *v1alpha1.HostLogin
	needed := false
	err := patchMeta(ctx, r.patcher(), h, true, func(h *v1alpha1.MeshiHost) {
		was = nil
		if h.Spec.Login != nil && when(h) {
			was, needed = h.Spec.Login, hostlogin.NeedsSecret(h)
			h.Spec.Login = nil
		}
	})
	switch {
	case apierrors.IsNotFound(err):
		return false, nil
	case err != nil:
		return false, err
	case was == nil:
		return false, nil
	}
	log := logf.FromContext(ctx)
	log.Info("removed the host's own login", "why", why)
	if !needed {
		return true, nil
	}
	if sec, err := hostlogin.Read(ctx, r.APIReader, h); err == nil && hostlogin.Check(sec, h) != nil {
		log.Info("the Secret of the login stays, since meshi did not make it: delete it yourself", "secret", sec.Name)
	}
	return true, nil
}

// tidyLogin removes what is left of a login that a host does not need any
// more: the login of an archived host, whose server is given up, and the
// Secret of a login that is gone, whoever removed that and however far it
// came.
func (r *HostReconciler) tidyLogin(ctx context.Context, h *v1alpha1.MeshiHost) error {
	if h.Spec.Login != nil && isArchived(h) {
		if _, err := r.removeLogin(ctx, h, "the host is archived", isArchived); err != nil {
			return err
		}
	}
	if hostlogin.NeedsSecret(h) {
		return nil
	}
	return hostlogin.Tidy(ctx, r.APIReader, r.Client, h)
}

// seenOwnKey says whether meshi knows the host key of the system on the
// host's disks from a login of its own. A key that a person confirmed since,
// and that no login saw, is not known so: it may be wrong, and the ones seen
// before may be those of an earlier system.
func seenOwnKey(h *v1alpha1.MeshiHost) bool {
	seen := v1alpha1.SeenHostKeys(h)
	return len(seen) > 0 && v1alpha1.HostKeys(h)[0] == seen[0]
}
