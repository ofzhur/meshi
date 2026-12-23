// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authtest

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// TestLeakDisks has meshi look at the disks of servers that say more than
// they should: one with a password in its fstab, a folder whose name holds
// the headers of the script's sections, and a label with HTML, control and
// bidirectional characters; one whose answer breaks off in the middle of a
// secret; and one that names a volume by the password meshi logs in with.
// Each acquisition goes through. The label is in the API's answer as ump
// cleaned it; the installation's leak check then searches the logs, the
// audit logs, the API's answers, the events, the hosts and what is kept of
// their disks for the secrets.
func TestLeakDisks(t *testing.T) {
	needEnv(t)
	t.Parallel()
	in := newInstallation(t, "leak-disks")
	inv := in.inv[0]

	password := in.sentinel("SSH password", "ssh-password")
	fstab := in.sentinel("password in an fstab", "fstab")
	folder := in.sentinel("folder name", "folder")
	broken := in.sentinel("word of a broken answer", "broken")
	token := in.sentinel("cloud token", "cloud-token")
	// the raw label, as the server writes it and as it would stand in JSON
	in.secret("raw label", "\x1b[31mMESHI", `\u001b[31mMESHI`, "‮gpj.exe", `‮gpj.exe`)
	// headers that somebody without the look's marker can write
	const header = "00112233445566778899aabbccddeeff"
	in.secret("header of a section", header)

	sshd, err := inspecttest.Start(inspecttest.AcquireCloudVM)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sshd.Close() })
	sshd.SetPassword(password)
	sshd.SetMethods(inspecttest.MethodPassword)
	cloud := fakehetzner.NewCloud(token, nil)
	in.fakeCloudWith(cloud)
	a := in.startReplica("a", nil)
	expect(t, in.bearer(a, in.adminToken, http.MethodPost, "/api/v1/accounts", map[string]any{
		"namespace": inv, "name": "disks-cloud", "type": "hetzner-cloud", "credentials": map[string]string{"token": token},
		"inspection":  map[string]any{"sshPrivateKey": nil, "password": password, "passwordToNewHostKey": true, "port": sshd.Port},
		"acquisition": map[string]any{"enabled": true},
	}), http.StatusCreated)
	account := "/api/v1/accounts/" + inv + "/disks-cloud"
	in.acquiresLater(a, account)

	type summary struct {
		Word, Sentence, Reason string
		Gate                   bool
	}
	type answer struct {
		Survey *struct {
			Word   string
			Things []struct{ Name, Label string }
		}
		Reason string
	}
	// looked adds a server whose disks answer as recorded, waits until
	// meshi acquired it, and returns what its host and its disks say.
	looked := func(id int64, recording string) (summary, answer) {
		t.Helper()
		if recording == inspecttest.DisksData {
			t.Fatal("nothing is planted")
		}
		sshd.SetDisks(recording)
		cloud.AddServer(fakehetzner.CloudServer{
			ID: id, Name: fmt.Sprintf("disks-%d", id), Type: "cx22", Location: "nbg1", IPv4: sshd.Host, Image: "debian-12",
		})
		host := "/api/v1/hosts/" + inv + "/" + v1alpha1.HostName("disks-cloud", fmt.Sprint(id))
		var h struct {
			Phase string
			Disks *summary
		}
		eventually(t, "the acquisition of server "+fmt.Sprint(id), time.Minute, func() error {
			got := in.bearer(a, in.adminToken, http.MethodGet, host, nil)
			h.Phase, h.Disks = "", nil
			if got.code == http.StatusOK {
				got.decode(t, &h)
			}
			// acquired: Pending where what it found waits for a decision
			if h.Disks != nil && (h.Phase == "Available" || h.Phase == "Pending" && h.Disks.Gate) {
				return nil
			}
			expect(t, in.bearer(a, in.adminToken, http.MethodPost, account+"/sync", nil), http.StatusAccepted)
			return fmt.Errorf("%d: phase %q", got.code, h.Phase)
		})
		var d answer
		got := in.bearer(a, in.adminToken, http.MethodGet, host+"/disks", nil)
		expect(t, got, http.StatusOK)
		got.decode(t, &d)
		return *h.Disks, d
	}

	t.Log("a password in an fstab, headers in the name of a folder nobody asked for, a label that is no name")
	sum, d := looked(52000071, strings.NewReplacer(
		"\tdefaults,nofail\n", "\tusername=backup,password="+fstab+"\n",
		"folder\t/srv\t8\n", "dir\t/srv/"+folder+`\012`+header+`\040end\040ok`+"\t99999999\n",
		"label=pgdata", `label=<script>alert(1)</script>\033[31mMESHI\342\200\256gpj.exe`,
	).Replace(inspecttest.DisksData))
	if sum.Word != "has-data" || sum.Reason != "" || d.Survey == nil || d.Survey.Word != "has-data" {
		t.Fatalf("the first server: %+v, %+v", sum, d)
	}
	label := ""
	for _, x := range d.Survey.Things {
		if x.Name == "data/pg" {
			label = x.Label
		}
	}
	if !strings.HasPrefix(label, "<script>alert(1)</script>") || !strings.HasSuffix(label, "gpj.exe") ||
		strings.ContainsFunc(label, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
		t.Errorf("the label is %q", label)
	}

	t.Log("a decision about the first server's disks, with a note of HTML")
	first := v1alpha1.HostName("disks-cloud", "52000071")
	disks := "/api/v1/hosts/" + inv + "/" + first + "/disks"
	var plan struct {
		Hash, ResourceVersion string
		NeedsName             bool
		Gone                  []struct{ Name string }
	}
	got := in.bearer(a, in.adminToken, http.MethodPost, disks+"/plan", map[string]any{"way": "erase", "free": true})
	expect(t, got, http.StatusOK)
	got.decode(t, &plan)
	if plan.Hash == "" || !plan.NeedsName || len(plan.Gone) == 0 {
		t.Fatalf("the plan: %+v", plan)
	}
	// The acquisition's request leaves the host just after its end is
	// written: until then the host has an operation under way.
	eventually(t, "the decision saved", time.Minute, func() error {
		got := in.bearer(a, in.adminToken, http.MethodPut, disks+"/decision", map[string]any{
			"way": "erase", "hash": plan.Hash, "resourceVersion": plan.ResourceVersion, "free": true,
			"note": "<img src=x onerror=alert(1)>", "confirm": first,
		})
		if got.code == http.StatusConflict && strings.Contains(got.body, "an operation is under way") {
			return fmt.Errorf("%v", got)
		}
		expect(t, got, http.StatusOK)
		return nil
	})
	eventually(t, "the decision on the host", time.Minute, func() error {
		var h struct {
			Phase string
			Disks *struct{ Decision string }
		}
		in.bearer(a, in.adminToken, http.MethodGet, "/api/v1/hosts/"+inv+"/"+first, nil).decode(t, &h)
		if h.Phase == "Available" && h.Disks != nil && h.Disks.Decision == "Free" {
			return nil
		}
		return fmt.Errorf("phase %q, %+v", h.Phase, h.Disks)
	})
	expect(t, in.bearer(a, in.adminToken, http.MethodGet, disks, nil), http.StatusOK)

	t.Log("an answer that breaks off")
	if sum, d = looked(52000072, strings.Replace(inspecttest.DisksData, "\nran\tpvs\t0\n", "\n"+broken+"\t0\n", 1)); sum.Word != "not-looked" ||
		!strings.HasPrefix(sum.Reason, "its answer could not be read: section volumes, line ") || d.Survey != nil || d.Reason != sum.Reason {
		t.Errorf("the second server: %s, %+v", in.mask(fmt.Sprintf("%+v", sum)), d.Survey)
	}

	t.Log("the password meshi logs in with, as a label")
	if sum, d = looked(52000073, strings.Replace(inspecttest.DisksData, "label=pgdata", "label="+strings.ToUpper(password), 1)); sum.Word != "not-looked" ||
		sum.Reason == "" || d.Survey != nil {
		t.Errorf("the third server: %s, %+v", in.mask(fmt.Sprintf("%+v", sum)), d.Survey)
	}
	in.secret("SSH password in capitals", strings.ToUpper(password))
	for _, path := range []string{"/api/v1/hosts", "/api/v1/hosts?disks=has-data,not-looked", "/api/v1/summary"} {
		expect(t, in.bearer(a, in.adminToken, http.MethodGet, path, nil), http.StatusOK)
	}
}
