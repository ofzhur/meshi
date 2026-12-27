// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
)

// This file holds what the host controller keeps of the looks at the
// servers' disks (docs/design.md, "What is on the disks"): the survey of
// the last look that went through in the MeshiHostDisks of the host's
// name, and a summary of it in the host's status. The survey is written
// first: a meshi that stops in between leaves an older summary, which the
// next look puts right. What the server said is in these two alone, never
// in a log, an event, a condition, a message or a checkpoint.

// notKept is the reason of a look that went through and whose survey
// could not be written.
const notKept = "meshi could not store what the look found"

// maxDisksOperationID is the longest operation ID a survey keeps, in bytes
// (the CRD's limit is in characters).
const maxDisksOperationID = 256

// keepLook writes what a look found to the host's MeshiHostDisks, with
// the look compared with the decision about the disks, and returns what
// the host's status is to say of them. A look that failed leaves the
// survey of the last one that went through, unless uuid, the machine's as
// the same login read it ("" when it could not), says that this is
// another machine now. It writes with p (disksPatcher). nil, which is nothing
// new to say, without a look, for a host that is gone, where another process
// has the operation, and when ctx is over.
func (r *HostReconciler) keepLook(ctx context.Context, p patcher, h *v1alpha1.MeshiHost, operationID string, look *inspect.Look, uuid string) *diskNews {
	if look == nil || ctx.Err() != nil {
		return nil
	}
	log := logf.FromContext(ctx).WithValues("operation", operationID)
	reason := look.Reason
	if look.Survey != nil {
		at := r.now()
		opID := cutBytes(operationID, maxDisksOperationID)
		kept, err := hostdisks.Encode(look.Survey, at, opID)
		var news *diskNews
		if err == nil {
			news, err = r.writeSurvey(ctx, p, h, kept, look.Survey, opID)
		}
		switch {
		case err == nil:
			news.summary = hostdisks.Summary(look.Survey, at)
			log.Info("looked at the disks", "word", news.summary.Word)
			return news
		case apierrors.IsNotFound(err) || errors.Is(err, errTaken) || ctx.Err() != nil:
			return nil
		}
		log.Error(quiet(err), "storing what is on the disks failed")
		reason = notKept
	} else {
		log.Info("the look at the disks failed", "reason", reason)
	}
	err := r.dropOtherMachine(ctx, p, h, uuid)
	if errors.Is(err, errTaken) {
		return nil
	}
	if err != nil && ctx.Err() == nil {
		log.Error(quiet(err), "dropping what was on the disks of another machine failed")
	}
	return r.disksStatus(ctx, h, reason)
}

// disksStatus is what the host's status is to say of the disks by the
// survey that is stored: its summary, and beside it why the last look
// failed. nil when it cannot be read now.
func (r *HostReconciler) disksStatus(ctx context.Context, h *v1alpha1.MeshiHost, reason string) *diskNews {
	out := &v1alpha1.HostDisks{Word: v1alpha1.DisksNotLooked}
	d, err := r.hostDisks(ctx, h)
	if err != nil {
		if ctx.Err() == nil {
			logf.FromContext(ctx).Error(err, "reading what is on the disks failed")
		}
		return nil
	}
	if d != nil {
		if s, ok := hostdisks.Decode(d.Status.Survey); ok {
			out = hostdisks.Summary(s, d.Status.Survey.At.Time)
		}
	}
	out.Reason = hostdisks.Cut(reason)
	return &diskNews{summary: out, disks: d}
}

// hostDisks is the MeshiHostDisks that belongs to h, read past the cache;
// nil when there is none.
func (r *HostReconciler) hostDisks(ctx context.Context, h *v1alpha1.MeshiHost) (*v1alpha1.MeshiHostDisks, error) {
	var d v1alpha1.MeshiHostDisks
	key := client.ObjectKeyFromObject(h)
	if err := r.APIReader.Get(ctx, key, &d); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading meshihostdisks %s: %w", key, err)
	}
	if !metav1.IsControlledBy(&d, h) {
		return nil, nil
	}
	return &d, nil
}

// writeSurvey writes a survey to the host's MeshiHostDisks, which it
// makes when there is none, and in the same write the look compared with
// the decision about the disks (checkLook).
func (r *HostReconciler) writeSurvey(ctx context.Context, p patcher, h *v1alpha1.MeshiHost, kept *v1alpha1.DiskSurvey, survey *umpdisks.Survey, operationID string) (*diskNews, error) {
	d, err := r.ensureDisks(ctx, h)
	if err != nil {
		return nil, err
	}
	news := &diskNews{}
	err = patchStatus(ctx, p, d, func(d *v1alpha1.MeshiHostDisks) {
		before, _ := hostdisks.Decode(d.Status.Survey)
		d.Status.Survey = kept.DeepCopy()
		d.Status.LastCheck, news.changed = checkLook(h, d, before, survey, kept, operationID)
	})
	if err != nil {
		return nil, err
	}
	news.disks = d
	return news, nil
}

// ensureTries is how often ensureDisks looks again when somebody else
// made or deleted the object meanwhile.
const ensureTries = 5

// ensureDisks is the host's MeshiHostDisks as the API server has it, made
// when there is none. One that belongs to a host of the same name that is
// gone is deleted: it tells of another server.
func (r *HostReconciler) ensureDisks(ctx context.Context, h *v1alpha1.MeshiHost) (*v1alpha1.MeshiHostDisks, error) {
	key := client.ObjectKeyFromObject(h)
	for range ensureTries {
		d := &v1alpha1.MeshiHostDisks{}
		err := r.APIReader.Get(ctx, key, d)
		switch {
		case apierrors.IsNotFound(err):
			d = &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: h.Namespace, Name: h.Name}}
			if err := controllerutil.SetControllerReference(h, d, r.Scheme); err != nil {
				return nil, fmt.Errorf("making meshihostdisks %s the host's: %w", key, err)
			}
			err = r.Create(ctx, d)
			if err == nil {
				return d, nil
			}
			if !apierrors.IsAlreadyExists(err) {
				return nil, fmt.Errorf("creating meshihostdisks %s: %w", key, err)
			}
		case err != nil:
			return nil, fmt.Errorf("reading meshihostdisks %s: %w", key, err)
		case metav1.IsControlledBy(d, h):
			return d, nil
		case ofHost(d):
			if err := r.deleteDisks(ctx, d); err != nil {
				return nil, err
			}
		case metav1.GetControllerOf(d) != nil:
			return nil, fmt.Errorf("meshihostdisks %s belongs to a %s", key, metav1.GetControllerOf(d).Kind)
		default:
			// somebody else made it, or took the reference away
			var ownErr error
			err := patchMeta(ctx, r.patcher(), d, true, func(d *v1alpha1.MeshiHostDisks) {
				ownErr = controllerutil.SetControllerReference(h, d, r.Scheme)
			})
			if err := errors.Join(ownErr, err); err != nil {
				return nil, fmt.Errorf("making meshihostdisks %s the host's: %w", key, err)
			}
			return d, nil
		}
	}
	return nil, fmt.Errorf("meshihostdisks %s keeps changing", key)
}

// ofHost says whether the object belongs to a MeshiHost.
func ofHost(d *v1alpha1.MeshiHostDisks) bool {
	owner := metav1.GetControllerOf(d)
	return owner != nil && owner.Kind == "MeshiHost" && strings.HasPrefix(owner.APIVersion, v1alpha1.GroupVersion.Group+"/")
}

// deleteDisks deletes the very object that was read.
func (r *HostReconciler) deleteDisks(ctx context.Context, d *v1alpha1.MeshiHostDisks) error {
	err := r.Delete(ctx, d, client.Preconditions{UID: &d.UID})
	if err == nil || apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		return nil
	}
	return fmt.Errorf("deleting meshihostdisks %s: %w", client.ObjectKeyFromObject(d), err)
}

// dropOtherMachine takes the stored survey away when it is of another
// machine than uuid says: what was on the disks of one that was replaced
// tells nothing of the one that stands there now.
func (r *HostReconciler) dropOtherMachine(ctx context.Context, p patcher, h *v1alpha1.MeshiHost, uuid string) error {
	if uuid == "" {
		return nil
	}
	d, err := r.hostDisks(ctx, h)
	if err != nil || d == nil || !otherMachine(d, uuid) {
		return err
	}
	err = patchStatus(ctx, p, d, func(d *v1alpha1.MeshiHostDisks) {
		if otherMachine(d, uuid) {
			d.Status.Survey = nil
		}
	})
	return client.IgnoreNotFound(err)
}

// otherMachine says whether the stored survey names another machine than
// uuid; not when it names none.
func otherMachine(d *v1alpha1.MeshiHostDisks, uuid string) bool {
	s, ok := hostdisks.Decode(d.Status.Survey)
	return ok && s.Machine.UUID != "" && !strings.EqualFold(s.Machine.UUID, uuid)
}

// forgetDisks deletes the MeshiHostDisks of a host that is gone: a store
// without a garbage collector leaves it, and one that was made while the
// host was deleted has no owner to go with. The host is looked for past
// the cache, which may not have it yet.
func (r *HostReconciler) forgetDisks(ctx context.Context, key types.NamespacedName) error {
	var d v1alpha1.MeshiHostDisks
	if err := r.APIReader.Get(ctx, key, &d); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("reading meshihostdisks %s: %w", key, err)
	}
	var h v1alpha1.MeshiHost
	err := r.APIReader.Get(ctx, key, &h)
	switch {
	case err == nil && (metav1.IsControlledBy(&d, &h) || !ofHost(&d)):
		return nil
	case err != nil && !apierrors.IsNotFound(err):
		return fmt.Errorf("reading meshihost %s: %w", key, err)
	}
	if err := r.deleteDisks(ctx, &d); err != nil {
		return err
	}
	logf.FromContext(ctx).Info("deleted what was on the disks of a host that is gone")
	return nil
}

// quiet is an error of a write that holds what a server said, for the
// log: an API server that refuses an object may quote it.
func quiet(err error) error {
	if reason := apierrors.ReasonForError(err); reason == metav1.StatusReasonInvalid || reason == metav1.StatusReasonBadRequest {
		return fmt.Errorf("the API server refused the object (%s)", reason)
	}
	return err
}

// lookInRescue looks at the disks from the rescue system that the operation
// logged in to, and keeps what it found, as keepLook does.
func (r *HostReconciler) lookInRescue(ctx context.Context, p patcher, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, operationID string, session inspect.Session, uuid string, folders bool) *diskNews {
	return r.keepLook(ctx, p, h, operationID, r.surveyInRescue(ctx, h, acct, session, folders), uuid)
}

// surveyInRescue is the look at the disks from a rescue system; folders
// measures the folders two levels deep as well. A server may hold
// the account's password and the one of its own login, whichever of them
// meshi uses: an answer that holds either is not kept, and without knowing both
// there is no look. What is left of the step's time is the look's, but for
// storeAllowance.
func (r *HostReconciler) surveyInRescue(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, session inspect.Session, folders bool) *inspect.Look {
	passwords, err := r.logins().Passwords(ctx, h, acct)
	if err != nil {
		logf.FromContext(ctx).Error(err, "no look at the disks: a password of the server cannot be read")
		return &inspect.Look{Reason: "the password could not be read, so meshi could not tell whether the answer holds it"}
	}
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-storeAllowance))
		defer cancel()
	}
	return inspect.LookAtDisks(ctx, session, umpdisks.Options{Rescue: true, Folders: folders}, passwords...)
}
