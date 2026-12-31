// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/osprofile"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

// noKeepNixOS is ump's word on NixOS in the partitions of another system.
const noKeepNixOS = "NixOS cannot be put into existing partitions yet: choose disk by disk"

// keepAll is the wish to replace the one old system and keep the rest.
var keepAll = map[string]any{"way": "keep"}

// lvmHost is a host with installtest's server whose data can be kept: the
// root and /home in the volume group "system", and the group "data" with
// PostgreSQL's files and a backup nobody mounts. change changes what the
// look found.
func lvmHost(t *testing.T, change func(*disks.Survey), mods ...func(*v1alpha1.MeshiHost)) (*v1alpha1.MeshiHost, *v1alpha1.MeshiHostDisks) {
	t.Helper()
	m, err := installtest.Start(installtest.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	if err := m.SetDisks(installtest.LVMSurvey()); err != nil {
		t.Fatal(err)
	}
	s := m.Disks()
	if change != nil {
		change(s)
	}
	return lookedAt(t, robotHost("2345678", mods...), s, t0.Add(-12*time.Minute))
}

// itemNamed is the item of that name; the test fails without one.
func itemNamed(t *testing.T, items []DiskItem, name string) DiskItem {
	t.Helper()
	for _, it := range items {
		if it.Name == name {
			return it
		}
	}
	t.Fatalf("no %s in %+v", name, items)
	return DiskItem{}
}

func hasItem(items []DiskItem, name string) bool {
	return slices.ContainsFunc(items, func(it DiskItem) bool { return it.Name == name })
}

// TestDecideKeep: the plan of the way keep says what goes, what stays and
// where that is mounted; a volume named in keep.format goes as well; the
// decision that is saved is the one the plan showed, and the server is not
// for others with it.
func TestDecideKeep(t *testing.T) {
	h, kept := lvmHost(t, nil)
	e := newEnv(t, robotAccount(), h, kept)
	p := e.plan(keepAll)
	if len(p.Problems) != 0 || p.Hash == "" || p.Kept != 3 {
		t.Fatalf("plan %+v", p)
	}
	root := itemNamed(t, p.Gone, "system/root")
	if root.At != "/" || root.Key == "" || root.CanErase || len(root.Mounts) != 0 {
		t.Errorf("the old root %+v", root)
	}
	if boot := p.Gone; !slices.ContainsFunc(boot, func(it DiskItem) bool { return it.At == "/boot" }) {
		t.Errorf("/boot is not in %+v", boot)
	}
	pg := itemNamed(t, p.Stays, "data/pg")
	if len(pg.Mounts) != 1 || pg.Mounts[0] != (DiskMount{At: "/var/lib/postgresql"}) || !pg.CanErase || pg.Key == "" {
		t.Errorf("data/pg %+v", pg)
	}
	if backup := itemNamed(t, p.Stays, "data/backup"); len(backup.Mounts) != 0 || backup.CanErase {
		t.Errorf("a volume the old system does not mount: %+v", backup)
	}
	if w := p.Warnings; len(w) == 0 || w[0].Code != disks.WarnNoBackup {
		t.Errorf("warnings %+v", w)
	}

	// one volume more goes: another decision
	home := itemNamed(t, p.Stays, "system/home")
	less := map[string]any{"way": "keep", "keep": map[string]any{"format": []string{home.Key}}}
	q := e.plan(less)
	if gone := itemNamed(t, q.Gone, "system/home"); q.Hash == p.Hash || q.Kept != 2 || gone.At != "/home" || gone.Key != home.Key || hasItem(q.Stays, "system/home") || !q.Loses {
		t.Errorf("without /home %+v", q)
	}
	// what cannot be formatted is ump's to say
	esp := p.Stays[slices.IndexFunc(p.Stays, func(it DiskItem) bool { return len(it.Mounts) > 0 && it.Mounts[0].At == "/boot/efi" })]
	if r := e.plan(map[string]any{"way": "keep", "keep": map[string]any{"format": []string{esp.Key}}}); esp.CanErase || len(r.Problems) != 1 ||
		r.Problems[0].Field != "keep.format[0]" || r.Problems[0].Key != esp.Key || !strings.Contains(r.Problems[0].Text, "ump never formats") {
		t.Errorf("formatting the EFI system partition: %+v", r.Problems)
	}
	// the old system's files stay as well
	aside := map[string]any{"way": "keep", "keep": map[string]any{"root": root.Key, "keepRoot": true}}
	if r := e.plan(aside); len(r.Problems) != 0 || !hasItem(r.Stays, "system/root") || hasItem(r.Gone, "system/root") || r.Kept != 3 ||
		!slices.ContainsFunc(r.Warnings, func(n SurveyNote) bool { return n.Code == disks.WarnRoom }) {
		t.Errorf("with the old system's files %+v", r)
	}

	// it is not for others, whatever is typed
	free := saveBody(less, q, map[string]any{"free": true, "confirm": hostName})
	expectError(t, e.admin(http.MethodPut, decisionPath, free), http.StatusUnprocessableEntity, CodeInvalid, "free: a server whose data is kept is not for others")
	if e.stored().Spec.Decision != nil {
		t.Fatal("the refused decision is stored")
	}

	rec := e.admin(http.MethodPut, decisionPath, saveBody(less, q, nil))
	expectStatus(t, rec, http.StatusOK)
	got := decode[HostDisks](t, rec)
	d := got.Decision
	if d == nil || d.Way != "keep" || d.Hash != q.Hash || d.Free || d.Kept != 2 || d.KeepRoot || !strings.HasPrefix(d.Words, "keep the data, replace the system") ||
		itemNamed(t, d.Gone, "system/home").At != "/home" || itemNamed(t, d.Stays, "data/pg").Mounts[0].At != "/var/lib/postgresql" || itemNamed(t, d.Stays, "data/pg").Key != "" {
		t.Fatalf("decision %+v", d)
	}
	if d.Expires == nil || !d.Expires.Equal(t0.Add(30*24*time.Hour)) {
		t.Errorf("it loses /home, and runs out %v", d.Expires)
	}
	if c := got.Condition; c == nil || c.Status != "False" || c.Reason != v1alpha1.DisksFreeKeepsData || c.Message != "its data is to be kept: it can be installed, not claimed" {
		t.Errorf("condition %+v", got.Condition)
	}
	if ev := e.audit.Named(audit.DisksDecided); len(ev) != 1 || ev[0].Details["way"] != "keep" {
		t.Errorf("audit %+v", ev)
	}
	// saved again with the old root's files, and taken back
	p = e.plan(aside)
	rec = e.admin(http.MethodPut, decisionPath, saveBody(aside, p, nil))
	expectStatus(t, rec, http.StatusOK)
	if got = decode[HostDisks](t, rec); !got.Decision.KeepRoot || got.Decision.Kept != 3 {
		t.Errorf("decision %+v", got.Decision)
	}
	rec = e.admin(http.MethodDelete, decisionPath+"?resourceVersion="+got.ResourceVersion, nil)
	expectStatus(t, rec, http.StatusOK)
	if got = decode[HostDisks](t, rec); got.Decision != nil || got.Condition.Reason != v1alpha1.DisksFreeUndecided {
		t.Errorf("taken back: %+v", got)
	}
}

// TestPlanKeepShapes: what the UI needs of a plan where the server is not
// the plain one: a /var of its own, a volume that is locked, two old
// systems, no old system, a look that does not say what the old system
// mounts, and data in a file, which is no disk's.
func TestPlanKeepShapes(t *testing.T) {
	keep := func(k map[string]any) map[string]any { return map[string]any{"way": "keep", "keep": k} }
	thing := func(s *disks.Survey, name string) *disks.Thing {
		for i := range s.Things {
			if s.Things[i].Name == name {
				return &s.Things[i]
			}
		}
		t.Fatalf("no %s", name)
		return nil
	}
	remount := func(s *disks.Survey, name, at string) {
		th := thing(s, name)
		th.At = []string{at}
		for i := range s.Systems[0].Mounts {
			if m := &s.Systems[0].Mounts[i]; m.Thing == th.Key {
				m.At = at
			}
		}
	}

	t.Run("a /var of its own", func(t *testing.T) {
		h, kept := lvmHost(t, func(s *disks.Survey) { remount(s, "system/home", "/var") })
		p := newEnv(t, robotAccount(), h, kept).plan(keepAll)
		v := itemNamed(t, p.Stays, "system/home")
		if len(v.Mounts) != 1 || v.Mounts[0] != (DiskMount{At: "/var.old", Was: "/var"}) || !v.CanErase {
			t.Errorf("/var %+v", v)
		}
	})
	t.Run("two old systems", func(t *testing.T) {
		h, kept := lvmHost(t, func(s *disks.Survey) {
			second := thing(s, "data/backup")
			second.Role = disks.RoleSystem
			s.Systems = append(s.Systems, disks.System{Name: "Debian 11", ID: "debian", Version: "11", Root: second.Key,
				Mounts: []disks.SystemMount{{At: "/srv", Type: "xfs", Thing: thing(s, "data/pg").Key}}})
		})
		e := newEnv(t, robotAccount(), h, kept)
		p := e.plan(keepAll)
		if len(p.Problems) != 1 || p.Problems[0].Field != "keep.root" || p.Problems[0].Text != "two old systems: pick the one to replace" || p.Hash != "" {
			t.Fatalf("problems %+v", p.Problems)
		}
		answer := decode[HostDisks](t, e.admin(http.MethodGet, disksPath, nil))
		for i, name := range []string{"system/root", "data/backup"} {
			y := answer.Survey.Systems[i]
			q := e.plan(keep(map[string]any{"root": y.Root}))
			if len(q.Problems) != 0 || itemNamed(t, q.Gone, name).At != "/" || !slices.ContainsFunc(q.Warnings, func(n SurveyNote) bool { return n.Code == disks.WarnOldSystem }) {
				t.Errorf("replacing %s: %+v", y.Name, q)
			}
		}
	})
	t.Run("a look that does not say what the old system mounts", func(t *testing.T) {
		h, kept := lvmHost(t, func(s *disks.Survey) { s.Systems[0].Mounts = nil })
		e := newEnv(t, robotAccount(), h, kept)
		p := e.plan(keepAll)
		if len(p.Problems) != 1 || p.Problems[0].Field != "way" || !strings.Contains(p.Problems[0].Text, "look at the server again") || p.Hash != "" || len(p.Gone)+len(p.Stays) != 0 {
			t.Errorf("plan %+v", p)
		}
		// nor is it saved with the hash that ump has for it
		survey, _ := hostdisks.Decode(kept.Status.Survey)
		d, _ := survey.Decide(disks.Wish{Way: disks.WayKeep})
		if d == nil {
			t.Fatal("ump makes no decision from it either")
		}
		p.Hash = d.Hash()
		expectError(t, e.admin(http.MethodPut, decisionPath, saveBody(keepAll, p, nil)), http.StatusUnprocessableEntity, CodeInvalid, "way: this look does not say where the old system mounts its volumes")
		if e.stored().Spec.Decision != nil {
			t.Error("the refused decision is stored")
		}
	})
	t.Run("no old system", func(t *testing.T) {
		h, kept := decisionHost(t, inspecttest.DisksEmpty)
		p := newEnv(t, robotAccount(), h, kept).plan(keepAll)
		if len(p.Problems) != 1 || p.Problems[0].Field != "way" || p.Problems[0].Text != "no old system was found" {
			t.Errorf("problems %+v", p.Problems)
		}
	})
	t.Run("in a file", func(t *testing.T) {
		h, kept := lvmHost(t, func(s *disks.Survey) {
			s.Things = append(s.Things, disks.Thing{Key: "t99", On: []string{}, Kind: disks.KindVolume, Name: "vault/mail", Holds: "ext4", Role: disks.RoleData, Size: 40 << 30, Used: -1,
				Contents: []disks.Identity{{Kind: disks.IDFS, Value: "ffffffff-0000-4000-8000-000000000001"}}})
		})
		p := newEnv(t, robotAccount(), h, kept).plan(keepAll)
		b := itemNamed(t, p.Gone, "vault/mail")
		if b.Disks == nil || len(b.Disks) != 0 || !strings.Contains(b.Text, "where it lies is not known") || b.Key != "t99" || !p.Loses {
			t.Errorf("data nobody can place: %+v", b)
		}
		if !slices.ContainsFunc(p.Warnings, func(n SurveyNote) bool { return n.Code == disks.WarnDisk && n.Key == b.Key }) {
			t.Errorf("warnings %+v", p.Warnings)
		}
	})
}

// TestPlanKeepProfile: with a profile the plan of the way keep says when
// that one's system cannot be installed so, and no other plan and no hash
// depends on it; a storage that does not answer says nothing.
func TestPlanKeepProfile(t *testing.T) {
	nixos := func(p *v1alpha1.MeshiOSProfile) {
		p.Spec.YAML = "os: nixos-25.11\ntimezone: UTC\ndisks: lvm-linear\nusers: [ump]\n"
	}
	h, kept := lvmHost(t, nil)
	objs := []client.Object{robotAccount(), h, kept, ownProfile(ns, "web"), ownProfile(ns, "lab", nixos)}
	e := newEnvWith(t, envConfig{opts: withStorage(t, osprofiletest.New())}, objs...)
	hash := e.plan(keepAll).Hash
	for _, tt := range []struct{ profile, source, problem string }{
		{"ubuntu-24.04", "", ""},
		{"ubuntu-24.04", "published", ""},
		{"web", "own", ""},
		{"lab", "own", noKeepNixOS},
		{"archlinux", "published", "Arch Linux cannot be put into existing partitions yet: choose disk by disk"},
		{"freebsd-15.1", "", "FreeBSD cannot be put into existing partitions yet: choose disk by disk"},
		{"talos-1.15", "", "Talos cannot be put into existing partitions yet: choose disk by disk"},
	} {
		wish := map[string]any{"way": "keep", "profile": tt.profile, "profileSource": tt.source}
		p := e.plan(wish)
		if tt.problem == "" && (len(p.Problems) != 0 || p.Hash != hash) || tt.problem != "" && (len(p.Problems) != 1 || p.Problems[0].Field != "way" || p.Problems[0].Text != tt.problem) {
			t.Errorf("%s: %+v, hash %s", tt.profile, p.Problems, p.Hash)
		}
		wish["way"] = "erase"
		if p := e.plan(wish); len(p.Problems) != 0 {
			t.Errorf("erase with %s: %+v", tt.profile, p.Problems)
		}
	}
	for _, tt := range []struct{ profile, source, part string }{
		{"plan9", "", "profile: ump's storage publishes no profile plan9"},
		{"gone", "own", "profile: namespace default has no MeshiOSProfile gone"},
		{"web", "mine", "profileSource: must be published or own"},
	} {
		expectError(t, e.admin(http.MethodPost, planPath, map[string]any{"way": "keep", "profile": tt.profile, "profileSource": tt.source}),
			http.StatusUnprocessableEntity, CodeInvalid, tt.part)
	}

	st := osprofiletest.New()
	st.Fail(http.StatusInternalServerError)
	srv := httptest.NewServer(st)
	t.Cleanup(srv.Close)
	e = newEnvWith(t, envConfig{opts: func(o *Options) { o.Profiles = osprofile.New(osprofile.Options{URL: srv.URL}) }}, objs...)
	if p := e.plan(map[string]any{"way": "keep", "profile": "archlinux"}); len(p.Problems) != 0 {
		t.Errorf("while the storage does not answer: %+v", p.Problems)
	}
}

// decidedKeep has the host's MeshiHostDisks hold anna's decision to keep
// the data.
func decidedKeep(t *testing.T, kept *v1alpha1.MeshiHostDisks) *v1alpha1.DiskDecision {
	t.Helper()
	survey, ok := hostdisks.Decode(kept.Status.Survey)
	if !ok {
		t.Fatal("no survey")
	}
	dec, plan := hostdisks.Make(survey, disks.Wish{Way: disks.WayKeep}, disks.Machine{})
	if dec == nil {
		t.Fatalf("no decision: %+v", plan.Problems)
	}
	return decidedBy(t, kept, "user:anna", t0.Add(-2*time.Minute), func(d *v1alpha1.DiskDecision) {
		text, err := hostdisks.Text(dec)
		if err != nil {
			t.Fatal(err)
		}
		d.Text, d.Hash = text, dec.Hash()
	})
}

// TestInstallKeepProfiles: an install with a decision that keeps the data
// takes Ubuntu, and refuses with ump's words what cannot be put into
// existing partitions, before anything is written; the profiles say so
// themselves.
func TestInstallKeepProfiles(t *testing.T) {
	nixos := func(p *v1alpha1.MeshiOSProfile) {
		p.Spec.YAML = "os: nixos-25.11\ntimezone: UTC\ndisks: lvm-linear\nusers: [ump]\n"
	}
	h, kept := lvmHost(t, nil)
	hash := decidedKeep(t, kept).Hash
	e := newEnvWith(t, envConfig{opts: withStorage(t, osprofiletest.New())}, robotAccount(withKey), h, kept, ownProfile(ns, "web"), ownProfile(ns, "lab", nixos))
	for _, tt := range []struct{ profile, source, part string }{
		{"archlinux", "published", "params.profile: Arch Linux cannot be put into existing partitions yet: choose disk by disk"},
		{"lab", "own", "params.profile: " + noKeepNixOS},
	} {
		expectError(t, e.admin(http.MethodPost, actionsPath, installBody(hash, map[string]string{"profile": tt.profile, "profileSource": tt.source})),
			http.StatusUnprocessableEntity, CodeInvalid, tt.part)
	}
	if v, ok := e.getHost(ns, hostName).Annotations[v1alpha1.AnnotationOperation]; ok {
		t.Errorf("a refused install left the request %s", v)
	}
	expectStatus(t, e.admin(http.MethodPost, actionsPath, installBody(hash, nil)), http.StatusAccepted)

	for name, want := range map[string]string{"web": "", "lab": noKeepNixOS} {
		if p := decode[OSProfile](t, e.admin(http.MethodGet, "/api/v1/osprofiles/default/"+name, nil)); p.KeepReason != want {
			t.Errorf("%s: %q", name, p.KeepReason)
		}
	}
	for _, p := range decode[OSProfileCatalogue](t, e.admin(http.MethodGet, "/api/v1/osprofile-catalogue", nil)).Profiles {
		if want := map[string]string{"archlinux": "Arch Linux", "freebsd-15.1": "FreeBSD", "talos-1.15": "Talos"}[p.Name]; !strings.HasPrefix(p.KeepReason, want) || (want == "") != (p.KeepReason == "") {
			t.Errorf("%s: %q", p.Name, p.KeepReason)
		}
	}
}

// TestInstallKeepWaiting: an install that keeps the data starts in the rescue
// system that the server waits in where its old system is known to have shut down
// before. Else it is refused before anything is written, with what to do then, as
// on a server that is there and not ready. One that left the rescue system is as
// any other, and one of which nobody knows which system it runs is asked by the
// install.
func TestInstallKeepWaiting(t *testing.T) {
	const (
		cannot = " in the rescue system, and an install that keeps its data cannot start there: "
		reset  = "its old system was not shut down cleanly, as it was reset, or its power cut, while it ran: " + v1alpha1.ThenInstall
		nobody = "nobody knows whether its old system was shut down cleanly: " + v1alpha1.ThenInstall
	)
	for _, tt := range []struct {
		state   v1alpha1.WaitingState
		runs    v1alpha1.WaitingRuns
		clean   *bool
		problem string
	}{
		{v1alpha1.WaitingReady, "", new(true), ""},
		{v1alpha1.WaitingNoAnswer, "", new(true), ""},
		{v1alpha1.WaitingReady, "", new(false), "worker-2345678 waits" + cannot + reset},
		{v1alpha1.WaitingReady, "", nil, "worker-2345678 waits" + cannot + nobody},
		{v1alpha1.WaitingNoAnswer, "", nil, "worker-2345678 waits" + cannot + nobody},
		{v1alpha1.WaitingNotThere, v1alpha1.WaitingRunsRescue, nil, "worker-2345678 is still" + cannot + nobody},
		{v1alpha1.WaitingNotThere, v1alpha1.WaitingRunsRescue, new(true), "worker-2345678 is still" + cannot +
			"the rescue system that it is in is not ready for an install: have it wait there again, then install; or " + v1alpha1.ThenInstall},
		{v1alpha1.WaitingNotThere, v1alpha1.WaitingRunsUnknown, nil, ""},
		{v1alpha1.WaitingNotThere, v1alpha1.WaitingRunsLeaving, nil, ""},
		{v1alpha1.WaitingNotThere, "", nil, ""},
	} {
		h, kept := lvmHost(t, nil, waitsInRescue(tt.state, "x", "user:anna"))
		h.Status.Waiting.Runs, h.Status.Waiting.Clean = tt.runs, tt.clean
		hash := decidedKeep(t, kept).Hash
		e := newEnvWith(t, envConfig{opts: withStorage(t, osprofiletest.New())}, robotAccount(withKey), h, kept)
		rec := e.admin(http.MethodPost, actionsPath, installBody(hash, nil))
		if tt.problem == "" {
			expectStatus(t, rec, http.StatusAccepted)
			continue
		}
		expectError(t, rec, http.StatusConflict, CodeConflict, tt.problem)
		if v, ok := e.getHost(ns, hostName).Annotations[v1alpha1.AnnotationOperation]; ok {
			t.Errorf("a refused install left the request %s", v)
		}
	}
}

// TestInstallKeepWaitingWritten: an install that failed while it wrote leaves what
// it saved of the old system in ump's rescue system: from the ISP's, where the
// server waits since, no other one can go on, and starting the server from its
// disks is what nobody should do.
func TestInstallKeepWaitingWritten(t *testing.T) {
	h, kept, decision := keepInstalled(t, v1alpha1.InstallFailed, true)
	waitsInRescue(v1alpha1.WaitingReady, "", "user:anna")(h)
	h.Status.Waiting.Clean = new(true)
	e := newEnvWith(t, envConfig{opts: withStorage(t, osprofiletest.New())}, robotAccount(withKey), h, kept)
	expectError(t, e.admin(http.MethodPost, actionsPath, installBody(decision.Hash, nil)), http.StatusConflict, CodeConflict,
		"worker-2345678 waits in the rescue system, and an install that keeps its data cannot start there: an earlier install may have left its disks half-written, "+
			"and what the installer saved of its old system is not in the rescue system that it is in: switch it off, then install again")
}

// TestReleaseFreeKeepsData: while a decision keeps a server's data, no
// release gives the server to others; one that asks does.
func TestReleaseFreeKeepsData(t *testing.T) {
	h, kept := lvmHost(t, nil, heldBy(v1alpha1.HoldInUse, "user:bob", ""))
	decidedKeep(t, kept)
	e := newEnv(t, robotAccount(), h, kept)
	release := func(how string) *httptest.ResponseRecorder {
		return e.admin(http.MethodPost, actionsPath, map[string]any{"action": "release", "params": map[string]string{"disks": how}, "confirm": hostName})
	}
	expectError(t, release("free"), http.StatusUnprocessableEntity, CodeInvalid,
		"params.disks: a server whose data is kept is not for others: take the decision about the disks of worker-2345678 back first, or release it with disks=ask")
	expectStatus(t, release("ask"), http.StatusAccepted)
}

// TestKeepAnswers: what an install that keeps the data recorded is in the
// answers: how much it kept and where the old system's files are, and the
// installer's plan for who may install; never how far the installer came.
func TestKeepAnswers(t *testing.T) {
	const plan = `{"version":1,"root":{"device":"/dev/system/root"},"lost":["/srv/secret-shop"]}`
	const run = "how-far-the-installer-came"
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
	ts.add("s-carol", "carol", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{ns}})
	at := metav1.NewTime(t0.Add(-time.Hour))
	h, kept := lvmHost(t, nil, func(h *v1alpha1.MeshiHost) {
		h.Status.Installs = []v1alpha1.HostInstall{{OperationID: "fedcba9876543210", Profile: "ubuntu-24.04", ProfileSource: "published", Way: "keep", Kept: 3,
			KeptRoot: "/old-root-20261217-113000", Decision: strings.Repeat("ab", 32), By: "user:bob", StartedAt: &at, State: v1alpha1.InstallSucceeded}}
	})
	decidedKeep(t, kept)
	kept.Status.LastCheck = &v1alpha1.DiskCheck{OperationID: "fedcba9876543210", At: at, Result: v1alpha1.DiskCheckSame, Survey: kept.Status.Survey.Hash, Plan: plan}
	kept.Status.Written = &v1alpha1.DisksWritten{OperationID: "fedcba9876543210", At: at, Run: run,
		Disks: []v1alpha1.WrittenDisk{{Key: "d1", Use: "system"}}, Places: []v1alpha1.DiskIdentity{{Kind: "fs", Value: "x"}}}
	e := newEnvWith(t, envConfig{opts: withSessions(ts)}, robotAccount(), h, kept)

	detail := decode[HostDetail](t, e.as("s-alice", http.MethodGet, "/api/v1/hosts/default/robot-main-2345678", nil))
	if in := detail.Installs; len(in) != 1 || in[0].Way != "keep" || in[0].Kept != 3 || in[0].KeptRoot != "/old-root-20261217-113000" {
		t.Errorf("installs %+v", detail.Installs)
	}
	for session, want := range map[string]string{"s-alice": plan, "s-carol": ""} {
		rec := e.as(session, http.MethodGet, disksPath, nil)
		expectStatus(t, rec, http.StatusOK)
		if got := decode[HostDisks](t, rec); got.LastCheck == nil || got.LastCheck.Plan != want {
			t.Errorf("%s: %+v", session, got.LastCheck)
		}
		if body := rec.Body.String(); strings.Contains(body, run) || session == "s-carol" && strings.Contains(body, "secret-shop") {
			t.Errorf("%s sees too much: %s", session, body)
		}
	}
}

// keepInstalled is a server whose data an install kept that began a minute
// after the look that meshi has of it: with written it failed once it wrote,
// else it went through. The decision about the disks is that install's.
func keepInstalled(t *testing.T, state v1alpha1.InstallState, written bool) (*v1alpha1.MeshiHost, *v1alpha1.MeshiHostDisks, *v1alpha1.DiskDecision) {
	t.Helper()
	const id = "fedcba9876543210"
	h, kept := lvmHost(t, nil, heldBy(v1alpha1.HoldInstall, "user:bob", ""))
	decision := decidedKeep(t, kept)
	decision.UsedBy = id
	at := metav1.NewTime(kept.Status.Survey.At.Add(time.Minute))
	h.Spec.Hold.OperationID = id
	h.Status.Installs = []v1alpha1.HostInstall{{OperationID: id, Profile: "ubuntu-24.04", ProfileSource: "published", Hostname: "web-01", Way: "keep", Kept: 3,
		Decision: decision.Hash, By: "user:bob", StartedAt: &at, State: state}}
	if written {
		kept.Status.Written = &v1alpha1.DisksWritten{OperationID: id, At: at, Disks: []v1alpha1.WrittenDisk{{Key: "d1", Use: "system"}}, Places: []v1alpha1.DiskIdentity{{Kind: "fs", Value: "x"}}}
	}
	return h, kept, decision
}

// TestKeepAgain: a decision that keeps the data, after an install that went
// by it. Where that one failed while it wrote, the decision is good for the
// next one, also when it is saved again and when a look found something gone;
// another one that keeps the data cannot be made from the look before that
// install. Where it went through, the decision is good for nothing any more.
func TestKeepAgain(t *testing.T) {
	storage := envConfig{opts: withStorage(t, osprofiletest.New())}
	aside := map[string]any{"way": "keep", "keep": map[string]any{"keepRoot": true}}
	save := func(e *testEnv, wish map[string]any) *httptest.ResponseRecorder {
		return e.admin(http.MethodPut, decisionPath, saveBody(wish, e.plan(wish), nil))
	}

	t.Run("failed while it wrote", func(t *testing.T) {
		h, kept, decision := keepInstalled(t, v1alpha1.InstallFailed, true)
		kept.Status.LastCheck = &v1alpha1.DiskCheck{OperationID: "look-2", At: metav1.NewTime(t0.Add(-time.Minute)), Result: v1alpha1.DiskCheckDifferent,
			Decision: decision.Hash, Survey: "another", Differences: []string{"data/backup was to stay, and it is not there"}}
		e := newEnvWith(t, storage, robotAccount(withKey), h, kept)
		if got := decode[HostDisks](t, e.admin(http.MethodGet, disksPath, nil)); got.Condition.Reason != v1alpha1.DisksFreeKeepsData {
			t.Errorf("condition %+v", got.Condition)
		}
		expectError(t, save(e, aside), http.StatusConflict, CodeConflict,
			"an install wrote to the disks of worker-2345678 after this look: install again as it was decided then, or look at the server first")
		rec := save(e, keepAll)
		expectStatus(t, rec, http.StatusOK)
		if got := decode[HostDisks](t, rec); got.Decision == nil || got.Decision.Hash != decision.Hash || got.Condition.Reason != v1alpha1.DisksFreeKeepsData {
			t.Errorf("saved again: %+v, %+v", got.Decision, got.Condition)
		}
		expectStatus(t, e.admin(http.MethodPost, actionsPath, installBody(decision.Hash, nil)), http.StatusAccepted)
	})
	t.Run("went through", func(t *testing.T) {
		h, kept, decision := keepInstalled(t, v1alpha1.InstallSucceeded, false)
		e := newEnvWith(t, storage, robotAccount(withKey), h, kept)
		if got := decode[HostDisks](t, e.admin(http.MethodGet, disksPath, nil)); got.Condition.Reason != v1alpha1.DisksFreeChanged {
			t.Errorf("condition %+v", got.Condition)
		}
		expectError(t, e.admin(http.MethodPost, actionsPath, installBody(decision.Hash, nil)), http.StatusConflict, CodeConflict,
			"worker-2345678 was installed with this decision already: look at it and decide again")
		for _, wish := range []map[string]any{keepAll, aside} {
			expectError(t, save(e, wish), http.StatusConflict, CodeConflict, "an install wrote to the disks of worker-2345678 after this look: look at the server first")
		}
		// an installation that erases everything does not need the old system
		expectStatus(t, save(e, eraseAll), http.StatusOK)
	})
}
