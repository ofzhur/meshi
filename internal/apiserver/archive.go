// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// The longest reason an archive takes, and the longest name of who
// archived it, in characters (spec.archive in the CRD).
const (
	maxArchiveReason = 1024
	maxArchivedBy    = 256
)

// archiveRequest is the body of POST .../archive; the body itself may be
// left out.
type archiveRequest struct {
	Reason string `json:"reason"`
}

// handleArchiveHost archives a host: spec.archive with who, when and why
// and the effective price and date, and without the account's owner
// reference, in one write, so that deleting the account meanwhile
// cannot take the host with it. The same write removes the host's own
// login: the server is given up, and nothing must log in to it any more.
// The host controller deletes the login's Secret.
func (s *Server) handleArchiveHost(w http.ResponseWriter, r *http.Request) error {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	var in archiveRequest
	if err := decodeOptionalBody(w, r, &in); err != nil {
		return err
	}
	if n := utf8.RuneCountInString(in.Reason); n > maxArchiveReason {
		return errInvalid("reason: must be at most %d characters, not %d", maxArchiveReason, n)
	}
	setAuditReason(w, in.Reason)
	h, err := s.getHost(r.Context(), ns, name)
	if err != nil {
		return err
	}
	by := clip(principalOf(r), maxArchivedBy)
	ctx, cancel := writeContext(r)
	defer cancel()
	err = s.patchHostLocked(ctx, ns, name, h, "spec.archive", func(h *v1alpha1.MeshiHost) ([]map[string]any, error) {
		switch {
		case h.Spec.Archive != nil:
			return nil, errConflict("%s is archived already", hostRef(ns, name))
		case h.Spec.ConsumerRef != nil:
			return nil, errConflict("%s is claimed by %s; a claimed host cannot be archived%s", hostRef(ns, name), claimedBy(h), givingBack(h))
		case v1alpha1.IsHeld(h):
			return nil, errConflict("%s", v1alpha1.HeldRefusal(h, s.now()))
		}
		if v, ok := h.Annotations[v1alpha1.AnnotationOperation]; ok && !v1alpha1.OwnMoveAsked(h) {
			return nil, errConflict("%s has %s that is not done yet; wait for it", hostRef(ns, name), requestName(v))
		}
		if v1alpha1.StepsActive(h) {
			return nil, cleaningUp(h)
		}
		ops := []map[string]any{{"op": "add", "path": "/spec/archive", "value": v1alpha1.NewArchive(h, in.Reason, by, s.now().UTC().Truncate(time.Second))}}
		if kept := slices.DeleteFunc(slices.Clone(h.OwnerReferences), v1alpha1.IsAccountOwner); len(kept) != len(h.OwnerReferences) {
			if len(kept) == 0 {
				ops = append(ops, map[string]any{"op": "remove", "path": "/metadata/ownerReferences"})
			} else {
				ops = append(ops, map[string]any{"op": "replace", "path": "/metadata/ownerReferences", "value": kept})
			}
		}
		if h.Spec.Login != nil {
			ops = append(ops, map[string]any{"op": "remove", "path": "/spec/login"})
		}
		return ops, nil
	})
	if err != nil {
		return err
	}
	s.opts.Log.Info("host archived", "host", ns+"/"+name, "by", by, "reason", in.Reason)
	return s.answerHost(ctx, w, h)
}

// handleRestoreHost restores an archived host: spec.archive goes, and
// the account becomes the host's owner again in the same write. A host
// whose account is gone stays archived: nothing would sync it, so it
// would count as a live server the listing last had, for good. The
// account is read past the cache: an owner reference to an account just
// deleted would have the garbage collector delete the host.
func (s *Server) handleRestoreHost(w http.ResponseWriter, r *http.Request) error {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	h, err := s.getHost(r.Context(), ns, name)
	if err != nil {
		return err
	}
	ctx, cancel := writeContext(r)
	defer cancel()
	err = s.patchHostLocked(ctx, ns, name, h, "spec.archive", func(h *v1alpha1.MeshiHost) ([]map[string]any, error) {
		if h.Spec.Archive == nil {
			return nil, errConflict("%s is not archived", hostRef(ns, name))
		}
		account := h.Spec.AccountRef.Name
		var acct v1alpha1.MeshiAccount
		switch err := s.reader.Get(ctx, types.NamespacedName{Namespace: ns, Name: account}, &acct); {
		case apierrors.IsNotFound(err):
			return nil, errConflict("%s: its account %s is gone; add the account again before restoring the host, or delete the host", hostRef(ns, name), account)
		case err != nil:
			return nil, fmt.Errorf("reading %s: %w", accountRef(ns, account), err)
		case !acct.DeletionTimestamp.IsZero():
			return nil, errConflict("%s: its account %s is being deleted; add the account again before restoring the host, or delete the host", hostRef(ns, name), account)
		}
		ops := []map[string]any{{"op": "remove", "path": "/spec/archive"}}
		if metav1.GetControllerOf(h) != nil || acct.UID == "" {
			return ops, nil
		}
		ref := *metav1.NewControllerRef(&acct, v1alpha1.GroupVersion.WithKind("MeshiAccount"))
		if len(h.OwnerReferences) == 0 {
			return append(ops, map[string]any{"op": "add", "path": "/metadata/ownerReferences", "value": []metav1.OwnerReference{ref}}), nil
		}
		return append(ops, map[string]any{"op": "add", "path": "/metadata/ownerReferences/-", "value": ref}), nil
	})
	if err != nil {
		return err
	}
	s.opts.Log.Info("host restored from the archive", "host", ns+"/"+name, "by", principalOf(r))
	return s.answerHost(ctx, w, h)
}

// patchHostLocked writes a JSON patch that ops makes of the host, locked
// to the resourceVersion it was made from (a test operation): when the
// host changed meanwhile, it is read again and ops asked again. h is the
// API server's answer afterwards. Fields the CRD does not know are
// refused (an older CRD), not dropped; field is the one the patch writes,
// for that refusal. No changes, no write.
func (s *Server) patchHostLocked(ctx context.Context, ns, name string, h *v1alpha1.MeshiHost, field string, ops func(*v1alpha1.MeshiHost) ([]map[string]any, error)) error {
	attempt := 0
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		if attempt > 0 {
			fresh, err := s.freshHost(ctx, ns, name)
			if err != nil {
				return err
			}
			*h = *fresh
		}
		attempt++
		changes, err := ops(h)
		if err != nil || len(changes) == 0 {
			return err
		}
		patch := append([]map[string]any{{"op": "test", "path": "/metadata/resourceVersion", "value": h.ResourceVersion}}, changes...)
		data, err := json.Marshal(patch)
		if err != nil {
			return fmt.Errorf("encoding the patch of %s: %w", hostRef(ns, name), err)
		}
		// Into a new object: decoding the answer into h would keep what
		// the answer leaves out (a removed spec.archive).
		out := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
		err = s.opts.Client.Patch(ctx, out, client.RawPatch(types.JSONPatchType, data),
			client.FieldOwner(fieldManager), client.FieldValidation(metav1.FieldValidationStrict))
		switch {
		case err == nil:
			*h = *out
		case staleVersion(err) || apierrors.IsInvalid(err):
			// The test failed, or the patch did not apply: the API server
			// answers both with a bare 422 that leaves the reason out. A
			// host that changed since it was read is a conflict, to try
			// again; one that did not, a refusal.
			fresh, ferr := s.freshHost(ctx, ns, name)
			switch {
			case ferr != nil:
				return ferr
			case fresh.ResourceVersion != h.ResourceVersion:
				return apierrors.NewConflict(schema.GroupResource{Group: v1alpha1.GroupVersion.Group, Resource: "meshihosts"}, name, err)
			}
		case apierrors.IsNotFound(err):
			// The host is gone, or it is there and the account that the
			// patch gives it as its owner is gone: ops then says so.
			fresh, ferr := s.freshHost(ctx, ns, name)
			if ferr != nil {
				return ferr
			}
			return apierrors.NewConflict(schema.GroupResource{Group: v1alpha1.GroupVersion.Group, Resource: "meshihosts"}, fresh.Name, err)
		}
		return err
	})
	switch {
	case err == nil:
		return nil
	case apierrors.IsNotFound(err):
		return errNotFound("%s not found", hostRef(ns, name))
	case apierrors.IsConflict(err):
		return errConflict("%s keeps changing; try again", hostRef(ns, name))
	case unknownFields(err):
		return newError(http.StatusInternalServerError, CodeInternal,
			"the MeshiHost CRD in the cluster (meshihosts.%s) is older than meshi and does not know %s; upgrade meshi's CRDs (docs/install.md), then try again",
			v1alpha1.GroupVersion.Group, field)
	}
	if _, ok := err.(*apiError); ok {
		return err
	}
	return fmt.Errorf("patching %s: %w", hostRef(ns, name), err)
}

// staleVersion says whether a JSON patch failed its test of the
// resourceVersion, as the fake client tells it (the API server's answer
// does not say why).
func staleVersion(err error) bool {
	return err != nil && strings.Contains(err.Error(), "testing value /metadata/resourceVersion failed")
}

// clip cuts s to at most n characters.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// requestName names an operation request for a message: "a refresh
// request (id 0123456789abcdef)".
func requestName(value string) string {
	if req, err := v1alpha1.ParseOperationRequest(value); err == nil {
		article := "a"
		if strings.ContainsRune("aeiou", rune(req.Action[0])) {
			article = "an"
		}
		return fmt.Sprintf("%s %s request (id %s)", article, req.Action, req.ID)
	}
	return "an operation request"
}

// answerHost answers a host's detail.
func (s *Server) answerHost(ctx context.Context, w http.ResponseWriter, h *v1alpha1.MeshiHost) error {
	d, err := s.hostDetail(ctx, h)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, d)
	return nil
}

// decodeOptionalBody is decodeBody for a body that may be left out
// altogether: an empty one (or only white space) leaves v as it is,
// whatever the Content-Type says; any other is decoded as decodeBody
// does.
func decodeOptionalBody(w http.ResponseWriter, r *http.Request, v any) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return errBadRequest("request body is larger than %d bytes", mbe.Limit)
		}
		return errBadRequest("reading the request body: %v", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return decodeBody(w, r, v)
}
