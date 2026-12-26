// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/controllers"
)

// This file gives the first administrator role bindings of their own.
//
// Rights that hang on local.bootstrap.username go when the file changes, and
// come back with it. MeshiRoleBindings stay, and are taken away as those of
// everybody else. meshi makes them once for the user it made, together with
// the user or, for a user of an older meshi, at the first start that finds
// the user under the name in the file. The annotation
// authv1alpha1.AnnotationFirstAdministrator on the user says that this is
// done: from then on the name in the file gives the user nothing, so that a
// role that somebody took away does not come back with a start or an update.

// administratorBindings are the role bindings of the first administrator.
var administratorBindings = []struct {
	name string
	role authz.Role
}{
	{"first-administrator-user-admin", authz.RoleUserAdmin},
	{"first-administrator-admin", authz.RoleAdmin},
}

const administratorDescription = "Made by meshi for its first administrator."

// hasOwnBindings says whether meshi made role bindings for the first
// administrator u, whatever became of them since.
func hasOwnBindings(u *authv1alpha1.MeshiUser) bool {
	_, ok := u.Annotations[authv1alpha1.AnnotationFirstAdministrator]
	return ok
}

// administratorOwner is the owner of the writes of this file: they are
// meshi's own, not changes made around it.
var administratorOwner = client.FieldOwner(controllers.FieldManager)

// giveBindings makes the role bindings of the first administrator u, as read
// past the cache, and marks u. Several replicas may do so at once: what one
// made, the others take as made, and the one that marks u first decides which
// they are.
func (s *Service) giveBindings(ctx context.Context, u *authv1alpha1.MeshiUser) (err error) {
	var made []*authv1alpha1.MeshiRoleBinding
	defer func() {
		if err != nil {
			s.settleBindings(context.WithoutCancel(ctx), u, made)
		}
	}()
	uids := make([]string, 0, len(administratorBindings))
	for _, b := range administratorBindings {
		rb, created, err := s.giveBinding(ctx, u, b.name, b.role)
		if err != nil {
			return fmt.Errorf("local: making the role bindings of the first administrator %s: %w", u.Name, err)
		}
		if created {
			made = append(made, rb)
			s.record(ctx, audit.Event{
				Event: audit.BindingCreated, Outcome: audit.Success, Actor: audit.SystemActor("bootstrap"),
				Target:  s.bindingTarget(rb.Name),
				Reason:  "the first administrator's role",
				Details: map[string]string{"after": specJSON(rb.Spec)},
			})
		}
		uids = append(uids, string(rb.UID))
	}
	cur := u
	for attempt := 1; ; attempt++ {
		n := cur.DeepCopy()
		if n.Annotations == nil {
			n.Annotations = map[string]string{}
		}
		n.Annotations[authv1alpha1.AnnotationFirstAdministrator] = strings.Join(uids, ",")
		err := s.client.Patch(ctx, n, client.MergeFromWithOptions(cur, client.MergeFromWithOptimisticLock{}), administratorOwner)
		if err == nil {
			break
		}
		if apierrors.IsNotFound(err) {
			return errUserChanged
		}
		if !apierrors.IsConflict(err) || attempt == maxWriteAttempts {
			return fmt.Errorf("local: marking the first administrator %s: %w", u.Name, err)
		}
		fresh, err := s.liveUser(ctx, u.Name)
		switch {
		case err != nil:
			return fmt.Errorf("local: reading user %s: %w", u.Name, err)
		case fresh == nil || fresh.UID != u.UID || !fresh.DeletionTimestamp.IsZero():
			return errUserChanged
		case hasOwnBindings(fresh):
			return errBindingsGiven
		}
		cur = fresh
	}
	s.log.Info("the first administrator has role bindings of their own; the name in "+s.Settings().bootstrapName()+" gives them nothing any more",
		"user", u.Name)
	return nil
}

// errBindingsGiven: another replica made the bindings first.
var errBindingsGiven = errors.New("local: the first administrator has role bindings already")

// giveBinding makes one role binding for u, or finds the one another replica
// or an earlier try made. A name that something else has gets an ending.
func (s *Service) giveBinding(ctx context.Context, u *authv1alpha1.MeshiUser, name string, role authz.Role) (*authv1alpha1.MeshiRoleBinding, bool, error) {
	sum := sha256.Sum256([]byte(u.UID))
	for _, n := range []string{name, name + "-" + hex.EncodeToString(sum[:4])} {
		if s.bindings.Snapshot().Reserved(n) {
			continue
		}
		rb := &authv1alpha1.MeshiRoleBinding{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: s.ns, Name: n,
				Annotations: map[string]string{authv1alpha1.AnnotationFirstAdministrator: string(u.UID)},
			},
			Spec: authv1alpha1.MeshiRoleBindingSpec{
				Role:        string(role),
				Namespaces:  []string{authz.AllNamespaces},
				Subjects:    []authv1alpha1.Subject{{Kind: authv1alpha1.SubjectUser, Name: u.Name}},
				Description: administratorDescription,
			},
		}
		err := s.client.Create(ctx, rb, administratorOwner)
		if err == nil {
			return rb, true, nil
		}
		if !apierrors.IsAlreadyExists(err) {
			return nil, false, err
		}
		var have authv1alpha1.MeshiRoleBinding
		if err := s.api.Get(ctx, client.ObjectKeyFromObject(rb), &have); err != nil {
			return nil, false, err
		}
		if have.Annotations[authv1alpha1.AnnotationFirstAdministrator] == string(u.UID) && have.DeletionTimestamp.IsZero() {
			return &have, false, nil
		}
	}
	return nil, false, fmt.Errorf("the name %s is taken by another role binding", name)
}

// settleBindings removes the role bindings this replica made for u when they
// are not the ones u is marked with: another replica marked u first, and
// somebody may have taken a role away since; or u is gone. While u has no
// mark they stay for the next try.
func (s *Service) settleBindings(ctx context.Context, u *authv1alpha1.MeshiUser, made []*authv1alpha1.MeshiRoleBinding) {
	if len(made) == 0 {
		return
	}
	fresh, err := s.liveUser(ctx, u.Name)
	if err != nil {
		s.log.Error(err, "the role bindings of the first administrator could not be checked", "user", u.Name)
		return
	}
	var given []string
	if fresh != nil && fresh.UID == u.UID && fresh.DeletionTimestamp.IsZero() {
		if !hasOwnBindings(fresh) {
			return
		}
		given = strings.Split(fresh.Annotations[authv1alpha1.AnnotationFirstAdministrator], ",")
	}
	for _, rb := range made {
		if slices.Contains(given, string(rb.UID)) {
			continue
		}
		if err := s.dropBinding(ctx, rb, "the first administrator had their roles already"); err != nil {
			s.log.Error(err, "a role binding that was made twice for the first administrator could not be deleted; delete it", "binding", rb.Name)
		}
	}
}

// dropBinding deletes rb as it was read, marked as meshi's own deletion, and
// records why. One that is gone is no error, and one that somebody changed
// meanwhile stays.
func (s *Service) dropBinding(ctx context.Context, rb *authv1alpha1.MeshiRoleBinding, reason string) error {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{
		"resourceVersion": rb.ResourceVersion,
		"annotations":     map[string]string{controllers.AnnotationDeletedBy: CreatedByMeshi},
	}})
	if err != nil {
		return err
	}
	cur := rb.DeepCopy()
	err = s.client.Patch(ctx, cur, client.RawPatch(types.MergePatchType, patch), administratorOwner)
	if err == nil {
		err = s.client.Delete(ctx, cur, client.Preconditions{UID: &cur.UID, ResourceVersion: &cur.ResourceVersion})
	}
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return err
	}
	s.record(ctx, audit.Event{
		Event: audit.BindingDeleted, Outcome: audit.Success, Actor: audit.SystemActor("bootstrap"),
		Target:  s.bindingTarget(rb.Name),
		Reason:  reason,
		Details: map[string]string{"before": specJSON(rb.Spec)},
	})
	return nil
}

// bindingsShown says whether this replica's authorizer has every role binding
// of the marked first administrator u that is still there.
func (s *Service) bindingsShown(ctx context.Context, u *authv1alpha1.MeshiUser) (bool, error) {
	given := strings.Split(u.Annotations[authv1alpha1.AnnotationFirstAdministrator], ",")
	var list authv1alpha1.MeshiRoleBindingList
	if err := s.api.List(ctx, &list, client.InNamespace(s.ns)); err != nil {
		return false, fmt.Errorf("local: listing role bindings: %w", err)
	}
	snap := s.bindings.Snapshot()
	for i := range list.Items {
		if rb := &list.Items[i]; slices.Contains(given, string(rb.UID)) && !snap.HasRoleBinding(rb.Name) {
			return false, nil
		}
	}
	return true, nil
}

// dropAdministratorBindings deletes the role bindings meshi made for u, who
// is being deleted, so that a user made later under the same name gets
// nothing from them. The name counts and not the UID, which a restored backup
// changes. One that names somebody else too stays.
func (s *Service) dropAdministratorBindings(ctx context.Context, u *authv1alpha1.MeshiUser) error {
	var list authv1alpha1.MeshiRoleBindingList
	if err := s.api.List(ctx, &list, client.InNamespace(s.ns)); err != nil {
		return fmt.Errorf("local: listing role bindings: %w", err)
	}
	for i := range list.Items {
		rb := &list.Items[i]
		if rb.Annotations[authv1alpha1.AnnotationFirstAdministrator] == "" || !rb.DeletionTimestamp.IsZero() ||
			!slices.Equal(rb.Spec.Subjects, []authv1alpha1.Subject{{Kind: authv1alpha1.SubjectUser, Name: u.Name}}) {
			continue
		}
		if err := s.dropBinding(ctx, rb, "the first administrator was deleted"); err != nil {
			return fmt.Errorf("local: deleting role binding %s of user %s: %w", rb.Name, u.Name, err)
		}
	}
	return nil
}

// leftOver says whether rb is a role binding of a first administrator who is
// gone: it names nobody of users.
func leftOver(rb *authv1alpha1.MeshiRoleBinding, users []authv1alpha1.MeshiUser) bool {
	if rb.Annotations[authv1alpha1.AnnotationFirstAdministrator] == "" {
		return false
	}
	return !slices.ContainsFunc(rb.Spec.Subjects, func(sub authv1alpha1.Subject) bool {
		return sub.Kind != authv1alpha1.SubjectUser ||
			slices.ContainsFunc(users, func(u authv1alpha1.MeshiUser) bool { return u.Name == sub.Name })
	})
}

func (s *Service) bindingTarget(name string) *audit.Target {
	return &audit.Target{Kind: "MeshiRoleBinding", Namespace: s.ns, Name: name}
}

// specJSON is a binding's spec for the audit log.
func specJSON(spec authv1alpha1.MeshiRoleBindingSpec) string {
	b, err := json.Marshal(spec)
	if err != nil {
		return ""
	}
	return audit.Truncate(string(b), controllers.MaxSpecDetail)
}
