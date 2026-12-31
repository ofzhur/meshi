// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/osprofile"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

// namedProfile is a profile that names entries of the storage.
const namedProfile = "description: the web servers\nos: ubuntu-24.04\ndisks: lvm-linear\nusers: [ump]\nfirewall: web\n"

// inlineProfile is the profile of testdata/osprofile-inline.yaml, which
// names none.
func inlineProfile(t *testing.T) *v1alpha1.MeshiOSProfile {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "osprofile-inline.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var p v1alpha1.MeshiOSProfile
	if err := yaml.UnmarshalStrict(data, &p); err != nil {
		t.Fatal(err)
	}
	return &p
}

func osProfile(ns, name, yaml string) *v1alpha1.MeshiOSProfile {
	return &v1alpha1.MeshiOSProfile{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Spec: v1alpha1.MeshiOSProfileSpec{YAML: yaml}}
}

// directProfiles is a profile controller of the test's own, on a storage
// of its own and a clock the test sets, for profiles the suite's manager
// does not see.
type directProfiles struct {
	*OSProfileReconciler
	s       *testSuite
	storage *osprofiletest.Storage
	now     atomic.Pointer[time.Time]
	patches atomic.Int32
}

func (d *directProfiles) Now() time.Time { return *d.now.Load() }

func (d *directProfiles) forward(by time.Duration) {
	now := d.Now().Add(by)
	d.now.Store(&now)
}

func (s *testSuite) directProfiles(t *testing.T) *directProfiles {
	t.Helper()
	d := &directProfiles{s: s, storage: osprofiletest.New()}
	now := time.Now().UTC().Truncate(time.Second)
	d.now.Store(&now)
	watcher, ok := s.c.(client.WithWatch)
	if !ok {
		t.Fatalf("the suite's client %T cannot watch", s.c)
	}
	counting := interceptor.NewClient(watcher, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			d.patches.Add(1)
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	opts := Options{Clock: d, Profiles: osprofile.New(osprofile.Options{URL: newServer(t, d.storage), Now: d.Now})}
	d.OSProfileReconciler = &OSProfileReconciler{Client: counting, APIReader: s.c, Options: opts.withDefaults(nil)}
	return d
}

// create creates a profile the suite's manager does not see.
func (d *directProfiles) create(t *testing.T, p *v1alpha1.MeshiOSProfile) {
	t.Helper()
	p.Labels = map[string]string{labelDirect: "true"}
	if err := d.s.c.Create(context.Background(), p); err != nil {
		t.Fatalf("creating meshiosprofile %s: %v", p.Name, err)
	}
}

// reconcile runs the controller once on a profile and returns the profile
// with what the controller answered.
func (d *directProfiles) reconcile(t *testing.T, ns, name string) (*v1alpha1.MeshiOSProfile, time.Duration) {
	t.Helper()
	key := types.NamespacedName{Namespace: ns, Name: name}
	res, err := d.Reconcile(context.Background(), ctrl.Request{NamespacedName: key})
	if err != nil {
		t.Fatalf("reconciling %s: %v", name, err)
	}
	var p v1alpha1.MeshiOSProfile
	if err := d.s.c.Get(context.Background(), key, &p); err != nil {
		t.Fatal(err)
	}
	return &p, res.RequeueAfter
}

func checkValid(t *testing.T, p *v1alpha1.MeshiOSProfile, status metav1.ConditionStatus, reason, message string) {
	t.Helper()
	c := meta.FindStatusCondition(p.Status.Conditions, v1alpha1.ConditionValid)
	switch {
	case c == nil:
		t.Errorf("%s: no condition Valid", p.Name)
	case c.Status != status || c.Reason != reason || !strings.Contains(c.Message, message) || c.ObservedGeneration != p.Generation:
		t.Errorf("%s (generation %d): condition %+v, want %s %s with %q", p.Name, p.Generation, c, status, reason, message)
	}
	if p.Status.ObservedGeneration != p.Generation {
		t.Errorf("%s: observedGeneration %d, generation %d", p.Name, p.Status.ObservedGeneration, p.Generation)
	}
}

func TestOSProfileVerdicts(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	d := s.directProfiles(t)

	in := inlineProfile(t)
	in.Namespace = ns
	d.create(t, in)
	p, after := d.reconcile(t, ns, "inline")
	checkValid(t, p, metav1.ConditionTrue, "Valid", "ump takes the profile")
	if p.Status.OS != "debian-13" || p.Status.Family != "image" || p.Status.Archs != nil || p.Status.Description != "Debian 13 for the web servers" {
		t.Errorf("status %+v", p.Status)
	}
	if after != osprofile.RefreshInterval {
		t.Errorf("checked again after %s, want %s", after, osprofile.RefreshInterval)
	}
	if n := d.storage.Requests("/profiles/layouts.yaml"); n != 0 {
		t.Errorf("a profile without named entries asked for them %d times", n)
	}

	d.create(t, osProfile(ns, "named", namedProfile))
	p, _ = d.reconcile(t, ns, "named")
	checkValid(t, p, metav1.ConditionTrue, "Valid", "")
	if p.Status.OS != "ubuntu-24.04" || !slices.Equal(p.Status.Archs, []string{"amd64", "arm64"}) || p.Status.Description != "the web servers" {
		t.Errorf("status %+v", p.Status)
	}

	for name, tc := range map[string]struct{ yaml, message string }{
		"layout":  {strings.Replace(namedProfile, "lvm-linear", "raid7", 1), `layout "raid7" is not in layouts.yaml`},
		"user":    {strings.Replace(namedProfile, "[ump]", "[ump, ops]", 1), `user "ops" is not in users.yaml`},
		"no-key":  {strings.Replace(namedProfile, "[ump]", "[{name: ops, sudo: true, keys: [local]}]", 1), "gave no key"},
		"renamed": {"name: other\n" + namedProfile, `name: "other" is not the profile's name, renamed`},
		"users":   {namedProfile, "cannot name a profile"},
		"no-yaml": {"os: [", "line 1"},
		"two":     {namedProfile + "---\nmachine:\n  token: planted\n", "a profile is one YAML document, and this text goes on behind it"},
	} {
		d.create(t, osProfile(ns, name, tc.yaml))
		p, after := d.reconcile(t, ns, name)
		checkValid(t, p, metav1.ConditionFalse, "Invalid", tc.message)
		if after != osprofile.RefreshInterval {
			t.Errorf("%s: checked again after %s", name, after)
		}
	}

	// nothing is written while nothing changed, and a new spec is checked
	before := d.patches.Load()
	d.reconcile(t, ns, "named")
	d.forward(time.Minute)
	p, _ = d.reconcile(t, ns, "named")
	if n := d.patches.Load() - before; n != 0 {
		t.Errorf("%d status patches without a change", n)
	}
	p.Spec.YAML = strings.Replace(namedProfile, "os: ubuntu-24.04", "os: archlinux", 1)
	if err := s.c.Update(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	p, _ = d.reconcile(t, ns, "named")
	checkValid(t, p, metav1.ConditionTrue, "Valid", "")
	if p.Generation != 2 || p.Status.OS != "archlinux" || !slices.Equal(p.Status.Archs, []string{"amd64"}) {
		t.Errorf("generation %d, status %+v", p.Generation, p.Status)
	}

	// a change of the storage's entries shows after the refresh interval
	d.storage.Set("/profiles/firewalls.yaml", "firewalls:\n  default:\n    policy: drop\n    allow: [ssh]\n")
	p, _ = d.reconcile(t, ns, "named")
	checkValid(t, p, metav1.ConditionTrue, "Valid", "")
	d.forward(osprofile.RefreshInterval)
	p, _ = d.reconcile(t, ns, "named")
	checkValid(t, p, metav1.ConditionFalse, "Invalid", `firewall "web" is not in firewalls.yaml`)

	// one that is gone
	if err := s.c.Delete(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if res, err := d.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(p)}); err != nil || res.RequeueAfter != 0 {
		t.Errorf("a deleted profile: %+v, %v", res, err)
	}
}

func TestOSProfileStorageUnavailable(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	d := s.directProfiles(t)
	d.storage.Fail(http.StatusServiceUnavailable)
	d.create(t, osProfile(ns, "web", namedProfile))

	p, after := d.reconcile(t, ns, "web")
	checkValid(t, p, metav1.ConditionUnknown, "StorageUnavailable", "HTTP 503")
	if p.Status.OS != "ubuntu-24.04" || p.Status.Archs != nil {
		t.Errorf("status %+v", p.Status)
	}
	if after != osprofile.RetryInterval {
		t.Errorf("checked again after %s, want %s", after, osprofile.RetryInterval)
	}

	d.storage.Fail(0)
	d.forward(after)
	p, after = d.reconcile(t, ns, "web")
	checkValid(t, p, metav1.ConditionTrue, "Valid", "")
	if after != osprofile.RefreshInterval || !slices.Equal(p.Status.Archs, []string{"amd64", "arm64"}) {
		t.Errorf("after %s, status %+v", after, p.Status)
	}
}

// TestOSProfileUnreadableEntries: a file of named entries with something
// meshi's ump does not know makes the profiles that name entries unknown,
// not invalid: nothing is wrong with them.
func TestOSProfileUnreadableEntries(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	d := s.directProfiles(t)
	readable := d.storage.File("/profiles/layouts.yaml")
	d.storage.Set("/profiles/layouts.yaml", readable+"tiers: {}\n")
	d.create(t, osProfile(ns, "web", namedProfile))
	in := inlineProfile(t)
	in.Namespace = ns
	d.create(t, in)

	p, after := d.reconcile(t, ns, "web")
	checkValid(t, p, metav1.ConditionUnknown, "StorageUnavailable", "this meshi's ump cannot read")
	checkValid(t, p, metav1.ConditionUnknown, "StorageUnavailable", "the field tiers")
	if after != osprofile.RetryInterval {
		t.Errorf("checked again after %s, want %s", after, osprofile.RetryInterval)
	}
	p, _ = d.reconcile(t, ns, "inline")
	checkValid(t, p, metav1.ConditionTrue, "Valid", "")

	d.storage.Set("/profiles/layouts.yaml", readable)
	d.forward(after)
	p, _ = d.reconcile(t, ns, "web")
	checkValid(t, p, metav1.ConditionTrue, "Valid", "")
}

// TestOSProfileStatusBounds: whatever a profile written with kubectl
// holds, its status is one the CRD takes, short, and without a private
// key that stands in the place of a public one.
func TestOSProfileStatusBounds(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	d := s.directProfiles(t)
	const secret = "c2VjcmV0LWtleS1ieXRlcw"
	for name, tc := range map[string]struct{ yaml, message string }{
		"aliases":     {"os: &a debian-13\ndescription: *a\ndisks: lvm-linear\nusers: [ump]\n", "alias"},
		"private-key": {"os: debian-13\ndisks: lvm-linear\nusers:\n  - {name: ops, sudo: true, keys: ['-----BEGIN OPENSSH PRIVATE KEY----- " + secret + "']}\n", "private key"},
	} {
		d.create(t, osProfile(ns, name, tc.yaml))
		p, _ := d.reconcile(t, ns, name)
		checkValid(t, p, metav1.ConditionFalse, "Invalid", tc.message)
		for _, c := range p.Status.Conditions {
			if len(c.Message) > 1100 || strings.Contains(c.Message, secret) {
				t.Errorf("%s: the message has %d bytes: %.200s", name, len(c.Message), c.Message)
			}
		}
	}

	long := strings.Repeat("é", 15000)
	d.create(t, osProfile(ns, "long", strings.NewReplacer("the web servers", long, "ubuntu-24.04", long).Replace(namedProfile)))
	p, _ := d.reconcile(t, ns, "long")
	if p.Status.ObservedGeneration != p.Generation {
		t.Errorf("long: not checked: %+v", p.Status)
	}
	if os, description := len([]rune(p.Status.OS)), len([]rune(p.Status.Description)); os != 256 || description != 256 {
		t.Errorf("an OS of %d characters and a description of %d, want 256 of each", os, description)
	}

	// as many architectures as a catalogue may name, and more
	archs := make([]string, 40)
	for i := range archs {
		archs[i] = fmt.Sprintf(`"arch%d"`, i)
	}
	d.storage.Set(osprofiletest.Index, `{"profiles":[{"name":"ubuntu-24.04","os":"ubuntu-24.04","family":"image","archs":[`+strings.Join(archs, ",")+`]}]}`)
	d.forward(osprofile.RefreshInterval)
	d.create(t, osProfile(ns, "many", namedProfile))
	p, _ = d.reconcile(t, ns, "many")
	if len(p.Status.Archs) != 16 {
		t.Errorf("%d architectures", len(p.Status.Archs))
	}
}

// TestOSProfileController: the manager's controller checks a profile when
// it is created and when its spec changes.
func TestOSProfileController(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	p := osProfile(ns, "web", namedProfile)
	if err := s.c.Create(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	wait := func(what string, status metav1.ConditionStatus) {
		t.Helper()
		eventually(t, what, func() error {
			if err := s.c.Get(context.Background(), client.ObjectKeyFromObject(p), p); err != nil {
				return err
			}
			c := meta.FindStatusCondition(p.Status.Conditions, v1alpha1.ConditionValid)
			if c == nil || c.Status != status || p.Status.ObservedGeneration != p.Generation {
				return fmt.Errorf("generation %d, status %+v", p.Generation, p.Status)
			}
			return nil
		})
	}
	wait("the profile is valid", metav1.ConditionTrue)
	patch := client.MergeFrom(p.DeepCopy())
	p.Spec.YAML = strings.Replace(namedProfile, "lvm-linear", "raid7", 1)
	if err := s.c.Patch(context.Background(), p, patch); err != nil {
		t.Fatal(err)
	}
	wait("the changed profile is not valid", metav1.ConditionFalse)
}
