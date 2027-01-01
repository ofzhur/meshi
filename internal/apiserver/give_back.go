// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"slices"
	"time"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// This file holds what the API says of a claimed host that is given back
// (docs/hosts.md, "Giving a claimed host back"), and what it refuses then. The order
// itself, spec.giveBack, is written with kubectl, or by whatever claimed the host.

// HostGiveBack is how a host is given back, or how that ended the last time.
type HostGiveBack struct {
	// Consumer is the object whose claim it is about.
	Consumer GiveBackConsumer `json:"consumer"`
	// State is Stopping (the cluster's system may still run), Erasing (it cannot
	// start any more), Waiting (for the next try, or for what Message says) or Ended.
	State string `json:"state"`
	// StoppedAt is since when nothing of the cluster runs on the server; null
	// before that.
	StoppedAt *time.Time `json:"stoppedAt"`
	// Tries is how many tries failed, and NextAt when the next one is; null where
	// none is set.
	Tries  int32      `json:"tries"`
	NextAt *time.Time `json:"nextAt"`
	// Done and Total are the bytes that were erased, and all of them; 0 before an
	// erase began.
	Done  int64 `json:"done"`
	Total int64 `json:"total"`
	// Message says what it waits for, why the last try failed, or how it ended.
	Message string `json:"message"`
}

// GiveBackConsumer names the object that had, or has, the claim.
type GiveBackConsumer struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// newGiveBack converts a host's status.giveBack; nil without one.
func newGiveBack(h *v1alpha1.MeshiHost) *HostGiveBack {
	st := h.Status.GiveBack
	if st == nil {
		return nil
	}
	return &HostGiveBack{
		Consumer: GiveBackConsumer{Namespace: st.Consumer.Namespace, Name: st.Consumer.Name}, State: string(st.State), StoppedAt: timePtr(st.StoppedAt),
		Tries: st.Tries, NextAt: timePtr(st.NextAt), Done: st.Done, Total: st.Total, Message: st.Message,
	}
}

// askedActions are the actions that somebody may ask for: all but those that meshi
// asks for by itself.
func askedActions() []string {
	return slices.DeleteFunc(slices.Clone(v1alpha1.Actions), func(action string) bool {
		info, _ := lookupAction(action)
		return info.Own
	})
}

// checkOwnAction refuses an action that nobody but meshi asks for.
func checkOwnAction(action string) error {
	if info, _ := lookupAction(action); info.Own {
		return errInvalid("action: nobody asks for %s but meshi itself, once spec.giveBack of a claimed host orders it (docs/hosts.md)", action)
	}
	return nil
}

// checkGivingBack refuses what a host does not take from the order to give it back on:
// what would start the cluster's system again, what never runs on a claimed host, and
// everything while the give-back runs. It says how far that is.
func checkGivingBack(h *v1alpha1.MeshiHost, action string) error {
	if !v1alpha1.GivingBack(h) {
		return nil
	}
	info, _ := lookupAction(action)
	runs := v1alpha1.StepsActive(h) && h.Status.LastOperation.Action == v1alpha1.ActionGiveBack
	if req := operationRequest(h); req != nil && req.Action == v1alpha1.ActionGiveBack {
		runs = true
	}
	switch why := v1alpha1.GiveBackRefusal(h, action); {
	case why != "":
		return errConflict("%s", why)
	case info.Unclaimed || info.HostOnly:
		return errConflict("%s is claimed by %s; %s never runs on a claimed host%s", hostRef(h.Namespace, h.Name), claimedBy(h), action, givingBack(h))
	case runs:
		return errConflict("%s is being given back, and takes no other operation while meshi works on it: %s", v1alpha1.Title(h), v1alpha1.GiveBackSays(h))
	}
	return nil
}

// givingBack ends the refusal of something on a claimed host: how far its give-back
// is; "" where nobody ordered that.
func givingBack(h *v1alpha1.MeshiHost) string {
	if !v1alpha1.GivingBack(h) {
		return ""
	}
	return "; it is being given back: " + v1alpha1.GiveBackSays(h)
}
