// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/profile"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/machineconfig"
)

// This file holds what an install of Talos has of its own (docs/hosts.md,
// "Talos"). Talos needs the machine configuration that the person gave: it
// holds the keys of a cluster, so it is in a Secret of the host and never in
// a record, a message, an event or a log line. And Talos has no SSH: verify
// knows the server by a certificate that its cluster signed, and nobody looks at
// its disks afterwards.

const (
	// configLook is how soon check looks again for a machine configuration
	// that is not there yet, and configWait for how long: the API stores it
	// after the request, and takes 30 seconds at most to answer.
	configLook = 2 * time.Second
	configWait = time.Minute
	// talosTry is how long a later look of verify asks for Talos (talosLook).
	talosTry = 5 * time.Second
)

// configUnread is the progress of a step that could not read the machine
// configuration.
var configUnread = fmt.Sprintf("the machine configuration cannot be read now; meshi looks again in %s", storageLook)

// noTalosLook is why nobody looks at the disks of a server that runs Talos.
const noTalosLook = "Talos has no SSH, so nobody can look at its disks while it runs"

// isTalos says whether the record is of an install of Talos.
func (rec *installRecord) isTalos() bool { return rec.Rescue != nil && rec.Rescue.Talos != nil }

// loadConfig reads the machine configuration of the install, past the cache;
// nil for a system that takes none.
func loadConfig(ctx context.Context, s *stepRun, spec *profile.Spec) (install.MachineConfig, error) {
	if profile.Family(spec.OS) != "talos" {
		return nil, nil
	}
	return machineconfig.Load(ctx, s.r.APIReader, s.host, s.id)
}

// configForCheck reads the machine configuration for check. The API stores it
// right after the request, which this step may be faster than. ok false: check
// ends with out.
func (rec *installRecord) configForCheck(ctx context.Context, s *stepRun, spec *profile.Spec) (config install.MachineConfig, out stepOutcome, ok bool) {
	config, err := loadConfig(ctx, s, spec)
	switch {
	case err == nil:
		if config != nil {
			rec.WaitSince = nil
		}
		return config, stepOutcome{}, true
	case errors.Is(err, machineconfig.ErrGone):
		now := s.r.now()
		if rec.WaitSince == nil {
			rec.WaitSince = ptrTime(now)
		}
		if passed(rec.WaitSince, configWait, now) {
			return nil, stepFailed(fmt.Errorf("%w: ask for the install again, with the file", err)), false
		}
		return nil, stepAgain(configLook).with(rec.String(), "waiting for the machine configuration of this install"), false
	}
	if rec.Tries++; rec.Tries >= storageTries {
		return nil, stepFailed(fmt.Errorf("the machine configuration could not be read %d times: %w", rec.Tries, err)), false
	}
	return nil, stepAgain(storageLook).with(rec.String(), configUnread), false
}

// takeConfig gives the run the machine configuration again. ump compares it
// with its checkpoint in every step up to the end of the installer, and needs
// it no more after that. ok false: the step ends with out.
func (run *installRun) takeConfig(ctx context.Context) (out stepOutcome, ok bool) {
	rec := run.rec
	if at := rec.Rescue.Step; afterInstaller(at) || at == install.StepDone || rec.recordUnread() {
		return stepOutcome{}, true
	}
	config, err := loadConfig(ctx, run.s, run.spec)
	switch {
	case errors.Is(err, machineconfig.ErrGone):
		return stepFailed(rec.configGone(run.s.host)), false
	case err != nil:
		return stepAgain(storageLook).with(rec.String(), configUnread), false
	}
	run.config = config
	return stepOutcome{}, true
}

// configGone is the end of an install after check whose machine configuration
// is not there any more.
func (rec *installRecord) configGone(h *v1alpha1.MeshiHost) error {
	const gone = "the machine configuration of this install is not there any more"
	if rec.mayHaveWritten() {
		return &endMessage{text: "Writing had begun: " + gone + ". The old system is gone. It waits in the rescue system"}
	}
	end := v1alpha1.Title(h) + " was not restarted"
	switch {
	case rec.Waited != nil && rec.ResetAt == nil:
		// (it neither jumped into ump's rescue system nor was reset)
	case (rec.Waited != nil || rec.Earlier) && rec.ResetAt != nil && !rec.imageMayRun():
		end = v1alpha1.Title(h) + " stays in the provider's rescue system"
	case rec.Waited != nil, rec.Earlier, slices.Contains(rec.cleanup(true), v1alpha1.StepBootBack):
		end = unwrittenEnd(h, rec)
	}
	return errors.New(gone + ": ask for the install again, with the file; nothing was written: " + end)
}

// wrongConfig says whether ump refused the machine configuration: another
// version of the rescue image is no help then.
func wrongConfig(err error) bool {
	return errors.Is(err, install.ErrCheckpoint) || errors.Is(err, install.ErrNeedsMachineConfig) || errors.Is(err, install.ErrMachineConfigNetwork)
}

// configLeft ends ump's message where the machine configuration may still be
// in the memory of the rescue system. meshi does not call again where the step
// ends the install.
var configLeft = regexp.MustCompile(`; (?:unless this is called again, )?(the machine configuration may still be in the memory of the rescue system of .+: restart it)$`)

// cutConfigLeft takes configLeft off ump's error, for the wording of what is
// before it; left goes to the end of meshi's message (withConfigLeft). "" where
// ump did not say it.
func cutConfigLeft(err error) (cut error, left string) {
	msg := oneLine(err.Error())
	m := configLeft.FindStringSubmatchIndex(msg)
	if m == nil {
		return err, ""
	}
	return &loginError{err: err, msg: msg[:m[0]]}, msg[m[2]:]
}

// withConfigLeft is err with left at the end: only a restart takes the file out
// of the memory, so the person has to know.
func withConfigLeft(err error, left string) error {
	if left == "" {
		return err
	}
	msg := err.Error() + "; " + left
	if end := (*endMessage)(nil); errors.As(err, &end) {
		return &endMessage{text: msg, err: err}
	}
	return &loginError{err: err, msg: msg}
}

// talosWaits is the progress of verify while the cluster's Talos does not
// answer.
func (rec *installRecord) talosWaits() string {
	return fmt.Sprintf("waiting for Talos to answer on port 50000 of %s, for up to %d minutes", rec.Rescue.Address, int(waitWindow.Minutes()))
}

// talosLook is how long a look of verify asks for Talos. Until the wait is that
// old it is as long as for every other system: ump's rescue system may still answer
// right after the reboot, and one that answers at the end of a look says that the
// reboot did not take. Later ones are short. A worker is silent until it reaches its
// control plane, for the whole of waitWindow, and looks of the full length at many
// of them would hold all of meshi's workers: what people ask for would wait.
func (rec *installRecord) talosLook(now time.Time) time.Duration {
	if !passed(rec.WaitSince, installWaits.System, now) {
		return installWaits.System
	}
	return min(installWaits.System, talosTry)
}

// talosUnseen are ump's words for a Talos that did not show itself in verify,
// for the whole wait in place of the last look. Its kernel can stop at its
// start, which meshi cannot see, and a restart helps then.
func talosUnseen(err error, look time.Duration) error {
	msg := strings.Replace(oneLine(err.Error()), " within "+look.String(), fmt.Sprintf(" within %d minutes", int(waitWindow.Minutes())), 1)
	if errors.Is(err, install.ErrWaited) {
		msg += " (where the server's screen stands still, one hard reboot helps)"
	}
	return &loginError{err: err, msg: msg}
}

// talosInstalled says that Talos is installed, and of a worker that nobody
// could ask what to do where it does not come up.
func (rec *installRecord) talosInstalled(name, hostname string) string {
	msg := name + " is installed as " + hostname
	if why := rec.Rescue.System.Unconfirmed; why != "" {
		msg += ", and nobody has seen it run: " + oneLine(why) + ". If it does not come up, try one hard reboot, " +
			"then look at the network in its machine configuration and at a firewall before port 50000"
	}
	return msg
}

// tidyConfig deletes the machine configuration that no install of the host
// needs any more, whoever left it and however far that one came.
func (r *HostReconciler) tidyConfig(ctx context.Context, h *v1alpha1.MeshiHost) error {
	return machineconfig.Tidy(ctx, r.APIReader, r.Client, h)
}
