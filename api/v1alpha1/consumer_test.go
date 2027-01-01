// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// claimedHost is a host with a claim.
func claimedHost(ref *corev1.ObjectReference) *MeshiHost {
	return &MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "meshi", Name: "robot-main-1"}, Spec: MeshiHostSpec{ConsumerRef: ref}}
}

// TestConsumerRequester: only a whole claim of a MeshiMachine has a name to ask for
// an install with, and only that very name is its. Nobody can write a namespace and
// a name that read as another machine's.
func TestConsumerRequester(t *testing.T) {
	const kind, group = "MeshiMachine", "infrastructure.cluster.x-k8s.io/v1alpha1"
	for _, tc := range []struct {
		name string
		ref  *corev1.ObjectReference
		want string
	}{
		{"none", nil, ""},
		{"whole", &corev1.ObjectReference{APIVersion: group, Kind: kind, Namespace: "clusters", Name: "first-abc", UID: "1"}, "machine:clusters/first-abc"},
		{"another version", &corev1.ObjectReference{APIVersion: "infrastructure.cluster.x-k8s.io/v1beta1", Kind: kind, Namespace: "clusters", Name: "first-abc"}, "machine:clusters/first-abc"},
		{"written by hand", &corev1.ObjectReference{Kind: kind, Namespace: "clusters", Name: "first-abc"}, "machine:clusters/first-abc"},
		{"no namespace", &corev1.ObjectReference{Kind: kind, Name: "first-abc"}, ""},
		{"no name", &corev1.ObjectReference{Kind: kind, Namespace: "clusters"}, ""},
		{"nothing", &corev1.ObjectReference{Kind: kind}, ""},
		{"another kind", &corev1.ObjectReference{Kind: "Metal3Machine", Namespace: "clusters", Name: "first-abc"}, ""},
		{"no kind", &corev1.ObjectReference{Namespace: "clusters", Name: "first-abc"}, ""},
		{"another group", &corev1.ObjectReference{APIVersion: "example.com/v1", Kind: kind, Namespace: "clusters", Name: "first-abc"}, ""},
		{"no group", &corev1.ObjectReference{APIVersion: "v1", Kind: kind, Namespace: "clusters", Name: "first-abc"}, ""},
		{"no API version", &corev1.ObjectReference{APIVersion: "a/b/c", Kind: kind, Namespace: "clusters", Name: "first-abc"}, ""},
		{"a slash in the namespace", &corev1.ObjectReference{Kind: kind, Namespace: "clusters/first", Name: "abc"}, ""},
		{"a slash in the name", &corev1.ObjectReference{Kind: kind, Namespace: "clusters", Name: "first/abc"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := claimedHost(tc.ref)
			if got := ConsumerRequester(h); got != tc.want {
				t.Errorf("%q, want %q", got, tc.want)
			}
			for _, by := range []string{
				"", "machine:", "machine:/", "machine:clusters/", "machine:/first-abc", "machine:clusters", "machine:first-abc",
				"machine:clusters/first-abc", "machine:clusters/first-abcd", "machine:clusters/first-ab", "machine:clusters/first-abc ", " machine:clusters/first-abc",
				"machine:Clusters/first-abc", "MACHINE:clusters/first-abc", "machine:clusters2/first-abc", "machine:clusters/first/abc", "machine:clusters//first-abc",
				"clusters/first-abc", "user:anna", "user:machine:clusters/first-abc", "token:machine:clusters/first-abc", "proxy:machine:clusters/first-abc", "meshi",
			} {
				is := tc.want != "" && by == tc.want
				if got := AskedByConsumer(h, by); got != is {
					t.Errorf("%q is the consumer: %v", by, got)
				}
				why := NotConsumerText(h, by)
				if (why == "") != is {
					t.Errorf("why %q is not the consumer: %q", by, why)
				}
				if says := "is not claimed"; !is && tc.ref == nil != strings.Contains(why, says) {
					t.Errorf("of the claim %+v: %q", tc.ref, why)
				}
			}
		})
	}
	for by, want := range map[string]bool{"machine:clusters/first-abc": true, "machine:": true, "user:machine:clusters/first-abc": false, "machine": false, "Machine:a/b": false, "": false} {
		if got := ForMachine(by); got != want {
			t.Errorf("ForMachine(%q) = %v", by, got)
		}
	}
}

// TestHostConsumer: an object is known again by its namespace and name, also with
// the UID that it has after a restore.
func TestHostConsumer(t *testing.T) {
	if c := ConsumerOf(claimedHost(nil)); c != nil {
		t.Errorf("of no claim: %+v", c)
	}
	was := ConsumerOf(claimedHost(&corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "first-abc", UID: "1"}))
	if was == nil || *was != (HostConsumer{Namespace: "clusters", Name: "first-abc", UID: "1"}) {
		t.Fatalf("%+v", was)
	}
	for is, want := range map[HostConsumer]bool{
		{Namespace: "clusters", Name: "first-abc", UID: "1"}: true,
		{Namespace: "clusters", Name: "first-abc", UID: "2"}: true,
		{Namespace: "clusters", Name: "first-abc"}:           true,
		{Namespace: "clusters", Name: "first-abd", UID: "1"}: false,
		{Namespace: "others", Name: "first-abc", UID: "1"}:   false,
	} {
		if was.Same(is) != want {
			t.Errorf("%+v is the same: %v", is, !want)
		}
	}
}

// TestInstallsForConsumer: from the request until the install went through, or as long
// as it left the server held; and never on a host that no cluster has.
func TestInstallsForConsumer(t *testing.T) {
	const by = "machine:clusters/first-abc"
	ref := &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "first-abc"}
	asked := func(action, by string, params map[string]string) func(*MeshiHost) {
		return func(h *MeshiHost) {
			h.Annotations = map[string]string{AnnotationOperation: OperationRequest{ID: "op-1", Action: action, RequestedBy: by, Params: params}.String()}
		}
	}
	ran := func(action, by string, state OperationState) func(*MeshiHost) {
		return func(h *MeshiHost) {
			h.Status.LastOperation = &OperationStatus{ID: "op-1", Action: action, RequestedBy: by, State: state, Step: StepLook}
		}
	}
	for _, tc := range []struct {
		name string
		set  func(*MeshiHost)
		want bool
	}{
		{"nothing", func(*MeshiHost) {}, false},
		{"requested", asked(ActionInstall, by, map[string]string{ParamProfile: "talos-1.15", ParamHostname: "first-abc"}), true},
		{"a refresh is requested", asked(ActionRefresh, "user:anna", nil), false},
		{"a request that nobody can read", func(h *MeshiHost) { h.Annotations = map[string]string{AnnotationOperation: "{"} }, false},
		{"it runs", ran(ActionInstall, by, OperationRunning), true},
		{"it went through", ran(ActionInstall, by, OperationSucceeded), false},
		{"it failed", ran(ActionInstall, by, OperationFailed), false},
		{"it left the server held", func(h *MeshiHost) { h.Spec.Hold = &HostHold{Reason: HoldInstall, By: by} }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := claimedHost(ref)
			tc.set(h)
			if got := InstallsForConsumer(h); got != tc.want {
				t.Errorf("claimed: %v", got)
			}
			if h.Spec.ConsumerRef = nil; InstallsForConsumer(h) {
				t.Error("on a host that nobody claimed")
			}
		})
	}
}

// TestProviderID: the ID that both sides use, letter by letter: it is in the machine
// configurations of clusters that run.
func TestProviderID(t *testing.T) {
	for want, of := range map[string][2]string{
		"meshi://hetzner-robot/2345678":  {string(ProviderHetznerRobot), "2345678"},
		"meshi://hetzner-cloud/42000001": {string(ProviderHetznerCloud), "42000001"},
	} {
		if got := ProviderID(ProviderType(of[0]), of[1]); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
