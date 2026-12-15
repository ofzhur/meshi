// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package ui

import (
	"os"
	"regexp"
	"testing"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// Every provider type meshi takes accounts of has an entry in the UI's
// registry (src/lib/providers.ts), with its ISP and product. Without one
// the UI shows the bare type and a generic mark.
func TestProviderRegistryCoversSupportedTypes(t *testing.T) {
	b, err := os.ReadFile("src/lib/providers.ts")
	if err != nil {
		t.Fatal(err)
	}
	registry := regexp.MustCompile(`(?s)export const PROVIDERS\b[^=]*= \{(.*?)\n\};`).FindSubmatch(b)
	if registry == nil {
		t.Fatal("src/lib/providers.ts: no `export const PROVIDERS ... = { ... };` registry")
	}
	for _, typ := range v1alpha1.SupportedProviderTypes {
		// The entry's type (ProviderEntry) makes its ISP and product required.
		entry := regexp.MustCompile(`\n\s*['"]` + regexp.QuoteMeta(string(typ)) + `['"]\s*:\s*\{`)
		if !entry.Match(registry[1]) {
			t.Errorf("src/lib/providers.ts: PROVIDERS has no entry for the provider type %q: add its ISP and product", typ)
		}
	}
}
