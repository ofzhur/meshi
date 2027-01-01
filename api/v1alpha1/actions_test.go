// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"fmt"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestActionTable(t *testing.T) {
	if len(actionTable) != len(Actions) {
		t.Errorf("the table has %d actions, Actions %d", len(actionTable), len(Actions))
	}
	for _, a := range Actions {
		info, ok := LookupAction(a)
		if !ok {
			t.Errorf("%s is not in the table", a)
			continue
		}
		if info.Permission != PermissionHostsOperate && info.Permission != PermissionHostsUpdate && info.Permission != PermissionHostsInstall {
			t.Errorf("%s needs %q", a, info.Permission)
		}
		if IsPowerAction(a) && !reflect.DeepEqual(info.Capabilities, []string{CapabilityPower}) {
			t.Errorf("power action %s needs the capabilities %q", a, info.Capabilities)
		}
		if asks := a == ActionAcquireRescue || a == ActionInstall; info.Confirm != asks || info.Unclaimed != asks {
			t.Errorf("%s: confirm %v, unclaimed %v", a, info.Confirm, info.Unclaimed)
		}
	}
	if _, ok := LookupAction("format-disks"); ok {
		t.Error("an unknown action is in the table")
	}
	info, _ := LookupAction(ActionSetRDNS)
	if info.Permission != PermissionHostsUpdate || !reflect.DeepEqual(info.Capabilities, []string{CapabilityReverseDNS}) ||
		!reflect.DeepEqual(info.ParamNames(), []string{ParamIP, ParamName}) {
		t.Errorf("set-rdns: %+v", info)
	}
	// A copy: the caller cannot change the table.
	info.Params[0].Name, info.Capabilities[0] = "changed", "changed"
	if again, _ := LookupAction(ActionSetRDNS); again.Params[0].Name != ParamIP || again.Capabilities[0] != CapabilityReverseDNS {
		t.Error("LookupAction hands out the table's parameters or capabilities")
	}
	if info, _ := LookupAction(ActionAccept); info.Permission != PermissionHostsUpdate || len(info.Capabilities) != 0 ||
		!reflect.DeepEqual(info.ParamNames(), []string{ParamNote}) {
		t.Errorf("accept: %+v", info)
	}
	// Leaving a server alone needs less than releasing it, and both
	// change only the host.
	if info, _ := LookupAction(ActionHold); info.Permission != PermissionHostsUpdate || !info.HostOnly ||
		!reflect.DeepEqual(info.ParamNames(), []string{ParamNote}) || info.Params[0].Required {
		t.Errorf("hold: %+v", info)
	}
	// what happens to the disks is said when the server is released
	if info, _ := LookupAction(ActionRelease); info.Permission != PermissionHostsInstall || !info.HostOnly ||
		!reflect.DeepEqual(info.ParamNames(), []string{ParamDisks}) || info.Params[0].Required {
		t.Errorf("release: %+v", info)
	}
	// the names of all folders are an option of inspect's
	if info, _ := LookupAction(ActionInspect); info.Permission != PermissionHostsOperate ||
		!reflect.DeepEqual(info.ParamNames(), []string{ParamFolders}) || info.Params[0].Required {
		t.Errorf("inspect: %+v", info)
	}
	for _, a := range Actions {
		if info, _ := LookupAction(a); info.HostOnly != (a == ActionHold || a == ActionRelease) {
			t.Errorf("%s: HostOnly %v", a, info.HostOnly)
		}
	}
	for _, a := range []string{ActionRefresh, ActionAcquire, ActionReboot} {
		if info, _ := LookupAction(a); len(info.Params) != 0 || info.Permission != PermissionHostsOperate {
			t.Errorf("%s: %+v", a, info)
		}
	}
}

// TestAcquireRescueAction checks the table's entry of acquire-rescue: the
// one action of several steps, which needs the rescue system and the
// power, a confirmation and a host nobody claims.
func TestAcquireRescueAction(t *testing.T) {
	info, ok := LookupAction(ActionAcquireRescue)
	if !ok || !info.MultiStep() || info.Check() != nil {
		t.Fatalf("acquire-rescue: %+v, %v", info, info.Check())
	}
	if info.Permission != PermissionHostsUpdate || !reflect.DeepEqual(info.Capabilities, []string{CapabilityRescue, CapabilityPower}) ||
		!info.Confirm || !info.Unclaimed || info.Queued || !reflect.DeepEqual(info.ParamNames(), []string{ParamThen, ParamHard}) || info.Params[0].Required || info.Params[1].Required || info.Deadline != time.Hour {
		t.Errorf("acquire-rescue: %+v", info)
	}
	for _, tt := range []struct {
		name string
		got  []ActionStep
		want []ActionStep
	}{
		{"steps", info.Steps, []ActionStep{
			{"check", time.Minute}, {"arm-rescue", 2 * time.Minute}, {"shut-down", 2 * time.Minute}, {"enter-rescue", 4 * time.Minute}, {"collect", 390 * time.Second},
			{"leave-rescue", time.Minute}, {"stay", 30 * time.Second}, {"boot-back", 2 * time.Minute},
		}},
		{"cleanup steps", info.CleanupSteps, []ActionStep{{"leave-rescue", time.Minute}, {"boot-back", 2 * time.Minute}}},
	} {
		if !reflect.DeepEqual(tt.got, tt.want) {
			t.Errorf("%s: %+v, want %+v", tt.name, tt.got, tt.want)
		}
	}
	if IsPowerAction(ActionAcquireRescue) {
		t.Error("acquire-rescue is a power action, which force lets through on a claimed host")
	}
}

func TestRescueProblem(t *testing.T) {
	for _, tt := range []struct {
		name  string
		typ   ProviderType
		in    *InspectionSpec
		ipv4  string
		wants string
	}{
		{"Robot with a key", ProviderHetznerRobot, &InspectionSpec{SSHKeyRef: &SecretReference{Name: "k"}}, "192.0.2.11", ""},
		{"Cloud that trusts the first key", ProviderHetznerCloud, &InspectionSpec{SSHKeyRef: &SecretReference{Name: "k"}, PasswordToNewHostKey: true}, "192.0.2.11", ""},
		{"no SSH settings", ProviderHetznerRobot, nil, "192.0.2.11", "needs the account's SSH key"},
		{"a password only", ProviderHetznerRobot, &InspectionSpec{PasswordRef: &SecretReference{Name: "p"}}, "192.0.2.11", "a password does not open one"},
		{"Cloud", ProviderHetznerCloud, &InspectionSpec{SSHKeyRef: &SecretReference{Name: "k"}}, "192.0.2.11",
			`turn on "Trust a rescue system's first host key" in the account's settings (spec.acquisition.rescue.trustFirstHostKey)`},
		{"Cloud with a password as well", ProviderHetznerCloud, &InspectionSpec{SSHKeyRef: &SecretReference{Name: "k"}, PasswordRef: &SecretReference{Name: "p"}}, "192.0.2.11",
			`turn on "Trust a rescue system's first host key" in the account's settings (spec.acquisition.rescue.trustFirstHostKey)`},
		{"no IPv4", ProviderHetznerRobot, &InspectionSpec{SSHKeyRef: &SecretReference{Name: "k"}}, "", "needs an IPv4 address"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := &MeshiHost{}
			h.Status.Addresses.IPv4 = tt.ipv4
			got := RescueProblem(h, &MeshiAccount{Spec: MeshiAccountSpec{Type: tt.typ, Inspection: tt.in}})
			if (got == "") != (tt.wants == "") || !strings.Contains(got, tt.wants) {
				t.Errorf("RescueProblem = %q, want %q", got, tt.wants)
			}
		})
	}
}

// TestActionSteps checks the steps of the table: the actions but
// acquire-rescue, install and give-back have one step named after themselves with the limit an operation had before
// steps (10 minutes; inspect the 60 seconds of an inspection, acquire the
// 3 minutes of an acquisition, each with the 75 seconds of the look at the
// disks, accept, hold and release a minute), no deadline and no cleanup
// steps, and pass Check. Only acquire is in meshi's queue.
func TestActionSteps(t *testing.T) {
	for _, a := range Actions {
		info, _ := LookupAction(a)
		if err := info.Check(); err != nil {
			t.Errorf("%s: %v", a, err)
		}
		if a == ActionAcquireRescue || a == ActionInstall || a == ActionGiveBack {
			continue // TestAcquireRescueAction, TestInstallAction, TestGiveBackAction
		}
		want := 10 * time.Minute
		switch a {
		case ActionInspect:
			want = 135 * time.Second
		case ActionAcquire:
			want = 255 * time.Second
		case ActionAccept, ActionHold, ActionRelease:
			want = time.Minute
		}
		if info.Queued != (a == ActionAcquire) {
			t.Errorf("%s: queued %v", a, info.Queued)
		}
		if len(info.Steps) != 1 || info.Steps[0].Name != a || info.Steps[0].Timeout() != want || info.Deadline != 0 || len(info.CleanupSteps) != 0 {
			t.Errorf("%s: steps %+v, deadline %s, cleanup steps %+v", a, info.Steps, info.Deadline, info.CleanupSteps)
		}
		if s, ok := info.Step(a); !ok || s.Name != a {
			t.Errorf("%s: Step(%s) = %+v, %v", a, a, s, ok)
		}
	}
	// A copy: the caller cannot change the table.
	info, _ := LookupAction(ActionReboot)
	info.Steps[0].Name = "changed"
	if again, _ := LookupAction(ActionReboot); again.Steps[0].Name != ActionReboot {
		t.Error("LookupAction hands out the table's steps")
	}
	if got := (ActionStep{Name: "x"}).Timeout(); got != DefaultStepLimit || DefaultStepLimit != 2*time.Minute {
		t.Errorf("the default limit is %s", got)
	}
}

func TestActionInfoCheck(t *testing.T) {
	steps := func(names ...string) []ActionStep {
		var out []ActionStep
		for _, n := range names {
			out = append(out, ActionStep{Name: n})
		}
		return out
	}
	many := make([]string, MaxSteps+1)
	for i := range many {
		many[i] = fmt.Sprintf("s%d", i)
	}
	for _, tt := range []struct {
		name string
		info ActionInfo
		want string
	}{
		{"one step", ActionInfo{Steps: steps("refresh")}, ""},
		{"several steps", ActionInfo{Steps: steps("arm", "boot", "read"), CleanupSteps: steps("disarm", "boot-back"), Deadline: time.Hour}, ""},
		{"no steps", ActionInfo{}, "no steps"},
		{"no deadline", ActionInfo{Steps: steps("a", "b")}, "needs a deadline"},
		{"deadline of one step", ActionInfo{Steps: steps("a"), Deadline: time.Minute}, "has no deadline"},
		{"cleanup of one step", ActionInfo{Steps: steps("a"), CleanupSteps: steps("undo")}, "has no cleanup steps"},
		{"bad name", ActionInfo{Steps: steps("Arm", "b"), Deadline: time.Hour}, `"Arm" is no step name`},
		{"long name", ActionInfo{Steps: steps(strings.Repeat("a", MaxStepName+1), "b"), Deadline: time.Hour}, "is no step name"},
		{"twice", ActionInfo{Steps: steps("a", "a"), Deadline: time.Hour}, "step a is there twice"},
		{"bad cleanup name", ActionInfo{Steps: steps("a", "b"), CleanupSteps: steps("undo_it"), Deadline: time.Hour}, `"undo_it" is no step name`},
		{"negative limit", ActionInfo{Steps: []ActionStep{{Name: "a", Limit: -time.Second}, {Name: "b"}}, Deadline: time.Hour}, "negative limit"},
		{"too many", ActionInfo{Steps: steps(many...), Deadline: time.Hour}, "33 steps, at most 32"},
		{"too many cleanup", ActionInfo{Steps: steps("a", "b"), CleanupSteps: steps(many[:MaxCleanupSteps+1]...), Deadline: time.Hour}, "17 cleanup steps, at most 16"},
		{"host only", ActionInfo{Steps: steps("a"), HostOnly: true}, ""},
		{"host only with a capability", ActionInfo{Steps: steps("a"), HostOnly: true, Capabilities: []string{CapabilityPower}}, "needs no capability (power)"},
		{"host only in steps", ActionInfo{Steps: steps("a", "b"), Deadline: time.Hour, HostOnly: true}, "has one step"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.info.Check()
			switch {
			case tt.want == "" && err != nil:
				t.Errorf("Check: %v", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Errorf("Check: %v, want %q", err, tt.want)
			}
		})
	}
}

func TestStepsActive(t *testing.T) {
	request := OperationRequest{ID: "r1", Action: ActionReboot, RequestedAt: time.Now()}.String()
	for _, tt := range []struct {
		name          string
		op            *OperationStatus
		annotation    string
		steps, active bool
	}{
		{"nothing", nil, "", false, false},
		{"a request", nil, request, false, true},
		{"one step running", &OperationStatus{ID: "a", State: OperationRunning}, "", false, false},
		{"one step running with its request", &OperationStatus{ID: "r1", State: OperationRunning}, request, false, true},
		{"steps running", &OperationStatus{ID: "a", State: OperationRunning, Step: "arm"}, "", true, true},
		{"cleaning up", &OperationStatus{ID: "a", State: OperationRunning, Step: "disarm", Cleanup: &OperationCleanup{Reason: CleanupCancelled}}, "", true, true},
		{"steps ended", &OperationStatus{ID: "a", State: OperationFailed, Step: "disarm"}, "", false, false},
		{"steps pending", &OperationStatus{ID: "a", State: OperationPending}, "", false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := &MeshiHost{}
			h.Status.LastOperation = tt.op
			if tt.annotation != "" {
				h.Annotations = map[string]string{AnnotationOperation: tt.annotation}
			}
			if got := StepsActive(h); got != tt.steps {
				t.Errorf("StepsActive = %v, want %v", got, tt.steps)
			}
			if got := OperationActive(h); got != tt.active {
				t.Errorf("OperationActive = %v, want %v", got, tt.active)
			}
		})
	}
}

func TestCheckParams(t *testing.T) {
	long := strings.Repeat("a", MaxParamValueLength+1)
	many := map[string]string{}
	for i := range MaxParams + 1 {
		many[fmt.Sprintf("p%d", i)] = "x"
	}
	for _, tt := range []struct {
		name   string
		action string
		params map[string]string
		want   map[string]string
		errs   []string // fields, in order
		texts  []string // in the error
	}{
		{name: "no parameters", action: ActionRefresh},
		{name: "an empty map is none", action: ActionReboot, params: map[string]string{}},
		{name: "parameters of an action that takes none", action: ActionRefresh, params: map[string]string{"ip": "192.0.2.1"},
			errs: []string{"params"}, texts: []string{"refresh takes no parameters"}},
		{name: "set", action: ActionSetRDNS, params: map[string]string{"ip": "192.0.2.11", "name": "web-1.example.com."},
			want: map[string]string{"ip": "192.0.2.11", "name": "web-1.example.com"}},
		{name: "remove", action: ActionSetRDNS, params: map[string]string{"ip": "2001:DB8:10:1::1", "name": ""},
			want: map[string]string{"ip": "2001:db8:10:1::1", "name": ""}},
		{name: "IPv4-mapped", action: ActionSetRDNS, params: map[string]string{"ip": "::ffff:192.0.2.11", "name": "a.example.com"},
			want: map[string]string{"ip": "192.0.2.11", "name": "a.example.com"}},
		{name: "missing", action: ActionSetRDNS, params: map[string]string{"ip": "192.0.2.11"},
			errs: []string{"params.name"}, texts: []string{"params.name: is required"}},
		{name: "none at all", action: ActionSetRDNS,
			errs: []string{"params.ip", "params.name"}},
		{name: "unknown", action: ActionSetRDNS, params: map[string]string{"ip": "192.0.2.11", "name": "", "ttl": "60"},
			errs: []string{"params.ttl"}, texts: []string{"set-rdns takes no parameter ttl (it takes ip and name)"}},
		{name: "bad name of a parameter", action: ActionSetRDNS, params: map[string]string{"IP": "192.0.2.11", "name": ""},
			errs: []string{"params"}, texts: []string{`"IP" is no parameter name`}},
		{name: "too long", action: ActionSetRDNS, params: map[string]string{"ip": "192.0.2.11", "name": long},
			errs: []string{"params.name"}, texts: []string{"longer than 256 bytes"}},
		{name: "control characters", action: ActionSetRDNS, params: map[string]string{"ip": "192.0.2.11", "name": "a\nb.example.com"},
			errs: []string{"params.name"}, texts: []string{"without control characters"}},
		{name: "not UTF-8", action: ActionSetRDNS, params: map[string]string{"ip": "192.0.2.11", "name": "\xff.example.com"},
			errs: []string{"params.name"}},
		{name: "too many", action: ActionSetRDNS, params: many,
			errs: []string{"params"}, texts: []string{"at most 16 parameters, not 17"}},
		{name: "no address", action: ActionSetRDNS, params: map[string]string{"ip": "web-1", "name": ""},
			errs: []string{"params.ip"}, texts: []string{`"web-1" is no IP address`}},
		{name: "a prefix is no address", action: ActionSetRDNS, params: map[string]string{"ip": "2001:db8::/64", "name": ""},
			errs: []string{"params.ip"}},
		{name: "a zone", action: ActionSetRDNS, params: map[string]string{"ip": "fe80::1%eth0", "name": ""},
			errs: []string{"params.ip"}},
		{name: "both wrong", action: ActionSetRDNS, params: map[string]string{"ip": "x", "name": "x"},
			errs: []string{"params.ip", "params.name"}},
		{name: "a note, trimmed", action: ActionAccept, params: map[string]string{"note": "  checked by hand "},
			want: map[string]string{"note": "checked by hand"}},
		{name: "the longest note", action: ActionAccept, params: map[string]string{"note": long[1:]},
			want: map[string]string{"note": long[1:]}},
		{name: "a note too long", action: ActionAccept, params: map[string]string{"note": long},
			errs: []string{"params.note"}, texts: []string{"longer than 256 bytes"}},
		{name: "a blank note", action: ActionAccept, params: map[string]string{"note": " "},
			errs: []string{"params.note"}, texts: []string{"say why the host is accepted"}},
		{name: "no note", action: ActionAccept,
			errs: []string{"params.note"}, texts: []string{"is required"}},
		{name: "stay in the rescue system", action: ActionAcquireRescue, params: map[string]string{"then": "wait"},
			want: map[string]string{"then": "wait"}},
		{name: "go back", action: ActionAcquireRescue, params: map[string]string{"then": "back"},
			want: map[string]string{"then": "back"}},
		{name: "neither", action: ActionAcquireRescue, params: map[string]string{"then": "Wait"},
			errs: []string{"params.then"}, texts: []string{`"Wait" is neither wait nor back`}},
		{name: "an empty then", action: ActionAcquireRescue, params: map[string]string{"then": ""},
			errs: []string{"params.then"}, texts: []string{`"" is neither wait nor back`}},
		{name: "then of another action", action: ActionAcquire, params: map[string]string{"then": "wait"},
			errs: []string{"params"}, texts: []string{"acquire takes no parameters"}},
		{name: "a hold's note, trimmed", action: ActionHold, params: map[string]string{"note": " runs the old shop "},
			want: map[string]string{"note": "runs the old shop"}},
		{name: "a hold's longest note", action: ActionHold, params: map[string]string{"note": long[1:]},
			want: map[string]string{"note": long[1:]}},
		{name: "a hold's note too long", action: ActionHold, params: map[string]string{"note": long},
			errs: []string{"params.note"}, texts: []string{"longer than 256 bytes"}},
		{name: "a hold's note with a control character", action: ActionHold, params: map[string]string{"note": "a\x1b[31mb"},
			errs: []string{"params.note"}, texts: []string{"without control characters"}},
		{name: "a hold's blank note", action: ActionHold, params: map[string]string{"note": " "},
			want: map[string]string{"note": ""}},
		{name: "a hold without a note", action: ActionHold},
		{name: "parameters of release", action: ActionRelease, params: map[string]string{"note": "x"},
			errs: []string{"params.note"}, texts: []string{"release takes no parameter note (it takes disks)"}},
		{name: "release, asking again", action: ActionRelease, params: map[string]string{"disks": "ask"},
			want: map[string]string{"disks": "ask"}},
		{name: "release, free", action: ActionRelease, params: map[string]string{"disks": "free"},
			want: map[string]string{"disks": "free"}},
		{name: "release, something else", action: ActionRelease, params: map[string]string{"disks": "wipe"},
			errs: []string{"params.disks"}, texts: []string{"is neither ask nor free"}},
		{name: "inspect with the folders", action: ActionInspect, params: map[string]string{"folders": "true"},
			want: map[string]string{"folders": "true"}},
		{name: "inspect with folders false", action: ActionInspect, params: map[string]string{"folders": "false"},
			errs: []string{"params.folders"}},
		{name: "parameters of acquire", action: ActionAcquire, params: map[string]string{"note": "x"},
			errs: []string{"params"}, texts: []string{"acquire takes no parameters"}},
	} {
		got, problems := CheckParams(tt.action, tt.params)
		var fields []string
		for _, p := range problems {
			fields = append(fields, p.Field)
		}
		if !reflect.DeepEqual(fields, tt.errs) {
			t.Errorf("%s: problems %v, want fields %v", tt.name, problems, tt.errs)
			continue
		}
		for _, text := range tt.texts {
			if !strings.Contains(problems.Error(), text) {
				t.Errorf("%s: %q lacks %q", tt.name, problems.Error(), text)
			}
		}
		if len(tt.errs) == 0 && !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
		if len(tt.errs) > 0 && got != nil {
			t.Errorf("%s: parameters %v with problems", tt.name, got)
		}
	}
}

func TestCheckPTRName(t *testing.T) {
	label63 := strings.Repeat("a", 63)
	long := strings.Repeat(label63+".", 4) + "com" // 4*64+3 = 259
	for _, tt := range []struct {
		in, want, err string
	}{
		{in: "", want: ""},
		{in: "web-1.example.com", want: "web-1.example.com"},
		{in: "web-1.example.com.", want: "web-1.example.com"},
		{in: "Web-1.Example.COM", want: "Web-1.Example.COM"},
		{in: "static.11.100.51.198.clients.example.net", want: "static.11.100.51.198.clients.example.net"},
		{in: label63 + ".example.com", want: label63 + ".example.com"},
		{in: "xn--bcher-kva.example", want: "xn--bcher-kva.example"},
		{in: ".", err: "no host name"},
		{in: "web-1", err: "no fully qualified host name"},
		{in: "web-1.", err: "no fully qualified host name"},
		{in: "web..example.com", err: "empty label"},
		{in: ".example.com", err: "empty label"},
		{in: "web-1.example.com..", err: "empty label"},
		{in: label63 + "a.example.com", err: "longer than 63"},
		{in: long, err: "longer than 253 characters"},
		{in: "-web.example.com", err: "hyphen"},
		{in: "web-.example.com", err: "hyphen"},
		{in: "web_1.example.com", err: "letters, digits, hyphens and dots only"},
		{in: "web 1.example.com", err: "letters, digits, hyphens and dots only"},
		{in: "bücher.example", err: "letters, digits, hyphens and dots only"},
		{in: "192.0.2.11", err: "ends in a number"},
		{in: "host.example.123", err: "ends in a number"},
	} {
		got, err := CheckPTRName(tt.in)
		switch {
		case tt.err != "" && (err == nil || !strings.Contains(err.Error(), tt.err)):
			t.Errorf("CheckPTRName(%q) = %q, %v; want an error with %q", tt.in, got, err, tt.err)
		case tt.err == "" && (err != nil || got != tt.want):
			t.Errorf("CheckPTRName(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
		}
	}
}

func TestHasAddress(t *testing.T) {
	h := &MeshiHost{Status: MeshiHostStatus{
		Addresses: HostAddresses{IPv4: "192.0.2.11", IPv6: "2001:db8:10:1::/64"},
		ReverseDNS: []PTRRecord{
			{Address: "192.0.2.11", Name: "web-1.example.com"},
			{Address: "203.0.113.21", Name: "extra.example.com"},
		},
	}}
	single := &MeshiHost{Status: MeshiHostStatus{Addresses: HostAddresses{IPv6: "2001:db8:c1:1::1"}}}
	for _, tt := range []struct {
		host *MeshiHost
		ip   string
		want bool
	}{
		{h, "192.0.2.11", true},
		{h, "::ffff:192.0.2.11", true},
		{h, "2001:db8:10:1::1", true},
		{h, "2001:db8:10:1:ffff::2", true},
		{h, "203.0.113.21", true},
		{h, "192.0.2.12", false},
		{h, "2001:db8:10:2::1", false},
		{h, "203.0.113.22", false},
		{single, "2001:db8:c1:1::1", true},
		{single, "2001:db8:c1:1::2", false},
		{&MeshiHost{}, "192.0.2.11", false},
	} {
		if got := HasAddress(tt.host, netip.MustParseAddr(tt.ip)); got != tt.want {
			t.Errorf("HasAddress(%v, %s) = %v", tt.host.Status.Addresses, tt.ip, got)
		}
	}
	if got := PublicAddresses(h); got != "192.0.2.11, 2001:db8:10:1::/64" {
		t.Errorf("PublicAddresses = %q", got)
	}
	if got := PublicAddresses(&MeshiHost{}); got != "none known" {
		t.Errorf("PublicAddresses of none = %q", got)
	}
}

func TestParseOperationRequestParams(t *testing.T) {
	r, err := ParseOperationRequest(`{"id":"a1","action":"set-rdns","requestedAt":"2026-12-15T10:00:00Z","params":{"ip":"192.0.2.11","name":"web-1.example.com."}}`)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.Params, map[string]string{"ip": "192.0.2.11", "name": "web-1.example.com"}) {
		t.Errorf("params %v", r.Params)
	}
	if want := `"params":{"ip":"192.0.2.11","name":"web-1.example.com"}`; !strings.Contains(r.String(), want) {
		t.Errorf("String() = %s, lacks %s", r.String(), want)
	}
	// No params: none in the annotation either.
	r, err = ParseOperationRequest(`{"id":"a2","action":"refresh","requestedAt":"2026-12-15T10:00:00Z"}`)
	if err != nil || r.Params != nil || strings.Contains(r.String(), "params") {
		t.Errorf("refresh: %+v %v", r, err)
	}
	for _, tt := range []struct{ value, want string }{
		{`{"id":"b1","action":"refresh","params":{"ip":"192.0.2.11"}}`, "refresh takes no parameters"},
		{`{"id":"b2","action":"set-rdns","params":{"ip":"192.0.2.11"}}`, "params.name: is required"},
		{`{"id":"b3","action":"set-rdns","params":{"ip":"192.0.2.11","name":"web_1.example.com"}}`, "params.name:"},
		{`{"id":"b4","action":"set-rdns","params":{"ip":"192.0.2.11","name":"","user":"root"}}`, "params.user:"},
		{`{"id":"b5","action":"set-rdns","params":{"ip":1,"name":""}}`, "cannot unmarshal"},
	} {
		if _, err := ParseOperationRequest(tt.value); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", tt.value, err, tt.want)
		}
	}
}
