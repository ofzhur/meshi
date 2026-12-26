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

// The API's refusals of acquire-rescue and install, and what it says of an
// account whose servers are to wait in the rescue system, tell people which
// checkbox to turn on in the account's settings, in the words the UI labels it
// with (FIRST_HOST_KEY_LABEL in src/lib/rescue.ts).
func TestRefusalsNameTheCheckbox(t *testing.T) {
	b, err := os.ReadFile("src/lib/rescue.ts")
	if err != nil {
		t.Fatal(err)
	}
	label := regexp.MustCompile(`export const FIRST_HOST_KEY_LABEL = "([^"]+)";`).FindSubmatch(b)
	if label == nil {
		t.Fatal(`src/lib/rescue.ts has no export const FIRST_HOST_KEY_LABEL = "...";`)
	}
	want := `turn on "` + string(label[1]) + `" in the account's settings`
	key, password := &v1alpha1.SecretReference{Name: "key"}, &v1alpha1.SecretReference{Name: "password"}
	for name, in := range map[string]v1alpha1.InspectionSpec{
		"a password as well": {SSHKeyRef: key, PasswordRef: password},
		"a key alone":        {SSHKeyRef: key},
	} {
		acct := &v1alpha1.MeshiAccount{Spec: v1alpha1.MeshiAccountSpec{Type: v1alpha1.ProviderHetznerCloud, Inspection: &in}}
		for what, problem := range map[string]string{
			"acquire-rescue": v1alpha1.RescueProblem(&v1alpha1.MeshiHost{}, acct),
			"install":        v1alpha1.InstallProblem(&v1alpha1.MeshiHost{}, acct),
			"the setting":    v1alpha1.RescueSettingProblem(acct),
		} {
			if !strings.Contains(problem, want) {
				t.Errorf("%s, %s: %q does not say %s", name, what, problem, want)
			}
		}
	}
}
