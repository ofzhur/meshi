// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"encoding/json"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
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
	if p := newPrice(&v1alpha1.Price{Amount: "x", Currency: "EUR", Period: "month"}); p != nil {
		t.Errorf("an unreadable price is %+v, want nil", p)
	}
	if p := newPrice(nil); p != nil {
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
	if string(b) != `{"source":"ssh","arch":"arm64","cpu":{"model":"","cores":0,"threads":0,"type":""},"memoryBytes":0,"disks":[],"nics":[],"description":[],"collectedAt":null}` {
		t.Errorf("hardware JSON %s", b)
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
