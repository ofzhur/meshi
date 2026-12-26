// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/controllers"
	"github.com/ofzhur/meshi/internal/secrets"
)

// This file is about a first administrator whom meshi has not finished.
//
// The user, its status, its credentials and the one-time password are four
// writes. A meshi that is killed between them leaves a user whose password
// nobody knows. It counts as one that is there, so no other would be made, and
// nobody could ever sign in. So the user has an annotation from the first write
// on, which goes with the last one, and the next start makes such a user anew.

const (
	// bootstrapWriteTime bounds the writes of a new first administrator. They
	// go on when meshi is told to stop: a half-made user helps nobody.
	bootstrapWriteTime = 20 * time.Second
	// unfinishedWait is how long a replica leaves the one alone that has begun
	// to make the user. It is longer than that one goes on writing.
	unfinishedWait = 30 * time.Second
)

// unfinished says whether meshi has begun to make the first administrator u,
// and has not said yet that somebody can sign in as them.
func unfinished(u *authv1alpha1.MeshiUser) bool {
	_, ok := u.Annotations[authv1alpha1.AnnotationUnfinished]
	return ok && (u.Status.Password == nil || u.Status.Password.MustChange)
}

// settleUnfinished looks at the first administrator u, as read past the cache,
// who may be unfinished. It returns u when everything is there. Otherwise it
// returns nil, and takes u away once nobody can be at it any more: a later
// sync makes the user anew.
func (s *Service) settleUnfinished(ctx context.Context, u *authv1alpha1.MeshiUser) (*authv1alpha1.MeshiUser, error) {
	if _, ok := u.Annotations[authv1alpha1.AnnotationUnfinished]; !ok {
		return u, nil
	}
	if !u.DeletionTimestamp.IsZero() { // the controller of the credentials ends it
		return nil, nil
	}
	whole := !unfinished(u)
	if !whole {
		_, data, err := s.store.Get(ctx, s.bootstrapRef(), "")
		if err != nil && !errors.Is(err, secrets.ErrNotFound) && !errors.Is(err, secrets.ErrDeleted) {
			return nil, fmt.Errorf("local: reading the bootstrap secret: %w", err)
		}
		whole = err == nil && passwordOf(u, data)
	}
	if whole {
		return s.markFinished(ctx, u)
	}
	if !s.alone && s.boot.seenFor(u.UID, s.now()) < unfinishedWait {
		return nil, nil
	}
	s.log.Info("the first administrator was left half made, as when meshi is ended in that moment, and nobody can sign in as them: meshi makes them again", "user", u.Name)
	return nil, s.dropUnfinished(ctx, u)
}

// passwordOf says whether the bootstrap secret data has the password that u
// has now.
func passwordOf(u *authv1alpha1.MeshiUser, data map[string][]byte) bool {
	p := u.Status.Password
	return madeByMeshi(u) && p != nil && p.ExpiresAt != nil && string(data[KeyUID]) == string(u.UID) &&
		string(data[KeyExpiresAt]) == p.ExpiresAt.UTC().Format(time.RFC3339)
}

// markFinished takes the annotation away from u.
func (s *Service) markFinished(ctx context.Context, u *authv1alpha1.MeshiUser) (*authv1alpha1.MeshiUser, error) {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{
		"uid": u.UID, "annotations": map[string]any{authv1alpha1.AnnotationUnfinished: nil},
	}})
	if err != nil {
		return nil, err
	}
	n := u.DeepCopy()
	if err := s.client.Patch(ctx, n, client.RawPatch(types.MergePatchType, patch), administratorOwner); err != nil {
		return nil, fmt.Errorf("local: finishing the first administrator %s: %w", u.Name, err)
	}
	return n, nil
}

// dropUnfinished deletes u as it was read: when somebody has written it since,
// a later sync looks again.
func (s *Service) dropUnfinished(ctx context.Context, u *authv1alpha1.MeshiUser) error {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{
		"resourceVersion": u.ResourceVersion, "annotations": map[string]string{controllers.AnnotationDeletedBy: CreatedByMeshi},
	}})
	if err != nil {
		return err
	}
	n := u.DeepCopy()
	err = s.client.Patch(ctx, n, client.RawPatch(types.MergePatchType, patch), administratorOwner)
	if err == nil {
		err = s.client.Delete(ctx, n, client.Preconditions{UID: &n.UID, ResourceVersion: &n.ResourceVersion})
	}
	if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		return nil
	}
	return err
}

// seenFor is how long this replica has known the unfinished user of uid.
func (b *bootstrapState) seenFor(uid types.UID, now time.Time) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.unfinished != uid {
		b.unfinished, b.unfinishedSince = uid, now
	}
	return now.Sub(b.unfinishedSince)
}
