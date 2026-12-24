// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/config/crd"
)

// logLines is a logger whose lines a test can read.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logger() logr.Logger {
	return funcr.New(func(_, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lines = append(l.lines, args)
	}, funcr.Options{Verbosity: 10})
}

func (l *logLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// testOptions are the options of a database in a directory of the test.
func testOptions(t testing.TB) Options {
	t.Helper()
	dir := t.TempDir()
	return Options{File: filepath.Join(dir, "meshi.db"), KeyFile: filepath.Join(dir, "meshi.key"), CRDs: meshiCRDs(t)}
}

// meshiCRDs are the CRD files of the repository.
func meshiCRDs(t testing.TB) fs.FS {
	t.Helper()
	sub, err := fs.Sub(crd.Bases, "bases")
	if err != nil {
		t.Fatal(err)
	}
	return sub
}

// openTest opens a database and closes it after the test, unless the test
// does.
func openTest(t testing.TB, opts Options) *Store {
	t.Helper()
	s, err := Open(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeTest(t, s) })
	return s
}

// sqliteOf is what s has of SQLite.
func sqliteOf(s *Store) *sqliteDialect { return s.db.(*sqliteDialect) }

func closeTest(t testing.TB, s *Store) {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Errorf("closing the database: %v", err)
	}
}

// refused opens a database that must not open, and returns why.
func refused(t *testing.T, opts Options) string {
	t.Helper()
	s, err := Open(t.Context(), opts)
	if err == nil {
		closeTest(t, s)
		t.Fatal("the database opened")
	}
	return err.Error()
}

// newClient is a client of the database.
func newClient(t testing.TB, s *Store) client.WithWatch {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(scheme), v1alpha1.AddToScheme(scheme)); err != nil {
		t.Fatal(err)
	}
	cfg := s.RESTConfig("test")
	cfg.QPS = -1
	c, err := client.NewWithWatch(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const (
	testNamespace = "meshi"
	mergePatch    = types.MergePatchType
)

// listOptionsAt are the options of a watch that begins after rv.
func listOptionsAt(rv string) *metav1.ListOptions { return &metav1.ListOptions{ResourceVersion: rv} }

func newAccount(name string) *v1alpha1.MeshiAccount {
	return &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: name},
		Spec:       v1alpha1.MeshiAccountSpec{Type: v1alpha1.ProviderHetznerRobot, CredentialsRef: v1alpha1.SecretReference{Name: name + "-credentials"}},
	}
}

func newCoreEvent(name string) *corev1.Event {
	return &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Namespace: testNamespace, Name: name},
		InvolvedObject: corev1.ObjectReference{Kind: "MeshiHost", Namespace: testNamespace, Name: "robot-main-1"}, Reason: "Tested",
	}
}

func newHost(name string) *v1alpha1.MeshiHost {
	return &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: name},
		Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "robot-main"}, ServerID: "2345678"},
	}
}

func newSecret(name, value string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: name}, Data: map[string][]byte{"password": []byte(value)}}
}

// must fails the test at once on an error.
func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// wantText fails the test when text lacks one of parts.
func wantText(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("%q lacks %q", text, part)
		}
	}
}

// change runs a statement on a database that is closed, past the store.
func changeClosed(t *testing.T, file, query string, args ...any) {
	t.Helper()
	writer, readers, err := connect(file)
	must(t, err)
	_, err = writer.ExecContext(t.Context(), query, args...)
	must(t, errors.Join(err, readers.Close(), writer.Close()))
}

// rawFiles is everything the database has written beside and in file: the
// database, its log, its index and its lock.
func rawFiles(t *testing.T, file string) string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(filepath.Dir(file), filepath.Base(file)+"*"))
	must(t, err)
	var all strings.Builder
	for _, name := range names {
		b, err := os.ReadFile(name)
		must(t, err)
		all.Write(b)
	}
	return all.String()
}
