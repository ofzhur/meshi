// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package contract

import (
	"bytes"
	"net/http"
	"slices"
	"strings"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
)

func (h *harness) secret(name string, data map[string][]byte) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: h.ns, Name: name}, Data: data}
}

func testSecrets(h *harness) {
	s := h.secret("robot-main-credentials", map[string][]byte{"username": []byte("u"), "binary": {0, 1, 255}})
	s.StringData = map[string]string{"password": "example", "username": "wins"}
	created(h, s)
	for what, got := range map[string]*corev1.Secret{"created": s, "read": get(h, s)} {
		if string(got.Data["password"]) != "example" || string(got.Data["username"]) != "wins" || !bytes.Equal(got.Data["binary"], []byte{0, 1, 255}) ||
			len(got.StringData) != 0 || got.Type != corev1.SecretTypeOpaque || got.UID == "" || got.Generation != 0 {
			h.Errorf("%s: %+v", what, got.ObjectMeta)
		}
	}
	before := s.DeepCopy()
	delete(s.Data, "binary")
	s.Data["password"] = []byte("changed")
	h.must(h.c.Patch(h.ctx, s, client.MergeFrom(before)))
	if got := get(h, s); len(got.Data) != 2 || string(got.Data["password"]) != "changed" {
		h.Errorf("patched: %d keys", len(got.Data))
	}
	// Two kinds of update: with the resourceVersion, and over anything.
	stale := s.DeepCopy()
	stale.ResourceVersion = before.ResourceVersion
	h.wantError("an old resourceVersion", h.c.Update(h.ctx, stale), apierrors.IsConflict)
	blind := h.secret(s.Name, map[string][]byte{"password": []byte("blind")})
	h.must(h.c.Update(h.ctx, blind))
	if got := get(h, s); len(got.Data) != 1 || got.UID != s.UID {
		h.Errorf("a blind update: %+v", got.ObjectMeta)
	}
	var list corev1.SecretList
	h.must(h.c.List(h.ctx, &list, client.InNamespace(h.ns)))
	if len(list.Items) != 1 || string(list.Items[0].Data["password"]) != "blind" {
		h.Errorf("list: %d items", len(list.Items))
	}

	typed := get(h, s)
	typed.Type = "another"
	h.wantFields("another type", h.c.Update(h.ctx, typed), "type")
	h.wantFields("a key that is none", h.c.Create(h.ctx, h.secret("wrong", map[string][]byte{"a key": nil})), "data[a key]")
	h.wantFields("too much data", h.c.Create(h.ctx, h.secret("big", map[string][]byte{"k": make([]byte, corev1.MaxSecretSize+1)})), "data")
	frozen := h.secret("frozen", map[string][]byte{"k": []byte("v")})
	frozen.Immutable = new(true)
	created(h, frozen)
	frozen.Data["k"] = []byte("w")
	h.wantFields("a change of an immutable secret", h.c.Update(h.ctx, frozen), "data")
	if h.database() {
		// An API server takes it. meshi sends none, and the errors of the
		// library that applies it quote the secret.
		err := h.c.Patch(h.ctx, get(h, s), client.RawPatch(types.StrategicMergePatchType, []byte(`{"metadata":{"labels":{"a":"b"}}}`)))
		h.wantError("a strategic merge patch", err, apierrors.IsUnsupportedMediaType)
	}
	h.must(h.c.Delete(h.ctx, s))
	h.wantError("get", h.c.Get(h.ctx, client.ObjectKeyFromObject(s), s), apierrors.IsNotFound)
}

// testSecretTypes: the types of the Secrets that meshi writes need their
// keys.
func testSecretTypes(h *harness) {
	typed := func(name string, typ corev1.SecretType, data map[string][]byte) *corev1.Secret {
		s := h.secret(name, data)
		s.Type = typ
		return s
	}
	const key, username, password = corev1.SSHAuthPrivateKey, corev1.BasicAuthUsernameKey, corev1.BasicAuthPasswordKey
	for what, data := range map[string]map[string][]byte{"no data": nil, "another key": {"key": []byte("x")}, "an empty key": {key: {}}} {
		h.wantFields("ssh-auth with "+what, h.c.Create(h.ctx, typed("wrong", corev1.SecretTypeSSHAuth, data)), "data["+key+"]")
	}
	for what, data := range map[string]map[string][]byte{"no data": nil, "another key": {"login": []byte("x")}} {
		h.wantFields("basic-auth with "+what, h.c.Create(h.ctx, typed("wrong", corev1.SecretTypeBasicAuth, data)), "data["+username+"]", "data["+password+"]")
	}
	ssh := created(h, typed("ssh", corev1.SecretTypeSSHAuth, map[string][]byte{key: []byte("x")}))
	created(h, typed("basic", corev1.SecretTypeBasicAuth, map[string][]byte{username: []byte("x"), password: []byte("y")}))
	created(h, typed("basic-password", corev1.SecretTypeBasicAuth, map[string][]byte{password: []byte("y")}))
	created(h, typed("basic-empty", corev1.SecretTypeBasicAuth, map[string][]byte{username: {}}))
	ssh.Data = map[string][]byte{"key": []byte("x")}
	h.wantFields("an update that takes the key away", h.c.Update(h.ctx, ssh), "data["+key+"]")
}

func (h *harness) event(name string) *eventsv1.Event {
	return &eventsv1.Event{
		ObjectMeta: metav1.ObjectMeta{Namespace: h.ns, Name: name}, EventTime: metav1.NowMicro(),
		ReportingController: "meshi.zhurko.de/test", ReportingInstance: "test-1", Action: "Test", Reason: "Tested", Type: corev1.EventTypeNormal, Note: "It was tested.",
		Regarding: corev1.ObjectReference{Kind: "MeshiHost", Namespace: h.ns, Name: "robot-main-1"},
	}
}

func testEvents(h *harness) {
	created(h, h.event("robot-main-1.1"))
	for field, change := range map[string]func(e *eventsv1.Event){
		"eventTime":                func(e *eventsv1.Event) { e.EventTime = metav1.MicroTime{} },
		"action":                   func(e *eventsv1.Event) { e.Action = "" },
		"reason":                   func(e *eventsv1.Event) { e.Reason = strings.Repeat("x", 129) },
		"message":                  func(e *eventsv1.Event) { e.Note = strings.Repeat("x", 1025) },
		"type":                     func(e *eventsv1.Event) { e.Type = "Strange" },
		"involvedObject.namespace": func(e *eventsv1.Event) { e.Regarding.Namespace = "" },
	} {
		e := h.event("robot-main-1.2")
		change(e)
		h.wantError("an event with a wrong "+field, h.c.Create(h.ctx, e), apierrors.IsInvalid, field)
	}
	old := &corev1.Event{ObjectMeta: metav1.ObjectMeta{Namespace: h.ns, Name: "old.1"}, InvolvedObject: corev1.ObjectReference{Namespace: "another"}, Reason: "Tested"}
	h.wantError("an older event of another namespace", h.c.Create(h.ctx, old), apierrors.IsInvalid, "involvedObject.namespace")
	old.InvolvedObject.Namespace = h.ns
	created(h, old)
	changed := get(h, h.event("robot-main-1.1"))
	changed.Note = "Something else."
	h.wantError("another text", h.c.Update(h.ctx, changed), apierrors.IsInvalid)
}

// testEventRecorders: both recorders that run in meshi, the controllers'
// and the older one of the leader election, also when an event repeats.
func testEventRecorders(h *harness) {
	o := created(h, h.host("robot-main-1"))
	clients, err := kubernetes.NewForConfig(h.cfg)
	h.must(err)

	b := events.NewBroadcaster(&events.EventSinkImpl{Interface: clients.EventsV1()})
	h.must(b.StartRecordingToSinkWithContext(h.ctx))
	defer b.Shutdown()
	r := b.NewRecorder(h.scheme, "meshi.zhurko.de/test")
	waitFor := func(what string, done func() bool) {
		h.Helper()
		for deadline := time.Now().Add(20 * time.Second); !done(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				h.Fatalf("%s did not happen", what)
			}
		}
	}
	list := func() []eventsv1.Event {
		var l eventsv1.EventList
		h.must(h.c.List(h.ctx, &l, client.InNamespace(h.ns)))
		return slices.DeleteFunc(l.Items, func(e eventsv1.Event) bool { return e.Reason != "Tested" })
	}
	r.Eventf(o, nil, corev1.EventTypeNormal, "Tested", "Test", "It was tested.")
	waitFor("the event", func() bool { return len(list()) == 1 })
	r.Eventf(o, nil, corev1.EventTypeNormal, "Tested", "Test", "It was tested.")
	waitFor("the event's series", func() bool { l := list(); return len(l) == 1 && l[0].Series != nil })

	old := record.NewBroadcaster(record.WithContext(h.ctx))
	old.StartRecordingToSink(&typedcorev1.EventSinkImpl{Interface: clients.CoreV1().Events(h.ns)})
	defer old.Shutdown()
	or := old.NewRecorder(h.scheme, corev1.EventSource{Component: "test"})
	or.Event(o, corev1.EventTypeNormal, "LeaderElection", "became leader")
	or.Event(o, corev1.EventTypeNormal, "LeaderElection", "became leader")
	waitFor("the older event, twice", func() bool {
		var l corev1.EventList
		h.must(h.c.List(h.ctx, &l, client.InNamespace(h.ns)))
		return slices.ContainsFunc(l.Items, func(e corev1.Event) bool { return e.Reason == "LeaderElection" && e.Count == 2 })
	})
}

func testLeases(h *harness) {
	l := &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Namespace: h.ns, Name: "meshi"},
		Spec:       coordinationv1.LeaseSpec{HolderIdentity: new("a"), LeaseDurationSeconds: new(int32(15)), RenewTime: new(metav1.NowMicro())},
	}
	created(h, l)
	stale := l.DeepCopy()
	l.Spec.HolderIdentity = new("b")
	l.Spec.LeaseTransitions = new(int32(1))
	h.must(h.c.Update(h.ctx, l))
	if got := get(h, l); *got.Spec.HolderIdentity != "b" || !got.Spec.RenewTime.Equal(l.Spec.RenewTime) {
		h.Errorf("the lease is %+v", got.Spec)
	}
	// This is what the leader election rests on.
	h.wantError("a holder that is late", h.c.Update(h.ctx, stale), apierrors.IsConflict)
	blind := l.DeepCopy()
	blind.ResourceVersion = ""
	h.wantFields("an update of any state", h.c.Update(h.ctx, blind), "metadata.resourceVersion")
	l.Spec.LeaseDurationSeconds = new(int32(0))
	h.wantFields("a lease of no duration", h.c.Update(h.ctx, l), "spec.leaseDurationSeconds")
}

func testDiscovery(h *harness) {
	hc, err := rest.HTTPClientFor(h.cfg)
	h.must(err)
	mapper, err := apiutil.NewDynamicRESTMapper(h.cfg, hc)
	h.must(err)
	for gvk, resource := range map[schema.GroupVersionKind]string{
		v1alpha1.GroupVersion.WithKind("MeshiHost"):            "meshihosts",
		v1alpha1.GroupVersion.WithKind("MeshiHostDisks"):       "meshihostdisks",
		v1alpha1.GroupVersion.WithKind("MeshiAccount"):         "meshiaccounts",
		v1alpha1.GroupVersion.WithKind("MeshiOSProfile"):       "meshiosprofiles",
		authv1alpha1.GroupVersion.WithKind("MeshiUser"):        "meshiusers",
		authv1alpha1.GroupVersion.WithKind("MeshiSession"):     "meshisessions",
		authv1alpha1.GroupVersion.WithKind("MeshiRoleBinding"): "meshirolebindings",
		corev1.SchemeGroupVersion.WithKind("Secret"):           "secrets",
		corev1.SchemeGroupVersion.WithKind("Event"):            "events",
		eventsv1.SchemeGroupVersion.WithKind("Event"):          "events",
		coordinationv1.SchemeGroupVersion.WithKind("Lease"):    "leases",
	} {
		m, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if err != nil {
			h.Errorf("%s: %v", gvk, err)
			continue
		}
		if m.Resource.Resource != resource || m.Scope.Name() != meta.RESTScopeNameNamespace {
			h.Errorf("%s is %s (%s)", gvk, m.Resource, m.Scope.Name())
		}
	}
	dc, err := discovery.NewDiscoveryClientForConfig(h.cfg)
	h.must(err)
	group, err := dc.ServerResourcesForGroupVersion(v1alpha1.GroupVersion.String())
	h.must(err)
	var names []string
	for _, r := range group.APIResources {
		names = append(names, r.Name+":"+r.SingularName)
	}
	slices.Sort(names)
	want := []string{"meshiaccounts/status:", "meshiaccounts:meshiaccount", "meshihostdisks/status:", "meshihostdisks:meshihostdisks",
		"meshihosts/status:", "meshihosts:meshihost", "meshiosprofiles/status:", "meshiosprofiles:meshiosprofile"}
	if !h.database() {
		// a database has no clusters, and none of their kinds
		want = append(want, "meshiclusters/status:", "meshiclusters:meshicluster", "meshimachines/status:", "meshimachines:meshimachine", "meshimachinetemplates:meshimachinetemplate")
		slices.Sort(want)
	}
	if !slices.Equal(names, want) {
		h.Errorf("resources %v, want %v", names, want)
	}
	if r := h.raw(http.MethodGet, "/apis/"+v1alpha1.GroupVersion.Group, "", ""); r.code != http.StatusOK || !strings.Contains(string(r.body), `"kind":"APIGroup"`) {
		h.Errorf("the group: %d %s", r.code, r.body)
	}
}

func testUnknownKinds(h *harness) {
	paths := []string{"/apis/none.example.com", "/apis/none.example.com/v1", "/apis/none.example.com/v1/namespaces/x/things", "/api/v1/namespaces/" + h.ns + "/things",
		"/apis/" + v1alpha1.GroupVersion.Group + "/v9/namespaces/" + h.ns + "/meshihosts"}
	if h.database() {
		// Kubernetes has these, the database only what meshi keeps.
		paths = append(paths, "/api/v1/namespaces/"+h.ns, "/api/v1/namespaces/"+h.ns+"/configmaps/x", "/apis/apps/v1/namespaces/x/deployments", "/version", "/", "/healthz/x")
		for _, clusters := range []string{"meshiclusters", "meshimachines", "meshimachinetemplates"} {
			paths = append(paths, "/apis/"+v1alpha1.GroupVersion.String()+"/namespaces/"+h.ns+"/"+clusters)
		}
	}
	for _, path := range paths {
		if r := h.raw(http.MethodGet, path, "", ""); r.code != http.StatusNotFound {
			h.Errorf("%s: %d %s", path, r.code, r.body)
		}
	}
	if r := h.raw(http.MethodDelete, h.hostsPath()+"/robot-main-1/status", "", ""); r.code != http.StatusMethodNotAllowed {
		h.Errorf("a verb that is not there: %d %s", r.code, r.body)
	}
	if h.database() {
		err := h.c.Create(h.ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: h.ns, Name: "x"}})
		h.wantError("a ConfigMap", err, meta.IsNoMatchError)
	}
}
