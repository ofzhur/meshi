// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// HostAcquisition says whether acquisition keeps a host from being
// Available (its Acquired condition).
type HostAcquisition struct {
	// State is notRequired, grandfathered, acquired or overridden for a
	// host it does not keep; waiting, inProgress, failed or ruledOut for
	// one it keeps Pending; "" for a host no sync has seen since meshi
	// has acquisitions.
	State string `json:"state"`
	// Message says why.
	Message string `json:"message"`
	// Arrival is Before for a host whose server was there when its
	// account's acquisition was turned on: meshi logs in to it only when
	// somebody asks for it. "" for every other.
	Arrival string `json:"arrival"`
}

// AcquisitionRecord is the record of a host's acquisitions
// (status.acquisition).
type AcquisitionRecord struct {
	// Expected is the hardware the provider names (memory and disks);
	// null before a refresh or an acquisition read it.
	Expected *Hardware `json:"expected"`
	// Result is how the last acquisition that ended went: Acquired,
	// RuledOut or Failed; "" without one.
	Result      string `json:"result"`
	Message     string `json:"message"`
	OperationID string `json:"operationID"`
	// Via is where it read the hardware, or was to: running (the system
	// the server runs) or rescue (the provider's rescue system); "" for a
	// record from before meshi told the two apart.
	Via string     `json:"via"`
	By  string     `json:"by"`
	At  *time.Time `json:"at"`
	// Checks are those of the last acquisition that logged in.
	Checks          []AcquisitionCheck `json:"checks"`
	AcquiredAt      *time.Time         `json:"acquiredAt"`
	FailedAt        *time.Time         `json:"failedAt"`
	GrandfatheredAt *time.Time         `json:"grandfatheredAt"`
	// Override is who last accepted the host as it is; null when nobody
	// did.
	Override *AcquisitionOverride `json:"override"`
}

// AcquisitionCheck is one check of an acquisition.
type AcquisitionCheck struct {
	// Name is diskHealth, diskCount or memory.
	Name string `json:"name"`
	// Result is passed, failed or notChecked.
	Result  string `json:"result"`
	Message string `json:"message"`
}

// AcquisitionOverride is a person's decision to take a host as it is.
type AcquisitionOverride struct {
	By   string     `json:"by"`
	At   *time.Time `json:"at"`
	Note string     `json:"note"`
}

// AccountAcquisition is an account's acquisition setting and how many of
// its hosts it keeps from being Available.
type AccountAcquisition struct {
	Enabled bool `json:"enabled"`
	// EnabledSince is when a sync first found it on and went through;
	// null before that, and while it is off.
	EnabledSince *time.Time `json:"enabledSince"`
	// NotAcquired counts the account's hosts, neither archived nor
	// Missing, that wait for an acquisition, are being acquired, failed
	// it or are ruled out.
	NotAcquired int `json:"notAcquired"`
}

// acquisitionInput is the acquisition setting in a request.
type acquisitionInput struct {
	Enabled *bool `json:"enabled"`
}

// checkAcquisition checks an acquisition setting a request gives.
func checkAcquisition(p *problems, in Optional[acquisitionInput]) {
	if in.HasValue() && in.Value.Enabled == nil {
		p.add("acquisition.enabled", "must be true or false")
	}
}

// spec is the setting as spec.acquisition has it, for a value that
// checkAcquisition passed (Enabled is set); the callers handle null.
func (in *acquisitionInput) spec() *v1alpha1.AcquisitionSpec {
	return &v1alpha1.AcquisitionSpec{Enabled: *in.Enabled}
}

// onOff is an acquisition setting in the audit log.
func onOff(spec *v1alpha1.AcquisitionSpec) string {
	if spec != nil && spec.Enabled {
		return "on"
	}
	return "off"
}

// acquisitionStates are the API's names of the Acquired condition's
// reasons.
var acquisitionStates = map[string]string{
	v1alpha1.AcquiredNotRequired:   "notRequired",
	v1alpha1.AcquiredGrandfathered: "grandfathered",
	v1alpha1.AcquiredAcquired:      "acquired",
	v1alpha1.AcquiredOverridden:    "overridden",
	v1alpha1.AcquiredWaiting:       "waiting",
	v1alpha1.AcquiredInProgress:    "inProgress",
	v1alpha1.AcquiredFailed:        "failed",
	v1alpha1.AcquiredRuledOut:      "ruledOut",
}

// notAcquiredStates are the states that keep a host Pending, as the
// summary counts them.
var notAcquiredStates = []string{"waiting", "inProgress", "failed", "ruledOut"}

// newHostAcquisition converts a host's Acquired condition, and whether its
// server was there before.
func newHostAcquisition(h *v1alpha1.MeshiHost) HostAcquisition {
	var a HostAcquisition
	if h.Status.Acquisition != nil {
		a.Arrival = h.Status.Acquisition.Arrival
	}
	if c := v1alpha1.AcquiredCondition(h); c != nil {
		a.State, a.Message = acquisitionStates[c.Reason], c.Message
	}
	return a
}

// newAcquisitionRecord converts a host's status.acquisition; nil without
// one, and for one that says only when the server came (Arrival), which is
// in the HostAcquisition.
func newAcquisitionRecord(a *v1alpha1.HostAcquisition) *AcquisitionRecord {
	if a == nil || reflect.DeepEqual(*a, v1alpha1.HostAcquisition{Arrival: a.Arrival}) {
		return nil
	}
	out := &AcquisitionRecord{
		Expected:        newHardware(a.Expected),
		Result:          a.Result,
		Message:         a.Message,
		OperationID:     a.OperationID,
		Via:             a.Via,
		By:              a.By,
		At:              timePtr(a.At),
		Checks:          make([]AcquisitionCheck, 0, len(a.Checks)),
		AcquiredAt:      timePtr(a.AcquiredAt),
		FailedAt:        timePtr(a.FailedAt),
		GrandfatheredAt: timePtr(a.GrandfatheredAt),
	}
	for _, c := range a.Checks {
		out.Checks = append(out.Checks, AcquisitionCheck{Name: c.Name, Result: c.Result, Message: c.Message})
	}
	if o := a.Override; o != nil {
		out.Override = &AcquisitionOverride{By: o.By, At: timePtr(&o.At), Note: o.Note}
	}
	return out
}

// newAccountAcquisition converts an account's acquisition, without the
// count of its hosts; nil when the account does not set it.
func newAccountAcquisition(a *v1alpha1.MeshiAccount) *AccountAcquisition {
	if a.Spec.Acquisition == nil {
		return nil
	}
	out := &AccountAcquisition{Enabled: a.Spec.Acquisition.Enabled}
	if st := a.Status.Acquisition; st != nil && out.Enabled {
		out.EnabledSince = timePtr(st.EnabledSince)
	}
	return out
}

// countsNotAcquired says whether a host counts as one its acquisition
// keeps from being Available: archived and Missing hosts are kept by
// something else.
func countsNotAcquired(h *v1alpha1.MeshiHost) bool {
	if !v1alpha1.AwaitsAcquisition(h) {
		return false
	}
	phase := v1alpha1.ComputePhase(h)
	return phase != v1alpha1.HostArchived && phase != v1alpha1.HostMissing
}

// notAcquired counts the hosts their acquisition keeps from being
// Available, by account.
func notAcquired(hosts []v1alpha1.MeshiHost) map[types.NamespacedName]int {
	out := map[types.NamespacedName]int{}
	for i := range hosts {
		if h := &hosts[i]; countsNotAcquired(h) {
			out[types.NamespacedName{Namespace: h.Namespace, Name: h.Spec.AccountRef.Name}]++
		}
	}
	return out
}

// accountAnswer is an account as the API answers it: NewAccount, with the
// hosts its acquisition keeps from being Available counted from the
// cache.
func (s *Server) accountAnswer(ctx context.Context, a *v1alpha1.MeshiAccount) (Account, error) {
	out := NewAccount(a, s.opts.DefaultSyncInterval)
	if out.Acquisition == nil {
		return out, nil
	}
	var hosts v1alpha1.MeshiHostList
	// read only, and an account may have many hosts
	if err := s.opts.Client.List(ctx, &hosts, client.InNamespace(a.Namespace), client.UnsafeDisableDeepCopy); err != nil {
		return Account{}, fmt.Errorf("listing the meshihosts of %s: %w", accountRef(a.Namespace, a.Name), err)
	}
	out.Acquisition.NotAcquired = notAcquired(hosts.Items)[client.ObjectKeyFromObject(a)]
	return out, nil
}

// checkKeyInUse refuses a change of an account's SSH key while an
// acquire-rescue or an install of one of its hosts is requested or under
// way: the rescue system is armed with that key, and no other gets in;
// an install gives the new system's administrator its public half. The
// hosts are read from the cache; a request written at this moment slips
// through, and its operation then fails and cleans up.
func (s *Server) checkKeyInUse(ctx context.Context, acct *v1alpha1.MeshiAccount) error {
	var hosts v1alpha1.MeshiHostList
	if err := s.opts.Client.List(ctx, &hosts, client.InNamespace(acct.Namespace), client.UnsafeDisableDeepCopy); err != nil {
		return fmt.Errorf("listing the meshihosts of %s: %w", accountRef(acct.Namespace, acct.Name), err)
	}
	for i := range hosts.Items {
		h := &hosts.Items[i]
		if h.Spec.AccountRef.Name != acct.Name {
			continue
		}
		if action := stepsUnderWay(h); action == v1alpha1.ActionAcquireRescue || action == v1alpha1.ActionInstall {
			return errConflict("%s has %s under way on %s; wait for it or cancel it", accountRef(acct.Namespace, acct.Name), action, h.Name)
		}
	}
	return nil
}

// checkAcquisitionAction refuses an acquire of a host that meshi has
// nothing to log in to with, an acquire-rescue of a server the ISP does not
// list, whose rescue system meshi could not get into, or whose disks an
// install may have half-written (it ends by starting the server from
// them), and an accept of a host that needs none.
func checkAcquisitionAction(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, action string) error {
	switch {
	case action == v1alpha1.ActionAcquire:
		if why := v1alpha1.NoLogin(h, acct); why != "" {
			return errInvalid("action: acquire needs something to log in with: %s", why)
		}
	case action == v1alpha1.ActionAcquireRescue && v1alpha1.ComputePhase(h) == v1alpha1.HostMissing:
		return errConflict("%s does not list the server of %s; acquire-rescue needs it listed", accountRef(acct.Namespace, acct.Name), hostRef(h.Namespace, h.Name))
	case action == v1alpha1.ActionAcquireRescue && v1alpha1.HalfWritten(h):
		return errConflict("%s", v1alpha1.HalfWrittenRefusal(h, action))
	case action == v1alpha1.ActionAcquireRescue:
		if problem := v1alpha1.RescueProblem(h, acct); problem != "" {
			return errInvalid("action: %s", problem)
		}
	case action == v1alpha1.ActionAccept && !v1alpha1.Acceptable(h):
		return errConflict("%s needs no accept: %s", hostRef(h.Namespace, h.Name), v1alpha1.AcquisitionState(h))
	}
	return nil
}
