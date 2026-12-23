// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package ui

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// The API's refusals of acquire-rescue and install tell people which
// checkbox to turn on in the account's SSH settings, in the words the UI
// labels it with (newHostKeyLabel in src/lib/rescue.ts): one label with a
// password, one without.
func TestRefusalsNameTheCheckbox(t *testing.T) {
	b, err := os.ReadFile("src/lib/rescue.ts")
	if err != nil {
		t.Fatal(err)
	}
	labels := regexp.MustCompile(`return hasPassword \? '([^']+)' : "([^"]+)";`).FindSubmatch(b)
	if labels == nil {
		t.Fatal(`src/lib/rescue.ts: newHostKeyLabel has no return hasPassword ? '...' : "...";`)
	}
	key, password := &v1alpha1.SecretReference{Name: "key"}, &v1alpha1.SecretReference{Name: "password"}
	for _, tt := range []struct {
		name  string
		in    v1alpha1.InspectionSpec
		label string
	}{
		{"a password as well", v1alpha1.InspectionSpec{SSHKeyRef: key, PasswordRef: password}, string(labels[1])},
		{"a key alone", v1alpha1.InspectionSpec{SSHKeyRef: key}, string(labels[2])},
	} {
		acct := &v1alpha1.MeshiAccount{Spec: v1alpha1.MeshiAccountSpec{Type: v1alpha1.ProviderHetznerCloud, Inspection: &tt.in}}
		for action, problem := range map[string]string{
			"acquire-rescue": v1alpha1.RescueProblem(&v1alpha1.MeshiHost{}, acct),
			"install":        v1alpha1.InstallProblem(&v1alpha1.MeshiHost{}, acct),
		} {
			if want := `turn on "` + tt.label + `" in the account's SSH settings`; !strings.Contains(problem, want) {
				t.Errorf("%s, %s: %q does not say %s", tt.name, action, problem, want)
			}
		}
	}
}
