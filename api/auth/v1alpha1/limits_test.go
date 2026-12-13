// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1_test

import (
	"os"
	"path/filepath"
	"testing"

	"sigs.k8s.io/yaml"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
)

// The group limits that the identity providers and the session store
// keep to are the generated CRD's: a sign-in they let through is one the
// API server stores.
func TestGroupLimits(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "crd", "bases", "auth.meshi.zhurko.de_meshisessions.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// Only the fields read here.
	type schema struct {
		MaxItems   *int64            `json:"maxItems"`
		MaxLength  *int64            `json:"maxLength"`
		Items      *schema           `json:"items"`
		Properties map[string]schema `json:"properties"`
	}
	var crd struct {
		Spec struct {
			Versions []struct {
				Schema struct {
					OpenAPIV3Schema schema `json:"openAPIV3Schema"`
				} `json:"schema"`
			} `json:"versions"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal(b, &crd); err != nil {
		t.Fatal(err)
	}
	if len(crd.Spec.Versions) != 1 {
		t.Fatalf("the CRD has %d versions, want one", len(crd.Spec.Versions))
	}
	groups := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["groups"]
	if groups.MaxItems == nil || *groups.MaxItems != authv1alpha1.MaxGroups {
		t.Errorf("spec.groups maxItems %v, MaxGroups %d", groups.MaxItems, authv1alpha1.MaxGroups)
	}
	if groups.Items == nil || groups.Items.MaxLength == nil || *groups.Items.MaxLength != authv1alpha1.MaxGroupLength {
		t.Errorf("spec.groups items maxLength differs from MaxGroupLength %d", authv1alpha1.MaxGroupLength)
	}
}
