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
	"fmt"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// TestObjectVersion makes every change of the CRDs a decision about the
// version of the objects.
func TestObjectVersion(t *testing.T) {
	if text := undecided(formats, len(migrations), hashCRDs(t, meshiCRDs(t))); text != "" {
		t.Error(text)
	}
}

// undecided says what somebody has to do who has changed the CRDs, whose
// hash is crds, or the tables, or whose change a release has overtaken, and
// nothing when it is done.
func undecided(formats []format, tables int, crds string) string {
	const where = "In internal/sqlstore/version.go, "
	for i, f := range formats[1:] {
		if f.release == "" {
			return fmt.Sprintf(where+`line %d of formats has no name of a
release, and only the first may be without one. A merge has left it there:
take the lines of main, and run the test again.
`, i+2)
		}
	}
	now, last := formats[0], formats[1]
	overtaken := now.after != last.release
	if now.tables == tables && now.crds == crds && !overtaken {
		return ""
	}
	line := func(objects int, after string) string {
		return fmt.Sprintf("\n\t{versions{%d, %d}, %q, %q, \"\"},\n", tables, objects, crds, after)
	}
	// choice leaves the decision to a person, for what has changed since the
	// release of before.
	choice := func(before format) string {
		return fmt.Sprintf(`

An older meshi must not write the objects when it would drop, misread or
leave behind something: after a new kind, a new field, a new value of an enum,
a wider range, or another meaning of something old. Then the version of the
objects goes up by one. For another description, a narrower rule or a new
default it stays. The package's comment has the rule.

Decide for all that has changed since %[1]s, not for your change alone:

	git diff %[1]s -- config/crd/bases

When an older meshi must not write the objects:
%[2]s
and when it may:
%[3]s`, before.release, line(before.objects+1, before.release), line(before.objects, before.release))
	}
	const changed = "The CRDs or the tables have changed. In internal/sqlstore/version.go,\n"
	switch {
	case overtaken:
		return fmt.Sprintf(where+`the version of the objects in the first line
of formats, %d, was decided after the release %q, and %s has been released
since. That has written databases of the version %d. So decide anew, and put
the new line in the place of the first.`, now.objects, now.after, last.release, last.objects) + choice(last)
	case now.release != "":
		return fmt.Sprintf(changed+`the first line of formats has the name of a
release: %s has written databases of the version %d, so that line stays as it
is, and a new one goes in front of it.`, now.release, now.objects) + choice(now)
	case now.objects > last.objects:
		return fmt.Sprintf(changed+`the first line of formats has no name of a
release: no release has written databases of the version %d yet. It is above
that of %s already, and all changes until the next release share it. So only
the hash is new, whatever has changed:
%s`, now.objects, last.release, line(now.objects, now.after))
	}
	return fmt.Sprintf(changed+`the first line of formats has no name of a
release, but still the version of the objects of %s, %d: the changes since then
were such that an older meshi may go on writing.`, last.release, last.objects) + choice(last)
}

// TestUndecided goes through what can be in version.go when the CRDs change.
func TestUndecided(t *testing.T) {
	released := []format{{versions{1, 3}, "c", "v0.2.0", "v0.3.0"}, {versions{1, 2}, "b", "", "v0.2.0"}}
	raised := append([]format{{versions{1, 4}, "d", "v0.3.0", ""}}, released...)
	harmless := append([]format{{versions{1, 3}, "d", "v0.3.0", ""}}, released...)
	either := []string{"a new kind, a new field", "git diff v0.3.0 -- config/crd/bases", `{versions{1, 4}, "new", "v0.3.0", ""},`, `{versions{1, 3}, "new", "v0.3.0", ""},`}
	for name, c := range map[string]struct {
		formats []format
		tables  int
		crds    string
		want    []string // nothing to do without
		lacks   string
	}{
		"as released":                   {released, 1, "c", nil, ""},
		"decided":                       {raised, 1, "d", nil, ""},
		"after a release":               {released, 1, "new", append([]string{"v0.3.0 has written databases of the version 3"}, either...), ""},
		"another raise is there":        {raised, 1, "new", []string{"no release has written databases of the version 4 yet", "above\nthat of v0.3.0 already", `{versions{1, 4}, "new", "v0.3.0", ""},`}, "{1, 5}"},
		"another harmless one is there": {harmless, 1, "new", append([]string{"still the version of the objects of v0.3.0, 3"}, either...), ""},
		"the tables after a release":    {released, 2, "c", []string{"v0.3.0 has written", `{versions{2, 3}, "c", "v0.3.0", ""},`}, ""},
	} {
		got := undecided(c.formats, c.tables, c.crds)
		if (got == "") != (len(c.want) == 0) || c.lacks != "" && strings.Contains(got, c.lacks) {
			t.Errorf("%s: %s", name, got)
		}
		wantText(t, got, c.want...)
	}
}

// inReleases is the line of testdata/releases.txt for the format of a
// release.
func inReleases(f format) string {
	return fmt.Sprintf("%s tables %d objects %d crds %s", f.release, f.tables, f.objects, f.crds)
}

// notAsReleased says which lines of formats are not what the releases have
// written. Those are the lines of testdata/releases.txt, which no change of
// the CRDs touches, and so no merge either.
func notAsReleased(formats []format, releases []string) string {
	var out strings.Builder
	var lines []string
	for _, f := range formats {
		if f.release != "" {
			lines = append(lines, inReleases(f))
		}
	}
	for _, l := range releases {
		if !slices.Contains(lines, l) {
			fmt.Fprintf(&out, "a release has written this format, and formats in internal/sqlstore/version.go has not got it any more. "+
				"Put its line back as it was; what has changed since then goes into a line in front of it:\n\n\t%s\n\n", l)
		}
	}
	for _, l := range lines {
		if !slices.Contains(releases, l) {
			fmt.Fprintf(&out, "internal/sqlstore/testdata/releases.txt has no such line. Only a new release adds it "+
				"(\"Releasing\" in docs/development.md):\n\n\t%s\n\n", l)
		}
	}
	return out.String()
}

// TestOvertaken: a pull request has changed the CRDs, and v0.2.0 was
// released before it was merged. Whatever a person makes of the conflict,
// the tests pass only with a version that was decided after that release,
// and with the lines of the releases as they were: v0.2.0 would open the
// newer database otherwise, and drop what it does not know.
func TestOvertaken(t *testing.T) {
	first := format{versions{1, 1}, "first", "", "v0.1.0"}
	second := format{versions{1, 2}, "second", "v0.1.0", "v0.2.0"}
	releases := []string{inReleases(second), inReleases(first)}
	mine := format{versions{1, 2}, "merged", "v0.1.0", ""}
	anew := []string{`of formats, 2, was decided after the release "v0.1.0", and v0.2.0 has been released`, "git diff v0.2.0 -- config/crd/bases", `{versions{1, 3}, "merged", "v0.2.0", ""},`, `{versions{1, 2}, "merged", "v0.2.0", ""},`}
	for name, c := range map[string]struct {
		formats []format
		want    []string // it is right without
	}{
		"both lines stay":                    {[]format{mine, second, first}, anew},
		"both, and the next release has it":  {[]format{{mine.versions, mine.crds, mine.after, "v0.3.0"}, second, first}, anew},
		"both, the other way round":          {[]format{second, mine, first}, []string{"line 2 of formats has no name of a\nrelease", "take the lines of main"}},
		"the release gets the new hash":      {[]format{{second.versions, mine.crds, second.after, second.release}, first}, []string{"not got it any more", inReleases(second)}},
		"the release gets a new number, too": {[]format{{versions{1, 3}, mine.crds, second.after, second.release}, first}, []string{"not got it any more", inReleases(second)}},
		"the release's line is lost":         {[]format{mine, first}, []string{"not got it any more", inReleases(second)}},
		"decided anew, with a raise":         {[]format{{versions{1, 3}, mine.crds, "v0.2.0", ""}, second, first}, nil},
		"decided anew, without one":          {[]format{{versions{1, 2}, mine.crds, "v0.2.0", ""}, second, first}, nil},
		"released, and not noted":            {[]format{{versions{1, 3}, mine.crds, "v0.2.0", "v0.3.0"}, second, first}, []string{"releases.txt has no such line", "v0.3.0 tables 1 objects 3 crds merged"}},
	} {
		got := undecided(c.formats, 1, mine.crds) + notAsReleased(c.formats, releases)
		if (got == "") != (len(c.want) == 0) {
			t.Errorf("%s: %q", name, got)
		}
		wantText(t, got, c.want...)
	}
}

// TestFormats: only the first line of formats may be without a release, the
// version of the objects goes up by one from release to release at most, and
// the lines of the releases are what those have written. Each release has a
// line: without it nobody would see that its version is taken. That it is
// there the tests of the release itself make sure of, for which GitHub names
// the tag, and the README, while it names the newest release.
func TestFormats(t *testing.T) {
	if got := formats[0].versions; got.tables != len(migrations) || got.objects != objectVersion {
		t.Errorf("the first line says %+v, and this meshi writes tables %d, objects %d", got, len(migrations), objectVersion)
	}
	seen := map[string]bool{}
	for i, f := range formats {
		if f.release == "" && i > 0 || seen[f.release] {
			t.Errorf("line %d: the release %q is missing or there twice", i+1, f.release)
		}
		seen[f.release] = true
		if i+1 == len(formats) {
			break
		}
		before := formats[i+1]
		if f.after != before.release {
			t.Errorf("line %d: its version was decided after the release %q, and the one before it is %q", i+1, f.after, before.release)
		}
		if d := f.objects - before.objects; d < 0 || d > 1 {
			t.Errorf("line %d: the version of the objects is %d after %d: all changes between two releases share one step", i+1, f.objects, before.objects)
		}
		if f.tables < before.tables {
			t.Errorf("line %d: the version of the tables is %d after %d", i+1, f.tables, before.tables)
		}
	}
	text, err := os.ReadFile("testdata/releases.txt")
	must(t, err)
	releases := slices.DeleteFunc(strings.Split(string(text), "\n"), func(l string) bool { return l == "" || strings.HasPrefix(l, "#") })
	if text := notAsReleased(formats, releases); text != "" {
		t.Error(text)
	}
	if tag := os.Getenv("GITHUB_REF_NAME"); os.Getenv("GITHUB_REF_TYPE") == "tag" && formats[0].release != tag {
		t.Errorf("this is the release %s, and the first line of formats in internal/sqlstore/version.go has the release %q: "+
			"see \"Releasing\" in docs/development.md", tag, formats[0].release)
	}
	readme, err := os.ReadFile("../../README.md")
	must(t, err)
	if m := regexp.MustCompile(`The newest is (v[^,\s]+)`).FindSubmatch(readme); m != nil && !seen[string(m[1])] {
		t.Errorf("README.md names the release %s, and formats in internal/sqlstore/version.go has no line of it", m[1])
	}
}

// hashCRDs is the SHA-256 of what the CRDs say about the objects that a database
// keeps: without the descriptions, and without what controller-gen notes about itself.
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
		if meta, _ := c["metadata"].(map[string]any); meta != nil {
			if name, _ := meta["name"].(string); notKept[name] {
				continue
			}
		}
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

// unkept lets migrate go on without a copy: catchUp makes that (update_test.go).
func unkept(versions) error { return nil }

// TestMigrate goes from every earlier version to the last.
func TestMigrate(t *testing.T) {
	steps := []migration{createTables, addColumn("a"), addColumn("b")}
	for from := range len(steps) + 1 {
		db := emptyDatabase(t)
		if from > 0 {
			must(t, migrate(t.Context(), db, steps[:from], 1, unkept))
		}
		must(t, migrate(t.Context(), db, steps, 2, unkept))
		must(t, migrate(t.Context(), db, steps, 2, unkept)) // again, with nothing to do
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
	must(t, migrate(t.Context(), db, migrations, 1, unkept))
	broken := func(context.Context, *sql.Tx) error { return errors.New("broken") }
	err := migrate(t.Context(), db, append(migrations[:len(migrations):len(migrations)], addColumn("a"), broken), 2, unkept)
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
		"tables": func(db *sql.DB) error {
			return migrate(t.Context(), db, []migration{createTables, addColumn("a")}, 1, unkept)
		},
		"objects": func(db *sql.DB) error { return migrate(t.Context(), db, []migration{createTables}, 2, unkept) },
	} {
		db := emptyDatabase(t)
		must(t, newer(db))
		before := versionsOf(t, db)
		err := migrate(t.Context(), db, []migration{createTables}, 1, unkept)
		if err == nil {
			t.Errorf("newer %s: no error", what)
			continue
		}
		wantText(t, err.Error(), "a newer meshi wrote it", what+" 2", "this meshi knows tables 1, objects 1", "Start that version or a later one", "'meshi database restore'", "<database>.for-<version>-<time>")
		if after := versionsOf(t, db); after != before {
			t.Errorf("newer %s: the versions %+v became %+v", what, before, after)
		}
	}
}

func emptyDatabase(t *testing.T) *sql.DB {
	t.Helper()
	writer, readers, err := connect(fileOptions(t).File)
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
	changeUnopened(t, opts, `UPDATE meta SET object_version = object_version + 1`)
	says, state := []string{"meshi.db", "a newer meshi wrote it", "Start that version or a later one"}, func() string { return rawFiles(t, opts.File) }
	if onPostgres() {
		says, state = []string{opts.Postgres.Database, "a newer meshi", "has taken it over", "update this one"}, func() string { return schemaOf(t, opts) }
	}
	before := state()
	wantText(t, refused(t, opts), append(says, "opening the database ")...)
	if state() != before {
		t.Error("the refused database has changed")
	}
	changeUnopened(t, opts, `UPDATE meta SET object_version = object_version - 1`)
	must(t, newClient(t, openTest(t, opts)).Get(t.Context(), client.ObjectKeyFromObject(newHost("robot-main-1")), newHost("")))
}

func TestOpenForeignDatabase(t *testing.T) {
	for _, stmt := range []string{`CREATE TABLE songs (id INTEGER)`, `CREATE TABLE meta (id INTEGER)`, `CREATE TABLE meta (id INTEGER, schema_version INTEGER, object_version INTEGER)`} {
		opts := testOptions(t)
		changeUnopened(t, opts, stmt)
		want := "not one of meshi's"
		if onPostgres() {
			want = "it is not a database for this meshi"
		}
		wantText(t, refused(t, opts), want)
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
