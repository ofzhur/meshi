// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestSameServer: which host stands for the server of another one once more.
func TestSameServer(t *testing.T) {
	host := func(ns, name, account, id string, kind ProviderType) *MeshiHost {
		return &MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Spec: MeshiHostSpec{AccountRef: LocalReference{Name: account}, ServerID: id},
			Status: MeshiHostStatus{Provider: ProviderInfo{Type: kind}}}
	}
	h := host("inventory", "node-1", "robot-main", "2345678", ProviderHetznerRobot)
	acct := &MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "inventory", Name: "robot-main"}, Spec: MeshiAccountSpec{Type: ProviderHetznerRobot}}
	for name, tc := range map[string]struct {
		other *MeshiHost
		want  bool
	}{
		"itself":                              {h.DeepCopy(), false},
		"another account":                     {host("inventory", "node-2", "robot-two", "2345678", ProviderHetznerRobot), true},
		"another account, of an unknown kind": {host("inventory", "node-2", "robot-two", "2345678", ""), true},
		"another account, elsewhere":          {host("team-b", "node-1", "robot-two", "2345678", ProviderHetznerRobot), true},
		"an account of the same name":         {host("team-b", "node-1", "robot-main", "2345678", ProviderHetznerRobot), true},
		"a second host of its account":        {host("inventory", "node-1-again", "robot-main", "2345678", ProviderHetznerRobot), true},
		"another ISP":                         {host("team-b", "node-1", "cloud", "2345678", ProviderHetznerCloud), false},
		"another server of its account":       {host("inventory", "node-2", "robot-main", "2345679", ProviderHetznerRobot), false},
	} {
		if got := SameServer(h, acct, tc.other); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
