// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// TestAcceptedRebootIsNotSentAgain: Hetzner Cloud accepts the reboot,
// then refuses the polls of the action for its rate limit. The reboot
// went out, so the operation fails with a message that says so, and
// meshi never sends it again, as it would a reboot the provider refused.
func TestAcceptedRebootIsNotSentAgain(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	cloud := s.cloudAccount(t, ns, "cloud-main", nil, nil)
	s.waitSettled(t, ns, "cloud-main", 8)

	name := cloudHost(fakehetzner.CloudAPI)
	reboots := fmt.Sprintf("/servers/%d/actions/reboot", fakehetzner.CloudAPI)
	cloud.SetActionDuration(time.Minute)
	cloud.RateLimit("/servers/actions/*", 0)
	req := s.requestOperation(t, ns, name, v1alpha1.ActionReboot, false)
	h := s.waitOperation(t, ns, name, req)
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationFailed {
		t.Fatalf("accepted reboot: %+v", op)
	}
	for _, want := range []string{"action reboot was accepted", "waiting for it to finish failed", "rate limit", "check the power before asking again"} {
		if !strings.Contains(op.Message, want) {
			t.Errorf("message %q lacks %q", op.Message, want)
		}
	}
	if n := cloud.Requests(reboots); n != 1 {
		t.Errorf("%d reboots sent, want 1", n)
	}
	s.waitEvent(t, ns, name, EventOperationFailed)

	// the host is reconciled again (another operation), and the reboot
	// stays sent once
	req = s.requestOperation(t, ns, name, v1alpha1.ActionRefresh, false)
	if h = s.waitOperation(t, ns, name, req); h.Status.LastOperation.State != v1alpha1.OperationSucceeded {
		t.Errorf("refresh: %+v", h.Status.LastOperation)
	}
	if n := cloud.Requests(reboots); n != 1 {
		t.Errorf("%d reboots sent after another operation, want 1", n)
	}

	// a reboot refused for the rate limit did not happen: it waits and
	// runs again later
	cloud.ClearFailures()
	cloud.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/servers/*/actions/*", Status: http.StatusTooManyRequests, Code: "rate_limit_exceeded"})
	req = s.requestOperation(t, ns, name, v1alpha1.ActionReboot, false)
	s.waitHost(t, ns, name, "refused reboot waits", func(h *v1alpha1.MeshiHost) error {
		op := h.Status.LastOperation
		switch {
		case op == nil || op.ID != req.ID || op.State != v1alpha1.OperationPending:
			return fmt.Errorf("last operation %+v", op)
		case !strings.Contains(op.Message, "hit the provider's rate limit") || strings.Contains(op.Message, "accepted"):
			return fmt.Errorf("message %q", op.Message)
		case h.Annotations[v1alpha1.AnnotationOperation] == "":
			return errors.New("the waiting request was removed")
		}
		return nil
	})
}

// TestCloudPriceWithDatacenter: a Hetzner Cloud server whose answer
// names a datacenter (fsn1-dc14) is placed there, and priced from its
// type's price at the datacenter's location (fsn1).
func TestCloudPriceWithDatacenter(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	s.cloudAccount(t, ns, "cloud-main", nil, nil)
	s.waitSettled(t, ns, "cloud-main", 8)

	h, err := s.getHost(ns, cloudHost(fakehetzner.CloudDB))
	if err != nil {
		t.Fatal(err)
	}
	if p := h.Status.Price; p == nil || p.Amount != "48.49" || p.Currency != "EUR" || p.Period != "month" {
		t.Errorf("price %+v", p)
	}
	if h.Status.Provider.Location != "fsn1-dc14" || h.Labels[v1alpha1.LabelLocation] != "fsn1-dc14" {
		t.Errorf("location %q, label %q", h.Status.Provider.Location, h.Labels[v1alpha1.LabelLocation])
	}
	if err := cond(h.Status.Conditions, v1alpha1.ConditionDescribed, metav1.ConditionTrue, ReasonDescribed); err != nil {
		t.Error(err)
	}
	details := map[string]string{}
	for _, sec := range h.Status.Details {
		for _, f := range sec.Fields {
			details[sec.Name+"/"+f.Key] = f.Value
		}
	}
	// disks as they are sold, 1000-based
	if details["Location/datacenter"] != "fsn1-dc14" || details["Server/primary_disk"] != "240 GB" {
		t.Errorf("details %v", details)
	}
}

// TestOperationAudit: the operations that end are in the audit log as in
// the history, by meshi's host controller: a person's power-off, not
// meshi's own refreshes of the new hosts.
func TestOperationAudit(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	s.robotAccount(t, ns, "robot-main", nil)
	s.waitSettled(t, ns, "robot-main", 10)
	name := robotHost(fakehetzner.RobotApp)
	req := s.requestOperation(t, ns, name, v1alpha1.ActionPowerOff, true)
	s.waitOperation(t, ns, name, req)
	var ours []audit.Event
	for _, e := range s.audit.Events() {
		if e.Target != nil && e.Target.Namespace == ns {
			ours = append(ours, e)
		}
	}
	if len(ours) != 1 {
		t.Fatalf("audit events %+v, want the power-off's only", ours)
	}
	e := ours[0]
	want := map[string]string{"action": "power-off", "operationID": req.ID, "requestedBy": "admin", "force": "true"}
	for k, v := range want {
		if e.Details[k] != v {
			t.Errorf("details[%s] = %q, want %q", k, e.Details[k], v)
		}
	}
	if e.Event != audit.OperationSucceeded || e.Outcome != audit.Success || e.Actor != audit.SystemActor("host-controller") ||
		*e.Target != (audit.Target{Kind: "MeshiHost", Namespace: ns, Name: name}) || !strings.HasPrefix(e.Details["message"], "power-off accepted") {
		t.Errorf("audit event %+v", e)
	}
	for _, k := range []string{"step", "cleanup", "params"} {
		if _, ok := e.Details[k]; ok {
			t.Errorf("details have %s: %v", k, e.Details)
		}
	}
}

// TestWithdrawnBeforeRunning: a reboot that waited (its account was
// paused) is withdrawn, as the API's cancel does, after the host
// controller read the request and before its Running write landed. The
// write gives up, nothing reaches the provider, and the next reconcile
// closes the request as withdrawn.
func TestWithdrawnBeforeRunning(t *testing.T) {
	s := needSuite(t)
	ctx := context.Background()
	ns := s.namespace(t)
	robot := fakehetzner.NewRobot("#ws+meshitest", "race-password-planted", []fakehetzner.RobotServer{{Number: 1, Product: "AX41-NVMe", DC: "FSN1-DC14", IPv4: "192.0.2.10"}}, nil)
	s.secret(t, ns, "race-credentials", map[string]string{"login": "#ws+meshitest", "password": "race-password-planted", "url": newServer(t, robot)})
	s.account(t, ns, "race", "hetzner-robot", "race-credentials", func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true })
	h := &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "race-1", Labels: map[string]string{labelDirect: "true"}},
		Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "race"}, ServerID: "1"},
	}
	if err := s.c.Create(ctx, h); err != nil {
		t.Fatal(err)
	}
	key := client.ObjectKeyFromObject(h)
	seen := metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second))
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := s.c.Get(ctx, key, h); err != nil {
			return err
		}
		h.Status = v1alpha1.MeshiHostStatus{
			Phase: v1alpha1.HostAvailable, FirstSeen: &seen, LastSeen: &seen, DetailsUpdated: &seen, Power: v1alpha1.PowerOn,
			Conditions: []metav1.Condition{{Type: v1alpha1.ConditionListed, Status: metav1.ConditionTrue, Reason: ReasonListed, Message: "listed", LastTransitionTime: seen}},
		}
		return s.c.Status().Update(ctx, h)
	}); err != nil {
		t.Fatal(err)
	}
	rec := &audit.MemoryRecorder{}
	reconciler := func(c client.Client) *HostReconciler {
		return &HostReconciler{
			Client: c, APIReader: s.c, Scheme: s.c.Scheme(), Recorder: events.NewFakeRecorder(100),
			Options: Options{Audit: rec, Cache: ispclient.New(s.c, ispclient.Options{})}.withDefaults(nil),
		}
	}
	reconcile := func(r *HostReconciler) ctrl.Result {
		t.Helper()
		res, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		if err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		return res
	}

	req := s.requestOperation(t, ns, h.Name, v1alpha1.ActionReboot, false)
	reconcile(reconciler(s.c))
	if got, err := s.getHost(ns, h.Name); err != nil || got.Status.LastOperation == nil || got.Status.LastOperation.State != v1alpha1.OperationPending {
		t.Fatalf("paused: %+v (%v)", got.Status.LastOperation, err)
	}
	acct, err := s.getAccount(ns, "race")
	if err != nil {
		t.Fatal(err)
	}
	acct.Spec.Paused = false
	if err := s.c.Update(ctx, acct); err != nil {
		t.Fatal(err)
	}

	// The cancel lands between the controller's read and its Running
	// write, which is locked to the host as read.
	withdrawn := false
	base, err := client.NewWithWatch(s.env.Config, client.Options{Scheme: s.c.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	c := interceptor.NewClient(base, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if mh, ok := obj.(*v1alpha1.MeshiHost); ok && !withdrawn && mh.Status.LastOperation != nil && mh.Status.LastOperation.State == v1alpha1.OperationRunning {
				withdrawn = true
				p := fmt.Sprintf(`{"metadata":{"annotations":{%q:null}}}`, v1alpha1.AnnotationOperation)
				if err := s.c.Patch(ctx, &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: mh.Name}}, client.RawPatch(types.MergePatchType, []byte(p))); err != nil {
					return err
				}
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	if res := reconcile(reconciler(c)); res != (ctrl.Result{}) {
		t.Errorf("after the withdrawn request: %+v", res)
	}
	if !withdrawn {
		t.Fatal("the request was not withdrawn before the Running write")
	}
	if got, err := s.getHost(ns, h.Name); err != nil || got.Status.LastOperation == nil || got.Status.LastOperation.State != v1alpha1.OperationPending {
		t.Fatalf("after the withdrawn request: %+v (%v)", got.Status.LastOperation, err)
	}

	// the removal's own reconcile
	reconcile(reconciler(s.c))
	got, err := s.getHost(ns, h.Name)
	if err != nil {
		t.Fatal(err)
	}
	if op := got.Status.LastOperation; op == nil || op.ID != req.ID || op.State != v1alpha1.OperationFailed || op.Message != msgWithdrawn {
		t.Errorf("last operation %+v, want withdrawn", op)
	}
	if resets := robot.Resets(1); len(resets) > 0 {
		t.Errorf("the withdrawn reboot reached the provider: %v", resets)
	}
	if evs := rec.Named(audit.OperationCancelled); len(evs) != 1 || evs[0].Details["operationID"] != req.ID {
		t.Errorf("audit %+v", rec.Events())
	}
}
