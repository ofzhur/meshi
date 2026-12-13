// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

const ns = "meshi-system"

var t0 = time.Date(2026, 5, 4, 10, 0, 0, 0, time.UTC)

func newScheme(t testing.TB) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := authv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func localUser(name string) *authv1alpha1.MeshiUser {
	return &authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID("uid-" + name)},
		Spec: authv1alpha1.MeshiUserSpec{
			Type:        authv1alpha1.UserLocal,
			DisplayName: "User " + name,
			Email:       name + "@example.com",
		},
	}
}

func roleBinding(name string, role authz.Role, namespaces []string, users ...string) *authv1alpha1.MeshiRoleBinding {
	b := &authv1alpha1.MeshiRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec:       authv1alpha1.MeshiRoleBindingSpec{Role: string(role), Namespaces: namespaces},
	}
	for _, u := range users {
		b.Spec.Subjects = append(b.Spec.Subjects, authv1alpha1.Subject{Kind: authv1alpha1.SubjectUser, Name: u})
	}
	return b
}

func configBinding(name string, role authz.Role, namespaces []string, users ...string) authz.Binding {
	b := authz.Binding{Name: name, Role: role, Namespaces: namespaces}
	for _, u := range users {
		b.Subjects = append(b.Subjects, authv1alpha1.Subject{Kind: authv1alpha1.SubjectUser, Name: u})
	}
	return b
}

// logLines is a logr sink that keeps the lines it gets.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lines = append(l.lines, args)
	}, funcr.Options{})
}

func (l *logLines) containing(s string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range l.lines {
		if strings.Contains(line, s) {
			out = append(out, line)
		}
	}
	return out
}

func TestAccessText(t *testing.T) {
	if got := AccessText(authz.Grants{}); got != "" {
		t.Errorf("no grants: %q", got)
	}
	g := authz.Grants{Roles: []authz.RoleGrant{
		{Role: authz.RoleAdmin, Namespaces: []string{"*"}},
		{Role: authz.RoleViewer, Namespaces: []string{"team-a", "team-b"}},
	}}
	if got, want := AccessText(g), "admin(*), viewer(team-a,team-b)"; got != want {
		t.Errorf("AccessText = %q, want %q", got, want)
	}

	var many []string
	for i := 0; i < 200; i++ {
		many = append(many, "namespace-"+strings.Repeat("x", i%7)+string(rune('a'+i%26)))
	}
	long := AccessText(authz.Grants{Roles: []authz.RoleGrant{{Role: authz.RoleViewer, Namespaces: many}}})
	if len(long) > MaxAccessLength || !strings.HasSuffix(long, "...") || !strings.HasPrefix(long, "viewer(namespace-") {
		t.Errorf("long summary: %d characters, %q...", len(long), long[:40])
	}
	if strings.Contains(strings.TrimSuffix(long, "..."), ",...") {
		t.Errorf("the summary is cut after a comma: %q", long[len(long)-20:])
	}
}

func entry(manager string, at time.Time, fields string, subresource string) metav1.ManagedFieldsEntry {
	mt := metav1.NewTime(at)
	return metav1.ManagedFieldsEntry{
		Manager: manager, Operation: metav1.ManagedFieldsOperationUpdate, APIVersion: authv1alpha1.GroupVersion.String(),
		Time: &mt, FieldsType: "FieldsV1", FieldsV1: &metav1.FieldsV1{Raw: []byte(fields)}, Subresource: subresource,
	}
}

func TestWrittenBy(t *testing.T) {
	b := roleBinding("ops", authz.RoleViewer, []string{"*"}, "alice")
	if got := WrittenBy(b); got != "" {
		t.Errorf("no managedFields: %q", got)
	}
	b.ManagedFields = []metav1.ManagedFieldsEntry{
		entry("meshi", t0, `{"f:spec":{}}`, ""),
		entry("kubectl-edit", t0.Add(time.Minute), `{"f:spec":{"f:role":{}}}`, ""),
		// Status writes do not count.
		entry("meshi", t0.Add(time.Hour), `{"f:status":{}}`, "status"),
	}
	if got := WrittenBy(b); got != "kubectl-edit" {
		t.Errorf("WrittenBy = %q, want kubectl-edit", got)
	}
	b.ManagedFields = append(b.ManagedFields, entry("meshi", t0.Add(2*time.Minute), `{"f:spec":{"f:role":{}}}`, ""))
	if got := WrittenBy(b); got != "meshi" {
		t.Errorf("WrittenBy = %q, want meshi", got)
	}
}

func TestChangedBy(t *testing.T) {
	before := []metav1.ManagedFieldsEntry{
		entry("meshi", t0, `{"f:spec":{}}`, ""),
		entry("meshi", t0, `{"f:status":{}}`, "status"),
	}
	cases := []struct {
		name  string
		after []metav1.ManagedFieldsEntry
		want  string
	}{
		{"nothing changed", before, ""},
		{"status only", []metav1.ManagedFieldsEntry{before[0], entry("kubectl", t0.Add(time.Second), `{"f:status":{"f:access":{}}}`, "status")}, ""},
		{"a new manager", []metav1.ManagedFieldsEntry{before[0], entry("kubectl-edit", t0.Add(time.Second), `{"f:spec":{"f:role":{}}}`, "")}, "kubectl-edit"},
		{"meshi again", []metav1.ManagedFieldsEntry{entry("meshi", t0.Add(time.Second), `{"f:spec":{}}`, "")}, "meshi"},
		{"meshi's fields grow", []metav1.ManagedFieldsEntry{entry("meshi", t0, `{"f:spec":{"f:role":{}}}`, "")}, "meshi"},
		{"an entry went away", nil, "meshi"},
		{"newest of two", []metav1.ManagedFieldsEntry{
			entry("argocd", t0.Add(time.Second), `{"f:spec":{}}`, ""),
			entry("kubectl", t0.Add(2*time.Second), `{"f:spec":{}}`, ""),
		}, "kubectl"},
	}
	for _, c := range cases {
		if got := changedBy(before, c.after); got != c.want {
			t.Errorf("%s: changedBy = %q, want %q", c.name, got, c.want)
		}
	}

	// Within one second: the manager that takes fields over is the
	// writer, not the one that loses them.
	two := []metav1.ManagedFieldsEntry{entry("meshi", t0, `{"f:spec":{".":{},"f:role":{},"f:namespaces":{}}}`, "")}
	cases = []struct {
		name  string
		after []metav1.ManagedFieldsEntry
		want  string
	}{
		{"fields taken over", []metav1.ManagedFieldsEntry{
			entry("kubectl-edit", t0, `{"f:spec":{"f:role":{}}}`, ""),
			entry("meshi", t0, `{"f:spec":{".":{},"f:namespaces":{}}}`, ""),
		}, "kubectl-edit"},
		{"taken over, listed last", []metav1.ManagedFieldsEntry{
			entry("meshi", t0, `{"f:spec":{".":{},"f:namespaces":{}}}`, ""),
			entry("kubectl-edit", t0, `{"f:spec":{"f:role":{}}}`, ""),
		}, "kubectl-edit"},
		{"own fields removed", []metav1.ManagedFieldsEntry{entry("meshi", t0, `{"f:spec":{".":{},"f:role":{}}}`, "")}, "meshi"},
		{"field sets that do not parse", []metav1.ManagedFieldsEntry{entry("meshi", t0, `not json`, "")}, "meshi"},
	}
	for _, c := range cases {
		if got := changedBy(two, c.after); got != c.want {
			t.Errorf("%s: changedBy = %q, want %q", c.name, got, c.want)
		}
	}
}

func newExternalChange(t *testing.T) (*ExternalChange, *audit.MemoryRecorder) {
	t.Helper()
	rec := &audit.MemoryRecorder{}
	e, err := NewExternalChange(ExternalChangeOptions{
		Namespace: ns, Informers: &fakeInformers{}, Managers: []string{FieldManager, "meshi-test"}, Recorder: rec,
	})
	if err != nil {
		t.Fatal(err)
	}
	return e, rec
}

func TestExternalChangeRecords(t *testing.T) {
	e, rec := newExternalChange(t)

	// Made by meshi: nothing.
	own := roleBinding("own", authz.RoleViewer, []string{"*"}, "alice")
	own.ManagedFields = []metav1.ManagedFieldsEntry{entry("meshi", t0, `{"f:spec":{}}`, "")}
	e.Added(own)
	// Made by the program name of meshi: nothing.
	byProgram := localUser("bob")
	byProgram.ManagedFields = []metav1.ManagedFieldsEntry{entry("meshi-test", t0, `{"f:spec":{}}`, "")}
	e.Added(byProgram)
	// In another namespace: nothing.
	other := roleBinding("elsewhere", authz.RoleViewer, []string{"*"}, "alice")
	other.Namespace = "default"
	other.ManagedFields = []metav1.ManagedFieldsEntry{entry("kubectl-create", t0, `{"f:spec":{}}`, "")}
	e.Added(other)
	if got := rec.Events(); len(got) != 0 {
		t.Fatalf("events for meshi's own objects: %+v", got)
	}

	// Made with kubectl.
	made := roleBinding("ops", authz.RoleAdmin, []string{"*"}, "alice")
	made.ManagedFields = []metav1.ManagedFieldsEntry{entry("kubectl-create", t0, `{"f:spec":{}}`, "")}
	e.Added(made)
	evs := rec.Named(audit.ExternalChange)
	if len(evs) != 1 {
		t.Fatalf("events after a kubectl create: %+v", rec.Events())
	}
	ev := evs[0]
	if ev.Actor.Name != "kubernetes:kubectl-create" || ev.Actor.Kind != audit.KindKubernetes ||
		ev.Target == nil || ev.Target.Kind != "MeshiRoleBinding" || ev.Target.Name != "ops" || ev.Target.Namespace != ns ||
		ev.Details["change"] != "created" || ev.Details["before"] != "" || !strings.Contains(ev.Details["after"], `"role":"admin"`) {
		t.Errorf("created event: %+v", ev)
	}

	// A status write: nothing.
	status := byProgram.DeepCopy()
	status.Status.Access = "viewer(*)"
	status.ManagedFields = append(status.ManagedFields, entry("kubectl", t0.Add(time.Second), `{"f:status":{}}`, "status"))
	e.Updated(byProgram, status)
	// A spec change by meshi: nothing.
	ownChanged := own.DeepCopy()
	ownChanged.Spec.Role = string(authz.RoleOperator)
	ownChanged.ManagedFields = []metav1.ManagedFieldsEntry{entry("meshi", t0.Add(time.Second), `{"f:spec":{}}`, "")}
	e.Updated(own, ownChanged)
	if got := rec.Named(audit.ExternalChange); len(got) != 1 {
		t.Fatalf("events after meshi's own writes: %+v", got)
	}

	// A spec change with kubectl edit.
	edited := ownChanged.DeepCopy()
	edited.Spec.Role = string(authz.RoleAdmin)
	edited.Labels = map[string]string{"team": "ops"}
	edited.ManagedFields = append(edited.ManagedFields, entry("kubectl-edit", t0.Add(2*time.Second), `{"f:spec":{"f:role":{}}}`, ""))
	e.Updated(ownChanged, edited)
	evs = rec.Named(audit.ExternalChange)
	if len(evs) != 2 {
		t.Fatalf("events after kubectl edit: %+v", evs)
	}
	ev = evs[1]
	if ev.Actor.Name != "kubernetes:kubectl-edit" || ev.Details["change"] != "updated" || ev.Details["fields"] != "spec,labels" ||
		!strings.Contains(ev.Details["before"], `"role":"operator"`) || !strings.Contains(ev.Details["after"], `"role":"admin"`) {
		t.Errorf("updated event: %+v", ev)
	}

	// The same manager writes the same fields again within the second.
	again := edited.DeepCopy()
	again.Spec.Role = string(authz.RoleViewer)
	e.Updated(edited, again)
	evs = rec.Named(audit.ExternalChange)
	if len(evs) != 3 || evs[2].Actor.Name != "kubernetes:kubectl-edit" {
		t.Fatalf("events after a second edit in the same second: %+v", evs)
	}
	// ... and meshi does: nothing.
	ownAgain := ownChanged.DeepCopy()
	ownAgain.Spec.Role = string(authz.RoleViewer)
	e.Updated(ownChanged, ownAgain)
	if got := rec.Named(audit.ExternalChange); len(got) != 3 {
		t.Fatalf("events after meshi's second write in the same second: %+v", got)
	}
}

func TestExternalChangeDeletions(t *testing.T) {
	e, rec := newExternalChange(t)
	now := metav1.NewTime(t0)

	// Deleted through meshi's API: the annotation, then the deletion.
	api := localUser("alice")
	api.Finalizers = []string{"auth.meshi.zhurko.de/credentials"}
	api.ManagedFields = []metav1.ManagedFieldsEntry{entry("meshi", t0, `{"f:spec":{}}`, "")}
	marked := api.DeepCopy()
	marked.Annotations = map[string]string{AnnotationDeletedBy: "user:carol"}
	marked.ManagedFields = append(marked.ManagedFields, entry("meshi", t0.Add(time.Second), `{"f:metadata":{"f:annotations":{}}}`, ""))
	// managedFields keys by manager, operation and API version: one entry.
	marked.ManagedFields = marked.ManagedFields[1:]
	e.Updated(api, marked)
	deleting := marked.DeepCopy()
	deleting.DeletionTimestamp = &now
	e.Updated(marked, deleting)
	released := deleting.DeepCopy()
	released.Finalizers = nil
	released.ManagedFields = append(released.ManagedFields, entry("meshi-test", t0.Add(2*time.Second), `{"f:metadata":{"f:finalizers":{}}}`, ""))
	e.Updated(deleting, released)
	e.Deleted(released)
	if got := rec.Events(); len(got) != 0 {
		t.Fatalf("events for a deletion through meshi's API: %+v", got)
	}

	// Deleted with kubectl, held by a finalizer: recorded once, when the
	// deletion starts.
	kubectl := localUser("bob")
	kubectl.Finalizers = []string{"auth.meshi.zhurko.de/credentials"}
	kubectl.ManagedFields = []metav1.ManagedFieldsEntry{entry("meshi", t0, `{"f:spec":{}}`, "")}
	gone := kubectl.DeepCopy()
	gone.DeletionTimestamp = &now
	e.Updated(kubectl, gone)
	freed := gone.DeepCopy()
	freed.Finalizers = nil
	freed.ManagedFields = append(freed.ManagedFields, entry("meshi-test", t0.Add(time.Second), `{"f:metadata":{"f:finalizers":{}}}`, ""))
	e.Updated(gone, freed)
	e.Deleted(freed)
	evs := rec.Named(audit.ExternalChange)
	if len(evs) != 1 {
		t.Fatalf("events for a kubectl delete: %+v", evs)
	}
	if ev := evs[0]; ev.Actor.Name != "kubernetes:unknown" || ev.Details["change"] != "deleted" ||
		ev.Details["fields"] != "deletion" || ev.Target.Kind != "MeshiUser" || ev.Target.Name != "bob" {
		t.Errorf("deleted event: %+v", ev)
	}

	// Deleted with kubectl, no finalizer: the delete event alone, also
	// when the informer missed the final state.
	b := roleBinding("ops", authz.RoleAdmin, []string{"*"}, "alice")
	b.UID = "uid-ops"
	e.Deleted(toolscache.DeletedFinalStateUnknown{Key: ns + "/ops", Obj: b})
	evs = rec.Named(audit.ExternalChange)
	if len(evs) != 2 || evs[1].Target.Name != "ops" || !strings.Contains(evs[1].Details["before"], `"role":"admin"`) {
		t.Fatalf("events for a kubectl delete of a binding: %+v", evs)
	}
	// Through meshi's API, no finalizer.
	m := roleBinding("api", authz.RoleAdmin, []string{"*"}, "alice")
	m.Annotations = map[string]string{AnnotationDeletedBy: "user:carol"}
	e.Deleted(m)
	if got := rec.Named(audit.ExternalChange); len(got) != 2 {
		t.Fatalf("events after meshi's own delete: %+v", got)
	}

	// Setting the annotation with kubectl is a change of its own.
	forged := roleBinding("forged", authz.RoleAdmin, []string{"*"}, "alice")
	forged.ManagedFields = []metav1.ManagedFieldsEntry{entry("meshi", t0, `{"f:spec":{}}`, "")}
	annotated := forged.DeepCopy()
	annotated.Annotations = map[string]string{AnnotationDeletedBy: "user:carol"}
	annotated.ManagedFields = append(annotated.ManagedFields, entry("kubectl-annotate", t0.Add(time.Second), `{"f:metadata":{}}`, ""))
	e.Updated(forged, annotated)
	evs = rec.Named(audit.ExternalChange)
	if len(evs) != 3 || evs[2].Actor.Name != "kubernetes:kubectl-annotate" || evs[2].Details["fields"] != "annotations" {
		t.Fatalf("events after kubectl annotate: %+v", evs)
	}
}

// fakeInformers hands out fakeInformer and remembers the handlers.
type fakeInformers struct {
	mu        sync.Mutex
	informers map[string]*fakeInformer
}

func (f *fakeInformers) GetInformer(_ context.Context, obj client.Object, _ ...cache.InformerGetOption) (cache.Informer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.informers == nil {
		f.informers = map[string]*fakeInformer{}
	}
	key := strings.TrimPrefix(strings.TrimPrefix(typeName(obj), "*"), "v1alpha1.")
	if f.informers[key] == nil {
		f.informers[key] = &fakeInformer{}
	}
	return f.informers[key], nil
}

func (f *fakeInformers) get(kind string) *fakeInformer {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.informers[kind]
}

func typeName(obj client.Object) string {
	switch obj.(type) {
	case *authv1alpha1.MeshiUser:
		return "MeshiUser"
	case *authv1alpha1.MeshiRoleBinding:
		return "MeshiRoleBinding"
	}
	return "other"
}

type fakeInformer struct {
	cache.Informer
	mu       sync.Mutex
	handlers []toolscache.ResourceEventHandler
}

type fakeRegistration struct {
	toolscache.ResourceEventHandlerRegistration
	i int
}

func (f *fakeInformer) AddEventHandler(h toolscache.ResourceEventHandler) (toolscache.ResourceEventHandlerRegistration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers = append(f.handlers, h)
	return fakeRegistration{i: len(f.handlers) - 1}, nil
}

func (f *fakeInformer) RemoveEventHandler(r toolscache.ResourceEventHandlerRegistration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[r.(fakeRegistration).i] = nil
	return nil
}

func (f *fakeInformer) handler() toolscache.ResourceEventHandler {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.handlers) == 0 {
		return nil
	}
	return f.handlers[0]
}

func TestExternalChangeStart(t *testing.T) {
	informers := &fakeInformers{}
	rec := &audit.MemoryRecorder{}
	e, err := NewExternalChange(ExternalChangeOptions{Namespace: ns, Informers: informers, Recorder: rec})
	if err != nil {
		t.Fatal(err)
	}
	if !e.NeedLeaderElection() {
		t.Error("ExternalChange runs on every replica")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- e.Start(ctx) }()
	var users, bindings *fakeInformer
	deadline := time.Now().Add(5 * time.Second)
	for {
		users, bindings = informers.get("MeshiUser"), informers.get("MeshiRoleBinding")
		if bindings != nil && bindings.handler() != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Start registered no handler")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if users == nil || users.handler() == nil {
		t.Fatal("no handler for MeshiUsers")
	}

	// Objects in the initial list are not changes.
	made := roleBinding("ops", authz.RoleAdmin, []string{"*"}, "alice")
	made.ManagedFields = []metav1.ManagedFieldsEntry{entry("kubectl-create", t0, `{"f:spec":{}}`, "")}
	bindings.handler().OnAdd(made, true)
	if got := rec.Events(); len(got) != 0 {
		t.Fatalf("events for the initial list: %+v", got)
	}
	bindings.handler().OnAdd(made, false)
	if got := rec.Named(audit.ExternalChange); len(got) != 1 {
		t.Fatalf("events for a new object: %+v", got)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if users.handler() != nil || bindings.handler() != nil {
		t.Error("the handlers stay registered after Start returned")
	}
}

func TestOwnManagers(t *testing.T) {
	got := OwnManagers()
	if len(got) == 0 || got[0] != FieldManager {
		t.Fatalf("OwnManagers = %v", got)
	}
	if program := filepath.Base(os.Args[0]); program != FieldManager && (len(got) != 2 || got[1] != program) {
		t.Errorf("OwnManagers = %v, want the program name %q too", got, program)
	}
}

func TestOptionsRequired(t *testing.T) {
	if _, err := NewExternalChange(ExternalChangeOptions{Informers: &fakeInformers{}, Recorder: &audit.MemoryRecorder{}}); err == nil {
		t.Error("NewExternalChange without a namespace")
	}
	if _, err := NewExternalChange(ExternalChangeOptions{Namespace: ns, Recorder: &audit.MemoryRecorder{}}); err == nil {
		t.Error("NewExternalChange without informers")
	}
	if _, err := NewExternalChange(ExternalChangeOptions{Namespace: ns, Informers: &fakeInformers{}}); err == nil {
		t.Error("NewExternalChange without a recorder")
	}
	c := fake.NewClientBuilder().WithScheme(newScheme(t)).Build()
	a := authz.NewBindingAuthorizer(ns, nil)
	if _, err := NewAccessSummary(AccessSummaryOptions{Client: c, Bindings: a}); err == nil {
		t.Error("NewAccessSummary without a namespace")
	}
	if _, err := NewAccessSummary(AccessSummaryOptions{Namespace: ns, Bindings: a}); err == nil {
		t.Error("NewAccessSummary without a client")
	}
	if _, err := NewAccessSummary(AccessSummaryOptions{Namespace: ns, Client: c}); err == nil {
		t.Error("NewAccessSummary without bindings")
	}
}

func TestAccessSummaryRun(t *testing.T) {
	ctx := context.Background()
	alice, bob, carol := localUser("alice"), localUser("bob"), localUser("carol")
	carol.Status.Access = "viewer(*)"
	c := fake.NewClientBuilder().WithScheme(newScheme(t)).
		WithObjects(alice, bob, carol).WithStatusSubresource(&authv1alpha1.MeshiUser{}).Build()

	a := authz.NewBindingAuthorizer(ns, func() time.Time { return t0 })
	a.SetConfiguration([]authz.Binding{
		configBinding("admins", authz.RoleAdmin, []string{"*"}, "alice"),
		configBinding("ghosts", authz.RoleViewer, []string{"*"}, "ghost", "alice"),
	}, nil)
	a.SetBootstrap("bob", bob.UID)
	a.SetRoleBindings([]authv1alpha1.MeshiRoleBinding{*roleBinding("team", authz.RoleViewer, []string{"team-b", "team-a"}, "alice")})

	logs := &logLines{}
	s, err := NewAccessSummary(AccessSummaryOptions{Namespace: ns, Client: c, Bindings: a, Log: logs.logger(), Now: func() time.Time { return t0 }})
	if err != nil {
		t.Fatal(err)
	}
	if !s.NeedLeaderElection() {
		t.Error("AccessSummary runs on every replica")
	}
	n, err := s.Run(ctx)
	if err != nil || n != 3 {
		t.Fatalf("Run = %d, %v; want 3 users written", n, err)
	}
	want := map[string]string{
		"alice": "viewer(*), admin(*)",
		"bob":   "admin(*), user-admin(*)",
		"carol": "",
	}
	for name := range want {
		var u authv1alpha1.MeshiUser
		if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &u); err != nil {
			t.Fatal(err)
		}
		// The order is the role table's.
		w := AccessText(a.Snapshot().Grants(authz.PrincipalOfUser(&u), t0))
		if u.Status.Access != w {
			t.Errorf("%s: status.access = %q, want %q", name, u.Status.Access, w)
		}
		if (want[name] == "") != (u.Status.Access == "") {
			t.Errorf("%s: status.access = %q, want %q", name, u.Status.Access, want[name])
		}
	}
	if got := logs.containing("names a user that does not exist"); len(got) != 1 || !strings.Contains(got[0], `"ghost"`) ||
		!strings.Contains(got[0], `"ghosts"`) {
		t.Errorf("WARNING lines: %v", got)
	}

	// Nothing changed: nothing written, no WARNING again.
	if n, err := s.Run(ctx); err != nil || n != 0 {
		t.Fatalf("second Run = %d, %v", n, err)
	}
	if got := logs.containing("names a user that does not exist"); len(got) != 1 {
		t.Errorf("WARNING lines after the second pass: %v", got)
	}

	// The user is made: the WARNING goes; it comes back when the user
	// goes again.
	ghost := localUser("ghost")
	if err := c.Create(ctx, ghost); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Run(ctx); err != nil || n != 1 {
		t.Fatalf("Run after the user was made = %d, %v", n, err)
	}
	if err := c.Delete(ctx, ghost); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got := logs.containing("names a user that does not exist"); len(got) != 2 {
		t.Errorf("WARNING lines after the user went: %v", got)
	}

	// The bootstrap user's grant goes: so does the summary.
	a.SetBootstrap("", "")
	if n, err := s.Run(ctx); err != nil || n != 1 {
		t.Fatalf("Run after the bootstrap grant went = %d, %v", n, err)
	}
	var u authv1alpha1.MeshiUser
	if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "bob"}, &u); err != nil {
		t.Fatal(err)
	}
	if u.Status.Access != "" {
		t.Errorf("bob's status.access = %q after the bootstrap grant went", u.Status.Access)
	}
}

func TestAccessSummaryStart(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(newScheme(t)).
		WithObjects(localUser("alice")).WithStatusSubresource(&authv1alpha1.MeshiUser{}).Build()
	a := authz.NewBindingAuthorizer(ns, nil)
	a.SetConfiguration([]authz.Binding{configBinding("admins", authz.RoleAdmin, []string{"*"}, "alice")}, nil)
	s, err := NewAccessSummary(AccessSummaryOptions{Namespace: ns, Client: c, Bindings: a, Interval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- s.Start(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var u authv1alpha1.MeshiUser
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "alice"}, &u); err != nil {
			t.Fatal(err)
		}
		if u.Status.Access == "admin(*)" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status.access = %q", u.Status.Access)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestAgainstAPIServer runs both against a real kube-apiserver
// (KUBEBUILDER_ASSETS, e.g. bin/k8s/1.34.1) with meshi's CRDs: the API
// server's managedFields tell meshi's writes from kubectl's, and the
// CRD takes the access summary. It is skipped with -short or without
// KUBEBUILDER_ASSETS.
func TestAgainstAPIServer(t *testing.T) {
	if testing.Short() {
		t.Skip("envtest does not run with -short")
	}
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set: envtest needs kube-apiserver and etcd")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	scheme := newScheme(t)
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	testEnv := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
		Scheme:                scheme,
	}
	cfg, err := testEnv.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = testEnv.Stop() }()

	direct, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	if err := direct.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
		t.Fatal(err)
	}
	informers, err := cache.New(cfg, cache.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = informers.Start(ctx) }()

	rec := &audit.MemoryRecorder{}
	e, err := NewExternalChange(ExternalChangeOptions{Namespace: ns, Informers: informers, Recorder: rec})
	if err != nil {
		t.Fatal(err)
	}
	// Register the handler before the writes, as Start does.
	for _, obj := range []client.Object{&authv1alpha1.MeshiUser{}, &authv1alpha1.MeshiRoleBinding{}} {
		inf, err := informers.GetInformer(ctx, obj)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := inf.AddEventHandler(e.Handler()); err != nil {
			t.Fatal(err)
		}
	}
	if !informers.WaitForCacheSync(ctx) {
		t.Fatal("the cache did not sync")
	}

	eventually := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("%s: events %+v", what, rec.Named(audit.ExternalChange))
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	external := func() []audit.Event { return rec.Named(audit.ExternalChange) }
	settle := func() { time.Sleep(300 * time.Millisecond) }
	meshi := client.FieldOwner(FieldManager)

	// meshi's API makes a binding and a user: nothing.
	own := roleBinding("own", authz.RoleViewer, []string{"*"}, "alice")
	if err := direct.Create(ctx, own, meshi); err != nil {
		t.Fatal(err)
	}
	alice := localUser("alice")
	alice.UID = ""
	if err := direct.Create(ctx, alice, meshi); err != nil {
		t.Fatal(err)
	}
	// A write that names no field manager (as local's controller does)
	// carries the program name: meshi's own.
	alice.Spec.DisplayName = "Alice Example"
	if err := direct.Update(ctx, alice); err != nil {
		t.Fatal(err)
	}

	// The access summary: a status write, not a change.
	a := authz.NewBindingAuthorizer(ns, nil)
	a.SetRoleBindings([]authv1alpha1.MeshiRoleBinding{*own})
	s, err := NewAccessSummary(AccessSummaryOptions{Namespace: ns, Client: direct, Bindings: a})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.Run(ctx); err != nil || n != 1 {
		t.Fatalf("AccessSummary.Run = %d, %v", n, err)
	}
	stored := &authv1alpha1.MeshiUser{}
	if err := direct.Get(ctx, client.ObjectKeyFromObject(alice), stored); err != nil {
		t.Fatal(err)
	}
	if stored.Status.Access != "viewer(*)" {
		t.Errorf("status.access = %q", stored.Status.Access)
	}
	if WrittenBy(stored) == "" || !e.own(WrittenBy(stored)) {
		t.Errorf("the user was last written by %q, not by meshi (%v)", WrittenBy(stored), e.managers)
	}
	settle()
	if got := external(); len(got) != 0 {
		t.Fatalf("events for meshi's own writes: %+v", got)
	}

	// kubectl edit changes the binding.
	edited := &authv1alpha1.MeshiRoleBinding{}
	if err := direct.Get(ctx, client.ObjectKeyFromObject(own), edited); err != nil {
		t.Fatal(err)
	}
	edited.Spec.Role = string(authz.RoleAdmin)
	if err := direct.Update(ctx, edited, client.FieldOwner("kubectl-edit")); err != nil {
		t.Fatal(err)
	}
	eventually("kubectl edit", func() bool { return len(external()) == 1 })
	if ev := external()[0]; ev.Actor.Name != "kubernetes:kubectl-edit" || ev.Details["change"] != "updated" ||
		!strings.Contains(ev.Details["before"], `"role":"viewer"`) || !strings.Contains(ev.Details["after"], `"role":"admin"`) {
		t.Errorf("event of kubectl edit: %+v", ev)
	}

	// kubectl create.
	made := roleBinding("made", authz.RoleOperator, []string{"team-a"}, "alice")
	if err := direct.Create(ctx, made, client.FieldOwner("kubectl-create")); err != nil {
		t.Fatal(err)
	}
	eventually("kubectl create", func() bool { return len(external()) == 2 })
	if ev := external()[1]; ev.Actor.Name != "kubernetes:kubectl-create" || ev.Details["change"] != "created" || ev.Target.Name != "made" {
		t.Errorf("event of kubectl create: %+v", ev)
	}
	if WrittenBy(made) != "kubectl-create" {
		t.Errorf("WrittenBy = %q after kubectl create", WrittenBy(made))
	}

	// meshi's API deletes a binding: the annotation, then the deletion.
	if err := direct.Patch(ctx, made, client.RawPatch(types.MergePatchType,
		[]byte(`{"metadata":{"annotations":{"`+AnnotationDeletedBy+`":"user:carol"}}}`)), meshi); err != nil {
		t.Fatal(err)
	}
	if err := direct.Delete(ctx, made, client.Preconditions{UID: &made.UID, ResourceVersion: &made.ResourceVersion}); err != nil {
		t.Fatal(err)
	}
	// kubectl deletes the other.
	if err := direct.Delete(ctx, edited); err != nil {
		t.Fatal(err)
	}
	eventually("kubectl delete", func() bool { return len(external()) == 3 })
	settle()
	evs := external()
	if len(evs) != 3 {
		t.Fatalf("events after the deletions: %+v", evs)
	}
	if ev := evs[2]; ev.Actor.Name != "kubernetes:unknown" || ev.Details["change"] != "deleted" || ev.Target.Name != "own" {
		t.Errorf("event of kubectl delete: %+v", ev)
	}
}
