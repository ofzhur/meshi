// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

func TestParseAmount(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want float64
		ok   bool
	}{
		{"39.00", 39, true},
		{"0.0532", 0.0532, true},
		{" 12,50 ", 12.5, true},
		{"0", 0, true},
		{"", 0, false},
		{"n/a", 0, false},
		{"NaN", 0, false},
		{"Inf", 0, false},
	} {
		got, ok := parseAmount(tt.in)
		if got != tt.want || ok != tt.ok {
			t.Errorf("parseAmount(%q) = %v, %v; want %v, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
	if p := newPrice(&v1alpha1.Price{Amount: "x", Currency: "EUR", Period: "month"}, v1alpha1.SourceProvider); p != nil {
		t.Errorf("an unreadable price is %+v, want nil", p)
	}
	if p := newPrice(nil, v1alpha1.SourceProvider); p != nil {
		t.Errorf("no price is %+v", p)
	}
}

func TestQuantityBytes(t *testing.T) {
	for in, want := range map[string]int64{"64Gi": 68719476736, "512G": 512_000_000_000, "1Ti": 1 << 40, "0": 0, "1.5Ki": 1536} {
		q := resource.MustParse(in)
		if got := quantityBytes(&q); got != want {
			t.Errorf("quantityBytes(%s) = %d, want %d", in, got, want)
		}
	}
	if quantityBytes(nil) != 0 {
		t.Error("nil is not 0")
	}
}

func TestNewAccountMessage(t *testing.T) {
	a := robotAccount()
	if got := NewAccount(a, time.Minute); got.Message != "" || !got.Ready || !got.Synced || got.SyncInterval != "1m0s" {
		t.Errorf("account %+v", got)
	}
	a.Status.Conditions = []metav1.Condition{
		condition(v1alpha1.ConditionReady, metav1.ConditionTrue, "ProviderBuilt", ""),
		condition(v1alpha1.ConditionSynced, metav1.ConditionFalse, "ListFailed", "hetzner-robot: HTTP 401"),
	}
	if got := NewAccount(a, time.Minute); got.Message != "hetzner-robot: HTTP 401" || got.Synced {
		t.Errorf("message %q", got.Message)
	}
	a.Spec.SyncInterval = &metav1.Duration{Duration: 90 * time.Second}
	if got := NewAccount(a, time.Minute); got.SyncInterval != "1m30s" {
		t.Errorf("syncInterval %q", got.SyncInterval)
	}
}

func TestNewHostFallbacks(t *testing.T) {
	h := bareHost("default", "robot-main", "1")
	h.Labels = map[string]string{v1alpha1.LabelProvider: "hetzner-robot"}
	h.Status.Hardware = &v1alpha1.HostHardware{Source: "ssh", Arch: "arm64"}
	h.Spec.ConsumerRef = nil
	got := NewHost(h)
	if got.Provider != "hetzner-robot" || got.Arch != "arm64" || got.Hardware.MemoryBytes != 0 || got.Hardware.Disks == nil || got.Hardware.Description == nil {
		t.Errorf("host %+v hardware %+v", got, got.Hardware)
	}
	b, err := json.Marshal(got.Hardware)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"source":"ssh","arch":"arm64","cpu":{"model":"","cores":0,"threads":0,"type":""},"memoryBytes":0,"disks":[],"nics":[],"description":[],"dmi":null,"firmware":"","bmc":null,"collectedAt":null}` {
		t.Errorf("hardware JSON %s", b)
	}
}

// TestNewHardwareInspected: the facts an inspection and an acquisition
// record, as the API shows them.
func TestNewHardwareInspected(t *testing.T) {
	hw := &v1alpha1.HostHardware{
		Source: "ssh", Arch: "amd64", Firmware: "uefi",
		DMI: &v1alpha1.HostDMI{
			SystemVendor: "Supermicro", SystemProduct: "SYS-5019C-M", SystemSerial: "S1", SystemUUID: "4c4c4544-0042-3010-8051-b2c04f4e3132",
			BoardVendor: "Supermicro", BoardProduct: "X11SCM-F", BoardSerial: "B1", BIOSVendor: "American Megatrends Inc.", BIOSVersion: "2.1", BIOSDate: "03/14/2024",
		},
		BMC: &v1alpha1.HostBMC{Present: "yes", MAC: "00:00:5e:00:53:a2", IPv4: "192.0.2.10"},
		Disks: []v1alpha1.HostDisk{{
			Name: "sda", Size: resource.MustParse("480103981056"), Type: "ssd", Model: "M", Serial: "S",
			WWN: "0x5002538c40000001", FirmwareRevision: "GXT5404Q", Health: "failed", HealthMessage: "SMART overall-health: FAILED",
		}},
	}
	got := newHardware(hw)
	want := &Hardware{
		Source: "ssh", Arch: "amd64", Firmware: "uefi", NICs: []NIC{}, Description: []string{},
		DMI: &HostDMI{
			SystemVendor: "Supermicro", SystemProduct: "SYS-5019C-M", SystemSerial: "S1", SystemUUID: "4c4c4544-0042-3010-8051-b2c04f4e3132",
			BoardVendor: "Supermicro", BoardProduct: "X11SCM-F", BoardSerial: "B1", BIOSVendor: "American Megatrends Inc.", BIOSVersion: "2.1", BIOSDate: "03/14/2024",
		},
		BMC: &HostBMC{Present: "yes", MAC: "00:00:5e:00:53:a2", IPv4: "192.0.2.10"},
		Disks: []Disk{{
			Name: "sda", SizeBytes: 480103981056, Type: "ssd", Model: "M", Serial: "S",
			WWN: "0x5002538c40000001", FirmwareRevision: "GXT5404Q", Health: "failed", HealthMessage: "SMART overall-health: FAILED",
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	b, err := json.Marshal(got.Disks[0])
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"name":"sda","sizeBytes":480103981056,"type":"ssd","model":"M","serial":"S","wwn":"0x5002538c40000001","firmwareRevision":"GXT5404Q","health":"failed","healthMessage":"SMART overall-health: FAILED"}`; string(b) != want {
		t.Errorf("disk JSON %s", b)
	}
	// the API's copy is its own
	hw.DMI.SystemSerial, hw.BMC.MAC = "changed", "changed"
	if got.DMI.SystemSerial != "S1" || got.BMC.MAC != "00:00:5e:00:53:a2" {
		t.Error("the DTO shares the status's DMI or BMC")
	}
}

// TestNewHostEffectivePrice: price is spec.price where it is set, else
// the provider's; providerPrice is always the provider's.
func TestNewHostEffectivePrice(t *testing.T) {
	isp := &v1alpha1.Price{Amount: "15.90", Currency: "EUR", Period: "month"}
	for _, tt := range []struct {
		name          string
		spec          *v1alpha1.PriceSpec
		status        *v1alpha1.Price
		price, byISP  *Price
		priceAsString string
	}{
		{"neither", nil, nil, nil, nil, "null"},
		{"the ISP's", nil, isp, &Price{15.9, "EUR", "month", "provider"}, &Price{15.9, "EUR", "month", "provider"}, ""},
		{"yours on a Robot host, which has no price of the ISP", &v1alpha1.PriceSpec{Amount: "49.00", Currency: "EUR", Period: "month"}, nil,
			&Price{49, "EUR", "month", "manual"}, nil, `{"amount":49,"currency":"EUR","period":"month","source":"manual"}`},
		{"yours wins over the ISP's", &v1alpha1.PriceSpec{Amount: "12.5", Currency: "EUR", Period: "month"}, isp,
			&Price{12.5, "EUR", "month", "manual"}, &Price{15.9, "EUR", "month", "provider"}, ""},
		{"yours by the hour", &v1alpha1.PriceSpec{Amount: "0.0119", Currency: "USD", Period: "hour"}, isp,
			&Price{0.0119, "USD", "hour", "manual"}, &Price{15.9, "EUR", "month", "provider"}, ""},
		{"an ISP amount that is no number", nil, &v1alpha1.Price{Amount: "n/a", Currency: "EUR", Period: "month"}, nil, nil, ""},
	} {
		h := robotHost("1", func(h *v1alpha1.MeshiHost) {
			h.Spec.Price = tt.spec
			h.Status.Price = tt.status
		})
		got := NewHost(h)
		same := func(a, b *Price) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
		if !same(got.Price, tt.price) || !same(got.ProviderPrice, tt.byISP) {
			t.Errorf("%s: price %+v, providerPrice %+v; want %+v, %+v", tt.name, got.Price, got.ProviderPrice, tt.price, tt.byISP)
		}
		if tt.priceAsString != "" {
			b, err := json.Marshal(got.Price)
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != tt.priceAsString {
				t.Errorf("%s: price JSON %s, want %s", tt.name, b, tt.priceAsString)
			}
		}
	}
}

// TestNewHostSince: since is spec.since where it is set, else the UTC
// date of firstSeen, never createdAt.
func TestNewHostSince(t *testing.T) {
	late := time.Date(2026, 12, 1, 23, 30, 0, 0, time.FixedZone("-02:00", -2*3600))
	for _, tt := range []struct {
		name, since string
		firstSeen   *metav1.Time
		want        string
		source      string
	}{
		{"yours", "2024-03-01", mtime(t0), `"2024-03-01"`, "manual"},
		{"first seen", "", mtime(t0), `"2026-12-12"`, "firstSeen"},
		{"first seen late in the evening west of UTC: the next day in UTC", "", mtime(late), `"2026-12-02"`, "firstSeen"},
		{"neither", "", nil, "null", ""},
	} {
		h := robotHost("1", func(h *v1alpha1.MeshiHost) {
			h.Spec.Since = tt.since
			h.Status.FirstSeen = tt.firstSeen
		})
		got := NewHost(h)
		b, err := json.Marshal(got.Since)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != tt.want || got.SinceSource != tt.source {
			t.Errorf("%s: since %s %q, want %s %q", tt.name, b, got.SinceSource, tt.want, tt.source)
		}
	}
}

func TestOptionalJSON(t *testing.T) {
	var v struct {
		A Optional[string]            `json:"a"`
		B Optional[string]            `json:"b"`
		C Optional[string]            `json:"c"`
		M Optional[map[string]string] `json:"m"`
	}
	if err := strictUnmarshal([]byte(`{"a":"x","b":null,"m":{"k":"v"}}`), &v); err != nil {
		t.Fatal(err)
	}
	if !v.A.HasValue() || v.A.Value != "x" || !v.B.Set || !v.B.Null || v.B.HasValue() || v.C.Set || v.M.Value["k"] != "v" {
		t.Errorf("decoded %+v", v)
	}
	var w struct {
		I Optional[inspectionInput] `json:"i"`
	}
	if err := strictUnmarshal([]byte(`{"i":{"user":"root","bogus":1}}`), &w); err == nil {
		t.Error("an unknown field inside an Optional was accepted")
	}
}

// TestHostPendingOperation: a request the host controller has not taken
// up yet is the host's lastOperation, Pending; once the status has it,
// the status counts.
func TestHostPendingOperation(t *testing.T) {
	previous := &v1alpha1.OperationStatus{
		ID: "1111111111111111", Action: "refresh", State: v1alpha1.OperationSucceeded, RequestedBy: "meshi",
		RequestedAt: mtime(t0.Add(-time.Hour)), StartedAt: mtime(t0.Add(-time.Hour)), FinishedAt: mtime(t0.Add(-time.Hour)),
	}
	request := func(v string) func(*v1alpha1.MeshiHost) {
		return func(h *v1alpha1.MeshiHost) { h.Annotations = map[string]string{v1alpha1.AnnotationOperation: v} }
	}
	reboot := v1alpha1.OperationRequest{ID: "2222222222222222", Action: "reboot", RequestedBy: "admin", RequestedAt: t0, Force: true}.String()
	pending := &Operation{ID: "2222222222222222", Action: "reboot", State: "Pending", RequestedBy: "admin", RequestedAt: &t0}
	for _, tt := range []struct {
		name string
		last *v1alpha1.OperationStatus
		mod  func(*v1alpha1.MeshiHost)
		want *Operation
	}{
		{"no request", previous, nil, newOperation(previous)},
		{"no operation at all", nil, nil, nil},
		{"a request after another operation", previous, request(reboot), pending},
		{"a first request", nil, request(reboot), pending},
		{"taken up", &v1alpha1.OperationStatus{ID: "2222222222222222", Action: "reboot", State: v1alpha1.OperationRunning, StartedAt: mtime(t0)}, request(reboot),
			&Operation{ID: "2222222222222222", Action: "reboot", State: "Running", StartedAt: &t0}},
		{"waiting for its account", &v1alpha1.OperationStatus{ID: "2222222222222222", Action: "reboot", State: v1alpha1.OperationPending, Message: "account robot-main is paused"}, request(reboot),
			&Operation{ID: "2222222222222222", Action: "reboot", State: "Pending", Message: "account robot-main is paused"}},
		{"done, the annotation not removed yet", &v1alpha1.OperationStatus{ID: "2222222222222222", Action: "reboot", State: v1alpha1.OperationSucceeded, FinishedAt: mtime(t0)}, request(reboot),
			&Operation{ID: "2222222222222222", Action: "reboot", State: "Succeeded", FinishedAt: &t0}},
		{"a request that cannot be read", previous, request(`{"id": "3333333333333333", "action": "reinstall"}`), newOperation(previous)},
		{"malformed JSON", previous, request(`{"id": `), newOperation(previous)},
		{"empty annotation", previous, request(""), newOperation(previous)},
		{"kubectl request without a time or a note", previous, request(`{"id": "manual-1", "action": "power-on"}`),
			&Operation{ID: "manual-1", Action: "power-on", State: "Pending"}},
		{"another time zone", previous, request(`{"id": "4444444444444444", "action": "inspect", "requestedBy": "ops", "requestedAt": "2026-12-12T11:00:00+01:00"}`),
			&Operation{ID: "4444444444444444", Action: "inspect", State: "Pending", RequestedBy: "ops", RequestedAt: &t0}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := robotHost("2345678")
			h.Status.LastOperation = tt.last
			if tt.mod != nil {
				tt.mod(h)
			}
			got := NewHost(h).LastOperation
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(tt.want)
			if string(gotJSON) != string(wantJSON) {
				t.Errorf("lastOperation %s\nwant %s", gotJSON, wantJSON)
			}
			if got != nil && got.RequestedAt != nil && got.RequestedAt.Location() != time.UTC {
				t.Errorf("requestedAt %v is not UTC", got.RequestedAt)
			}
		})
	}
}

func TestPrincipalInfoOf(t *testing.T) {
	if got := principalInfoOf(nil); !reflect.DeepEqual(got, PrincipalInfo{Name: "anonymous", Kind: "Anonymous", Method: "none"}) {
		t.Errorf("nil: %+v", got)
	}
	signedIn := time.Date(2026, 12, 12, 11, 0, 0, 0, time.FixedZone("CET", 3600))
	p := &authz.Principal{
		Name: "user:alice", Kind: authz.KindUser, User: "alice", DisplayName: "Alice", Method: authz.MethodOIDC,
		Provider: "corp", Groups: []string{"ops"}, MFA: true, AuthTime: signedIn, SessionID: "s-1",
	}
	got := principalInfoOf(p)
	if got.Name != "user:alice" || got.Kind != "User" || got.User != "alice" || got.DisplayName != "Alice" || got.Method != "oidc" ||
		got.Provider != "corp" || len(got.Groups) != 1 || got.Groups[0] != "ops" || !got.MFA || got.AuthTime == nil ||
		!got.AuthTime.Equal(signedIn) || got.AuthTime.Location() != time.UTC {
		t.Errorf("principal %+v", got)
	}
	got.Groups[0] = "changed"
	if p.Groups[0] != "ops" {
		t.Error("PrincipalInfo shares the principal's groups")
	}
	// A shared token has no sign-in time.
	if got := principalInfoOf(&authz.Principal{Name: "token:viewer", Kind: authz.KindToken, Method: authz.MethodToken}); got.AuthTime != nil {
		t.Errorf("token: authTime %v", got.AuthTime)
	}
}
