// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

// This file holds what the API knows of the ISP's rescue system as the place
// where servers wait for an install: the account's setting
// (spec.acquisition.rescue), where the servers are, their places in the queue
// of the moves, and which of them an old key still opens.

// rescueForNewAccounts is whether an account that is created without saying so
// (acquisition.rescue.required left out) requires that its servers wait in the
// rescue system, where they can (requiredByDefault). The UI's add dialog starts
// its box the same way. It is about new accounts alone, and of those only about the
// ones that are made here: no other account ever requires it unless somebody says so,
// neither one that is there nor one from git, the chart or kubectl.
const rescueForNewAccounts = true

// requiredByDefault is spec.acquisition.rescue of a new account that does not
// say whether its servers are to wait in the rescue system; on is
// rescueForNewAccounts. nil leaves the question open: the account does not have
// what it needs (acquisition, and an SSH key: every ISP that meshi knows has a
// rescue system), or on is false. It does not trust the first host key of a rescue
// system for anybody: where the servers cannot wait without that, the answer says so
// (AccountRescue.Problem).
func requiredByDefault(on bool, a *v1alpha1.MeshiAccount) *v1alpha1.RescueSpec {
	if !on || !v1alpha1.AcquisitionEnabled(a) || a.Spec.Inspection == nil || a.Spec.Inspection.SSHKeyRef == nil {
		return nil
	}
	return &v1alpha1.RescueSpec{Required: &on}
}

// answersRequired gives a new account whose request does not say whether its servers
// are to wait in the rescue system what requiredByDefault says, beside what the
// request does say.
func answersRequired(a *v1alpha1.MeshiAccount) {
	if asked := requiredByDefault(rescueForNewAccounts, a); asked != nil {
		if said := rescueSpec(a); said != nil {
			asked.TrustFirstHostKey, asked.NewServers = said.TrustFirstHostKey, said.NewServers
		}
		a.Spec.Acquisition.Rescue = asked
	}
}

// AccountRescue is what the ISP's rescue system is to an account's hosts: the
// setting, and where the servers are.
type AccountRescue struct {
	// Required says whether a host is Available only while its server waits in
	// the rescue system; null while nobody answered that, which is as false.
	Required *bool `json:"required"`
	// Answered is false while Required is null.
	Answered bool `json:"answered"`
	// NewServers says whether meshi moves a new server of the account into the
	// rescue system by itself. NewSince is since when a server that comes is a new
	// one: the servers that were there before that never are; null while that is off,
	// and until meshi has listed the account's servers twice, ten minutes apart.
	// NewProblem says why no server is a new one although NewSince is there; ""
	// when nothing keeps one from it.
	NewServers bool       `json:"newServers"`
	NewSince   *time.Time `json:"newSince"`
	NewProblem string     `json:"newProblem"`
	// TrustFirstHostKey says whether meshi trusts the first host key that a
	// rescue system shows which it started, for that alone. An account with
	// inspection.passwordToNewHostKey does so without it.
	TrustFirstHostKey bool `json:"trustFirstHostKey"`
	// Problem says what keeps the account's servers from waiting there,
	// whether that is required or not; "" when nothing is known to.
	Problem string `json:"problem"`
	// Counts are the hosts by where their servers are (Ready, Moving,
	// NoAnswer, NotThere), neither archived nor Missing ones: every host where
	// it is required, and otherwise those that somebody moved, or asked to
	// move.
	Counts map[string]int `json:"counts"`
	// OpenToOldKey are the names of the hosts, archived ones too, whose servers
	// may still run a rescue system that lets in another key than the account
	// has now: only a restart ends that.
	OpenToOldKey []string `json:"openToOldKey"`
	// MovesAnHour is how many acquire-rescues of the account start in an hour
	// at most, 0 where none does, and SyncRequestsAnHour how many requests its
	// syncs take at the ISP in that time, which is why; null where the ISP's
	// limit does not matter (Hetzner Cloud).
	MovesAnHour        *int `json:"movesAnHour"`
	SyncRequestsAnHour *int `json:"syncRequestsAnHour"`
}

// rescueInput is the setting in a request. What is left out stays as it is.
type rescueInput struct {
	// Required null takes the answer back.
	Required Optional[bool] `json:"required"`
	// NewServers null is false. Left out, it goes off with Required.
	NewServers Optional[bool] `json:"newServers"`
	// TrustFirstHostKey null is false.
	TrustFirstHostKey Optional[bool] `json:"trustFirstHostKey"`
}

// apply is the setting after the request, from the account's before (nil for
// none); nil where nothing of it is left.
func (in *rescueInput) apply(old *v1alpha1.RescueSpec) *v1alpha1.RescueSpec {
	out := &v1alpha1.RescueSpec{}
	if old != nil {
		out = old.DeepCopy()
	}
	switch {
	case in.Required.Null:
		out.Required = nil
	case in.Required.Set:
		out.Required = &in.Required.Value
	}
	switch {
	case in.NewServers.Set:
		out.NewServers = in.NewServers.Value
	case out.Required == nil || !*out.Required:
		out.NewServers = false
	}
	if in.TrustFirstHostKey.Set {
		out.TrustFirstHostKey = in.TrustFirstHostKey.Value
	}
	if *out == (v1alpha1.RescueSpec{}) {
		return nil
	}
	return out
}

// answers says whether the request says anything of whether the account's servers
// are to wait in the rescue system: yes, no, or that this stays open (null).
func (in *acquisitionInput) answers() bool {
	return in.Rescue.Null || in.Rescue.Set && in.Rescue.Value.Required.Set
}

// requires says whether the request asks for hosts that are Available only
// while their servers wait in the rescue system.
func (in *acquisitionInput) requires() bool {
	return in.Rescue.HasValue() && in.Rescue.Value.Required.HasValue() && in.Rescue.Value.Required.Value
}

// requiredLacks says what keeps the servers of an account from waiting that
// requires it; "" where nothing is known to, and of any other account.
func requiredLacks(a *v1alpha1.MeshiAccount) string {
	r := rescueSpec(a)
	switch {
	case r == nil || r.Required == nil || !*r.Required:
		return ""
	case !v1alpha1.AcquisitionEnabled(a):
		return "needs acquisition.enabled: a host is acquired before it is Available; send required: false to turn both off"
	}
	return v1alpha1.RescueSettingProblem(a)
}

// checkRequired refuses a request after which an account would require what its
// servers cannot do: one that asks for it (asks), and one that takes away what
// they need. One that changes something else of an account that somebody wrote
// so with kubectl goes through. before is the account before the request, nil
// for a new one.
func checkRequired(before, after *v1alpha1.MeshiAccount, asks bool) error {
	lacks := requiredLacks(after)
	if lacks == "" || !asks && before != nil && requiredLacks(before) == lacks {
		return nil
	}
	return errInvalid("acquisition.rescue.required: %s", lacks)
}

// newServersLack says what keeps meshi from moving the new servers of an account by
// itself that has it do so; "" where nothing is known to, and of any other account.
func newServersLack(a *v1alpha1.MeshiAccount) string {
	switch r := rescueSpec(a); {
	case r == nil || !r.NewServers:
		return ""
	case r.Required == nil || !*r.Required:
		return "needs acquisition.rescue.required: a new server is moved to wait in the rescue system"
	}
	return requiredLacks(a)
}

// checkNewServers refuses a request after which meshi would move the new servers of
// an account by itself, where they cannot wait in the rescue system, and one that
// turns that on by a principal who may not install: it says of servers that nobody
// has seen yet that what is on their disks may be erased. before is the account
// before the request, nil for a new one.
func (s *Server) checkNewServers(r *http.Request, before, after *v1alpha1.MeshiAccount) error {
	if v1alpha1.AsksForNewServers(after) && (before == nil || !v1alpha1.AsksForNewServers(before)) {
		if err := s.require(r, authz.HostsInstall, after.Namespace); err != nil {
			return err
		}
	}
	if lack := newServersLack(after); lack != "" && (before == nil || newServersLack(before) != lack) {
		return errInvalid("acquisition.rescue.newServers: %s", lack)
	}
	return nil
}

func rescueSpec(a *v1alpha1.MeshiAccount) *v1alpha1.RescueSpec {
	if a.Spec.Acquisition == nil {
		return nil
	}
	return a.Spec.Acquisition.Rescue
}

// requiredWord is spec.acquisition.rescue.required in the audit log.
func requiredWord(r *v1alpha1.RescueSpec) string {
	if r == nil || r.Required == nil {
		return "not answered"
	}
	return onOff(*r.Required)
}

// rescueAudit are the details of an account's change for the audit log: what
// the setting was and is, for each of the three that changed. before is nil for
// a new account, of which only what is set is told.
func rescueAudit(before, after *v1alpha1.MeshiAccount) map[string]string {
	is := rescueSpec(after)
	trusts := func(r *v1alpha1.RescueSpec) string { return onOff(r != nil && r.TrustFirstHostKey) }
	takes := func(r *v1alpha1.RescueSpec) string { return onOff(r != nil && r.NewServers) }
	out := map[string]string{}
	if before == nil {
		if is != nil {
			out["rescueRequired"], out["trustFirstHostKey"], out["newServers"] = requiredWord(is), trusts(is), takes(is)
		}
		return out
	}
	was := rescueSpec(before)
	if a, b := requiredWord(was), requiredWord(is); a != b {
		out["rescueRequired"], out["rescueRequiredBefore"] = b, a
	}
	if a, b := trusts(was), trusts(is); a != b {
		out["trustFirstHostKey"], out["trustFirstHostKeyBefore"] = b, a
	}
	if a, b := takes(was), takes(is); a != b {
		out["newServers"], out["newServersBefore"] = b, a
	}
	return out
}

// errNoRescueSetting is the answer to a request that sets
// spec.acquisition.rescue where the CRD in the cluster does not have it, and to
// one for a new account that would have it by default (requiredByDefault). err is
// what the API server said (unknownRescueSetting): a CRD may know the setting, and
// no newServers in it.
func errNoRescueSetting(err error) error {
	field, or := "spec.acquisition.rescue", "acquisition.rescue: null"
	if strings.Contains(err.Error(), "acquisition.rescue.newServers") {
		field, or = "spec.acquisition.rescue.newServers", "acquisition.rescue.newServers: false"
	}
	return newError(http.StatusInternalServerError, CodeInternal,
		"the MeshiAccount CRD in the cluster (meshiaccounts.%s) is older than meshi and does not know %s; "+
			"upgrade meshi's CRDs (docs/install.md), then try again, or send %s", v1alpha1.GroupVersion.Group, field, or)
}

// unknownRescueSetting says whether err is of a strict write whose
// spec.acquisition.rescue the CRD in the cluster does not know.
func unknownRescueSetting(err error) bool {
	return unknownFields(err) && strings.Contains(err.Error(), "acquisition.rescue")
}

// checkRescueSetting refuses a setting where the CRD in the cluster does not
// have it, which would drop it without a word, as checkRegisterKey does.
func (s *Server) checkRescueSetting(ctx context.Context, acct *v1alpha1.MeshiAccount, a *v1alpha1.AcquisitionSpec) error {
	if a == nil || a.Rescue == nil {
		return nil
	}
	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"acquisition": a}})
	if err != nil {
		return fmt.Errorf("encoding the acquisition of %s: %w", accountRef(acct.Namespace, acct.Name), err)
	}
	probe := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: acct.Namespace, Name: acct.Name}}
	err = s.opts.Client.Patch(ctx, probe, client.RawPatch(types.MergePatchType, patch), client.DryRunAll, client.FieldValidation(metav1.FieldValidationStrict))
	if unknownRescueSetting(err) {
		return errNoRescueSetting(err)
	}
	return nil
}

// newAccountRescue converts an account's setting, without what its hosts say
// (countRescue).
func newAccountRescue(a *v1alpha1.MeshiAccount, defaultSyncInterval time.Duration) AccountRescue {
	out := AccountRescue{Problem: v1alpha1.RescueSettingProblem(a), Counts: rescueCounts(), OpenToOldKey: []string{}}
	if r := rescueSpec(a); r != nil {
		if r.Required != nil {
			required := *r.Required
			out.Required, out.Answered = &required, true
		}
		out.TrustFirstHostKey, out.NewServers = r.TrustFirstHostKey, r.NewServers
	}
	if known := v1alpha1.KnownOf(a); known != nil && v1alpha1.AsksForNewServers(a) {
		out.NewSince, out.NewProblem = timePtr(known.ClosedAt), known.Message
	}
	if moves, syncs := v1alpha1.MovesAnHour(a, effectiveSyncInterval(a, defaultSyncInterval)); syncs > 0 {
		out.MovesAnHour, out.SyncRequestsAnHour = &moves, &syncs
	}
	return out
}

// rescueCounts are no hosts in each state.
func rescueCounts() map[string]int {
	out := make(map[string]int, len(v1alpha1.InRescueStates))
	for _, state := range v1alpha1.InRescueStates {
		out[state] = 0
	}
	return out
}

// count adds one of the account's hosts. key is the fingerprint of the key that
// the account has now, and known says whether that is known.
func (r *AccountRescue) count(h *v1alpha1.MeshiHost, key string, known bool) {
	if state, ok := v1alpha1.CountedRescueState(h); ok {
		r.Counts[state]++
	}
	if known && v1alpha1.OpenToOldKey(h, key) {
		r.OpenToOldKey = append(r.OpenToOldKey, h.Name)
	}
}

// keyNow is the SHA256 fingerprint of the key that the account has now: "" for
// an account without one. ssh is the key as the account's answer has it; known
// is false while that has none, as right after a change that no reconcile of the
// account has read yet.
func keyNow(a *v1alpha1.MeshiAccount, ssh *AccountSSH) (fingerprint string, known bool) {
	switch {
	case inspectionKeyRef(a) == "":
		return "", true
	case ssh == nil || ssh.FingerprintSHA256 == "":
		return "", false
	}
	return ssh.FingerprintSHA256, true
}

// newRescue is where a host's server is, seen from the rescue system
// (v1alpha1.RescueState); nil when nobody ever moved it there or asked for
// that, and its account does not want it there. Its place in the queue of the
// moves is the caller's to fill in (Server.places).
func newRescue(h *v1alpha1.MeshiHost) *HostRescue {
	if !v1alpha1.TellsRescueState(h) {
		return nil
	}
	state, why := v1alpha1.RescueState(h)
	out := &HostRescue{State: state, Message: why, Returns: []time.Time{}}
	if w := h.Status.Waiting; w != nil {
		for _, at := range w.Returns {
			out.Returns = append(out.Returns, at.UTC())
		}
		out.Runs, out.Since, out.ReadyAt, out.By, out.Clean = string(w.Runs), timePtr(&w.Since), timePtr(w.ReadyAt), w.By, w.Clean
		out.OwnSystemKnown = len(w.OwnKeys) > 0
	}
	switch v1alpha1.ComputePhase(h) {
	case v1alpha1.HostArchived, v1alpha1.HostMissing: // (nobody looks at them)
	default:
		out.Undecided = v1alpha1.InRescueCondition(h) != nil && v1alpha1.ReturnOpen(h, time.Now())
	}
	if state != v1alpha1.InRescueMoving {
		return out
	}
	if v1alpha1.WaitsInRescue(h) {
		// what becomes of it when the move fails, or is cancelled, goes by that
		out.Runs = string(v1alpha1.WaitingRunsRescue)
	}
	if op := h.Status.LastOperation; v1alpha1.Moving(h) {
		out.Since, out.By = timePtr(op.StartedAt), op.RequestedBy
	} else if req := v1alpha1.MoveAsked(h); req != nil {
		out.Since, out.By = nil, req.RequestedBy
		if !req.RequestedAt.IsZero() {
			out.Since = timePtr(&metav1.Time{Time: req.RequestedAt})
		}
	}
	return out
}

// places fills in the places of hosts in the queue of their account's moves:
// how many moves that wait start before the host's.
func (s *Server) places(ctx context.Context, hosts ...*Host) error {
	lines := map[types.NamespacedName]map[string]int{}
	for _, h := range hosts {
		if !h.waitsForMove {
			continue
		}
		key := types.NamespacedName{Namespace: h.Namespace, Name: h.Account}
		line, ok := lines[key]
		if !ok {
			var list v1alpha1.MeshiHostList
			// read only
			if err := s.opts.Client.List(ctx, &list, client.InNamespace(key.Namespace), client.UnsafeDisableDeepCopy); err != nil {
				return fmt.Errorf("listing the meshihosts of %s: %w", accountRef(key.Namespace, key.Name), err)
			}
			line = map[string]int{}
			for i, o := range v1alpha1.MovesInLine(list.Items, key.Namespace, key.Name) {
				line[o.Name] = i
			}
			lines[key] = line
		}
		if n, ok := line[h.Name]; ok && h.Rescue != nil {
			h.Rescue.Before = &n
		}
	}
	return nil
}

// maxNamed is how many hosts a refusal names.
const maxNamed = 5

// checkOldKeyOpens refuses another key of an account whose servers wait in the
// rescue system, unless the request says force: they go on letting the key in
// that they were started with, and no restart is meshi's to start. Those that
// were started with the new key do not count: next is its SHA256 fingerprint,
// "" for none and for one that nobody knows. The audit log has force where it
// was needed.
func (s *Server) checkOldKeyOpens(ctx context.Context, w http.ResponseWriter, acct *v1alpha1.MeshiAccount, next string, force bool) error {
	var hosts v1alpha1.MeshiHostList
	if err := s.opts.Client.List(ctx, &hosts, client.InNamespace(acct.Namespace), client.UnsafeDisableDeepCopy); err != nil {
		return fmt.Errorf("listing the meshihosts of %s: %w", accountRef(acct.Namespace, acct.Name), err)
	}
	var names []string
	for i := range hosts.Items {
		h := &hosts.Items[i]
		if h.Spec.AccountRef.Name != acct.Name || !v1alpha1.StillInRescue(h) || next != "" && h.Status.Waiting.Key == next {
			continue
		}
		names = append(names, h.Name)
	}
	switch {
	case len(names) == 0:
		return nil
	case force:
		setAuditDetails(w, map[string]string{"force": "true"})
		return nil
	}
	slices.Sort(names)
	who := strings.Join(names[:min(len(names), maxNamed)], ", ")
	if more := len(names) - maxNamed; more > 0 {
		who += fmt.Sprintf(" and %d more", more)
	}
	wait, they := fmt.Sprintf("%d servers of %s wait", len(names), accountRef(acct.Namespace, acct.Name)), "they go on letting the old key in as root until they restart"
	if len(names) == 1 {
		wait, they = fmt.Sprintf("1 server of %s waits", accountRef(acct.Namespace, acct.Name)), "it goes on letting the old key in as root until it restarts"
	}
	return errConflict("%s in the rescue system (%s), and %s: send force: true to change the key all the same", wait, who, they)
}

// checkNewRequired refuses a new account that asks for servers that wait in the
// rescue system, or for new ones that meshi moves there by itself, and lacks what
// they need, before a Secret is written.
func (s *Server) checkNewRequired(r *http.Request, in *accountCreate) error {
	if !in.Acquisition.HasValue() {
		return nil
	}
	a := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: in.Namespace}, Spec: v1alpha1.MeshiAccountSpec{
		Type: v1alpha1.ProviderType(in.Type), Acquisition: in.Acquisition.Value.apply(nil),
	}}
	if i := in.Inspection; i != nil {
		keyName := i.ExistingSecret
		if i.newKey() != "" || i.generates(nil) {
			keyName = sshSecretName(in.Name)
		}
		a.Spec.Inspection = inspectionSpec(i, nil, keyName, "")
	}
	if err := checkRequired(nil, a, true); err != nil {
		return err
	}
	if !in.Acquisition.Value.answers() {
		answersRequired(a)
	}
	return s.checkNewServers(r, nil, a)
}
