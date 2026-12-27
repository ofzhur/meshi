// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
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
	"github.com/ofzhur/meshi/internal/testpostgres"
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

// onPostgres says that this run is for PostgreSQL. Every other one is for
// SQLite. (The variable is that of internal/testenv, which imports this
// package.)
func onPostgres() bool { return os.Getenv("MESHI_TEST_STORE") == "postgres" }

// testOptions are the options of a new database of the kind that this run is
// for.
func testOptions(t testing.TB) Options {
	t.Helper()
	opts := Options{KeyFile: filepath.Join(t.TempDir(), "meshi.key"), CRDs: meshiCRDs(t)}
	if !onPostgres() {
		opts.File = filepath.Join(filepath.Dir(opts.KeyFile), "meshi.db")
		return opts
	}
	db, drop, err := testpostgres.Create()
	must(t, err)
	t.Cleanup(func() { must(t, drop()) })
	opts.Postgres = onServer(db)
	return opts
}

// onServer is db for the store. The tests have no certificates, wherever their
// server is.
func onServer(db testpostgres.Database) *Postgres {
	return &Postgres{Host: db.Host, Port: db.Port, User: db.User, Password: db.Password, Database: db.Database, TLS: tlsOff}
}

// databaseOf is p for what the tests do on the server past the store.
func databaseOf(p *Postgres) testpostgres.Database {
	return testpostgres.Database{Host: p.Host, Port: p.Port, User: p.User, Password: p.Password, Database: p.Database}
}

// fileOptions are testOptions for a test that is about a file. A run for
// PostgreSQL has nothing to do with it.
func fileOptions(t testing.TB) Options {
	t.Helper()
	if onPostgres() {
		t.Skip("this test is about a database in a file")
	}
	return testOptions(t)
}

// postgresOptions are testOptions for a test that is about PostgreSQL.
func postgresOptions(t testing.TB) Options {
	t.Helper()
	if !onPostgres() {
		t.Skip("this test is about PostgreSQL: it runs with MESHI_TEST_STORE=postgres")
	}
	return testOptions(t)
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

// sqliteOf is what s has of SQLite, and postgresOf what it has of PostgreSQL.
func sqliteOf(s *Store) *sqliteDialect     { return s.db.(*sqliteDialect) }
func postgresOf(s *Store) *postgresDialect { return s.db.(*postgresDialect) }

// writerOf is the connection that s writes on.
func writerOf(s *Store) *sql.DB {
	if d, ok := s.db.(*postgresDialect); ok {
		return d.writer
	}
	return sqliteOf(s).writer
}

// changeDatabase runs a statement past the store, on whose own connection
// for the writes it is.
func changeDatabase(t *testing.T, s *Store, stmt string) {
	t.Helper()
	_, err := writerOf(s).ExecContext(t.Context(), stmt)
	must(t, err)
}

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

// fillDisk lets the writes of s fail as with a full disk, until it is called
// with false.
func fillDisk(t *testing.T, s *Store, full bool) {
	t.Helper()
	stmt := `PRAGMA max_page_count = 1000000`
	if full {
		stmt = `PRAGMA max_page_count = 1` // SQLite takes the pages there are
	}
	if onPostgres() {
		stmt = `DROP TRIGGER full_disk ON objects; DROP FUNCTION full_disk()`
		if full {
			stmt = `CREATE FUNCTION full_disk() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
				RAISE EXCEPTION 'could not extend file "base/1/2": No space left on device' USING ERRCODE = 'disk_full'; END $$;
				CREATE TRIGGER full_disk BEFORE INSERT ON objects EXECUTE FUNCTION full_disk()`
		}
	}
	changeDatabase(t, s, stmt)
}

// noTable is what the database says about a table that is not there.
func noTable(name string) string {
	if onPostgres() {
		return `relation "` + name + `" does not exist (SQLSTATE 42P01)`
	}
	return "no such table: " + name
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

// changeUnopened is changeClosed for a database of either kind.
func changeUnopened(t *testing.T, opts Options, stmt string) {
	t.Helper()
	if opts.Postgres != nil {
		must(t, testpostgres.Run(databaseOf(opts.Postgres), stmt))
		return
	}
	changeClosed(t, opts.File, stmt)
}

// changeClosed runs a statement on a database that is closed, past the
// store.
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
