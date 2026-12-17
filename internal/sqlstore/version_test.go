// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"testing"
	"testing/fstest"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// TestObjectVersion makes every change of the CRDs a decision about
// objectVersion.
func TestObjectVersion(t *testing.T) {
	if got := hashCRDs(t, meshiCRDs(t)); got != crdHash {
		t.Errorf(`The CRDs have changed. In internal/sqlstore/version.go:

1. Decide whether an older meshi may go on writing the objects. If it would
   drop, misread or leave behind something (a new kind, a new field, a new
   value of an enum, a wider range, another meaning), raise objectVersion by
   one. The package's comment has the rule. Between two releases of meshi one
   step is enough.
2. Set, with or without a new number:

	crdHash = %q`, got)
	}
}

// hashCRDs is the SHA-256 of what the CRDs say about the objects: without
// the descriptions, and without what controller-gen notes about itself.
func hashCRDs(t *testing.T, crds fs.FS) string {
	t.Helper()
	files, err := fs.Glob(crds, "*.yaml")
	must(t, err)
	if len(files) == 0 {
		t.Fatal("there are no CRDs")
	}
	sum := sha256.New()
	for _, file := range files {
		b, err := fs.ReadFile(crds, file)
		must(t, err)
		var c map[string]any
		must(t, yaml.Unmarshal(b, &c))
		must(t, json.NewEncoder(sum).Encode(withoutDescriptions(c["spec"], false)))
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// withoutDescriptions is v, a part of a CRD, without the descriptions.
// names says that the keys of v are names of fields, one of which may be
// "description".
func withoutDescriptions(v any, names bool) any {
	switch v := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, value := range v {
			if names || key != "description" {
				out[key] = withoutDescriptions(value, key == "properties" && !names)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = withoutDescriptions(v[i], false)
		}
		return out
	}
	return v
}

// TestHashCRDs: a text does not count, a field does, also one with the
// name "description".
func TestHashCRDs(t *testing.T) {
	hash := func(properties string) string {
		return hashCRDs(t, fstest.MapFS{"x.yaml": {Data: []byte("metadata: {}\nspec: {schema: {description: a, properties: " + properties + "}}")}})
	}
	old := hash(`{name: {type: string, description: a}}`)
	if hash(`{name: {type: string, description: b}}`) != old {
		t.Error("another description changes the hash")
	}
	for _, p := range []string{`{name: {type: integer}}`, `{name: {type: string}, description: {type: string}}`, `{name: {type: string}, properties: {type: string}}`} {
		if hash(p) == old {
			t.Errorf("%s does not change the hash", p)
		}
	}
}

// addColumn is a migration of a later version.
func addColumn(name string) migration {
	return func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `ALTER TABLE objects ADD COLUMN `+name+` TEXT`)
		return err
	}
}

// TestMigrate goes from every earlier version to the last.
func TestMigrate(t *testing.T) {
	steps := []migration{createTables, addColumn("a"), addColumn("b")}
	for from := range len(steps) + 1 {
		db := emptyDatabase(t)
		if from > 0 {
			must(t, migrate(t.Context(), db, steps[:from], 1))
		}
		must(t, migrate(t.Context(), db, steps, 2))
		must(t, migrate(t.Context(), db, steps, 2)) // again, with nothing to do
		if got := versionsOf(t, db); got != (versions{3, 2}) {
			t.Errorf("from version %d: %+v", from, got)
		}
		if _, err := db.ExecContext(t.Context(), `SELECT a, b FROM objects`); err != nil {
			t.Errorf("from version %d: %v", from, err)
		}
	}
}

// TestMigrateFails: an update that fails in its last step leaves nothing
// of the ones before.
func TestMigrateFails(t *testing.T) {
	db := emptyDatabase(t)
	must(t, migrate(t.Context(), db, migrations, 1))
	broken := func(context.Context, *sql.Tx) error { return errors.New("broken") }
	err := migrate(t.Context(), db, append(migrations[:len(migrations):len(migrations)], addColumn("a"), broken), 2)
	if err == nil || err.Error() != "updating the tables to version 3: broken" {
		t.Errorf("error %v", err)
	}
	if got := versionsOf(t, db); got != (versions{1, 1}) {
		t.Errorf("after it %+v", got)
	}
	if _, err := db.ExecContext(t.Context(), `SELECT a FROM objects`); err == nil {
		t.Error("the first step stayed")
	}
}

func TestMigrateRefusesNewer(t *testing.T) {
	for what, newer := range map[string]func(db *sql.DB) error{
		"tables":  func(db *sql.DB) error { return migrate(t.Context(), db, []migration{createTables, addColumn("a")}, 1) },
		"objects": func(db *sql.DB) error { return migrate(t.Context(), db, []migration{createTables}, 2) },
	} {
		db := emptyDatabase(t)
		must(t, newer(db))
		before := versionsOf(t, db)
		err := migrate(t.Context(), db, []migration{createTables}, 1)
		if err == nil {
			t.Errorf("newer %s: no error", what)
			continue
		}
		wantText(t, err.Error(), "a newer meshi wrote it", what+" 2", "this meshi knows tables 1, objects 1", "Start that version or a later one")
		if after := versionsOf(t, db); after != before {
			t.Errorf("newer %s: the versions %+v became %+v", what, before, after)
		}
	}
}

func emptyDatabase(t *testing.T) *sql.DB {
	t.Helper()
	writer, readers, err := connect(testOptions(t).File)
	must(t, err)
	t.Cleanup(func() { must(t, errors.Join(readers.Close(), writer.Close())) })
	return writer
}

func versionsOf(t *testing.T, db *sql.DB) versions {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	must(t, err)
	defer func() { _ = tx.Rollback() }()
	v, err := readVersions(t.Context(), tx)
	must(t, err)
	return v
}

// TestOpenNewerDatabase: a meshi that is too old says so and what to do,
// and touches nothing.
func TestOpenNewerDatabase(t *testing.T) {
	opts := testOptions(t)
	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newHost("robot-main-1")))
	closeTest(t, s)
	changeClosed(t, opts.File, `UPDATE meta SET object_version = object_version + 1`)
	before := rawFiles(t, opts.File)
	wantText(t, refused(t, opts), "opening the database ", "meshi.db", "a newer meshi wrote it", "Start that version or a later one")
	if rawFiles(t, opts.File) != before {
		t.Error("the refused database has changed")
	}
	changeClosed(t, opts.File, `UPDATE meta SET object_version = object_version - 1`)
	must(t, newClient(t, openTest(t, opts)).Get(t.Context(), client.ObjectKeyFromObject(newHost("robot-main-1")), newHost("")))
}

func TestOpenForeignDatabase(t *testing.T) {
	for _, stmt := range []string{`CREATE TABLE songs (id INTEGER)`, `CREATE TABLE meta (id INTEGER)`, `CREATE TABLE meta (id INTEGER, schema_version INTEGER, object_version INTEGER)`} {
		opts := testOptions(t)
		changeClosed(t, opts.File, stmt)
		wantText(t, refused(t, opts), "not one of meshi's")
	}
}

// TestNewDefaults: objects from before a change of the CRD get its
// defaults, and lose the fields it no longer has, when they are read.
func TestNewDefaults(t *testing.T) {
	opts := testOptions(t)
	s := openTest(t, opts)
	c := newClient(t, s)
	o := newHost("robot-main-1")
	o.Spec.Description = "from before"
	must(t, c.Create(t.Context(), o))
	closeTest(t, s)

	const file = "infrastructure.cluster.x-k8s.io_meshihosts.yaml"
	opts.CRDs = changedCRD(t, file, func(spec map[string]any) {
		delete(spec, "description")
		spec["maintenance"].(map[string]any)["default"] = true
	})
	c = newClient(t, openTest(t, opts))
	var list v1alpha1.MeshiHostList
	must(t, c.List(t.Context(), &list))
	if len(list.Items) != 1 || !list.Items[0].Spec.Maintenance || list.Items[0].Spec.Description != "" {
		t.Errorf("the list has %+v", list.Items)
	}
	must(t, c.Get(t.Context(), client.ObjectKeyFromObject(o), o))
	if !o.Spec.Maintenance || o.Spec.Description != "" {
		t.Errorf("the host is %+v", o.Spec)
	}
}

// TestStricterRules: an object from before a stricter CRD can still be
// changed elsewhere, and its status written, as long as the change leaves
// alone what the new rules refuse (the API server calls it ratcheting).
func TestStricterRules(t *testing.T) {
	opts := testOptions(t)
	s := openTest(t, opts)
	o := newHost("robot-main-1")
	o.Spec.Description = "from before the rules"
	must(t, newClient(t, s).Create(t.Context(), o))
	closeTest(t, s)

	for what, rule := range map[string]map[string]any{
		"a limit of the schema": {"maxLength": 10},
		"a CEL rule": {"x-kubernetes-validations": []any{
			map[string]any{"rule": "self.size() <= 10", "message": "must be short"},
		}},
	} {
		t.Run(what, func(t *testing.T) {
			opts := opts
			opts.CRDs = changedCRD(t, "infrastructure.cluster.x-k8s.io_meshihosts.yaml", func(spec map[string]any) {
				maps.Copy(spec["description"].(map[string]any), rule)
			})
			s := openTest(t, opts)
			defer closeTest(t, s)
			c := newClient(t, s)
			patch := func(body string) error {
				return c.Patch(t.Context(), newHost(o.Name), client.RawPatch(mergePatch, []byte(body)), client.DryRunAll)
			}
			must(t, patch(`{"spec":{"maintenance":true}}`))
			must(t, patch(`{"spec":{"description":"short"}}`))
			must(t, c.Status().Patch(t.Context(), newHost(o.Name), client.RawPatch(mergePatch, []byte(`{"status":{"phase":"Available"}}`)), client.DryRunAll))
			if err := patch(`{"spec":{"description":"another that is too long"}}`); !apierrors.IsInvalid(err) {
				t.Errorf("a new value against the rule: %v", err)
			} else {
				wantText(t, err.Error(), "spec.description")
			}
			late := newHost("robot-main-2")
			late.Spec.Description = o.Spec.Description
			if err := c.Create(t.Context(), late); !apierrors.IsInvalid(err) {
				t.Errorf("a new object with the old value: %v", err)
			}
		})
	}
}

// TestStricterLists is the same for a list that becomes a set.
func TestStricterLists(t *testing.T) {
	const file = "auth.meshi.zhurko.de_meshirolebindings.yaml"
	opts := testOptions(t)
	strict := opts.CRDs
	opts.CRDs = changedCRD(t, file, func(spec map[string]any) {
		delete(spec["namespaces"].(map[string]any), "x-kubernetes-list-type")
	})
	binding := func() *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "auth.meshi.zhurko.de/v1alpha1", "kind": "MeshiRoleBinding",
			"metadata": map[string]any{"namespace": testNamespace, "name": "team-a"},
			"spec": map[string]any{
				"role": "viewer", "namespaces": []any{"team-a", "team-a"},
				"subjects": []any{map[string]any{"kind": "User", "name": "alice"}},
			},
		}}
	}
	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), binding()))
	closeTest(t, s)

	opts.CRDs = strict
	c := newClient(t, openTest(t, opts))
	patch := func(body string) error {
		return c.Patch(t.Context(), binding(), client.RawPatch(mergePatch, []byte(body)))
	}
	must(t, patch(`{"spec":{"role":"operator"}}`))
	must(t, patch(`{"spec":{"namespaces":["team-a"]}}`))
	if err := patch(`{"spec":{"namespaces":["team-a","team-a"]}}`); !apierrors.IsInvalid(err) {
		t.Errorf("a new duplicate: %v", err)
	} else {
		wantText(t, err.Error(), "spec.namespaces[1]", "Duplicate value")
	}
}

// changedCRD is the repository's CRDs, with the properties of the spec in
// one file changed.
func changedCRD(t *testing.T, file string, change func(properties map[string]any)) fs.FS {
	t.Helper()
	out := fstest.MapFS{}
	files, err := fs.Glob(meshiCRDs(t), "*.yaml")
	must(t, err)
	for _, name := range files {
		b, err := fs.ReadFile(meshiCRDs(t), name)
		must(t, err)
		if name == file {
			var c map[string]any
			must(t, yaml.Unmarshal(b, &c))
			v := c["spec"].(map[string]any)["versions"].([]any)[0].(map[string]any)
			spec := v["schema"].(map[string]any)["openAPIV3Schema"].(map[string]any)["properties"].(map[string]any)["spec"].(map[string]any)
			change(spec["properties"].(map[string]any))
			b, err = yaml.Marshal(c)
			must(t, err)
		}
		out[name] = &fstest.MapFile{Data: b}
	}
	if out[file] == nil {
		t.Fatalf("there is no %s", file)
	}
	return out
}

// TestWrongCRDs: the error names the file.
func TestWrongCRDs(t *testing.T) {
	hosts, err := fs.ReadFile(meshiCRDs(t), "infrastructure.cluster.x-k8s.io_meshihosts.yaml")
	must(t, err)
	for want, files := range map[string]fstest.MapFS{
		"x.yaml: error":                     {"x.yaml": {Data: []byte("spec: {unknown: true}")}},
		"x.yaml: the CRD \"things\" has no": {"x.yaml": {Data: []byte("metadata: {name: things}")}},
		"two definitions of meshihosts":     {"x.yaml": {Data: hosts}, "y.yaml": {Data: hosts}},
	} {
		opts := testOptions(t)
		opts.CRDs = files
		wantText(t, refused(t, opts), want)
	}
}

// TestNoRewrite: the package starts a newer meshi on the database by
// itself, so a version that rewrites a database has to leave a copy of it.
// None does so far.
func TestNoRewrite(t *testing.T) {
	if len(migrations) > 1 || objectVersion > 1 {
		t.Error(`this version changes older databases, and an older meshi does not open them any more. ` +
			`Have migrate leave a copy beside the database first, with a test in the place of this one, ` +
			`and say where it is in docs/install.md ("Update and go back") and docs/design.md ("Versions")`)
	}
}
