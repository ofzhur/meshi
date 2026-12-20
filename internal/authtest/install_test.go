// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authtest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/controller"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/manager"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

// TestLeakInstall installs an operating system from a profile of one's own
// on a Hetzner Cloud server, with a key meshi made: an inspection looks at
// the disks, a person decides to erase them, and the install writes the
// new system. The userdata the profile names holds a planted value, every
// look at the disks finds a password in the server's fstab, and Hetzner
// Cloud answers the arming of its rescue system with a root password. The
// installation's leak check then searches the logs, the audit logs, the
// API's answers, the events, the account, the host (its conditions,
// checkpoints, last operation, history and installs) and what is kept of
// its disks for them and for the private key.
func TestLeakInstall(t *testing.T) {
	needEnv(t)
	t.Parallel()
	in := newInstallation(t, "leak-install")
	inv := in.inv[0]

	const id, address = 52000081, "198.51.100.81"
	token := in.sentinel("cloud token", "cloud-token")
	fstab := in.sentinel("password in an fstab", "fstab")
	userdata := in.sentinel("value in a profile's userdata", "userdata")
	cloud := fakehetzner.NewCloud(token, []fakehetzner.CloudServer{{
		ID: id, Name: "install", Type: "cx22", Location: "nbg1", IPv4: address, Image: "debian-12",
	}})
	cloud.SetActionDuration(0)
	var planted atomic.Int64
	srv, err := installtest.Start(installtest.Options{
		Address: address, BootTime: 20 * time.Millisecond, ImageVersion: controller.DefaultRescueVersion, RunTime: 50 * time.Millisecond,
		Exec: func(c *installtest.Command) (int, bool) {
			switch {
			case c.Line == inspect.LookCommand, c.Line == umpdisks.Command:
				// the machine answers ump's script itself, with a password
				// in the options of what its fstab mounts
				c.Line = umpdisks.Command
				c.Stdout = &plantedWriter{w: c.Stdout, old: "\tdefaults\n", new: "\tusername=backup,password=" + fstab + "\n", n: &planted}
				return 0, false
			case c.Line == inspect.Command && c.System == installtest.SystemRunning:
				// what an inspection reads of the hardware
				_, _ = io.Copy(io.Discard, c.Stdin)
				_, _ = io.WriteString(c.Stdout, inspecttest.AMDRyzenNVMe)
				return 0, true
			}
			return 0, false
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	if err := cloud.SetMachine(id, srv); err != nil {
		t.Fatal(err)
	}
	// before the leak check, which a cleanup registered earlier runs
	t.Cleanup(func() { in.secret("root password of a rescue system", cloud.RescuePasswords()...) })
	in.fakeCloudWith(cloud)
	// The planted value is in the storage's userdata, which meshi reads
	// over HTTP. The profile names it: a profile is no secret, and the
	// bodies of what the tests' clients read and write end up in the
	// process log, which the leak checks of every test search.
	files := osprofiletest.New()
	files.Set("/profiles/userdata.yaml", files.File("/profiles/userdata.yaml")+
		"  planted:\n    type: bash\n    script: |\n      #!/bin/bash\n      echo "+userdata+" > /etc/planted\n")
	storage := httptest.NewServer(files)
	t.Cleanup(storage.Close)
	a := in.startReplica("a", func(o *manager.Options) {
		o.UmpStorage = storage.URL
		*o = o.WithTesting(manager.Testing{
			SkipNameValidation: true, AuthConfigInterval: 100 * time.Millisecond, PasswordHash: cheapHash, Dial: srv.Dial,
		})
	})
	profile := "os: ubuntu-24.04\ndisks: lvm-linear\nusers: [ump]\nuserdata: [planted]\n"
	if err := in.client.Create(context.Background(), &v1alpha1.MeshiOSProfile{
		ObjectMeta: metav1.ObjectMeta{Namespace: inv, Name: "web"}, Spec: v1alpha1.MeshiOSProfileSpec{YAML: profile},
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, in.bearer(a, in.adminToken, http.MethodPost, "/api/v1/accounts", map[string]any{
		"namespace": inv, "name": "install-cloud", "type": "hetzner-cloud", "credentials": map[string]string{"token": token},
		"inspection": map[string]any{"passwordToNewHostKey": true},
		// the host is Available without a login
		"acquisition": map[string]any{"enabled": false},
	}), http.StatusCreated)
	srv.Allow(installtest.SystemRunning, "root", in.plantKey("generated private key", "install-cloud-ssh"))
	name := v1alpha1.HostName("install-cloud", fmt.Sprint(id))
	host := "/api/v1/hosts/" + inv + "/" + name

	// run asks for an operation and waits until it succeeded
	run := func(what string, body map[string]any) {
		t.Helper()
		var op struct{ Operation struct{ ID string } }
		// refused until the host is listed and its first refresh is done
		eventually(t, what+" asked for", 30*time.Second, func() error {
			got := in.bearer(a, in.adminToken, http.MethodPost, host+"/actions", body)
			if got.code != http.StatusAccepted {
				return fmt.Errorf("%v", got)
			}
			got.decode(t, &op)
			return nil
		})
		// meshi looks at the server every few seconds
		eventuallyEvery(t, what+" "+op.Operation.ID, 5*time.Minute, 500*time.Millisecond, func() error {
			var h struct {
				LastOperation struct{ ID, State, Step, Message string }
			}
			in.bearer(a, in.adminToken, http.MethodGet, host, nil).decode(t, &h)
			if h.LastOperation.ID != op.Operation.ID || (h.LastOperation.State != "Succeeded" && h.LastOperation.State != "Failed") {
				return fmt.Errorf("last operation %s", in.mask(fmt.Sprintf("%+v", h.LastOperation)))
			}
			if h.LastOperation.State != "Succeeded" {
				t.Fatalf("%s ended %s at %s: %s", what, h.LastOperation.State, h.LastOperation.Step, in.mask(h.LastOperation.Message))
			}
			return nil
		})
	}
	// an inspection needs the address the account's sync writes
	eventually(t, "the host refreshed, with its address", 30*time.Second, func() error {
		var h struct{ Phase, IPv4 string }
		got := in.bearer(a, in.adminToken, http.MethodGet, host, nil)
		if got.code != http.StatusOK {
			return fmt.Errorf("%v", got)
		}
		got.decode(t, &h)
		if h.Phase == "" || h.Phase == "Pending" || h.IPv4 == "" {
			return fmt.Errorf("phase %q, IPv4 %q", h.Phase, h.IPv4)
		}
		return nil
	})
	run("the inspection", map[string]any{"action": "inspect"})

	var plan struct {
		Hash, ResourceVersion string
		NeedsName             bool
	}
	got := in.bearer(a, in.adminToken, http.MethodPost, host+"/disks/plan", map[string]any{"way": "erase"})
	expect(t, got, http.StatusOK)
	got.decode(t, &plan)
	if plan.Hash == "" {
		t.Fatalf("no decision: %v", got)
	}
	decide := map[string]any{"way": "erase", "hash": plan.Hash, "resourceVersion": plan.ResourceVersion}
	if plan.NeedsName {
		decide["confirm"] = name
	}
	// refused until the cache has the inspection's request gone
	eventually(t, "the decision", 30*time.Second, func() error {
		got := in.bearer(a, in.adminToken, http.MethodPut, host+"/disks/decision", decide)
		switch got.code {
		case http.StatusOK:
			return nil
		case http.StatusConflict:
			return fmt.Errorf("%v", got)
		}
		t.Fatalf("the decision: %v", got)
		return nil
	})

	run("the install", map[string]any{"action": "install", "confirm": name, "params": map[string]string{
		"profile": "web", "profileSource": "own", "hostname": "web-01.example.com", "decision": plan.Hash,
	}})
	if got := srv.System(); got != installtest.SystemInstalled {
		t.Errorf("the server runs %s", got)
	}
	// what the test planted reached meshi and the installer
	if planted.Load() == 0 {
		t.Error("no look at the disks found the password in the fstab")
	}
	if !bytes.Contains(srv.Spec(), []byte(userdata)) {
		t.Error("the installer did not get the profile's userdata")
	}
	for _, path := range []string{host, host + "/disks", "/api/v1/hosts", "/api/v1/accounts/" + inv + "/install-cloud", "/api/v1/summary"} {
		expect(t, in.bearer(a, in.adminToken, http.MethodGet, path, nil), http.StatusOK)
	}
	in.waitEvent("operation.succeeded of an install", func(e audit.Event) bool {
		return e.Event == audit.OperationSucceeded && e.Details["action"] == v1alpha1.ActionInstall
	})
}

// plantedWriter passes what a command writes on, with old replaced by new
// in every whole line, and counts the replacements.
type plantedWriter struct {
	w        io.Writer
	old, new string
	n        *atomic.Int64
	rest     []byte
}

func (p *plantedWriter) Write(b []byte) (int, error) {
	p.rest = append(p.rest, b...)
	i := bytes.LastIndexByte(p.rest, '\n')
	if i < 0 {
		return len(b), nil
	}
	lines := string(p.rest[:i+1])
	p.n.Add(int64(strings.Count(lines, p.old)))
	if _, err := io.WriteString(p.w, strings.ReplaceAll(lines, p.old, p.new)); err != nil {
		return 0, err
	}
	p.rest = append(p.rest[:0], p.rest[i+1:]...)
	return len(b), nil
}
