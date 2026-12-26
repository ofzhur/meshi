// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// testClock is a clock the test moves.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// directHost is a host and the host controller the test calls directly,
// on the suite's API server, with a clock the test moves: of test-steps
// (stepsHost), or of another action of several steps (rescueHost). With
// direct, the suite's manager does not see the host (labelDirect);
// restart makes a new host controller, as a meshi that stopped and came
// back.
type directHost struct {
	t      *testing.T
	s      *testSuite
	key    types.NamespacedName
	action string
	clock  *testClock
	audit  *audit.MemoryRecorder
	events *events.FakeRecorder
	// seen are the events expectEnd took.
	seen []string
	r    *HostReconciler
	m    *fakeMachine
	// c is what the host controller reads and writes with, and dial what it
	// connects to servers with; nil: the suite's client, a net.Dialer.
	c    client.Client
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// options changes the host controller's options, where it is set.
	options func(*Options)
}

// stepsHost creates an account of an empty fake Robot and a host of it,
// listed and described (Available).
func (s *testSuite) stepsHost(t *testing.T, direct bool, mutate func(*v1alpha1.MeshiAccount)) *directHost {
	t.Helper()
	ctx := context.Background()
	ns := s.namespace(t)
	robot := fakehetzner.NewRobot("#ws+meshitest", stepsSecret, nil, nil)
	s.secret(t, ns, "steps-credentials", map[string]string{"login": "#ws+meshitest", "password": stepsSecret, "url": newServer(t, robot)})
	s.account(t, ns, "steps", "hetzner-robot", "steps-credentials", mutate)
	h := &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "steps-1"},
		Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "steps"}, ServerID: "1"},
	}
	if direct {
		h.Labels = map[string]string{labelDirect: "true"}
	}
	if err := s.c.Create(ctx, h); err != nil {
		t.Fatalf("creating the host: %v", err)
	}
	seen := metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second))
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := s.c.Get(ctx, client.ObjectKeyFromObject(h), h); err != nil {
			return err
		}
		h.Status = v1alpha1.MeshiHostStatus{
			Phase: v1alpha1.HostAvailable, FirstSeen: &seen, LastSeen: &seen, DetailsUpdated: &seen, Power: v1alpha1.PowerOff,
			Conditions: []metav1.Condition{{Type: v1alpha1.ConditionListed, Status: metav1.ConditionTrue, Reason: ReasonListed, Message: "listed", LastTransitionTime: seen}},
			History:    []v1alpha1.HistoryEntry{{Time: seen, Type: v1alpha1.HistoryDiscovered}},
		}
		return s.c.Status().Update(ctx, h)
	})
	if err != nil {
		t.Fatalf("writing the host's status: %v", err)
	}
	d := &directHost{
		t: t, s: s, key: client.ObjectKeyFromObject(h), action: actionTestSteps,
		clock: &testClock{now: time.Now().UTC().Truncate(time.Second)},
		audit: &audit.MemoryRecorder{}, events: events.NewFakeRecorder(1000),
	}
	d.m = stepsFake.machine(d.key)
	d.restart()
	return d
}

// restart makes a new host controller, as a meshi that came back.
func (d *directHost) restart() {
	c := d.c
	if c == nil {
		c = d.s.c
	}
	opts := Options{Clock: d.clock, Audit: d.audit, Cache: ispclient.New(d.s.c, ispclient.Options{}), Dial: d.dial}
	if d.options != nil {
		d.options(&opts)
	}
	d.r = &HostReconciler{Client: c, APIReader: d.s.c, Scheme: d.s.c.Scheme(), Recorder: d.events, Options: opts.withDefaults(nil)}
}

func (d *directHost) request(force bool) v1alpha1.OperationRequest {
	d.t.Helper()
	return d.s.requestOperation(d.t, d.key.Namespace, d.key.Name, d.action, force)
}

// reconcile calls the host controller once and returns its result; an
// error fails the test.
func (d *directHost) reconcile() ctrl.Result {
	d.t.Helper()
	res, err := d.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: d.key})
	if err != nil {
		d.t.Fatalf("reconcile: %v", err)
	}
	return res
}

// reconcileStopped calls the host controller once, which a side effect
// of the machine stops (its stop): meshi stops there.
func (d *directHost) reconcileStopped(at string) {
	d.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.m.set(func(m *fakeMachine) { m.stop[at], m.cancel = true, cancel })
	_, err := d.r.Reconcile(ctx, ctrl.Request{NamespacedName: d.key})
	d.m.set(func(m *fakeMachine) { m.cancel = nil })
	if !errors.Is(err, context.Canceled) {
		d.t.Fatalf("reconcile stopped at %s: %v", at, err)
	}
}

// next reconciles after the wait the last result asked for.
func (d *directHost) next(res ctrl.Result) ctrl.Result {
	d.t.Helper()
	d.clock.Add(res.RequeueAfter)
	return d.reconcile()
}

func (d *directHost) host() *v1alpha1.MeshiHost {
	d.t.Helper()
	h, err := d.s.getHost(d.key.Namespace, d.key.Name)
	if err != nil {
		d.t.Fatal(err)
	}
	return h
}

func (d *directHost) op() *v1alpha1.OperationStatus {
	d.t.Helper()
	op := d.host().Status.LastOperation
	if op == nil {
		d.t.Fatal("no last operation")
	}
	return op
}

// finish reconciles, each after the wait the last asked for, until the
// operation ended (at most n times); it returns the host.
func (d *directHost) finish(res ctrl.Result, n int) *v1alpha1.MeshiHost {
	d.t.Helper()
	for range n {
		if op := d.host().Status.LastOperation; op != nil && isFinal(op.State) {
			break
		}
		if res.RequeueAfter <= 0 {
			d.t.Fatalf("the operation %+v asks for no reconcile (%+v)", d.host().Status.LastOperation, res)
		}
		res = d.next(res)
	}
	h := d.host()
	if op := h.Status.LastOperation; op == nil || !isFinal(op.State) {
		d.t.Fatalf("the operation did not end: %+v", op)
	}
	return h
}

// atStep reconciles until the operation is at step.
func (d *directHost) atStep(res ctrl.Result, step string) ctrl.Result {
	d.t.Helper()
	for range 10 {
		if op := d.host().Status.LastOperation; op != nil && op.Step == step && op.State == v1alpha1.OperationRunning {
			return res
		}
		res = d.next(res)
	}
	d.t.Fatalf("the operation did not get to %s: %+v", step, d.host().Status.LastOperation)
	return res
}

func (d *directHost) annotate(value string) {
	d.t.Helper()
	d.s.annotateOperation(d.t, d.key.Namespace, d.key.Name, value)
}

func (d *directHost) removeRequest() {
	d.t.Helper()
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: d.key.Name}}
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:null}}}`, v1alpha1.AnnotationOperation)
	if err := d.s.c.Patch(context.Background(), h, client.RawPatch(types.MergePatchType, []byte(patch))); err != nil {
		d.t.Fatalf("removing the request: %v", err)
	}
}

func (d *directHost) archive() {
	d.t.Helper()
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: d.key.Name}}
	patch := fmt.Sprintf(`{"spec":{"archive":{"reason":"returned","archivedBy":"kubectl","archivedAt":%q}}}`, time.Now().UTC().Format(time.RFC3339))
	if err := d.s.c.Patch(context.Background(), h, client.RawPatch(types.MergePatchType, []byte(patch))); err != nil {
		d.t.Fatalf("archiving: %v", err)
	}
}

// setRecord changes the host's lastOperation as a meshi of another
// version, or one that stopped, may have left it.
func (d *directHost) setRecord(mutate func(op *v1alpha1.OperationStatus)) {
	d.t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		h := &v1alpha1.MeshiHost{}
		if err := d.s.c.Get(context.Background(), d.key, h); err != nil {
			return err
		}
		if h.Status.LastOperation == nil {
			h.Status.LastOperation = &v1alpha1.OperationStatus{}
		}
		mutate(h.Status.LastOperation)
		return d.s.c.Status().Update(context.Background(), h)
	})
	if err != nil {
		d.t.Fatalf("writing the record: %v", err)
	}
}

func (d *directHost) deleteAccount() {
	d.t.Helper()
	acct, err := d.s.getAccount(d.key.Namespace, "steps")
	if err != nil {
		d.t.Fatal(err)
	}
	if err := d.s.c.Delete(context.Background(), acct); err != nil {
		d.t.Fatal(err)
	}
}

func (d *directHost) setPaused(paused bool) {
	d.t.Helper()
	d.s.changeAccount(d.t, d.key.Namespace, "steps", func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = paused })
}

// stepsSecret is the account's password: it must show nowhere.
const stepsSecret = "robot-password-planted-0451"

// expectEnd checks how the operation ended: its state and message, its
// history entry, its event and its one audit event; and that none of
// them, nor the host, holds the account's password.
func (d *directHost) expectEnd(h *v1alpha1.MeshiHost, req v1alpha1.OperationRequest, state v1alpha1.OperationState, msg, auditEvent, cleanup string) {
	d.t.Helper()
	op := h.Status.LastOperation
	if op.ID != req.ID || op.State != state || op.Message != msg {
		d.t.Errorf("ended %s %q, want %s %q", op.State, op.Message, state, msg)
	}
	if op.StepStartedAt != nil || op.Checkpoint != "" || op.Progress != "" || op.FinishedAt == nil || op.StartedAt == nil {
		d.t.Errorf("record of the end: %+v", op)
	}
	if _, ok := h.Annotations[v1alpha1.AnnotationOperation]; ok {
		d.t.Errorf("the request is still there: %v", h.Annotations)
	}
	var e v1alpha1.HistoryEntry
	for _, entry := range h.Status.History {
		if entry.OperationID == req.ID {
			e = entry
		}
	}
	if e.Type != v1alpha1.HistoryOperation || e.Action != d.action || e.State != string(state) || e.OperationID != req.ID || e.By != "admin" || e.Message != truncate(msg, maxHistoryMessage) {
		d.t.Errorf("history entry %+v", e)
	}
	reason := EventOperationFailed
	if state == v1alpha1.OperationSucceeded {
		reason = EventOperationSucceeded
	}
	evs := drain(d.events)
	d.seen = append(d.seen, evs...)
	if !slices.ContainsFunc(evs, func(e string) bool { return strings.Contains(e, " "+reason+" ") }) {
		d.t.Errorf("events %q lack %s", evs, reason)
	}
	got := d.audit.Events()
	if b, err := json.Marshal([]any{h, evs, got}); err != nil || strings.Contains(string(b), stepsSecret) {
		d.t.Errorf("the account's password shows in the host, its events or the audit log (%v)", err)
	}
	if len(got) != 1 {
		d.t.Fatalf("audit events %+v, want one", got)
	}
	a := got[0]
	if a.Event != auditEvent || a.Actor != audit.SystemActor("host-controller") || a.Actor.Kind != audit.KindSystem ||
		a.Target == nil || *a.Target != (audit.Target{Kind: "MeshiHost", Namespace: d.key.Namespace, Name: d.key.Name}) ||
		a.Source != (audit.Source{}) || a.RequestID != "" {
		d.t.Errorf("audit event %+v", a)
	}
	want := map[string]string{"action": d.action, "operationID": req.ID, "requestedBy": "admin", "force": fmt.Sprint(req.Force),
		"message": cutRunes(msg, 256), "step": op.Step, "cleanup": cleanup}
	for k, v := range want {
		if a.Details[k] != v {
			d.t.Errorf("audit details[%s] = %q, want %q", k, a.Details[k], v)
		}
	}
	if (a.Outcome == audit.Success) != (state == v1alpha1.OperationSucceeded) {
		d.t.Errorf("audit outcome %s", a.Outcome)
	}
}

func (d *directHost) expectEffects(want ...string) {
	d.t.Helper()
	st := d.m.get()
	if !slices.Equal(st.effects, want) {
		d.t.Errorf("side effects %q, want %q", st.effects, want)
	}
	if len(st.violations) > 0 {
		d.t.Errorf("side effects without their record before them: %q", st.violations)
	}
}

// TestStepsRun runs test-steps from its start to its end: one step a
// reconcile, each start recorded before its side effect, a second
// between the steps, the wait as long as it waits, the record of each
// step, and the end recorded as any operation's.
func TestStepsRun(t *testing.T) {
	s := needSuite(t)
	d := s.stepsHost(t, true, nil)
	d.m.set(func(m *fakeMachine) { m.waitFor = 3 * time.Minute })
	req := d.request(true)
	started := d.clock.Now()

	res := d.reconcile()
	op := d.op()
	if res != (ctrl.Result{RequeueAfter: time.Second}) || op.State != v1alpha1.OperationRunning || op.Step != "wait" ||
		!slices.Equal(op.Started, []string{"arm"}) || op.StepStartedAt != nil || op.Progress != "armed" || op.Checkpoint != `{"arm":"done"}` ||
		!op.Force || op.StartedAt == nil || !op.StartedAt.Time.Equal(started) {
		t.Fatalf("after arm: %+v, %+v", res, op)
	}
	if evs := drain(d.events); !hasEvent(evs, "Normal "+EventOperationStarted+" test-steps requested by admin") {
		t.Errorf("events %q", evs)
	}

	res = d.next(res)
	op = d.op()
	if res != (ctrl.Result{RequeueAfter: 3 * time.Minute}) || op.Step != "wait" || op.StepStartedAt == nil ||
		!slices.Equal(op.Started, []string{"arm", "wait"}) || !strings.HasPrefix(op.Progress, "waiting until ") {
		t.Fatalf("waiting: %+v, %+v", res, op)
	}

	res = d.next(res)
	if op = d.op(); res != (ctrl.Result{RequeueAfter: time.Second}) || op.Step != "copy" || op.StepStartedAt != nil || op.Progress != "waited" {
		t.Fatalf("after the wait: %+v, %+v", res, op)
	}
	res = d.next(res)
	if op = d.op(); op.Step != "boot" || op.Progress != "copied" || op.Checkpoint != `{"copy":["copy-1","copy-2"]}` {
		t.Fatalf("after copy: %+v", op)
	}
	res = d.next(res)
	if res != (ctrl.Result{}) {
		t.Errorf("after the end: %+v", res)
	}
	h := d.host()
	d.expectEnd(h, req, v1alpha1.OperationSucceeded, "test-steps done", audit.OperationSucceeded, "none")
	op = h.Status.LastOperation
	if op.Step != "boot" || !slices.Equal(op.Started, []string{"arm", "wait", "copy", "boot"}) || op.Cleanup != nil || h.Status.Power != v1alpha1.PowerOn {
		t.Errorf("the end: %+v, power %s", op, h.Status.Power)
	}
	d.expectEffects("arm", "copy-1", "copy-2", "boot")
	// progress is written with the step's own writes only: each side
	// effect found its record's line
	if p := d.m.get().progress; p["arm"] != "arming" || p["copy-1"] != "copying copy-1" || p["copy-2"] != "copying copy-2" || p["boot"] != "booting" {
		t.Errorf("progress at the side effects: %v", p)
	}
	if _, ok := d.audit.Events()[0].Details["params"]; ok {
		t.Errorf("audit details %v have params", d.audit.Events()[0].Details)
	}
}

// TestStepsResume stops meshi in the middle of each step and has a new
// host controller go on, as after a restart: by each step's resume rule.
func TestStepsResume(t *testing.T) {
	s := needSuite(t)

	t.Run("Check, done", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		d.request(false)
		d.reconcileStopped("arm:after")
		if op := d.op(); op.Step != "arm" || op.StepStartedAt == nil || op.State != v1alpha1.OperationRunning {
			t.Fatalf("stopped: %+v", op)
		}
		d.restart()
		res := d.reconcile()
		if op := d.op(); op.Step != "wait" || op.Progress != "armed, as the check says" {
			t.Fatalf("resumed: %+v", op)
		}
		d.finish(res, 10)
		d.expectEffects("arm", "copy-1", "copy-2", "boot")
		if runs := d.m.get().runs; runs["arm"] != 1 || runs["arm-check"] != 1 {
			t.Errorf("runs %v", runs)
		}
	})

	t.Run("Check, not done", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		d.request(false)
		d.reconcileStopped("arm:before")
		d.restart()
		d.finish(d.reconcile(), 10)
		d.expectEffects("arm", "copy-1", "copy-2", "boot")
		if runs := d.m.get().runs; runs["arm"] != 2 || runs["arm-check"] != 1 {
			t.Errorf("runs %v", runs)
		}
	})

	t.Run("Check, cannot tell", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		unknown := checkUnknown
		d.m.set(func(m *fakeMachine) { m.armCheck = &unknown })
		req := d.request(false)
		d.reconcileStopped("arm:after")
		d.restart()
		res := d.reconcile()
		op := d.op()
		if op.State != v1alpha1.OperationRunning || op.Cleanup == nil || op.Cleanup.Reason != v1alpha1.CleanupInterrupted ||
			!slices.Equal(op.Cleanup.Steps, []string{"disarm", "release"}) || op.Step != "disarm" || op.Cleanup.StartedAt == nil {
			t.Fatalf("interrupted: %+v %+v", op, op.Cleanup)
		}
		h := d.finish(res, 10)
		d.expectEnd(h, req, v1alpha1.OperationFailed,
			"interrupted: meshi stopped during arm of test-steps, after it may have reached the ISP, and its check cannot tell whether it went through; cleanup: done",
			audit.OperationFailed, "done")
		d.expectEffects("arm", "disarm", "release")
	})

	t.Run("Repeat", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		d.m.set(func(m *fakeMachine) { m.waitFor = 3 * time.Minute })
		d.request(false)
		res := d.reconcile()
		res = d.next(res) // wait starts: 3 minutes
		if res.RequeueAfter != 3*time.Minute {
			t.Fatalf("wait: %+v", res)
		}
		d.restart()
		d.clock.Add(time.Minute)
		res = d.reconcile()
		if op := d.op(); res != (ctrl.Result{RequeueAfter: 2 * time.Minute}) || op.Step != "wait" {
			t.Fatalf("resumed wait: %+v, %+v", res, op)
		}
		d.finish(res, 10)
		d.expectEffects("arm", "copy-1", "copy-2", "boot")
	})

	t.Run("Own", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		d.request(false)
		res := d.atStep(d.reconcile(), "copy")
		d.clock.Add(res.RequeueAfter)
		d.reconcileStopped("copy-1:after")
		d.restart()
		d.finish(d.reconcile(), 10)
		d.expectEffects("arm", "copy-1", "copy-2", "boot")
		if runs := d.m.get().runs; runs["copy"] != 2 {
			t.Errorf("runs %v", runs)
		}
	})

	t.Run("None", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		req := d.request(false)
		res := d.atStep(d.reconcile(), "boot")
		d.clock.Add(res.RequeueAfter)
		d.reconcileStopped("boot:before")
		d.restart()
		res = d.reconcile()
		// copy started: the cleanup no longer disarms
		if op := d.op(); op.Cleanup == nil || op.Cleanup.Reason != v1alpha1.CleanupInterrupted || !slices.Equal(op.Cleanup.Steps, []string{"release"}) {
			t.Fatalf("interrupted: %+v", op)
		}
		h := d.finish(res, 10)
		d.expectEnd(h, req, v1alpha1.OperationFailed,
			"interrupted: meshi stopped during boot of test-steps, after it may have reached the ISP; cleanup: done", audit.OperationFailed, "done")
		d.expectEffects("arm", "copy-1", "copy-2", "release")
	})
}

// TestStepsLookAgain: a wait measures against the time in its
// checkpoint; a reconcile that comes early (any annotation change) runs
// the step, which looks again for what is left.
func TestStepsLookAgain(t *testing.T) {
	s := needSuite(t)
	d := s.stepsHost(t, true, nil)
	d.m.set(func(m *fakeMachine) { m.waitFor = 5 * time.Minute })
	d.request(false)
	res := d.next(d.reconcile())
	if res.RequeueAfter != 5*time.Minute {
		t.Fatalf("wait: %+v", res)
	}
	d.clock.Add(2 * time.Minute)
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: d.key.Name}}
	if err := s.c.Patch(context.Background(), h, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"example.com/note":"rack 12"}}}`))); err != nil {
		t.Fatal(err)
	}
	res = d.reconcile()
	if op := d.op(); res != (ctrl.Result{RequeueAfter: 3 * time.Minute}) || op.Step != "wait" {
		t.Fatalf("early reconcile: %+v, %+v", res, op)
	}
	d.clock.Add(2 * time.Minute)
	if res = d.reconcile(); res.RequeueAfter != time.Minute || d.op().Step != "wait" {
		t.Fatalf("still early: %+v", res)
	}
	if res = d.next(res); d.op().Step != "copy" {
		t.Fatalf("after the wait: %+v, %+v", res, d.op())
	}
	if runs := d.m.get().runs; runs["wait"] != 4 {
		t.Errorf("runs %v", runs)
	}
}

// TestStepsCancel: a request removed or replaced while the operation
// runs ends its forward steps as Cancelled, before the next step or at
// the record of the next side effect, and the cleanup runs; a request
// that replaced it waits untouched, and runs once the cleanup ended.
func TestStepsCancel(t *testing.T) {
	s := needSuite(t)

	t.Run("removed", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		d.m.set(func(m *fakeMachine) { m.waitFor = time.Hour })
		req := d.request(false)
		d.next(d.reconcile())
		d.removeRequest()
		res := d.reconcile()
		if op := d.op(); op.Cleanup == nil || op.Cleanup.Reason != v1alpha1.CleanupCancelled || op.Step != "disarm" || op.State != v1alpha1.OperationRunning {
			t.Fatalf("cancelled: %+v", op)
		}
		h := d.finish(res, 10)
		d.expectEnd(h, req, v1alpha1.OperationFailed, "cancelled: the request was removed while test-steps ran; cleanup: done", audit.OperationCancelled, "done")
		d.expectEffects("arm", "disarm", "release")
	})

	t.Run("removed before the record", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		req := d.request(false)
		d.m.set(func(m *fakeMachine) { m.beforeRecord["arm"] = d.removeRequest })
		res := d.reconcile()
		if op := d.op(); res != (ctrl.Result{RequeueAfter: time.Second}) || op.StepStartedAt != nil || len(op.Started) != 0 {
			t.Fatalf("the record gave up: %+v, %+v", res, op)
		}
		h := d.finish(res, 5)
		// nothing started: nothing to clean up
		d.expectEnd(h, req, v1alpha1.OperationFailed, "cancelled: the request was removed while test-steps ran; cleanup: done", audit.OperationCancelled, "done")
		d.expectEffects()
	})

	t.Run("replaced", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		first := d.request(false)
		res := d.atStep(d.reconcile(), "copy")
		second := v1alpha1.OperationRequest{ID: newOperationID(), Action: actionTestSteps, RequestedBy: "admin", RequestedAt: time.Now().UTC()}
		d.m.set(func(m *fakeMachine) { m.beforeRecord["copy-2"] = func() { d.annotate(second.String()) } })
		res = d.next(res)
		if op := d.op(); op.ID != first.ID || op.Step != "copy" || res.RequeueAfter != time.Second {
			t.Fatalf("the record gave up: %+v, %+v", res, op)
		}
		for range 10 {
			if op := d.op(); op.ID != first.ID || isFinal(op.State) {
				break
			}
			res = d.next(res)
			if v := d.host().Annotations[v1alpha1.AnnotationOperation]; v != second.String() {
				t.Fatalf("the waiting request became %q", v)
			}
		}
		h := d.host()
		var ended *v1alpha1.HistoryEntry
		for i := range h.Status.History {
			if e := &h.Status.History[i]; e.OperationID == first.ID {
				ended = e
			}
		}
		want := "cancelled: the request was replaced by request " + second.ID + " while test-steps ran; cleanup: done"
		if ended == nil || ended.State != string(v1alpha1.OperationFailed) || ended.Message != want {
			t.Fatalf("the first operation's entry %+v, want %q", ended, want)
		}
		if res != (ctrl.Result{RequeueAfter: time.Second}) {
			t.Errorf("after the cleanup, with a request waiting: %+v", res)
		}
		// copy started: release only; copy-2 never happened
		d.expectEffects("arm", "copy-1", "release")
		if evs := d.audit.Named(audit.OperationCancelled); len(evs) != 1 || evs[0].Details["operationID"] != first.ID {
			t.Errorf("audit %+v", evs)
		}
		// the second runs now
		h = d.finish(d.next(res), 10)
		if op := h.Status.LastOperation; op.ID != second.ID || op.State != v1alpha1.OperationSucceeded {
			t.Errorf("the second operation: %+v", op)
		}
	})
}

// TestStepsArchived: a host archived with kubectl while the operation
// runs ends its forward steps as Archived, and the cleanup runs.
func TestStepsArchived(t *testing.T) {
	s := needSuite(t)
	d := s.stepsHost(t, true, nil)
	d.m.set(func(m *fakeMachine) { m.waitFor = time.Hour })
	req := d.request(false)
	d.next(d.reconcile())
	d.archive()
	h := d.finish(d.reconcile(), 10)
	d.expectEnd(h, req, v1alpha1.OperationFailed, "archived: the host was archived while test-steps ran; cleanup: done", audit.OperationFailed, "done")
	if h.Status.LastOperation.Cleanup.Reason != v1alpha1.CleanupArchived || h.Status.Phase != v1alpha1.HostArchived {
		t.Errorf("%+v, phase %s", h.Status.LastOperation.Cleanup, h.Status.Phase)
	}
	d.expectEffects("arm", "disarm", "release")

	// archived as a step records the start of its side effect
	d = s.stepsHost(t, true, nil)
	req = d.request(false)
	res := d.atStep(d.reconcile(), "copy")
	d.m.set(func(m *fakeMachine) { m.beforeRecord["copy-1"] = d.archive })
	h = d.finish(d.next(res), 10)
	d.expectEnd(h, req, v1alpha1.OperationFailed, "archived: the host was archived while test-steps ran; cleanup: done", audit.OperationFailed, "done")
	d.expectEffects("arm", "disarm", "release")
}

// TestStepsRateLimit: a step the provider refused for its rate limit
// waits RateLimitDelay, Running, with its startedAt; its start is no
// longer recorded, so it runs again from its start. The deadline counts
// meanwhile.
func TestStepsRateLimit(t *testing.T) {
	s := needSuite(t)
	d := s.stepsHost(t, true, nil)
	d.m.set(func(m *fakeMachine) { m.rateLimited["arm"] = 1 })
	req := d.request(false)
	started := d.clock.Now()
	res := d.reconcile()
	op := d.op()
	if res != (ctrl.Result{RequeueAfter: RateLimitDelay}) || op.State != v1alpha1.OperationRunning || op.Step != "arm" || op.StepStartedAt != nil ||
		op.Progress != "arm hit the provider's rate limit; it runs again in 5m0s" || !op.StartedAt.Time.Equal(started) {
		t.Fatalf("rate limited: %+v, %+v", res, op)
	}
	if evs := drain(d.events); !hasEvent(evs, "Normal "+EventOperationWaiting+" test-steps waits: arm hit the provider's rate limit") {
		t.Errorf("events %q", evs)
	}
	res = d.next(res)
	if op = d.op(); op.Step != "wait" || !op.StartedAt.Time.Equal(started) {
		t.Fatalf("after the wait: %+v", op)
	}
	if runs := d.m.get().runs; runs["arm"] != 2 || runs["arm-check"] != 0 {
		t.Errorf("runs %v", runs)
	}
	d.finish(res, 10)
	d.expectEffects("arm", "copy-1", "copy-2", "boot")
	if op := d.op(); op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
		t.Errorf("%+v", op)
	}

	// refused again and again: the deadline ends it, and the message says why
	d = s.stepsHost(t, true, nil)
	d.m.set(func(m *fakeMachine) { m.rateLimited["arm"] = 5 })
	req = d.request(false)
	res = d.reconcile()
	res = d.next(res)
	if res.RequeueAfter != RateLimitDelay {
		t.Fatalf("second refusal: %+v", res)
	}
	h := d.finish(res, 10)
	d.expectEnd(h, req, v1alpha1.OperationFailed, "test-steps did not finish within 10m0s: the ISP takes no more requests for now, for its rate limit; cleanup: done", audit.OperationFailed, "done")
	if c := h.Status.LastOperation.Cleanup; c == nil || c.Reason != v1alpha1.CleanupTimedOut {
		t.Errorf("cleanup %+v", c)
	}
	d.expectEffects("disarm", "release")
}

// TestStepsLimits: a step over its limit, and the operation over its
// deadline, end the forward steps as TimedOut.
func TestStepsLimits(t *testing.T) {
	s := needSuite(t)
	d := s.stepsHost(t, true, nil)
	d.m.set(func(m *fakeMachine) { m.block = "boot" })
	req := d.request(false)
	res := d.atStep(d.reconcile(), "boot")
	h := d.finish(res, 10)
	d.expectEnd(h, req, v1alpha1.OperationFailed, "boot of test-steps did not finish within 2s: context deadline exceeded; cleanup: done", audit.OperationFailed, "done")
	if c := h.Status.LastOperation.Cleanup; c == nil || c.Reason != v1alpha1.CleanupTimedOut || !slices.Equal(c.Steps, []string{"release"}) {
		t.Errorf("cleanup %+v", c)
	}

	d = s.stepsHost(t, true, nil)
	d.m.set(func(m *fakeMachine) { m.waitFor = time.Hour })
	req = d.request(false)
	d.next(d.reconcile())
	d.clock.Add(10 * time.Minute)
	h = d.finish(d.reconcile(), 10)
	d.expectEnd(h, req, v1alpha1.OperationFailed, "test-steps did not finish within 10m0s; cleanup: done", audit.OperationFailed, "done")
	d.expectEffects("arm", "disarm", "release")
}

// TestStepsCleanup: a failed step ends the forward steps; the cleanup
// runs the steps the record says, a step that started may end an
// earlier one's cleanup, a cleanup step that fails runs again after a
// minute until CleanupTimeout, and a gone account ends it at once.
func TestStepsCleanup(t *testing.T) {
	s := needSuite(t)

	t.Run("failed at arm", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		d.m.set(func(m *fakeMachine) { m.fail["arm"] = errors.New("the test machine is broken") })
		req := d.request(false)
		res := d.reconcile()
		if op := d.op(); op.Cleanup == nil || op.Cleanup.Reason != v1alpha1.CleanupFailed || op.Cleanup.Message != "arm of test-steps failed: the test machine is broken" {
			t.Fatalf("failed: %+v", op)
		}
		h := d.finish(res, 10)
		d.expectEnd(h, req, v1alpha1.OperationFailed, "arm of test-steps failed: the test machine is broken; cleanup: done", audit.OperationFailed, "done")
		d.expectEffects("disarm", "release")
	})

	t.Run("failed at copy", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		d.m.set(func(m *fakeMachine) { m.fail["copy-2"] = errors.New("disk full") })
		req := d.request(false)
		h := d.finish(d.reconcile(), 10)
		d.expectEnd(h, req, v1alpha1.OperationFailed, "copy of test-steps failed: disk full; cleanup: done", audit.OperationFailed, "done")
		// copy ended arm's cleanup
		d.expectEffects("arm", "copy-1", "release")
	})

	t.Run("retried until it passes", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		d.m.set(func(m *fakeMachine) { m.fail["arm"] = errors.New("broken"); m.releaseRefused = true })
		req := d.request(false)
		res := d.atStep(d.reconcile(), "release")
		res = d.next(res)
		op := d.op()
		if res != (ctrl.Result{RequeueAfter: CleanupRetry}) || op.StepStartedAt == nil ||
			op.Progress != "release failed: the test machine refuses the release; it runs again in 1m0s" {
			t.Fatalf("release failed: %+v, %+v", res, op)
		}
		res = d.next(res)
		d.m.set(func(m *fakeMachine) { m.releaseRefused = false })
		h := d.finish(res, 5)
		d.expectEnd(h, req, v1alpha1.OperationFailed, "arm of test-steps failed: broken; cleanup: done", audit.OperationFailed, "done")
		if runs := d.m.get().runs; runs["release"] != 3 {
			t.Errorf("runs %v", runs)
		}
	})

	t.Run("until CleanupTimeout", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		d.m.set(func(m *fakeMachine) { m.fail["arm"] = errors.New("broken"); m.releaseRefused = true })
		req := d.request(false)
		h := d.finish(d.reconcile(), 40)
		d.expectEnd(h, req, v1alpha1.OperationFailed,
			"arm of test-steps failed: broken; cleanup did not finish at release (the cleanup did not finish within 30m0s): "+leavesRelease+"; see troubleshooting",
			audit.OperationFailed, "did not finish at release")
		if runs := d.m.get().runs; runs["release"] < 29 || runs["release"] > 31 {
			t.Errorf("runs %v", runs)
		}
	})

	t.Run("account deleted", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		d.m.set(func(m *fakeMachine) { m.fail["arm"] = errors.New("broken"); m.releaseRefused = true })
		req := d.request(false)
		res := d.atStep(d.reconcile(), "release")
		res = d.next(res)
		d.deleteAccount()
		h := d.finish(res, 3)
		d.expectEnd(h, req, v1alpha1.OperationFailed,
			fmt.Sprintf("arm of test-steps failed: broken; cleanup did not finish at release (meshiaccount %s/steps does not exist): %s; see troubleshooting", d.key.Namespace, leavesRelease),
			audit.OperationFailed, "did not finish at release")
	})
}

// TestStepsCannotGoOn: the forward steps end, and the cleanup runs, when
// the record names a step the action no longer has, when a step that
// cannot be resumed looks again, and when the account is gone; an
// operation whose action no longer runs in steps ends at once.
func TestStepsCannotGoOn(t *testing.T) {
	s := needSuite(t)

	t.Run("a step the action lacks", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		req := d.request(false)
		started := metav1.NewTime(d.clock.Now())
		d.setRecord(func(op *v1alpha1.OperationStatus) {
			*op = v1alpha1.OperationStatus{
				ID: req.ID, Action: actionTestSteps, State: v1alpha1.OperationRunning, RequestedBy: req.RequestedBy,
				StartedAt: &started, Step: "gone", StepStartedAt: &started, Started: []string{"arm"},
			}
		})
		res := d.reconcile()
		op := d.op()
		if op.State != v1alpha1.OperationRunning || op.Cleanup == nil || op.Cleanup.Reason != v1alpha1.CleanupInterrupted ||
			!slices.Equal(op.Cleanup.Steps, []string{"disarm", "release"}) || op.Step != "disarm" {
			t.Fatalf("interrupted: %+v %+v", op, op.Cleanup)
		}
		h := d.finish(res, 10)
		d.expectEnd(h, req, v1alpha1.OperationFailed,
			"interrupted: test-steps has no step gone now (meshi changed while it ran); cleanup: done", audit.OperationFailed, "done")
		d.expectEffects("disarm", "release")
	})

	t.Run("a step that cannot be resumed looks again", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		d.m.set(func(m *fakeMachine) { m.bootAgain = true })
		req := d.request(false)
		h := d.finish(d.reconcile(), 10)
		d.expectEnd(h, req, v1alpha1.OperationFailed,
			"boot of test-steps looked again, which a step that cannot be resumed may not; cleanup: done", audit.OperationFailed, "done")
		if c := h.Status.LastOperation.Cleanup; c == nil || c.Reason != v1alpha1.CleanupFailed || !slices.Equal(c.Steps, []string{"release"}) {
			t.Errorf("cleanup %+v", c)
		}
		d.expectEffects("arm", "copy-1", "copy-2", "release")
	})

	t.Run("account deleted at a forward step", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		d.m.set(func(m *fakeMachine) { m.waitFor = time.Hour })
		req := d.request(false)
		res := d.next(d.reconcile())
		if op := d.op(); op.Step != "wait" || op.StepStartedAt == nil {
			t.Fatalf("at wait: %+v", op)
		}
		d.deleteAccount()
		res = d.reconcile()
		op := d.op()
		gone := fmt.Sprintf("meshiaccount %s/steps does not exist", d.key.Namespace)
		if op.Cleanup == nil || op.Cleanup.Reason != v1alpha1.CleanupFailed || op.Cleanup.Message != gone || op.Step != "disarm" {
			t.Fatalf("the forward steps: %+v %+v", op, op.Cleanup)
		}
		h := d.finish(res, 3)
		d.expectEnd(h, req, v1alpha1.OperationFailed,
			fmt.Sprintf("%s; cleanup did not finish at disarm (%s): %s; see troubleshooting", gone, gone, leavesDisarm),
			audit.OperationFailed, "did not finish at disarm")
		d.expectEffects("arm")
	})

	t.Run("an action no longer of several steps", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		req := d.s.requestOperation(t, d.key.Namespace, d.key.Name, v1alpha1.ActionRefresh, false)
		started := metav1.NewTime(d.clock.Now())
		d.setRecord(func(op *v1alpha1.OperationStatus) {
			*op = v1alpha1.OperationStatus{
				ID: req.ID, Action: req.Action, State: v1alpha1.OperationRunning, RequestedBy: req.RequestedBy,
				StartedAt: &started, Step: "describe", StepStartedAt: &started, Started: []string{"describe"},
			}
		})
		if res := d.reconcile(); res != (ctrl.Result{}) {
			t.Errorf("after the end: %+v", res)
		}
		h := d.host()
		op := h.Status.LastOperation
		want := "interrupted: meshi stopped during describe of refresh, and refresh is no action of several steps now; check the server"
		if op.ID != req.ID || op.State != v1alpha1.OperationFailed || op.Message != want || op.StepStartedAt != nil || op.FinishedAt == nil {
			t.Errorf("ended %+v, want Failed %q", op, want)
		}
		if _, ok := h.Annotations[v1alpha1.AnnotationOperation]; ok {
			t.Errorf("the request is still there: %v", h.Annotations)
		}
		if got := d.audit.Events(); len(got) != 1 || got[0].Event != audit.OperationFailed || got[0].Details["cleanup"] != "unknown action" ||
			got[0].Details["step"] != "describe" || got[0].Details["operationID"] != req.ID {
			t.Errorf("audit events %+v", got)
		}
		d.expectEffects()
	})
}

// TestStepsPaused: a paused account holds back an operation that has not
// started; one that started goes on to its end.
func TestStepsPaused(t *testing.T) {
	s := needSuite(t)
	d := s.stepsHost(t, true, func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true })
	req := d.request(false)
	res := d.reconcile()
	if op := d.op(); res != (ctrl.Result{RequeueAfter: PausedRequeue}) || op.State != v1alpha1.OperationPending || op.Step != "" || !strings.Contains(op.Message, "paused") {
		t.Fatalf("paused: %+v, %+v", res, op)
	}
	d.expectEffects()
	d.setPaused(false)
	res = d.reconcile()
	if op := d.op(); op.State != v1alpha1.OperationRunning || op.Step != "wait" {
		t.Fatalf("resumed: %+v", op)
	}

	d.setPaused(true)
	h := d.finish(res, 10)
	if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
		t.Errorf("paused after the start: %+v", op)
	}
	d.expectEffects("arm", "copy-1", "copy-2", "boot")
}

// TestStepsCheckpointBound: a checkpoint larger than 64 KiB is not
// written: the operation fails, and the API server would refuse it too.
func TestStepsCheckpointBound(t *testing.T) {
	s := needSuite(t)
	d := s.stepsHost(t, true, nil)
	d.m.set(func(m *fakeMachine) { m.hugeCheckpoint = true })
	req := d.request(false)
	h := d.finish(d.reconcile(), 10)
	d.expectEnd(h, req, v1alpha1.OperationFailed, "the checkpoint of copy is larger than 64 KiB; cleanup: done", audit.OperationFailed, "done")
	// copy's start was not recorded: arm's cleanup runs
	d.expectEffects("arm", "disarm", "release")

	h.Status.LastOperation.Checkpoint = strings.Repeat("x", MaxCheckpoint+1)
	if err := s.c.Status().Update(context.Background(), h); err == nil || !strings.Contains(err.Error(), "checkpoint") {
		t.Errorf("a checkpoint over 64 KiB was written: %v", err)
	}
}

// TestStepsThroughTheManager runs test-steps under the suite's manager:
// a request removed with kubectl stops the operation after its step
// under way and cleans up; one replaced runs after the cleanup of the
// one it replaced.
func TestStepsThroughTheManager(t *testing.T) {
	s := needSuite(t)
	d := s.stepsHost(t, false, nil)
	ns, name := d.key.Namespace, d.key.Name
	d.m.set(func(m *fakeMachine) { m.waitFor = time.Hour })
	atWait := func(id string) {
		t.Helper()
		s.waitHost(t, ns, name, "at wait", func(h *v1alpha1.MeshiHost) error {
			if op := h.Status.LastOperation; op == nil || op.ID != id || op.Step != "wait" || op.StepStartedAt == nil {
				return fmt.Errorf("last operation %+v", op)
			}
			return nil
		})
	}

	req := s.requestOperation(t, ns, name, actionTestSteps, false)
	atWait(req.ID)
	d.removeRequest()
	h := s.waitHost(t, ns, name, "cancelled", func(h *v1alpha1.MeshiHost) error {
		if op := h.Status.LastOperation; op == nil || op.ID != req.ID || !isFinal(op.State) {
			return fmt.Errorf("last operation %+v", op)
		}
		return nil
	})
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || op.Message != "cancelled: the request was removed while test-steps ran; cleanup: done" {
		t.Errorf("cancelled: %+v", op)
	}
	d.expectEffects("arm", "disarm", "release")
	s.waitEvent(t, ns, name, EventOperationFailed)
	eventually(t, "the audit event", func() error {
		for _, e := range s.audit.Named(audit.OperationCancelled) {
			if e.Target != nil && e.Target.Namespace == ns && e.Details["operationID"] == req.ID {
				return nil
			}
		}
		return errors.New("no operation.cancelled")
	})

	first := s.requestOperation(t, ns, name, actionTestSteps, false)
	atWait(first.ID)
	d.m.set(func(m *fakeMachine) { m.waitFor = 0 })
	second := s.requestOperation(t, ns, name, actionTestSteps, false)
	h = s.waitOperation(t, ns, name, second)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Errorf("the second: %+v", op)
	}
	var states []string
	for _, e := range h.Status.History {
		if e.Type == v1alpha1.HistoryOperation {
			states = append(states, e.OperationID+" "+e.State)
		}
	}
	if want := []string{req.ID + " Failed", first.ID + " Failed", second.ID + " Succeeded"}; !slices.Equal(states, want) {
		t.Errorf("history %q, want %q", states, want)
	}
}
