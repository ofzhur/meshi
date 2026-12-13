// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"net/http"
	"sort"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

type openAPIDoc struct {
	OpenAPI    string                    `json:"openapi"`
	Paths      map[string]map[string]any `json:"paths"`
	Components struct {
		Schemas    map[string]any `json:"schemas"`
		Responses  map[string]any `json:"responses"`
		Parameters map[string]any `json:"parameters"`
	} `json:"components"`
}

func loadOpenAPI(t *testing.T) (openAPIDoc, map[string]any) {
	t.Helper()
	var doc openAPIDoc
	if err := yaml.Unmarshal(OpenAPI, &doc); err != nil {
		t.Fatalf("openapi.yaml does not parse: %v", err)
	}
	var raw map[string]any
	if err := yaml.Unmarshal(OpenAPI, &raw); err != nil {
		t.Fatal(err)
	}
	return doc, raw
}

var httpMethods = map[string]bool{"get": true, "put": true, "post": true, "delete": true, "options": true, "head": true, "patch": true, "trace": true}

func TestOpenAPINamesEveryRoute(t *testing.T) {
	doc, _ := loadOpenAPI(t)
	if doc.OpenAPI != "3.1.0" {
		t.Errorf("openapi %q, want 3.1.0", doc.OpenAPI)
	}
	registered := map[string]bool{}
	for _, rt := range apiRoutes {
		key := strings.ToLower(rt.method) + " " + rt.path
		registered[key] = true
		op, ok := doc.Paths[rt.path][strings.ToLower(rt.method)].(map[string]any)
		if !ok {
			t.Errorf("openapi.yaml lacks %s %s", rt.method, rt.path)
			continue
		}
		if op["operationId"] == nil || op["responses"] == nil {
			t.Errorf("%s %s: no operationId or responses", rt.method, rt.path)
		}
		sec, hasSec := op["security"]
		if !rt.auth && (!hasSec || len(sec.([]any)) != 0) {
			t.Errorf("%s %s is unauthenticated but the document does not say so (security: [])", rt.method, rt.path)
		}
		if rt.auth && hasSec {
			t.Errorf("%s %s needs a token but the document overrides security", rt.method, rt.path)
		}
	}
	// And nothing the server does not serve.
	for path, item := range doc.Paths {
		for m := range item {
			if !httpMethods[m] {
				continue
			}
			if !registered[m+" "+path] {
				t.Errorf("openapi.yaml describes %s %s, which the server does not register", strings.ToUpper(m), path)
			}
		}
	}
	// The mux really has them.
	e := newEnv(t)
	for _, rt := range apiRoutes {
		path := strings.NewReplacer("{namespace}", "default", "{name}", "x").Replace(rt.path)
		req := newRequest(t, rt.method, path, "")
		if _, pattern := e.srv.mux.Handler(req); pattern != rt.method+" "+rt.path {
			t.Errorf("%s %s routes to %q", rt.method, path, pattern)
		}
	}
}

func TestOpenAPISchemas(t *testing.T) {
	doc, raw := loadOpenAPI(t)
	for _, name := range []string{"Host", "HostDetail", "Account", "AccountCreate", "AccountPatch", "HostPatch", "Action", "Operation", "Summary", "Info", "ProviderType", "Error"} {
		if doc.Components.Schemas[name] == nil {
			t.Errorf("schema %s is missing", name)
		}
	}
	// Every $ref points at something.
	var refs []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, vv := range x {
				if k == "$ref" {
					refs = append(refs, vv.(string))
				}
				walk(vv)
			}
		case []any:
			for _, vv := range x {
				walk(vv)
			}
		}
	}
	walk(raw)
	sort.Strings(refs)
	for _, ref := range refs {
		parts := strings.Split(strings.TrimPrefix(ref, "#/"), "/")
		var cur any = raw
		for _, p := range parts {
			m, ok := cur.(map[string]any)
			if !ok {
				cur = nil
				break
			}
			cur = m[p]
		}
		if cur == nil {
			t.Errorf("$ref %s points at nothing", ref)
		}
	}
	// The Host schema names every field of the Host the API sends.
	props := doc.Components.Schemas["Host"].(map[string]any)["properties"].(map[string]any)
	for _, f := range jsonFields(t, Host{}) {
		if props[f] == nil {
			t.Errorf("schema Host lacks %s", f)
		}
	}
	props = doc.Components.Schemas["Account"].(map[string]any)["properties"].(map[string]any)
	for _, f := range jsonFields(t, Account{}) {
		if props[f] == nil {
			t.Errorf("schema Account lacks %s", f)
		}
	}
}

// jsonFields are the JSON names of a struct's fields.
func jsonFields(t *testing.T, v any) []string {
	t.Helper()
	b, err := yaml.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := yaml.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestOpenAPIServed(t *testing.T) {
	e := newEnv(t)
	rec := e.do(http.MethodGet, "/api/v1/openapi.yaml", "", nil)
	expectStatus(t, rec, http.StatusOK)
	if rec.Body.String() != string(OpenAPI) || rec.Header().Get("Content-Type") != "application/yaml" {
		t.Errorf("served %d bytes as %q", rec.Body.Len(), rec.Header().Get("Content-Type"))
	}
}
