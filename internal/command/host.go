// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/controllers"
)

func checkHost(args []string) error {
	namespace, name, ok := strings.Cut(args[0], "/")
	if !ok || namespace == "" || name == "" || strings.Contains(name, "/") {
		return fmt.Errorf("%q names no host: write its namespace and its name, such as default/robot-main-2345678", args[0])
	}
	return nil
}

func hostForgetKey(ctx context.Context, e *Env, c Call, a *Answer) error {
	namespace, name, _ := strings.Cut(c.Args[0], "/")
	for attempt := 1; ; attempt++ {
		err := forgetKey(ctx, e, c, a, client.ObjectKey{Namespace: namespace, Name: name})
		if !apierrors.IsConflict(err) || attempt == maxAttempts {
			return err
		}
	}
}

// forgetKey removes the key that it has read, and no other one: a write
// between the two is a conflict.
func forgetKey(ctx context.Context, e *Env, c Call, a *Answer, at client.ObjectKey) error {
	var h v1alpha1.MeshiHost
	if err := e.Reader.Get(ctx, at, &h); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("there is no host %s", at)
		}
		return fmt.Errorf("reading the host %s: %w", at, err)
	}
	if h.Status.Inspection == nil || h.Status.Inspection.HostKey == "" {
		a.line("meshi has no SSH host key recorded for %s: nothing has changed, and the next login records the key that it finds.", at)
		return nil
	}
	// The operation has read the key, and may write it again.
	if op := h.Status.LastOperation; h.Annotations[v1alpha1.AnnotationOperation] != "" || op != nil && op.State == v1alpha1.OperationRunning {
		return fmt.Errorf("an operation is requested or running on the host %s: try again once it has ended", at)
	}
	key := h.Status.Inspection.HostKey
	if !c.Yes {
		return ask("meshi forgets the SSH host key %s of %s, and trusts whatever key the server has at the next login", key, at)
	}
	body, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"resourceVersion": h.ResourceVersion},
		"status":   map[string]any{"inspection": map[string]any{"hostKey": nil}},
	})
	if err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	if err := e.Client.Status().Patch(ctx, &h, client.RawPatch(types.MergePatchType, body), client.FieldOwner(controllers.FieldManager)); err != nil {
		if apierrors.IsConflict(err) {
			return err
		}
		return fmt.Errorf("changing the host %s: %w", at, err)
	}
	e.Audit.Record(ctx, audit.Event{
		Event: audit.HostKeyForgotten, Outcome: audit.Success, Actor: c.actor(), Reason: c.reason(),
		Target: &audit.Target{Kind: "MeshiHost", Namespace: at.Namespace, Name: at.Name}, Details: map[string]string{"hostKey": key},
	})
	a.line("meshi has forgotten the SSH host key %s of %s.", key, at)
	a.line("The next login records the key that it finds: ask for an inspection of the host, and compare the key then.")
	return nil
}
