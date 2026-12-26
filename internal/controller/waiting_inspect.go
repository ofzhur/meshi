// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"

	"github.com/ofzhur/ump/pkg/provider"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// This file holds how an inspection and an acquisition read a server that was
// left in the ISP's rescue system: in that system, while it runs there.

// readServer logs in to the server and reads it. One that was never left in
// the rescue system is read in the system that it runs (logIn). One that was is
// looked at first (lookWaiting): where it is still there, it is read there, as
// root and with the account's key. The host's own login and its password, the
// account's password and the host keys recorded of the server's own system are
// for that system: they are neither used nor changed then. Where nobody could
// say which system answers, there is no login to it either; and where nothing
// answered, none to a system of which meshi knows no host key: it may be the
// rescue system after all, and be taken for the server's own. look is what the
// look found, for the host's status; nil without one.
//
// Where nothing answers a person who asked for this, the provider is asked once
// whether the server is on: with its power the rescue system went, and there is
// nothing to log in to.
func (r *HostReconciler) readServer(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, mode inspect.Mode, opReq *v1alpha1.OperationRequest) (in *login, look *waitingLook, err error) {
	if h.Status.Waiting == nil {
		in, err = r.logIn(ctx, h, acct, mode, opReq, r.disksOf(h, opReq.ID))
		return in, nil, err
	}
	look = r.lookWaiting(ctx, h, acct)
	defer look.close()
	silent := look.found == foundSilent
	if silent && mayRunThere(h.Status.Waiting) && opReq.RequestedBy != RequestedBy {
		look.power = r.askPower(ctx, h, acct)
	}
	off := look.power == provider.PowerOff
	if off || silent && look.power != provider.PowerOn && h.Status.Waiting.State == v1alpha1.WaitingNotThere && h.Status.Power == v1alpha1.PowerOff {
		look.isOff()
	}
	switch {
	case off:
		err = errors.New("the server is off, and the rescue system went with its power: switched on, it starts from its disks")
	case look.found == foundThere:
		in, err = r.readInRescue(ctx, h, acct, look.conn, mode, opReq)
	case look.stillThere():
		err = &loginError{err: inspect.ErrLoginRefused, msg: "the server was left in the rescue system, and meshi read nothing there: " + look.why}
	case look.found == foundUnasked:
		err = &loginError{err: inspect.ErrLoginRefused, msg: "the server was left in the rescue system, and " + look.why}
	case look.found == foundNothing && mayRunThere(h.Status.Waiting):
		err = errors.New("the server was left in the rescue system, and meshi could not look at it there: " + look.why)
	case silent && v1alpha1.MayBeInRescue(h) && v1alpha1.KnownHostKey(h) == "":
		err = errors.New("the server was left in the rescue system, and nothing answered there: check again")
	default:
		if in, err = r.logIn(ctx, h, acct, mode, opReq, r.disksOf(h, opReq.ID)); silent {
			look.loggedIn(in, err)
		}
	}
	return in, look, err
}

// askPower asks the provider once whether the server is on; "" where it does not
// say, for whatever reason: the login that asks does without then.
func (r *HostReconciler) askPower(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) provider.PowerState {
	ctx, cancel := context.WithTimeout(ctx, waitingLimit)
	defer cancel()
	var state provider.PowerState
	a, err := r.Options.Cache.Get(ctx, acct)
	if err == nil {
		pw, ok := a.Provider.(provider.Power)
		if !ok {
			return ""
		}
		err = a.Do(ctx, func(ctx context.Context) error {
			var err error
			state, err = pw.PowerState(ctx, ispclient.Machine(h))
			return err
		})
	}
	if err != nil {
		logf.FromContext(ctx).Info("the provider did not say whether the server is on", "error", oneLine(err.Error()))
		return ""
	}
	return state
}

// readInRescue reads the hardware and looks at the disks in the rescue system
// that session is a login to, as acquire-rescue does.
func (r *HostReconciler) readInRescue(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, session inspect.Session, mode inspect.Mode, opReq *v1alpha1.OperationRequest) (*login, error) {
	res, err := inspect.Collect(ctx, session, mode)
	if err != nil {
		return nil, fmt.Errorf("reading the server in the rescue system: %w", quoting(err))
	}
	if err := checkHardwareSize(&res.Hardware); err != nil {
		return nil, err
	}
	now := r.now()
	hw := res.Hardware.DeepCopy()
	hw.Source, hw.CollectedAt = v1alpha1.HardwareSourceSSH, ptrTime(now)
	return &login{
		hw: hw, readings: res.Readings, summary: oneLine(hardwareSummary(hw)), at: now, inRescue: true,
		disks: r.lookInRescue(ctx, r.disksOf(h, opReq.ID), h, acct, opReq.ID, session, machineUUID(hw), opReq.Params[v1alpha1.ParamFolders] == "true"),
	}, nil
}

// with adds what the look found to the outcome of an inspection or an
// acquisition: what it writes to the host's status, however the operation went,
// and where that read the server, or was to.
func (l *waitingLook) with(r *HostReconciler, out outcome) outcome {
	if l == nil {
		return out
	}
	if l.stillThere() {
		out.via = v1alpha1.AcquiredViaRescue
	}
	now, mutate := r.now(), out.mutate
	out.mutate = func(h *v1alpha1.MeshiHost) {
		if l.power != "" {
			notePower(h, l.power)
		}
		l.apply(h, now)
		if mutate != nil {
			mutate(h)
		}
	}
	return out
}
