// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package controllers holds the leader's runnables for the objects of
// authentication: AccessSummary keeps the access column of every
// MeshiUser (status.access, for kubectl), and ExternalChange records an
// auth.external-change audit event for every MeshiUser and
// MeshiRoleBinding changed outside meshi's API.
//
// Both write nothing local's controller (meshiuser-credentials) writes:
// it owns a user's credentials, state, finalizer and reset annotation.
package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

// DefaultSummaryInterval is how often AccessSummary looks at the users
// and the role bindings: a change shows in the access column within
// this time, and each user's status is written at most once a pass.
const DefaultSummaryInterval = 10 * time.Second

// MaxAccessLength is the most characters of status.access, as the CRD
// allows.
const MaxAccessLength = 1024

// Snapshots are the role bindings, as *authz.BindingAuthorizer keeps
// them.
type Snapshots interface {
	Snapshot() *authz.Snapshot
}

var _ Snapshots = (*authz.BindingAuthorizer)(nil)

// AccessSummaryOptions configure an AccessSummary.
type AccessSummaryOptions struct {
	// Namespace is meshi's own namespace, where the MeshiUsers are.
	// Required.
	Namespace string
	// Client lists the MeshiUsers from the manager's cache and patches
	// their status. Required.
	Client client.Client
	// Bindings are the role bindings: those of auth.yaml, the bootstrap
	// binding and the MeshiRoleBindings. Required.
	Bindings Snapshots
	// Interval between passes; zero is DefaultSummaryInterval.
	Interval time.Duration
	// Log gets a line for each write that fails, and the WARNING lines
	// about bindings of auth.yaml that name no user.
	Log logr.Logger
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// AccessSummary writes status.access of every MeshiUser: the roles the
// bindings give the user outside a sign-in, as "admin(*),
// viewer(team-a,team-b)". Group bindings count only at a sign-in and are
// not in it. It also logs a WARNING for each binding of auth.yaml whose
// User subject names no MeshiUser: such a binding is kept and gives
// nothing until a user of that name is made. It runs on the leader.
type AccessSummary struct {
	ns       string
	client   client.Client
	bindings Snapshots
	interval time.Duration
	log      logr.Logger
	now      func() time.Time

	mu sync.Mutex
	// warned are the "binding/user" pairs a WARNING was logged for, so
	// that each is logged once while it lasts.
	warned map[string]bool
}

// NewAccessSummary makes the runnable.
func NewAccessSummary(opts AccessSummaryOptions) (*AccessSummary, error) {
	switch {
	case opts.Namespace == "":
		return nil, errors.New("controllers: AccessSummaryOptions.Namespace is required")
	case opts.Client == nil:
		return nil, errors.New("controllers: AccessSummaryOptions.Client is required")
	case opts.Bindings == nil:
		return nil, errors.New("controllers: AccessSummaryOptions.Bindings is required")
	}
	if opts.Interval <= 0 {
		opts.Interval = DefaultSummaryInterval
	}
	if opts.Log.GetSink() == nil {
		opts.Log = logr.Discard()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &AccessSummary{
		ns: opts.Namespace, client: opts.Client, bindings: opts.Bindings,
		interval: opts.Interval, log: opts.Log, now: opts.Now, warned: map[string]bool{},
	}, nil
}

// Start runs a pass every interval until ctx ends. A pass that fails is
// logged and tried again at the next one.
func (a *AccessSummary) Start(ctx context.Context) error {
	t := time.NewTicker(a.interval)
	defer t.Stop()
	for {
		if _, err := a.Run(ctx); err != nil && ctx.Err() == nil {
			a.log.Error(err, "the access summary of the users could not be written; trying again")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// NeedLeaderElection is true: one replica writes the summaries.
func (a *AccessSummary) NeedLeaderElection() bool { return true }

// Run makes one pass: it writes status.access of every user whose
// summary changed, and logs the WARNINGs. It returns how many users it
// wrote.
func (a *AccessSummary) Run(ctx context.Context) (int, error) {
	var list authv1alpha1.MeshiUserList
	if err := a.client.List(ctx, &list, client.InNamespace(a.ns)); err != nil {
		return 0, fmt.Errorf("controllers: listing users: %w", err)
	}
	snap := a.bindings.Snapshot()
	now := a.now()
	a.warnUnknownUsers(snap, list.Items)
	written := 0
	var errs []error
	for i := range list.Items {
		u := &list.Items[i]
		if u.DeletionTimestamp != nil {
			continue
		}
		text := AccessText(snap.Grants(authz.PrincipalOfUser(u), now))
		if text == u.Status.Access {
			continue
		}
		if err := a.patch(ctx, u, text); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			errs = append(errs, fmt.Errorf("user %s: %w", u.Name, err))
			continue
		}
		written++
	}
	return written, errors.Join(errs...)
}

// patch writes status.access alone, with a JSON merge patch: the other
// status fields are local's.
func (a *AccessSummary) patch(ctx context.Context, u *authv1alpha1.MeshiUser, text string) error {
	var access any = text
	if text == "" {
		access = nil
	}
	body, err := json.Marshal(map[string]any{"status": map[string]any{"access": access}})
	if err != nil {
		return err
	}
	obj := &authv1alpha1.MeshiUser{}
	obj.Namespace, obj.Name = u.Namespace, u.Name
	return a.client.Status().Patch(ctx, obj, client.RawPatch(types.MergePatchType, body), client.FieldOwner(FieldManager))
}

// warnUnknownUsers logs a WARNING for each binding of auth.yaml whose
// User subject names no MeshiUser, once while it lasts.
func (a *AccessSummary) warnUnknownUsers(snap *authz.Snapshot, users []authv1alpha1.MeshiUser) {
	exists := make(map[string]bool, len(users))
	for i := range users {
		if users[i].DeletionTimestamp == nil {
			exists[users[i].Name] = true
		}
	}
	now := map[string]bool{}
	for _, b := range snap.Bindings() {
		// The bootstrap binding matches its user by UID; it is meshi's.
		if b.Source != authz.SourceConfiguration || b.UserUID != "" {
			continue
		}
		for _, s := range b.Subjects {
			if s.Kind == authv1alpha1.SubjectUser && !exists[s.Name] {
				now[b.Name+"/"+s.Name] = true
			}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	keys := make([]string, 0, len(now))
	for k := range now {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if a.warned[k] {
			continue
		}
		binding, user, _ := strings.Cut(k, "/")
		a.log.Info("WARNING a role binding of auth.yaml names a user that does not exist; it gives that user nothing until a user of that name is made",
			"binding", binding, "user", user)
	}
	a.warned = now
}

// AccessText is the access column of grants: each role with its
// namespaces, as "admin(*), viewer(team-a,team-b)", in the order of the
// roles, cut to MaxAccessLength characters with "...".
func AccessText(g authz.Grants) string {
	parts := make([]string, 0, len(g.Roles))
	for _, rg := range g.Roles {
		parts = append(parts, string(rg.Role)+"("+strings.Join(rg.Namespaces, ",")+")")
	}
	s := strings.Join(parts, ", ")
	if len(s) <= MaxAccessLength {
		return s
	}
	cut := s[:MaxAccessLength-3]
	if i := strings.LastIndexAny(cut, ",("); i > 0 {
		cut = cut[:i]
	}
	return cut + "..."
}
