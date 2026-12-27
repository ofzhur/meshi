// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"net/http"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inprocess"
)

// lostChanges has the store be one that lost its last changes at lostAt, and before,
// if any, do something to the host right before the first write.
func lostChanges(lostAt time.Time, before func(ctx context.Context, c client.Client, h *v1alpha1.MeshiHost) error) envConfig {
	return envConfig{interceptors: &interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if do := before; do != nil {
			before = nil
			h := &v1alpha1.MeshiHost{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(obj), h); err != nil {
				return err
			}
			if err := do(ctx, c, h); err != nil {
				return err
			}
		}
		if inprocess.WrongSince(ctx, lostAt) {
			return inprocess.Lost()
		}
		return c.Patch(ctx, obj, patch, opts...)
	}}}
}

// pending has the host say that stepsID's operation of action waits.
func pending(action string) func(*v1alpha1.MeshiHost) {
	return func(h *v1alpha1.MeshiHost) {
		h.Status.LastOperation = &v1alpha1.OperationStatus{ID: stepsID, Action: action, State: v1alpha1.OperationPending, RequestedAt: mtime(t0)}
	}
}

// TestWithdrawAfterLoss: after the database lost its last changes, a request of which
// the host has no record stays, where its operation may have done something to the
// server: nothing else would have anybody look at that. Everything else goes as
// before, and so does a request that is made then.
func TestWithdrawAfterLoss(t *testing.T) {
	// meshi's own move back, which another request takes the place of
	back := func(h *v1alpha1.MeshiHost) {
		req := v1alpha1.OperationRequest{ID: stepsID, Action: v1alpha1.ActionAcquireRescue, RequestedBy: v1alpha1.RequestedByMeshi, RequestedAt: t0, Params: map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait}}
		h.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
	}
	const (
		withdraw = ""
		since    = "meshihost default/robot-main-1: the database lost its last changes, and the "
		until    = " may have begun before that: meshi finds out how the server is, so wait for that"
	)
	for _, tt := range []struct {
		name  string
		mods  []func(*v1alpha1.MeshiHost)
		after time.Duration // from the loss to the request
		asks  string        // the action that is asked for, or withdraw
		stays string        // the action whose request stays
	}{
		{"a reboot", []func(*v1alpha1.MeshiHost){request(v1alpha1.ActionReboot)}, -time.Hour, withdraw, "reboot"},
		{"a power-on", []func(*v1alpha1.MeshiHost){request(v1alpha1.ActionPowerOn)}, 0, withdraw, "power-on"},
		{"a move, by another clock", []func(*v1alpha1.MeshiHost){request(v1alpha1.ActionAcquireRescue)}, time.Minute, withdraw, "acquire-rescue"},
		{"a move from after the loss", []func(*v1alpha1.MeshiHost){request(v1alpha1.ActionAcquireRescue)}, 61 * time.Second, withdraw, ""},
		{"an inspection, which runs again", []func(*v1alpha1.MeshiHost){request(v1alpha1.ActionInspect)}, -time.Hour, withdraw, ""},
		{"a move that the host says waits", []func(*v1alpha1.MeshiHost){request(v1alpha1.ActionAcquireRescue), pending(v1alpha1.ActionAcquireRescue)}, -time.Hour, withdraw, ""},
		{"a move that the host says runs", []func(*v1alpha1.MeshiHost){request(v1alpha1.ActionAcquireRescue), running(v1alpha1.ActionAcquireRescue, v1alpha1.StepCheck)}, -time.Hour, withdraw, ""},
		{"a hold in the place of a move back", []func(*v1alpha1.MeshiHost){back}, -time.Hour, v1alpha1.ActionHold, "acquire-rescue"},
		{"a reboot in the place of a move back", []func(*v1alpha1.MeshiHost){back}, -time.Hour, v1alpha1.ActionReboot, "acquire-rescue"},
		{"a hold in the place of one that the host says waits", []func(*v1alpha1.MeshiHost){back, pending(v1alpha1.ActionAcquireRescue)}, -time.Hour, v1alpha1.ActionHold, ""},
		{"a reboot after one that ended", []func(*v1alpha1.MeshiHost){request(v1alpha1.ActionReboot), pending(v1alpha1.ActionReboot), func(h *v1alpha1.MeshiHost) {
			h.Status.LastOperation.State = v1alpha1.OperationSucceeded
		}}, -time.Hour, v1alpha1.ActionReboot, ""},
		{"a reboot where nothing was asked for", nil, -time.Hour, v1alpha1.ActionReboot, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnvWith(t, lostChanges(t0.Add(-tt.after), nil), robotAccount(), robotHost("1", tt.mods...))
			before := e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation]
			method, path, body := http.MethodDelete, cancelPath(stepsID), map[string]any(nil)
			if tt.asks != withdraw {
				method, path, body = http.MethodPost, "/api/v1/hosts/default/"+stepsHost+"/actions", map[string]any{"action": tt.asks}
			}
			var rec = e.admin(method, path, body)
			after := e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation]
			if tt.stays != "" {
				expectError(t, rec, http.StatusConflict, CodeConflict, since+tt.stays+until)
				if after != before {
					t.Errorf("the annotation %q became %q", before, after)
				}
				return
			}
			expectStatus(t, rec, http.StatusAccepted)
			if after == before || (after == "") != (tt.asks == withdraw) {
				t.Errorf("the annotation %q became %q", before, after)
			}
		})
	}
}

// TestWithdrawTakenUp: the host controller writes down that the request waits right
// before it is withdrawn. Then the host has a record of it, and the request goes.
func TestWithdrawTakenUp(t *testing.T) {
	e := newEnvWith(t, lostChanges(t0, func(ctx context.Context, c client.Client, h *v1alpha1.MeshiHost) error {
		pending(v1alpha1.ActionAcquireRescue)(h)
		return c.Status().Update(ctx, h)
	}), robotAccount(), robotHost("1", request(v1alpha1.ActionAcquireRescue)))
	rec := e.admin(http.MethodDelete, cancelPath(stepsID), nil)
	if rec.Code == http.StatusConflict {
		// (the store asked before it saw that the host had changed)
		rec = e.admin(http.MethodDelete, cancelPath(stepsID), nil)
	}
	expectStatus(t, rec, http.StatusAccepted)
	if value, ok := e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation]; ok {
		t.Errorf("the request %s is still there", value)
	}
}
