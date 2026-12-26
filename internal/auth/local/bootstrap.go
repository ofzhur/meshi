// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/secrets"
)

// BootstrapInterval is how often every replica looks at the bootstrap
// user: its implicit binding, and the expiry of its one-time password.
const BootstrapInterval = time.Minute

// AnnotationBootstrapAttempt is on the bootstrap user from the write that made
// it, with a random value. By that a process knows the user again whose write
// got no answer: one of the same name may be another replica's, or somebody
// else's.
const AnnotationBootstrapAttempt = authv1alpha1.Group + "/bootstrap-attempt"

// bootstrapState is what a replica remembers of the bootstrap user.
type bootstrapState struct {
	mu sync.Mutex
	// name and uid were last given to Bindings.SetBootstrap.
	name string
	uid  types.UID
	set  bool
	// notFresh is the bootstrap name for which the installation was found
	// not fresh: it is not checked again until the name changes.
	notFresh string
	// half is the AnnotationBootstrapAttempt of the bootstrap user that this
	// process began to make, "" once that one is whole. Before that it has no
	// password that anybody was given, and as long as it is there meshi makes
	// no other.
	half string
	// noted are the messages logged once, by key.
	noted map[string]bool
	// checked are the settings with which a Bootstrapper last ended its
	// check, whatever came of it.
	checked atomic.Pointer[Settings]
}

// BootstrapChecked says whether a Bootstrapper has looked at the bootstrap
// user since the last SetConfig: before that, a user that a fresh
// installation gets may not be there yet.
func (s *Service) BootstrapChecked() bool { return s.boot.checked.Load() == s.settings.Load() }

// once says whether the message of key is new, and remembers it.
func (b *bootstrapState) once(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.noted == nil {
		b.noted = map[string]bool{}
	}
	if b.noted[key] {
		return false
	}
	b.noted[key] = true
	return true
}

// attempt is the AnnotationBootstrapAttempt of the next bootstrap user: that of
// the last one while it is not whole, as the write of that one may still be
// under way.
func (b *bootstrapState) attempt() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.half == "" {
		b.half = rand.Text()
	}
	return b.half
}

// whole says that the user that this process began to make is whole.
func (b *bootstrapState) whole() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.half = ""
}

// isHalf says whether u is the user that this process began to make and could
// not delete again. One that somebody gave a password since is not.
func (b *bootstrapState) isHalf(u *authv1alpha1.MeshiUser) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.half == "" || u.Annotations[AnnotationBootstrapAttempt] != b.half || !u.DeletionTimestamp.IsZero() || u.Spec != (authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal}) {
		return false
	}
	return u.Status.CreatedBy == "" && u.Status.Password == nil || u.Status.CreatedBy == CreatedByMeshi && u.Status.CredentialGeneration == 1
}

// isBootstrapUser says whether u is the bootstrap user: the local user of
// local.bootstrap.username that meshi made.
func (s *Service) isBootstrapUser(u *authv1alpha1.MeshiUser, set Settings) bool {
	return set.Bootstrap != "" && u.Name == set.Bootstrap && u.Spec.Type == authv1alpha1.UserLocal &&
		u.Status.CreatedBy == CreatedByMeshi && u.DeletionTimestamp.IsZero()
}

func (s *Service) bootstrapRef() secrets.Ref {
	return secrets.SystemManagedRef(s.backend, secrets.ItemBootstrap)
}

// setBootstrap gives the implicit bootstrap binding to the user of uid,
// or takes it away (uid ""), when that changes.
func (s *Service) setBootstrap(name string, uid types.UID) {
	if s.bindings == nil {
		return
	}
	b := &s.boot
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.set && b.name == name && b.uid == uid {
		return
	}
	b.name, b.uid, b.set = name, uid, true
	s.bindings.SetBootstrap(name, uid)
}

// Bootstrapper returns the runnable of every replica that keeps the
// bootstrap user: SyncBootstrap at start, every interval
// (BootstrapInterval when not positive) and after each configuration
// change.
func (s *Service) Bootstrapper(interval time.Duration) *Bootstrapper {
	if interval <= 0 {
		interval = BootstrapInterval
	}
	return &Bootstrapper{s: s, interval: interval}
}

// Bootstrapper is a manager.Runnable of every replica: each replica
// gives the implicit binding in its own authorizer.
type Bootstrapper struct {
	s        *Service
	interval time.Duration
}

// Start syncs until ctx ends.
func (b *Bootstrapper) Start(ctx context.Context) error {
	t := time.NewTicker(b.interval)
	defer t.Stop()
	for {
		set := b.s.settings.Load()
		if err := b.s.SyncBootstrap(ctx); err != nil && ctx.Err() == nil {
			b.s.log.Error(err, "the bootstrap user could not be checked; meshi tries again in a minute")
		}
		b.s.boot.checked.Store(set)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		case <-b.s.changed:
		}
	}
}

// NeedLeaderElection is false: every replica keeps its authorizer's
// bootstrap binding.
func (b *Bootstrapper) NeedLeaderElection() bool { return false }

// SyncBootstrap keeps the bootstrap user of local.bootstrap.username. On
// a fresh installation (no local user, and no binding but the bootstrap
// one gives access.manage) it makes the user, with a one-time password
// in the bootstrap secret valid for BootstrapLifetime; of two replicas
// at once, the one whose Create succeeds makes it. The user meshi made
// gets the implicit bootstrap binding by its UID while the name is set;
// a user of that name made by someone else gets nothing. An unused
// password expires, and its secret goes.
func (s *Service) SyncBootstrap(ctx context.Context) error {
	set := s.Settings()
	name := set.Bootstrap
	if !set.Enabled || name == "" {
		s.setBootstrap(name, "")
		return nil
	}
	if !validName(name) {
		s.setBootstrap(name, "")
		if s.boot.once("invalid:" + name) {
			s.log.Error(errors.New("not a DNS-1123 label"), "local.bootstrap.username cannot be a user name; meshi makes no bootstrap user", "username", name)
		}
		return nil
	}
	u, err := s.liveUser(ctx, name)
	if err != nil {
		return err
	}
	if u == nil {
		s.setBootstrap(name, "")
		return s.makeBootstrap(ctx, set)
	}
	if s.boot.isHalf(u) {
		s.setBootstrap(name, "")
		s.log.Info("the bootstrap user could not be made whole; it is deleted, and made again at the next check", "user", name)
		s.abandon(ctx, u, CreatedByMeshi)
		return nil
	}
	if !s.isBootstrapUser(u, set) {
		s.setBootstrap(name, "")
		if u.DeletionTimestamp.IsZero() && s.boot.once("other:"+string(u.UID)) {
			s.log.Info("WARNING: a user of the bootstrap name exists that meshi did not make as the bootstrap user; it gets no bootstrap binding",
				"user", name)
		}
		return s.dropBootstrapSecret(ctx)
	}
	s.setBootstrap(name, u.UID)
	if s.bindings != nil && s.bindings.Snapshot().AnyBindingGives(authz.AccessManage, s.now()) && s.boot.once("managers:"+name) {
		s.log.Info("WARNING: local.bootstrap.username is set while another binding gives access.manage; remove it from auth.yaml",
			"username", name)
	}
	return s.expireBootstrap(ctx, u)
}

// makeBootstrap makes the bootstrap user on a fresh installation.
func (s *Service) makeBootstrap(ctx context.Context, set Settings) error {
	name := set.Bootstrap
	s.boot.mu.Lock()
	notFresh := s.boot.notFresh == name
	s.boot.mu.Unlock()
	if notFresh {
		return nil
	}
	fresh, err := s.freshInstallation(ctx, set)
	if err != nil {
		return err
	}
	if !fresh {
		s.boot.mu.Lock()
		s.boot.notFresh = name
		s.boot.mu.Unlock()
		s.log.Info("WARNING: local.bootstrap.username is set, but this is not a fresh installation (a local user exists, or a binding gives access.manage); meshi makes no bootstrap user",
			"username", name)
		return s.dropBootstrapSecret(ctx)
	}
	u := &authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: s.ns, Name: name, Finalizers: []string{authv1alpha1.FinalizerCredentials},
			Annotations: map[string]string{AnnotationBootstrapAttempt: s.boot.attempt()},
		},
		Spec: authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal},
	}
	if err := s.client.Create(ctx, u); err != nil {
		if apierrors.IsAlreadyExists(err) {
			// Another replica made it; the next sync gives the binding.
			return nil
		}
		return fmt.Errorf("local: making the bootstrap user %s: %w", name, err)
	}
	temp := password.Generate(password.TemporaryLength)
	hash, err := s.Hasher().Hash(ctx, temp)
	if err != nil {
		s.abandon(ctx, u, CreatedByMeshi)
		return fmt.Errorf("local: hashing the bootstrap password: %w", err)
	}
	now := s.now()
	done, err := s.writeStatus(ctx, u, func(n *authv1alpha1.MeshiUser) error {
		n.Status.CreatedBy = CreatedByMeshi
		temporaryStatus(n, now, BootstrapLifetime, false)
		return nil
	})
	if err != nil {
		s.abandon(ctx, u, CreatedByMeshi)
		return err
	}
	if _, err := s.store.Create(ctx, s.credentialsRef(done.UID), map[string][]byte{password.Key: []byte(hash)}, s.ownerOf(done)); err != nil {
		s.abandon(ctx, done, CreatedByMeshi)
		return fmt.Errorf("local: writing the credentials of the bootstrap user: %w", err)
	}
	expires := now.Add(BootstrapLifetime).UTC()
	data := map[string][]byte{
		KeyUsername:  []byte(name),
		KeyPassword:  []byte(temp),
		KeyExpiresAt: []byte(expires.Format(time.RFC3339)),
		KeyUID:       []byte(done.UID),
	}
	ref := s.bootstrapRef()
	_, err = s.store.Create(ctx, ref, data, secrets.AuthOwner)
	if errors.Is(err, secrets.ErrExists) {
		var meta secrets.Meta
		if meta, err = s.store.Head(ctx, ref); err == nil {
			_, err = s.store.Update(ctx, ref, data, secrets.AuthOwner, meta.Version)
		}
	}
	if err != nil {
		s.abandon(ctx, done, CreatedByMeshi)
		return fmt.Errorf("local: writing the bootstrap secret: %w", err)
	}
	s.boot.whole()
	s.setBootstrap(name, done.UID)
	where := "item " + secrets.ItemBootstrap
	if s.backend == secrets.Kubernetes {
		where = "Secret " + secrets.KubernetesSecretName(secrets.ItemBootstrap)
	}
	s.log.Info("made the bootstrap user; its one-time password is in "+where, "user", name,
		"expiresAt", expires.Format(time.RFC3339))
	s.record(ctx, audit.Event{
		Event: audit.BootstrapCreated, Outcome: audit.Success, Actor: audit.SystemActor("bootstrap"),
		Target:  s.userTarget(name),
		Details: map[string]string{"expiresAt": expires.Format(time.RFC3339)},
	})
	return nil
}

// freshInstallation says whether no local user exists and no binding
// gives access.manage, reading past the cache.
func (s *Service) freshInstallation(ctx context.Context, set Settings) (bool, error) {
	var users authv1alpha1.MeshiUserList
	if err := s.api.List(ctx, &users, client.InNamespace(s.ns)); err != nil {
		return false, fmt.Errorf("local: listing users: %w", err)
	}
	for i := range users.Items {
		if users.Items[i].Spec.Type == authv1alpha1.UserLocal {
			return false, nil
		}
	}
	var rbs authv1alpha1.MeshiRoleBindingList
	if err := s.api.List(ctx, &rbs, client.InNamespace(s.ns)); err != nil {
		return false, fmt.Errorf("local: listing role bindings: %w", err)
	}
	bindings := slices.Clone(set.bindings)
	for i := range rbs.Items {
		bindings = append(bindings, authz.BindingFromObject(&rbs.Items[i]))
	}
	return !authz.NewSnapshot(bindings, set.providers).AnyBindingGives(authz.AccessManage, s.now()), nil
}

// expireBootstrap removes the bootstrap secret when its password no
// longer works: chosen (the user set a password), replaced (by a reset)
// or expired.
func (s *Service) expireBootstrap(ctx context.Context, u *authv1alpha1.MeshiUser) error {
	meta, data, err := s.store.Get(ctx, s.bootstrapRef(), "")
	switch {
	case errors.Is(err, secrets.ErrNotFound), errors.Is(err, secrets.ErrDeleted):
		return nil
	case err != nil:
		return fmt.Errorf("local: reading the bootstrap secret: %w", err)
	}
	now := s.now()
	p := u.Status.Password
	switch {
	case string(data[KeyUID]) != string(u.UID):
		return s.deleteBootstrap(ctx, meta, u, "")
	case !temporary(u):
		return s.deleteBootstrap(ctx, meta, u, audit.BootstrapUsed)
	case temporaryExpired(u, now):
		s.log.Info("the bootstrap password expired unused; a credential reset of the user makes a new temporary password", "user", u.Name)
		return s.deleteBootstrap(ctx, meta, u, audit.BootstrapExpired)
	case p == nil || p.ExpiresAt == nil || string(data[KeyExpiresAt]) != p.ExpiresAt.UTC().Format(time.RFC3339):
		// A reset gave the user another temporary password.
		return s.deleteBootstrap(ctx, meta, u, "")
	}
	return nil
}

// consumeBootstrap removes the bootstrap secret once the bootstrap user
// chose a password: Delete on the version read, so that one replica
// alone records it.
func (s *Service) consumeBootstrap(ctx context.Context, u *authv1alpha1.MeshiUser) {
	meta, data, err := s.store.Get(ctx, s.bootstrapRef(), "")
	switch {
	case errors.Is(err, secrets.ErrNotFound), errors.Is(err, secrets.ErrDeleted):
		return
	case err != nil:
		s.log.Error(err, "the bootstrap secret could not be read; meshi removes it at its next check", "user", u.Name)
		return
	case string(data[KeyUID]) != string(u.UID):
		return
	}
	if err := s.deleteBootstrap(ctx, meta, u, audit.BootstrapUsed); err != nil {
		s.log.Error(err, "the bootstrap secret could not be removed; meshi tries again at its next check", "user", u.Name)
	}
}

// deleteBootstrap deletes the bootstrap secret at the version of meta
// and records event (none when ""). Another replica's delete first is
// not an error, and records nothing.
func (s *Service) deleteBootstrap(ctx context.Context, meta secrets.Meta, u *authv1alpha1.MeshiUser, event string) error {
	err := s.store.Delete(ctx, s.bootstrapRef(), secrets.AuthOwner, meta.Version)
	switch {
	case errors.Is(err, secrets.ErrConflict), errors.Is(err, secrets.ErrNotFound), errors.Is(err, secrets.ErrDeleted):
		return nil
	case err != nil:
		return fmt.Errorf("local: deleting the bootstrap secret: %w", err)
	}
	if event != "" {
		s.record(ctx, audit.Event{
			Event: event, Outcome: audit.Success, Actor: audit.SystemActor("bootstrap"),
			Target: s.userTarget(u.Name),
		})
	}
	return nil
}

// dropBootstrapSecret removes a bootstrap secret whose user is not the
// bootstrap user: deleted, or another user of that name.
func (s *Service) dropBootstrapSecret(ctx context.Context) error {
	meta, err := s.store.Head(ctx, s.bootstrapRef())
	switch {
	case errors.Is(err, secrets.ErrNotFound), errors.Is(err, secrets.ErrDeleted):
		return nil
	case err != nil:
		return fmt.Errorf("local: reading the bootstrap secret: %w", err)
	}
	err = s.store.Delete(ctx, s.bootstrapRef(), secrets.AuthOwner, meta.Version)
	if err != nil && !errors.Is(err, secrets.ErrConflict) && !errors.Is(err, secrets.ErrNotFound) && !errors.Is(err, secrets.ErrDeleted) {
		return fmt.Errorf("local: deleting the bootstrap secret: %w", err)
	}
	return nil
}
