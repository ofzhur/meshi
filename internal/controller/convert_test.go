// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/ofzhur/ump/pkg/provider"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

var t0 = time.Date(2026, 3, 14, 9, 26, 53, 0, time.UTC)

func testAccount() *v1alpha1.MeshiAccount {
	return &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: "inventory", Name: "robot-main", Generation: 3},
		Spec: v1alpha1.MeshiAccountSpec{
			Type:           "hetzner-robot",
			CredentialsRef: v1alpha1.SecretReference{Name: "robot-main-credentials"},
		},
	}
}

func TestHostLabels(t *testing.T) {
	acct := testAccount()
	acct.Spec.HostLabels = map[string]string{
		"team":                  "platform",
		"tier":                  "gold",
		v1alpha1.LabelAccount:   "forged",   // never over a system label
		"meshi.zhurko.de/extra": "forged",   // nor under meshi's domain
		"bad key":               "x",        // invalid keys are left out
		"zone":                  "not ok!!", // and invalid values
	}
	m := provider.Machine{ID: "2345601", Kind: provider.KindBareMetal, Location: "fsn1-dc14", Product: "AX41-NVMe"}
	// "operator" is an operator's label; an earlier sync applied
	// "old-host-label" from hostLabels, which the account no longer has
	current := map[string]string{
		"operator":            "kept",
		"old-host-label":      "gone",
		v1alpha1.LabelArch:    "stale",
		v1alpha1.LabelProduct: "stale",
	}
	got, applied := hostLabels(current, acct, m, "amd64", "old-host-label")
	want := map[string]string{
		"operator":             "kept",
		"team":                 "platform",
		"tier":                 "gold",
		v1alpha1.LabelAccount:  "robot-main",
		v1alpha1.LabelProvider: "hetzner-robot",
		v1alpha1.LabelServerID: "2345601",
		v1alpha1.LabelKind:     "bare-metal",
		v1alpha1.LabelLocation: "fsn1-dc14",
		v1alpha1.LabelProduct:  "AX41-NVMe",
		v1alpha1.LabelArch:     "amd64",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("labels\n got %v\nwant %v", got, want)
	}
	if applied != "team,tier" {
		t.Errorf("applied = %q, want team,tier", applied)
	}
	if current["old-host-label"] != "gone" {
		t.Error("hostLabels changed its input")
	}

	// no arch known: the arch label goes, the rest stays
	got, _ = hostLabels(got, acct, m, "", applied)
	if _, ok := got[v1alpha1.LabelArch]; ok {
		t.Errorf("arch label kept without an arch: %v", got)
	}
	if got["team"] != "platform" {
		t.Errorf("host label lost: %v", got)
	}
}

// TestHostLabelsBecomeInvalid: a key of hostLabels whose value becomes
// invalid is removed from the hosts like a key that left hostLabels; it
// is not left behind with its old value and forgotten.
func TestHostLabelsBecomeInvalid(t *testing.T) {
	acct := testAccount()
	m := provider.Machine{ID: "2345601"}
	acct.Spec.HostLabels = map[string]string{"env": "prod", "pool": "general"}
	labels, applied := hostLabels(map[string]string{"operator": "kept"}, acct, m, "", "")
	if labels["env"] != "prod" || applied != "env,pool" {
		t.Fatalf("labels %v, applied %q", labels, applied)
	}

	acct.Spec.HostLabels = map[string]string{"env": "has space", "pool": "general"}
	labels, applied = hostLabels(labels, acct, m, "", applied)
	if v, ok := labels["env"]; ok {
		t.Errorf("env = %q kept although its value is now invalid (labels %v)", v, labels)
	}
	if labels["pool"] != "general" || labels["operator"] != "kept" || applied != "pool" {
		t.Errorf("labels %v, applied %q", labels, applied)
	}

	// valid again: back on the hosts
	acct.Spec.HostLabels = map[string]string{"env": "staging", "pool": "general"}
	labels, applied = hostLabels(labels, acct, m, "", applied)
	if labels["env"] != "staging" || applied != "env,pool" {
		t.Errorf("labels %v, applied %q", labels, applied)
	}
}

func TestSystemLabelsSanitized(t *testing.T) {
	acct := testAccount()
	m := provider.Machine{ID: "x/1", Location: "FSN1 DC14", Product: "Server Auction"}
	got := systemLabels(acct, m, "")
	if got[v1alpha1.LabelServerID] != "x-1" || got[v1alpha1.LabelLocation] != "FSN1-DC14" || got[v1alpha1.LabelProduct] != "Server-Auction" {
		t.Errorf("labels not sanitized: %v", got)
	}
	if _, ok := got[v1alpha1.LabelKind]; ok {
		t.Errorf("empty kind label kept: %v", got)
	}
}

func TestServerName(t *testing.T) {
	robot, cloud := v1alpha1.ProviderHetznerRobot, v1alpha1.ProviderHetznerCloud
	for _, c := range []struct {
		typ      v1alpha1.ProviderType
		id, name string
		want     string
	}{
		{robot, "2345601", "fsn-worker-01", "fsn-worker-01"},
		// ump's Robot provider names a server without a name by its number
		{robot, "2345601", "2345601", ""},
		{robot, "2345601", "", ""},
		{robot, "2345601", "2345602", "2345602"},
		// a Cloud server always has a name, which may be any text
		{cloud, "51000001", "51000001", "51000001"},
		{cloud, "51000001", "web-1", "web-1"},
	} {
		if got := serverName(c.typ, provider.Machine{ID: c.id, Name: c.name}); got != c.want {
			t.Errorf("serverName(%s, %q, %q) = %q, want %q", c.typ, c.id, c.name, got, c.want)
		}
	}
}

func TestPowerFromStatus(t *testing.T) {
	for status, want := range map[string]v1alpha1.PowerState{
		"running": v1alpha1.PowerOn, "off": v1alpha1.PowerOff, "ready": v1alpha1.PowerUnknown,
		"in process": v1alpha1.PowerUnknown, "": v1alpha1.PowerUnknown,
	} {
		if got := powerFromStatus(status); got != want {
			t.Errorf("powerFromStatus(%q) = %s, want %s", status, got, want)
		}
	}
}

func TestPowerReadSince(t *testing.T) {
	listedAt := t0.Add(500 * time.Millisecond)
	op := func(action string, state v1alpha1.OperationState, finished time.Time) *v1alpha1.MeshiHost {
		h := &v1alpha1.MeshiHost{}
		h.Status.LastOperation = &v1alpha1.OperationStatus{Action: action, State: state}
		if !finished.IsZero() {
			at := metav1.NewTime(finished)
			h.Status.LastOperation.FinishedAt = &at
		}
		if state == v1alpha1.OperationRunning {
			at := metav1.NewTime(t0.Add(-time.Minute))
			h.Status.LastOperation.StartedAt = &at
		}
		return h
	}
	// a Running record left by a meshi that stopped mid-operation
	stale := op(v1alpha1.ActionPowerOff, v1alpha1.OperationRunning, time.Time{})
	stale.Status.LastOperation.StartedAt.Time = t0.Add(-OperationTimeout - time.Minute)
	cases := []struct {
		name string
		h    *v1alpha1.MeshiHost
		want bool
	}{
		{"no operation", &v1alpha1.MeshiHost{}, false},
		{"refresh", op(v1alpha1.ActionRefresh, v1alpha1.OperationSucceeded, t0.Add(time.Minute)), false},
		{"running power-off", op(v1alpha1.ActionPowerOff, v1alpha1.OperationRunning, time.Time{}), true},
		{"power-off running for longer than an operation may", stale, false},
		{"power-off after the listing", op(v1alpha1.ActionPowerOff, v1alpha1.OperationSucceeded, t0.Add(2*time.Second)), true},
		{"power-off in the listing's second", op(v1alpha1.ActionPowerOff, v1alpha1.OperationSucceeded, t0), true},
		{"power-off before the listing", op(v1alpha1.ActionPowerOff, v1alpha1.OperationSucceeded, t0.Add(-time.Second)), false},
		{"failed reboot", op(v1alpha1.ActionReboot, v1alpha1.OperationFailed, t0.Add(time.Minute)), false},
		{"pending power-on", op(v1alpha1.ActionPowerOn, v1alpha1.OperationPending, time.Time{}), false},
	}
	for _, c := range cases {
		if got := powerReadSince(c.h, listedAt); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestPriceFrom(t *testing.T) {
	if priceFrom(nil) != nil {
		t.Error("nil price converted")
	}
	for amount, want := range map[float64]string{39: "39.00", 4.5: "4.50", 7.4955: "7.4955", 0.0071: "0.0071", 104: "104.00"} {
		got := priceFrom(&provider.Price{Amount: amount, Currency: "EUR", Period: "month"})
		if got.Amount != want || got.Currency != "EUR" || got.Period != "month" {
			t.Errorf("priceFrom(%v) = %+v, want amount %s", amount, got, want)
		}
	}
}

func TestHardwareFromProvider(t *testing.T) {
	hw := &provider.Hardware{
		Source: provider.HardwareFromCatalog, Arch: "amd64",
		CPU:         provider.CPU{Model: "AMD Ryzen 5 3600", Cores: 6, Threads: 12},
		Memory:      64 << 30,
		Disks:       []provider.Disk{{Size: 512e9, Type: "nvme"}, {Size: 512e9, Type: "nvme"}},
		Description: []string{"AMD Ryzen 5 3600 Hexa-Core", "64 GB DDR4 RAM", "2 x 512 GB NVMe SSD"},
	}
	got := hardwareFromProvider(hw, t0)
	if got.Source != v1alpha1.HardwareSourceCatalog || got.Arch != "amd64" || got.CPU.Cores != 6 || got.CPU.Threads != 12 ||
		got.CPU.Model != "AMD Ryzen 5 3600" || got.Memory.String() != "64Gi" || len(got.Disks) != 2 ||
		got.Disks[0].Size.String() != "512G" || got.Disks[0].Type != "nvme" || !got.CollectedAt.Time.Equal(t0) {
		t.Errorf("hardware = %+v", got)
	}
	hw.Description[0] = "changed"
	if got.Description[0] == "changed" {
		t.Error("the description is shared with ump's")
	}
	api := hardwareFromProvider(&provider.Hardware{Source: provider.HardwareFromAPI, CPU: provider.CPU{Cores: 2, Type: "shared"}}, t0)
	if api.Source != v1alpha1.HardwareSourceAPI || api.Memory != nil || api.CPU.Type != "shared" {
		t.Errorf("api hardware = %+v", api)
	}
}

func TestMergeHardware(t *testing.T) {
	ssh := &v1alpha1.HostHardware{Source: v1alpha1.HardwareSourceSSH}
	api := &v1alpha1.HostHardware{Source: v1alpha1.HardwareSourceAPI}
	catalog := &v1alpha1.HostHardware{Source: v1alpha1.HardwareSourceCatalog}
	cases := []struct {
		current, next, want *v1alpha1.HostHardware
	}{
		{nil, catalog, catalog},
		{catalog, catalog, catalog},
		{catalog, api, api},
		{api, catalog, api},
		{ssh, api, ssh},
		{ssh, catalog, ssh},
		{api, api, api},
	}
	for _, c := range cases {
		if got := mergeHardware(c.current, c.next); got != c.want {
			t.Errorf("mergeHardware(%v, %s) = %s, want %s", c.current, c.next.Source, got.Source, c.want.Source)
		}
	}
}

type stringer struct{}

func (stringer) String() string { return "stringer" }

func TestRenderValue(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{nil, ""},
		{"text", "text"},
		{true, "yes"},
		{false, "no"},
		{provider.Bytes(64 << 30), provider.Bytes(64 << 30).String()},
		{[]string{"sw", "hw", "man"}, "sw, hw, man"},
		{[]string{}, ""},
		{16, "16"},
		{int64(2345601), "2345601"},
		{1.5, "1.5"},
		{stringer{}, "stringer"},
	}
	for _, c := range cases {
		if got := renderValue(c.in); got != c.want {
			t.Errorf("renderValue(%#v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRenderSections(t *testing.T) {
	var s provider.Section
	s.Name = "Hardware"
	s.Add("cpu", "AMD Ryzen 5 3600").Add("memory", provider.Bytes(64<<30)).Add("ecc", false)
	got := renderSections([]provider.Section{s})
	if len(got) != 1 || got[0].Name != "Hardware" || len(got[0].Fields) != 3 {
		t.Fatalf("sections = %+v", got)
	}
	f := got[0].Fields[2]
	if f.Key != "ecc" || f.Value != "no" || f.Label == "" {
		t.Errorf("field = %+v", f)
	}
}

func TestErrorClassification(t *testing.T) {
	cases := []struct {
		err         error
		rate, auth  bool
		description string
	}{
		{&provider.APIError{Provider: "hetzner-robot", Status: 403, Code: "RATE_LIMIT_EXCEEDED"}, true, false, "robot rate limit"},
		{&provider.APIError{Provider: "hetzner-cloud", Status: 429, Code: "rate_limit_exceeded"}, true, false, "cloud rate limit"},
		{fmt.Errorf("listing: %w", &provider.APIError{Status: 429}), true, false, "wrapped"},
		{&provider.APIError{Provider: "hetzner-robot", Status: 401, Code: "UNAUTHORIZED"}, false, true, "unauthorized"},
		{&provider.APIError{Provider: "hetzner-robot", Status: 403, Code: "FORBIDDEN"}, false, false, "forbidden"},
		{errors.New("connection refused"), false, false, "plain"},
		{nil, false, false, "nil"},
	}
	for _, c := range cases {
		if got := isRateLimited(c.err); got != c.rate {
			t.Errorf("%s: isRateLimited = %v", c.description, got)
		}
		if got := isAuthFailure(c.err); got != c.auth {
			t.Errorf("%s: isAuthFailure = %v", c.description, got)
		}
	}
}

func TestSetCondition(t *testing.T) {
	var conds []metav1.Condition
	if !setCondition(&conds, "Ready", metav1.ConditionTrue, "ProviderReady", "ok", 1, t0) {
		t.Fatal("a new condition is no change")
	}
	if setCondition(&conds, "Ready", metav1.ConditionTrue, "ProviderReady", "ok", 1, t0.Add(time.Hour)) {
		t.Error("the same condition again is a change")
	}
	if !conds[0].LastTransitionTime.Time.Equal(t0) {
		t.Error("the transition time moved without a transition")
	}
	setCondition(&conds, "Ready", metav1.ConditionFalse, "AuthenticationFailed", strings.Repeat("x", 40000), 2, t0.Add(time.Hour))
	if len(conds[0].Message) != 32768 || !conds[0].LastTransitionTime.Time.Equal(t0.Add(time.Hour)) || conds[0].ObservedGeneration != 2 {
		t.Errorf("condition = %+v", conds[0].LastTransitionTime)
	}
}

func TestOperationRequestOfControllers(t *testing.T) {
	a := operationRequest(v1alpha1.ActionRefresh, t0)
	b := operationRequest(v1alpha1.ActionRefresh, t0)
	if a.ID == b.ID || len(a.ID) != 16 {
		t.Errorf("ids %q %q", a.ID, b.ID)
	}
	parsed, err := v1alpha1.ParseOperationRequest(a.String())
	if err != nil || parsed.Action != v1alpha1.ActionRefresh || parsed.RequestedBy != RequestedBy || !parsed.RequestedAt.Equal(t0) {
		t.Errorf("parsed %+v, %v", parsed, err)
	}
}

func inspectableHost() *v1alpha1.MeshiHost {
	at := metav1.NewTime(t0)
	return &v1alpha1.MeshiHost{
		Status: v1alpha1.MeshiHostStatus{
			Power:          v1alpha1.PowerOn,
			Addresses:      v1alpha1.HostAddresses{IPv4: "192.0.2.11"},
			DetailsUpdated: &at,
			Hardware:       &v1alpha1.HostHardware{Source: v1alpha1.HardwareSourceCatalog},
			Conditions:     []metav1.Condition{{Type: v1alpha1.ConditionListed, Status: metav1.ConditionTrue}},
		},
	}
}

func TestInspectionDue(t *testing.T) {
	now := t0.Add(24 * time.Hour)
	if !inspectionDue(inspectableHost(), now) {
		t.Fatal("a running, described host with catalog hardware is not due")
	}
	cases := map[string]func(h *v1alpha1.MeshiHost){
		"off":      func(h *v1alpha1.MeshiHost) { h.Status.Power = v1alpha1.PowerOff },
		"no ipv4":  func(h *v1alpha1.MeshiHost) { h.Status.Addresses.IPv4 = "" },
		"not read": func(h *v1alpha1.MeshiHost) { h.Status.DetailsUpdated = nil },
		"claimed":  func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef = &corev1.ObjectReference{Name: "m"} },
		"held":     func(h *v1alpha1.MeshiHost) { h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse} },
		"archived": func(h *v1alpha1.MeshiHost) { h.Spec.Archive = &v1alpha1.HostArchive{ArchivedAt: metav1.NewTime(now)} },
		"pending":  func(h *v1alpha1.MeshiHost) { h.Annotations = map[string]string{v1alpha1.AnnotationOperation: "{}"} },
		"cleaning up": func(h *v1alpha1.MeshiHost) {
			h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "a", Action: "acquire", State: v1alpha1.OperationRunning, Step: "disarm",
				Cleanup: &v1alpha1.OperationCleanup{Reason: v1alpha1.CleanupCancelled}}
		},
		"ssh hardware": func(h *v1alpha1.MeshiHost) { h.Status.Hardware.Source = v1alpha1.HardwareSourceSSH },
		"no ssh":       runsTalos,
		"missing": func(h *v1alpha1.MeshiHost) {
			h.Status.Conditions[0].Status = metav1.ConditionFalse
		},
		"failed recently": func(h *v1alpha1.MeshiHost) {
			at := metav1.NewTime(now.Add(-10 * time.Minute))
			h.Status.LastOperation = &v1alpha1.OperationStatus{Action: v1alpha1.ActionInspect, State: v1alpha1.OperationFailed, FinishedAt: &at}
		},
		"inspected false recently": func(h *v1alpha1.MeshiHost) {
			h.Status.Conditions = append(h.Status.Conditions, metav1.Condition{
				Type: v1alpha1.ConditionInspected, Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(now.Add(-time.Minute)),
			})
		},
	}
	for name, mutate := range cases {
		h := inspectableHost()
		mutate(h)
		if inspectionDue(h, now) {
			t.Errorf("%s: due", name)
		}
	}
	h := inspectableHost()
	at := metav1.NewTime(now.Add(-InspectionRetry))
	h.Status.LastOperation = &v1alpha1.OperationStatus{Action: v1alpha1.ActionInspect, State: v1alpha1.OperationFailed, FinishedAt: &at}
	if !inspectionDue(h, now) {
		t.Error("an inspection that failed an hour ago is not retried")
	}
}

func TestHardwareSummary(t *testing.T) {
	hw := &v1alpha1.HostHardware{
		CPU:    v1alpha1.HostCPU{Model: "AMD Ryzen 5 3600 6-Core Processor", Cores: 6},
		Memory: resource.NewQuantity(64<<30, resource.BinarySI),
		Disks:  []v1alpha1.HostDisk{{Name: "nvme0n1"}, {Name: "nvme1n1"}},
	}
	got := hardwareSummary(hw)
	if !strings.HasPrefix(got, "AMD Ryzen 5 3600 6-Core Processor, 6 cores, ") || !strings.HasSuffix(got, " RAM, 2 disks") {
		t.Errorf("summary = %q", got)
	}
}

func TestSyncInterval(t *testing.T) {
	o := Options{}.withDefaults(nil)
	acct := testAccount()
	if got := o.syncInterval(acct); got != DefaultSyncInterval {
		t.Errorf("default interval = %s", got)
	}
	acct.Spec.SyncInterval = &metav1.Duration{Duration: 10 * time.Second}
	if got := o.syncInterval(acct); got != MinSyncInterval {
		t.Errorf("short interval = %s, want the minimum", got)
	}
	acct.Spec.SyncInterval = &metav1.Duration{Duration: time.Hour}
	if got := o.syncInterval(acct); got != time.Hour {
		t.Errorf("interval = %s", got)
	}
}

func TestNextSync(t *testing.T) {
	r := &AccountReconciler{Options: Options{}.withDefaults(nil)}
	interval := 15 * time.Minute
	synced := func(status metav1.ConditionStatus, reason string) *v1alpha1.MeshiAccount {
		acct := testAccount()
		acct.Status.ObservedGeneration = acct.Generation
		acct.Status.LastSyncAttempt = ptrTime(t0)
		acct.Status.Conditions = []metav1.Condition{{Type: v1alpha1.ConditionSynced, Status: status, Reason: reason}}
		return acct
	}

	if got := r.nextSync(testAccount(), interval); !got.IsZero() {
		t.Errorf("never synced: next %s", got)
	}
	ok := synced(metav1.ConditionTrue, ReasonSynced)
	if got := r.nextSync(ok, interval); !got.Equal(t0.Add(interval)) {
		t.Errorf("synced: next %s", got)
	}
	changed := ok.DeepCopy()
	changed.Generation++
	if got := r.nextSync(changed, interval); !got.IsZero() {
		t.Errorf("spec changed: next %s", got)
	}
	requested := ok.DeepCopy()
	requested.Annotations = map[string]string{v1alpha1.AnnotationSyncRequested: "2026-03-14T09:30:00Z"}
	if got := r.nextSync(requested, interval); !got.IsZero() {
		t.Errorf("sync requested: next %s", got)
	}
	requested.Status.LastSyncRequest = "2026-03-14T09:30:00Z"
	if got := r.nextSync(requested, interval); !got.Equal(t0.Add(interval)) {
		t.Errorf("request answered: next %s", got)
	}
	if got := r.nextSync(synced(metav1.ConditionFalse, ReasonRateLimited), interval); !got.Equal(t0.Add(RateLimitDelay)) {
		t.Errorf("rate limited: next %s", got)
	}

	failedAcct := synced(metav1.ConditionFalse, ReasonListFailed)
	key := types.NamespacedName{Namespace: failedAcct.Namespace, Name: failedAcct.Name}
	if got := r.nextSync(failedAcct, interval); !got.Equal(t0) {
		t.Errorf("failed before this process: next %s", got)
	}
	var waits []time.Duration
	for range 9 {
		waits = append(waits, r.failed(key, interval))
	}
	want := []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second,
		320 * time.Second, 640 * time.Second, interval, interval}
	if !reflect.DeepEqual(waits, want) {
		t.Errorf("backoff %v, want %v", waits, want)
	}
	if got := r.nextSync(failedAcct, interval); !got.Equal(t0.Add(interval)) {
		t.Errorf("failed: next %s", got)
	}
	r.setFailures(key, 0)
	if got := r.backoff(key, interval); got != 0 {
		t.Errorf("backoff after success = %s", got)
	}
}

func TestOperationStatus(t *testing.T) {
	req := &v1alpha1.OperationRequest{ID: "a1", Action: v1alpha1.ActionReboot, RequestedBy: "admin", RequestedAt: t0}
	started := metav1.NewTime(t0.Add(time.Second))
	st := operationStatus(req, v1alpha1.OperationRunning, "", &started, nil)
	if st.ID != "a1" || st.Action != v1alpha1.ActionReboot || st.RequestedBy != "admin" || !st.RequestedAt.Time.Equal(t0) ||
		st.StartedAt != &started || st.FinishedAt != nil || st.State != v1alpha1.OperationRunning {
		t.Errorf("status = %+v", st)
	}
	if st := operationStatus(&v1alpha1.OperationRequest{ID: "b"}, v1alpha1.OperationFailed, "x", nil, nil); st.RequestedAt != nil {
		t.Errorf("zero request time kept: %+v", st)
	}
}
