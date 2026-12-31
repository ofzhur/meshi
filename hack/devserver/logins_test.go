// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// startTestSSH starts the SSH servers of the existingServers, the
// takeoverServers and the rescueServers until the test ends.
func startTestSSH(t *testing.T) *sshServers {
	t.Helper()
	s, err := startSSH(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := sshkey.Generate(namespace, takeoverAccount)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.startTakeover(key); err != nil {
		t.Fatal(err)
	}
	if err := s.startRescue(newExistingRobot(rescueServers()), key, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

// TestExistingServers: the servers are no others of the fakes, and what the
// Playwright tests have of them is as it was.
func TestExistingServers(t *testing.T) {
	seen := map[string]bool{}
	others, _ := fakehetzner.DefaultRobot()
	for _, s := range others {
		seen[s.Name], seen[s.IPv4] = true, true
	}
	documentation := netip.MustParsePrefix("192.0.2.0/24")
	var logins []string
	for _, s := range existingServers() {
		if seen[s.name] || seen[s.ipv4] || seen[s.password] {
			t.Errorf("%s has the name, the address or the password of another server", s.name)
		}
		seen[s.name], seen[s.ipv4], seen[s.password] = true, true, true
		if a, err := netip.ParseAddr(s.ipv4); err != nil || !documentation.Contains(a) {
			t.Errorf("%s: %s is no address of the documentation", s.name, s.ipv4)
		}
		logins = append(logins, fmt.Sprintf("%d %s %s %d %d %s", s.number, s.name, s.user, s.port, s.gitPort, s.password))
	}
	if want := []string{
		"2345701 old-web-01 root 22 0 Juniper-harvest-2026", "2345702 old-git-01 admin 2222 22 Walnut-compass-2026",
	}; !slices.Equal(logins, want) {
		t.Errorf("the servers are %q, and ui/e2e/env.ts has %q", logins, want)
	}
}

// TestDial: meshi gets to the SSH servers behind the existingServers with
// their logins, and to nothing else.
func TestDial(t *testing.T) {
	sshd := startTestSSH(t)
	pem, err := os.ReadFile(sshd.keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(sshd.keyFile); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the key's file: %v %v", info, err)
	}
	key, err := ssh.ParsePrivateKey(pem)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, srv := range existingServers() {
		target := func(user, password string, signer ssh.Signer, port int) inspect.Target {
			return inspect.Target{
				Address: srv.ipv4, Port: port, User: user, Password: password, Signer: signer, Mode: inspect.ModeAcquire,
				KnownHostKey: sshd.hostKey(srv, port), Confirmed: true, Dial: sshd.dial,
			}
		}
		print, _, err := inspect.HostKey(t.Context(), srv.ipv4, srv.port, sshd.dial)
		if err != nil || print != sshd.hostKey(srv, srv.port) {
			t.Errorf("the host key of %s: %s (%v), want %s", srv.name, print, err, sshd.hostKey(srv, srv.port))
		}
		keys[print] = true
		if res, err := inspect.Run(t.Context(), target(srv.user, srv.password, nil, srv.port)); err != nil || res.Hardware.CPU.Cores == 0 {
			t.Errorf("%s with its password: %+v (%v)", srv.name, res, err)
		}
		if _, err := inspect.Run(t.Context(), target(srv.user, "", key, srv.port)); err != nil {
			t.Errorf("%s with the key: %v", srv.name, err)
		}
		refused := map[string]inspect.Target{
			"another user":     target("nobody", srv.password, nil, srv.port),
			"another password": target(srv.user, "not-the-password", nil, srv.port),
		}
		if srv.gitPort != 0 {
			print, _, err := inspect.HostKey(t.Context(), srv.ipv4, srv.gitPort, sshd.dial)
			if err != nil || keys[print] {
				t.Errorf("the host key of the Git service of %s: %s (%v)", srv.name, print, err)
			}
			keys[print] = true
			refused["the Git service"] = target(srv.user, srv.password, key, srv.gitPort)
		}
		for name, to := range refused {
			if _, err := inspect.Run(t.Context(), to); err == nil {
				t.Errorf("%s let %s in", srv.name, name)
			}
		}
		if _, err := sshd.dial(t.Context(), "tcp", srv.ipv4+":2022"); !errors.Is(err, syscall.ECONNREFUSED) {
			t.Errorf("another port of %s: %v", srv.name, err)
		}
	}
	for _, addr := range []string{"192.0.2.11:22", "198.51.100.11:22", "[2001:db8:10:b::1]:22", "127.0.0.1:22", "server.example.net:22", "192.0.2.41"} {
		if c, err := sshd.dial(t.Context(), "tcp", addr); !errors.Is(err, syscall.EHOSTUNREACH) || c != nil {
			t.Errorf("%s: %v %v", addr, c, err)
		}
	}
}

// hostDetail is what TestServeLogins reads of a host's detail.
type hostDetail struct {
	Phase       v1alpha1.HostPhase `json:"phase"`
	Acquisition struct {
		State   string `json:"state"`
		Message string `json:"message"`
		Arrival string `json:"arrival"`
	} `json:"acquisition"`
	Login         *apiserver.HostLogin `json:"login"`
	LastOperation *struct {
		ID    string `json:"id"`
		State string `json:"state"`
	} `json:"lastOperation"`
}

// TestServeLogins: in the running dev server the hosts of existing-demo wait
// for a login; with a wrong password the acquisition fails, with the
// printed one it goes through, and with the key too. The passwords and the
// key are in no answer, not in meshi's log and not in the audit log.
func TestServeLogins(t *testing.T) {
	d := startDevserver(t)
	b := newBrowser(t, d.base)
	b.token = d.cfg.token
	var answers strings.Builder
	ask := func(method, path string, body, into any, want int) {
		t.Helper()
		code, _, out := b.do(method, path, body)
		answers.WriteString(out)
		if code != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, code, out, want)
		}
		if into != nil {
			if err := json.Unmarshal([]byte(out), into); err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
		}
	}
	pem, err := os.ReadFile(d.ssh.keyFile)
	if err != nil {
		t.Fatal(err)
	}
	const wrong = "Wrong-lantern-2026"
	secretValues := []string{wrong, strings.Split(string(pem), "\n")[1]}
	for _, srv := range existingServers() {
		name := fmt.Sprintf("%s-%d", existingAccount, srv.number)
		path := "/api/v1/hosts/" + namespace + "/" + name
		secretValues = append(secretValues, srv.password)
		// is waits for a state of the host's acquisition, and that no
		// operation runs; the last one is id, unless that is empty.
		is := func(state, id string) (h hostDetail) {
			t.Helper()
			waitFor(t, srv.name, time.Minute, func() error {
				h = hostDetail{}
				ask(http.MethodGet, path, nil, &h, http.StatusOK)
				op := h.LastOperation
				if h.Acquisition.State != state || op == nil || op.State == "Pending" || op.State == "Running" || id != "" && op.ID != id {
					return fmt.Errorf("%+v, last operation %+v, want %s", h.Acquisition, h.LastOperation, state)
				}
				return nil
			})
			return h
		}
		// acquire gives the host a login, asks for an acquisition and answers
		// the operation's ID: meshi does not come on its own, as the server was
		// there before.
		acquire := func(login map[string]any) (id string) {
			t.Helper()
			ask(http.MethodPut, path+"/login", login, nil, http.StatusOK)
			var asked apiserver.OperationAnswer
			ask(http.MethodPost, path+"/actions", map[string]string{"action": v1alpha1.ActionAcquire}, &asked, http.StatusAccepted)
			if asked.Operation.ID == "" {
				t.Fatalf("acquire of %s: %+v", srv.name, asked)
			}
			return asked.Operation.ID
		}
		// The API itself, as it reads from a cache: that may have the host a moment
		// after the store does.
		waitFor(t, "the first sync of "+existingAccount, time.Minute, func() error {
			if code, _, out := b.do(http.MethodGet, path, nil); code != http.StatusOK {
				return fmt.Errorf("GET %s: %d %s", path, code, out)
			}
			return nil
		})
		if h := is("waiting", ""); h.Phase != v1alpha1.HostPending || h.Login != nil || h.Acquisition.Arrival != v1alpha1.ArrivalBefore ||
			!strings.Contains(h.Acquisition.Message, "enter this server's own login") {
			t.Errorf("%s before it has a login: %+v", srv.name, h)
		}

		var shown apiserver.HostKeyAnswer
		ask(http.MethodPost, path+"/login/host-key", map[string]int{"port": srv.port}, &shown, http.StatusOK)
		if shown.HostKey != d.ssh.hostKey(srv, srv.port) || shown.Address != srv.ipv4 || shown.Known != "" {
			t.Fatalf("the host key of %s: %+v", srv.name, shown)
		}
		login := func(auth, field, secret string) map[string]any {
			return map[string]any{"auth": auth, "user": srv.user, "port": srv.port, "hostKey": shown.HostKey, field: secret}
		}
		id := acquire(login(v1alpha1.LoginPassword, "password", wrong))
		if h := is("failed", id); !strings.Contains(h.Acquisition.Message, "the server refused the password") {
			t.Errorf("%s with a wrong password: %+v", srv.name, h)
		}
		id = acquire(login(v1alpha1.LoginPassword, "password", srv.password))
		if h := is("acquired", id); h.Login == nil || h.Login.User != srv.user || h.Login.HostKey != shown.HostKey {
			t.Errorf("%s with its password: %+v", srv.name, h)
		}
		id = acquire(login(v1alpha1.LoginKey, "sshPrivateKey", string(pem)))
		if h := is("acquired", id); h.LastOperation.State != "Succeeded" || h.Login.Auth != v1alpha1.LoginKey {
			t.Errorf("%s with the key: %+v, last operation %+v", srv.name, h, h.LastOperation)
		}
	}
	// No other server answers.
	var none apiserver.HostKeyAnswer
	ask(http.MethodPost, "/api/v1/hosts/default/robot-demo-2345601/login/host-key", map[string]int{}, &none, http.StatusOK)
	if none.HostKey != "" || none.Problem == "" {
		t.Errorf("a server without SSH shows %+v", none)
	}

	auditLog, err := os.ReadFile(d.auditLog)
	if err != nil || !strings.Contains(string(auditLog), `"loginAuth"`) {
		t.Errorf("the audit log %s: %v", d.auditLog, err)
	}
	for where, text := range map[string]string{"meshi's log": d.stderr.String(), "the audit log": string(auditLog), "an answer of the API": answers.String()} {
		for i, v := range secretValues {
			if strings.Contains(text, v) {
				t.Errorf("secret %d is in %s", i, where)
			}
		}
	}
}
