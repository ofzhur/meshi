// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/manager"
)

// ordered is what the project of new-servers-demo answers to an order.
type ordered struct {
	Server struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"server"`
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
}

// orderAt orders a server as the banner says it.
func orderAt(t *testing.T, url, token, body string) (int, ordered) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url+"/servers", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	var got ordered
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("%d %s: %v", resp.StatusCode, b, err)
	}
	return resp.StatusCode, got
}

// TestArrivalsOrder: each order adds one server with a name and addresses of its own,
// for whoever has the token.
func TestArrivalsOrder(t *testing.T) {
	a := newArrivals()
	srv := httptest.NewServer(a)
	defer srv.Close()
	documentation, names := netip.MustParsePrefix("192.0.2.0/24"), map[string]bool{}
	taken := map[string]bool{}
	for _, s := range append(append(existingServers(), takeoverServers()...), rescueServers()...) {
		taken[s.ipv4] = true
	}
	for i := range arrivalOrders {
		body := `{}`
		if i == 0 {
			body = `{"name": "app-01"}`
		}
		if code, got := orderAt(t, srv.URL, ArrivalToken, body); code != http.StatusCreated || got.Server.ID != int64(arrivalFirst+1+i) || got.Server.Name == "" {
			t.Fatalf("order %d: %d %+v", i, code, got)
		}
	}
	for _, s := range a.Servers() {
		if addr, err := netip.ParseAddr(s.IPv4); err != nil || !documentation.Contains(addr) || taken[s.IPv4] || names[s.Name] {
			t.Errorf("%s has the address %s", s.Name, s.IPv4)
		}
		taken[s.IPv4], names[s.Name] = true, true
	}
	if len(names) != arrivalOrders+1 || !names["app-01"] {
		t.Errorf("the project has %v", names)
	}
	if code, got := orderAt(t, srv.URL, ArrivalToken, `{}`); code != http.StatusUnprocessableEntity || !strings.Contains(got.Error.Message, "start it again") {
		t.Errorf("one too many: %d %+v", code, got)
	}
	if code, got := orderAt(t, srv.URL, ArrivalToken, `nothing`); code != http.StatusBadRequest || got.Error.Message == "" {
		t.Errorf("no JSON: %d %+v", code, got)
	}
	if code, _ := orderAt(t, srv.URL, CloudToken, `{}`); code != http.StatusUnauthorized {
		t.Errorf("with another token: %d", code)
	}
}

// TestArrivalsBeside: at the address of the shared fake Cloud, whoever has the token of
// the project that takes orders has that, and everybody else the other. A server that is
// ordered there lets in the keys that the project has.
func TestArrivalsBeside(t *testing.T) {
	dir := t.TempDir()
	sshd, err := startSSH(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sshd.close() }()
	a := newArrivals()
	seeded, _ := newKey(t)
	added, signer := newKey(t)
	a.answersAt(sshd, seeded)
	srv := httptest.NewServer(a.beside(fakehetzner.NewDefaultCloud(CloudToken)))
	defer srv.Close()
	ask := func(method, path, token, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, out := ask(http.MethodGet, "/servers", ArrivalToken, ""); code != http.StatusOK || !strings.Contains(out, "app-old-01") {
		t.Errorf("with the project's token: %d %s", code, out)
	}
	if code, out := ask(http.MethodGet, "/servers", CloudToken, ""); code != http.StatusOK || strings.Contains(out, "app-old-01") {
		t.Errorf("with the other's: %d %s", code, out)
	}
	if code, _ := ask(http.MethodGet, "/servers", "none", ""); code != http.StatusUnauthorized {
		t.Errorf("with no token: %d", code)
	}
	key, err := json.Marshal(map[string]string{"name": "meshi-default-mine", "public_key": string(ssh.MarshalAuthorizedKey(added))})
	if err != nil {
		t.Fatal(err)
	}
	if code, out := ask(http.MethodPost, "/ssh_keys", ArrivalToken, string(key)); code != http.StatusCreated {
		t.Fatalf("registering a key: %d %s", code, out)
	}
	code, got := orderAt(t, srv.URL, ArrivalToken, `{"name":"app-01"}`)
	if code != http.StatusCreated {
		t.Fatalf("the order: %d %+v", code, got)
	}
	conn, err := sshd.dial(t.Context(), "tcp", "192.0.2.101:22")
	if err != nil {
		t.Fatal(err)
	}
	c, _, _, err := ssh.NewClientConn(conn, "192.0.2.101:22", &ssh.ClientConfig{User: "root", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: ssh.InsecureIgnoreHostKey()})
	if err != nil {
		t.Fatalf("the key of the project is not let in: %v", err)
	}
	_ = c.Close()
}

func newKey(t *testing.T) (ssh.PublicKey, ssh.Signer) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromSigner(private)
	if err != nil {
		t.Fatal(err)
	}
	return signer.PublicKey(), signer
}

func TestSeedArrivals(t *testing.T) {
	scheme, err := manager.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.MeshiAccount{}).Build()
	ctx := context.Background()
	if err := seedArrivals(ctx, c, "http://127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}
	var acct v1alpha1.MeshiAccount
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: arrivalAccount}, &acct); err != nil {
		t.Fatal(err)
	}
	var sec corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: acct.Spec.CredentialsRef.Name}, &sec); err != nil || sec.StringData["url"] != "http://127.0.0.1:1" {
		t.Errorf("its secret: %v %v", sec.StringData, err)
	}
	if !v1alpha1.AsksForNewServers(&acct) || v1alpha1.RescueSettingProblem(&acct) != "" || !acct.Spec.Inspection.RegisterKey {
		t.Errorf("acquisition %+v, inspection %+v", acct.Spec.Acquisition, acct.Spec.Inspection)
	}
	known := v1alpha1.KnownOf(&acct)
	if known == nil || known.Secret != ispclient.CredentialsOf(&sec) || known.ClosedAt == nil || time.Since(known.ClosedAt.Time) < v1alpha1.KnownClosesAfter ||
		!slices.Equal(known.IDs, []string{fmt.Sprint(arrivalFirst)}) {
		t.Errorf("meshi knows %+v", known)
	}
	if _, err := accountKey(ctx, c, arrivalAccount); err != nil {
		t.Error(err)
	}
}

// TestServeArrivals: in the running dev server a server that is ordered in the project of
// new-servers-demo comes to wait in the rescue system by itself, and one from a snapshot
// is left to a person, and runs on.
func TestServeArrivals(t *testing.T) {
	d := startDevserver(t)
	b := newBrowser(t, d.base)
	b.token = d.cfg.token
	_, rest, _ := strings.Cut(d.stdout.String(), `-d '{"name":"app-01"}' `)
	url, _, ok := strings.Cut(rest, "/servers\n")
	if !ok {
		t.Fatalf("the banner has no way to order a server:\n%s", d.stdout.String())
	}
	// every other server of the project was there before: nobody asks anything of it
	account := "/api/v1/accounts/" + namespace + "/" + arrivalAccount
	waitFor(t, "the first sync of "+arrivalAccount, time.Minute, func() error {
		code, _, out := b.do(http.MethodGet, account, nil)
		var got struct {
			Hosts       int    `json:"hosts"`
			LastSync    string `json:"lastSyncTime"`
			Acquisition struct {
				Rescue apiserver.AccountRescue `json:"rescue"`
			} `json:"acquisition"`
		}
		if code != http.StatusOK || json.Unmarshal([]byte(out), &got) != nil || got.Hosts != 1 || got.LastSync == "" {
			return fmt.Errorf("%d %s", code, out)
		}
		if r := got.Acquisition.Rescue; !r.NewServers || r.NewSince == nil || r.NewProblem != "" {
			t.Errorf("its card says %+v", r)
		}
		return nil
	})

	type detail struct {
		hostDetail
		Rescue      *apiserver.HostRescue `json:"rescue"`
		Acquisition struct {
			Arrival        string `json:"arrival"`
			ArrivalMessage string `json:"arrivalMessage"`
		} `json:"acquisition"`
	}
	for _, tc := range []struct {
		body, arrival, system string
		done                  func(detail) bool
	}{
		{`{"name":"app-01"}`, string(v1alpha1.ArrivalNew), installtest.SystemRescue, func(h detail) bool {
			return h.Phase == v1alpha1.HostAvailable && h.Rescue != nil && h.Rescue.State == string(v1alpha1.WaitingReady)
		}},
		{`{"name":"app-02","image":"snapshot"}`, string(v1alpha1.ArrivalBefore), installtest.SystemRunning, func(h detail) bool { return h.Acquisition.ArrivalMessage != "" }},
	} {
		code, got := orderAt(t, url, ArrivalToken, tc.body)
		if code != http.StatusCreated {
			t.Fatalf("%s: %d %+v", tc.body, code, got)
		}
		if code, _, out := b.do(http.MethodPost, account+"/sync", nil); code != http.StatusAccepted {
			t.Fatalf("syncing: %d %s", code, out)
		}
		path := fmt.Sprintf("/api/v1/hosts/%s/%s", namespace, v1alpha1.HostName(arrivalAccount, fmt.Sprint(got.Server.ID)))
		var h detail
		waitFor(t, got.Server.Name, 4*time.Minute, func() error {
			h = detail{}
			code, _, out := b.do(http.MethodGet, path, nil)
			if code != http.StatusOK {
				return fmt.Errorf("%d %s", code, out)
			}
			if err := json.Unmarshal([]byte(out), &h); err != nil {
				return err
			}
			if !tc.done(h) {
				return errors.New(out)
			}
			return nil
		})
		srv, _ := netip.ParseAddr("192.0.2." + fmt.Sprint(100+got.Server.ID-arrivalFirst))
		m := d.ssh.machine(srv)
		if m == nil {
			t.Fatalf("nothing plays the server at %s", srv)
		}
		if h.Acquisition.Arrival != tc.arrival || m.System() != tc.system || slices.Contains(m.Effects(), "reset") {
			t.Errorf("%s: %+v, %+v, it runs %s after %q", got.Server.Name, h.Acquisition, h.Rescue, m.System(), m.Effects())
		}
	}
}
