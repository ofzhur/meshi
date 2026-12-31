// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/provider"
)

// install has the steps, limits and cleanup of the specification, needs
// hosts.install, the rescue and power capabilities and the typed name, and
// never runs on a claimed host or one that somebody left alone.
func TestInstallAction(t *testing.T) {
	info, ok := LookupAction(ActionInstall)
	if !ok || !info.MultiStep() || info.Check() != nil {
		t.Fatalf("install: %+v, %v", info, info.Check())
	}
	if info.Permission != PermissionHostsInstall || !reflect.DeepEqual(info.Capabilities, []string{CapabilityRescue, CapabilityPower}) ||
		!info.Confirm || !info.Unclaimed || !info.SparesHeld || info.HostOnly || info.Queued || info.Deadline != 90*time.Minute {
		t.Errorf("install: %+v", info)
	}
	if got, want := info.ParamNames(), []string{ParamProfile, ParamProfileSource, ParamHostname, ParamDecision, ParamNetworkFromConfig}; !reflect.DeepEqual(got, want) {
		t.Errorf("params %v, want %v", got, want)
	}
	for _, tt := range []struct {
		name string
		got  []ActionStep
		want []ActionStep
	}{
		{"steps", info.Steps, []ActionStep{
			{StepHold, 30 * time.Second}, {StepCheck, time.Minute}, {StepLook, 90 * time.Second},
			{StepEnterProviderRescue, 4 * time.Minute}, {StepLoadImage, 10 * time.Minute}, {StepWaitImage, 2 * time.Minute},
			{StepCheckDisks, 4 * time.Minute}, {StepTakeDecision, 30 * time.Second}, {StepRunInstaller, 2 * time.Minute},
			{StepBootFromDisks, time.Minute}, {StepReboot, 3 * time.Minute}, {StepVerify, 2 * time.Minute},
			{StepLookAfter, 90 * time.Second},
		}},
		{"cleanup steps", info.CleanupSteps, []ActionStep{
			{StepLeaveRescue, time.Minute}, {StepBootBack, 2 * time.Minute}, {StepRestoreHold, 30 * time.Second},
		}},
	} {
		if !reflect.DeepEqual(tt.got, tt.want) {
			t.Errorf("%s: %+v, want %+v", tt.name, tt.got, tt.want)
		}
	}
	if IsPowerAction(ActionInstall) {
		t.Error("install is a power action, which force lets through on a claimed host")
	}
}

func TestInstallParams(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	for _, tt := range []struct {
		name   string
		params map[string]string
		wants  string
	}{
		{"a published profile", map[string]string{"profile": "debian-13", "hostname": "web-01"}, ""},
		{"an own profile with a decision", map[string]string{"profile": "shop", "profileSource": "own", "hostname": "web-01.example.com", "decision": hash}, ""},
		{"the network of the machine configuration", map[string]string{"profile": "talos-1.15", "hostname": "web-01", "networkFromConfig": "true"}, ""},
		{"no profile", map[string]string{"hostname": "web-01"}, "params.profile"},
		{"no hostname", map[string]string{"profile": "debian-13"}, "params.hostname"},
		{"a profile name with capitals", map[string]string{"profile": "Debian", "hostname": "web-01"}, "no profile name"},
		{"another source", map[string]string{"profile": "debian-13", "profileSource": "mine", "hostname": "web-01"}, "neither published nor own"},
		{"a hostname with a trailing dot", map[string]string{"profile": "debian-13", "hostname": "web-01.example.com."}, "no hostname"},
		{"a hash in capitals", map[string]string{"profile": "debian-13", "hostname": "web-01", "decision": strings.ToUpper(hash)}, "no hash"},
		{"a short hash", map[string]string{"profile": "debian-13", "hostname": "web-01", "decision": hash[:63]}, "no hash"},
		{"the network of the machine configuration, no", map[string]string{"profile": "talos-1.15", "hostname": "web-01", "networkFromConfig": "false"},
			`params.networkFromConfig: "false" is not true: leave it out to have the network in the machine configuration checked`},
		{"the network of the machine configuration, empty", map[string]string{"profile": "talos-1.15", "hostname": "web-01", "networkFromConfig": ""}, "params.networkFromConfig"},
		// a parameter is recorded, so the file is none
		{"the machine configuration itself", map[string]string{"profile": "talos-1.15", "hostname": "web-01", "machineConfig": "version: v1alpha1"}, "install takes no parameter machineConfig"},
		{"keep-data", map[string]string{"profile": "debian-13", "hostname": "web-01", "keepData": "true"}, "params.keepData"},
	} {
		_, problems := CheckParams(ActionInstall, tt.params)
		got := problems.Error()
		if tt.wants == "" && len(problems) > 0 || tt.wants != "" && !strings.Contains(got, tt.wants) {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.wants)
		}
	}
	if got := ProfileSourceOf(map[string]string{}); got != ProfilePublished {
		t.Errorf("the default source is %q", got)
	}
}

// meshi's hostname rule is ump's: what ump's PTRName takes without a dot
// at the end, CheckHostname takes, and nothing else.
func TestCheckHostnameIsUmps(t *testing.T) {
	long := strings.Repeat("a", 63)
	for _, name := range []string{
		"web-01", "web-01.example.com", "a", "0", "1-2", long, long + "." + long + "." + long + "." + strings.Repeat("b", 61),
		"", "-web", "web-", "Web", "web_01", "web..example.com", ".web", "web.", strings.Repeat("a", 64),
		long + "." + long + "." + long + "." + strings.Repeat("b", 62), "wéb", "web 01", "web/01",
	} {
		_, ours := CheckHostname(name)
		_, umps := provider.PTRName(name)
		if strings.HasSuffix(name, ".") {
			// ump's PTRName drops one dot at the end; a hostname has none
			umps = ours
			if ours == nil {
				t.Errorf("%q: a hostname with a dot at the end passes", name)
			}
		}
		if (ours == nil) != (umps == nil) {
			t.Errorf("%q: meshi says %v, ump says %v", name, ours, umps)
		}
	}
}

func TestInstallProblem(t *testing.T) {
	key := &SecretReference{Name: "k"}
	for _, tt := range []struct {
		name  string
		typ   ProviderType
		in    *InspectionSpec
		ipv4  string
		wants string
	}{
		{"Robot with a key", ProviderHetznerRobot, &InspectionSpec{SSHKeyRef: key}, "192.0.2.11", ""},
		{"Cloud that trusts the first key", ProviderHetznerCloud, &InspectionSpec{SSHKeyRef: key, PasswordToNewHostKey: true}, "198.51.100.11", ""},
		{"no SSH settings", ProviderHetznerRobot, nil, "192.0.2.11", "needs the account's SSH key"},
		{"a password only", ProviderHetznerRobot, &InspectionSpec{PasswordRef: &SecretReference{Name: "p"}}, "192.0.2.11", "needs the account's SSH key"},
		{"Cloud without the first key", ProviderHetznerCloud, &InspectionSpec{SSHKeyRef: key}, "198.51.100.11",
			`turn on "Trust a rescue system's first host key" in the account's settings (spec.acquisition.rescue.trustFirstHostKey)`},
		{"Cloud with a password as well", ProviderHetznerCloud, &InspectionSpec{SSHKeyRef: key, PasswordRef: &SecretReference{Name: "p"}}, "198.51.100.11",
			`turn on "Trust a rescue system's first host key" in the account's settings (spec.acquisition.rescue.trustFirstHostKey)`},
		{"no IPv4", ProviderHetznerRobot, &InspectionSpec{SSHKeyRef: key}, "", "needs an IPv4 address"},
	} {
		h := &MeshiHost{}
		h.Status.Addresses.IPv4 = tt.ipv4
		a := &MeshiAccount{Spec: MeshiAccountSpec{Type: tt.typ, Inspection: tt.in}}
		got := InstallProblem(h, a)
		if tt.wants == "" && got != "" || tt.wants != "" && !strings.Contains(got, tt.wants) {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.wants)
		}
	}
}

// A host runs a system meshi installed while its newest install
// succeeded; an older one that did is no longer what runs. An install that
// left the server the system it ran before counts for neither.
func TestRunsInstalledSystem(t *testing.T) {
	ok := HostInstall{OperationID: "ok", State: InstallSucceeded, Admin: "ump"}
	failed := HostInstall{OperationID: "failed", State: InstallFailed, Admin: "ump"}
	refused := HostInstall{OperationID: "refused", State: InstallFailed, OldSystem: true}
	running := HostInstall{OperationID: "running", State: InstallRunning, Admin: "ump"}
	for _, tt := range []struct {
		name     string
		installs []HostInstall
		of       string // the operation of the install whose system runs
		want     bool
	}{
		{"none", nil, "", false},
		{"one that succeeded", []HostInstall{ok}, "ok", true},
		{"one that failed after one that succeeded", []HostInstall{ok, failed}, "failed", false},
		{"one that succeeded after one that failed", []HostInstall{failed, ok}, "ok", true},
		{"one that runs", []HostInstall{running}, "running", false},
		{"one without an administrator", []HostInstall{{OperationID: "talos", State: InstallSucceeded}}, "talos", false},
		{"one refused after one that succeeded", []HostInstall{ok, refused}, "ok", true},
		{"three refused after one that succeeded", []HostInstall{ok, refused, refused, refused}, "ok", true},
		{"one refused on a system that meshi did not install", []HostInstall{refused}, "", false},
		{"one refused on half-written disks", []HostInstall{ok, failed, refused}, "failed", false},
		{"one that runs after one refused", []HostInstall{ok, refused, running}, "running", false},
		{"one that succeeded after one refused", []HostInstall{refused, ok}, "ok", true},
	} {
		h := &MeshiHost{Status: MeshiHostStatus{Installs: tt.installs}}
		if got := RunsInstalledSystem(h); got != tt.want {
			t.Errorf("%s: %v", tt.name, got)
		}
		of := ""
		if in := SystemInstall(h); in != nil {
			of = in.OperationID
		}
		if of != tt.of {
			t.Errorf("%s: the server runs the system of %q, want %q", tt.name, of, tt.of)
		}
	}
}

// A host's disks may be half-written while it is held for an install that
// did not succeed: one that failed, or one that runs. A hold of a person,
// or of an install that succeeded, says nothing of the kind.
func TestHalfWritten(t *testing.T) {
	held := func(reason, id string) *HostHold { return &HostHold{Reason: reason, OperationID: id, By: "admin"} }
	for _, tt := range []struct {
		name     string
		hold     *HostHold
		installs []HostInstall
		want     bool
	}{
		{"not held", nil, []HostInstall{{OperationID: "a", State: InstallFailed}}, false},
		{"held by a person", held(HoldInUse, ""), []HostInstall{{OperationID: "a", State: InstallFailed}}, false},
		{"held for an install that failed", held(HoldInstall, "a"), []HostInstall{{OperationID: "a", State: InstallFailed}}, true},
		{"held for an install that runs", held(HoldInstall, "a"), []HostInstall{{OperationID: "a", State: InstallRunning}}, true},
		{"held for an install that succeeded", held(HoldInstall, "b"), []HostInstall{{OperationID: "a", State: InstallFailed}, {OperationID: "b", State: InstallSucceeded}}, false},
		{"held for an install that ended before its installer", held(HoldInstall, "c"), []HostInstall{{OperationID: "a", State: InstallSucceeded}}, false},
	} {
		h := &MeshiHost{Spec: MeshiHostSpec{Hold: tt.hold}, Status: MeshiHostStatus{Installs: tt.installs}}
		if got := HalfWritten(h); got != tt.want {
			t.Errorf("%s: %v", tt.name, got)
		}
	}
	h := &MeshiHost{}
	h.Name = "node-1"
	if got := HalfWrittenRefusal(h, ActionAcquireRescue); !strings.Contains(got, "node-1 may be half-written") || !strings.Contains(got, "acquire-rescue would start") {
		t.Errorf("refusal %q", got)
	}
}

// The Secret of an install has one name for each host, which no parameter
// chooses and no other Secret of the host has.
func TestHostInstallSecretName(t *testing.T) {
	if got := HostInstallSecretName("robot-main-2345678"); got != "robot-main-2345678-install" {
		t.Errorf("%s", got)
	}
	long := strings.Repeat("a", 250)
	if got := HostInstallSecretName(long); len(got) > 253 || got == HostLoginSecretName(long) || got == HostInstallSecretName(long+"b") {
		t.Errorf("of a long name: %s", got)
	}
}
