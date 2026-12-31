// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
	"github.com/ofzhur/meshi/internal/testenv"
)

const (
	planPath     = disksPath + "/plan"
	decisionPath = disksPath + "/decision"
	// hostName is the host of disksPath
	hostName = "robot-main-2345678"
)

// eraseAll is the wish to erase everything.
var eraseAll = map[string]any{"way": "erase"}

// decisionHost is a host that was looked at 12 minutes before t0, with what
// the look found.
func decisionHost(t *testing.T, recording string, mods ...func(*v1alpha1.MeshiHost)) (*v1alpha1.MeshiHost, *v1alpha1.MeshiHostDisks) {
	t.Helper()
	h, kept := lookedAt(t, robotHost("2345678", mods...), surveyOf(t, recording), t0.Add(-12*time.Minute))
	return h, kept
}

// plan asks for the plan of a wish as the admin.
func (e *testEnv) plan(wish map[string]any) DiskPlan {
	e.t.Helper()
	rec := e.admin(http.MethodPost, planPath, wish)
	expectStatus(e.t, rec, http.StatusOK)
	return decode[DiskPlan](e.t, rec)
}

// saveBody is the body of a decision of wish as the plan p showed it.
func saveBody(wish map[string]any, p DiskPlan, more map[string]any) map[string]any {
	out := map[string]any{"hash": p.Hash, "resourceVersion": p.ResourceVersion}
	for k, v := range wish {
		out[k] = v
	}
	for k, v := range more {
		out[k] = v
	}
	return out
}

// stored is the host's MeshiHostDisks as the store has it.
func (e *testEnv) stored() *v1alpha1.MeshiHostDisks {
	e.t.Helper()
	var d v1alpha1.MeshiHostDisks
	if err := e.client.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: hostName}, &d); err != nil {
		e.t.Fatal(err)
	}
	return &d
}

// TestDecideErase: the plan of erasing everything says what is gone, and
// saving it stores the decision that ump makes of the stored survey, with
// who, when and until when; the audit log says what is lost, never a
// folder's name.
func TestDecideErase(t *testing.T) {
	h, kept := decisionHost(t, inspecttest.DisksData)
	e := newEnv(t, robotAccount(), h, kept)
	p := e.plan(eraseAll)
	if p.Hash == "" || len(p.Problems) != 0 || !p.Loses || p.NeedsName || p.Expires == nil || !p.Expires.Equal(t0.Add(30*24*time.Hour)) ||
		p.ResourceVersion == "" || len(p.Gone) == 0 || p.Lost.Count == 0 {
		t.Fatalf("plan %+v", p)
	}
	if len(e.audit.Named(audit.APIWrite)) != 0 {
		t.Errorf("the plan is a write: %+v", e.audit.Events())
	}
	if free := decode[DiskPlan](t, e.admin(http.MethodPost, planPath, map[string]any{"way": "erase", "free": true})); !free.NeedsName || free.Hash != p.Hash {
		t.Errorf("with free: %+v", free)
	}
	rec := e.admin(http.MethodPut, decisionPath, saveBody(eraseAll, p, map[string]any{"note": "  the old shop moved  "}))
	expectStatus(t, rec, http.StatusOK)
	got := decode[HostDisks](t, rec)
	d := got.Decision
	if d == nil || d.Way != "erase" || d.Allow != "listed" || d.Hash != p.Hash || d.By != "token:admin" || d.Source != "Person" || d.Free ||
		d.Note != "the old shop moved" || d.Expires == nil || !d.Expires.Equal(t0.Add(30*24*time.Hour)) || d.Words == "" || d.Problem != "" ||
		len(d.Gone) != len(p.Gone) || len(d.Disks) == 0 {
		t.Fatalf("decision %+v", d)
	}
	if c := got.Condition; c == nil || c.Status != "False" || c.Reason != "Decided" || c.Message != "decided by token:admin: ready to install" {
		t.Errorf("condition %+v", got.Condition)
	}
	if !got.NothingToLose {
		t.Error("everything may go, and the answer does not say so")
	}
	s := e.stored().Spec.Decision
	if s == nil || s.Hash != p.Hash || s.Survey != kept.Status.Survey.Hash || s.Source != v1alpha1.DecisionByPerson || !s.At.Time.Equal(t0) {
		t.Fatalf("stored %+v", s)
	}
	if dec, err := hostdisks.ReadDecision(s); err != nil || dec.Way != disks.WayErase {
		t.Errorf("the stored decision: %v", err)
	}
	events := e.audit.Named(audit.DisksDecided)
	if len(events) != 1 {
		t.Fatalf("audit %+v", e.audit.Events())
	}
	ev := events[0]
	if ev.Actor.Name != "token:admin" || ev.Target == nil || ev.Target.Name != hostName || ev.Details["way"] != "erase" || ev.Details["source"] != "Person" ||
		ev.Details["free"] != "false" || ev.Details["hash"] != p.Hash || ev.Details["lost"] == "" || !strings.Contains(ev.Details["lostNames"], "data/pg") {
		t.Errorf("audit event %+v", ev)
	}
	raw, _ := json.Marshal(e.audit.Events())
	for _, folder := range []string{"/srv", "/home", "/var/lib/postgresql"} {
		if strings.Contains(string(raw), folder) {
			t.Errorf("the audit log names %s: %s", folder, raw)
		}
	}
	if w := e.audit.Named(audit.APIWrite); len(w) != 1 || w[0].Details["way"] != "erase" || w[0].Details["free"] != "false" {
		t.Errorf("api.write %+v", w)
	}

	// a plan of another wish has another hash, which the API refuses
	other := e.plan(map[string]any{"way": "disks", "disks": []map[string]string{
		{"key": p.Disks[0].Key, "use": "system"}, {"key": p.Disks[1].Key, "use": "system"}, {"key": p.Disks[2].Key, "use": "leave"},
	}})
	if len(other.Problems) != 0 || other.Hash == p.Hash {
		t.Fatalf("plan of disk by disk: %+v", other)
	}
	body := saveBody(eraseAll, decode[DiskPlan](t, e.admin(http.MethodPost, planPath, eraseAll)), map[string]any{"hash": other.Hash})
	expectError(t, e.admin(http.MethodPut, decisionPath, body), http.StatusUnprocessableEntity, CodeInvalid, "hash: this is not the decision that the plan showed")

	// taking it back, on the copy seen
	gone := got.ResourceVersion
	expectError(t, e.admin(http.MethodDelete, decisionPath, nil), http.StatusUnprocessableEntity, CodeInvalid, "resourceVersion")
	expectError(t, e.admin(http.MethodDelete, decisionPath+"?resourceVersion=1", nil), http.StatusConflict, CodeConflict,
		"token:admin decided about worker-2345678 just now: erase everything")
	rec = e.admin(http.MethodDelete, decisionPath+"?resourceVersion="+url.QueryEscape(gone), nil)
	expectStatus(t, rec, http.StatusOK)
	if got := decode[HostDisks](t, rec); got.Decision != nil || got.Condition.Reason != "Undecided" || got.NothingToLose {
		t.Errorf("after taking it back: %+v", got)
	}
	if e.stored().Spec.Decision != nil {
		t.Error("the decision is still stored")
	}
	if ev := e.audit.Named(audit.DisksDecisionRemoved); len(ev) != 1 || ev[0].Details["hash"] != p.Hash {
		t.Errorf("audit %+v", ev)
	}
	expectError(t, e.admin(http.MethodDelete, decisionPath+"?resourceVersion="+url.QueryEscape(e.stored().ResourceVersion), nil), http.StatusNotFound, CodeNotFound,
		"nobody decided what happens to the disks of worker-2345678")
}

// TestDecisionRefusals: what a decision is refused for, and with what.
func TestDecisionRefusals(t *testing.T) {
	claimed := func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "default", Name: "md-0-abc"}
	}
	for _, tt := range []struct {
		name   string
		mod    func(*v1alpha1.MeshiHost)
		body   func(p DiskPlan) map[string]any
		status int
		parts  []string
	}{
		{"a list of what is lost", nil, func(p DiskPlan) map[string]any {
			return saveBody(eraseAll, p, map[string]any{"gone": []string{"data/pg"}})
		}, http.StatusBadRequest, []string{`unknown field "gone"`}},
		{"a decision of the cluster's", claimed, func(p DiskPlan) map[string]any { return saveBody(eraseAll, p, nil) }, http.StatusConflict,
			[]string{"worker-2345678 is claimed by meshimachine default/md-0-abc: what is on it is the cluster's"}},
		{"left alone", heldBy(v1alpha1.HoldInUse, "user:bob", ""), func(p DiskPlan) map[string]any { return saveBody(eraseAll, p, nil) },
			http.StatusConflict, []string{"bob left worker-2345678 alone on " + v1alpha1.DayText(t0, t0) + ": it is in use. Release it first"}},
		{"an operation under way", requested("refresh", "meshi"), func(p DiskPlan) map[string]any { return saveBody(eraseAll, p, nil) },
			http.StatusConflict, []string{"an operation is under way on worker-2345678: cancel it first"}},
		{"archived", archived("spare"), func(p DiskPlan) map[string]any { return saveBody(eraseAll, p, nil) }, http.StatusConflict,
			[]string{"worker-2345678 is archived"}},
		{"free without the name", nil, func(p DiskPlan) map[string]any { return saveBody(eraseAll, p, map[string]any{"free": true}) },
			http.StatusUnprocessableEntity, []string{"confirm: type the host's name to confirm (robot-main-2345678)"}},
		{"another name", nil, func(p DiskPlan) map[string]any {
			return saveBody(eraseAll, p, map[string]any{"free": true, "confirm": "worker-2345678"})
		}, http.StatusUnprocessableEntity, []string{"confirm:"}},
		{"a wish without a look on a host that was looked at", nil, func(p DiskPlan) map[string]any {
			return saveBody(map[string]any{"way": "erase", "allow": "anything"}, p, map[string]any{"confirm": hostName})
		}, http.StatusUnprocessableEntity, []string{"allow: the server was looked at"}},
		{"a problem of the plan", nil, func(p DiskPlan) map[string]any {
			return saveBody(map[string]any{"way": "disks", "disks": []map[string]string{{"key": "nothing", "use": "system"}}}, p, nil)
		}, http.StatusUnprocessableEntity, []string{"disks"}},
		{"a note with a control character", nil, func(p DiskPlan) map[string]any {
			return saveBody(eraseAll, p, map[string]any{"note": "a\x1b[31mb"})
		}, http.StatusUnprocessableEntity, []string{"note: holds a control character"}},
		{"a note too long", nil, func(p DiskPlan) map[string]any {
			return saveBody(eraseAll, p, map[string]any{"note": strings.Repeat("x", 257)})
		}, http.StatusUnprocessableEntity, []string{"note: is longer than 256 bytes"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var mods []func(*v1alpha1.MeshiHost)
			if tt.mod != nil {
				mods = append(mods, tt.mod)
			}
			h, kept := decisionHost(t, inspecttest.DisksData, mods...)
			e := newEnv(t, robotAccount(), h, kept)
			p := e.plan(eraseAll)
			code := map[int]string{http.StatusBadRequest: CodeBadRequest, http.StatusConflict: CodeConflict, http.StatusUnprocessableEntity: CodeInvalid}[tt.status]
			expectError(t, e.admin(http.MethodPut, decisionPath, tt.body(p)), tt.status, code, tt.parts...)
			if e.stored().Spec.Decision != nil {
				t.Error("a decision was stored")
			}
		})
	}

	t.Run("a body larger than 32 KiB", func(t *testing.T) {
		h, kept := decisionHost(t, inspecttest.DisksData)
		e := newEnv(t, robotAccount(), h, kept)
		big := map[string]any{"way": "erase", "volumes": []string{strings.Repeat("v", 33<<10)}}
		expectError(t, e.admin(http.MethodPost, planPath, big), http.StatusBadRequest, CodeBadRequest, "larger than 32768 bytes")
		expectError(t, e.admin(http.MethodPut, decisionPath, big), http.StatusBadRequest, CodeBadRequest, "larger than 32768 bytes")
	})
}

// TestDecisionTwoPeople: what a person who saw an older copy is told: of
// a decision somebody else saved meanwhile, of a look since the plan, of a
// decision taken back meanwhile.
func TestDecisionTwoPeople(t *testing.T) {
	h, kept := decisionHost(t, inspecttest.DisksData)
	e := newEnv(t, robotAccount(), h, kept)
	anna, bob := e.plan(eraseAll), e.plan(eraseAll)
	expectStatus(t, e.admin(http.MethodPut, decisionPath, saveBody(eraseAll, anna, nil)), http.StatusOK)
	e.clock.Add(2 * time.Minute)
	expectError(t, e.admin(http.MethodPut, decisionPath, saveBody(eraseAll, bob, nil)), http.StatusConflict, CodeConflict,
		"token:admin decided about worker-2345678 2 minutes ago: erase everything. Look at it again")

	// a look between the plan and the decision, which found something new
	seen := e.plan(eraseAll)
	look(t, e, inspecttest.DisksOldSystem, []string{`"data/mail" (40 GB) is new`})
	expectError(t, e.admin(http.MethodPut, decisionPath, saveBody(eraseAll, seen, nil)), http.StatusConflict, CodeConflict,
		"worker-2345678 was looked at again since you opened this: \"data/mail\" (40 GB) is new")

	// taken back meanwhile
	now := e.plan(eraseAll)
	expectStatus(t, e.admin(http.MethodPut, decisionPath, saveBody(eraseAll, now, nil)), http.StatusOK)
	rv := e.stored().ResourceVersion
	expectStatus(t, e.admin(http.MethodDelete, decisionPath+"?resourceVersion="+url.QueryEscape(rv), nil), http.StatusOK)
	expectError(t, e.admin(http.MethodPut, decisionPath, map[string]any{"way": "erase", "hash": now.Hash, "resourceVersion": rv}), http.StatusConflict, CodeConflict,
		"changed since you opened this")
}

// look stores a new look at the server, compared with the one before as the
// host controller does it.
func look(t *testing.T, e *testEnv, recording string, differences []string) {
	t.Helper()
	d := e.stored()
	s := surveyOf(t, recording)
	kept, err := hostdisks.Encode(s, e.clock.Now(), "look-again")
	if err != nil {
		t.Fatal(err)
	}
	d.Status.Survey = kept
	d.Status.LastCheck = &v1alpha1.DiskCheck{OperationID: "look-again", At: kept.At, Result: v1alpha1.DiskCheckDifferent, Survey: kept.Hash, Differences: differences}
	if err := e.client.Update(context.Background(), d); err != nil {
		t.Fatal(err)
	}
}

// TestDecideWithoutLook: a host that nobody looked at gets a decision only
// without a look, and one that allows anything only with its name.
func TestDecideWithoutLook(t *testing.T) {
	h := robotHost("2345678")
	h.UID = "uid-default-" + hostName
	e := newEnv(t, robotAccount(), h)
	listed := e.plan(eraseAll)
	if len(listed.Problems) != 1 || listed.Problems[0].Field != "allow" || listed.Hash != "" ||
		listed.Problems[0].Text != "nobody has looked at the disks of worker-2345678: look at it first, or decide without looking" {
		t.Errorf("plan %+v", listed)
	}
	expectError(t, e.admin(http.MethodPut, decisionPath, saveBody(eraseAll, listed, nil)), http.StatusConflict, CodeConflict,
		"nobody has looked at the disks of worker-2345678: look at it first, or decide without looking")

	anything := map[string]any{"way": "erase", "allow": "anything"}
	p := e.plan(anything)
	if p.Hash == "" || !p.NeedsName || !p.Loses || p.Expires == nil || len(p.Gone) != 0 {
		t.Fatalf("plan %+v", p)
	}
	expectError(t, e.admin(http.MethodPut, decisionPath, saveBody(anything, p, nil)), http.StatusUnprocessableEntity, CodeInvalid, "confirm:")

	blank := map[string]any{"way": "erase", "allow": "ifBlank"}
	p = e.plan(blank)
	if p.Hash == "" || p.NeedsName || p.Loses || p.Expires != nil {
		t.Fatalf("plan %+v", p)
	}
	if free := decode[DiskPlan](t, e.admin(http.MethodPost, planPath, map[string]any{"way": "erase", "allow": "ifBlank", "free": true})); !free.NeedsName {
		t.Errorf("free without a look needs no name: %+v", free)
	}
	rec := e.admin(http.MethodPut, decisionPath, saveBody(blank, p, nil))
	expectStatus(t, rec, http.StatusOK)
	got := decode[HostDisks](t, rec)
	if got.Decision == nil || got.Decision.Allow != "ifBlank" || got.Decision.Survey != "" || got.Condition.Reason != "Decided" || got.NothingToLose {
		t.Errorf("answer %+v", got)
	}
	d := e.stored()
	if !metav1.IsControlledBy(d, h) || d.Spec.Decision.Survey != "" || d.Spec.Decision.Expires != nil {
		t.Errorf("stored %+v", d)
	}
}

// TestDecisionPermissions: deciding needs hosts.install in the host's
// namespace, taking a decision back hosts.update, a plan inventory.read;
// the names of all folders are for those who may install.
func TestDecisionPermissions(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
	ts.add("s-carol", "carol", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{ns}})
	ts.add("s-dave", "dave", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{"team-a"}})
	h, kept := decisionHost(t, inspecttest.DisksData)
	// a folder that only a look with folders measures
	s, _ := hostdisks.Decode(kept.Status.Survey)
	s.Things[0].Folders = append(s.Things[0].Folders, disks.Folder{Path: "/opt/secret-project", Size: 1 << 30}, disks.Folder{Path: "/var/lib/postgresql", Size: 1 << 30, Data: true})
	text, _ := json.Marshal(s)
	kept.Status.Survey.Text = string(text)
	e := newEnvWith(t, envConfig{opts: withSessions(ts)}, robotAccount(), h, kept)

	for session, want := range map[string]bool{"s-alice": true, "s-carol": false} {
		rec := e.as(session, http.MethodGet, disksPath, nil)
		expectStatus(t, rec, http.StatusOK)
		if got := strings.Contains(rec.Body.String(), "/opt/secret-project"); got != want {
			t.Errorf("%s sees the folder: %v", session, got)
		}
		if !strings.Contains(rec.Body.String(), "/var/lib/postgresql") {
			t.Errorf("%s does not see the data folder", session)
		}
	}
	expectError(t, e.as("s-dave", http.MethodGet, disksPath, nil), http.StatusNotFound, CodeNotFound)

	rec := e.as("s-carol", http.MethodPost, planPath, eraseAll)
	expectStatus(t, rec, http.StatusOK)
	p := decode[DiskPlan](t, rec)
	expectError(t, e.as("s-carol", http.MethodPut, decisionPath, saveBody(eraseAll, p, nil)), http.StatusForbidden, CodeForbidden)
	expectError(t, e.as("s-dave", http.MethodPut, decisionPath, saveBody(eraseAll, p, nil)), http.StatusNotFound, CodeNotFound)
	expectError(t, e.as("s-dave", http.MethodPost, planPath, eraseAll), http.StatusNotFound, CodeNotFound)
	expectStatus(t, e.as("s-alice", http.MethodPut, decisionPath, saveBody(eraseAll, p, nil)), http.StatusOK)
	rv := url.QueryEscape(e.stored().ResourceVersion)
	expectError(t, e.as("s-carol", http.MethodDelete, decisionPath+"?resourceVersion="+rv, nil), http.StatusForbidden, CodeForbidden)
	if d := e.stored().Spec.Decision; d == nil || d.By != "user:alice" {
		t.Fatalf("decision %+v", d)
	}
	expectStatus(t, e.as("s-alice", http.MethodDelete, decisionPath+"?resourceVersion="+rv, nil), http.StatusOK)

	// inspect with the folders needs hosts.install, as deciding does
	expectError(t, e.as("s-carol", http.MethodPost, disksPath[:len(disksPath)-len("/disks")]+"/actions",
		map[string]any{"action": "inspect", "params": map[string]string{"folders": "true"}}), http.StatusForbidden, CodeForbidden)
}

// TestReleaseFree: release with disks=free needs a look, and the host's
// name where something known is lost.
func TestReleaseFree(t *testing.T) {
	inUse := heldBy(v1alpha1.HoldInUse, "user:bob", "")
	actions := strings.TrimSuffix(disksPath, "/disks") + "/actions"
	free := func(confirm string) map[string]any {
		return map[string]any{"action": "release", "params": map[string]string{"disks": "free"}, "confirm": confirm}
	}
	t.Run("without a look", func(t *testing.T) {
		e := newEnv(t, robotAccount(), robotHost("2345678", inUse))
		expectError(t, e.admin(http.MethodPost, actions, free(hostName)), http.StatusConflict, CodeConflict,
			"nobody has looked at the disks of worker-2345678: look at it first, or release it with disks=ask")
	})
	t.Run("with data", func(t *testing.T) {
		h, kept := decisionHost(t, inspecttest.DisksData, inUse)
		e := newEnv(t, robotAccount(), h, kept)
		expectError(t, e.admin(http.MethodPost, actions, free("")), http.StatusUnprocessableEntity, CodeInvalid, "confirm: type the host's name")
		expectStatus(t, e.admin(http.MethodPost, actions, free(hostName)), http.StatusAccepted)
	})
	t.Run("with an old system", func(t *testing.T) {
		h, kept := decisionHost(t, inspecttest.DisksOldSystem, inUse)
		e := newEnv(t, robotAccount(), h, kept)
		expectStatus(t, e.admin(http.MethodPost, actions, free("")), http.StatusAccepted)
	})
	// the claim is said first: no name typed helps, and no look
	claim := func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "worker-1"}
	}
	const claimed = "worker-2345678 is claimed by meshimachine clusters/worker-1: what is on it is the cluster's"
	t.Run("claimed, with data", func(t *testing.T) {
		h, kept := decisionHost(t, inspecttest.DisksData, claim)
		e := newEnv(t, robotAccount(), h, kept)
		expectError(t, e.admin(http.MethodPost, actions, free("")), http.StatusConflict, CodeConflict, claimed)
		expectError(t, e.admin(http.MethodPost, actions, free(hostName)), http.StatusConflict, CodeConflict, claimed)
	})
	t.Run("claimed, without a look", func(t *testing.T) {
		e := newEnv(t, robotAccount(), robotHost("2345678", claim))
		expectError(t, e.admin(http.MethodPost, actions, free(hostName)), http.StatusConflict, CodeConflict, claimed)
	})
}

// TestDecisionAnswersAsText: what a server or a person said stands in
// every new answer as text, in JSON that no browser takes for a page.
func TestDecisionAnswersAsText(t *testing.T) {
	const label = `<img src=x onerror=alert(1)>`
	recording := strings.NewReplacer("label=pgdata", `label=<img\040src=x\040onerror=alert(1)>`, "host=ax41-01", "host=<b>ax41</b>").Replace(inspecttest.DisksData)
	h, kept := decisionHost(t, recording)
	e := newEnv(t, robotAccount(), h, kept)
	if !strings.Contains(e.stored().Status.Survey.Text, "onerror") {
		t.Fatal("the label is not in the survey")
	}
	p := e.plan(eraseAll)
	answers := map[string]*httptest.ResponseRecorder{"plan": e.admin(http.MethodPost, planPath, eraseAll)}
	answers["PUT"] = e.admin(http.MethodPut, decisionPath, saveBody(eraseAll, p, map[string]any{"note": label}))
	answers["GET"] = e.admin(http.MethodGet, disksPath, nil)
	answers["list"] = e.admin(http.MethodGet, "/api/v1/hosts?disks=has-data", nil)
	answers["conflict"] = e.admin(http.MethodPut, decisionPath, saveBody(eraseAll, p, nil))
	for name, rec := range answers {
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") || rec.Header().Get("X-Content-Type-Options") != "nosniff" || !json.Valid(rec.Body.Bytes()) {
			t.Errorf("%s: Content-Type %q, headers %v, body %s", name, ct, rec.Header(), rec.Body.String())
		}
	}
	if d := decode[HostDisks](t, answers["GET"]).Decision; d == nil || d.Note != label {
		t.Errorf("the note is not kept as text: %+v", d)
	}
	if got := decode[HostDisks](t, answers["GET"]); !strings.Contains(got.Survey.Systems[0].HostName, "<b>ax41</b>") {
		t.Errorf("systems %+v", got.Survey.Systems)
	}
}

// TestHostsWaitingForDecision: the filter disks=decide and the overview's
// count are the hosts whose condition DisksFree waits for a person.
func TestHostsWaitingForDecision(t *testing.T) {
	waits := func(reason string) func(*v1alpha1.MeshiHost) {
		return func(h *v1alpha1.MeshiHost) {
			h.Status.Disks = &v1alpha1.HostDisks{Word: v1alpha1.DisksHasData}
			h.Status.Conditions = append(h.Status.Conditions, metav1.Condition{Type: v1alpha1.ConditionDisksFree, Status: metav1.ConditionFalse, Reason: reason})
		}
	}
	claimed := func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "default", Name: "md-0-abc"}
	}
	e := newEnv(t, robotAccount(),
		robotHost("1", waits(v1alpha1.DisksFreeUndecided)), robotHost("2", waits(v1alpha1.DisksFreeChanged)), robotHost("3", waits(v1alpha1.DisksFreeRunOut)),
		robotHost("4", waits(v1alpha1.DisksFreeDecided)), robotHost("5", waits(v1alpha1.DisksFreeUndecided), claimed),
		robotHost("6", waits(v1alpha1.DisksFreeUndecided), heldBy(v1alpha1.HoldInUse, "user:bob", "")), robotHost("7"))
	list := decode[HostList](t, e.admin(http.MethodGet, "/api/v1/hosts?disks=decide", nil))
	var names []string
	for _, h := range list.Items {
		names = append(names, h.Name)
		if h.Disks == nil || !h.Disks.Waits || h.Disks.Free == nil {
			t.Errorf("%s: %+v", h.Name, h.Disks)
		}
	}
	if strings.Join(names, " ") != "robot-main-1 robot-main-2 robot-main-3" {
		t.Errorf("waiting: %v", names)
	}
	if both := decode[HostList](t, e.admin(http.MethodGet, "/api/v1/hosts?disks=decide,blank", nil)); both.Total != 3 {
		t.Errorf("decide or blank: %d", both.Total)
	}
	if sum := decode[Summary](t, e.admin(http.MethodGet, "/api/v1/summary", nil)); sum.Hosts.WaitDecision != 3 {
		t.Errorf("summary %+v", sum.Hosts)
	}
}

// decisionOnStore is an API server on a real store (the API server of envtest, or
// the database), with a host of a namespace of its own whose disks a look found at
// t0, and with what meshi keeps of that.
func decisionOnStore(t *testing.T, survey *disks.Survey, opts ...func(*Options)) (*testEnv, *v1alpha1.MeshiHost, *v1alpha1.MeshiHostDisks) {
	t.Helper()
	c := crdClient(t)
	ctx := context.Background()
	nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "meshi-test-"}}
	if err := testenv.CreateNamespace(ctx, c, nsObj); err != nil {
		t.Fatal(err)
	}
	namespace := nsObj.Name
	acct := robotAccount(withKey)
	acct.Namespace, acct.UID, acct.CreationTimestamp, acct.Status = namespace, "", metav1.Time{}, v1alpha1.MeshiAccountStatus{}
	if err := c.Create(ctx, acct); err != nil {
		t.Fatal(err)
	}
	h := bareHost(namespace, "robot-main", "2345678")
	h.CreationTimestamp = metav1.Time{}
	if err := c.Create(ctx, h); err != nil {
		t.Fatal(err)
	}
	h.Status = robotHost("2345678").Status
	h.Status.Disks = hostdisks.Summary(survey, t0)
	if err := c.Status().Update(ctx, h); err != nil {
		t.Fatal(err)
	}
	d := &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: h.Name,
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(h, v1alpha1.GroupVersion.WithKind("MeshiHost"))}}}
	if err := c.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	kept, err := hostdisks.Encode(survey, t0, "first-look")
	if err != nil {
		t.Fatal(err)
	}
	d.Status.Survey = kept
	if err := c.Status().Update(ctx, d); err != nil {
		t.Fatal(err)
	}
	tokens := t.TempDir()
	writeFile(t, filepath.Join(tokens, "admin"), adminToken)
	o := Options{Client: c, TokensDir: tokens, DefaultNamespace: namespace, Version: "v0.1.0-test", Recorder: &audit.MemoryRecorder{}}
	for _, set := range opts {
		set(&o)
	}
	srv, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return &testEnv{t: t, srv: srv, client: c, handler: srv.Handler(), dir: tokens}, h, d
}

// TestDecisionOnTheStore: two people decide about one server on a real
// store (the API server of envtest, or the database): the second is told
// of the first, and the stored decision is the first's.
func TestDecisionOnTheStore(t *testing.T) {
	e, h, d := decisionOnStore(t, surveyOf(t, inspecttest.DisksData))
	c, ctx := e.client, context.Background()
	base := "/api/v1/hosts/" + h.Namespace + "/" + h.Name + "/disks"
	plan := func() DiskPlan {
		rec := e.admin(http.MethodPost, base+"/plan", eraseAll)
		expectStatus(t, rec, http.StatusOK)
		return decode[DiskPlan](t, rec)
	}
	anna, bob := plan(), plan()
	if anna.ResourceVersion == "" || anna.Hash == "" {
		t.Fatalf("plan %+v", anna)
	}
	expectStatus(t, e.admin(http.MethodPut, base+"/decision", saveBody(eraseAll, anna, nil)), http.StatusOK)
	expectError(t, e.admin(http.MethodPut, base+"/decision", saveBody(eraseAll, bob, nil)), http.StatusConflict, CodeConflict,
		"token:admin decided about worker-2345678", "erase everything")
	var stored v1alpha1.MeshiHostDisks
	if err := c.Get(ctx, client.ObjectKeyFromObject(d), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Spec.Decision == nil || stored.Spec.Decision.Hash != anna.Hash || stored.Status.Survey == nil {
		t.Errorf("stored %+v", stored.Spec.Decision)
	}
	// the store's own rules: like only with Same
	bad := stored.DeepCopy()
	bad.Spec.Decision.Like = "robot-main-1"
	if err := c.Update(ctx, bad); err == nil || !strings.Contains(err.Error(), "like is only for a decision made the same as for another server") {
		t.Errorf("like with Person: %v", err)
	}
	// a look between the plan and the decision, which found something new
	seen := plan()
	looked := &v1alpha1.MeshiHostDisks{}
	if err := c.Get(ctx, client.ObjectKeyFromObject(d), looked); err != nil {
		t.Fatal(err)
	}
	again, err := hostdisks.Encode(surveyOf(t, inspecttest.DisksOldSystem), t0.Add(time.Minute), "look-again")
	if err != nil {
		t.Fatal(err)
	}
	looked.Status.Survey = again
	looked.Status.LastCheck = &v1alpha1.DiskCheck{
		OperationID: "look-again", At: again.At, Result: v1alpha1.DiskCheckDifferent, Decision: anna.Hash, Survey: again.Hash,
		Differences: []string{"data/mail (40 GB) is new. It would be lost"},
	}
	if err := c.Status().Update(ctx, looked); err != nil {
		t.Fatal(err)
	}
	expectError(t, e.admin(http.MethodPut, base+"/decision", saveBody(eraseAll, seen, nil)), http.StatusConflict, CodeConflict,
		"worker-2345678 was looked at again since you opened this: data/mail (40 GB) is new")

	// taking back against saving, both from the same copy
	seen = plan()
	expectStatus(t, e.admin(http.MethodDelete, base+"/decision?resourceVersion="+seen.ResourceVersion, nil), http.StatusOK)
	expectError(t, e.admin(http.MethodPut, base+"/decision", saveBody(eraseAll, seen, nil)), http.StatusConflict, CodeConflict,
		"what is known of the disks of worker-2345678 changed since you opened this. Look at it again")
	// and the other way round
	seen = plan()
	expectStatus(t, e.admin(http.MethodPut, base+"/decision", saveBody(eraseAll, seen, nil)), http.StatusOK)
	expectError(t, e.admin(http.MethodDelete, base+"/decision?resourceVersion="+seen.ResourceVersion, nil), http.StatusConflict, CodeConflict,
		"token:admin decided about worker-2345678 just now: erase everything. Look at it again")
	if err := c.Get(ctx, client.ObjectKeyFromObject(d), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Spec.Decision == nil || stored.Spec.Decision.Hash != seen.Hash || stored.Spec.Decision.Survey != again.Hash {
		t.Errorf("stored %+v", stored.Spec.Decision)
	}

	// a hold between the plan and the decision
	seen = plan()
	held := &v1alpha1.MeshiHost{}
	if err := c.Get(ctx, client.ObjectKeyFromObject(h), held); err != nil {
		t.Fatal(err)
	}
	held.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, By: "user:bob", At: mtime(t0)}
	if err := c.Update(ctx, held); err != nil {
		t.Fatal(err)
	}
	expectError(t, e.admin(http.MethodPut, base+"/decision", saveBody(eraseAll, seen, nil)), http.StatusConflict, CodeConflict,
		"bob left worker-2345678 alone", "Release it first")

	// and a cluster that claims the host: nobody decides any more, nor takes
	// back what was decided before
	if err := c.Get(ctx, client.ObjectKeyFromObject(h), held); err != nil {
		t.Fatal(err)
	}
	held.Spec.Hold, held.Spec.ConsumerRef = nil, &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "worker-1"}
	if err := c.Update(ctx, held); err != nil {
		t.Fatal(err)
	}
	const claimed = "worker-2345678 is claimed by meshimachine clusters/worker-1: what is on it is the cluster's"
	expectError(t, e.admin(http.MethodPut, base+"/decision", saveBody(eraseAll, seen, nil)), http.StatusConflict, CodeConflict, claimed)
	expectError(t, e.admin(http.MethodDelete, base+"/decision?resourceVersion="+seen.ResourceVersion, nil), http.StatusConflict, CodeConflict, claimed)
	before := stored.Spec.Decision.DeepCopy()
	if err := c.Get(ctx, client.ObjectKeyFromObject(d), &stored); err != nil {
		t.Fatal(err)
	}
	if got := stored.Spec.Decision; got == nil || got.Hash != before.Hash || !got.At.Equal(&before.At) {
		t.Errorf("the decision of a claimed host is %+v, was %+v", got, before)
	}
}

// TestDecisionClaimedMeanwhile: a cluster claims the host after a person's
// decision about its disks was checked, and before it is written, or taken
// back: neither is.
func TestDecisionClaimedMeanwhile(t *testing.T) {
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			armed, claimed := false, false
			funcs := interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, ok := obj.(*v1alpha1.MeshiHostDisks); ok && armed && !claimed {
					claimed = true
					fresh := &v1alpha1.MeshiHost{}
					if err := c.Get(ctx, key, fresh); err != nil {
						return err
					}
					fresh.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "worker-1"}
					if err := c.Update(ctx, fresh); err != nil {
						return err
					}
				}
				return c.Get(ctx, key, obj, opts...)
			}}
			h, kept := decisionHost(t, inspecttest.DisksData)
			e := newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(), h, kept)
			path, body, before := decisionPath, any(saveBody(eraseAll, e.plan(eraseAll), nil)), ""
			if method == http.MethodDelete {
				expectStatus(t, e.admin(http.MethodPut, decisionPath, body), http.StatusOK)
				before = e.stored().Spec.Decision.Hash
				path, body = decisionPath+"?resourceVersion="+url.QueryEscape(e.stored().ResourceVersion), nil
			}
			written := len(e.audit.Named(audit.DisksDecided)) + len(e.audit.Named(audit.DisksDecisionRemoved))
			armed = true
			expectError(t, e.admin(method, path, body), http.StatusConflict, CodeConflict,
				"worker-2345678 is claimed by meshimachine clusters/worker-1: what is on it is the cluster's")
			after := ""
			if d := e.stored().Spec.Decision; d != nil {
				after = d.Hash
			}
			if !claimed || after != before {
				t.Errorf("claimed %v; the decision is %q, was %q", claimed, after, before)
			}
			if n := len(e.audit.Named(audit.DisksDecided)) + len(e.audit.Named(audit.DisksDecisionRemoved)); n != written {
				t.Errorf("%d decisions in the audit log more", n-written)
			}
		})
	}
}

// TestWrittenOverOnTheStore: an install wrote to disks that the last look found
// empty, and nobody looked at them since. The server is as one that nobody looked at,
// but for the reason, while the install holds it and once it is released: nothing is
// planned from the old look, it frees the disks no more, no install without a decision
// runs, and a decision without a look is taken, and can be changed.
func TestWrittenOverOnTheStore(t *testing.T) {
	const wrote = "an install wrote to its disks since meshi last looked at them"
	const refused = "an install wrote to the disks of worker-2345678 since meshi last looked at them: "
	e, h, d := decisionOnStore(t, surveyOf(t, inspecttest.DisksEmpty), withStorage(t, osprofiletest.New()))
	c, ctx := e.client, context.Background()
	hostPath := "/api/v1/hosts/" + h.Namespace + "/" + h.Name
	base := hostPath + "/disks"
	disksNow := func() HostDisks {
		t.Helper()
		rec := e.admin(http.MethodGet, base, nil)
		expectStatus(t, rec, http.StatusOK)
		return decode[HostDisks](t, rec)
	}
	plan := func(wish map[string]any) DiskPlan {
		t.Helper()
		rec := e.admin(http.MethodPost, base+"/plan", wish)
		expectStatus(t, rec, http.StatusOK)
		return decode[DiskPlan](t, rec)
	}
	blind := func(allow string, more map[string]any) map[string]any {
		out := map[string]any{"way": "erase", "allow": allow}
		for k, v := range more {
			out[k] = v
		}
		return out
	}
	release := map[string]any{"action": "release", "params": map[string]string{"disks": "free"}, "confirm": h.Name}
	before := plan(eraseAll)
	if before.Hash == "" || disksNow().Survey == nil {
		t.Fatalf("before the install: plan %+v", before)
	}

	// the install failed while it wrote: it holds the host, and its decision is there
	h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInstall, OperationID: "op-1", By: "user:bob", At: mtime(t0)}
	if err := c.Update(ctx, h); err != nil {
		t.Fatal(err)
	}
	h.Status.Installs = []v1alpha1.HostInstall{{OperationID: "op-1", Profile: "debian-13", ProfileSource: "published", Hostname: "web-01", Way: "erase",
		State: v1alpha1.InstallFailed, StartedAt: mtime(t0.Add(time.Minute))}}
	if err := c.Status().Update(ctx, h); err != nil {
		t.Fatal(err)
	}
	own, _ := hostdisks.Make(nil, disks.Wish{Way: disks.WayErase, Allow: disks.AllowBlank}, disks.Machine{})
	text, err := hostdisks.Text(own)
	if err != nil {
		t.Fatal(err)
	}
	d.Spec.Decision = &v1alpha1.DiskDecision{Text: text, Hash: own.Hash(), Source: v1alpha1.DecisionByPerson, By: "user:bob", At: *mtime(t0.Add(time.Minute)), UsedBy: "op-1"}
	if err := c.Update(ctx, d); err != nil {
		t.Fatal(err)
	}
	d.Status.Written = &v1alpha1.DisksWritten{OperationID: "op-1", At: *mtime(t0.Add(time.Minute)), Disks: []v1alpha1.WrittenDisk{}}
	if err := c.Status().Update(ctx, d); err != nil {
		t.Fatal(err)
	}
	free := map[string]any{"way": "erase", "free": true}
	expectNoLook := func(name string) {
		t.Helper()
		const text = refused + "look again, or decide without a look"
		rv := disksNow().ResourceVersion
		if p := plan(eraseAll); p.Hash != "" || len(p.Problems) != 1 || p.Problems[0].Text != text {
			t.Errorf("%s: a plan from the look: %+v", name, p)
		}
		for _, wish := range []map[string]any{eraseAll, free} {
			expectError(t, e.admin(http.MethodPut, base+"/decision", saveBody(wish, DiskPlan{Hash: before.Hash, ResourceVersion: rv}, nil)), http.StatusConflict, CodeConflict, text)
		}
	}
	if got := disksNow(); got.Survey != nil || got.Reason != wrote || got.Decision == nil || got.Decision.UsedBy != "op-1" || got.Condition.Reason != v1alpha1.DisksFreeDecided {
		t.Errorf("with the install's own decision: %+v", got)
	}
	expectNoLook("with the install's own decision")
	expectError(t, e.admin(http.MethodPost, hostPath+"/actions", release), http.StatusConflict, CodeConflict, refused+"look at it first, or release it with disks=ask")

	// it was released: nobody decided
	if err := c.Get(ctx, client.ObjectKeyFromObject(d), d); err != nil {
		t.Fatal(err)
	}
	d.Spec.Decision = nil
	if err := c.Update(ctx, d); err != nil {
		t.Fatal(err)
	}
	expectError(t, e.admin(http.MethodPost, hostPath+"/actions", release), http.StatusConflict, CodeConflict, refused+"look at it first, or release it with disks=ask")
	if err := c.Get(ctx, client.ObjectKeyFromObject(h), h); err != nil {
		t.Fatal(err)
	}
	h.Spec.Hold = nil
	if err := c.Update(ctx, h); err != nil {
		t.Fatal(err)
	}
	if got := disksNow(); got.Survey != nil || got.Reason != wrote || got.Decision != nil || got.ResourceVersion == "" || got.Condition == nil ||
		got.Condition.Status != "Unknown" || got.Condition.Reason != v1alpha1.DisksFreeNotLooked || got.Condition.Message != wrote {
		t.Errorf("released: %+v, %+v", got, got.Condition)
	}
	expectNoLook("released")
	// from a copy that somebody opened before: nobody looked at the server since
	expectError(t, e.admin(http.MethodPut, base+"/decision", saveBody(blind("ifOldSystem", nil), DiskPlan{Hash: before.Hash, ResourceVersion: before.ResourceVersion}, nil)),
		http.StatusConflict, CodeConflict, "what is known of the disks of worker-2345678 changed since you opened this. Look at it again")
	install := installBody("", nil)
	install["confirm"] = h.Name
	expectError(t, e.admin(http.MethodPost, hostPath+"/actions", install), http.StatusConflict, CodeConflict, refused+"look again, or decide without a look")

	// a decision without a look is taken, and so is another one after it
	for _, allow := range []string{"ifBlank", "ifOldSystem", "anything"} {
		p := plan(blind(allow, nil))
		if p.Hash == "" || len(p.Problems) != 0 {
			t.Fatalf("a plan without a look, %s: %+v", allow, p)
		}
		expectStatus(t, e.admin(http.MethodPut, base+"/decision", saveBody(blind(allow, map[string]any{"confirm": h.Name}), p, nil)), http.StatusOK)
		if got := disksNow(); got.Survey != nil || got.Reason != wrote || got.Decision == nil || got.Decision.Allow != allow || got.Condition.Reason != v1alpha1.DisksFreeDecided {
			t.Errorf("decided without a look, %s: %+v", allow, got)
		}
	}

	// a new look counts
	if err := c.Get(ctx, client.ObjectKeyFromObject(d), d); err != nil {
		t.Fatal(err)
	}
	d.Spec.Decision = nil
	if err := c.Update(ctx, d); err != nil {
		t.Fatal(err)
	}
	if d.Status.Survey, err = hostdisks.Encode(surveyOf(t, inspecttest.DisksEmpty), t0.Add(time.Hour), "look-again"); err != nil {
		t.Fatal(err)
	}
	if err := c.Status().Update(ctx, d); err != nil {
		t.Fatal(err)
	}
	if got := disksNow(); got.Survey == nil || got.Reason != "" || got.Condition.Reason != v1alpha1.DisksFreeBlank {
		t.Errorf("looked at again: %+v", got)
	}
	expectStatus(t, e.admin(http.MethodPost, hostPath+"/actions", install), http.StatusAccepted)
}
