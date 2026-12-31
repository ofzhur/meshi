// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// This file holds the two actions of a host's hold (spec.hold): hold
// leaves a server alone, release ends that. Both change only the
// MeshiHost, so they read no account and ask neither the server nor the
// provider anything. Only they write spec.hold, and only for a request.

// runHold leaves a host alone: it sets spec.hold, with who, when and why,
// on a copy of the host no cluster claimed and nobody holds. The write is
// locked to that copy, so a claim made meanwhile is seen, and the CRD
// refuses a hold beside a claim.
func (r *HostReconciler) runHold(ctx context.Context, h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest) outcome {
	now, note := r.now(), opReq.Params[v1alpha1.ParamNote]
	hold := v1alpha1.HostHold{
		Reason:      v1alpha1.HoldInUse,
		OperationID: cutBytes(opReq.ID, v1alpha1.MaxHoldOperationID),
		By:          cutBytes(opReq.RequestedBy, v1alpha1.MaxHoldBy),
		At:          ptrTime(now),
		Note:        note,
	}
	// Strict: a CRD older than meshi would drop spec.hold without a word,
	// and the server would look left alone while it is not.
	p := r.patcher()
	p.c = client.WithFieldValidation(p.c, client.FieldValidation(metav1.FieldValidationStrict))
	refused, taken := "", false
	err := changeHold(ctx, p, h, func(h *v1alpha1.MeshiHost) {
		refused, taken = "", !runs(h, opReq.ID)
		switch cur := h.Spec.Hold; {
		case taken:
		case isArchived(h):
			refused = "the host is archived"
		case cur != nil && cur.Reason == hold.Reason && cur.OperationID == hold.OperationID:
			// this operation took it before meshi was stopped
		default:
			if refused = v1alpha1.HoldProblem(h, now); refused == "" {
				h.Spec.Hold = hold.DeepCopy()
			}
		}
	})
	switch {
	case unknownField(err):
		return failed(fmt.Errorf("the MeshiHost CRD in the cluster (meshihosts.%s) is older than meshi and does not know spec.hold; "+
			"upgrade meshi's CRDs (docs/install.md), then try again", v1alpha1.GroupVersion.Group))
	case err != nil:
		return failed(fmt.Errorf("leaving the host alone failed: %w", err))
	case taken:
		return failed(errTaken)
	case refused != "":
		return failed(errors.New(refused))
	case note == "":
		return outcome{message: "left alone: it is in use"}
	}
	return outcome{message: "left alone: " + note}
}

// runRelease ends a host's hold, whoever took it and for whatever reason:
// it removes spec.hold, and before that does what the param disks asks
// of the decision about the disks (decideOnRelease). Nothing on the server
// changes, and the host gets the phase it would have without the hold. A host whose hold is gone
// already (removed with kubectl, or by this operation before meshi was
// stopped) is released. One that a cluster claimed is not, held or not:
// what is on it is the cluster's, and neither the hold nor the decision
// about the disks changes from then on. What the release had written before
// the claim stays: nobody had the host yet.
func (r *HostReconciler) runRelease(ctx context.Context, h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest) outcome {
	d, err := r.decideOnRelease(ctx, h, opReq)
	if err != nil {
		return failed(err)
	}
	held, taken, refused := false, false, ""
	err = changeHold(ctx, r.patcher(), h, func(h *v1alpha1.MeshiHost) {
		if taken, refused = !runs(h, opReq.ID), v1alpha1.ClaimedRefusal(h); !taken && refused == "" {
			held = v1alpha1.IsHeld(h)
			h.Spec.Hold = nil
		}
	})
	switch {
	case err != nil:
		return failed(fmt.Errorf("releasing the host failed: %w", err))
	case taken:
		return failed(errTaken) // another process went through with it, and somebody may hold the host again
	case refused != "":
		return failed(errors.New(refused))
	}
	what := "released"
	if !held {
		what = "not held any more"
	}
	disks := "the disks are kept"
	if opReq.Params[v1alpha1.ParamDisks] == v1alpha1.ReleaseFree {
		disks = "the disks are kept, and may be erased, by others too"
	}
	// the phase as the host will have it, with what the decision says now
	now := r.now()
	note := func(h *v1alpha1.MeshiHost) { noteDisks(h, d, now, nil) }
	after := h.DeepCopy()
	note(after)
	return outcome{message: fmt.Sprintf("%s: %s; %s is %s", what, disks, v1alpha1.Title(h), v1alpha1.ComputePhase(after)), mutate: note}
}

// changeHold applies mutate to the host in a write locked to the copy it
// was made from. A write that failed leaves h as it was: the phase the
// operation ends with is computed from it.
func changeHold(ctx context.Context, p patcher, h *v1alpha1.MeshiHost, mutate func(*v1alpha1.MeshiHost)) error {
	next := h.DeepCopy()
	if err := patchMeta(ctx, p, next, true, mutate); err != nil {
		return err
	}
	next.DeepCopyInto(h)
	return nil
}

// unknownField says whether the API server refused a write with strict
// field validation for a field the CRD does not have.
func unknownField(err error) bool {
	return err != nil && (apierrors.IsBadRequest(err) || apierrors.IsInvalid(err)) && strings.Contains(err.Error(), "unknown field")
}

// heldWaits is why meshi neither acquires nor inspects a held host by
// itself.
func heldWaits(h *v1alpha1.MeshiHost) string {
	switch h.Spec.Hold.Reason {
	case v1alpha1.HoldInUse:
		return "the server is left alone, as it is in use: it waits until it is released"
	case v1alpha1.HoldInstall:
		return "held after an install: it waits until it is released"
	}
	return "the host is held: it waits until it is released"
}
