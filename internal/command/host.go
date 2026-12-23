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

// forgetKey removes the keys that it has read, and no other ones: a write
// between the two is a conflict. They are the one that the account's login
// recorded and the one that the host's own login saw. The one that somebody
// confirmed for that login is no record of meshi's: the login goes to no other
// key while it names one, and forgetting the rest would change nothing.
func forgetKey(ctx context.Context, e *Env, c Call, a *Answer, at client.ObjectKey) error {
	var h v1alpha1.MeshiHost
	if err := e.Reader.Get(ctx, at, &h); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("there is no host %s", at)
		}
		return fmt.Errorf("reading the host %s: %w", at, err)
	}
	if h.Spec.Login != nil && h.Spec.Login.HostKey != "" {
		return fmt.Errorf("the login of %s names its host key: set the login again with the new key, or remove it", at)
	}
	keys := v1alpha1.SeenHostKeys(&h)
	if len(keys) == 0 {
		a.line("meshi has no SSH host key recorded for %s: nothing has changed, and the next login records the key that it finds.", at)
		return nil
	}
	// The operation has read the key, and may write it again.
	if op := h.Status.LastOperation; h.Annotations[v1alpha1.AnnotationOperation] != "" || op != nil && op.State == v1alpha1.OperationRunning {
		return fmt.Errorf("an operation is requested or running on the host %s: try again once it has ended", at)
	}
	what := "key " + keys[0]
	if len(keys) > 1 {
		what = "keys " + strings.Join(keys, " and ")
	}
	if !c.Yes {
		return ask("meshi forgets the SSH host %s of %s, and trusts whatever key the server has at the next login", what, at)
	}
	was := *h.Status.Inspection // the patch's answer replaces it
	body, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"resourceVersion": h.ResourceVersion},
		"status":   map[string]any{"inspection": map[string]any{"hostKey": nil, "loginHostKey": nil}},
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
	details := map[string]string{}
	if was.HostKey != "" {
		details["hostKey"] = was.HostKey
	}
	if was.LoginHostKey != "" {
		details["loginHostKey"] = was.LoginHostKey
	}
	e.Audit.Record(ctx, audit.Event{
		Event: audit.HostKeyForgotten, Outcome: audit.Success, Actor: c.actor(), Reason: c.reason(),
		Target: &audit.Target{Kind: "MeshiHost", Namespace: at.Namespace, Name: at.Name}, Details: details,
	})
	a.line("meshi has forgotten the SSH host %s of %s.", what, at)
	a.line("The next login records the key that it finds: ask for an inspection of the host, and compare the key then.")
	return nil
}
