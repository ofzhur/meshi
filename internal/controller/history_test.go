// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
)

func historyTypes(h *v1alpha1.MeshiHost) string {
	var types []string
	for _, e := range h.Status.History {
		types = append(types, e.Type)
	}
	return strings.Join(types, ",")
}

func TestSetPhase(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	archivedAt := metav1.NewTime(now.Add(-time.Minute))
	described := metav1.NewTime(now.Add(-time.Hour))
	listed := func(s metav1.ConditionStatus) []metav1.Condition {
		return []metav1.Condition{{Type: v1alpha1.ConditionListed, Status: s}}
	}
	for _, tt := range []struct {
		name     string
		from     v1alpha1.HostPhase
		spec     v1alpha1.MeshiHostSpec
		cond     []metav1.Condition
		want     v1alpha1.HostPhase
		entry    *v1alpha1.HistoryEntry
		archived bool
		restored bool
	}{
		{name: "a first phase is no change", from: "", cond: listed(metav1.ConditionTrue), want: v1alpha1.HostAvailable},
		{name: "no change", from: v1alpha1.HostAvailable, cond: listed(metav1.ConditionTrue), want: v1alpha1.HostAvailable},
		{name: "maintenance", from: v1alpha1.HostAvailable, spec: v1alpha1.MeshiHostSpec{Maintenance: true}, cond: listed(metav1.ConditionTrue),
			want: v1alpha1.HostMaintenance, entry: &v1alpha1.HistoryEntry{Time: metav1.NewTime(now), Type: v1alpha1.HistoryPhase, Phase: v1alpha1.HostMaintenance}},
		// the sync's Missing and Listed entries tell these
		{name: "to missing", from: v1alpha1.HostAvailable, cond: listed(metav1.ConditionFalse), want: v1alpha1.HostMissing},
		{name: "from missing", from: v1alpha1.HostMissing, cond: listed(metav1.ConditionTrue), want: v1alpha1.HostAvailable},
		{name: "archived", from: v1alpha1.HostAvailable, cond: listed(metav1.ConditionTrue),
			spec:  v1alpha1.MeshiHostSpec{Archive: &v1alpha1.HostArchive{Reason: "cancelled", ArchivedBy: "token:admin", ArchivedAt: archivedAt}},
			want:  v1alpha1.HostArchived,
			entry: &v1alpha1.HistoryEntry{Time: archivedAt, Type: v1alpha1.HistoryArchived, By: "token:admin", Message: "cancelled"}, archived: true},
		{name: "archived while missing", from: v1alpha1.HostMissing, cond: listed(metav1.ConditionFalse),
			spec:  v1alpha1.MeshiHostSpec{Archive: &v1alpha1.HostArchive{ArchivedAt: archivedAt}},
			want:  v1alpha1.HostArchived,
			entry: &v1alpha1.HistoryEntry{Time: archivedAt, Type: v1alpha1.HistoryArchived}, archived: true},
		{name: "restored", from: v1alpha1.HostArchived, cond: listed(metav1.ConditionTrue), want: v1alpha1.HostAvailable,
			entry: &v1alpha1.HistoryEntry{Time: metav1.NewTime(now), Type: v1alpha1.HistoryRestored, Phase: v1alpha1.HostAvailable}, restored: true},
		{name: "restored while missing", from: v1alpha1.HostArchived, cond: listed(metav1.ConditionFalse), want: v1alpha1.HostMissing,
			entry: &v1alpha1.HistoryEntry{Time: metav1.NewTime(now), Type: v1alpha1.HistoryRestored, Phase: v1alpha1.HostMissing}, restored: true},
		{name: "archived again", from: v1alpha1.HostArchived, cond: listed(metav1.ConditionTrue), want: v1alpha1.HostArchived,
			spec: v1alpha1.MeshiHostSpec{Archive: &v1alpha1.HostArchive{ArchivedAt: archivedAt}}},
	} {
		h := &v1alpha1.MeshiHost{Spec: tt.spec, Status: v1alpha1.MeshiHostStatus{Phase: tt.from, Conditions: tt.cond, DetailsUpdated: &described}}
		c := setPhase(h, now)
		if h.Status.Phase != tt.want {
			t.Errorf("%s: phase %s, want %s", tt.name, h.Status.Phase, tt.want)
		}
		switch {
		case tt.entry == nil && len(h.Status.History) != 0:
			t.Errorf("%s: history %+v, want none", tt.name, h.Status.History)
		case tt.entry != nil && (len(h.Status.History) != 1 || !h.Status.History[0].Time.Equal(&tt.entry.Time) ||
			h.Status.History[0].Type != tt.entry.Type || h.Status.History[0].Phase != tt.entry.Phase ||
			h.Status.History[0].By != tt.entry.By || h.Status.History[0].Message != tt.entry.Message):
			t.Errorf("%s: history %+v, want %+v", tt.name, h.Status.History, *tt.entry)
		}
		if c.archived() != tt.archived || c.restored() != tt.restored {
			t.Errorf("%s: change %+v archived %v restored %v", tt.name, c, c.archived(), c.restored())
		}
		// the same again changes nothing
		before := len(h.Status.History)
		if c := setPhase(h, now.Add(time.Second)); c != (phaseChange{}) || len(h.Status.History) != before {
			t.Errorf("%s: a second setPhase changed %+v", tt.name, c)
		}
	}
}

func TestSeedHistory(t *testing.T) {
	first := metav1.NewTime(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC))
	lost := metav1.NewTime(time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC))
	op := v1alpha1.HistoryEntry{Type: v1alpha1.HistoryOperation}
	full := make([]v1alpha1.HistoryEntry, v1alpha1.MaxHistory)
	for i := range full {
		full[i] = op
	}
	for _, tt := range []struct {
		name      string
		firstSeen *metav1.Time
		missing   bool
		history   []v1alpha1.HistoryEntry
		want      string
	}{
		{name: "never seen", want: ""},
		{name: "an upgraded host", firstSeen: &first, want: "Discovered"},
		{name: "an upgraded missing host", firstSeen: &first, missing: true, want: "Discovered,Missing"},
		{name: "the host controller wrote first", firstSeen: &first, history: []v1alpha1.HistoryEntry{op}, want: "Discovered,Operation"},
		// a missing host with entries has its Missing entry already
		{name: "a missing host with entries", firstSeen: &first, missing: true, history: []v1alpha1.HistoryEntry{op}, want: "Discovered,Operation"},
		{name: "seeded", firstSeen: &first, history: []v1alpha1.HistoryEntry{{Time: first, Type: v1alpha1.HistoryDiscovered}, op}, want: "Discovered,Operation"},
		{name: "full", firstSeen: &first, history: full, want: strings.TrimSuffix(strings.Repeat("Operation,", v1alpha1.MaxHistory), ",")},
	} {
		h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{FirstSeen: tt.firstSeen, History: append([]v1alpha1.HistoryEntry(nil), tt.history...)}}
		if tt.missing {
			h.Status.Conditions = []metav1.Condition{{Type: v1alpha1.ConditionListed, Status: metav1.ConditionFalse, LastTransitionTime: lost}}
		}
		seedHistory(h)
		if got := historyTypes(h); got != tt.want {
			t.Errorf("%s: %s, want %s", tt.name, got, tt.want)
			continue
		}
		if tt.want != "" && h.Status.History[0].Type == v1alpha1.HistoryDiscovered && !h.Status.History[0].Time.Equal(&first) {
			t.Errorf("%s: discovered at %s", tt.name, h.Status.History[0].Time)
		}
		if tt.want == "Discovered,Missing" && !h.Status.History[1].Time.Equal(&lost) {
			t.Errorf("%s: missing at %s", tt.name, h.Status.History[1].Time)
		}
	}
}

func TestOperationEntry(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		action, by string
		state      v1alpha1.OperationState
		want       bool
	}{
		// meshi's own successful reads would crowd out the rest
		{v1alpha1.ActionRefresh, RequestedBy, v1alpha1.OperationSucceeded, false},
		{v1alpha1.ActionInspect, RequestedBy, v1alpha1.OperationSucceeded, false},
		{v1alpha1.ActionRefresh, RequestedBy, v1alpha1.OperationFailed, true},
		{v1alpha1.ActionInspect, RequestedBy, v1alpha1.OperationFailed, true},
		{v1alpha1.ActionRefresh, "user:alice", v1alpha1.OperationSucceeded, true},
		{v1alpha1.ActionReboot, "token:admin", v1alpha1.OperationSucceeded, true},
		{v1alpha1.ActionPowerOff, "", v1alpha1.OperationFailed, true},
	} {
		req := &v1alpha1.OperationRequest{ID: "op-1", Action: tt.action, RequestedBy: tt.by}
		e, ok := operationEntry(req, tt.state, "done", now)
		if ok != tt.want {
			t.Errorf("%s by %q %s: recorded %v, want %v", tt.action, tt.by, tt.state, ok, tt.want)
			continue
		}
		if ok && (e.Type != v1alpha1.HistoryOperation || e.Action != tt.action || e.State != string(tt.state) ||
			e.OperationID != "op-1" || e.By != tt.by || e.Message != "done" || !e.Time.Time.Equal(now)) {
			t.Errorf("entry %+v", e)
		}
	}
	// long values are cut to the CRD's limits
	req := &v1alpha1.OperationRequest{ID: strings.Repeat("i", 100), Action: v1alpha1.ActionReboot, RequestedBy: strings.Repeat("b", 300)}
	e, _ := operationEntry(req, v1alpha1.OperationFailed, strings.Repeat("m", 5000), now)
	if len(e.OperationID) > maxHistoryOperation || len(e.By) > maxHistoryBy || len(e.Message) > maxHistoryMessage {
		t.Errorf("entry of %d, %d and %d bytes", len(e.OperationID), len(e.By), len(e.Message))
	}
}

// TestAutomaticFailure: any operation meshi asked for itself that failed
// is an automatic failure, whatever its action; a person's is not.
func TestAutomaticFailure(t *testing.T) {
	for _, tt := range []struct {
		action, by, state string
		want              bool
	}{
		{v1alpha1.ActionRefresh, RequestedBy, string(v1alpha1.OperationFailed), true},
		{v1alpha1.ActionInspect, RequestedBy, string(v1alpha1.OperationFailed), true},
		{"acquire", RequestedBy, string(v1alpha1.OperationFailed), true},
		{"acquire", RequestedBy, string(v1alpha1.OperationSucceeded), false},
		{v1alpha1.ActionInspect, "user:alice", string(v1alpha1.OperationFailed), false},
	} {
		e := v1alpha1.HistoryEntry{Type: v1alpha1.HistoryOperation, Action: tt.action, By: tt.by, State: tt.state}
		if got := automaticFailure(e); got != tt.want {
			t.Errorf("%s by %s %s: %v, want %v", tt.action, tt.by, tt.state, got, tt.want)
		}
	}
}

// TestRecordOperation: a failure of meshi's own refresh or inspection
// right after the same failure adds nothing; any other entry in between,
// a person's operation, or another action ends the run.
func TestRecordOperation(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	req := func(action, by string) *v1alpha1.OperationRequest {
		return &v1alpha1.OperationRequest{ID: "op", Action: action, RequestedBy: by}
	}
	h := &v1alpha1.MeshiHost{}
	record := func(action, by string, state v1alpha1.OperationState) {
		recordOperation(h, req(action, by), state, "ssh: connection refused", now)
		now = now.Add(time.Hour)
	}
	entries := func() string {
		var out []string
		for _, e := range h.Status.History {
			out = append(out, strings.TrimSpace(e.Type+" "+e.Action+" "+e.State+" "+e.By))
		}
		return strings.Join(out, ", ")
	}
	failed, ok := v1alpha1.OperationFailed, v1alpha1.OperationSucceeded
	record(v1alpha1.ActionInspect, RequestedBy, failed)
	record(v1alpha1.ActionInspect, RequestedBy, failed)
	record(v1alpha1.ActionInspect, RequestedBy, failed)
	want := "Operation inspect Failed meshi"
	if got := entries(); got != want {
		t.Fatalf("three failed automatic inspections: %s, want %s", got, want)
	}
	// a failure with another message is still part of the run: the
	// entry keeps the first message
	recordOperation(h, req(v1alpha1.ActionInspect, RequestedBy), failed, "ssh: handshake failed: knownhosts: key mismatch", now)
	now = now.Add(time.Hour)
	if got, msg := entries(), h.Status.History[0].Message; got != want || msg != "ssh: connection refused" {
		t.Fatalf("another failure in the run: %s (%q), want %s", got, msg, want)
	}
	// another action, a person's failure, a phase: each ends the run
	record(v1alpha1.ActionRefresh, RequestedBy, failed)
	record(v1alpha1.ActionRefresh, RequestedBy, failed)
	record(v1alpha1.ActionInspect, RequestedBy, failed)
	record(v1alpha1.ActionInspect, "user:alice", failed)
	record(v1alpha1.ActionInspect, RequestedBy, failed)
	v1alpha1.AppendHistory(h, v1alpha1.HistoryEntry{Type: v1alpha1.HistoryPhase, Phase: v1alpha1.HostMaintenance})
	record(v1alpha1.ActionInspect, RequestedBy, failed)
	// meshi's own success adds nothing, so it does not end the run
	record(v1alpha1.ActionInspect, RequestedBy, ok)
	record(v1alpha1.ActionInspect, RequestedBy, failed)
	want += ", Operation refresh Failed meshi, Operation inspect Failed meshi, Operation inspect Failed user:alice, " +
		"Operation inspect Failed meshi, Phase, Operation inspect Failed meshi"
	if got := entries(); got != want {
		t.Errorf("history %s, want %s", got, want)
	}
	// a person's failures are all kept
	h.Status.History = nil
	record(v1alpha1.ActionReboot, "user:alice", failed)
	record(v1alpha1.ActionReboot, "user:alice", failed)
	record(v1alpha1.ActionInspect, "user:alice", failed)
	record(v1alpha1.ActionInspect, "user:alice", failed)
	if n := len(h.Status.History); n != 4 {
		t.Errorf("%d entries of a person's failures, want 4: %s", n, entries())
	}
}

// TestFinishRepeatedAutomaticFailure: two automatic inspections that
// fail in a row, as on a server that does not take meshi's key, leave
// one history entry; the last operation tells of the second.
func TestFinishRepeatedAutomaticFailure(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	first := metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second))
	h := fakeHost()
	h.Status = v1alpha1.MeshiHostStatus{
		Phase: v1alpha1.HostAvailable, FirstSeen: &first, DetailsUpdated: &first,
		Conditions: []metav1.Condition{{Type: v1alpha1.ConditionListed, Status: metav1.ConditionTrue, Reason: ReasonListed, LastTransitionTime: first}},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(h).WithStatusSubresource(&v1alpha1.MeshiHost{}).Build()
	rec := &audit.MemoryRecorder{}
	r := &HostReconciler{Client: c, APIReader: c, Scheme: scheme, Recorder: events.NewFakeRecorder(10), Options: Options{Audit: rec}.withDefaults(nil)}
	ctx := context.Background()
	for i, id := range []string{"0000000000000001", "0000000000000002"} {
		var got v1alpha1.MeshiHost
		if err := c.Get(ctx, client.ObjectKeyFromObject(h), &got); err != nil {
			t.Fatal(err)
		}
		// the sync's request, which finish removes
		req := &v1alpha1.OperationRequest{ID: id, Action: v1alpha1.ActionInspect, RequestedBy: RequestedBy, RequestedAt: time.Now().Truncate(time.Second)}
		got.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
		if err := c.Update(ctx, &got); err != nil {
			t.Fatal(err)
		}
		started := metav1.Now()
		if _, err := r.finish(ctx, &got, req.String(), req, &started, failed(errors.New("ssh: handshake failed: unable to authenticate"))); err != nil {
			t.Fatalf("finish %d: %v", i, err)
		}
	}
	var stored v1alpha1.MeshiHost
	if err := c.Get(ctx, client.ObjectKeyFromObject(h), &stored); err != nil {
		t.Fatal(err)
	}
	if got := historyTypes(&stored); got != "Discovered,Operation" {
		t.Errorf("history %s, want Discovered,Operation", got)
	}
	if e := stored.Status.History[1]; e.OperationID != "0000000000000001" || e.State != string(v1alpha1.OperationFailed) {
		t.Errorf("entry %+v, want the first failure", e)
	}
	if op := stored.Status.LastOperation; op == nil || op.ID != "0000000000000002" || op.State != v1alpha1.OperationFailed {
		t.Errorf("last operation %+v", op)
	}
	// the audit log records what the history does: the first failure
	evs := rec.Events()
	if len(evs) != 1 || evs[0].Event != audit.OperationFailed || evs[0].Details["operationID"] != "0000000000000001" ||
		evs[0].Actor != audit.SystemActor("host-controller") || evs[0].Details["requestedBy"] != RequestedBy {
		t.Errorf("audit events %+v, want the first failure", evs)
	}
	if _, ok := evs[0].Details["step"]; ok {
		t.Errorf("an operation of one step has a step in its audit event: %v", evs[0].Details)
	}

	// meshi's own successful inspection: neither history nor audit
	rec.Reset()
	if err := c.Get(ctx, client.ObjectKeyFromObject(h), &stored); err != nil {
		t.Fatal(err)
	}
	req := &v1alpha1.OperationRequest{ID: "0000000000000003", Action: v1alpha1.ActionInspect, RequestedBy: RequestedBy, RequestedAt: time.Now().Truncate(time.Second)}
	stored.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
	if err := c.Update(ctx, &stored); err != nil {
		t.Fatal(err)
	}
	started := metav1.Now()
	if _, err := r.finish(ctx, &stored, req.String(), req, &started, outcome{message: "inspected"}); err != nil {
		t.Fatal(err)
	}
	if evs := rec.Events(); len(evs) != 0 {
		t.Errorf("audit events of meshi's own inspection: %+v", evs)
	}
}

// TestMarkMissingConflict: patchStatus may run a mutate twice, on a
// fresh copy after a conflict; the history gets each entry once. The
// reader decodes into the object it is given, as the API client does,
// which keeps what the answer leaves out.
func TestMarkMissingConflict(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	first := metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second))
	h := fakeHost()
	h.Status = v1alpha1.MeshiHostStatus{
		Phase: v1alpha1.HostAvailable, FirstSeen: &first, DetailsUpdated: &first,
		Conditions: []metav1.Condition{{Type: v1alpha1.ConditionListed, Status: metav1.ConditionTrue, Reason: ReasonListed, LastTransitionTime: first}},
	}
	conflicts, patches := 1, 0
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(h).WithStatusSubresource(&v1alpha1.MeshiHost{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				fresh := &v1alpha1.MeshiHost{}
				if err := c.Get(ctx, key, fresh, opts...); err != nil {
					return err
				}
				data, err := json.Marshal(fresh)
				if err != nil {
					return err
				}
				return json.Unmarshal(data, obj)
			},
			SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				patches++
				if conflicts > 0 {
					conflicts--
					return apierrors.NewConflict(schema.GroupResource{Group: v1alpha1.GroupVersion.Group, Resource: "meshihosts"}, obj.GetName(), nil)
				}
				return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
			},
		}).Build()
	r := &AccountReconciler{Client: c, APIReader: c, Scheme: scheme, Options: Options{}.withDefaults(nil)}
	ctx := context.Background()
	var got v1alpha1.MeshiHost
	if err := c.Get(ctx, client.ObjectKeyFromObject(h), &got); err != nil {
		t.Fatal(err)
	}
	acct := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "inventory", Name: "robot-main"}}
	became, err := r.markMissing(ctx, acct, &got, nil)
	if err != nil || !became {
		t.Fatalf("markMissing: %v, %v", became, err)
	}
	if patches != 2 {
		t.Errorf("%d patches, want 2 (one conflict)", patches)
	}
	var stored v1alpha1.MeshiHost
	if err := c.Get(ctx, client.ObjectKeyFromObject(h), &stored); err != nil {
		t.Fatal(err)
	}
	if got := historyTypes(&stored); got != "Discovered,Missing" || stored.Status.Phase != v1alpha1.HostMissing {
		t.Errorf("history %s, phase %s; want Discovered,Missing and Missing", got, stored.Status.Phase)
	}
}

// TestTruncate: text is cut to a number of bytes without splitting a
// character, and text that is not UTF-8 is cut too.
func TestTruncate(t *testing.T) {
	for _, tc := range []struct {
		in   string
		n    int
		want string
	}{
		{"short", 5, "short"},
		{"too long", 7, "too ..."},
		{strings.Repeat("ü", 5), 10, strings.Repeat("ü", 5)},
		{strings.Repeat("ü", 5), 9, "üüü..."},
		{strings.Repeat("ü", 5), 8, "üü..."},
		{"a" + strings.Repeat("😀", 3), 11, "a😀..."},
		{"a\xff" + strings.Repeat("x", 9), 8, "a\xffxxx..."},
	} {
		if got := truncate(tc.in, tc.n); got != tc.want || len(got) > tc.n {
			t.Errorf("truncate(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
		}
	}
	if got := cutBytes(strings.Repeat("\x80", 20), 10); len(got) < 7 || len(got) > 10 {
		t.Errorf("cutBytes of bytes that start no character kept %d of 10", len(got))
	}
}
