// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	umpdisks "github.com/ofzhur/ump/pkg/disks"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/testenv"
)

// The machine that the recorded answers of the hardware scripts come
// from, and those of the recorded looks.
const (
	machineHardware = "a1b2c3d4-0000-1000-8000-d05099000001"
	machineData     = "3f2504e0-4f89-41d3-9a0c-0305e82c3301"
	machineSystem   = "9d3c1c52-0f57-4c0f-8f2e-5a4d7e0c9a11"
)

// ofMachine is a recorded look at the machine that the hardware scripts'
// answers come from.
func ofMachine(recording string) string {
	return strings.NewReplacer(machineData, machineHardware, machineSystem, machineHardware).Replace(recording)
}

// lookHost is a host whose server a real SSH server stands in for. The
// test calls the host controller itself (directHost).
type lookHost struct {
	*directHost
	sshd  *inspecttest.Server
	cloud *fakehetzner.Cloud

	mu sync.Mutex
	// afterSurvey is called after a survey was written, beforeHost before
	// a write of the host's status, with the write's context.
	afterSurvey func()
	beforeHost  func(*v1alpha1.MeshiHost)
}

// lookHost makes an account with inspection settings and a host of it,
// Available, whose server answers with the hardware script's recording.
func (s *testSuite) lookHost(t *testing.T) *lookHost {
	t.Helper()
	ctx := context.Background()
	ns := s.namespace(t)
	d := &lookHost{sshd: startSSH(t, inspecttest.AcquireAMDRyzenNVMe), cloud: fakehetzner.NewDefaultCloud(stepsSecret)}
	d.sshd.SetDisks(ofMachine(inspecttest.DisksData))
	s.secret(t, ns, "disks-credentials", map[string]string{"token": stepsSecret, "url": newServer(t, d.cloud)})
	s.secret(t, ns, "disks-ssh", map[string]string{v1alpha1.SSHPrivateKey: string(d.sshd.ClientKeyPEM)})
	s.account(t, ns, "disks", cloudType, "disks-credentials", func(a *v1alpha1.MeshiAccount) {
		a.Labels = map[string]string{labelDirect: "true"}
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "disks-ssh"}, User: "root", Port: int32(d.sshd.Port)}
	})
	d.directHost = &directHost{
		t: t, s: s, key: types.NamespacedName{Namespace: ns, Name: "disks-" + strconv.Itoa(fakehetzner.CloudWebFSN)},
		clock: &testClock{now: time.Now().UTC().Truncate(time.Second)},
		audit: &audit.MemoryRecorder{}, events: events.NewFakeRecorder(1000),
	}
	d.c = interceptor.NewClient(s.c.(client.WithWatch), interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			d.mu.Lock()
			after, before := d.afterSurvey, d.beforeHost
			d.mu.Unlock()
			if h, ok := obj.(*v1alpha1.MeshiHost); ok && before != nil {
				before(h)
			}
			err := c.SubResource(sub).Patch(ctx, obj, patch, opts...)
			if _, ok := obj.(*v1alpha1.MeshiHostDisks); ok && err == nil && after != nil {
				after()
			}
			return err
		},
	})
	d.restart()
	d.makeHost(ctx)
	return d
}

// makeHost creates the host, listed and Available.
func (d *lookHost) makeHost(ctx context.Context) {
	d.t.Helper()
	h := &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: d.key.Name, Labels: map[string]string{labelDirect: "true"}},
		Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "disks"}, ServerID: strconv.Itoa(fakehetzner.CloudWebFSN)},
	}
	if err := d.s.c.Create(ctx, h); err != nil {
		d.t.Fatalf("creating the host: %v", err)
	}
	seen := metav1.NewTime(d.clock.Now().Add(-time.Hour))
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := d.s.c.Get(ctx, d.key, h); err != nil {
			return err
		}
		h.Status = v1alpha1.MeshiHostStatus{
			Phase: v1alpha1.HostAvailable, FirstSeen: &seen, LastSeen: &seen, DetailsUpdated: &seen, Power: v1alpha1.PowerOn,
			Addresses:  v1alpha1.HostAddresses{IPv4: d.sshd.Host},
			Provider:   v1alpha1.ProviderInfo{Type: cloudType, ServerName: "node-1", Status: "running"},
			Conditions: []metav1.Condition{{Type: v1alpha1.ConditionListed, Status: metav1.ConditionTrue, Reason: ReasonListed, Message: "listed", LastTransitionTime: seen}},
			History:    []v1alpha1.HistoryEntry{{Time: seen, Type: v1alpha1.HistoryDiscovered}},
		}
		return d.s.c.Status().Update(ctx, h)
	})
	if err != nil {
		d.t.Fatalf("writing the host's status: %v", err)
	}
}

// do asks for an action and has it end, which must go through.
func (d *lookHost) do(action string) (*v1alpha1.MeshiHost, v1alpha1.OperationRequest) {
	d.t.Helper()
	d.action = action
	d.clock.Add(time.Minute)
	req := d.request(false)
	d.reconcile()
	h := d.host()
	if op := h.Status.LastOperation; op == nil || op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
		d.t.Fatalf("%s: %+v", action, op)
	}
	return h, req
}

// hostDisks is the MeshiHostDisks of a name as the store has it, nil when
// there is none.
func (s *testSuite) hostDisks(t *testing.T, key types.NamespacedName) *v1alpha1.MeshiHostDisks {
	t.Helper()
	var d v1alpha1.MeshiHostDisks
	if err := s.c.Get(context.Background(), key, &d); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		t.Fatal(err)
	}
	return &d
}

// expectKept checks that the host's MeshiHostDisks belongs to it and holds
// the survey that operation op found at at, and that the host's status
// sums up this very survey, with reason beside it.
func (d *directHost) expectKept(h *v1alpha1.MeshiHost, op string, at time.Time, from v1alpha1.DisksFrom, reason string) *umpdisks.Survey {
	d.t.Helper()
	kept := d.s.hostDisks(d.t, d.key)
	if kept == nil || kept.Status.Survey == nil {
		d.t.Fatalf("what is on the disks: %+v", kept)
	}
	if !metav1.IsControlledBy(kept, h) {
		d.t.Errorf("it belongs to %+v", kept.OwnerReferences)
	}
	s := kept.Status.Survey
	survey, ok := hostdisks.Decode(s)
	if !ok {
		d.t.Fatalf("the survey cannot be read: %+v", s)
	}
	if s.Format != umpdisks.Format || s.OperationID != op || !s.At.Time.Equal(at) || s.From != from || s.Hash != survey.Hash() {
		d.t.Errorf("the survey is of operation %s at %s, from %s, format %d; want %s, %s, %s", s.OperationID, s.At, s.From, s.Format, op, at, from)
	}
	want := hostdisks.Summary(survey, at)
	want.Reason = reason
	got := h.Status.Disks
	if got == nil || got.At == nil || !got.At.Time.Equal(at) {
		d.t.Fatalf("the host says of its disks %+v, want %+v", got, want)
	}
	same := got.DeepCopy()
	same.At = want.At
	if !reflect.DeepEqual(same, want) {
		d.t.Errorf("the host says of its disks %+v, want %+v", got, want)
	}
	return survey
}

// expectNotLooked checks that the host says why nobody knows what is on
// its disks, and that no survey is kept.
func (d *directHost) expectNotLooked(h *v1alpha1.MeshiHost, reason string) {
	d.t.Helper()
	if got := h.Status.Disks; got == nil || !reflect.DeepEqual(*got, v1alpha1.HostDisks{Word: v1alpha1.DisksNotLooked, Reason: reason}) {
		d.t.Errorf("the host says of its disks %+v, want only %q", got, reason)
	}
	if kept := d.s.hostDisks(d.t, d.key); kept != nil && kept.Status.Survey != nil {
		d.t.Errorf("a survey is kept: %+v", kept.Status.Survey)
	}
}

// TestLookKept: an inspection and an acquisition of the running system
// each look once at the disks, keep the survey in the host's
// MeshiHostDisks, and after it write the summary; a refresh does not look,
// and leaves both.
func TestLookKept(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	log := &allLog{}
	orderly := 0
	d.beforeHost = func(h *v1alpha1.MeshiHost) {
		if disks := h.Status.Disks; disks != nil {
			if kept := s.hostDisks(t, d.key); kept == nil || kept.Status.Survey == nil || !kept.Status.Survey.At.Time.Equal(disks.At.Time) {
				t.Errorf("the host's status is written before the survey: %+v", kept)
			}
			orderly++
		}
	}
	for i, action := range []string{v1alpha1.ActionInspect, v1alpha1.ActionAcquire} {
		h, req := d.do(action)
		d.expectKept(h, req.ID, d.clock.Now(), v1alpha1.DisksFromRunning, "")
		if disks := h.Status.Disks; disks.Word != v1alpha1.DisksHasData || disks.Count != 3 || disks.Size != 2*1000215216*512+7814037168*512 || len(disks.Shape) != 16 {
			t.Errorf("%s: %+v", action, disks)
		}
		if n := len(d.sshd.Looks()); n != i+1 {
			t.Errorf("%s: %d looks, want %d", action, n, i+1)
		}
	}
	if orderly == 0 {
		t.Error("no write of the host's status was seen")
	}
	before, kept := d.host().Status.Disks, s.hostDisks(t, d.key)
	if h, _ := d.do(v1alpha1.ActionRefresh); !reflect.DeepEqual(h.Status.Disks, before) || s.hostDisks(t, d.key).ResourceVersion != kept.ResourceVersion || len(d.sshd.Looks()) != 2 {
		t.Errorf("a refresh looked at the disks, or changed what is known of them: %+v", h.Status.Disks)
	}

	// another system on the same machine
	d.sshd.SetDisks(ofMachine(inspecttest.DisksOldSystem))
	ctx := logf.IntoContext(context.Background(), funcr.New(log.add, funcr.Options{Verbosity: 5}))
	d.clock.Add(time.Minute)
	d.action = v1alpha1.ActionInspect
	req := d.request(false)
	if _, err := d.r.Reconcile(ctx, ctrl.Request{NamespacedName: d.key}); err != nil {
		t.Fatal(err)
	}
	h := d.host()
	d.expectKept(h, req.ID, d.clock.Now(), v1alpha1.DisksFromRunning, "")
	if h.Status.Disks.Word != v1alpha1.DisksOldSystem {
		t.Errorf("after another look: %+v", h.Status.Disks)
	}
	// what the server said is in the two objects alone
	raw, err := json.Marshal([]any{h.Status.History, h.Status.Conditions, h.Status.LastOperation, d.audit.Events(), drain(d.events), log.all()})
	if err != nil {
		t.Fatal(err)
	}
	for _, said := range []string{"web-01", "S4GENA0M200001", "s4gena0m200001", "3.1 GB", "Example Board"} {
		if strings.Contains(string(raw), said) {
			t.Errorf("what the server said (%q) is in the log, the events, the history or the audit log: %s", said, raw)
		}
	}
}

// allLog keeps every line of a log.
type allLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *allLog) add(_, args string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, args)
}

func (l *allLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines
}

// TestLookFailsOperationGoesOn: however the look fails, the inspection and
// the acquisition go through with the hardware, and the host says why
// nobody looked; after a look that went through, its survey stays with the
// time it was made, and the reason stands beside it until one goes through
// again.
func TestLookFailsOperationGoesOn(t *testing.T) {
	s := needSuite(t)
	for name, tc := range map[string]struct {
		setup  func(*lookHost)
		reason string
	}{
		"without root": {func(d *lookHost) { d.sshd.SetDisks(inspecttest.DisksNoRoot) }, "not root: the look needs root or sudo without a password"},
		"cut":          {func(d *lookHost) { d.sshd.SetLook(inspecttest.LookCut) }, "the server refused the look, or the connection to it ended"},
		"refused":      {func(d *lookHost) { d.sshd.SetLook(inspecttest.LookRefused) }, "the server refused the look, or the connection to it ended"},
		"1 MiB and one byte": {func(d *lookHost) {
			whole := ofMachine(inspecttest.DisksData)
			d.sshd.SetDisks(strings.Repeat("x", umpdisks.MaxOutput-len(whole)) + "\n" + whole)
		}, "the server's answer is longer than 1 MiB"},
		"hangs": {func(d *lookHost) {
			d.sshd.SetLook(inspecttest.LookHangs)
			d.r.Options.Inspect = impatient(d.sshd)
		}, "the look did not end within 60 seconds"},
	} {
		for _, action := range []string{v1alpha1.ActionInspect, v1alpha1.ActionAcquire} {
			t.Run(name+", "+action, func(t *testing.T) {
				t.Parallel()
				d := s.lookHost(t)
				well := ofMachine(inspecttest.DisksData)
				tc.setup(d)
				h, _ := d.do(action)
				d.expectNotLooked(h, tc.reason)
				if h.Status.Hardware == nil || h.Status.Hardware.Source != v1alpha1.HardwareSourceSSH || len(h.Status.Hardware.Disks) != 2 {
					t.Errorf("hardware %+v", h.Status.Hardware)
				}

				d.sshd.SetDisks(well)
				d.sshd.SetLook(inspecttest.LookAnswers)
				d.restart()
				_, req := d.do(action)
				looked := d.clock.Now()
				d.expectKept(d.host(), req.ID, looked, v1alpha1.DisksFromRunning, "")

				tc.setup(d)
				h, _ = d.do(action)
				d.expectKept(h, req.ID, looked, v1alpha1.DisksFromRunning, tc.reason)

				d.sshd.SetDisks(well)
				d.sshd.SetLook(inspecttest.LookAnswers)
				d.restart()
				h, req = d.do(action)
				d.expectKept(h, req.ID, d.clock.Now(), v1alpha1.DisksFromRunning, "")
			})
		}
	}
}

// impatient inspects as meshi does, and has the time of a look be over as
// soon as the server got it.
func impatient(sshd *inspecttest.Server) func(context.Context, inspect.Target) (*inspect.Result, error) {
	return func(ctx context.Context, target inspect.Target) (*inspect.Result, error) {
		before := len(sshd.Looks())
		late := &overdue{Context: ctx, done: make(chan struct{})}
		go func() {
			for len(sshd.Looks()) == before && ctx.Err() == nil {
				time.Sleep(time.Millisecond)
			}
			close(late.done)
		}()
		return inspect.Run(late, target)
	}
}

// overdue is a context whose time is over once done is closed.
type overdue struct {
	context.Context
	done chan struct{}
}

func (c *overdue) Done() <-chan struct{} { return c.done }

func (c *overdue) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// TestLookStoreFails: a survey that cannot be stored fails no inspection
// either; the host says so, and an error of the API server that quotes the
// object is not logged.
func TestLookStoreFails(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	inner := d.c
	d.c = interceptor.NewClient(inner.(client.WithWatch), interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if kept, ok := obj.(*v1alpha1.MeshiHostDisks); ok {
				return apierrors.NewInvalid(v1alpha1.GroupVersion.WithKind("MeshiHostDisks").GroupKind(), kept.Name, nil)
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	d.restart()
	h, _ := d.do(v1alpha1.ActionInspect)
	d.expectNotLooked(h, notKept)
}

// TestLookLongID: the ID of a request may be longer than what a survey
// keeps of it. The survey is stored all the same, with the start of the ID.
func TestLookLongID(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	for name, tc := range map[string]struct{ id, kept string }{
		"as long as it may be": {strings.Repeat("a", 256), strings.Repeat("a", 256)},
		"longer":               {strings.Repeat("b", 257), strings.Repeat("b", 256)},
		"cut in a character":   {strings.Repeat("c", 255) + "\u00fc", strings.Repeat("c", 255)},
	} {
		d.clock.Add(time.Minute)
		req := v1alpha1.OperationRequest{ID: tc.id, Action: v1alpha1.ActionInspect, RequestedBy: "admin", RequestedAt: time.Now().UTC()}
		s.annotateOperation(t, d.key.Namespace, d.key.Name, req.String())
		d.reconcile()
		h := d.host()
		if op := h.Status.LastOperation; op == nil || op.ID != tc.id || op.State != v1alpha1.OperationSucceeded {
			t.Fatalf("%s: %+v", name, op)
		}
		d.expectKept(h, tc.kept, d.clock.Now(), v1alpha1.DisksFromRunning, "")
		if word := h.Status.Disks.Word; word != v1alpha1.DisksHasData {
			t.Errorf("%s: the host says of its disks %s", name, word)
		}
	}
}

// TestLookRestart: a meshi that stops between the survey and the host's
// status leaves the summary of before; the operation runs again after the
// restart, and both say the same then.
func TestLookRestart(t *testing.T) {
	s := needSuite(t)
	for _, action := range []string{v1alpha1.ActionInspect, v1alpha1.ActionAcquire} {
		t.Run(action, func(t *testing.T) {
			d := s.lookHost(t)
			d.action = action
			req := d.request(false)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stopped := false
			d.afterSurvey = func() {
				stopped = true
				cancel()
			}
			_, _ = d.r.Reconcile(ctx, ctrl.Request{NamespacedName: d.key})
			d.afterSurvey = nil
			if kept := s.hostDisks(t, d.key); !stopped || kept == nil || kept.Status.Survey == nil || d.host().Status.Disks != nil {
				t.Fatalf("meshi did not stop between the two writes: %+v, %+v", kept, d.host().Status.Disks)
			}
			d.restart()
			d.clock.Add(time.Minute)
			h := d.finish(d.reconcile(), 5)
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || op.ID != req.ID {
				t.Fatalf("after the restart: %+v", op)
			}
			d.expectKept(h, req.ID, d.clock.Now(), v1alpha1.DisksFromRunning, "")
		})
	}
}

// TestLookThenProvider: an acquisition that looked at the disks and then
// cannot have the hardware from the provider keeps what the login read,
// also while it waits for the rate limit: the host says what its
// MeshiHostDisks says.
func TestLookThenProvider(t *testing.T) {
	s := needSuite(t)
	for name, tc := range map[string]struct {
		fail  func(*fakehetzner.Cloud)
		state v1alpha1.OperationState
	}{
		"rate limit":     {func(c *fakehetzner.Cloud) { c.RateLimit("/servers/*", 0) }, v1alpha1.OperationPending},
		"a server error": {func(c *fakehetzner.Cloud) { c.ServerError("/servers/*", 0) }, v1alpha1.OperationFailed},
	} {
		t.Run(name, func(t *testing.T) {
			d := s.lookHost(t)
			tc.fail(d.cloud)
			d.action = v1alpha1.ActionAcquire
			req := d.request(false)
			d.reconcile()
			h := d.host()
			if op := h.Status.LastOperation; op == nil || op.ID != req.ID || op.State != tc.state {
				t.Fatalf("%+v", op)
			}
			d.expectKept(h, req.ID, d.clock.Now(), v1alpha1.DisksFromRunning, "")
			if h.Status.Hardware == nil || h.Status.Hardware.Source != v1alpha1.HardwareSourceSSH || h.Status.Inspection == nil || h.Status.Inspection.HostKey == "" {
				t.Errorf("hardware %+v, inspection %+v", h.Status.Hardware, h.Status.Inspection)
			}
			d.cloud.ClearFailures()
			h, req = d.do(v1alpha1.ActionAcquire)
			d.expectKept(h, req.ID, d.clock.Now(), v1alpha1.DisksFromRunning, "")
		})
	}
}

// TestLookWaitsOnce: the first look of a host makes its MeshiHostDisks
// while the operation runs. An acquisition that is to wait for the
// provider's rate limit then waits: the new object does not start it
// again at once.
func TestLookWaitsOnce(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	sshd := startSSH(t, inspecttest.AcquireCloudVM)
	s.secret(t, ns, "inspection-key", map[string]string{v1alpha1.SSHPrivateKey: string(sshd.ClientKeyPEM)})
	const id = 53000041
	// the provider has no figures for this type, so each acquisition asks
	cloud := s.cloudAccount(t, ns, "cloud-main", []fakehetzner.CloudServer{{ID: id, Name: "node-1", Type: "cx99", Location: "nbg1", IPv4: sshd.Host, Image: "debian-12"}},
		func(a *v1alpha1.MeshiAccount) {
			a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "inspection-key"}, User: "root", Port: int32(sshd.Port)}
		})
	s.waitSettled(t, ns, "cloud-main", 1)
	s.waitAddress(t, ns, cloudHost(id))
	cloud.RateLimit("/servers/*", 0)
	server := fmt.Sprintf("/servers/%d", id)
	asked := cloud.Requests(server)
	req := s.requestOperation(t, ns, cloudHost(id), v1alpha1.ActionAcquire, false)
	s.waitHost(t, ns, cloudHost(id), "waiting for the rate limit", func(h *v1alpha1.MeshiHost) error {
		if op := h.Status.LastOperation; op == nil || op.ID != req.ID || op.State != v1alpha1.OperationPending || h.Status.Disks == nil || h.Status.Disks.At == nil {
			return fmt.Errorf("%+v, disks %+v", op, h.Status.Disks)
		}
		return nil
	})
	if s.hostDisks(t, types.NamespacedName{Namespace: ns, Name: cloudHost(id)}) == nil {
		t.Error("the look left no object")
	}
	// it runs again in 5 minutes; a run before that shows soon
	for end := time.Now().Add(time.Second); time.Now().Before(end) && len(sshd.Attempts()) == 1; {
		time.Sleep(10 * time.Millisecond)
	}
	if logins, more := len(sshd.Attempts()), cloud.Requests(server)-asked; logins != 1 || more != 1 {
		t.Errorf("%d logins and %d requests to the provider, want one of each", logins, more)
	}
}

// TestWithoutHost: an object that appears asks for a reconcile of its name
// only where no host has it.
func TestWithoutHost(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	ctx := context.Background()
	of := func(name string) *v1alpha1.MeshiHostDisks {
		return &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: name}}
	}
	if got := d.r.withoutHost(ctx, of(d.key.Name)); len(got) != 0 {
		t.Errorf("beside its host: %v", got)
	}
	gone := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: d.key.Namespace, Name: "gone"}}
	if got := d.r.withoutHost(ctx, of("gone")); len(got) != 1 || got[0] != gone {
		t.Errorf("without a host: %v", got)
	}
}

// TestLookOtherMachine: what was on the disks of a machine that was
// replaced under the same number is dropped by the next login, whether its
// look goes through or not; an answer without the machine's UUID drops
// nothing.
func TestLookOtherMachine(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	// the survey names another machine than the hardware does, as if the
	// server was replaced since
	d.sshd.SetDisks(inspecttest.DisksData)
	h, req := d.do(v1alpha1.ActionInspect)
	looked := d.clock.Now()
	d.expectKept(h, req.ID, looked, v1alpha1.DisksFromRunning, "")

	const cut = "the server refused the look, or the connection to it ended"
	d.sshd.SetLook(inspecttest.LookCut)
	d.sshd.SetOutput(strings.ReplaceAll(inspecttest.AcquireAMDRyzenNVMe, strings.ToUpper(machineHardware), ""), 0)
	h, _ = d.do(v1alpha1.ActionInspect)
	if hw := h.Status.Hardware; hw.DMI != nil && hw.DMI.SystemUUID != "" {
		t.Fatalf("the hardware names the machine %s", hw.DMI.SystemUUID)
	}
	d.expectKept(h, req.ID, looked, v1alpha1.DisksFromRunning, cut)

	d.sshd.SetOutput(inspecttest.AcquireAMDRyzenNVMe, 0)
	h, _ = d.do(v1alpha1.ActionInspect)
	d.expectNotLooked(h, cut)

	d.sshd.SetLook(inspecttest.LookAnswers)
	d.sshd.SetDisks(ofMachine(inspecttest.DisksOldSystem))
	h, req = d.do(v1alpha1.ActionInspect)
	d.expectKept(h, req.ID, d.clock.Now(), v1alpha1.DisksFromRunning, "")
}

// TestLookHostGone: the object goes with its host, also when it was made
// while the host was deleted, and one of a host of the same name that is
// gone tells nothing of the new one; the host controller deletes it in a
// store without a garbage collector.
func TestLookHostGone(t *testing.T) {
	s := needSuite(t)
	ctx := context.Background()
	remove := func(d *lookHost) {
		t.Helper()
		if err := s.c.Delete(ctx, d.host()); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("deleted", func(t *testing.T) {
		d := s.lookHost(t)
		d.do(v1alpha1.ActionInspect)
		remove(d)
		d.reconcile()
		if kept := s.hostDisks(t, d.key); kept != nil {
			t.Errorf("the object is still there: %+v", kept.OwnerReferences)
		}
	})
	t.Run("deleted while meshi looks", func(t *testing.T) {
		d := s.lookHost(t)
		d.r.Options.Inspect = func(ctx context.Context, target inspect.Target) (*inspect.Result, error) {
			res, err := inspect.Run(ctx, target)
			remove(d)
			return res, err
		}
		d.action = v1alpha1.ActionInspect
		d.request(false)
		if _, err := d.r.Reconcile(ctx, ctrl.Request{NamespacedName: d.key}); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("reconcile: %v", err)
		}
		// the watch on the kind asks for this
		d.reconcile()
		if kept := s.hostDisks(t, d.key); kept != nil {
			t.Errorf("the object is there: %+v", kept.OwnerReferences)
		}
	})
	t.Run("made again", func(t *testing.T) {
		d := s.lookHost(t)
		_, req := d.do(v1alpha1.ActionInspect)
		old := s.hostDisks(t, d.key)
		looked := d.clock.Now()
		remove(d)
		d.makeHost(ctx)
		if !testenv.OnDatabase() && s.hostDisks(t, d.key) == nil {
			t.Fatal("nothing is left of the host that is gone")
		}
		// its look fails: what is stored is none of its own
		d.sshd.SetLook(inspecttest.LookCut)
		h, _ := d.do(v1alpha1.ActionInspect)
		if got := h.Status.Disks; got == nil || got.Word != v1alpha1.DisksNotLooked || got.At != nil {
			t.Errorf("the new host says of its disks %+v (looked %s by %s)", got, looked, req.ID)
		}
		d.sshd.SetLook(inspecttest.LookAnswers)
		h, req = d.do(v1alpha1.ActionInspect)
		d.expectKept(h, req.ID, d.clock.Now(), v1alpha1.DisksFromRunning, "")
		if now := s.hostDisks(t, d.key); now.UID == old.UID {
			t.Error("the object is that of the host that is gone")
		}
	})
	t.Run("in the running meshi", func(t *testing.T) {
		// a host and its object whose owner is gone: the suite's manager
		// sees the object appear
		ns := s.namespace(t)
		d := &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "gone-1"}}
		if !testenv.OnDatabase() {
			// the database takes no object of an owner that is not there
			yes := true
			d.OwnerReferences = []metav1.OwnerReference{{
				APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiHost", Name: "gone-1", UID: "0c2f9d1a-6f0b-4b3c-8a53-61a2a5f1b7de", Controller: &yes,
			}}
		}
		if err := s.c.Create(ctx, d); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the object of a host that is gone", func() error {
			if kept := s.hostDisks(t, types.NamespacedName{Namespace: ns, Name: "gone-1"}); kept != nil {
				return fmt.Errorf("it is still there")
			}
			return nil
		})
	})
}

// TestLookArchived: an archived host keeps what was seen on its disks.
func TestLookArchived(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	_, req := d.do(v1alpha1.ActionInspect)
	looked := d.clock.Now()
	d.archive()
	d.reconcile()
	h := d.host()
	if h.Status.Phase != v1alpha1.HostArchived {
		t.Fatalf("phase %s", h.Status.Phase)
	}
	d.expectKept(h, req.ID, looked, v1alpha1.DisksFromRunning, "")
}

// TestLooksAtOnce: two looks that are stored at once leave one object of
// the host with one of their surveys.
func TestLooksAtOnce(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	h := d.host()
	var looks []*inspect.Look
	for _, recording := range []string{inspecttest.DisksData, inspecttest.DisksOldSystem} {
		survey, err := inspecttest.SurveyOf(recording)
		if err != nil {
			t.Fatal(err)
		}
		looks = append(looks, &inspect.Look{Survey: survey})
	}
	for round := range 5 {
		var wg sync.WaitGroup
		for i := range 8 {
			r := *d.r
			wg.Go(func() {
				if got := r.keepLook(context.Background(), r.patcher(), h, fmt.Sprintf("op-%d-%d", round, i), looks[i%2], ""); got == nil || got.summary.Reason != "" {
					t.Errorf("look %d: %+v", i, got)
				}
			})
		}
		wg.Wait()
		kept := s.hostDisks(t, d.key)
		if kept == nil || !metav1.IsControlledBy(kept, h) || len(kept.OwnerReferences) != 1 {
			t.Fatalf("round %d: %+v", round, kept)
		}
		survey, ok := hostdisks.Decode(kept.Status.Survey)
		if !ok || survey.Hash() != kept.Status.Survey.Hash || !strings.HasPrefix(kept.Status.Survey.OperationID, fmt.Sprintf("op-%d-", round)) {
			t.Errorf("round %d: %+v", round, kept.Status.Survey)
		}
	}
}

// largest is the answer of a server with as much on its disks as a survey
// lists: 64 disks, 512 things with long names, marked as recorded looks
// are.
func largest(label int) string {
	const m = "0123456789abcdef0123456789abcdef "
	var dev, sig strings.Builder
	for d := range 64 {
		fmt.Fprintf(&dev, "dev\tsd%d\tsize=7814037168\trotational=1\tmodel=EXAMPLE-HDD\tvpd=SN%05d\n", d, d)
		fmt.Fprintf(&sig, "sig\tsd%d\ttable=gpt\ttableid=11111111-2222-4333-8444-%012d\n", d, d)
		for p := 1; p <= 8; p++ {
			fmt.Fprintf(&dev, "dev\tsd%d-part%d\tsize=2048\tparent=sd%d\tpart=%d\tstart=%d\n", d, p, d, p, 2048*p)
			fmt.Fprintf(&sig, "sig\tsd%d-part%d\ttype=ext4\tuuid=33333333-0000-4000-%04d-%012d\tlabel=%s\tscheme=gpt\tpart=22222222-0000-4000-%04d-%012d\n",
				d, p, p, d, strings.Repeat("e", label), p, d)
		}
	}
	about, _, _ := strings.Cut(inspecttest.DisksOldSystem, m+"devices\n")
	return about + m + "devices\n" + dev.String() + m + "mounts\n" + m + "signatures\n" + sig.String() + m + "end ok\n"
}

// TestLargestSurvey: the largest survey that ump makes is within what the
// store takes of one, and comes back as it was; one that would be larger
// says only how many things there are.
func TestLargestSurvey(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	// the longest labels with which all of it is listed
	listed, label := (*umpdisks.Survey)(nil), 0
	for n := 1; n <= 128; n++ {
		survey, err := inspecttest.SurveyOf(largest(n))
		if err != nil {
			t.Fatal(err)
		}
		if survey.TooMany > 0 {
			break
		}
		listed, label = survey, n
	}
	if listed == nil || len(listed.Disks) != 64 || len(listed.Things) != 512 {
		t.Fatalf("a server of 64 disks and 512 things is not listed: %+v", listed)
	}
	for _, n := range []int{label, 128} {
		d.sshd.SetDisks(largest(n))
		h, req := d.do(v1alpha1.ActionInspect)
		survey := d.expectKept(h, req.ID, d.clock.Now(), v1alpha1.DisksFromRunning, "")
		if n == label && !reflect.DeepEqual(survey, listed) {
			t.Error("the survey is not what it was")
		}
		size := len(s.hostDisks(t, d.key).Status.Survey.Text)
		if size > v1alpha1.MaxDiskSurvey || n == label && label < 128 && size < v1alpha1.MaxDiskSurvey*9/10 {
			t.Errorf("labels of %d characters: the survey has %d bytes", n, size)
		}
	}
	// the store takes as much as ump ever writes, and no byte more
	for size, taken := range map[int]bool{v1alpha1.MaxDiskSurvey: true, v1alpha1.MaxDiskSurvey + 1: false} {
		kept := s.hostDisks(t, d.key)
		kept.Status.Survey.Text = strings.Repeat("x", size)
		if err := s.c.Status().Update(context.Background(), kept); (err == nil) != taken || err != nil && !apierrors.IsInvalid(err) {
			t.Errorf("a survey of %d bytes: %v", size, err)
		}
	}
	if umpdisks.MaxSurvey != v1alpha1.MaxDiskSurvey {
		t.Errorf("ump writes up to %d bytes, the store takes %d", umpdisks.MaxSurvey, v1alpha1.MaxDiskSurvey)
	}
}

// TestLookInRescue: acquire-rescue looks at the disks in the rescue system
// it started, where the script may start arrays and volume groups, and
// keeps what it found as the others do; a look that fails leaves the
// acquisition as it is. The checkpoint holds nothing that the server said
// of its disks.
func TestLookInRescue(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ})
			mixed := inspecttest.DisksMixedRescue
			d.disks = &mixed
			req := d.request(false)
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("%+v", op)
			}
			at := h.Status.Disks.At.Time
			survey := d.expectKept(h, req.ID, at, v1alpha1.DisksFromRescue, "")
			if len(survey.Disks) < 10 || h.Status.Disks.Word != v1alpha1.DisksHasData {
				t.Errorf("%d disks, %+v", len(survey.Disks), h.Status.Disks)
			}
			if len(d.looks) != 1 || !strings.Contains(strings.SplitN(d.looks[0], "\n", 2)[0], "mode=rescue; folders=0; limit=180") {
				t.Errorf("%d looks: %.80q", len(d.looks), d.looks)
			}
			written, labels := strings.Join(d.checkpoints, "\n"), 0
			for _, thing := range survey.Things {
				if thing.Label != "" {
					labels++
					if strings.Contains(written, thing.Label) {
						t.Errorf("the checkpoint holds %q", thing.Label)
					}
				}
			}
			if labels == 0 || strings.Contains(written, h.Status.Disks.Sentence) {
				t.Errorf("the checkpoint holds the sentence, or there are no labels (%d)", labels)
			}
			d.expectAsBefore(false)

			// a later look that fails
			d.clock.Add(time.Hour)
			d.disks = nil
			d.request(false)
			h = d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("%+v", op)
			}
			if got := h.Status.Disks; got.Reason == "" || got.Word != v1alpha1.DisksHasData || !got.At.Time.Equal(at) {
				t.Errorf("after a look that failed: %+v", got)
			}
			d.expectKept(h, req.ID, at, v1alpha1.DisksFromRescue, h.Status.Disks.Reason)
			d.expectNoSecrets()
		})
	}
}

// TestLookInRescueStays: what the look in the rescue system came to is the
// host's however the operation ends after it.
func TestLookInRescueStays(t *testing.T) {
	s := needSuite(t)
	for name, tc := range map[string]struct {
		step  string
		then  func(*rescueHost)
		event string
	}{
		"cancelled": {v1alpha1.StepLeaveRescue, func(d *rescueHost) { d.removeRequest() }, "cancelled: "},
		"the reset back is refused": {v1alpha1.StepBootBack, func(d *rescueHost) {
			d.robot.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/reset/*", Status: http.StatusInternalServerError, Times: 1})
		}, "boot-back of acquire-rescue failed: "},
	} {
		for _, looks := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, looked %v", name, looks), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: robotType})
				if !looks {
					none := inspecttest.DisksNoRoot
					d.disks = &none
				}
				req := d.request(false)
				d.run(tc.step)
				tc.then(d)
				h := d.run("")
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, tc.event) {
					t.Fatalf("%+v", op)
				}
				d.expectAsBefore(false)
				switch got := h.Status.Disks; {
				case got == nil:
					t.Error("the host says nothing of its disks")
				case looks:
					d.expectKept(h, req.ID, got.At.Time, v1alpha1.DisksFromRescue, "")
				default:
					d.expectNotLooked(h, "the server answered another look than meshi asked for")
				}
				if h.Status.Hardware != nil {
					t.Errorf("the operation failed, and the host has its hardware %+v", h.Status.Hardware)
				}
			})
		}
	}
}

// TestLookInRescueRestart: a meshi that stops right after the survey was
// written looks again after its restart, in the rescue system that still
// runs.
func TestLookInRescueRestart(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: robotType})
	inner := d.c
	var once sync.Once
	d.c = interceptor.NewClient(inner.(client.WithWatch), interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			err := c.SubResource(sub).Patch(ctx, obj, patch, opts...)
			if _, ok := obj.(*v1alpha1.MeshiHostDisks); ok && err == nil {
				once.Do(d.cancel)
			}
			return err
		},
	})
	d.restart()
	req := d.request(false)
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || len(d.looks) != 2 {
		t.Fatalf("%d looks, %+v", len(d.looks), op)
	}
	d.expectKept(h, req.ID, h.Status.Disks.At.Time, v1alpha1.DisksFromRescue, "")
	d.expectAsBefore(false)
}
