// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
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
// user: its bindings, and the expiry of its one-time password.
const BootstrapInterval = time.Minute

// bindingsInterval is how soon a replica looks again while its authorizer
// waits for the bootstrap user's own role bindings.
const bindingsInterval = 2 * time.Second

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
	// noted are the messages logged once, by key.
	noted map[string]bool
	// noSecret says that no bootstrap secret was there, without a name to
	// make one for: it is not looked for again until there is one.
	noSecret bool
	// unfinished is the user that this replica last found half made
	// (settleUnfinished), and unfinishedSince when it first did.
	unfinished      types.UID
	unfinishedSince time.Time
	// checked are the settings with which a Bootstrapper last ended its
	// check, whatever came of it but a user who is still being made.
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

// isBootstrapUser says whether u is the bootstrap user: the local user of
// local.bootstrap.username that meshi made.
func (s *Service) isBootstrapUser(u *authv1alpha1.MeshiUser, set Settings) bool {
	return set.Bootstrap != "" && u.Name == set.Bootstrap && madeByMeshi(u) && u.DeletionTimestamp.IsZero()
}

// madeByMeshi says whether u is a local user meshi made: a bootstrap user,
// whatever name local.bootstrap.username has now.
func madeByMeshi(u *authv1alpha1.MeshiUser) bool {
	return u.Spec.Type == authv1alpha1.UserLocal && u.Status.CreatedBy == CreatedByMeshi
}

func (s *Service) bootstrapRef() secrets.Ref {
	return secrets.SystemManagedRef(s.backend, secrets.ItemBootstrap)
}

// givesBootstrap says whether this replica gives the user of uid the
// implicit bootstrap binding.
func (s *Service) givesBootstrap(uid types.UID) bool {
	s.boot.mu.Lock()
	defer s.boot.mu.Unlock()
	return s.boot.set && uid != "" && s.boot.uid == uid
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
	t := time.NewTimer(0)
	defer t.Stop()
	<-t.C
	began := time.Now()
	for {
		set := b.s.settings.Load()
		waits, err := b.s.syncBootstrap(ctx)
		if err != nil && ctx.Err() == nil {
			b.s.log.Error(err, "the bootstrap user could not be checked; meshi tries again in a minute")
		}
		next := b.interval
		if waits != waitsForUser || time.Since(began) >= b.interval { // nobody waits for ever
			b.s.boot.checked.Store(set)
		}
		if waits != waitsForNothing {
			next = min(next, bindingsInterval)
		}
		t.Reset(next)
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
// gets role bindings of their own, once (giveBindings), and the implicit
// bootstrap binding by its UID until those are made; a user of that name
// made by someone else gets nothing. An unused password expires, and its
// secret goes, whatever name the file has by then.
func (s *Service) SyncBootstrap(ctx context.Context) error {
	_, err := s.syncBootstrap(ctx)
	return err
}

// waiting is what a sync of the bootstrap user leaves for the next one, which
// then comes soon.
type waiting int

const (
	waitsForNothing waiting = iota
	// waitsForBindings: this replica's authorizer does not have the user's own
	// bindings yet.
	waitsForBindings
	// waitsForUser: the user is half made, by another replica or by a meshi
	// that is gone.
	waitsForUser
)

// syncBootstrap is SyncBootstrap, and says what it waits for.
func (s *Service) syncBootstrap(ctx context.Context) (waits waiting, err error) {
	set := s.Settings()
	name := set.Bootstrap
	if !set.Enabled {
		s.setBootstrap(name, "")
		return waitsForNothing, nil
	}
	if name != "" && !validName(name) {
		if s.boot.once("invalid:" + name) {
			s.log.Error(errors.New("not a DNS-1123 label"), "local.bootstrap.username cannot be a user name; meshi makes no bootstrap user", "username", name)
		}
		name = ""
	}
	if name == "" {
		s.setBootstrap(set.Bootstrap, "")
		return waitsForNothing, s.expireBootstrap(ctx, false)
	}
	u, err := s.liveUser(ctx, name)
	if err != nil {
		return waitsForNothing, err
	}
	if u != nil {
		if u, err = s.settleUnfinished(ctx, u); err != nil || u == nil {
			s.setBootstrap(name, "")
			return waitsForUser, err
		}
	} else {
		s.setBootstrap(name, "")
		u, err = s.makeBootstrap(ctx, set)
		if errors.Is(err, errMadeElsewhere) {
			return waitsForUser, nil
		}
		if err != nil || u == nil {
			return waitsForNothing, errors.Join(err, s.expireBootstrap(ctx, true))
		}
	}
	if !s.isBootstrapUser(u, set) {
		s.setBootstrap(name, "")
		if u.DeletionTimestamp.IsZero() && s.boot.once("other:"+string(u.UID)) {
			lost, err := s.LostAccess(ctx)
			if err != nil {
				s.log.Error(err, "who can manage access could not be read")
			}
			s.log.Info("WARNING: the user named in "+set.bootstrapName()+" was not made by meshi as its first administrator; the name gives them no role"+also(lost),
				"user", name)
		}
		return waitsForNothing, s.expireBootstrap(ctx, true)
	}
	late, err := s.syncBindings(ctx, u)
	if late {
		waits = waitsForBindings
	}
	return waits, errors.Join(err, s.expireBootstrap(ctx, true))
}

// syncBindings gives the bootstrap user u, as read past the cache, its
// rights: role bindings of its own, and until this replica's authorizer has
// them the implicit bootstrap binding. waits says that it does not have them
// yet.
func (s *Service) syncBindings(ctx context.Context, u *authv1alpha1.MeshiUser) (waits bool, err error) {
	if s.bindings == nil {
		return false, nil
	}
	if !hasOwnBindings(u) {
		s.setBootstrap(u.Name, u.UID)
		switch err := s.giveBindings(ctx, u); {
		case errors.Is(err, errUserChanged):
			return true, nil
		case err != nil && !errors.Is(err, errBindingsGiven):
			return false, err
		}
		fresh, err := s.liveUser(ctx, u.Name)
		if err != nil {
			return false, err
		}
		if fresh == nil || fresh.UID != u.UID || !hasOwnBindings(fresh) {
			return true, nil
		}
		u = fresh
	}
	if s.givesBootstrap(u.UID) {
		shown, err := s.bindingsShown(ctx, u)
		if err != nil || !shown {
			return true, err
		}
	}
	s.setBootstrap(u.Name, "")
	return false, nil
}

// errMadeElsewhere: another replica has begun to make the bootstrap user.
var errMadeElsewhere = errors.New("another replica makes the bootstrap user")

// makeBootstrap makes the bootstrap user on a fresh installation, and returns
// it; nil when there is none to make, and errMadeElsewhere when another replica
// was first.
func (s *Service) makeBootstrap(ctx context.Context, set Settings) (*authv1alpha1.MeshiUser, error) {
	name := set.Bootstrap
	s.boot.mu.Lock()
	notFresh := s.boot.notFresh == name
	s.boot.mu.Unlock()
	if notFresh {
		return nil, nil
	}
	fresh, err := s.freshInstallation(ctx, set)
	if err != nil {
		return nil, err
	}
	if !fresh {
		lost, err := s.LostAccess(ctx)
		if err != nil {
			return nil, err
		}
		s.boot.mu.Lock()
		s.boot.notFresh = name
		s.boot.mu.Unlock()
		s.log.Info("WARNING: "+set.bootstrapName()+" names a first administrator, but this is not a fresh installation (a local user exists, or a binding gives access.manage); meshi makes no user of that name, and nobody gets a role from it"+also(lost),
			"username", name)
		return nil, nil
	}
	u := &authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{Namespace: s.ns, Name: name, Finalizers: []string{authv1alpha1.FinalizerCredentials},
			Annotations: map[string]string{authv1alpha1.AnnotationUnfinished: ""}},
		Spec: authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal},
	}
	if err := s.client.Create(ctx, u); err != nil {
		if apierrors.IsAlreadyExists(err) {
			return nil, errMadeElsewhere // the next sync finds it
		}
		return nil, fmt.Errorf("local: making the bootstrap user %s: %w", name, err)
	}
	// Whoever ends meshi now does not want a user whom nobody can use.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bootstrapWriteTime)
	defer cancel()
	temp := password.Generate(password.TemporaryLength)
	hash, err := s.Hasher().Hash(ctx, temp)
	if err != nil {
		s.abandon(ctx, u, CreatedByMeshi)
		return nil, fmt.Errorf("local: hashing the bootstrap password: %w", err)
	}
	now := s.now()
	done, err := s.writeStatus(ctx, u, func(n *authv1alpha1.MeshiUser) error {
		n.Status.CreatedBy = CreatedByMeshi
		temporaryStatus(n, now, BootstrapLifetime, false)
		return nil
	})
	if err != nil {
		s.abandon(ctx, u, CreatedByMeshi)
		return nil, err
	}
	if _, err := s.store.Create(ctx, s.credentialsRef(done.UID), map[string][]byte{password.Key: []byte(hash)}, s.ownerOf(done)); err != nil {
		s.abandon(ctx, done, CreatedByMeshi)
		return nil, fmt.Errorf("local: writing the credentials of the bootstrap user: %w", err)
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
		return nil, fmt.Errorf("local: writing the bootstrap secret: %w", err)
	}
	if done, err = s.markFinished(ctx, done); err != nil {
		return nil, err // the next sync does it
	}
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
	return done, nil
}

// freshInstallation says whether no local user exists and no binding
// gives access.manage, reading past the cache.
func (s *Service) freshInstallation(ctx context.Context, set Settings) (bool, error) {
	var users authv1alpha1.MeshiUserList
	if err := s.api.List(ctx, &users, client.InNamespace(s.ns)); err != nil {
		return false, fmt.Errorf("local: listing users: %w", err)
	}
	for i := range users.Items {
		// One that is half made, under a name that the file had before, is
		// nobody.
		if u := &users.Items[i]; u.Spec.Type == authv1alpha1.UserLocal && !unfinished(u) {
			return false, nil
		}
	}
	var rbs authv1alpha1.MeshiRoleBindingList
	if err := s.api.List(ctx, &rbs, client.InNamespace(s.ns)); err != nil {
		return false, fmt.Errorf("local: listing role bindings: %w", err)
	}
	bindings := slices.Clone(set.bindings)
	for i := range rbs.Items {
		if !leftOver(&rbs.Items[i], users.Items) {
			bindings = append(bindings, authz.BindingFromObject(&rbs.Items[i]))
		}
	}
	return !authz.NewSnapshot(bindings, set.providers).AnyBindingGives(authz.AccessManage, s.now()), nil
}

// expireBootstrap removes the bootstrap secret when its password no
// longer works: its user is gone, the user chose a password, a reset gave
// another one, or it expired. The secret says whose it is, so that a changed
// name in the file does not take a password away that still works. named is
// false when no name is set, and no replica makes a new secret.
func (s *Service) expireBootstrap(ctx context.Context, named bool) error {
	s.boot.mu.Lock()
	skip := !named && s.boot.noSecret
	s.boot.noSecret = skip
	s.boot.mu.Unlock()
	if skip {
		return nil
	}
	meta, data, err := s.store.Get(ctx, s.bootstrapRef(), "")
	switch {
	case errors.Is(err, secrets.ErrNotFound), errors.Is(err, secrets.ErrDeleted):
		s.boot.mu.Lock()
		s.boot.noSecret = !named
		s.boot.mu.Unlock()
		return nil
	case err != nil:
		return fmt.Errorf("local: reading the bootstrap secret: %w", err)
	}
	name := string(data[KeyUsername])
	u, err := s.liveUser(ctx, name)
	switch {
	case err != nil:
		return fmt.Errorf("local: reading user %s: %w", name, err)
	case u == nil || !u.DeletionTimestamp.IsZero() || string(data[KeyUID]) != string(u.UID):
		return s.deleteBootstrap(ctx, meta, name, "")
	case !temporary(u):
		return s.deleteBootstrap(ctx, meta, name, audit.BootstrapUsed)
	case temporaryExpired(u, s.now()):
		s.log.Info("the bootstrap password expired unused; a credential reset of the user makes a new temporary password", "user", u.Name)
		return s.deleteBootstrap(ctx, meta, name, audit.BootstrapExpired)
	}
	if p := u.Status.Password; p == nil || p.ExpiresAt == nil || string(data[KeyExpiresAt]) != p.ExpiresAt.UTC().Format(time.RFC3339) {
		// A reset gave the user another temporary password.
		return s.deleteBootstrap(ctx, meta, name, "")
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
	if err := s.deleteBootstrap(ctx, meta, u.Name, audit.BootstrapUsed); err != nil {
		s.log.Error(err, "the bootstrap secret could not be removed; meshi tries again at its next check", "user", u.Name)
	}
}

// deleteBootstrap deletes the bootstrap secret at the version of meta
// and records event (none when "") for the user of that name. Another
// replica's delete first is not an error, and records nothing.
func (s *Service) deleteBootstrap(ctx context.Context, meta secrets.Meta, name, event string) error {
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
			Target: s.userTarget(name),
		})
	}
	return nil
}
