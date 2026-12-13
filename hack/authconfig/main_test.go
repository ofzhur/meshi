// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

const otherObjects = `---
apiVersion: v1
kind: Service
metadata:
  name: meshi
  namespace: meshi-system
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: unrelated
  namespace: meshi-system
data:
  other.yaml: "a: b"
`

func authConfigMap(file string) string {
	var b strings.Builder
	b.WriteString("---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: meshi-auth\n  namespace: meshi-system\ndata:\n  auth.yaml: |\n")
	for _, line := range strings.Split(strings.TrimSpace(file), "\n") {
		b.WriteString("    " + line + "\n")
	}
	return b.String()
}

const validFile = `
apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: AuthConfig
publicURL: https://meshi.example.com/
local:
  enabled: true
  password:
    composition: none
identityProviders:
  - id: corp
    entra:
      tenantID: 5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d
    clientID: 6731de76-14a6-49ae-97bc-6eba6914391e
    clientSecretRef: {name: meshi-idp-corp, key: client-secret}
roleBindings:
  - name: platform
    role: admin
    namespaces: ["*"]
    subjects:
      - {kind: Group, provider: corp, name: 0b6f3c1e-5d43-4c2c-9a3e-0c0f4c5e2a11}
`

func TestCheck(t *testing.T) {
	reports, err := Check([]byte(otherObjects + authConfigMap(validFile)))
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(reports) != 1 {
		t.Fatalf("got %d reports, want 1: %v", len(reports), reports)
	}
	r := reports[0]
	if r.ConfigMap != "meshi-system/meshi-auth" || r.PublicURL != "https://meshi.example.com" || !r.Local || r.Bindings != 1 {
		t.Errorf("report %+v", r)
	}
	if len(r.Providers) != 1 || r.Providers[0] != "corp (entra)" {
		t.Errorf("providers %v, want [corp (entra)]", r.Providers)
	}
	if len(r.BelowFloor) != 1 || !strings.HasPrefix(r.BelowFloor[0], "password.composition=none") {
		t.Errorf("below floor %v, want password.composition", r.BelowFloor)
	}
	if s := r.String(); !strings.Contains(s, "providers corp (entra)") || !strings.Contains(s, "below floor: password.composition=none") {
		t.Errorf("String() = %q", s)
	}
}

func TestCheckRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		manifests string
		want      string
	}{
		"no ConfigMap with auth.yaml": {otherObjects, "no ConfigMap with the key auth.yaml"},
		"an unknown field": {
			authConfigMap(validFile + "caConfigMap: {name: ca, key: ca.crt}\n"),
			`unknown field "caConfigMap"`,
		},
		"a provider without its restriction": {
			authConfigMap(strings.Replace(validFile, "entra:\n      tenantID: 5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d", "okta:\n      domain: example.okta.com", 1)),
			"anyone with an account there could sign in",
		},
		"not YAML": {"---\nkind: [\n", "reading"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Check([]byte(tc.manifests))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Check: %v, want an error saying %q", err, tc.want)
			}
		})
	}
}
