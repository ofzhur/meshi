// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostlogin"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/sshlogin"
)

// This file is what meshi logs in to a server with (internal/sshlogin), and
// what becomes of a host's own login (spec.login, docs/hosts.md, "A server
// with a login of its own").

// logins chooses what meshi logs in to servers with.
func (r *HostReconciler) logins() sshlogin.Logins {
	return sshlogin.Logins{Accounts: r.Client, Secrets: r.APIReader, Dial: r.Options.Dial}
}

// loginTarget is the login to the system a server runs, for an inspection or
// an acquisition.
func (r *HostReconciler) loginTarget(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, mode inspect.Mode) (inspect.Target, error) {
	target, err := r.logins().Target(ctx, h, acct)
	target.Mode = mode
	return target, err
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
