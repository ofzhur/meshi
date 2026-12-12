// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testCRD = `---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.com
spec:
  group: example.com
  names:
    kind: Widget
    plural: widgets
  scope: Namespaced
  versions:
  - name: v1alpha1
    served: true
    storage: true
    schema:
      openAPIV3Schema:
        type: object
        properties:
          apiVersion:
            type: string
          metadata:
            type: object
          spec:
            type: object
            properties:
              interval:
                type: string
                format: duration
              labels:
                type: object
                additionalProperties:
                  type: string
              free:
                type: object
                x-kubernetes-preserve-unknown-fields: true
                properties:
                  a:
                    type: string
              items:
                type: array
                items:
                  type: object
                  properties:
                    name:
                      type: string
`

func TestSchemas(t *testing.T) {
	schemas, err := Schemas([]byte(testCRD))
	if err != nil {
		t.Fatalf("Schemas: %v", err)
	}
	raw, ok := schemas["widget_v1alpha1.json"]
	if !ok || len(schemas) != 1 {
		t.Fatalf("got schemas %v, want only widget_v1alpha1.json", keys(schemas))
	}
	var s map[string]any
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("the schema is not JSON: %v", err)
	}
	if s["additionalProperties"] != false {
		t.Errorf("root: additionalProperties = %v, want false", s["additionalProperties"])
	}
	props := s["properties"].(map[string]any)
	if _, ok := props["metadata"].(map[string]any)["additionalProperties"]; ok {
		t.Errorf("metadata lists no properties and must stay open")
	}
	spec := props["spec"].(map[string]any)
	if spec["additionalProperties"] != false {
		t.Errorf("spec: additionalProperties = %v, want false", spec["additionalProperties"])
	}
	sp := spec["properties"].(map[string]any)
	if f, ok := sp["interval"].(map[string]any)["format"]; ok {
		t.Errorf("interval: format %v kept, want it dropped", f)
	}
	if ap := sp["labels"].(map[string]any)["additionalProperties"]; ap == false {
		t.Errorf("labels: a map's additionalProperties schema was replaced")
	}
	if ap, ok := sp["free"].(map[string]any)["additionalProperties"]; ok {
		t.Errorf("free keeps unknown fields, got additionalProperties %v", ap)
	}
	item := sp["items"].(map[string]any)["items"].(map[string]any)
	if item["additionalProperties"] != false {
		t.Errorf("array items: additionalProperties = %v, want false", item["additionalProperties"])
	}
}

func TestSchemasRefusesOtherKinds(t *testing.T) {
	_, err := Schemas([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n"))
	if err == nil || !strings.Contains(err.Error(), "ConfigMap") {
		t.Fatalf("got error %v, want one naming the kind ConfigMap", err)
	}
	if _, err := Schemas([]byte("{")); err == nil {
		t.Fatal("got no error for YAML that does not parse")
	}
}

func TestRunWritesTheRepositorysCRDs(t *testing.T) {
	files, err := filepath.Glob("../../config/crd/bases/*.yaml")
	if err != nil || len(files) == 0 {
		t.Skipf("no CRDs in config/crd/bases (%v)", err)
	}
	dir := t.TempDir()
	if err := run(dir, files); err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, name := range []string{"meshiaccount_v1alpha1.json", "meshihost_v1alpha1.json"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Errorf("reading %s: %v", name, err)
			continue
		}
		if !json.Valid(b) {
			t.Errorf("%s is not valid JSON", name)
		}
	}
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
