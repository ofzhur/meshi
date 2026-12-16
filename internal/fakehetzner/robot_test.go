// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package fakehetzner

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/ump/pkg/provider"
	_ "github.com/ofzhur/ump/pkg/provider/all"
)

// robotProvider serves r and builds ump's Robot provider against it.
func robotProvider(t *testing.T, r *Robot, login, password string) provider.Provider {
	t.Helper()
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	p, err := provider.Build("hetzner-robot", "main", map[string]string{"login": login, "password": password, "url": srv.URL}, provider.Options{})
	if err != nil {
		t.Fatalf("building the robot provider: %v", err)
	}
	return p
}

func machineByID(t *testing.T, ms []provider.Machine, id int) provider.Machine {
	t.Helper()
	for _, m := range ms {
		if m.ID == strconv.Itoa(id) {
			return m
		}
	}
	t.Fatalf("no machine %d in the listing", id)
	return provider.Machine{}
}

func TestRobotListing(t *testing.T) {
	r := NewDefaultRobot("#ws+test", "secret")
	p := robotProvider(t, r, "#ws+test", "secret")
	ms, err := p.(provider.Inventory).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 10 {
		t.Fatalf("listed %d machines, want 10", len(ms))
	}
	want := provider.Machine{Provider: "hetzner-robot", Account: "main", ID: "2345601", Name: "fsn-worker-01", Kind: provider.KindBareMetal,
		IPv4: "192.0.2.11", IPv6: "2001:db8:10:1::/64", Location: "fsn1-dc14", Product: "AX41-NVMe", Status: "running"}
	if got := machineByID(t, ms, RobotWorker1); !reflect.DeepEqual(got, want) {
		t.Errorf("worker:\n got %+v\nwant %+v", got, want)
	}
	for id, status := range map[int]string{RobotBuild: "off", RobotLegacy: "cancelled", RobotAuction: "running", RobotArm: "running"} {
		if got := machineByID(t, ms, id).Status; got != status {
			t.Errorf("server %d: status %q, want %q", id, got, status)
		}
	}
	if m := machineByID(t, ms, RobotArm); m.Arch != "arm64" || m.Location != "fsn1-dc14" {
		t.Errorf("arm server: %+v", m)
	}
	if m := machineByID(t, ms, RobotDB); m.IPv4 != "192.0.2.21" || m.Location != "nbg1-dc3" {
		t.Errorf("db server: %+v", m)
	}
	// one listing, one power state per ready server that is not cancelled
	if n := r.Requests("/server"); n != 1 {
		t.Errorf("%d listings, want 1", n)
	}
	if n := r.Requests("/reset/2345609"); n != 0 {
		t.Errorf("the cancelled server's power was asked %d times", n)
	}
	if n := r.TotalRequests(); n != 10 {
		t.Errorf("%d requests, want 10", n)
	}
}

func TestRobotEmptyAndAuth(t *testing.T) {
	r := NewRobot("#ws+test", "secret", nil, nil)
	p := robotProvider(t, r, "#ws+test", "secret")
	if ms, err := p.(provider.Inventory).List(context.Background()); err != nil || len(ms) != 0 {
		t.Errorf("empty account: %v, %v", ms, err)
	}
	bad := robotProvider(t, r, "#ws+test", "wrong")
	_, err := bad.(provider.Inventory).List(context.Background())
	var apiErr *provider.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized || apiErr.Code != "UNAUTHORIZED" {
		t.Errorf("bad password: %v", err)
	}
}

func TestRobotDescribeAndHardware(t *testing.T) {
	r := NewDefaultRobot("u", "p")
	p := robotProvider(t, r, "u", "p")
	ctx := context.Background()
	d, err := p.(provider.Describer).Describe(ctx, provider.Machine{ID: strconv.Itoa(RobotDB)})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	values := map[string]any{}
	for _, s := range d.Sections {
		names = append(names, s.Name)
		for _, it := range s.Items {
			values[s.Name+"/"+it.Key] = it.Value
		}
	}
	if strings.Join(names, ",") != "Contract,Hardware,Addresses,Features,Power,Rescue" {
		t.Errorf("sections %v", names)
	}
	for k, want := range map[string]any{
		"Contract/product": "AX102", "Contract/datacenter": "NBG1-DC3", "Hardware/cpu": "AMD Ryzen 9 7950X3D", "Hardware/cores": 16,
		"Addresses/additional_ips": []string{"203.0.113.21"}, "Addresses/subnets": []string{"2001:db8:10:3::/64", "203.0.113.32/29"},
		"Power/state": "running", "Rescue/active": false, "Features/wol": true,
	} {
		if got := values[k]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", k, got, want)
		}
	}

	hr := p.(provider.HardwareReporter)
	hw, err := hr.Hardware(ctx, provider.Machine{ID: strconv.Itoa(RobotWorker1), Product: "AX41-NVMe"})
	if err != nil {
		t.Fatal(err)
	}
	if hw.Source != provider.HardwareFromCatalog || hw.CPU.Model != "AMD Ryzen 5 3600" || hw.CPU.Cores != 6 || hw.Memory != 64<<30 ||
		len(hw.Disks) != 2 || hw.Disks[0].Type != "nvme" || hw.Disks[0].Size != 512e9 || hw.Arch != "amd64" {
		t.Errorf("AX41-NVMe hardware: %+v", hw)
	}
	hw, err = hr.Hardware(ctx, provider.Machine{ID: strconv.Itoa(RobotStorage), Product: "SX65"})
	if err != nil || len(hw.Disks) != 6 || hw.Disks[5].Type != "hdd" || hw.Disks[5].Size != 22e12 {
		t.Errorf("SX65 hardware: %+v, %v", hw, err)
	}
	hw, err = hr.Hardware(ctx, provider.Machine{ID: strconv.Itoa(RobotArm), Product: "RX170"})
	if err != nil || hw.Arch != "arm64" || hw.CPU.Cores != 80 {
		t.Errorf("RX170 hardware: %+v, %v", hw, err)
	}
	if _, err := hr.Hardware(ctx, provider.Machine{ID: strconv.Itoa(RobotAuction), Product: "SB"}); !errors.Is(err, provider.ErrHardwareUnknown) {
		t.Errorf("auction server: %v, want ErrHardwareUnknown", err)
	}
	if n := r.Requests("/order/server/product"); n != 1 {
		t.Errorf("catalog asked %d times, want 1", n)
	}
}

func TestRobotPower(t *testing.T) {
	r := NewDefaultRobot("u", "p")
	p := robotProvider(t, r, "u", "p")
	pw := p.(provider.Power)
	ctx := context.Background()
	m := provider.Machine{ID: strconv.Itoa(RobotWorker1)}
	state := func() provider.PowerState {
		t.Helper()
		s, err := pw.PowerState(ctx, m)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := state(); s != provider.PowerOn {
		t.Fatalf("power %s, want on", s)
	}
	if err := pw.PowerOff(ctx, m, false); err != nil {
		t.Fatal(err)
	}
	if s := state(); s != provider.PowerOff {
		t.Errorf("after power-off: %s", s)
	}
	if err := pw.PowerOn(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := pw.Reboot(ctx, m, provider.RebootSoft); err != nil {
		t.Fatal(err)
	}
	if err := pw.Reboot(ctx, m, provider.RebootHard); err != nil {
		t.Fatal(err)
	}
	if err := pw.PowerOff(ctx, m, true); err != nil {
		t.Fatal(err)
	}
	if s := state(); s != provider.PowerOff {
		t.Errorf("after hard power-off: %s", s)
	}
	// a reset of a server that is off switches it on
	if err := pw.Reboot(ctx, m, provider.RebootHard); err != nil {
		t.Fatal(err)
	}
	if got, want := r.Resets(RobotWorker1), []string{"power", "power", "sw", "hw", "power_long", "power"}; !reflect.DeepEqual(got, want) {
		t.Errorf("resets %v, want %v", got, want)
	}
	if s, _ := r.Server(RobotWorker1); s.Power != "running" {
		t.Errorf("fake power %q", s.Power)
	}
	if err := r.SetPower(RobotWorker1, false); err != nil || state() != provider.PowerOff {
		t.Errorf("SetPower: %v", err)
	}
	if err := r.SetPower(1, true); err == nil {
		t.Error("SetPower of an unknown server went through")
	}
}

func testKey(t *testing.T) provider.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return provider.PublicKey{Name: "meshi-test", Data: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " test", Fingerprint: ssh.FingerprintLegacyMD5(sp)}
}

func TestRobotRescueRDNSRename(t *testing.T) {
	r := NewDefaultRobot("u", "p")
	p := robotProvider(t, r, "u", "p")
	ctx := context.Background()
	m := provider.Machine{ID: strconv.Itoa(RobotWorker2), IPv4: "192.0.2.12"}

	rs := p.(provider.Rescue)
	info, err := rs.EnableRescue(ctx, m, provider.RescueOptions{Keys: []provider.PublicKey{testKey(t)}})
	if err != nil {
		t.Fatal(err)
	}
	if info.Address != "192.0.2.12" || info.Password != "" || len(info.HostKeys) != 1 || !r.RescueActive(RobotWorker2) {
		t.Errorf("rescue: %+v", info)
	}
	if on, err := rs.RescueEnabled(ctx, m); err != nil || !on {
		t.Errorf("rescue enabled: %v, %v", on, err)
	}
	if err := rs.DisableRescue(ctx, m); err != nil || r.RescueActive(RobotWorker2) {
		t.Errorf("disable rescue: %v", err)
	}

	rd := p.(provider.ReverseDNS)
	if _, err := p.(provider.Inventory).List(ctx); err != nil {
		t.Fatal(err)
	}
	ptrs, err := rd.PTRs(ctx, m)
	if err != nil || len(ptrs) != 1 || ptrs[0].Name != "fsn-worker-02.example.net" {
		t.Errorf("PTRs: %+v, %v", ptrs, err)
	}
	v6 := netip.MustParseAddr("2001:db8:10:2::1")
	for _, name := range []string{"one.example.net", "two.example.net"} { // created, then changed
		if err := rd.SetPTR(ctx, m, v6, name); err != nil {
			t.Fatalf("SetPTR %s: %v", name, err)
		}
	}
	ptrs, _ = rd.PTRs(ctx, m)
	if len(ptrs) != 2 || ptrs[1].Name != "two.example.net" {
		t.Errorf("PTRs after set: %+v", ptrs)
	}
	if ptr, ok := r.PTR("2001:db8:10:2::1"); !ok || ptr != "two.example.net" {
		t.Errorf("the fake's entry %q, %v", ptr, ok)
	}
	if err := rd.SetPTR(ctx, m, v6, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.PTR("2001:db8:10:2::1"); ok {
		t.Error("the removed entry is still there")
	}
	if err := rd.SetPTR(ctx, m, netip.MustParseAddr("192.0.2.99"), "x.example.net"); err == nil {
		t.Error("PTR of a foreign address accepted")
	}

	got, err := p.(provider.Renamer).Rename(ctx, m, "fsn-worker-02b")
	if err != nil || got.Name != "fsn-worker-02b" {
		t.Errorf("rename: %+v, %v", got, err)
	}
	if s, _ := r.Server(RobotWorker2); s.Name != "fsn-worker-02b" {
		t.Errorf("fake name %q", s.Name)
	}
}

func TestRobotFailures(t *testing.T) {
	r := NewDefaultRobot("u", "p")
	p := robotProvider(t, r, "u", "p")
	inv := p.(provider.Inventory)
	ctx := context.Background()

	r.RateLimit("/server", 1)
	_, err := inv.List(ctx)
	var apiErr *provider.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "RATE_LIMIT_EXCEEDED" || apiErr.Status != http.StatusForbidden {
		t.Errorf("rate limited listing: %v", err)
	}
	if _, err := inv.List(ctx); err != nil {
		t.Errorf("the failure was to answer once: %v", err)
	}

	r.ServerError("/server", 0)
	for i := 0; i < 2; i++ {
		if _, err := inv.List(ctx); !errors.As(err, &apiErr) || apiErr.Status != http.StatusInternalServerError || apiErr.Code != "INTERNAL_ERROR" {
			t.Errorf("server error %d: %v", i, err)
		}
	}
	r.ClearFailures()

	r.Fail(Failure{Method: http.MethodPost, Path: "/reset/*", Status: http.StatusConflict, Code: "RESET_MANUAL_ACTIVE"})
	err = p.(provider.Power).PowerOff(ctx, provider.Machine{ID: strconv.Itoa(RobotWorker1)}, false)
	if !errors.As(err, &apiErr) || apiErr.Code != "RESET_MANUAL_ACTIVE" {
		t.Errorf("injected reset failure: %v", err)
	}
	r.ClearFailures()
	r.ResetRequests()
	if r.TotalRequests() != 0 {
		t.Error("counters not reset")
	}
}

func TestRobotRaw(t *testing.T) {
	r := NewDefaultRobot("u", "p")
	srv := httptest.NewServer(r)
	defer srv.Close()
	do := func(method, path string, form url.Values) (int, map[string]any) {
		t.Helper()
		var body *strings.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		} else {
			body = strings.NewReader("")
		}
		req, _ := http.NewRequest(method, srv.URL+path, body)
		req.SetBasicAuth("u", "p")
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	errCode := func(out map[string]any) string {
		e, _ := out["error"].(map[string]any)
		c, _ := e["code"].(string)
		return c
	}
	if status, out := do(http.MethodGet, "/server/1", nil); status != http.StatusNotFound || errCode(out) != "SERVER_NOT_FOUND" {
		t.Errorf("unknown server: %d %v", status, out)
	}
	if status, out := do(http.MethodGet, "/nothing", nil); status != http.StatusNotFound || errCode(out) != "NOT_FOUND" {
		t.Errorf("unknown path: %d %v", status, out)
	}
	if status, _ := do(http.MethodDelete, "/server", nil); status != http.StatusMethodNotAllowed {
		t.Errorf("DELETE /server: %d", status)
	}
	if status, out := do(http.MethodPost, "/reset/2345601", url.Values{"type": {"bogus"}}); status != http.StatusBadRequest || errCode(out) != "INVALID_INPUT" {
		t.Errorf("bad reset type: %d %v", status, out)
	}
	if status, out := do(http.MethodGet, "/firewall/2345603", nil); status != http.StatusOK || out["firewall"].(map[string]any)["status"] != "active" {
		t.Errorf("firewall: %d %v", status, out)
	}
	r.RateLimit("", 1)
	if status, out := do(http.MethodGet, "/server", nil); status != http.StatusForbidden || out["error"].(map[string]any)["max_request"] != float64(200) {
		t.Errorf("rate limit: %d %v", status, out)
	}
}

func TestRobotMutators(t *testing.T) {
	r := NewRobot("u", "p", nil, nil)
	r.AddServer(RobotServer{Number: 7, Name: "x", Product: "AX41-NVMe", DC: "FSN1-DC14", IPv4: "192.0.2.7"})
	s, ok := r.Server(7)
	if !ok || s.Status != "ready" || s.Power != "running" || s.Traffic != "unlimited" || len(s.ResetTypes) != 5 {
		t.Errorf("defaults: %+v", s)
	}
	if len(r.Servers()) != 1 || !r.RemoveServer(7) || r.RemoveServer(7) || len(r.Servers()) != 0 {
		t.Error("add and remove")
	}
	r.SetCredentials("a", "b")
	r.SetCatalog([]RobotProduct{{ID: "AX41-NVMe"}})
	p := robotProvider(t, r, "a", "b")
	if _, err := p.(provider.Inventory).List(context.Background()); err != nil {
		t.Errorf("new credentials: %v", err)
	}
}
