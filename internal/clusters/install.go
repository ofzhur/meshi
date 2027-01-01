// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/hostsecret"
	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/machineconfig"
)

// This file holds how a machine has its host installed (docs/design.md, "How a machine is
// installed"). The request is the one that a person's install uses, under the machine's
// name, and the host controller does the work.
//
// Each attempt has a name of its own, which is counted in the machine's status before it is
// asked for: so a meshi that stopped in between never asks twice under one name. What
// became of an attempt is read from the host: a refresh may replace its last operation
// right after the install, and then status.installs still has the one that went through.

// installAgain is how long meshi waits after an attempt that failed: most failures pass.
var installAgain = []time.Duration{time.Minute, 5 * time.Minute}

// attemptID is the operation ID of an attempt, which says whose it is.
func attemptID(mm *v1alpha1.MeshiMachine, attempt int32) string {
	return attemptsOf(mm) + strconv.Itoa(int(attempt))
}

// attemptsOf begins the operation IDs of all attempts of a machine.
func attemptsOf(mm *v1alpha1.MeshiMachine) string { return attemptsBy(mm.UID) }

func attemptsBy(uid types.UID) string { return "machine-" + string(uid) + "-" }

// openInstall is the ID of the install that the machine which claimed a host asked for, and
// that has not ended: its request stands, or its operation waits, runs or cleans up. ""
// without one.
func openInstall(h *v1alpha1.MeshiHost, by string) string {
	if req, err := v1alpha1.ParseOperationRequest(h.Annotations[v1alpha1.AnnotationOperation]); err == nil && req.Action == v1alpha1.ActionInstall && req.RequestedBy == by {
		return req.ID
	}
	if op := h.Status.LastOperation; op != nil && op.Action == v1alpha1.ActionInstall && op.RequestedBy == by && !ended(op.State) {
		return op.ID
	}
	return ""
}

func ended(s v1alpha1.OperationState) bool {
	return s == v1alpha1.OperationSucceeded || s == v1alpha1.OperationFailed
}

// ranHere says whether an install went through for a machine on the host that names it: one
// of this object, one of the object that the claim was made for, or one under its name that
// nobody has looked at the disks since. A host may be taken by a machine of the same name a
// second time, and a server that was given back is looked at before anybody gets it.
func ranHere(h *v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) bool {
	by, c := requester(mm), h.Spec.ConsumerRef
	return c != nil && slices.ContainsFunc(h.Status.Installs, func(in v1alpha1.HostInstall) bool {
		if in.State != v1alpha1.InstallSucceeded || in.By != by {
			return false
		}
		if strings.HasPrefix(in.OperationID, attemptsOf(mm)) || c.UID != "" && strings.HasPrefix(in.OperationID, attemptsBy(c.UID)) {
			return true
		}
		d := h.Status.Disks
		return d == nil || d.At == nil || in.StartedAt != nil && !in.StartedAt.Before(d.At)
	})
}

// failedFor says whether the last of a machine's attempts on its host failed.
func failedFor(h *v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) bool {
	return mm.Status.Install != nil && openInstall(h, requester(mm)) == "" && !ranHere(h, mm)
}

// gaveUp says whether a machine's attempts on its host are used up.
func gaveUp(h *v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) bool {
	return failedFor(h, mm) && mm.Status.Install.Attempts >= v1alpha1.MaxMachineInstalls
}

// installs goes on with the install of a machine's host, which has not gone through yet.
func (p *pass) installs(ctx context.Context, h *v1alpha1.MeshiHost, m *clusterv1.Machine, cluster *clusterv1.Cluster) (time.Duration, error) {
	r, mm, log := p.r, p.mm, logf.FromContext(ctx).WithValues("host", h.Name)
	installing := func(format string, args ...any) {
		p.not(v1alpha1.ConditionInstalled, v1alpha1.ReasonInstalling, fmt.Sprintf(format, args...))
	}
	switch {
	case v1alpha1.GivingBack(h):
		p.not(v1alpha1.ConditionInstalled, v1alpha1.ReasonGivingBack, "the host "+h.Name+" is being given back, and its machine is not being deleted: delete the Machine, and another one takes another host")
		return r.every, p.write(ctx)
	case h.DeletionTimestamp != nil:
		p.not(v1alpha1.ConditionInstalled, v1alpha1.ReasonHostDeleted, "the host "+h.Name+" is being deleted in the inventory: delete the Machine, and another one takes another host")
		return r.every, p.write(ctx)
	}
	in := mm.Status.Install
	if open := openInstall(h, requester(mm)); open != "" {
		if in != nil && in.OperationID == open {
			if err := p.sends(ctx, h, m, cluster); err != nil {
				return 0, err
			}
			installing("install %d of %d on the host %s%s (operation %s)", in.Attempts, v1alpha1.MaxMachineInstalls, h.Name, stepText(h, open), open)
		} else {
			installing("an install that was asked for before goes on on the host %s%s (operation %s)", h.Name, stepText(h, open), open)
		}
		return r.every, p.write(ctx)
	}
	if in != nil && in.Attempts >= v1alpha1.MaxMachineInstalls {
		if c := meta.FindStatusCondition(mm.Status.Conditions, v1alpha1.ConditionInstalled); c == nil || c.Reason != v1alpha1.ReasonGaveUp {
			log.Info("an install for a machine failed, and it was the last attempt", "attempt", in.Attempts, "operation", in.OperationID)
		}
		p.not(v1alpha1.ConditionInstalled, v1alpha1.ReasonGaveUp, fmt.Sprintf("%d installs failed; the host %s says why. Delete the Machine: the host is given back and held, and another Machine takes another host", in.Attempts, h.Name))
		return 0, p.write(ctx)
	}
	if in != nil && in.RetryAt == nil {
		at := metav1.NewTime(r.claims.now().Add(installAgain[min(int(in.Attempts), len(installAgain))-1]))
		in.RetryAt = &at
		log.Info("an install for a machine failed", "attempt", in.Attempts, "operation", in.OperationID, "again", at.UTC().Format(time.RFC3339))
	}

	// None of what comes now counts as an attempt: it waits for a correction.
	if mm.Spec.ProviderID != "" {
		p.not(v1alpha1.ConditionInstalled, foreign.reason, "somebody else than meshi wrote spec.providerID, and it cannot be changed: nothing is installed for this machine. Delete its Machine")
		return 0, p.write(ctx)
	}
	why, system, err := r.waits(ctx, mm, m, cluster)
	if err != nil {
		return 0, err
	}
	if why != nil {
		p.not(v1alpha1.ConditionInstalled, why.reason, why.message)
		return r.every, p.write(ctx)
	}
	decision, refused, err := p.refused(ctx, h, system)
	if err != nil {
		return 0, err
	}
	if refused != "" {
		p.not(v1alpha1.ConditionInstalled, v1alpha1.ReasonHostRefuses, refused)
		return r.every, p.write(ctx)
	}
	if in != nil {
		if wait := in.RetryAt.Sub(r.claims.now()); wait > 0 {
			installing("install %d of %d on the host %s failed, and the host says why; the next one is at %s", in.Attempts, v1alpha1.MaxMachineInstalls, h.Name, in.RetryAt.UTC().Format(time.RFC3339))
			return min(wait, r.every), p.write(ctx)
		}
	}
	if v1alpha1.OperationActive(h) {
		installing("another operation runs on the host %s: the install comes after it", h.Name)
		return r.every, p.write(ctx)
	}
	return p.asks(ctx, h, system, decision)
}

// stepText is where an install is, as the host says it.
func stepText(h *v1alpha1.MeshiHost, id string) string {
	if op := h.Status.LastOperation; op != nil && op.ID == id && op.Step != "" {
		return " is at the step " + op.Step
	}
	return " waits for its turn"
}

// asks counts an attempt and asks the host controller for the install.
func (p *pass) asks(ctx context.Context, h *v1alpha1.MeshiHost, system *system, decision string) (time.Duration, error) {
	r, mm := p.r, p.mm
	attempt := int32(1)
	if mm.Status.Install != nil {
		attempt = mm.Status.Install.Attempts + 1
	}
	for knows(h, attemptID(mm, attempt)) {
		attempt++ // (a status that somebody took away: no ID is used twice)
	}
	id := attemptID(mm, attempt)
	mm.Status.Install = &v1alpha1.MachineInstall{OperationID: id, Attempts: attempt}
	p.not(v1alpha1.ConditionInstalled, v1alpha1.ReasonInstalling, fmt.Sprintf("install %d of %d on the host %s%s (operation %s)", attempt, v1alpha1.MaxMachineInstalls, h.Name, stepText(h, id), id))
	if err := p.write(ctx); err != nil {
		return 0, err
	}
	req := v1alpha1.OperationRequest{
		ID: id, Action: v1alpha1.ActionInstall, RequestedBy: requester(mm), RequestedAt: r.claims.now().UTC(),
		Params: map[string]string{
			v1alpha1.ParamProfile: mm.Spec.OSProfile.Name, v1alpha1.ParamProfileSource: cmp.Or(mm.Spec.OSProfile.Source, v1alpha1.ProfilePublished),
			v1alpha1.ParamHostname: system.check.Hostname,
		},
	}
	if mm.Spec.NetworkFromConfig {
		req.Params[v1alpha1.ParamNetworkFromConfig] = "true"
	}
	if decision != "" {
		req.Params[v1alpha1.ParamDecision] = decision
	}
	if err := r.claims.request(ctx, h, mm, req); err != nil {
		return 0, err
	}
	logf.FromContext(ctx).Info("asked for the install of a machine", "host", h.Name, "attempt", attempt, "operation", id, "profile", mm.Spec.OSProfile.Name)
	return r.every, r.claims.stores(ctx, h, id, system)
}

// knows says whether a host has seen an operation.
func knows(h *v1alpha1.MeshiHost, id string) bool {
	op := h.Status.LastOperation
	return op != nil && op.ID == id || v1alpha1.InstallOf(h, id) != nil ||
		slices.ContainsFunc(h.Status.History, func(e v1alpha1.HistoryEntry) bool { return e.OperationID == id })
}

// requestRounds is how often a request is written anew where somebody changed the host
// meanwhile, and requestPause how long meshi waits before that.
const (
	requestRounds = 5
	requestPause  = 100 * time.Millisecond
)

// request writes the request for an install into the annotation of a machine's host. The
// attempt is counted by now, and is lost where that does not succeed: so it is tried again
// where nothing was stored for sure, but never where the host has seen the request.
func (c claims) request(ctx context.Context, h *v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine, req v1alpha1.OperationRequest) error {
	for round := 1; ; round++ {
		before := h.DeepCopy()
		if h.Annotations == nil {
			h.Annotations = map[string]string{}
		}
		h.Annotations[v1alpha1.AnnotationOperation] = req.String()
		err := c.hosts.Patch(ctx, h, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
		if err == nil {
			return nil
		}
		if round == requestRounds || !apierrors.IsConflict(err) && !inprocess.MayBeStored(err) {
			return fmt.Errorf("asking for the install on the host %s: %w", h.Name, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(requestPause):
		}
		var now v1alpha1.MeshiHost
		if err := c.inventory.live.Get(ctx, client.ObjectKeyFromObject(h), &now); err != nil {
			return fmt.Errorf("reading the host %s: %w", h.Name, err)
		}
		switch {
		case openInstall(&now, req.RequestedBy) == req.ID, knows(&now, req.ID):
			now.DeepCopyInto(h)
			return nil // it went through, and its answer was lost
		case !names(&now, mm), v1alpha1.GivingBack(&now), now.DeletionTimestamp != nil, v1alpha1.OperationActive(&now):
			return errFaster
		}
		now.DeepCopyInto(h)
	}
}

// stores gives the host controller the machine configuration for an attempt.
func (c claims) stores(ctx context.Context, h *v1alpha1.MeshiHost, id string, system *system) error {
	err := machineconfig.Put(ctx, c.hosts, c.inventory.live, h, id, system.check.MachineConfig)
	if errors.Is(err, machineconfig.ErrWithdrawn) {
		return nil // (the next look says how it ended)
	}
	if err != nil {
		return fmt.Errorf("storing the machine configuration for the install on the host %s: %w", h.Name, err)
	}
	return nil
}

// sends stores the machine configuration of an attempt that is open once more where it is
// missing, as meshi stopped right after the request. The install waits for it for a minute.
func (p *pass) sends(ctx context.Context, h *v1alpha1.MeshiHost, m *clusterv1.Machine, cluster *clusterv1.Cluster) error {
	c, id := p.r.claims, p.mm.Status.Install.OperationID
	if op := h.Status.LastOperation; op != nil && op.ID == id && (ended(op.State) || op.Cleanup != nil) {
		return nil
	}
	switch _, err := machineconfig.Load(ctx, c.inventory.live, h, id); {
	case err == nil:
		return nil
	case !errors.Is(err, machineconfig.ErrGone):
		return fmt.Errorf("reading the machine configuration for the host %s: %w", h.Name, err)
	}
	why, system, err := p.r.waits(ctx, p.mm, m, cluster)
	if err != nil || why != nil {
		return err // (without a file that is right the install ends by itself)
	}
	return c.stores(ctx, h, id, system)
}

// refused says why no install goes on the host of a machine now, "" where one does, and
// with the hash of which decision about the disks it is asked for ("" for disks that look
// empty). The host's side would refuse it too, after an attempt was counted for it: and
// most of this only a person can change.
func (p *pass) refused(ctx context.Context, h *v1alpha1.MeshiHost, system *system) (decision, why string, err error) {
	c := p.r.claims
	if err := machineconfig.Check(ctx, c.inventory.live, h); errors.Is(err, hostsecret.ErrNotManaged) {
		return "", "the Secret " + v1alpha1.HostInstallSecretName(h.Name) + " in the inventory was not made by meshi, and is where the machine configuration is to be: delete it", nil
	} else if err != nil {
		return "", "", fmt.Errorf("looking for the Secret of the install on the host %s: %w", h.Name, err)
	}
	var acct v1alpha1.MeshiAccount
	at := types.NamespacedName{Namespace: h.Namespace, Name: h.Spec.AccountRef.Name}
	if err := c.inventory.live.Get(ctx, at, &acct); client.IgnoreNotFound(err) != nil {
		return "", "", fmt.Errorf("reading the account %s: %w", at, err)
	}
	waits := func(what refusal) string {
		return fmt.Sprintf("no install on the host %s now: it is one %s. meshi goes on once that is over, and counts no attempt", h.Name, what)
	}
	switch phase := v1alpha1.ComputePhase(h); {
	case phase == v1alpha1.HostMissing:
		return "", waits(refusedMissing), nil
	case h.Spec.Maintenance:
		return "", waits(refusedMaintenance), nil
	case acct.Name == "" || acct.DeletionTimestamp != nil:
		return "", waits(refusedNoAccount), nil
	}
	if what := ofAccount(h, &acct); what != fits {
		return "", waits(what), nil
	}
	kept, err := c.disks(ctx, client.ObjectKeyFromObject(h))
	if err != nil {
		return "", "", err
	}
	decision, ok := decisionFor(h, kept, requester(p.mm), c.now())
	if !ok {
		return "", fmt.Sprintf("nothing is installed on the host %s: no decision about its disks holds any more, and nobody decides about them while it is claimed. "+
			"Delete the Machine: the host is given back, a person decides about it, and another Machine takes another host", h.Name), nil
	}
	if what := system.refuses(ctx, h, &acct); what != fits {
		return "", waits(what), nil
	}
	return decision, "", nil
}

// decisionFor is the hash of the decision about the disks that an install of a claimed host
// goes by: that of the claim, or what an earlier attempt made of it. "" is for disks that
// look empty. It is false where nobody decided, where the decision does not hold any more,
// and where a person made it that frees the host for nobody else.
func decisionFor(h *v1alpha1.MeshiHost, kept *v1alpha1.MeshiHostDisks, by string, now time.Time) (string, bool) {
	var stored *v1alpha1.DiskDecision
	if kept != nil {
		stored = kept.Spec.Decision
	}
	free := hostdisks.Free(h, kept, now)
	if stored == nil {
		return "", free.Reason == v1alpha1.DisksFreeBlank && !hostdisks.WrittenOver(h, kept)
	}
	dec, err := hostdisks.ReadDecision(stored)
	switch {
	case err != nil, hostdisks.Void(h, stored), free.State == v1alpha1.DecisionRunOut, free.State == v1alpha1.DecisionChanged:
		return "", false
	case !v1alpha1.TakenFromRule(stored) && hostdisks.Elsewhere(h, stored):
		return "", false
	case !stored.Free && stored.By != by:
		return "", false // (a person's, for an install of their own)
	case hostdisks.ForEmpty(stored, by):
		return "", true
	}
	// what an install left half-written is compared with the decision on the server
	if survey, ok := hostdisks.Decode(kept.Status.Survey); ok && kept.Status.Written == nil && !hostdisks.StaleLook(h, kept) &&
		(hostdisks.LeavesData(survey, dec) || hostdisks.ErasesOthers(survey, dec)) {
		return "", false
	}
	return stored.Hash, true
}
