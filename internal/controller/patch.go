// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inprocess"
)

// conflictBackoff is how often a patch is tried again after a conflict.
var conflictBackoff = wait.Backoff{Steps: 8, Duration: 10 * time.Millisecond, Factor: 2, Jitter: 0.1}

// patcher writes objects: to the API server through c, reading fresh
// copies through reader after a conflict.
type patcher struct {
	c      client.Client
	reader client.Reader
	// before, when set, runs before each try: it reads what mutate decides
	// from besides the object. Its error ends the write, with nothing sent.
	before func(ctx context.Context) error
}

// patchStatus applies mutate to obj and merge-patches the difference of
// its status, locked to the resourceVersion obj had: when another writer
// came first, obj is read again, mutate applied again, and the patch
// tried again. Nothing is sent when mutate changed nothing. obj is the
// API server's answer afterwards.
func patchStatus[T client.Object](ctx context.Context, p patcher, obj T, mutate func(T)) error {
	return patchWith(ctx, p, obj, mutate, true, true)
}

// patchMeta is patchStatus for the object's metadata and spec; lock
// false sends the difference without a resourceVersion (a merge of
// labels and annotations needs none).
func patchMeta[T client.Object](ctx context.Context, p patcher, obj T, lock bool, mutate func(T)) error {
	return patchWith(ctx, p, obj, mutate, false, lock)
}

func patchWith[T client.Object](ctx context.Context, p patcher, obj T, mutate func(T), status, lock bool) error {
	key := client.ObjectKeyFromObject(obj)
	err := retry.RetryOnConflict(conflictBackoff, func() error {
		if p.before != nil {
			if err := p.before(ctx); err != nil {
				return err
			}
		}
		base := obj.DeepCopyObject().(T)
		mutate(obj)
		data, err := client.MergeFrom(base).Data(obj)
		if err != nil {
			return err
		}
		if string(data) == "{}" {
			return nil
		}
		var patch client.Patch = client.MergeFrom(base)
		if lock {
			patch = client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
		}
		if status {
			err = p.c.Status().Patch(ctx, obj, patch)
		} else {
			err = p.c.Patch(ctx, obj, patch)
		}
		if apierrors.IsConflict(err) {
			// Read into an empty object: decoding into obj would keep what
			// the fresh copy leaves out (an empty list), and mutate would
			// then add to the first try's work (a history entry twice).
			// obj takes the fresh copy only when it was read: a host
			// deleted meanwhile leaves the caller's copy as it was.
			fresh := reflect.New(reflect.TypeOf(obj).Elem()).Interface().(T)
			if rerr := p.reader.Get(ctx, key, fresh); rerr != nil {
				return rerr
			}
			reflect.ValueOf(obj).Elem().Set(reflect.ValueOf(fresh).Elem())
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("patching %s %s: %w", kindOf(obj), key, err)
	}
	return nil
}

func kindOf(obj client.Object) string {
	switch obj.(type) {
	case *v1alpha1.MeshiHost:
		return "meshihost"
	case *v1alpha1.MeshiAccount:
		return "meshiaccount"
	case *v1alpha1.MeshiOSProfile:
		return "meshiosprofile"
	case *v1alpha1.MeshiHostDisks:
		return "meshihostdisks"
	}
	return fmt.Sprintf("%T", obj)
}

// removeOperation removes a host's operation annotation if it still has
// the value that was run: a JSON patch that tests the value first, so a
// newer request that replaced it is kept.
func removeOperation(ctx context.Context, c client.Client, h *v1alpha1.MeshiHost, value string) error {
	path := "/metadata/annotations/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(v1alpha1.AnnotationOperation)
	ops := []map[string]any{
		{"op": "test", "path": path, "value": value},
		{"op": "remove", "path": path},
	}
	data, err := json.Marshal(ops)
	if err != nil {
		return err
	}
	err = c.Patch(ctx, h, client.RawPatch(types.JSONPatchType, data))
	switch {
	case err == nil, apierrors.IsNotFound(err):
		return nil
	case apierrors.IsInvalid(err), apierrors.IsConflict(err), apierrors.IsBadRequest(err):
		// the annotation is gone or holds another request: that one's
		// change brings its own reconcile
		return nil
	}
	return fmt.Errorf("removing the operation annotation of meshihost %s: %w", client.ObjectKeyFromObject(h), err)
}

// requestOperation puts an operation request on a host that has none
// pending nor an operation of several steps under way (a cleanup after a
// cancel has no request); false when it had one (which stays), or is
// archived (a person may archive it after the caller read it: meshi asks
// for no operation on an archived host).
func requestOperation(ctx context.Context, p patcher, h *v1alpha1.MeshiHost, req v1alpha1.OperationRequest) (bool, error) {
	return requestWhile(ctx, p, h, req, func(h *v1alpha1.MeshiHost) bool { return !v1alpha1.OperationActive(h) && !isArchived(h) })
}

// requestWhile puts an operation request on a host while due holds on the
// copy the request is written to; false when it did not. due says no of a
// host that has a request already. A write without an answer may be there all the
// same, so the host is read after it: true with an error says that nobody knows
// whether the request was ever there. Asking again could then be against somebody
// who has withdrawn it.
func requestWhile(ctx context.Context, p patcher, h *v1alpha1.MeshiHost, req v1alpha1.OperationRequest, due func(*v1alpha1.MeshiHost) bool) (bool, error) {
	added := false
	err := patchMeta(ctx, p, h, true, func(h *v1alpha1.MeshiHost) {
		if added = isAsked(h, req.ID) || due(h); !added {
			return
		}
		if h.Annotations == nil {
			h.Annotations = map[string]string{}
		}
		h.Annotations[v1alpha1.AnnotationOperation] = req.String()
	})
	if err == nil || !added || !inprocess.MayBeStored(err) {
		return added && err == nil, err
	}
	var now v1alpha1.MeshiHost
	switch rerr := p.reader.Get(ctx, client.ObjectKeyFromObject(h), &now); {
	case rerr != nil:
		return true, errors.Join(err, rerr)
	case isAsked(&now, req.ID):
		now.DeepCopyInto(h)
		return true, nil
	}
	return now.ResourceVersion != h.ResourceVersion, err
}

// isAsked says whether a host has the request id.
func isAsked(h *v1alpha1.MeshiHost, id string) bool {
	return requestID(h.Annotations[v1alpha1.AnnotationOperation]) == id
}
