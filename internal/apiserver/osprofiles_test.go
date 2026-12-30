// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/ofzhur/ump/pkg/profile"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/osprofile"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

// userdataMark is in the userdata of the tests' profiles: it must show
// in no audit event, log line or error.
const userdataMark = "echo a-line-of-userdata"

// webProfile is a profile that names entries of the storage.
const webProfile = `# the web servers
description: Ubuntu for the web servers
os: ubuntu-24.04
disks: lvm-linear
users: [ump]
userdata:
  - name: web
    script: ` + userdataMark + `
`

// withStorage has the server read the OS profiles of the fake storage.
func withStorage(t *testing.T, st *osprofiletest.Storage) func(*Options) {
	t.Helper()
	srv := httptest.NewServer(st)
	t.Cleanup(srv.Close)
	return func(o *Options) { o.Profiles = osprofile.New(osprofile.Options{URL: srv.URL}) }
}

// ownProfile is a profile of one's own, checked unless mods say else.
func ownProfile(namespace, name string, mods ...func(*v1alpha1.MeshiOSProfile)) *v1alpha1.MeshiOSProfile {
	p := &v1alpha1.MeshiOSProfile{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: types.UID("uid-" + name), Generation: 2},
		Spec:       v1alpha1.MeshiOSProfileSpec{YAML: webProfile},
		Status: v1alpha1.MeshiOSProfileStatus{
			ObservedGeneration: 2,
			Conditions:         []metav1.Condition{condition(v1alpha1.ConditionValid, metav1.ConditionTrue, osprofile.ReasonValid, "ump takes the profile")},
			OS:                 "ubuntu-24.04", Family: "image", Archs: []string{"amd64", "arm64"}, Description: "Ubuntu for the web servers",
		},
	}
	for _, m := range mods {
		m(p)
	}
	return p
}

func (e *testEnv) getOSProfile(namespace, name string) *v1alpha1.MeshiOSProfile {
	e.t.Helper()
	var p v1alpha1.MeshiOSProfile
	if err := e.client.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: name}, &p); err != nil {
		e.t.Fatalf("getting OS profile %s/%s: %v", namespace, name, err)
	}
	return &p
}

func (e *testEnv) hasOSProfile(namespace, name string) bool {
	e.t.Helper()
	var p v1alpha1.MeshiOSProfile
	err := e.client.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: name}, &p)
	if err != nil && !apierrors.IsNotFound(err) {
		e.t.Fatal(err)
	}
	return err == nil
}

func TestListOSProfiles(t *testing.T) {
	unchecked := func(p *v1alpha1.MeshiOSProfile) { p.Status = v1alpha1.MeshiOSProfileStatus{} }
	changed := func(p *v1alpha1.MeshiOSProfile) { p.Generation = 3 }
	e := newEnv(t, ownProfile("team-a", "web"), ownProfile(ns, "web"), ownProfile(ns, "db", unchecked), ownProfile(ns, "new", changed))

	rec := e.do(http.MethodGet, "/api/v1/osprofiles", viewerToken, nil)
	expectStatus(t, rec, http.StatusOK)
	var got []string
	byName := map[string]OSProfile{}
	for _, p := range decode[OSProfileList](t, rec).Items {
		got = append(got, p.Namespace+"/"+p.Name)
		byName[p.Namespace+"/"+p.Name] = p
	}
	if want := []string{"default/db", "default/new", "default/web", "team-a/web"}; !slices.Equal(got, want) {
		t.Errorf("profiles %q, want %q", got, want)
	}
	web := byName["default/web"]
	if web.Source != "own" || web.YAML != webProfile || web.OS != "ubuntu-24.04" || web.Family != "image" || !slices.Equal(web.Archs, []string{"amd64", "arm64"}) ||
		web.Description != "Ubuntu for the web servers" || !web.Checked || web.Valid != (OSProfileValid{Status: "True", Reason: "Valid", Message: "ump takes the profile"}) {
		t.Errorf("profile %+v", web)
	}
	if p := byName["default/db"]; p.Checked || p.Archs == nil || p.Valid != (OSProfileValid{Status: "Unknown"}) {
		t.Errorf("a profile not checked yet %+v", p)
	}
	if p := byName["default/new"]; p.Checked || p.Valid.Status != "True" {
		t.Errorf("a profile changed since its check %+v", p)
	}

	rec = e.admin(http.MethodGet, "/api/v1/osprofiles?namespace=team-a", nil)
	if l := decode[OSProfileList](t, rec).Items; len(l) != 1 || l[0].Namespace != "team-a" {
		t.Errorf("one namespace: %+v", l)
	}
	rec = newEnv(t).admin(http.MethodGet, "/api/v1/osprofiles", nil)
	if strings.TrimSpace(rec.Body.String()) != `{"items":[]}` {
		t.Errorf("no profiles: %s", rec.Body)
	}

	expectStatus(t, e.admin(http.MethodGet, "/api/v1/osprofiles/default/web", nil), http.StatusOK)
	expectError(t, e.admin(http.MethodGet, "/api/v1/osprofiles/default/nothing", nil), http.StatusNotFound, CodeNotFound, "meshiosprofile default/nothing not found")
}

func TestWriteOSProfiles(t *testing.T) {
	e := newEnv(t)
	rec := e.admin(http.MethodPost, "/api/v1/osprofiles", map[string]any{"name": "web", "yaml": webProfile})
	expectStatus(t, rec, http.StatusCreated)
	if p := decode[OSProfile](t, rec); p.Namespace != ns || p.Name != "web" || p.YAML != webProfile || p.Checked {
		t.Errorf("created %+v", p)
	}
	if p := e.getOSProfile(ns, "web"); p.Spec.YAML != webProfile {
		t.Errorf("stored %q", p.Spec.YAML)
	}
	expectError(t, e.admin(http.MethodPost, "/api/v1/osprofiles", map[string]any{"name": "web", "yaml": webProfile}), http.StatusConflict, CodeConflict, "meshiosprofile default/web already exists")

	changed := strings.Replace(webProfile, "disks: lvm-linear", "disks: lvm-raid1", 1)
	rec = e.admin(http.MethodPatch, "/api/v1/osprofiles/default/web", map[string]any{"yaml": changed})
	expectStatus(t, rec, http.StatusOK)
	if p := decode[OSProfile](t, rec); p.YAML != changed {
		t.Errorf("patched %+v", p)
	}
	if p := e.getOSProfile(ns, "web"); p.Spec.YAML != changed {
		t.Errorf("stored %q", p.Spec.YAML)
	}
	expectError(t, e.admin(http.MethodPatch, "/api/v1/osprofiles/default/nothing", map[string]any{"yaml": changed}), http.StatusNotFound, CodeNotFound)
	expectError(t, e.admin(http.MethodPatch, "/api/v1/osprofiles/default/web", `{}`), http.StatusUnprocessableEntity, CodeInvalid, "yaml: is required")
	expectError(t, e.admin(http.MethodPatch, "/api/v1/osprofiles/default/web", `{"yaml":null}`), http.StatusUnprocessableEntity, CodeInvalid, "yaml: is required")
	expectError(t, e.admin(http.MethodPatch, "/api/v1/osprofiles/default/web", `{"name":"db"}`), http.StatusBadRequest, CodeBadRequest)

	expectStatus(t, e.admin(http.MethodDelete, "/api/v1/osprofiles/default/web", nil), http.StatusNoContent)
	if e.hasOSProfile(ns, "web") {
		t.Error("the profile is still there")
	}
	expectError(t, e.admin(http.MethodDelete, "/api/v1/osprofiles/default/web", nil), http.StatusNotFound, CodeNotFound)

	// every write is in the audit log, with its object and without the YAML
	events := e.audit.Named(audit.APIWrite)
	if len(events) == 0 {
		t.Fatal("no api.write events")
	}
	first := events[0]
	if first.Target == nil || first.Target.Kind != "MeshiOSProfile" || first.Outcome != audit.Success {
		t.Errorf("event %+v", first)
	}
	last := events[len(events)-1]
	if last.Target == nil || last.Target.Namespace != ns || last.Target.Name != "web" || last.Details["status"] != "404" {
		t.Errorf("event %+v", last)
	}
	e.expectNoUserdata()
}

// expectNoUserdata fails when the userdata of the tests' profiles is in
// the audit log or the server's log.
func (e *testEnv) expectNoUserdata() {
	e.t.Helper()
	data, err := json.Marshal(e.audit.Events())
	if err != nil {
		e.t.Fatal(err)
	}
	if strings.Contains(string(data), userdataMark) {
		e.t.Errorf("the audit log holds the YAML: %s", data)
	}
	if got := strings.Join(e.logs.all(), "\n"); strings.Contains(got, userdataMark) {
		e.t.Errorf("the log holds the YAML: %s", got)
	}
}

func TestWriteOSProfileRefused(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.WatchNamespaces = []string{ns} }}, ownProfile(ns, "there"))
	user := func(key string) string {
		return "os: debian-13\ndisks: lvm-linear\nusers:\n  - {name: ops, sudo: true, keys: ['" + key + "']}\n"
	}
	for _, tt := range []struct {
		name, body string
		parts      []string
	}{
		{"no YAML", "os: [", []string{"yaml: ", "line 1"}},
		{"nothing", "", []string{"yaml: is required"}},
		{"an unknown field", webProfile + "snapshots: daily\n", []string{"yaml: ", "this meshi's ump does not know the field snapshots"}},
		{"no users", "os: debian-13\ndisks: lvm-linear\n", []string{"yaml: ", "no users"}},
		{"another name", "name: db\n" + webProfile, []string{`yaml: name: "db" is not the profile's name, web`}},
		{"agent", user("agent"), []string{"yaml: ", "meshi has no SSH agent"}},
		{"a file", user("~/.ssh/id_ed25519.pub"), []string{"yaml: ", "meshi reads no files"}},
		{"a named key", user("laptop"), []string{"yaml: ", "meshi has no named keys"}},
		{"too large", webProfile + strings.Repeat("#", v1alpha1.MaxOSProfileYAML), []string{"yaml: ", "at most 65536 bytes"}},
	} {
		rec := e.admin(http.MethodPost, "/api/v1/osprofiles", map[string]any{"name": "web", "yaml": tt.body})
		expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, tt.parts...)
		rec = e.admin(http.MethodPatch, "/api/v1/osprofiles/default/there", map[string]any{"yaml": tt.body})
		if tt.name == "another name" {
			expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, `"db" is not the profile's name, there`)
		} else {
			expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, tt.parts...)
		}
	}
	for name, part := range map[string]string{"": "name: is required", "Web": "name: ", "users": "name: ", "a/b": "name: "} {
		rec := e.admin(http.MethodPost, "/api/v1/osprofiles", map[string]any{"name": name, "yaml": webProfile})
		expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, part)
	}
	rec := e.admin(http.MethodPost, "/api/v1/osprofiles", map[string]any{"namespace": "other", "name": "web", "yaml": webProfile})
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, `namespace: meshi does not watch namespace "other"`)
	if e.hasOSProfile(ns, "web") || e.hasOSProfile("other", "web") {
		t.Error("a refused profile was stored")
	}
	if p := e.getOSProfile(ns, "there"); p.Spec.YAML != webProfile {
		t.Errorf("a refused change was stored: %q", p.Spec.YAML)
	}
	expectError(t, e.admin(http.MethodPost, "/api/v1/osprofiles", `{"name":"web","yaml":"","os":"x"}`), http.StatusBadRequest, CodeBadRequest)
	e.expectNoUserdata()
}

// laggingProfileEnv is a server whose cache holds the profile *cached, or
// none when that is nil, whatever is stored. patch, when set, runs before
// each patch, with a client that reads what is stored.
func laggingProfileEnv(t *testing.T, cached **v1alpha1.MeshiOSProfile, patch func(c client.Client), objs ...client.Object) *testEnv {
	t.Helper()
	funcs := interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		p, ok := obj.(*v1alpha1.MeshiOSProfile)
		if !ok || ctx.Value(liveKey{}) != nil {
			return c.Get(ctx, key, obj, opts...)
		}
		if *cached == nil {
			return apierrors.NewNotFound(schema.GroupResource{Group: v1alpha1.GroupVersion.Group, Resource: "meshiosprofiles"}, key.Name)
		}
		(*cached).DeepCopyInto(p)
		return nil
	}}
	if patch != nil {
		funcs.Patch = func(ctx context.Context, c client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
			patch(c)
			return c.Patch(ctx, obj, p, opts...)
		}
	}
	storage := withStorage(t, osprofiletest.New())
	return newEnvWith(t, envConfig{interceptors: &funcs, opts: func(o *Options) {
		storage(o)
		o.APIReader = liveReader{o.Client}
	}}, objs...)
}

// storedYAML is the YAML of a profile as the API server has it, past a
// lagging cache.
func (e *testEnv) storedYAML(namespace, name string) string {
	e.t.Helper()
	p, err := getOSProfile(context.Background(), liveReader{e.client}, namespace, name)
	if err != nil {
		e.t.Fatal(err)
	}
	return p.Spec.YAML
}

// TestWriteOSProfilePastTheCache: a write does what its answer says also
// when the cache has not seen the write before it.
func TestWriteOSProfilePastTheCache(t *testing.T) {
	const at = "/api/v1/osprofiles/default/web"
	second := strings.Replace(webProfile, "lvm-linear", "lvm-raid1", 1)
	// The cache keeps the first text.
	cached := ownProfile(ns, "web")
	e := laggingProfileEnv(t, &cached, nil, ownProfile(ns, "web"))
	for i, yaml := range []string{second, webProfile, second} {
		rec := e.admin(http.MethodPatch, at, map[string]any{"yaml": yaml})
		expectStatus(t, rec, http.StatusOK)
		if p := decode[OSProfile](t, rec); p.YAML != yaml {
			t.Errorf("change %d answers %q", i+1, p.YAML)
		}
		if got := e.storedYAML(ns, "web"); got != yaml {
			t.Errorf("change %d is answered 200, and stored is %q", i+1, got)
		}
	}
	// a check is of the text it gets
	rec := e.admin(http.MethodPatch, at+"?dryRun=true", map[string]any{"yaml": webProfile})
	expectStatus(t, rec, http.StatusOK)
	if p := decode[OSProfile](t, rec); p.YAML != webProfile || p.Valid.Status != "True" {
		t.Errorf("checked %+v", p)
	}

	// the name is free again at once
	expectStatus(t, e.admin(http.MethodDelete, at, nil), http.StatusNoContent)
	expectError(t, e.admin(http.MethodPatch, at, map[string]any{"yaml": second}), http.StatusNotFound, CodeNotFound, "meshiosprofile default/web not found")
	expectError(t, e.admin(http.MethodDelete, at, nil), http.StatusNotFound, CodeNotFound)
	expectStatus(t, e.admin(http.MethodPost, "/api/v1/osprofiles?dryRun=true", map[string]any{"name": "web", "yaml": webProfile}), http.StatusOK)
	expectStatus(t, e.admin(http.MethodPost, "/api/v1/osprofiles", map[string]any{"name": "web", "yaml": webProfile}), http.StatusCreated)

	// a profile just created, which the cache does not have
	cached = nil
	expectStatus(t, e.admin(http.MethodPatch, at+"?dryRun=true", map[string]any{"yaml": second}), http.StatusOK)
	expectStatus(t, e.admin(http.MethodPatch, at, map[string]any{"yaml": second}), http.StatusOK)
	if got := e.storedYAML(ns, "web"); got != second {
		t.Errorf("stored %q", got)
	}
	for _, query := range []string{"", "?dryRun=true"} {
		expectError(t, e.admin(http.MethodPost, "/api/v1/osprofiles"+query, map[string]any{"name": "web", "yaml": webProfile}), http.StatusConflict, CodeConflict, "already exists")
	}
	expectStatus(t, e.admin(http.MethodDelete, at, nil), http.StatusNoContent)
}

// TestPatchOSProfileConflict: a profile that somebody else changes
// between the read and the write is read again; one that keeps changing
// is a conflict.
func TestPatchOSProfileConflict(t *testing.T) {
	const at = "/api/v1/osprofiles/default/web"
	other := strings.Replace(webProfile, "lvm-linear", "lvm-raid1", 1)
	conflicts, patches := 1, 0
	var cached *v1alpha1.MeshiOSProfile
	e := laggingProfileEnv(t, &cached, func(c client.Client) {
		patches++
		if patches > conflicts {
			return
		}
		p, err := getOSProfile(context.Background(), c, ns, "web")
		if err != nil {
			t.Error(err)
			return
		}
		p.Spec.YAML = other + strings.Repeat("#", patches)
		if err := c.Update(context.Background(), p); err != nil {
			t.Error(err)
		}
	}, ownProfile(ns, "web"))

	// The text is the one the read found: only the change made meanwhile
	// tells the two apart.
	expectStatus(t, e.admin(http.MethodPatch, at, map[string]any{"yaml": webProfile}), http.StatusOK)
	if patches != 2 {
		t.Errorf("%d patches, want 2", patches)
	}
	if got := e.storedYAML(ns, "web"); got != webProfile {
		t.Errorf("stored %q", got)
	}

	conflicts, patches = 1000, 0
	expectError(t, e.admin(http.MethodPatch, at, map[string]any{"yaml": webProfile}), http.StatusConflict, CodeConflict, "meshiosprofile default/web keeps changing; try again")
	if got := e.storedYAML(ns, "web"); got == webProfile {
		t.Error("a refused change was stored")
	}
}

// TestHostileOSProfile: a text made to cost meshi its memory is refused
// before anything is made of it, with a short error, and a private key
// given for a public one, or a machine configuration of Talos behind the
// profile, is told without repeating it.
func TestHostileOSProfile(t *testing.T) {
	e := newEnv(t, ownProfile(ns, "there"))
	const secret = "c2VjcmV0LWtleS1ieXRlcw"
	key := "-----BEGIN OPENSSH PRIVATE KEY-----\n" + secret + "\n-----END OPENSSH PRIVATE KEY-----\n"
	bomb := "os: debian-13\nusers: [ump]\ndisks:\n  a0: &a0 [x, x, x, x, x, x, x, x, x, x]\n"
	for i := 1; i < 8; i++ {
		bomb += fmt.Sprintf("  a%d: &a%d [%s]\n", i, i, strings.TrimSuffix(strings.Repeat(fmt.Sprintf("*a%d, ", i-1), 10), ", "))
	}
	for _, tt := range []struct{ name, yaml, part string }{
		{"aliases", bomb, "alias"},
		{"repeated keys", strings.Repeat("a:\n", 1500), "is repeated"},
		{"a huge target", "os: debian-13\nusers: [ump]\ndisks:\n  parts:\n    - {type: slice, target: ['" + strings.Repeat("a{1000}", 290) + "'], size: 1G, filesystem: none}\n", "repeats too much"},
		{"a private key", "os: debian-13\ndisks: lvm-linear\nusers:\n  - name: ops\n    keys:\n      - |\n        " + strings.ReplaceAll(strings.TrimSpace(key), "\n", "\n        ") + "\n", "private key"},
		{"a machine configuration behind it", webProfile + "---\nversion: v1alpha1\nmachine:\n  token: " + secret + "\n", "a profile is one YAML document, and this text goes on behind it"},
		{"one that is cut", webProfile + "...\nmachine:\n  token: \"" + secret + "\n", "a profile is one YAML document, and this text goes on behind it"},
		{"a long field", "os: debian-13\nusers: [ump]\ndisks: lvm-linear\n" + strings.Repeat("x", 1000) + ": 1\n" + strings.Repeat("y", 1000) + ": 1\n", "does not know"},
	} {
		for _, rec := range []*httptest.ResponseRecorder{
			e.admin(http.MethodPost, "/api/v1/osprofiles", map[string]any{"name": "web", "yaml": tt.yaml}),
			e.admin(http.MethodPost, "/api/v1/osprofiles?dryRun=true", map[string]any{"name": "web", "yaml": tt.yaml}),
			e.admin(http.MethodPatch, "/api/v1/osprofiles/default/there", map[string]any{"yaml": tt.yaml}),
		} {
			expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "yaml: ", tt.part)
			if n := rec.Body.Len(); n > 2048 {
				t.Errorf("%s: an error of %d bytes", tt.name, n)
			}
			if strings.Contains(rec.Body.String(), secret) {
				t.Errorf("%s: the answer holds the key: %s", tt.name, rec.Body)
			}
		}
	}
	data, err := json.Marshal(e.audit.Events())
	if err != nil {
		t.Fatal(err)
	}
	if log := strings.Join(e.logs.all(), "\n"); strings.Contains(log, secret) || strings.Contains(string(data), secret) {
		t.Errorf("the key is in the log or the audit log:\n%s\n%s", log, data)
	}
}

func TestOSProfileInSystemNamespace(t *testing.T) {
	cfg := &testConfig{conf: parseConfig(t, "publicURL: https://meshi.example.com\n")}
	e := newEnvWith(t, envConfig{opts: func(o *Options) {
		o.SystemNamespace = "meshi-system"
		o.AuthConfig = cfg
	}})
	rec := e.admin(http.MethodPost, "/api/v1/osprofiles", map[string]any{"namespace": "meshi-system", "name": "web", "yaml": webProfile})
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, `namespace: "meshi-system" is meshi's own namespace`, "create the profile in another namespace")
}

// TestCheckOSProfile: a check (?dryRun=true) answers what the write would
// and what ump says of the profile, stores nothing and leaves no
// api.write event.
func TestCheckOSProfile(t *testing.T) {
	st := osprofiletest.New()
	e := newEnvWith(t, envConfig{opts: withStorage(t, st)}, ownProfile(ns, "there"))

	rec := e.admin(http.MethodPost, "/api/v1/osprofiles?dryRun=true", map[string]any{"name": "web", "yaml": webProfile})
	expectStatus(t, rec, http.StatusOK)
	p := decode[OSProfile](t, rec)
	if !p.Checked || p.Valid.Status != "True" || p.Valid.Reason != "Valid" || p.OS != "ubuntu-24.04" || !slices.Equal(p.Archs, []string{"amd64", "arm64"}) || p.Name != "web" || p.YAML != webProfile {
		t.Errorf("a valid profile %+v", p)
	}
	// what only the storage tells is in valid
	rec = e.admin(http.MethodPost, "/api/v1/osprofiles?dryRun=true", map[string]any{"name": "web", "yaml": strings.Replace(webProfile, "lvm-linear", "raid7", 1)})
	expectStatus(t, rec, http.StatusOK)
	if p = decode[OSProfile](t, rec); p.Valid.Status != "False" || !strings.Contains(p.Valid.Message, `layout "raid7" is not in layouts.yaml`) {
		t.Errorf("a layout the storage lacks %+v", p)
	}
	// the errors are the write's
	expectError(t, e.admin(http.MethodPost, "/api/v1/osprofiles?dryRun=true", map[string]any{"name": "web", "yaml": "os: ["}), http.StatusUnprocessableEntity, CodeInvalid, "yaml: ")
	expectError(t, e.admin(http.MethodPost, "/api/v1/osprofiles?dryRun=true", map[string]any{"name": "there", "yaml": webProfile}), http.StatusConflict, CodeConflict)
	if e.hasOSProfile(ns, "web") {
		t.Error("a check stored the profile")
	}

	rec = e.admin(http.MethodPatch, "/api/v1/osprofiles/default/there?dryRun=true", map[string]any{"yaml": strings.Replace(webProfile, "ubuntu-24.04", "archlinux", 1)})
	expectStatus(t, rec, http.StatusOK)
	if p = decode[OSProfile](t, rec); p.Valid.Status != "True" || p.OS != "archlinux" || !slices.Equal(p.Archs, []string{"amd64"}) {
		t.Errorf("a checked change %+v", p)
	}
	expectError(t, e.admin(http.MethodPatch, "/api/v1/osprofiles/default/nothing?dryRun=true", map[string]any{"yaml": webProfile}), http.StatusNotFound, CodeNotFound)
	if got := e.getOSProfile(ns, "there"); got.Spec.YAML != webProfile {
		t.Errorf("a check changed the profile: %q", got.Spec.YAML)
	}
	if events := e.audit.Named(audit.APIWrite); len(events) != 0 {
		t.Errorf("checks left %d api.write events: %+v", len(events), events)
	}

	// the storage cannot be read
	st.Fail(http.StatusInternalServerError)
	e = newEnvWith(t, envConfig{opts: withStorage(t, st)})
	rec = e.admin(http.MethodPost, "/api/v1/osprofiles?dryRun=true", map[string]any{"name": "web", "yaml": webProfile})
	expectStatus(t, rec, http.StatusOK)
	if p = decode[OSProfile](t, rec); p.Valid.Status != "Unknown" || p.Valid.Reason != "StorageUnavailable" || !strings.Contains(p.Valid.Message, "HTTP 500") {
		t.Errorf("without the storage %+v", p)
	}

	// a value that is neither true nor false never writes
	for _, v := range []string{"yes", "True", "1", "All"} {
		rec = e.admin(http.MethodPost, "/api/v1/osprofiles?dryRun="+v, map[string]any{"name": "web", "yaml": webProfile})
		expectError(t, rec, http.StatusBadRequest, CodeBadRequest, "dryRun: must be true or false")
	}
	if e.hasOSProfile(ns, "web") {
		t.Error("a mistyped check stored the profile")
	}
	expectStatus(t, e.admin(http.MethodPost, "/api/v1/osprofiles?dryRun=false", map[string]any{"name": "web", "yaml": webProfile}), http.StatusCreated)
	if !e.hasOSProfile(ns, "web") {
		t.Error("dryRun=false did not store the profile")
	}
	e.expectNoUserdata()
}

func TestOSProfilePermissions(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-viewer", "vera", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{"team-a"}})
	ts.add("s-operator", "otto", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{"team-a"}})
	ts.add("s-admin", "ada", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{"team-a"}}, authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{"team-b"}})
	sessions := withSessions(ts)
	storage := withStorage(t, osprofiletest.New())
	e := newEnvWith(t, envConfig{opts: func(o *Options) { sessions(o); storage(o) }},
		ownProfile("team-a", "web"), ownProfile("team-b", "web"), ownProfile("team-c", "web"))
	body := func(namespace string) map[string]any {
		return map[string]any{"namespace": namespace, "name": "new", "yaml": webProfile}
	}
	change := map[string]any{"yaml": webProfile}

	for _, session := range []string{"s-viewer", "s-operator"} {
		expectStatus(t, e.as(session, http.MethodGet, "/api/v1/osprofiles/team-a/web", nil), http.StatusOK)
		expectStatus(t, e.as(session, http.MethodGet, "/api/v1/osprofile-catalogue", nil), http.StatusOK)
		expectStatus(t, e.as(session, http.MethodGet, "/api/v1/osprofile-catalogue/ubuntu-24.04", nil), http.StatusOK)
		for _, rec := range []*httptest.ResponseRecorder{
			e.as(session, http.MethodPost, "/api/v1/osprofiles", body("team-a")),
			e.as(session, http.MethodPost, "/api/v1/osprofiles?dryRun=true", body("team-a")),
			e.as(session, http.MethodPatch, "/api/v1/osprofiles/team-a/web", change),
			e.as(session, http.MethodPatch, "/api/v1/osprofiles/team-a/web?dryRun=true", change),
			e.as(session, http.MethodDelete, "/api/v1/osprofiles/team-a/web", nil),
		} {
			expectError(t, rec, http.StatusForbidden, CodeForbidden, "accounts.write")
			if p := decode[errorBody](t, rec).Error.Permission; p != "accounts.write" {
				t.Errorf("%s: permission %q", session, p)
			}
		}
	}

	// an admin of team-a writes there, reads team-b, and finds nothing in
	// team-c
	expectStatus(t, e.as("s-admin", http.MethodPost, "/api/v1/osprofiles", body("team-a")), http.StatusCreated)
	expectStatus(t, e.as("s-admin", http.MethodDelete, "/api/v1/osprofiles/team-a/new", nil), http.StatusNoContent)
	expectError(t, e.as("s-admin", http.MethodPost, "/api/v1/osprofiles", body("team-b")), http.StatusForbidden, CodeForbidden, "accounts.write")
	e.audit.Reset()
	expectError(t, e.as("s-admin", http.MethodPost, "/api/v1/osprofiles?dryRun=true", body("team-b")), http.StatusForbidden, CodeForbidden, "accounts.write")
	if got := e.audit.Events(); len(got) != 1 || got[0].Event != audit.AccessDenied || got[0].Target == nil || got[0].Target.Kind != "MeshiOSProfile" {
		t.Errorf("a refused check is recorded as %+v, want one access.denied", got)
	}
	expectError(t, e.as("s-admin", http.MethodPost, "/api/v1/osprofiles", body("team-c")), http.StatusNotFound, CodeNotFound, "namespace team-c not found")
	for _, rec := range []*httptest.ResponseRecorder{
		e.as("s-admin", http.MethodGet, "/api/v1/osprofiles/team-c/web", nil),
		e.as("s-admin", http.MethodPatch, "/api/v1/osprofiles/team-c/web", change),
		e.as("s-admin", http.MethodDelete, "/api/v1/osprofiles/team-c/web", nil),
	} {
		expectError(t, rec, http.StatusNotFound, CodeNotFound, "meshiosprofile team-c/web not found")
	}
	rec := e.as("s-admin", http.MethodGet, "/api/v1/osprofiles", nil)
	var got []string
	for _, p := range decode[OSProfileList](t, rec).Items {
		got = append(got, p.Namespace)
	}
	if !slices.Equal(got, []string{"team-a", "team-b"}) {
		t.Errorf("namespaces listed %q", got)
	}

	// the shared tokens
	e = newEnv(t, ownProfile(ns, "web"))
	expectStatus(t, e.do(http.MethodGet, "/api/v1/osprofiles/default/web", viewerToken, nil), http.StatusOK)
	expectError(t, e.do(http.MethodDelete, "/api/v1/osprofiles/default/web", viewerToken, nil), http.StatusForbidden, CodeForbidden)
	expectStatus(t, e.admin(http.MethodDelete, "/api/v1/osprofiles/default/web", nil), http.StatusNoContent)
	expectStatus(t, e.do(http.MethodGet, "/api/v1/osprofiles", "", nil), http.StatusUnauthorized)

	// auth mode none
	e = newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthMode = AuthModeNone }})
	expectStatus(t, e.do(http.MethodPost, "/api/v1/osprofiles", "", map[string]any{"name": "web", "yaml": webProfile}), http.StatusCreated)
}

func TestOSProfileCatalogue(t *testing.T) {
	st := osprofiletest.New()
	index := `{"profiles":[
		{"name":"talos-1.11","os":"talos-1.11","family":"talos","archs":["amd64"],"description":"Talos"},
		{"name":"plan9-5","os":"plan9-5","family":"plan9","archs":["amd64"],"description":"Plan 9"},
		{"name":"archlinux","os":"archlinux","family":"image","archs":["amd64"],"description":"Arch"},
		{"name":"ubuntu-24.04","os":"ubuntu-24.04","family":"image"}]}`
	st.Set(osprofiletest.Index, index)
	opts := withStorage(t, st)
	e := newEnvWith(t, envConfig{opts: opts})
	rec := e.do(http.MethodGet, "/api/v1/osprofile-catalogue", viewerToken, nil)
	expectStatus(t, rec, http.StatusOK)
	c := decode[OSProfileCatalogue](t, rec)
	if !strings.HasPrefix(c.Storage, "http://127.0.0.1:") || c.Builtin || c.FetchedAt == nil || c.Error != "" || len(c.Profiles) != 4 {
		t.Fatalf("catalogue %+v", c)
	}
	want := []PublishedProfile{
		{Source: "published", Name: "ubuntu-24.04", OS: "ubuntu-24.04", Family: "image", Archs: []string{}, Offered: true},
		{Source: "published", Name: "archlinux", OS: "archlinux", Family: "image", Archs: []string{"amd64"}, Description: "Arch", Offered: true},
		{Source: "published", Name: "talos-1.11", OS: "talos-1.11", Family: "talos", Archs: []string{"amd64"}, Description: "Talos",
			Problem: "meshi does not install Talos yet"},
		{Source: "published", Name: "plan9-5", OS: "plan9-5", Family: "plan9", Archs: []string{"amd64"}, Description: "Plan 9",
			Problem: "this meshi's ump does not know the family plan9 of plan9-5; a newer meshi may"},
	}
	for i, p := range c.Profiles {
		w := want[i]
		if p.Name != w.Name || p.Source != w.Source || p.OS != w.OS || p.Family != w.Family || !slices.Equal(p.Archs, w.Archs) || p.Archs == nil || p.Description != w.Description || p.Offered != w.Offered || p.Problem != w.Problem {
			t.Errorf("profile %d: %+v, want %+v", i, p, w)
		}
	}

	// no index: the built-in list
	st.Remove(osprofiletest.Index)
	e = newEnvWith(t, envConfig{opts: withStorage(t, st)})
	c = decode[OSProfileCatalogue](t, e.admin(http.MethodGet, "/api/v1/osprofile-catalogue", nil))
	if !c.Builtin || c.Error != "" || len(c.Profiles) != len(profile.Builtin().Profiles) || c.Profiles[0].Name != "ubuntu-26.04" {
		t.Errorf("the built-in list %+v", c)
	}

	// never read
	st.Fail(http.StatusInternalServerError)
	e = newEnvWith(t, envConfig{opts: withStorage(t, st)})
	rec = e.admin(http.MethodGet, "/api/v1/osprofile-catalogue", nil)
	expectStatus(t, rec, http.StatusOK)
	if c = decode[OSProfileCatalogue](t, rec); c.Error == "" || !strings.Contains(c.Error, "HTTP 500") || c.FetchedAt != nil || c.Profiles == nil || len(c.Profiles) != 0 {
		t.Errorf("a storage never read: %+v", c)
	}

	// read once, then failing: the last good list with the error
	st.Fail(0)
	st.Set(osprofiletest.Index, index)
	srv := httptest.NewServer(st)
	t.Cleanup(srv.Close)
	e = newEnvWith(t, envConfig{opts: func(o *Options) {
		o.Profiles = osprofile.New(osprofile.Options{URL: srv.URL, RefreshInterval: 1})
	}})
	expectStatus(t, e.admin(http.MethodGet, "/api/v1/osprofile-catalogue", nil), http.StatusOK)
	st.Fail(http.StatusBadGateway)
	c = decode[OSProfileCatalogue](t, e.admin(http.MethodGet, "/api/v1/osprofile-catalogue", nil))
	if !strings.Contains(c.Error, "HTTP 502") || c.FetchedAt == nil || len(c.Profiles) != 4 {
		t.Errorf("the last good list: %+v", c)
	}
}

func TestPublishedProfile(t *testing.T) {
	st := osprofiletest.New()
	e := newEnvWith(t, envConfig{opts: withStorage(t, st)})
	rec := e.do(http.MethodGet, "/api/v1/osprofile-catalogue/ubuntu-24.04", viewerToken, nil)
	expectStatus(t, rec, http.StatusOK)
	f := decode[PublishedProfileFile](t, rec)
	if f.Source != "published" || f.Name != "ubuntu-24.04" || f.Problem != "" || f.YAML != st.File("/profiles/ubuntu-24.04.yaml") || !strings.Contains(f.YAML, "# ") {
		t.Errorf("file %+v", f)
	}
	if p, err := profile.Parse([]byte(f.YAML)); err != nil || p.OS != "ubuntu-24.04" {
		t.Errorf("it does not parse back: %v", err)
	}

	before := st.Total()
	expectError(t, e.admin(http.MethodGet, "/api/v1/osprofile-catalogue/debian-13", nil), http.StatusNotFound, CodeNotFound, "debian-13")
	if st.Total() != before {
		t.Error("a name the catalogue does not list was asked for")
	}
	st.Remove("/profiles/archlinux.yaml")
	expectError(t, e.admin(http.MethodGet, "/api/v1/osprofile-catalogue/archlinux", nil), http.StatusNotFound, CodeNotFound, "HTTP 404")
	st.Fail(http.StatusInternalServerError)
	expectError(t, e.admin(http.MethodGet, "/api/v1/osprofile-catalogue/freebsd-15.1", nil), http.StatusServiceUnavailable, CodeUnavailable, "HTTP 500")

	// a profile with a field of a newer ump
	st = osprofiletest.New()
	st.Set("/profiles/archlinux.yaml", "os: archlinux\nsnapshots: daily\n")
	e = newEnvWith(t, envConfig{opts: withStorage(t, st)})
	rec = e.admin(http.MethodGet, "/api/v1/osprofile-catalogue/archlinux", nil)
	expectStatus(t, rec, http.StatusOK)
	if f = decode[PublishedProfileFile](t, rec); f.YAML != "" || !strings.Contains(f.Problem, "this meshi's ump does not know the field snapshots") {
		t.Errorf("file %+v", f)
	}
}

// TestOSProfilesByDefault: without a cache of its own the server reads
// ump's storage, and nothing at start.
func TestOSProfilesByDefault(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.Profiles = nil }})
	if got := e.srv.opts.Profiles.URL(); got != profile.DefaultStorage {
		t.Errorf("storage %s", got)
	}
}
