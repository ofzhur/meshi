// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"fmt"

	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/token"
)

func keyringRotate(ctx context.Context, e *Env, c Call, a *Answer) error {
	var list authv1alpha1.MeshiSessionList
	if err := e.Reader.List(ctx, &list, client.InNamespace(e.Namespace)); err != nil {
		return fmt.Errorf("listing the sessions: %w", err)
	}
	if !c.Yes {
		return ask("every session ends (%d now), and everybody has to sign in again", len(list.Items))
	}
	// The sessions belong to the keys that go.
	ctx = context.WithoutCancel(ctx)
	_, added, err := e.Keyring.Replace(ctx, c.actor(), c.reason())
	if err != nil {
		return err
	}
	if added == "" {
		a.line("There are no session keys yet, as nobody has signed in with a session: nothing has changed.")
		return nil
	}
	a.line("The sessions have a new key, %s, and none of the old ones.", added)
	for i := range list.Items {
		if err := e.Sessions.End(ctx, &list.Items[i], authz.ReasonKeyRetired, c.actor(), token.Origin{}); err != nil {
			return fmt.Errorf("removing the sessions, none of which works any more: %w", err)
		}
	}
	a.line("Every session has ended (%d). Everybody has to sign in again.", len(list.Items))
	if e.Postgres != nil { // no meshi that runs has written it, so each has to read it
		a.line("Each meshi on the database takes the new key within %.0f seconds. Until then a sign-in can fail, or its session can end again.", keyring.DefaultReadInterval.Seconds())
	}
	return nil
}
