// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Command crdschema writes the JSON schemas of CRDs' versions in the
// layout kubeconform reads (-schema-location 'DIR/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json'),
// so that the chart's custom resources (the accounts from values) are
// validated like the built-in kinds:
//
//	go run ./hack/crdschema -out DIR config/crd/bases/*.yaml
//
// The schemas are strict as kubeconform's own: an object that lists its
// properties and does not keep unknown fields refuses others. Formats
// whose meaning differs between Kubernetes and JSON Schema (duration)
// are left out.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"sigs.k8s.io/yaml"
)

func main() {
	out := flag.String("out", "", "directory to write the schemas into")
	flag.Parse()
	if *out == "" || flag.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: crdschema -out DIR CRD.yaml...")
		os.Exit(2)
	}
	if err := run(*out, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "crdschema:", err)
		os.Exit(1)
	}
}

// run writes the schemas of the CRDs in files into dir.
func run(dir string, files []string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("reading %s: %w", f, err)
		}
		schemas, err := Schemas(data)
		if err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		for name, schema := range schemas {
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, schema, 0o644); err != nil {
				return fmt.Errorf("writing %s: %w", path, err)
			}
		}
	}
	return nil
}

// crd is the part of a CustomResourceDefinition this tool reads.
type crd struct {
	Kind string `json:"kind"`
	Spec struct {
		Names struct {
			Kind string `json:"kind"`
		} `json:"names"`
		Versions []struct {
			Name   string `json:"name"`
			Schema struct {
				OpenAPIV3Schema map[string]any `json:"openAPIV3Schema"`
			} `json:"schema"`
		} `json:"versions"`
	} `json:"spec"`
}

// Schemas returns the JSON schema of each version of the CRD in data,
// keyed by kubeconform's file name: the kind in lower case, "_", the
// version ("meshiaccount_v1alpha1.json").
func Schemas(data []byte) (map[string][]byte, error) {
	var c crd
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("parsing the CRD: %w", err)
	}
	if c.Kind != "CustomResourceDefinition" {
		return nil, fmt.Errorf("kind is %q, not CustomResourceDefinition", c.Kind)
	}
	if c.Spec.Names.Kind == "" {
		return nil, errors.New("the CRD names no kind")
	}
	out := map[string][]byte{}
	for _, v := range c.Spec.Versions {
		s := v.Schema.OpenAPIV3Schema
		if s == nil {
			return nil, fmt.Errorf("version %s has no openAPIV3Schema", v.Name)
		}
		strict(s)
		b, err := json.MarshalIndent(s, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("version %s: encoding the schema: %w", v.Name, err)
		}
		out[strings.ToLower(c.Spec.Names.Kind)+"_"+v.Name+".json"] = append(b, '\n')
	}
	return out, nil
}

// strict closes every object schema that lists its properties and does
// not keep unknown fields, and drops the duration format (a Go duration
// to Kubernetes, an ISO 8601 one to JSON Schema), in s and below.
func strict(s map[string]any) {
	if s["format"] == "duration" {
		delete(s, "format")
	}
	if props, ok := s["properties"].(map[string]any); ok {
		_, has := s["additionalProperties"]
		if keep, _ := s["x-kubernetes-preserve-unknown-fields"].(bool); !has && !keep {
			s["additionalProperties"] = false
		}
		for _, p := range props {
			if ps, ok := p.(map[string]any); ok {
				strict(ps)
			}
		}
	}
	for _, key := range []string{"items", "additionalProperties"} {
		if sub, ok := s[key].(map[string]any); ok {
			strict(sub)
		}
	}
	for _, key := range []string{"allOf", "anyOf", "oneOf"} {
		if list, ok := s[key].([]any); ok {
			for _, item := range list {
				if sub, ok := item.(map[string]any); ok {
					strict(sub)
				}
			}
		}
	}
}
