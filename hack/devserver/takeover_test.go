// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/manager"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// TestTakeoverServers: the servers are no others of the fakes.
func TestTakeoverServers(t *testing.T) {
	seen := map[any]bool{}
	others, _ := fakehetzner.DefaultRobot()
	for _, s := range others {
		seen[s.Number], seen[s.Name], seen[s.IPv4], seen[s.IPv6Net] = true, true, true, true
	}
	for _, s := range existingServers() {
		seen[s.number], seen[s.name], seen[s.ipv4], seen[s.ipv6Net], seen[s.password] = true, true, true, true, true
	}
	documentation := netip.MustParsePrefix("192.0.2.0/24")
	with := map[bool]int{}
	for _, s := range takeoverServers() {
		if seen[s.number] || seen[s.name] || seen[s.ipv4] || seen[s.ipv6Net] || seen[s.password] {
			t.Errorf("%s has something of another server", s.name)
		}
		seen[s.number], seen[s.name], seen[s.ipv4], seen[s.ipv6Net], seen[s.password] = true, true, true, true, true
		if a, err := netip.ParseAddr(s.ipv4); err != nil || !documentation.Contains(a) {
			t.Errorf("%s: %s is no address of the documentation", s.name, s.ipv4)
		}
		with[s.accountKey]++
	}
	if with[true] == 0 || with[false] == 0 {
		t.Errorf("%d servers have the account's key, %d do not", with[true], with[false])
	}
}

// TestSeedTakeover: the account has its acquisition on and a key as meshi
// makes one, whose public half seedTakeover answers.
func TestSeedTakeover(t *testing.T) {
	scheme, err := manager.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	ctx := context.Background()
	pub, err := seedTakeover(ctx, c, "http://127.0.0.1:4")
	if err != nil {
		t.Fatal(err)
	}
	var acct v1alpha1.MeshiAccount
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: takeoverAccount}, &acct); err != nil {
		t.Fatal(err)
	}
	if !v1alpha1.AcquisitionEnabled(&acct) || acct.Spec.Inspection == nil || acct.Spec.Inspection.Auto {
		t.Errorf("acquisition %+v, inspection %+v", acct.Spec.Acquisition, acct.Spec.Inspection)
	}
	var credentials, key corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: acct.Spec.CredentialsRef.Name}, &credentials); err != nil || credentials.StringData["url"] != "http://127.0.0.1:4" {
		t.Errorf("the credentials: %v %v", credentials.StringData, err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: acct.Spec.Inspection.SSHKeyRef.Name}, &key); err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(key.Data[v1alpha1.SSHPrivateKey])
	if err != nil {
		t.Fatal(err)
	}
	if ssh.FingerprintSHA256(signer.PublicKey()) != ssh.FingerprintSHA256(pub) || !sshkey.Generated(&acct, &key, pub) {
		t.Error("the key is not one that meshi made for the account")
	}
}

// TestServeTakeover: in the running dev server meshi logs in to no server of
// takeover-demo by itself. An inspection that somebody asks for gets in where
// the account's key is, and says what to do where it is not; a login of the
// server's own gets in there too.
func TestServeTakeover(t *testing.T) {
	d := startDevserver(t)
	b := newBrowser(t, d.base)
	b.token = d.cfg.token
	ask := func(method, path string, body, into any, want int) {
		t.Helper()
		code, _, out := b.do(method, path, body)
		if code != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, code, out, want)
		}
		if into != nil {
			if err := json.Unmarshal([]byte(out), into); err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
		}
	}
	type detail struct {
		hostDetail
		Hardware *struct {
			Source string `json:"source"`
		} `json:"hardware"`
		Conditions []apiserver.Condition `json:"conditions"`
	}
	for _, srv := range takeoverServers() {
		path := fmt.Sprintf("/api/v1/hosts/%s/%s-%d", namespace, takeoverAccount, srv.number)
		sshd := d.ssh.at[srv.ipv4+":22"]
		// is waits until the host's message has text, with no operation under
		// way but id done.
		is := func(text, id string) (h detail) {
			t.Helper()
			waitFor(t, srv.name, time.Minute, func() error {
				h = detail{}
				code, _, out := b.do(http.MethodGet, path, nil)
				if code != http.StatusOK {
					return fmt.Errorf("%d %s", code, out)
				}
				if err := json.Unmarshal([]byte(out), &h); err != nil {
					return err
				}
				if op := h.LastOperation; !strings.Contains(h.Acquisition.Message, text) || id != "" && (op == nil || op.ID != id || op.State == "Pending" || op.State == "Running") {
					return fmt.Errorf("%+v, last operation %+v, want %q", h.Acquisition, op, text)
				}
				return nil
			})
			if h.Acquisition.Arrival != v1alpha1.ArrivalBefore {
				t.Errorf("%s: %+v, want the arrival %s", srv.name, h.Acquisition, v1alpha1.ArrivalBefore)
			}
			return h
		}
		do := func(action string) string {
			t.Helper()
			var asked apiserver.OperationAnswer
			ask(http.MethodPost, path+"/actions", map[string]string{"action": action}, &asked, http.StatusAccepted)
			return asked.Operation.ID
		}

		h := is("this server was there before: look at it", "")
		if h.Phase != v1alpha1.HostPending || h.Acquisition.State != "waiting" {
			t.Errorf("%s before anybody looked at it: %+v", srv.name, h)
		}
		if n := len(sshd.Attempts()); n != 0 {
			t.Errorf("%s had %d logins that nobody asked for", srv.name, n)
		}
		if !srv.accountKey {
			h = is("this server was there before: look at it", do(v1alpha1.ActionInspect))
			var said string
			for _, c := range h.Conditions {
				if c.Type == v1alpha1.ConditionInspected {
					said = c.Message
				}
			}
			if h.LastOperation.State != "Failed" || !strings.Contains(said, "the server does not hold the account's key SHA256:") {
				t.Errorf("%s refused the key: last operation %+v, condition %q", srv.name, h.LastOperation, said)
			}
			ask(http.MethodPut, path+"/login", map[string]any{
				"auth": v1alpha1.LoginPassword, "user": srv.user, "port": srv.port, "hostKey": d.ssh.hostKey(srv, srv.port), "password": srv.password,
			}, nil, http.StatusOK)
		}
		h = is("has been looked at: take it or leave it alone", do(v1alpha1.ActionInspect))
		if h.LastOperation.State != "Succeeded" || h.Phase != v1alpha1.HostPending || h.Hardware == nil || h.Hardware.Source != v1alpha1.HardwareSourceSSH {
			t.Errorf("%s after a look: %+v, last operation %+v, hardware %+v", srv.name, h, h.LastOperation, h.Hardware)
		}
		if ran := sshd.Commands(); len(ran) != 1 || ran[0] != inspect.Command {
			t.Errorf("%s was asked for %q", srv.name, ran)
		}
		h = is("", do(v1alpha1.ActionAcquire))
		// what is on its disks is for somebody to decide about
		if h.LastOperation.State != "Succeeded" || h.Acquisition.State != "acquired" || h.Phase != v1alpha1.HostPending {
			t.Errorf("%s after its acquisition: %+v, last operation %+v", srv.name, h, h.LastOperation)
		}
	}
}
