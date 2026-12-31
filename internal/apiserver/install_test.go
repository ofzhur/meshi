// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/osprofile"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

const actionsPath = "/api/v1/hosts/default/robot-main-2345678/actions"

// withKey gives an account the SSH key an install needs.
func withKey(a *v1alpha1.MeshiAccount) {
	a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "robot-main-ssh"}}
}

// decidedBy has the host's MeshiHostDisks hold a decision to erase what
// the survey found, by somebody, at at.
func decidedBy(t *testing.T, kept *v1alpha1.MeshiHostDisks, by string, at time.Time, mods ...func(*v1alpha1.DiskDecision)) *v1alpha1.DiskDecision {
	t.Helper()
	survey, ok := hostdisks.Decode(kept.Status.Survey)
	if !ok {
		t.Fatal("no survey")
	}
	dec, plan := hostdisks.Make(survey, disks.Wish{Way: disks.WayErase}, disks.Machine{})
	if dec == nil {
		t.Fatalf("no decision: %+v", plan.Problems)
	}
	text, err := hostdisks.Text(dec)
	if err != nil {
		t.Fatal(err)
	}
	out := &v1alpha1.DiskDecision{
		Text: text, Hash: dec.Hash(), Source: v1alpha1.DecisionByPerson, By: by, At: metav1.NewTime(at),
		Expires: hostdisks.Expires(dec, at), Survey: kept.Status.Survey.Hash,
	}
	for _, m := range mods {
		m(out)
	}
	kept.Spec.Decision = out
	return out
}

// installBody is a request to install the published ubuntu-24.04.
func installBody(decision string, more map[string]string) map[string]any {
	params := map[string]string{"profile": "ubuntu-24.04", "hostname": "web-01"}
	if decision != "" {
		params["decision"] = decision
	}
	for k, v := range more {
		params[k] = v
	}
	return map[string]any{"action": "install", "params": params, "confirm": hostName}
}

// TestInstallAction: who may install on which host, with which profile
// and which decision about the disks; what is refused is refused before
// anything is written, and what passes is one request in the annotation.
func TestInstallAction(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
	ts.add("s-carol", "carol", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{ns}})
	claimed := func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "default", Name: "md-0-abc"}
	}
	missing := func(h *v1alpha1.MeshiHost) { h.Status.Conditions[0].Status = metav1.ConditionFalse }
	noDetails := func(h *v1alpha1.MeshiHost) { h.Status.DetailsUpdated = nil }
	noIPv4 := func(h *v1alpha1.MeshiHost) { h.Status.Addresses.IPv4 = "" }
	arm := func(h *v1alpha1.MeshiHost) { h.Status.Hardware.Arch, h.Status.Provider.Arch = "arm64", "arm64" }
	gated := func(h *v1alpha1.MeshiHost) {
		h.Status.Disks.Gate = true
		h.Status.Conditions = append(h.Status.Conditions, condition(v1alpha1.ConditionDisksFree, metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided"))
		h.Status.Phase = v1alpha1.ComputePhase(h)
	}
	keyless := robotAccount()
	paused := robotAccount(withKey, func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true })
	anna := func(kept *v1alpha1.MeshiHostDisks) string {
		return decidedBy(t, kept, "user:anna", t0.Add(-2*time.Minute)).Hash
	}
	runOut := func(kept *v1alpha1.MeshiHostDisks) string {
		return decidedBy(t, kept, "user:anna", t0.Add(-31*24*time.Hour)).Hash
	}
	other := strings.Repeat("ab", 32)
	for _, tt := range []struct {
		name      string
		session   string
		account   *v1alpha1.MeshiAccount
		recording string
		mods      []func(*v1alpha1.MeshiHost)
		// decide writes a decision and returns the hash the request names;
		// nil: no decision, and none named.
		decide func(*v1alpha1.MeshiHostDisks) string
		// hash is named in place of the decision's where it is set
		hash   string
		more   map[string]string
		own    bool
		gate   bool
		body   func(map[string]any)
		status int
		part   string
	}{
		{name: "a server that looks empty", session: "s-alice", recording: inspecttest.DisksEmpty, status: http.StatusAccepted},
		{name: "with the decision", session: "s-alice", recording: inspecttest.DisksData, decide: anna, status: http.StatusAccepted},
		{name: "Pending for its disks only", session: "s-alice", recording: inspecttest.DisksData, gate: true, decide: anna, status: http.StatusAccepted},
		{name: "a reinstall", session: "s-alice", recording: inspecttest.DisksData, mods: []func(*v1alpha1.MeshiHost){heldBy(v1alpha1.HoldInstall, "user:bob", "")}, decide: anna, status: http.StatusAccepted},
		{name: "an own profile", session: "s-alice", recording: inspecttest.DisksEmpty, own: true, more: map[string]string{"profile": "web", "profileSource": "own"}, status: http.StatusAccepted},

		{name: "data that nobody decided about", session: "s-alice", recording: inspecttest.DisksData, status: http.StatusConflict,
			part: "worker-2345678 has data, and nobody decided what happens to it"},
		{name: "another decision", session: "s-alice", recording: inspecttest.DisksData, decide: anna, hash: other, status: http.StatusConflict,
			part: "anna decided something else about worker-2345678 2 minutes ago"},
		{name: "a decision nobody named", session: "s-alice", recording: inspecttest.DisksData, decide: anna, hash: "-", status: http.StatusConflict,
			part: "anna decided about worker-2345678 2 minutes ago: install with that decision"},
		{name: "a decision taken back", session: "s-alice", recording: inspecttest.DisksData, hash: other, status: http.StatusConflict,
			part: "the decision about the disks of worker-2345678 was taken back"},
		{name: "a decision that ran out", session: "s-alice", recording: inspecttest.DisksData, decide: runOut, status: http.StatusConflict, part: "30 days"},
		{name: "claimed", session: "s-alice", recording: inspecttest.DisksEmpty, mods: []func(*v1alpha1.MeshiHost){claimed}, status: http.StatusConflict,
			part: "install never runs on a claimed host"},
		{name: "left alone", session: "s-alice", recording: inspecttest.DisksEmpty, mods: []func(*v1alpha1.MeshiHost){heldBy(v1alpha1.HoldInUse, "user:bob", "")}, status: http.StatusConflict,
			part: "bob left worker-2345678 alone on 12 Dec: it is in use"},
		{name: "Missing", session: "s-alice", recording: inspecttest.DisksEmpty, mods: []func(*v1alpha1.MeshiHost){missing}, status: http.StatusConflict,
			part: "install needs it listed"},
		{name: "details not read", session: "s-alice", recording: inspecttest.DisksEmpty, mods: []func(*v1alpha1.MeshiHost){noDetails}, status: http.StatusConflict,
			part: "its details are not read yet: refresh it first"},
		{name: "waiting for its acquisition", session: "s-alice", recording: inspecttest.DisksEmpty, mods: []func(*v1alpha1.MeshiHost){acquired(v1alpha1.AcquiredWaiting, "")}, status: http.StatusConflict,
			part: "acquire or accept it first"},
		{name: "a paused account", session: "s-alice", account: paused, recording: inspecttest.DisksEmpty, status: http.StatusConflict, part: "is paused"},
		{name: "no key", session: "s-alice", account: keyless, recording: inspecttest.DisksEmpty, status: http.StatusUnprocessableEntity,
			part: "install needs the account's SSH key"},
		{name: "no IPv4", session: "s-alice", recording: inspecttest.DisksEmpty, mods: []func(*v1alpha1.MeshiHost){noIPv4}, status: http.StatusUnprocessableEntity,
			part: "needs an IPv4 address"},
		{name: "a profile that is not there", session: "s-alice", recording: inspecttest.DisksEmpty, more: map[string]string{"profile": "plan9"}, status: http.StatusUnprocessableEntity,
			part: "params.profile: ump's storage publishes no profile plan9"},
		{name: "an own profile that is not there", session: "s-alice", recording: inspecttest.DisksEmpty, more: map[string]string{"profile": "web", "profileSource": "own"}, status: http.StatusUnprocessableEntity,
			part: "params.profile: namespace default has no MeshiOSProfile web"},
		{name: "FreeBSD", session: "s-alice", recording: inspecttest.DisksEmpty, more: map[string]string{"profile": "freebsd-15.1"}, status: http.StatusUnprocessableEntity,
			part: "FreeBSD"},
		{name: "another architecture", session: "s-alice", recording: inspecttest.DisksEmpty, mods: []func(*v1alpha1.MeshiHost){arm}, more: map[string]string{"profile": "archlinux"}, status: http.StatusUnprocessableEntity,
			part: "the profile published/archlinux is for amd64, and worker-2345678 is arm64"},
		{name: "no hostname", session: "s-alice", recording: inspecttest.DisksEmpty, more: map[string]string{"hostname": ""}, status: http.StatusUnprocessableEntity, part: "params.hostname"},
		{name: "no name typed", session: "s-alice", recording: inspecttest.DisksEmpty, body: func(b map[string]any) { delete(b, "confirm") }, status: http.StatusUnprocessableEntity,
			part: "confirm: type the host's name to confirm (robot-main-2345678)"},
		{name: "a viewer", session: "s-carol", recording: inspecttest.DisksEmpty, status: http.StatusForbidden, part: "hosts.operate"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, kept := decisionHost(t, tt.recording, tt.mods...)
			if tt.gate {
				gated(h)
				if h.Status.Phase != v1alpha1.HostPending {
					t.Fatalf("phase %s", h.Status.Phase)
				}
			}
			hash := ""
			if tt.decide != nil {
				hash = tt.decide(kept)
			}
			switch tt.hash {
			case "":
			case "-":
				hash = ""
			default:
				hash = tt.hash
			}
			acct := tt.account
			if acct == nil {
				acct = robotAccount(withKey)
			}
			objs := []client.Object{h, kept, acct}
			if tt.own {
				objs = append(objs, ownProfile(ns, "web"))
			}
			storage := withStorage(t, osprofiletest.New())
			e := newEnvWith(t, envConfig{opts: func(o *Options) { withSessions(ts)(o); storage(o) }}, objs...)
			body := installBody(hash, tt.more)
			if tt.body != nil {
				tt.body(body)
			}
			if p := body["params"].(map[string]string); p["hostname"] == "" {
				delete(p, "hostname")
			}
			rec := e.as(tt.session, http.MethodPost, actionsPath, body)
			got := e.getHost(ns, hostName)
			if tt.status != http.StatusAccepted {
				code := map[int]string{http.StatusForbidden: CodeForbidden, http.StatusConflict: CodeConflict, http.StatusUnprocessableEntity: CodeInvalid}[tt.status]
				expectError(t, rec, tt.status, code)
				switch msg := decode[errorBody](t, rec).Error; {
				case tt.status == http.StatusForbidden && msg.Permission != tt.part:
					t.Errorf("permission %q, want %q", msg.Permission, tt.part)
				case tt.status != http.StatusForbidden && !strings.Contains(msg.Message, tt.part):
					t.Errorf("message %q, want %q in it", msg.Message, tt.part)
				}
				if v, ok := got.Annotations[v1alpha1.AnnotationOperation]; ok {
					t.Errorf("a refused install left the request %s", v)
				}
				return
			}
			expectStatus(t, rec, http.StatusAccepted)
			req, err := v1alpha1.ParseOperationRequest(got.Annotations[v1alpha1.AnnotationOperation])
			if err != nil {
				t.Fatal(err)
			}
			if req.Action != v1alpha1.ActionInstall || req.RequestedBy != "user:alice" || req.Params[v1alpha1.ParamDecision] != hash || req.Params[v1alpha1.ParamHostname] != "web-01" {
				t.Errorf("request %+v", req)
			}
			// the API asks; the host controller holds the host and writes
			if !equality.Semantic.DeepEqual(got.Spec, h.Spec) {
				t.Errorf("the request changed the spec: %+v", got.Spec)
			}
			if after := e.stored(); !equality.Semantic.DeepEqual(after.Spec, kept.Spec) {
				t.Errorf("the request changed the decision: %+v", after.Spec)
			}
		})
	}
}

// TestDecisionDuringInstall: until an install took the decision about the
// disks, a person may still change it or take it back; once it took it,
// neither.
func TestDecisionDuringInstall(t *testing.T) {
	asked := func(h *v1alpha1.MeshiHost) {
		h.Annotations = map[string]string{v1alpha1.AnnotationOperation: v1alpha1.OperationRequest{
			ID: "fedcba9876543210", Action: v1alpha1.ActionInstall, RequestedBy: "user:bob", RequestedAt: t0,
			Params: map[string]string{v1alpha1.ParamProfile: "ubuntu-24.04", v1alpha1.ParamHostname: "web-01"},
		}.String()}
	}
	running := func(h *v1alpha1.MeshiHost) {
		asked(h)
		h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "fedcba9876543210", Action: v1alpha1.ActionInstall, State: v1alpha1.OperationRunning,
			Step: v1alpha1.StepRunInstaller, RequestedBy: "user:bob"}
	}
	for _, tt := range []struct {
		name   string
		mods   []func(*v1alpha1.MeshiHost)
		taken  bool
		status int
		part   string
	}{
		{"an install asked for", []func(*v1alpha1.MeshiHost){asked}, false, http.StatusOK, ""},
		{"an install before it took the decision", []func(*v1alpha1.MeshiHost){running}, false, http.StatusOK, ""},
		{"an install that took the decision", []func(*v1alpha1.MeshiHost){running}, true, http.StatusConflict, "an installation is under way on worker-2345678: cancel it first"},
		{"another operation", []func(*v1alpha1.MeshiHost){requested(v1alpha1.ActionRefresh, "meshi")}, false, http.StatusConflict, "an operation is under way on worker-2345678: cancel it first"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, kept := decisionHost(t, inspecttest.DisksData, tt.mods...)
			decidedBy(t, kept, "user:anna", t0.Add(-time.Hour), func(d *v1alpha1.DiskDecision) {
				if tt.taken {
					d.UsedBy = "fedcba9876543210"
				}
			})
			e := newEnv(t, robotAccount(withKey), h, kept)
			rv := e.stored().ResourceVersion
			rec := e.admin(http.MethodDelete, decisionPath+"?resourceVersion="+rv, nil)
			if tt.status != http.StatusOK {
				expectError(t, rec, tt.status, CodeConflict, tt.part)
				if e.stored().Spec.Decision == nil {
					t.Error("the decision was taken back")
				}
				p := e.plan(eraseAll)
				expectError(t, e.admin(http.MethodPut, decisionPath, saveBody(eraseAll, p, nil)), tt.status, CodeConflict, tt.part)
				return
			}
			expectStatus(t, rec, http.StatusOK)
			if e.stored().Spec.Decision != nil {
				t.Error("the decision stayed")
			}
		})
	}
}

// TestKeyChangeDuringInstall: the account's key stays while an install of
// one of its hosts is requested or under way.
func TestKeyChangeDuringInstall(t *testing.T) {
	asked := func(h *v1alpha1.MeshiHost) {
		h.Annotations = map[string]string{v1alpha1.AnnotationOperation: v1alpha1.OperationRequest{
			ID: stepsID, Action: v1alpha1.ActionInstall, RequestedBy: "user:alice", RequestedAt: t0,
			Params: map[string]string{v1alpha1.ParamProfile: "ubuntu-24.04", v1alpha1.ParamHostname: "web-01"},
		}.String()}
	}
	ownKey := func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "old-key"}}
	}
	for _, tt := range []struct {
		name    string
		host    *v1alpha1.MeshiHost
		refused bool
	}{
		{"requested", robotHost("1", asked), true},
		{"under way", robotHost("1", running(v1alpha1.ActionInstall, v1alpha1.StepRunInstaller)), true},
		{"another account's host", robotHost("1", asked, func(h *v1alpha1.MeshiHost) { h.Spec.AccountRef.Name = "robot-2" }), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, robotAccount(ownKey), tt.host)
			rec := e.admin(http.MethodPost, "/api/v1/accounts/default/robot-main/ssh-key", nil)
			if !tt.refused {
				expectStatus(t, rec, http.StatusOK)
				return
			}
			expectError(t, rec, http.StatusConflict, CodeConflict, "meshiaccount default/robot-main has install under way on robot-main-1; wait for it or cancel it")
			if _, ok := e.getSecret(ns, "robot-main-ssh"); ok {
				t.Error("a refused change wrote a key")
			}
		})
	}
}

// TestInstallAnswers: the host's installs, what an install writes to and
// what it found afterwards, and which profiles meshi installs.
func TestInstallAnswers(t *testing.T) {
	at := metav1.NewTime(t0.Add(-time.Hour))
	h, kept := decisionHost(t, inspecttest.DisksData, func(h *v1alpha1.MeshiHost) {
		h.Status.Installs = []v1alpha1.HostInstall{{
			OperationID: "fedcba9876543210", Profile: "ubuntu-24.04", ProfileSource: "published", Hostname: "web-01", System: "Ubuntu 24.04.3 LTS",
			Admin: "ump", RescueVersion: "2026.12.16", ImageVersion: "2026.12.01", Way: "erase", Decision: strings.Repeat("ab", 32), By: "user:bob",
			StartedAt: &at, FinishedAt: &at, State: v1alpha1.InstallSucceeded, Message: "Ubuntu 24.04.3 LTS is installed as web-01. Held until someone releases it",
		}, {
			OperationID: "0123456789abcdef", Profile: "debian-13", ProfileSource: "published", Hostname: "web-01", By: "user:bob",
			StartedAt: &at, FinishedAt: &at, State: v1alpha1.InstallFailed, OldSystem: true,
		}}
	})
	kept.Status.Written = &v1alpha1.DisksWritten{OperationID: "fedcba9876543210", At: at, Disks: []v1alpha1.WrittenDisk{{Key: "d1", Model: "SAMSUNG", Size: 512, Use: "system"}}}
	kept.Status.Afterwards = &v1alpha1.DisksAfterwards{OperationID: "fedcba9876543210", At: at, Result: v1alpha1.AfterwardsFailed, Missing: []string{`"data/vm1" is gone`}}
	storage := withStorage(t, osprofiletest.New())
	e := newEnvWith(t, envConfig{opts: storage}, robotAccount(withKey), h, kept, ownProfile(ns, "web"))

	detail := decode[HostDetail](t, e.admin(http.MethodGet, "/api/v1/hosts/default/robot-main-2345678", nil))
	if len(detail.Installs) != 2 || detail.Installs[0].Admin != "ump" || detail.Installs[0].Way != "erase" || detail.Installs[0].State != "Succeeded" ||
		detail.Installs[0].StartedAt == nil || detail.Installs[0].OldSystem || !detail.Installs[1].OldSystem {
		t.Errorf("installs %+v", detail.Installs)
	}
	answer := decode[HostDisks](t, e.admin(http.MethodGet, disksPath, nil))
	if w := answer.Written; w == nil || w.OperationID != "fedcba9876543210" || len(w.Disks) != 1 || w.Disks[0].Key != "d1" || w.Disks[0].Use != "system" {
		t.Errorf("written %+v", answer.Written)
	}
	if a := answer.Afterwards; a == nil || a.Result != "Failed" || len(a.Missing) != 1 {
		t.Errorf("afterwards %+v", answer.Afterwards)
	}

	catalogue := decode[OSProfileCatalogue](t, e.admin(http.MethodGet, "/api/v1/osprofile-catalogue", nil))
	seen := map[string]PublishedProfile{}
	for _, p := range catalogue.Profiles {
		seen[p.Name] = p
	}
	if p := seen["ubuntu-24.04"]; !p.Installable || p.Reason != "" {
		t.Errorf("ubuntu-24.04: %+v", p)
	}
	if p := seen["freebsd-15.1"]; p.Installable || !strings.Contains(p.Reason, "FreeBSD") {
		t.Errorf("freebsd-15.1: %+v", p)
	}
	own := decode[OSProfile](t, e.admin(http.MethodGet, "/api/v1/osprofiles/default/web", nil))
	if !own.Installable || own.Reason != "" {
		t.Errorf("own profile: %+v", own)
	}
}

// TestInstallTwoAtOnce: of two people who ask for an install of the same
// server at the same moment, the first counts; the second is told that an
// install is asked for already.
func TestInstallTwoAtOnce(t *testing.T) {
	h, kept := decisionHost(t, inspecttest.DisksEmpty)
	once := false
	funcs := interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if h, ok := obj.(*v1alpha1.MeshiHost); ok && !once {
			once = true
			fresh := &v1alpha1.MeshiHost{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(h), fresh); err != nil {
				return err
			}
			fresh.Annotations = map[string]string{v1alpha1.AnnotationOperation: v1alpha1.OperationRequest{
				ID: "fedcba9876543210", Action: v1alpha1.ActionInstall, RequestedBy: "user:bob", RequestedAt: t0,
				Params: map[string]string{v1alpha1.ParamProfile: "ubuntu-24.04", v1alpha1.ParamHostname: "web-02"},
			}.String()}
			if err := c.Update(ctx, fresh); err != nil {
				return err
			}
		}
		return c.Patch(ctx, obj, patch, opts...)
	}}
	storage := withStorage(t, osprofiletest.New())
	e := newEnvWith(t, envConfig{opts: storage, interceptors: &funcs}, robotAccount(withKey), h, kept)
	rec := e.admin(http.MethodPost, actionsPath, installBody("", nil))
	expectError(t, rec, http.StatusConflict, CodeConflict, "install request (id fedcba9876543210) that is not done yet; wait for it")
	if !once {
		t.Error("nothing came in between")
	}
	req, err := v1alpha1.ParseOperationRequest(e.getHost(ns, hostName).Annotations[v1alpha1.AnnotationOperation])
	if err != nil || req.RequestedBy != "user:bob" || req.Params[v1alpha1.ParamHostname] != "web-02" {
		t.Errorf("the request %+v: %v", req, err)
	}
}

// TestOwnProfileInstallable: whether meshi installs a profile of your own
// follows from its YAML as install's check finds it, whatever an earlier
// check of the profile found: one that failed while ump's storage did not
// answer is installable once it does.
func TestOwnProfileInstallable(t *testing.T) {
	stale := func(p *v1alpha1.MeshiOSProfile) {
		p.Status.Conditions = []metav1.Condition{condition(v1alpha1.ConditionValid, metav1.ConditionFalse, osprofile.ReasonStorageUnavailable, "ump's storage did not answer")}
	}
	storage := withStorage(t, osprofiletest.New())
	e := newEnvWith(t, envConfig{opts: storage}, ownProfile(ns, "web", stale))
	if own := decode[OSProfile](t, e.admin(http.MethodGet, "/api/v1/osprofiles/default/web", nil)); !own.Installable || own.Reason != "" {
		t.Errorf("own profile: %+v", own)
	}
	list := decode[OSProfileList](t, e.admin(http.MethodGet, "/api/v1/osprofiles", nil))
	if len(list.Items) != 1 || !list.Items[0].Installable {
		t.Errorf("list %+v", list.Items)
	}
}

// TestOwnProfilesStorageSilent: a storage that does not answer (a
// firewall that drops) holds up the list of profiles of your own once,
// not once per profile, and refuses none of them.
func TestOwnProfilesStorageSilent(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(stop) })
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.Profiles = osprofile.New(osprofile.Options{URL: srv.URL}) }},
		ownProfile(ns, "a"), ownProfile(ns, "b"), ownProfile(ns, "c"), ownProfile(ns, "d"))
	start := time.Now()
	rec := e.do(http.MethodGet, "/api/v1/osprofiles", viewerToken, nil)
	// once per profile would be four times storageWait at least
	if took := time.Since(start); took >= 3*storageWait {
		t.Errorf("the list waited %s", took)
	}
	list := decode[OSProfileList](t, rec)
	for _, p := range list.Items {
		if !p.Installable {
			t.Errorf("%s: %+v", p.Name, p)
		}
	}
	if len(list.Items) != 4 {
		t.Errorf("%d profiles", len(list.Items))
	}
}
