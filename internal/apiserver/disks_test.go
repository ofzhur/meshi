// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// surveyOf is what ump reads from a recorded look.
func surveyOf(t *testing.T, recording string) *disks.Survey {
	t.Helper()
	s, err := inspecttest.SurveyOf(recording)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// lookedAt gives a host a UID and the summary of a survey made at at, and
// returns the host with its MeshiHostDisks.
func lookedAt(t *testing.T, h *v1alpha1.MeshiHost, s *disks.Survey, at time.Time) (*v1alpha1.MeshiHost, *v1alpha1.MeshiHostDisks) {
	t.Helper()
	h.UID = types.UID("uid-" + h.Namespace + "-" + h.Name)
	h.Status.Disks = hostdisks.Summary(s, at)
	kept, err := hostdisks.Encode(s, at, "6f1c0f3e9b2a4d1e")
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	return h, &v1alpha1.MeshiHostDisks{
		ObjectMeta: metav1.ObjectMeta{Namespace: h.Namespace, Name: h.Name, OwnerReferences: []metav1.OwnerReference{{
			APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiHost", Name: h.Name, UID: h.UID, Controller: &yes,
		}}},
		Status: v1alpha1.MeshiHostDisksStatus{Survey: kept},
	}
}

const disksPath = "/api/v1/hosts/default/robot-main-2345678/disks"

func TestHostDisks(t *testing.T) {
	survey := surveyOf(t, inspecttest.DisksData)
	host, kept := lookedAt(t, robotHost("2345678"), survey, t0.Add(-12*time.Minute))
	e := newEnv(t, robotAccount(), host, kept)
	rec := e.admin(http.MethodGet, disksPath, nil)
	expectStatus(t, rec, http.StatusOK)
	got := decode[HostDisks](t, rec)
	if got.Host != "robot-main-2345678" || got.ResourceVersion == "" || got.Reason != "" || got.Survey == nil {
		t.Fatalf("answer %+v", got)
	}
	s := got.Survey
	if !s.At.Equal(t0.Add(-12*time.Minute)) || s.From != "running" || s.Hash != survey.Hash() || s.Stale || s.Word != "has-data" || s.Sentence != survey.Sentence() ||
		s.Up != 18523400 || s.TooMany != 0 || s.Machine != (DiskMachine{Vendor: "ASUSTeK COMPUTER INC.", Serial: "AX41-TEST-0001", UUID: "3f2504e0-4f89-41d3-9a0c-0305e82c3301"}) {
		t.Errorf("survey %+v", s)
	}
	if len(s.Systems) != 1 || s.Systems[0].Name != "Debian 13" || s.Systems[0].HostName != "ax41-01" || !s.Systems[0].Running {
		t.Errorf("systems %+v", s.Systems)
	}
	if len(s.Disks) != 3 || len(s.Things) != len(survey.Things) || len(s.Groups) != len(survey.Groups) || len(s.Notes) != len(survey.Notes) || len(s.Notes) == 0 {
		t.Errorf("%d disks, %d things, %d groups, %d notes", len(s.Disks), len(s.Things), len(s.Groups), len(s.Notes))
	}
	// the serial number names a disk, also where it has a better identity
	hdd := s.Disks[slices.IndexFunc(s.Disks, func(d SurveyDisk) bool { return d.Name == "sda" })]
	if hdd.ID == nil || hdd.ID.Kind != "serial-vpd" || !strings.EqualFold(hdd.ID.Value, "V1G0AAAA") || hdd.Kind != "hdd" || hdd.Word != "has-data" || hdd.SeenAs == nil {
		t.Errorf("the HDD is %+v", hdd)
	}
	pg := s.Things[slices.IndexFunc(s.Things, func(x DiskThing) bool { return x.Name == "data/pg" })]
	if pg.Holds != "xfs" || pg.Label != "pgdata" || !pg.Mounted || !slices.Equal(pg.At, []string{"/var/lib/postgresql"}) || pg.Used != 273437500<<10 ||
		pg.Written == 0 || pg.ID == nil || pg.Needs == nil || pg.Folders == nil || pg.Role != "data" {
		t.Errorf("data/pg is %+v", pg)
	}

	// camelCase throughout, and one identity each
	body := rec.Body.String()
	if m := regexp.MustCompile(`"[a-z]+_[a-z_]+":`).FindString(body); m != "" {
		t.Errorf("a field is called %s", m)
	}
	for _, not := range []string{`"ids"`, `"contents"`, `"place"`, "naa.5000cca0000000a1", `"samples"`, `"boot":`} {
		if strings.Contains(body, not) {
			t.Errorf("the answer holds %s", not)
		}
	}

	// the summary on the host, in its detail and in the list
	want := DisksSummary{
		Word: "has-data", Sentence: survey.Sentence(), Count: 3, Size: 2*1000215216*512 + 7814037168*512,
		At: s.At, From: "running", Shape: survey.Shape(), Decision: "None",
	}
	detail := decode[HostDetail](t, e.admin(http.MethodGet, strings.TrimSuffix(disksPath, "/disks"), nil)).Disks
	list := decode[HostList](t, e.admin(http.MethodGet, "/api/v1/hosts", nil)).Items[0].Disks
	for name, sum := range map[string]*DisksSummary{"detail": detail, "list": list} {
		if sum == nil || !reflect.DeepEqual(*sum, want) {
			t.Errorf("the %s says %+v, want %+v", name, sum, want)
		}
	}

	// older than seven days
	e.clock.Add(staleAfter - 12*time.Minute)
	if s := decode[HostDisks](t, e.admin(http.MethodGet, disksPath, nil)).Survey; s.Stale {
		t.Error("stale after seven days")
	}
	e.clock.Add(time.Second)
	if s := decode[HostDisks](t, e.admin(http.MethodGet, disksPath, nil)).Survey; !s.Stale {
		t.Error("not stale after more than seven days")
	}
}

// TestHostDisksNotKnown: the answer of a host that nobody looked at, and
// of those whose survey tells nothing.
func TestHostDisksNotKnown(t *testing.T) {
	survey := surveyOf(t, inspecttest.DisksOldSystem)
	for name, tc := range map[string]struct {
		// change changes the host and its object; false leaves the object
		// out
		change func(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) bool
		reason string
	}{
		"nobody looked": {func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiHostDisks) bool {
			h.Status.Disks = nil
			return false
		}, ""},
		"the look failed": {func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiHostDisks) bool {
			h.Status.Disks = &v1alpha1.HostDisks{Word: v1alpha1.DisksNotLooked, Reason: "the look did not end within 60 seconds"}
			return false
		}, "the look did not end within 60 seconds"},
		"an object without a survey": {func(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) bool {
			h.Status.Disks = nil
			d.Status.Survey = nil
			return true
		}, ""},
		"a format that this meshi does not know": {func(_ *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) bool {
			d.Status.Survey.Format = 2
			return true
		}, notReadable},
		"a text that is none of ump's": {func(_ *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) bool {
			d.Status.Survey.Text = `["planted"]`
			return true
		}, notReadable},
		"an object of another host": {func(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) bool {
			h.Status.Disks = nil
			d.OwnerReferences[0].UID = "uid-of-a-host-that-is-gone"
			return true
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			host, kept := lookedAt(t, robotHost("2345678"), survey, t0)
			objs := []client.Object{robotAccount(), host}
			if tc.change(host, kept) {
				objs = append(objs, kept)
			}
			e := newEnv(t, objs...)
			rec := e.admin(http.MethodGet, disksPath, nil)
			expectStatus(t, rec, http.StatusOK)
			got := decode[HostDisks](t, rec)
			if got.Survey != nil || got.Reason != tc.reason || got.Host != host.Name || !strings.Contains(rec.Body.String(), `"survey":null`) || strings.Contains(rec.Body.String(), "planted") {
				t.Errorf("answer %s, want the reason %q", rec.Body.String(), tc.reason)
			}
			mine := len(objs) == 3 && kept.OwnerReferences[0].UID == host.UID
			if (got.ResourceVersion != "") != mine {
				t.Errorf("resourceVersion %q", got.ResourceVersion)
			}
		})
	}
	// a failed look leaves what the one before found, with its reason
	host, kept := lookedAt(t, robotHost("2345678"), survey, t0)
	host.Status.Disks.Reason = "the look did not end within 60 seconds"
	e := newEnv(t, robotAccount(), host, kept)
	if got := decode[HostDisks](t, e.admin(http.MethodGet, disksPath, nil)); got.Survey == nil || got.Reason != host.Status.Disks.Reason {
		t.Errorf("answer %+v", got)
	}
	if got := decode[HostDetail](t, e.admin(http.MethodGet, strings.TrimSuffix(disksPath, "/disks"), nil)).Disks; got.Word != "old-system" || got.Reason != host.Status.Disks.Reason {
		t.Errorf("the host says %+v", got)
	}
}

// TestHostDisksPermissions: whoever reads the inventory of the namespace
// reads what is on its hosts' disks, and nobody else, who is not told that
// there is such a host.
func TestHostDisksPermissions(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-viewer", "vera", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{"team-a"}})
	ts.add("s-other", "otto", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{"team-b"}})
	ts.add("s-users", "ursula", authz.RoleGrant{Role: authz.RoleUserAdmin, Namespaces: []string{authz.AllNamespaces}})
	host, kept := lookedAt(t, cloudHost("team-a", "cloud-a", "1"), surveyOf(t, inspecttest.DisksData), t0)
	e := newEnvWith(t, envConfig{opts: withSessions(ts)}, cloudAccount("team-a", "cloud-a"), cloudAccount("team-b", "cloud-b"), cloudHost("team-b", "cloud-b", "2"), host, kept)
	const path = "/api/v1/hosts/team-a/cloud-a-1/disks"
	if got := decode[HostDisks](t, e.as("s-viewer", http.MethodGet, path, nil)); got.Survey == nil || len(got.Survey.Disks) != 3 {
		t.Errorf("a viewer sees %+v", got)
	}
	refused := []*httptest.ResponseRecorder{
		e.as("s-other", http.MethodGet, path, nil),
		e.as("s-users", http.MethodGet, path, nil),
		e.as("s-viewer", http.MethodGet, "/api/v1/hosts/team-a/cloud-a-9/disks", nil),
	}
	for i, rec := range refused {
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "pgdata") {
			t.Errorf("request %d: %d %s", i, rec.Code, rec.Body.String())
		}
	}
	expectError(t, refused[0], http.StatusNotFound, CodeNotFound, "meshihost team-a/cloud-a-1 not found")
	expectError(t, refused[2], http.StatusNotFound, CodeNotFound, "meshihost team-a/cloud-a-9 not found")
	expectStatus(t, e.do(http.MethodGet, path, "", nil), http.StatusUnauthorized)
	// nothing is written here
	for _, method := range []string{http.MethodPost, http.MethodPatch, http.MethodDelete} {
		if rec := e.as("s-viewer", method, path, nil); rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s", method, rec.Code, rec.Body.String())
		}
	}
}

// TestListHostsByDisks: the filter "disks".
func TestListHostsByDisks(t *testing.T) {
	data, _ := lookedAt(t, robotHost("1"), surveyOf(t, inspecttest.DisksData), t0)
	system, _ := lookedAt(t, robotHost("2"), surveyOf(t, inspecttest.DisksOldSystem), t0)
	empty, _ := lookedAt(t, robotHost("3"), surveyOf(t, inspecttest.DisksEmpty), t0)
	failed := robotHost("4", func(h *v1alpha1.MeshiHost) {
		h.Status.Disks = &v1alpha1.HostDisks{Word: v1alpha1.DisksNotLooked, Reason: "not root"}
	})
	e := newEnv(t, robotAccount(), data, system, empty, failed, robotHost("5"))
	for query, want := range map[string]string{
		"":                               "1 2 3 4 5",
		"disks=has-data":                 "1",
		"disks=old-system,blank":         "2 3",
		"disks=not-looked":               "4 5",
		"disks=cannot-tell":              "",
		"disks=HasData":                  "",
		"disks=has-data,not-looked&q=-5": "5",
		"disks=":                         "1 2 3 4 5",
	} {
		rec := e.admin(http.MethodGet, "/api/v1/hosts?"+query, nil)
		expectStatus(t, rec, http.StatusOK)
		var got []string
		for _, h := range decode[HostList](t, rec).Items {
			got = append(got, h.ServerID)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%q lists %v, want %s", query, got, want)
		}
	}
}

// TestHostDisksHostileNames: names that a server gives itself come as ump
// cleaned them, and the answer is JSON that no browser takes for a page.
func TestHostDisksHostileNames(t *testing.T) {
	recording := strings.NewReplacer(
		"label=pgdata", "label=<img\\040src=x\\040onerror=alert(1)>\\033[31m\\342\\200\\256gpj",
		"host=ax41-01", "host=<b>ax41</b>",
	).Replace(inspecttest.DisksData)
	host, kept := lookedAt(t, robotHost("2345678"), surveyOf(t, recording), t0)
	e := newEnv(t, robotAccount(), host, kept)
	rec := e.admin(http.MethodGet, disksPath, nil)
	expectStatus(t, rec, http.StatusOK)
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("Content-Type %q, headers %v", ct, rec.Header())
	}
	for _, bad := range []string{"\u001b", "‮", `\u001b`, `‮`} {
		if strings.Contains(rec.Body.String(), bad) {
			t.Errorf("the answer holds %q", bad)
		}
	}
	var labels []string
	for _, x := range decode[HostDisks](t, rec).Survey.Things {
		if strings.Contains(x.Label, "img") {
			labels = append(labels, x.Label)
		}
	}
	if len(labels) != 1 || !strings.HasPrefix(labels[0], "<img src=x onerror=alert(1)>") || !strings.HasSuffix(labels[0], "gpj") {
		t.Errorf("labels %q", labels)
	}
	if !json.Valid(rec.Body.Bytes()) {
		t.Error("no JSON")
	}
}
