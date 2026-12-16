// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package fakehetzner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/provider"
)

// cloudProvider serves c and builds ump's Cloud provider against it.
func cloudProvider(t *testing.T, c *Cloud, token string) provider.Provider {
	t.Helper()
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	p, err := provider.Build("hetzner-cloud", "project", map[string]string{"token": token, "url": srv.URL}, provider.Options{})
	if err != nil {
		t.Fatalf("building the cloud provider: %v", err)
	}
	return p
}

func TestCloudListing(t *testing.T) {
	c := NewDefaultCloud("tok")
	p := cloudProvider(t, c, "tok")
	ms, err := p.(provider.Inventory).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 8 {
		t.Fatalf("listed %d machines, want 8", len(ms))
	}
	web := machineByID(t, ms, CloudWebFSN)
	if web.Name != "web-fsn-1" || web.Kind != provider.KindCloud || web.Arch != "amd64" || web.Location != "fsn1" || web.Product != "cx22" ||
		web.Status != "running" || web.IPv4 != "198.51.100.11" || web.IPv6 != "2001:db8:c1:1::/64" || web.Labels["role"] != "web" {
		t.Errorf("web server: %+v", web)
	}
	if web.Price == nil || web.Price.Amount != 3.79 || web.Price.Currency != "EUR" || web.Price.Period != "month" {
		t.Errorf("web price: %+v", web.Price)
	}
	if m := machineByID(t, ms, CloudArm); m.Arch != "arm64" || m.Location != "hel1" {
		t.Errorf("arm server: %+v", m)
	}
	if m := machineByID(t, ms, CloudEdgeASH); m.Location != "ash" || m.Price == nil || m.Price.Amount != 16.49 {
		t.Errorf("ash server: %+v %+v", m, m.Price)
	}
	if m := machineByID(t, ms, CloudStaging); m.Status != "off" {
		t.Errorf("staging server: %+v", m)
	}
	// a server with a datacenter is placed there, and priced at the
	// datacenter's location (the prices name fsn1, not fsn1-dc14)
	if m := machineByID(t, ms, CloudDB); m.Location != "fsn1-dc14" || m.Price == nil || m.Price.Amount != 48.49 || m.Price.Currency != "EUR" {
		t.Errorf("db server: %+v %+v", m, m.Price)
	}
}

// TestCloudDatacenter: the API sends "datacenter": null today; a server
// given one has it with its location inside, as older answers had, and
// its type's prices per location.
func TestCloudDatacenter(t *testing.T) {
	c := NewDefaultCloud("tok")
	srv := httptest.NewServer(c)
	defer srv.Close()
	get := func(id int) map[string]any {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/servers/"+strconv.Itoa(id), nil)
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body struct {
			Server map[string]any `json:"server"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return body.Server
	}
	db := get(CloudDB)
	dc, ok := db["datacenter"].(map[string]any)
	if !ok || dc["name"] != "fsn1-dc14" || dc["description"] != "Falkenstein 1 virtual DC 14" {
		t.Fatalf("datacenter %#v", db["datacenter"])
	}
	if loc, _ := dc["location"].(map[string]any); loc["name"] != "fsn1" || loc["city"] != "Falkenstein" {
		t.Errorf("the datacenter's location %#v", dc["location"])
	}
	if types, _ := dc["server_types"].(map[string]any); types == nil || len(types["available"].([]any)) == 0 {
		t.Errorf("the datacenter's server types %#v", dc["server_types"])
	}
	if loc, _ := db["location"].(map[string]any); loc["name"] != "fsn1" {
		t.Errorf("location %#v", db["location"])
	}
	prices, _ := db["server_type"].(map[string]any)["prices"].([]any)
	found := false
	for _, p := range prices {
		p := p.(map[string]any)
		if p["location"] == "fsn1" && p["price_monthly"].(map[string]any)["net"] == "48.4900000000" {
			found = true
		}
	}
	if !found {
		t.Errorf("no fsn1 price among %v", prices)
	}
	if web := get(CloudWebFSN); web["datacenter"] != nil {
		t.Errorf("a server without a datacenter has %#v", web["datacenter"])
	}

	// a datacenter alone places the server at its location
	c.AddServer(CloudServer{ID: 9, Name: "edge-hel-1", Type: "cx22", Datacenter: "hel1-dc2"})
	if s, _ := c.Server(9); s.Location != "hel1" {
		t.Errorf("location from the datacenter: %q", s.Location)
	}
}

func TestCloudPagination(t *testing.T) {
	var servers []CloudServer
	for i := 1; i <= 120; i++ {
		servers = append(servers, CloudServer{ID: int64(i), Name: fmt.Sprintf("node-%03d", i), Type: "cx22", Location: "nbg1",
			IPv4: fmt.Sprintf("203.0.113.%d", i)})
	}
	c := NewCloud("tok", servers)
	p := cloudProvider(t, c, "tok")
	ms, err := p.(provider.Inventory).List(context.Background())
	if err != nil || len(ms) != 120 {
		t.Fatalf("listed %d, %v", len(ms), err)
	}
	if n := c.Requests("/servers"); n != 3 {
		t.Errorf("%d pages asked, want 3", n)
	}

	srv := httptest.NewServer(c)
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/servers?page=2", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var page struct {
		Servers []json.RawMessage `json:"servers"`
		Meta    struct {
			Pagination struct {
				Page, PerPage, LastPage, TotalEntries int
				PreviousPage                          *int `json:"previous_page"`
				NextPage                              *int `json:"next_page"`
			} `json:"pagination"`
		} `json:"meta"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	pg := page.Meta.Pagination
	if len(page.Servers) != 25 || pg.PreviousPage == nil || *pg.PreviousPage != 1 || pg.NextPage == nil || *pg.NextPage != 3 {
		t.Errorf("page 2 of 25: %d servers, %+v", len(page.Servers), pg)
	}
	if resp.Header.Get("RateLimit-Limit") != "3600" {
		t.Errorf("rate limit headers: %v", resp.Header)
	}
}

func TestCloudDescribeAndHardware(t *testing.T) {
	c := NewDefaultCloud("tok")
	p := cloudProvider(t, c, "tok")
	ctx := context.Background()
	d, err := p.(provider.Describer).Describe(ctx, provider.Machine{ID: strconv.Itoa(CloudDB)})
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]any{}
	for _, s := range d.Sections {
		for _, it := range s.Items {
			values[s.Name+"/"+it.Key] = it.Value
		}
	}
	for k, want := range map[string]any{
		"Type/name": "ccx33", "Type/cores": 8, "Type/cpu_type": "dedicated", "Image/name": "Ubuntu 24.04",
		"Location/city": "Falkenstein", "Location/location": "fsn1", "Location/datacenter": "fsn1-dc14", "Protection/delete": true,
		"Server/primary_disk": provider.DecimalBytes(240_000_000_000), "Type/disk": provider.DecimalBytes(240_000_000_000),
	} {
		if got := values[k]; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s = %#v, want %#v", k, got, want)
		}
	}
	hw, err := p.(provider.HardwareReporter).Hardware(ctx, provider.Machine{ID: strconv.Itoa(CloudArm)})
	if err != nil {
		t.Fatal(err)
	}
	if hw.Source != provider.HardwareFromAPI || hw.Arch != "arm64" || hw.CPU.Cores != 4 || hw.CPU.Type != "shared" || hw.Memory != 8<<30 ||
		len(hw.Disks) != 1 || hw.Disks[0].Size != 80e9 || hw.Disks[0].Type != "nvme" {
		t.Errorf("cax21 hardware: %+v", hw)
	}
}

func TestCloudPowerActions(t *testing.T) {
	c := NewDefaultCloud("tok")
	c.SetActionDuration(0)
	p := cloudProvider(t, c, "tok")
	pw := p.(provider.Power)
	ctx := context.Background()
	m := provider.Machine{ID: strconv.Itoa(CloudWebNBG)}
	if err := pw.PowerOff(ctx, m, false); err != nil {
		t.Fatal(err)
	}
	if s, err := pw.PowerState(ctx, m); err != nil || s != provider.PowerOff {
		t.Errorf("after shutdown: %s, %v", s, err)
	}
	if err := pw.PowerOn(ctx, m); err != nil {
		t.Fatal(err)
	}
	if s, _ := c.Server(CloudWebNBG); s.Status != "running" {
		t.Errorf("after poweron: %q", s.Status)
	}
	for _, mode := range []provider.RebootMode{provider.RebootSoft, provider.RebootHard, provider.RebootPowerCycle} {
		if err := pw.Reboot(ctx, m, mode); err != nil {
			t.Errorf("reboot %s: %v", mode, err)
		}
	}
	if err := pw.PowerOff(ctx, m, true); err != nil {
		t.Fatal(err)
	}
	if s, _ := c.Server(CloudWebNBG); s.Status != "off" {
		t.Errorf("after poweroff: %q", s.Status)
	}

	c.FailNextAction(CloudWebNBG, "action_failed", "server could not be started")
	err := pw.PowerOn(ctx, m)
	var apiErr *provider.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "action_failed" {
		t.Errorf("failed action: %v", err)
	}
	if s, _ := c.Server(CloudWebNBG); s.Status != "off" {
		t.Errorf("a failed poweron changed the status to %q", s.Status)
	}
}

func TestCloudActionsRun(t *testing.T) {
	c := NewDefaultCloud("tok")
	c.SetActionDuration(300 * time.Millisecond)
	p := cloudProvider(t, c, "tok")
	m := provider.Machine{ID: strconv.Itoa(CloudAPI)}
	start := time.Now()
	if err := p.(provider.Power).PowerOff(context.Background(), m, false); err != nil {
		t.Fatal(err)
	}
	// ump polls the action until it succeeded
	if n := c.Requests("/servers/actions/9000001"); n < 1 || time.Since(start) < 300*time.Millisecond {
		t.Errorf("action polled %d times after %s", n, time.Since(start))
	}
	if s, _ := c.Server(CloudAPI); s.Status != "off" {
		t.Errorf("status %q", s.Status)
	}
}

// TestCloudReadToken: a token made with Read permission lists and reads,
// and Hetzner Cloud refuses its writes with 403 forbidden; the full
// token still works.
func TestCloudReadToken(t *testing.T) {
	c := NewDefaultCloud("tok")
	c.SetActionDuration(0)
	c.SetReadToken("read-tok")
	ctx := context.Background()
	m := provider.Machine{ID: strconv.Itoa(CloudWebFSN), IPv4: "198.51.100.11"}

	p := cloudProvider(t, c, "read-tok")
	if ms, err := p.(provider.Inventory).List(ctx); err != nil || len(ms) != 8 {
		t.Fatalf("listing with the Read token: %d machines, %v", len(ms), err)
	}
	rd := p.(provider.ReverseDNS)
	if ptrs, err := rd.PTRs(ctx, m); err != nil || len(ptrs) == 0 {
		t.Errorf("PTRs with the Read token: %+v %v", ptrs, err)
	}
	err := rd.SetPTR(ctx, m, netip.MustParseAddr("198.51.100.11"), "other.example.net")
	var apiErr *provider.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden || apiErr.Code != "forbidden" {
		t.Fatalf("SetPTR with the Read token: %v", err)
	}
	if s, _ := c.Server(CloudWebFSN); s.PTRv4 != "web-fsn-1.example.net" {
		t.Errorf("the refused write changed the entry: %q", s.PTRv4)
	}
	if err := p.(provider.Power).PowerOff(ctx, m, false); err == nil {
		t.Error("power off with the Read token went through")
	}

	full := cloudProvider(t, c, "tok")
	if err := full.(provider.ReverseDNS).SetPTR(ctx, m, netip.MustParseAddr("198.51.100.11"), "other.example.net"); err != nil {
		t.Fatalf("SetPTR with the full token: %v", err)
	}
	if s, _ := c.Server(CloudWebFSN); s.PTRv4 != "other.example.net" {
		t.Errorf("PTRv4 %q", s.PTRv4)
	}
	if _, err := cloudProvider(t, c, "wrong").(provider.Inventory).List(ctx); err == nil {
		t.Error("an unknown token listed")
	}
}

func TestCloudRescueRDNSRename(t *testing.T) {
	c := NewDefaultCloud("tok")
	c.SetActionDuration(0)
	p := cloudProvider(t, c, "tok")
	ctx := context.Background()
	m := provider.Machine{ID: strconv.Itoa(CloudWebFSN), IPv4: "198.51.100.11"}

	rs := p.(provider.Rescue)
	key := testKey(t)
	info, err := rs.EnableRescue(ctx, m, provider.RescueOptions{Keys: []provider.PublicKey{key}})
	if err != nil || info.Password == "" || info.Address != "198.51.100.11" {
		t.Fatalf("rescue: %+v, %v", info, err)
	}
	// the key is registered once and found again by its fingerprint
	if _, err := rs.EnableRescue(ctx, m, provider.RescueOptions{Keys: []provider.PublicKey{key}}); err != nil {
		t.Fatal(err)
	}
	if on, err := rs.RescueEnabled(ctx, m); err != nil || !on {
		t.Errorf("rescue enabled: %v %v", on, err)
	}
	if err := rs.DisableRescue(ctx, m); err != nil {
		t.Fatal(err)
	}
	if s, _ := c.Server(CloudWebFSN); s.RescueEnabled {
		t.Error("rescue still enabled")
	}

	rd := p.(provider.ReverseDNS)
	ptrs, err := rd.PTRs(ctx, m)
	if err != nil || len(ptrs) != 2 || ptrs[0].Name != "web-fsn-1.example.net" {
		t.Errorf("PTRs: %+v %v", ptrs, err)
	}
	if err := rd.SetPTR(ctx, m, netip.MustParseAddr("2001:db8:c1:1::2"), "api.example.net"); err != nil {
		t.Fatal(err)
	}
	if s, _ := c.Server(CloudWebFSN); s.PTRv6["2001:db8:c1:1::2"] != "api.example.net" {
		t.Errorf("PTRv6 %v", s.PTRv6)
	}

	got, err := p.(provider.Renamer).Rename(ctx, m, "web-fsn-01")
	if err != nil || got.Name != "web-fsn-01" {
		t.Errorf("rename: %+v %v", got, err)
	}
	if _, err := p.(provider.Renamer).Rename(ctx, m, "web-nbg-1"); err == nil {
		t.Error("a duplicate name was accepted")
	}
}

func TestCloudFailures(t *testing.T) {
	c := NewDefaultCloud("tok")
	inv := cloudProvider(t, c, "tok").(provider.Inventory)
	ctx := context.Background()
	c.RateLimit("/servers", 1)
	_, err := inv.List(ctx)
	var apiErr *provider.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests || apiErr.Code != "rate_limit_exceeded" {
		t.Errorf("rate limit: %v", err)
	}
	if _, err := inv.List(ctx); err != nil {
		t.Errorf("after the rate limit: %v", err)
	}
	c.ServerError("", 0)
	if _, err := inv.List(ctx); !errors.As(err, &apiErr) || apiErr.Status != http.StatusInternalServerError {
		t.Errorf("server error: %v", err)
	}
	c.ClearFailures()

	bad := cloudProvider(t, c, "nope").(provider.Inventory)
	if _, err := bad.List(ctx); !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized || apiErr.Code != "unauthorized" {
		t.Errorf("bad token: %v", err)
	}
	c.SetToken("nope")
	if _, err := bad.List(ctx); err != nil {
		t.Errorf("new token: %v", err)
	}

	_, err = cloudProvider(t, c, "nope").(provider.Describer).Describe(ctx, provider.Machine{ID: "1"})
	if !provider.IsNotFound(err) {
		t.Errorf("unknown server: %v", err)
	}
}

func TestCloudMutators(t *testing.T) {
	c := NewCloud("tok", nil)
	c.AddServer(CloudServer{ID: 5, Name: "x", Type: "zz99", Location: "fsn1"})
	s, ok := c.Server(5)
	if !ok || s.Status != "running" || s.Created.IsZero() {
		t.Errorf("defaults: %+v", s)
	}
	if err := c.SetPower(5, false); err != nil {
		t.Fatal(err)
	}
	if s, _ := c.Server(5); s.Status != "off" {
		t.Errorf("SetPower: %q", s.Status)
	}
	if err := c.SetPower(6, true); err == nil {
		t.Error("SetPower of an unknown server")
	}
	ms, err := cloudProvider(t, c, "tok").(provider.Inventory).List(context.Background())
	if err != nil || len(ms) != 1 || ms[0].Product != "zz99" || ms[0].Price != nil {
		t.Errorf("unknown type: %+v %v", ms, err)
	}
	if !c.RemoveServer(5) || c.RemoveServer(5) || len(c.Servers()) != 0 {
		t.Error("remove")
	}
	if len(CloudServerTypes()) < 10 {
		t.Error("server types")
	}
}

// TestCloudActionAcceptedThenRateLimited: the fake accepts the action and
// refuses the polls for the rate limit; ump says the action was accepted
// (provider.ErrActionAccepted), and it was sent once.
func TestCloudActionAcceptedThenRateLimited(t *testing.T) {
	c := NewDefaultCloud("tok")
	c.SetActionDuration(time.Minute)
	c.RateLimit("/servers/actions/*", 0)
	p := cloudProvider(t, c, "tok")
	err := p.(provider.Power).Reboot(context.Background(), provider.Machine{ID: strconv.Itoa(CloudAPI)}, provider.RebootSoft)
	var apiErr *provider.APIError
	if !errors.Is(err, provider.ErrActionAccepted) || errors.As(err, &apiErr) {
		t.Errorf("reboot: %v", err)
	}
	if n := c.Requests("/servers/" + strconv.Itoa(CloudAPI) + "/actions/reboot"); n != 1 {
		t.Errorf("%d reboots sent", n)
	}
}
