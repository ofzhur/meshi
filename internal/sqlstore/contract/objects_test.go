// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package contract

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
)

func testCreateAndGet(h *harness) {
	sent := h.host("robot-main-2345678")
	sent.Labels = map[string]string{"rack": "a"}
	sent.Annotations = map[string]string{"note": "<a> & \"b\""}
	sent.Spec.Price = &v1alpha1.PriceSpec{Amount: "39.00", Currency: "EUR", Period: "month"}
	sent.Status.Phase = "Ready" // the server drops it
	// What the server decides is not the client's to say.
	sent.UID, sent.Generation = "made-up", 7
	sent.CreationTimestamp = metav1.NewTime(time.Unix(1, 0))
	created(h, sent)
	for what, o := range map[string]*v1alpha1.MeshiHost{"created": sent, "read": get(h, sent)} {
		if o.UID == "" || o.UID == "made-up" || o.Generation != 1 || time.Since(o.CreationTimestamp.Time) > time.Minute || o.DeletionTimestamp != nil {
			h.Errorf("%s: metadata %+v", what, o.ObjectMeta)
		}
		if _, err := strconv.ParseInt(o.ResourceVersion, 10, 64); err != nil {
			h.Errorf("%s: resourceVersion %q", what, o.ResourceVersion)
		}
		if o.Labels["rack"] != "a" || o.Annotations["note"] != "<a> & \"b\"" || o.Spec.Price == nil || o.Spec.Price.Amount != "39.00" {
			h.Errorf("%s: %+v", what, o)
		}
		if o.Status.Phase != "" {
			h.Errorf("%s: the status came with the create: %+v", what, o.Status)
		}
	}
	if a, b := sent.ResourceVersion, get(h, sent).ResourceVersion; a != b {
		h.Errorf("resourceVersion %s when created and %s when read", a, b)
	}
}

func testCreateRefuses(h *harness) {
	created(h, h.host("robot-main-1"))
	h.wantError("the same name", h.c.Create(h.ctx, h.host("robot-main-1")), apierrors.IsAlreadyExists, `"robot-main-1" already exists`)
	h.wantFields("a name that is none", h.c.Create(h.ctx, h.host("Robot_Main")), "metadata.name")
	h.wantFields("no name", h.c.Create(h.ctx, h.host("")), "metadata.name")
	labelled := h.host("robot-main-2")
	labelled.Labels = map[string]string{"rack": "not a label value"}
	h.wantFields("a wrong label", h.c.Create(h.ctx, labelled), "metadata.labels")

	body := func(namespace, kind string) string {
		return fmt.Sprintf(`{"apiVersion":%q,"kind":%q,"metadata":{"name":"robot-main-3","namespace":%q},"spec":{"accountRef":{"name":"robot-main"},"serverID":"3"}}`,
			v1alpha1.GroupVersion.String(), kind, namespace)
	}
	for what, b := range map[string]string{
		"another namespace": body("another", "MeshiHost"),
		"no JSON":           `{"kind":`,
		"no object":         `[]`,
	} {
		if r := h.raw(http.MethodPost, h.hostsPath(), "application/json", b); r.code != http.StatusBadRequest {
			h.Errorf("%s: %d %s", what, r.code, r.body)
		}
	}
	// An API server says Invalid here, and BadRequest for its own kinds.
	if r := h.raw(http.MethodPost, h.hostsPath(), "application/json", body(h.ns, "MeshiAccount")); r.code/100 != 4 || !strings.Contains(r.status.Message, "MeshiAccount") {
		h.Errorf("another kind: %d %s", r.code, r.body)
	}
	if r := h.raw(http.MethodPost, h.hostsPath(), "application/json", body("", "MeshiHost")); r.code != http.StatusCreated {
		h.Errorf("a body without a namespace: %d %s", r.code, r.body)
	}
}

func testGenerateName(h *harness) {
	names := map[string]bool{}
	for range 5 {
		o := h.host("")
		o.GenerateName = "robot-main-"
		created(h, o)
		if !strings.HasPrefix(o.Name, "robot-main-") || len(o.Name) != len("robot-main-")+5 {
			h.Errorf("name %q", o.Name)
		}
		names[o.Name] = true
	}
	if len(names) != 5 {
		h.Errorf("names %v", names)
	}
}

func testNotFound(h *harness) {
	missing := h.host("robot-main-1")
	missing.ResourceVersion = "1"
	before := missing.DeepCopy()
	missing.Spec.Maintenance = true
	for what, err := range map[string]error{
		"get":           h.c.Get(h.ctx, client.ObjectKeyFromObject(missing), &v1alpha1.MeshiHost{}),
		"update":        h.c.Update(h.ctx, missing.DeepCopy()),
		"patch":         h.c.Patch(h.ctx, missing.DeepCopy(), client.MergeFrom(before)),
		"status update": h.c.Status().Update(h.ctx, missing.DeepCopy()),
		"delete":        h.c.Delete(h.ctx, missing.DeepCopy()),
	} {
		h.wantError(what, err, apierrors.IsNotFound, "meshihosts.infrastructure.cluster.x-k8s.io", `"robot-main-1" not found`)
	}
}

func testList(h *harness) {
	other := *h
	other.ns = h.namespace()
	for _, name := range []string{"robot-main-2", "robot-main-1", "robot-main-3"} {
		created(h, h.host(name))
	}
	created(h, other.host("robot-main-1"))

	var list v1alpha1.MeshiHostList
	h.must(h.c.List(h.ctx, &list, client.InNamespace(h.ns)))
	var names []string
	for _, o := range list.Items {
		names = append(names, o.Name)
	}
	if !slices.Equal(names, []string{"robot-main-1", "robot-main-2", "robot-main-3"}) {
		h.Errorf("the list of a namespace has %v", names)
	}
	// Its revision is that of the state it shows.
	rev, err := strconv.ParseInt(list.ResourceVersion, 10, 64)
	h.must(err)
	for _, o := range list.Items {
		if v, err := strconv.ParseInt(o.ResourceVersion, 10, 64); err != nil || v > rev {
			h.Errorf("%s has the revision %s, the list %d", o.Name, o.ResourceVersion, rev)
		}
	}

	var all v1alpha1.MeshiHostList
	h.must(h.c.List(h.ctx, &all))
	namespaces := map[string]int{}
	for _, o := range all.Items {
		namespaces[o.Namespace]++
	}
	if namespaces[h.ns] != 3 || namespaces[other.ns] != 1 {
		h.Errorf("the list of all namespaces has %v", namespaces)
	}

	// An empty list is one, not null.
	if r := h.raw(http.MethodGet, "/apis/"+v1alpha1.GroupVersion.String()+"/namespaces/"+h.ns+"/meshiaccounts", "", ""); !strings.Contains(string(r.body), `"items":[]`) ||
		!strings.Contains(string(r.body), `"kind":"MeshiAccountList"`) {
		h.Errorf("an empty list: %s", r.body)
	}
}

func testListOptions(h *harness) {
	last := created(h, h.host("robot-main-1"))
	for query, want := range map[string]int{
		"resourceVersion=0":                       http.StatusOK,
		"resourceVersion=" + last.ResourceVersion: http.StatusOK,
		"resourceVersion=" + last.ResourceVersion + "&resourceVersionMatch=NotOlderThan": http.StatusOK,
		"resourceVersion=x":        http.StatusBadRequest,
		"continue=not-a-token":     http.StatusBadRequest,
		"labelSelector=rack%3D=":   http.StatusOK, // rack==
		"labelSelector=a%20b%20":   http.StatusBadRequest,
		"fieldSelector=spec.x%3D1": http.StatusBadRequest,
	} {
		if r := h.raw(http.MethodGet, h.hostsPath()+"?"+query, "", ""); r.code != want {
			h.Errorf("%s: %d %s, want %d", query, r.code, r.body, want)
		}
	}
	// The database has the newest state only, and gives all of it.
	if h.database() {
		created(h, h.host("robot-main-2"))
		if r := h.raw(http.MethodGet, h.hostsPath()+"?limit=1", "", ""); strings.Count(string(r.body), `"serverID"`) < 2 || strings.Contains(string(r.body), `"continue"`) {
			h.Errorf("a list with a limit: %s", r.body)
		}
		exact := h.hostsPath() + "?resourceVersionMatch=Exact&resourceVersion=" + last.ResourceVersion
		if r := h.raw(http.MethodGet, exact, "", ""); r.code != http.StatusBadRequest {
			h.Errorf("a list of an old revision: %d %s", r.code, r.body)
		}
		r := h.raw(http.MethodGet, h.hostsPath()+"?resourceVersion=999999999", "", "")
		if r.code != http.StatusGatewayTimeout || !apierrors.HasStatusCause(apierrors.FromObject(&r.status), metav1.CauseTypeResourceVersionTooLarge) {
			h.Errorf("a list of a revision to come: %d %s", r.code, r.body)
		}
	}
}

func testSelectors(h *harness) {
	named := func(name string) {
		o := created(h, h.host("host-"+name))
		before := o.DeepCopy()
		o.Status.Provider.ServerName = name
		h.must(h.c.Status().Patch(h.ctx, o, client.MergeFrom(before)))
	}
	named("web-1")
	named("web-2")
	labelled := h.host("host-3")
	labelled.Labels = map[string]string{"rack": "a", "role": "db"}
	created(h, labelled)

	for what, c := range map[string]struct {
		opt  client.ListOption
		want []string
	}{
		"a label":                {client.MatchingLabels{"rack": "a"}, []string{"host-3"}},
		"a label that is there":  {client.HasLabels{"role"}, []string{"host-3"}},
		"two labels, one wrong":  {client.MatchingLabels{"rack": "a", "role": "web"}, nil},
		"the name":               {client.MatchingFields{"metadata.name": "host-3"}, []string{"host-3"}},
		"a selectable field":     {client.MatchingFields{"status.provider.serverName": "web-2"}, []string{"host-web-2"}},
		"a field that is absent": {client.MatchingFields{"status.provider.serverName": ""}, []string{"host-3"}},
	} {
		var list v1alpha1.MeshiHostList
		if err := h.c.List(h.ctx, &list, client.InNamespace(h.ns), c.opt); err != nil {
			h.Errorf("%s: %v", what, err)
			continue
		}
		var got []string
		for _, o := range list.Items {
			got = append(got, o.Name)
		}
		if !slices.Equal(got, c.want) {
			h.Errorf("%s selects %v, want %v", what, got, c.want)
		}
	}
}

func testUpdate(h *harness) {
	o := created(h, h.host("robot-main-1"))
	first := o.DeepCopy()
	o.Spec.Maintenance = true
	o.Labels = map[string]string{"rack": "a"}
	// The server keeps these.
	o.CreationTimestamp = metav1.NewTime(time.Unix(1, 0))
	o.Generation = 40
	h.must(h.c.Update(h.ctx, o))
	for what, got := range map[string]*v1alpha1.MeshiHost{"answered": o, "read": get(h, o)} {
		if !got.Spec.Maintenance || got.Labels["rack"] != "a" || got.UID != first.UID || got.Generation != 2 || !got.CreationTimestamp.Equal(&first.CreationTimestamp) {
			h.Errorf("%s: %+v", what, got)
		}
		if got.ResourceVersion == first.ResourceVersion {
			h.Errorf("%s: the resourceVersion is still %s", what, got.ResourceVersion)
		}
	}
	// An update replaces: what it lacks is gone.
	o.Labels = nil
	h.must(h.c.Update(h.ctx, o))
	if got := get(h, o); len(got.Labels) != 0 {
		h.Errorf("labels %v", got.Labels)
	}
}

func testUpdateRefuses(h *harness) {
	o := created(h, h.host("robot-main-1"))
	stale := o.DeepCopy()
	o.Spec.Maintenance = true
	h.must(h.c.Update(h.ctx, o))

	stale.Spec.Description = "stale"
	h.wantError("an old resourceVersion", h.c.Update(h.ctx, stale), apierrors.IsConflict, "the object has been modified")
	other := o.DeepCopy()
	other.UID = "another"
	h.wantError("another uid", h.c.Update(h.ctx, other), apierrors.IsConflict, "UID in precondition: another")
	blind := o.DeepCopy()
	blind.ResourceVersion = ""
	h.wantFields("no resourceVersion", h.c.Update(h.ctx, blind), "metadata.resourceVersion")
	if got := get(h, o); got.ResourceVersion != o.ResourceVersion {
		h.Errorf("a refused update changed the object: %+v", got)
	}

	body, err := json.Marshal(o)
	h.must(err)
	if r := h.raw(http.MethodPut, h.hostsPath()+"/robot-main-2", "application/json", string(body)); r.code != http.StatusBadRequest {
		h.Errorf("another name on the URL: %d %s", r.code, r.body)
	}
}

func testNoChange(h *harness) {
	o := created(h, h.host("robot-main-1"))
	h.must(h.c.Status().Update(h.ctx, o)) // it had no status, and has an empty one now
	before := o.ResourceVersion
	h.must(h.c.Update(h.ctx, o))
	h.must(h.c.Patch(h.ctx, o, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"serverID":"2345678"}}`))))
	h.must(h.c.Status().Update(h.ctx, o))
	if o.ResourceVersion != before || get(h, o).ResourceVersion != before {
		h.Errorf("resourceVersion %s, then %s", before, o.ResourceVersion)
	}
}

func testMergePatch(h *harness) {
	o := h.host("robot-main-1")
	o.Labels = map[string]string{"rack": "a", "role": "db"}
	o.Spec.Description = "old"
	created(h, o)

	before := o.DeepCopy()
	delete(o.Labels, "role")
	o.Labels["rack"] = "b"
	o.Spec.Description = ""
	o.Spec.Maintenance = true
	h.must(h.c.Patch(h.ctx, o, client.MergeFrom(before)))
	for what, got := range map[string]*v1alpha1.MeshiHost{"answered": o, "read": get(h, o)} {
		if len(got.Labels) != 1 || got.Labels["rack"] != "b" || got.Spec.Description != "" || !got.Spec.Maintenance || got.Generation != 2 {
			h.Errorf("%s: %+v", what, got)
		}
	}

	// A patch without a resourceVersion applies to any state; with one, to
	// that one only.
	stale := before.DeepCopy()
	patched := stale.DeepCopy()
	patched.Annotations = map[string]string{"note": "late"}
	h.must(h.c.Patch(h.ctx, patched.DeepCopy(), client.MergeFrom(stale)))
	err := h.c.Patch(h.ctx, patched.DeepCopy(), client.MergeFromWithOptions(stale, client.MergeFromWithOptimisticLock{}))
	h.wantError("a patch with an old resourceVersion", err, apierrors.IsConflict)
	if got := get(h, o); got.Annotations["note"] != "late" || got.Labels["rack"] != "b" {
		h.Errorf("after the late patch: %+v", got)
	}
}

func testJSONPatch(h *harness) {
	o := h.host("robot-main-1")
	o.Finalizers = []string{"meshi.zhurko.de/a", "meshi.zhurko.de/b"}
	created(h, o)
	patch := func(ops string) error {
		return h.c.Patch(h.ctx, o, client.RawPatch(types.JSONPatchType, []byte(ops)))
	}
	h.must(patch(`[{"op":"test","path":"/metadata/finalizers/0","value":"meshi.zhurko.de/a"},{"op":"remove","path":"/metadata/finalizers/0"},{"op":"add","path":"/spec/maintenance","value":true}]`))
	if !slices.Equal(o.Finalizers, []string{"meshi.zhurko.de/b"}) || !o.Spec.Maintenance {
		h.Errorf("patched: %+v", o)
	}
	at := o.ResourceVersion
	for what, ops := range map[string]string{
		"a test that fails":  `[{"op":"test","path":"/spec/serverID","value":"1"},{"op":"remove","path":"/metadata/finalizers"}]`,
		"a path that is not": `[{"op":"remove","path":"/spec/price/amount"}]`,
	} {
		h.wantError(what, patch(ops), apierrors.IsInvalid)
	}
	h.wantError("no patch", patch(`{"op":"remove"}`), apierrors.IsBadRequest)
	if got := get(h, o); got.ResourceVersion != at {
		h.Errorf("a refused patch changed the object: %+v", got)
	}
	// Taking the last finalizer away with a deletion under way.
	h.must(h.c.Delete(h.ctx, o))
	h.must(patch(`[{"op":"remove","path":"/metadata/finalizers/0"}]`))
	h.wantError("get after the last finalizer", h.c.Get(h.ctx, client.ObjectKeyFromObject(o), o), apierrors.IsNotFound)
}

func testPatchRefuses(h *harness) {
	o := created(h, h.host("robot-main-1"))
	patch := func(typ types.PatchType, body string) error {
		return h.c.Patch(h.ctx, o.DeepCopy(), client.RawPatch(typ, []byte(body)))
	}
	h.wantError("no JSON", patch(types.MergePatchType, `{"spec":`), apierrors.IsBadRequest)
	h.wantError("a strategic merge patch", patch(types.StrategicMergePatchType, `{"spec":{"maintenance":true}}`), apierrors.IsUnsupportedMediaType)
	h.wantError("another name", patch(types.MergePatchType, `{"metadata":{"name":"robot-main-2"}}`), apierrors.IsBadRequest, "robot-main-2")
	h.wantFields("another uid", patch(types.MergePatchType, `{"metadata":{"uid":"another"}}`), "metadata.uid")
	h.wantFields("a value of the wrong type", patch(types.MergePatchType, `{"spec":{"maintenance":"yes"}}`), "spec.maintenance")
	if h.database() {
		// An API server has it. meshi does not use it, and a store that took
		// it as another kind of patch would do harm.
		err := h.c.Patch(h.ctx, o.DeepCopy(), client.RawPatch(types.ApplyPatchType, []byte(`{}`)), client.FieldOwner("contract"))
		h.wantError("server-side apply", err, apierrors.IsUnsupportedMediaType)
	}
}

// testConcurrentPatches: patches that do not name a resourceVersion all
// go through, and updates that do, one at a time.
func testConcurrentPatches(h *harness) {
	o := created(h, h.host("robot-main-1"))
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			body := fmt.Sprintf(`{"metadata":{"annotations":{"key-%d":"set"}}}`, i)
			if err := h.c.Patch(h.ctx, o.DeepCopy(), client.RawPatch(types.MergePatchType, []byte(body))); err != nil {
				h.Errorf("patch %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	o = get(h, o)
	if len(o.Annotations) != 8 {
		h.Errorf("annotations %v", o.Annotations)
	}
	var mu sync.Mutex
	won := 0
	for range 8 {
		wg.Go(func() {
			mine := o.DeepCopy()
			mine.Spec.Maintenance = true
			err := h.c.Update(h.ctx, mine)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				won++
			} else if !apierrors.IsConflict(err) {
				h.Errorf("update: %v", err)
			}
		})
	}
	wg.Wait()
	if won != 1 {
		h.Errorf("%d updates of the same state went through", won)
	}
}

func testStatus(h *harness) {
	o := created(h, h.host("robot-main-1"))
	// The status subresource writes the status and nothing else.
	o.Status.Phase = "Ready"
	o.Spec.Maintenance = true
	o.Labels = map[string]string{"rack": "a"}
	h.must(h.c.Status().Update(h.ctx, o))
	for what, got := range map[string]*v1alpha1.MeshiHost{"answered": o, "read": get(h, o)} {
		if got.Status.Phase != "Ready" || got.Spec.Maintenance || len(got.Labels) != 0 || got.Generation != 1 {
			h.Errorf("a status update, %s: %+v", what, got)
		}
	}
	// And the object's own writes leave the status alone.
	before := o.DeepCopy()
	o.Status.Phase = "Off"
	o.Spec.Maintenance = true
	h.must(h.c.Patch(h.ctx, o, client.MergeFrom(before)))
	if o.Status.Phase != "Ready" || !o.Spec.Maintenance {
		h.Errorf("a patch changed the status: %+v", o)
	}
	o.Status = v1alpha1.MeshiHostStatus{}
	o.Spec.Maintenance = false
	h.must(h.c.Update(h.ctx, o))
	if got := get(h, o); got.Status.Phase != "Ready" {
		h.Errorf("an update changed the status: %+v", got.Status)
	}
	before = o.DeepCopy()
	o.Status.Phase = "Off"
	h.must(h.c.Status().Patch(h.ctx, o, client.MergeFrom(before)))
	if got := get(h, o); got.Status.Phase != "Off" {
		h.Errorf("a status patch: %+v", got.Status)
	}
	// Its schema holds here too.
	before = o.DeepCopy()
	o.Status.Phase = "not a phase"
	h.wantFields("a status against the schema", h.c.Status().Patch(h.ctx, o, client.MergeFrom(before)), "status.phase")
	// A role binding has no status.
	if r := h.raw(http.MethodGet, "/apis/auth.meshi.zhurko.de/v1alpha1/namespaces/"+h.ns+"/meshirolebindings/x/status", "", ""); r.code != http.StatusNotFound {
		h.Errorf("a subresource that is not there: %d %s", r.code, r.body)
	}
}

func testGeneration(h *harness) {
	o := h.host("robot-main-1")
	o.Finalizers = []string{"meshi.zhurko.de/test"}
	created(h, o)
	want := func(what string, n int64) {
		h.Helper()
		if o.Generation != n {
			h.Errorf("%s: generation %d, want %d", what, o.Generation, n)
		}
	}
	want("created", 1)
	patch := func(body string) {
		h.Helper()
		h.must(h.c.Patch(h.ctx, o, client.RawPatch(types.MergePatchType, []byte(body))))
	}
	patch(`{"metadata":{"labels":{"rack":"a"}}}`)
	want("a label", 1)
	patch(`{"spec":{"maintenance":true}}`)
	want("the spec", 2)
	patch(`{"metadata":{"generation":9}}`)
	want("the generation itself", 2)
	h.must(h.c.Delete(h.ctx, o))
	o = get(h, o)
	want("a deletion with a finalizer", 3)
	patch(`{"metadata":{"finalizers":null}}`)
}

func testDelete(h *harness) {
	o := created(h, h.host("robot-main-1"))
	h.must(h.c.Delete(h.ctx, o))
	h.wantError("get", h.c.Get(h.ctx, client.ObjectKeyFromObject(o), &v1alpha1.MeshiHost{}), apierrors.IsNotFound)
	h.wantError("delete again", h.c.Delete(h.ctx, o), apierrors.IsNotFound)
	again := created(h, h.host("robot-main-1"))
	if again.UID == o.UID {
		h.Error("the new object has the uid of the old one")
	}
	if h.database() {
		// The database deletes dependents at once. Who asks for another order
		// must hear that there is none.
		for _, p := range []metav1.DeletionPropagation{metav1.DeletePropagationForeground, metav1.DeletePropagationOrphan} {
			h.wantFields(string(p), h.c.Delete(h.ctx, again, client.PropagationPolicy(p)), "propagationPolicy")
		}
	}
	h.must(h.c.Delete(h.ctx, again, client.PropagationPolicy(metav1.DeletePropagationBackground)))
}

func testDeletePreconditions(h *harness) {
	o := created(h, h.host("robot-main-1"))
	old := o.ResourceVersion
	h.must(h.c.Patch(h.ctx, o, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"maintenance":true}}`))))
	uid, wrong := o.UID, types.UID("another")
	h.wantError("another uid", h.c.Delete(h.ctx, o, client.Preconditions{UID: &wrong}), apierrors.IsConflict, "UID")
	h.wantError("an old resourceVersion", h.c.Delete(h.ctx, o, client.Preconditions{UID: &uid, ResourceVersion: &old}), apierrors.IsConflict, "ResourceVersion")
	get(h, o)
	h.must(h.c.Delete(h.ctx, o, client.Preconditions{UID: &uid, ResourceVersion: &o.ResourceVersion}))
}

func testDeleteAllOf(h *harness) {
	for i := range 3 {
		o := h.host(fmt.Sprintf("robot-main-%d", i))
		if i > 0 {
			o.Labels = map[string]string{"rack": "a"}
		}
		created(h, o)
	}
	h.must(h.c.DeleteAllOf(h.ctx, &v1alpha1.MeshiHost{}, client.InNamespace(h.ns), client.MatchingLabels{"rack": "a"}))
	var list v1alpha1.MeshiHostList
	h.must(h.c.List(h.ctx, &list, client.InNamespace(h.ns)))
	if len(list.Items) != 1 || list.Items[0].Name != "robot-main-0" {
		h.Errorf("left: %+v", list.Items)
	}
}

func testFinalizers(h *harness) {
	o := h.host("robot-main-1")
	o.Finalizers = []string{"meshi.zhurko.de/test"}
	created(h, o)
	h.must(h.c.Delete(h.ctx, o))
	o = get(h, o)
	if o.DeletionTimestamp == nil || o.DeletionGracePeriodSeconds == nil || *o.DeletionGracePeriodSeconds != 0 {
		h.Fatalf("metadata after the delete: %+v", o.ObjectMeta)
	}
	// Deleting again changes nothing.
	h.must(h.c.Delete(h.ctx, o))
	if again := get(h, o); again.ResourceVersion != o.ResourceVersion {
		h.Errorf("the second delete: %+v", again.ObjectMeta)
	}
	// It can still change, but takes no new finalizer, and is not undeleted.
	h.must(h.c.Patch(h.ctx, o, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"maintenance":true},"metadata":{"deletionTimestamp":null}}`))))
	if o.DeletionTimestamp == nil {
		h.Error("a patch undeleted the object")
	}
	more := o.DeepCopy()
	more.Finalizers = append(more.Finalizers, "meshi.zhurko.de/more")
	h.wantFields("a new finalizer", h.c.Update(h.ctx, more), "metadata.finalizers")
	o.Finalizers = nil
	h.must(h.c.Update(h.ctx, o))
	h.wantError("get", h.c.Get(h.ctx, client.ObjectKeyFromObject(o), &v1alpha1.MeshiHost{}), apierrors.IsNotFound)
}

func testDryRun(h *harness) {
	o := h.host("robot-main-1")
	h.must(h.c.Create(h.ctx, o, client.DryRunAll))
	if o.UID == "" || o.Generation != 1 {
		h.Errorf("a dry run of a create answers %+v", o.ObjectMeta)
	}
	h.wantError("get", h.c.Get(h.ctx, client.ObjectKeyFromObject(o), &v1alpha1.MeshiHost{}), apierrors.IsNotFound)
	bad := h.host("robot-main-1")
	bad.Spec.ServerID = ""
	h.wantFields("a dry run of an invalid object", h.c.Create(h.ctx, bad, client.DryRunAll), "spec.serverID")

	o = created(h, h.host("robot-main-1"))
	h.wantError("a dry run of a second create", h.c.Create(h.ctx, h.host("robot-main-1"), client.DryRunAll), apierrors.IsAlreadyExists)
	changed := o.DeepCopy()
	changed.Spec.Maintenance = true
	h.must(h.c.Update(h.ctx, changed, client.DryRunAll))
	if !changed.Spec.Maintenance {
		h.Error("a dry run of an update does not answer the result")
	}
	changed = o.DeepCopy()
	h.must(h.c.Patch(h.ctx, changed, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"maintenance":true}}`)), client.DryRunAll))
	h.must(h.c.Delete(h.ctx, o, client.DryRunAll))
	if got := get(h, o); got.Spec.Maintenance || got.ResourceVersion != o.ResourceVersion {
		h.Errorf("a dry run was stored: %+v", got)
	}
}

// ownedBy makes owner the owner of obj.
func ownedBy(obj client.Object, owner *v1alpha1.MeshiAccount) {
	obj.SetOwnerReferences(append(obj.GetOwnerReferences(), metav1.OwnerReference{
		APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiAccount", Name: owner.Name, UID: owner.UID,
	}))
}

// testOwners: the database does at once, and in the write itself, what in
// Kubernetes the garbage collector does later. envtest runs none, so
// there the dependents stay.
func testOwners(h *harness) {
	first, second := created(h, h.account("robot-main")), created(h, h.account("cloud-main"))
	one, both := h.host("robot-main-1"), h.host("robot-main-2")
	ownedBy(one, first)
	ownedBy(both, first)
	ownedBy(both, second)
	held := h.host("robot-main-3")
	held.Finalizers = []string{"meshi.zhurko.de/test"}
	ownedBy(held, first)
	created(h, one)
	created(h, both)
	created(h, held)
	h.must(h.c.Delete(h.ctx, first))
	if !h.database() {
		get(h, one)
		return
	}
	h.wantError("the dependent of the deleted owner", h.c.Get(h.ctx, client.ObjectKeyFromObject(one), &v1alpha1.MeshiHost{}), apierrors.IsNotFound)
	if got := get(h, both); len(got.OwnerReferences) != 1 || got.OwnerReferences[0].Name != "cloud-main" || got.DeletionTimestamp != nil {
		h.Errorf("the dependent with another owner: %+v", got.ObjectMeta)
	}
	if got := get(h, held); got.DeletionTimestamp == nil {
		h.Errorf("the dependent with a finalizer: %+v", got.ObjectMeta)
	}

	// A write for an owner that is gone is refused, or the object would
	// stay for ever. So is one for another object of the owner's name.
	for what, owner := range map[string]*v1alpha1.MeshiAccount{
		"an owner that is gone":                  first,
		"the right name with the uid of another": {ObjectMeta: metav1.ObjectMeta{Name: "cloud-main", UID: first.UID}},
		"the right uid with the name of another": {ObjectMeta: metav1.ObjectMeta{Name: "robot-main", UID: second.UID}},
	} {
		late := h.host("robot-main-4")
		ownedBy(late, owner)
		h.wantError(what, h.c.Create(h.ctx, late), apierrors.IsNotFound, "meshiaccounts.infrastructure.cluster.x-k8s.io", strconv.Quote(owner.Name), "as its owner")
		h.wantError(what+", dry run", h.c.Create(h.ctx, late, client.DryRunAll), apierrors.IsNotFound)
		before := get(h, both)
		changed := before.DeepCopy()
		ownedBy(changed, owner)
		h.wantError(what+", added by a patch", h.c.Patch(h.ctx, changed, client.MergeFrom(before)), apierrors.IsNotFound)
	}
	// The owner of an object in another namespace is no owner.
	other := *h
	other.ns = h.namespace()
	strange := other.host("robot-main-1")
	ownedBy(strange, second)
	h.wantError("an owner in another namespace", h.c.Create(h.ctx, strange), apierrors.IsNotFound)
}

func testDefaults(h *harness) {
	a := h.account("robot-main")
	a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "robot-main-ssh"}}
	created(h, a)
	if in := get(h, a).Spec.Inspection; in == nil || in.User != "root" || in.Port != 22 {
		h.Errorf("created: %+v", in)
	}
	h.must(h.c.Patch(h.ctx, a, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"inspection":{"user":null,"port":2222}}}`))))
	if in := a.Spec.Inspection; in.User != "root" || in.Port != 2222 {
		h.Errorf("patched: %+v", in)
	}
}

func testInvalid(h *harness) {
	type account = v1alpha1.MeshiAccount
	for what, c := range map[string]struct {
		change func(a *account)
		field  string
	}{
		"a value outside the enum": {func(a *account) { a.Spec.Type = "another" }, "spec.type"},
		"an empty name":            {func(a *account) { a.Spec.CredentialsRef.Name = "" }, "spec.credentialsRef.name"},
		"a text that is too long":  {func(a *account) { a.Spec.Description = strings.Repeat("x", 1025) }, "spec.description"},
		"a number out of range": {func(a *account) {
			a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "key"}, Port: 70000}
		}, "spec.inspection.port"},
	} {
		a := h.account("robot-main")
		c.change(a)
		err := h.c.Create(h.ctx, a)
		h.wantError(what, err, apierrors.IsInvalid, c.field)
	}
	// A missing field, which the Go type cannot leave out.
	body := fmt.Sprintf(`{"apiVersion":%q,"kind":"MeshiHost","metadata":{"name":"robot-main-1"},"spec":{"accountRef":{"name":"robot-main"}}}`, v1alpha1.GroupVersion.String())
	r := h.raw(http.MethodPost, h.hostsPath(), "application/json", body)
	if r.code != http.StatusUnprocessableEntity || !strings.Contains(string(r.body), "spec.serverID") || !strings.Contains(string(r.body), "Required value") {
		h.Errorf("a missing field: %d %s", r.code, r.body)
	}
}

func testRules(h *harness) {
	a := h.account("robot-main")
	a.Spec.SyncInterval = &metav1.Duration{Duration: time.Second}
	h.wantError("a rule of a field", h.c.Create(h.ctx, a), apierrors.IsInvalid, "spec.syncInterval", "must be a Go duration of at least 1m")
	a.Spec.SyncInterval = nil
	a.Spec.HostLabels = map[string]string{"meshi.zhurko.de/x": "y"}
	h.wantError("a rule of a map", h.c.Create(h.ctx, a), apierrors.IsInvalid, "spec.hostLabels", "are meshi's own")
	a.Spec.HostLabels = nil
	a.Spec.Inspection = &v1alpha1.InspectionSpec{}
	h.wantError("a rule of an object", h.c.Create(h.ctx, a), apierrors.IsInvalid, "spec.inspection", "give sshKeyRef, passwordRef or both")
}

// testListTypes: a list that is a set, or a map by a key, has no entry
// twice.
func testListTypes(h *harness) {
	b := &authv1alpha1.MeshiRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: h.ns, Name: "team-a"},
		Spec: authv1alpha1.MeshiRoleBindingSpec{
			Role: "viewer", Namespaces: []string{"team-a", "team-b", "team-a"},
			Subjects: []authv1alpha1.Subject{{Kind: authv1alpha1.SubjectUser, Name: "alice"}},
		},
	}
	h.wantError("a set with a duplicate", h.c.Create(h.ctx, b), apierrors.IsInvalid, "spec.namespaces[2]", "Duplicate value")
	b.Spec.Namespaces = []string{"team-a", "team-b"}
	created(h, b)

	o := created(h, h.host("robot-main-1"))
	condition := metav1.Condition{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Tested", LastTransitionTime: metav1.Now()}
	o.Status.Conditions = []metav1.Condition{condition, condition}
	h.wantError("a map with a key twice", h.c.Status().Update(h.ctx, o), apierrors.IsInvalid, "status.conditions[1]", "Duplicate value")
	other := condition
	other.Type = "Synced"
	o.Status.Conditions = []metav1.Condition{condition, other}
	h.must(h.c.Status().Update(h.ctx, o))
}

func testImmutable(h *harness) {
	o := created(h, h.host("robot-main-1"))
	patch := client.RawPatch(types.MergePatchType, []byte(`{"spec":{"serverID":"1"}}`))
	h.wantError("a patch of an immutable field", h.c.Patch(h.ctx, o.DeepCopy(), patch), apierrors.IsInvalid, "serverID is immutable")
	o.Spec.AccountRef.Name = "cloud-main"
	h.wantError("an update of an immutable field", h.c.Update(h.ctx, o), apierrors.IsInvalid, "accountRef is immutable")
}

func testUnknownFields(h *harness) {
	body := fmt.Sprintf(`{"apiVersion":%q,"kind":"MeshiHost","metadata":{"name":"robot-main-1","colour":"red"},"spec":{"accountRef":{"name":"robot-main"},"serverID":"1","typo":true}}`,
		v1alpha1.GroupVersion.String())
	r := h.raw(http.MethodPost, h.hostsPath()+"?fieldValidation=Strict", "application/json", body)
	if r.code != http.StatusBadRequest || !strings.Contains(r.status.Message, `unknown field "spec.typo"`) || !strings.Contains(r.status.Message, `unknown field "metadata.colour"`) {
		h.Errorf("a strict create: %d %s", r.code, r.body)
	}
	if r := h.raw(http.MethodPost, h.hostsPath()+"?fieldValidation=Maybe", "application/json", body); r.code != http.StatusUnprocessableEntity {
		h.Errorf("a validation that is not there: %d %s", r.code, r.body)
	}
	r = h.raw(http.MethodPost, h.hostsPath(), "application/json", body)
	if r.code != http.StatusCreated || strings.Contains(string(r.body), "typo") || strings.Contains(string(r.body), "colour") {
		h.Errorf("a create with an unknown field: %d %s", r.code, r.body)
	}
	if w := strings.Join(r.header["Warning"], "\n"); !strings.Contains(w, `spec.typo`) {
		h.Errorf("warnings %q", w)
	}

	patch := `{"spec":{"typo":true}}`
	r = h.raw(http.MethodPatch, h.hostsPath()+"/robot-main-1?fieldValidation=Strict", string(types.MergePatchType), patch)
	if r.code != http.StatusUnprocessableEntity || !strings.Contains(r.status.Message, `unknown field "spec.typo"`) {
		h.Errorf("a strict patch: %d %s", r.code, r.body)
	}
	r = h.raw(http.MethodPatch, h.hostsPath()+"/robot-main-1?fieldValidation=Ignore", string(types.MergePatchType), patch)
	if r.code != http.StatusOK || strings.Contains(string(r.body), "typo") || len(r.header["Warning"]) != 0 {
		h.Errorf("a patch with an unknown field: %d %v %s", r.code, r.header["Warning"], r.body)
	}
}

// testLargeObjects: 3 MiB is the limit of a request, 1.5 MiB of an object.
func testLargeObjects(h *harness) {
	o := h.host("robot-main-1")
	created(h, o)
	filled := func(size int) *v1alpha1.MeshiHost {
		big := o.DeepCopy()
		big.Status.Details = []v1alpha1.DetailSection{{Name: "big", Fields: []v1alpha1.DetailField{{Key: "k", Label: "l", Value: strings.Repeat("x", size)}}}}
		return big
	}
	h.must(h.c.Status().Update(h.ctx, filled(1<<20)))
	o = get(h, o)
	err := h.c.Status().Update(h.ctx, filled(1800<<10))
	if h.database() {
		h.wantError("an object of 1.8 MiB", err, apierrors.IsRequestEntityTooLargeError, "1572864")
	} else {
		// The API server passes the error of etcd on, as a 500.
		h.wantError("an object of 1.8 MiB", err, func(err error) bool { return err != nil }, "request is too large")
	}
	h.wantError("a request of 4 MiB", h.c.Status().Update(h.ctx, filled(4<<20)), apierrors.IsRequestEntityTooLargeError, "3145728")
	if got := get(h, o); got.ResourceVersion != o.ResourceVersion {
		h.Error("a refused write was stored")
	}
}

func testManagedFields(h *harness) {
	o := h.host("robot-main-1")
	h.must(h.c.Create(h.ctx, o, client.FieldOwner("creator")))
	before := o.DeepCopy()
	o.Spec.Maintenance = true
	h.must(h.c.Patch(h.ctx, o, client.MergeFrom(before), client.FieldOwner("person")))
	before = o.DeepCopy()
	o.Status.Phase = "Ready"
	h.must(h.c.Status().Patch(h.ctx, o, client.MergeFrom(before), client.FieldOwner("controller")))

	o = get(h, o)
	entries := map[string]metav1.ManagedFieldsEntry{}
	for _, e := range o.ManagedFields {
		entries[e.Manager+"/"+e.Subresource] = e
		if e.Operation != metav1.ManagedFieldsOperationUpdate || e.APIVersion != v1alpha1.GroupVersion.String() || e.Time == nil || time.Since(e.Time.Time) > time.Minute || e.FieldsType != "FieldsV1" {
			h.Errorf("entry %+v", e)
		}
	}
	for key, field := range map[string]string{"creator/": "f:serverID", "person/": "f:maintenance", "controller/status": "f:phase"} {
		if e, ok := entries[key]; !ok || e.FieldsV1 == nil || !strings.Contains(string(e.FieldsV1.GetRawBytes()), field) {
			h.Errorf("%s does not own %s: %+v", key, field, o.ManagedFields)
		}
	}
	if len(entries) != 3 {
		h.Errorf("%d entries: %+v", len(entries), o.ManagedFields)
	}
	if e := entries["creator/"]; e.FieldsV1 != nil && strings.Contains(string(e.FieldsV1.GetRawBytes()), "f:maintenance") {
		h.Errorf("creator still owns what person changed: %s", e.FieldsV1.GetRawBytes())
	}
	// Who names nobody is named after the client.
	h.must(h.c.Patch(h.ctx, o, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"description":"x"}}`))))
	if !slices.ContainsFunc(get(h, o).ManagedFields, func(e metav1.ManagedFieldsEntry) bool { return e.Manager == "contract.test" }) {
		h.Errorf("no entry of contract.test: %+v", o.ManagedFields)
	}
	if err := h.c.Patch(h.ctx, o, client.RawPatch(types.MergePatchType, []byte(`{}`)), client.FieldOwner(strings.Repeat("x", 129))); !apierrors.IsInvalid(err) {
		h.Errorf("a field manager of 129 characters: %v", err)
	}
}
