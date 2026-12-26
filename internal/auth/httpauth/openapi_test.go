// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// The API server's document describes the request bodies of this
// package's routes. The handlers decode them strictly (unknown fields are
// a 400), so a field the document names and the handler lacks, or the
// other way round, breaks every client that follows the document.
func TestRequestBodiesMatchOpenAPI(t *testing.T) {
	b, err := os.ReadFile("../../apiserver/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatalf("openapi.yaml does not parse: %v", err)
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)

	for _, tc := range []struct {
		body    any
		schemas []string
	}{
		{tokenLoginRequest{}, []string{"TokenSignIn"}},
		{passwordLoginRequest{}, []string{"PasswordSignIn"}},
		{mfaLoginRequest{}, []string{"CodeSignIn"}},
		{codeRequest{}, []string{"Code"}},
		{passwordChangeRequest{}, []string{"NewPassword"}},
		{ownPasswordRequest{}, []string{"OwnPasswordChange"}},
		{ownFactorsRequest{}, []string{"OwnFactors"}},
		{factorRequest{}, []string{"FactorProof"}},
		{newUserRequest{}, []string{"UserCreate"}},
		{userPatch{}, []string{"UserPatch"}},
		{reasonRequest{}, []string{"Reason"}},
		{passwordResetRequest{}, []string{"PasswordReset"}},
		// One body for both: name on create, resourceVersion on update.
		{roleBindingRequest{}, []string{"RoleBindingCreate", "RoleBindingUpdate"}},
	} {
		name := reflect.TypeOf(tc.body).Name()
		got := jsonTags(reflect.TypeOf(tc.body))
		var want []string
		for _, s := range tc.schemas {
			for _, f := range properties(t, schemas, s) {
				if !slices.Contains(want, f) {
					want = append(want, f)
				}
			}
		}
		for _, f := range got {
			if !slices.Contains(want, f) {
				t.Errorf("%s reads %s, which %s does not name", name, f, strings.Join(tc.schemas, " or "))
			}
		}
		for _, f := range want {
			if !slices.Contains(got, f) {
				t.Errorf("%s names %s, which %s refuses as an unknown field", strings.Join(tc.schemas, " or "), f, name)
			}
		}
	}
}

// jsonTags are the JSON names of a struct type's fields.
func jsonTags(t reflect.Type) []string {
	var out []string
	for f := range t.Fields() {
		tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case tag == "-":
		case f.Anonymous && tag == "":
			out = append(out, jsonTags(f.Type)...)
		case tag == "":
			out = append(out, f.Name)
		default:
			out = append(out, tag)
		}
	}
	return out
}

// properties are the property names of the schema called name, through
// allOf and $ref.
func properties(t *testing.T, schemas map[string]any, name string) []string {
	t.Helper()
	s, ok := schemas[name].(map[string]any)
	if !ok {
		t.Fatalf("openapi.yaml has no schema %s", name)
	}
	var out []string
	var walk func(s map[string]any)
	walk = func(s map[string]any) {
		if ref, ok := s["$ref"].(string); ok {
			next, ok := schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
			if !ok {
				t.Fatalf("schema %s: $ref %s points at nothing", name, ref)
			}
			walk(next)
		}
		props, _ := s["properties"].(map[string]any)
		for k := range props {
			out = append(out, k)
		}
		parts, _ := s["allOf"].([]any)
		for _, p := range parts {
			walk(p.(map[string]any))
		}
	}
	walk(s)
	return out
}
