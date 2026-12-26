// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// firstNote is an object for a new database, a Lease that says word.
func firstNote(word string) *unstructured.Unstructured {
	o := &unstructured.Unstructured{}
	o.SetAPIVersion("coordination.k8s.io/v1")
	o.SetKind("Lease")
	o.SetNamespace(testNamespace)
	o.SetName("first")
	o.SetAnnotations(map[string]string{"word": word})
	return o
}

// TestFirst: a new database has the objects of Options.First from its first
// moment on, as others that a client has made. One that is there gets none.
func TestFirst(t *testing.T) {
	opts := fileOptions(t)
	opts.First = []*unstructured.Unstructured{firstNote("new")}
	s := openTest(t, opts)
	c := newClient(t, s)
	key := client.ObjectKey{Namespace: testNamespace, Name: "first"}
	var got coordinationv1.Lease
	must(t, c.Get(t.Context(), key, &got))
	if got.Annotations["word"] != "new" || got.UID == "" || got.ResourceVersion == "" || got.CreationTimestamp.IsZero() || len(got.ManagedFields) == 0 {
		t.Errorf("the object is %+v", got)
	}
	// It changes as every other object does.
	got.Annotations["word"] = "changed"
	must(t, c.Update(t.Context(), &got))
	closeTest(t, s)

	s = openTest(t, opts)
	c = newClient(t, s)
	must(t, c.Get(t.Context(), key, &got))
	if got.Annotations["word"] != "changed" {
		t.Errorf("the second start has written the object again: %v", got.Annotations)
	}
	must(t, c.Delete(t.Context(), &got))
	closeTest(t, s)
	s = openTest(t, opts)
	if err := newClient(t, s).Get(t.Context(), key, &got); !apierrors.IsNotFound(err) {
		t.Errorf("an object that was deleted is there again: %v", err)
	}
	if firstNote("new").GetUID() != "" || opts.First[0].GetUID() != "" {
		t.Error("the caller's object has changed")
	}
}

// TestFirstOnReleases: a database that a release has left is not new, also
// when it is brought up to date.
func TestFirstOnReleases(t *testing.T) {
	for _, release := range []string{"v0.1.0-rc.4", "v0.1.0-rc.5"} {
		opts := fileOptions(t)
		opts.First = []*unstructured.Unstructured{firstNote("new")}
		statements, err := os.ReadFile(filepath.Join("testdata", release+".sql"))
		must(t, err)
		db, err := sql.Open("sqlite", dataSource(opts.File, nil))
		must(t, err)
		_, err = db.ExecContext(t.Context(), string(statements))
		must(t, errors.Join(err, db.Close()))
		s := openTest(t, opts)
		var got coordinationv1.Lease
		if err := newClient(t, s).Get(t.Context(), client.ObjectKey{Namespace: testNamespace, Name: "first"}, &got); !apierrors.IsNotFound(err) {
			t.Errorf("%s: %+v, %v", release, got, err)
		}
	}
}

// TestFirstBeforeAnUpdate: a later version of the tables does not make an old
// database a new one: only the step that makes the tables stores the objects.
func TestFirstBeforeAnUpdate(t *testing.T) {
	opts := fileOptions(t)
	begun := 0
	steps := beginningWith(append(slices.Clone(migrations), addColumn("a")), func(context.Context, transaction) error {
		begun++
		return nil
	})
	s := openTest(t, opts)
	closeTest(t, s)
	must(t, catchUpTo(t, opts, steps))
	if begun != 0 {
		t.Error("a database that was brought up to date began anew")
	}
	opts = fileOptions(t)
	must(t, os.WriteFile(opts.File, nil, 0o600))
	must(t, catchUpTo(t, opts, steps))
	if begun != 1 {
		t.Errorf("a new database began %d times", begun)
	}
}

// TestFirstWithTheTables: the tables are there with the objects or not at all.
// When the objects cannot be stored, the database stays a new one.
func TestFirstWithTheTables(t *testing.T) {
	opts := fileOptions(t)
	unknown := firstNote("new")
	unknown.SetKind("Nothing")
	odd := firstNote("new")
	odd.Object["spec"] = map[string]any{"nothing": "known"}
	nameless := firstNote("new")
	nameless.SetName("")
	for want, bad := range map[string]*unstructured.Unstructured{"there is no such kind": unknown, "unknown fields": odd, "name": nameless} {
		opts.First = []*unstructured.Unstructured{firstNote("half"), bad}
		if s, err := Open(t.Context(), opts); err == nil {
			closeTest(t, s)
			t.Fatalf("it opens with %v", bad)
		} else if !strings.Contains(err.Error(), want) {
			t.Errorf("the error is %v, want %q", err, want)
		}
	}
	opts.First = []*unstructured.Unstructured{firstNote("whole")}
	s := openTest(t, opts)
	var got coordinationv1.Lease
	must(t, newClient(t, s).Get(t.Context(), client.ObjectKey{Namespace: testNamespace, Name: "first"}, &got))
	if got.Annotations["word"] != "whole" {
		t.Errorf("a start that failed has left %v", got.Annotations)
	}
}

// TestFirstOnPostgres: several meshis would make the tables there at once. It
// is refused before anything is reached until somebody has thought of that.
func TestFirstOnPostgres(t *testing.T) {
	_, err := Open(t.Context(), Options{Postgres: &Postgres{}, First: []*unstructured.Unstructured{firstNote("new")}, CRDs: meshiCRDs(t), KeyFile: filepath.Join(t.TempDir(), "key")})
	if err == nil || !strings.Contains(err.Error(), "Options.First") {
		t.Errorf("the error is %v", err)
	}
}
