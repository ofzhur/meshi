// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package testenv gives a test suite the API that meshi keeps its objects
// in, on either of its stores: a real kube-apiserver with etcd (envtest), or
// a database of internal/sqlstore, on SQLite or PostgreSQL.
//
// MESHI_TEST_STORE selects the store, for a whole run of go test:
//
//   - envtest, or nothing: kube-apiserver and etcd. They must be in
//     KUBEBUILDER_ASSETS (make envtest), else the suites skip when nothing
//     selects a store, and fail when envtest is selected.
//   - sqlite: a database in a temporary directory. It needs nothing.
//   - postgres: a database of its own on the server that MESHI_TEST_POSTGRES
//     names (internal/testpostgres). Without a server the suites fail.
//
// Only tests read that variable and import this package.
package testenv

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/ofzhur/meshi/internal/sqlstore"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

// Store is one of the stores.
type Store string

// The stores, as MESHI_TEST_STORE names them.
const (
	Kubernetes Store = "envtest"
	SQLite     Store = "sqlite"
	Postgres   Store = "postgres"
)

// storeVariable is the environment variable that selects the store.
const storeVariable = "MESHI_TEST_STORE"

// assetsVariable is the environment variable that names the directory of
// kube-apiserver and etcd, and noAssets is what a test says without it.
const (
	assetsVariable = "KUBEBUILDER_ASSETS"
	noAssets       = assetsVariable + " is not set: this test needs kube-apiserver and etcd (make test sets it to bin/k8s/<version>), or " +
		storeVariable + "=" + string(SQLite)
)

// Selected is the store that MESHI_TEST_STORE selects.
func Selected() (Store, error) {
	switch s := Store(os.Getenv(storeVariable)); s {
	case "", Kubernetes:
		return Kubernetes, nil
	case SQLite, Postgres:
		return s, nil
	default:
		return "", fmt.Errorf("%s=%s: there are %s, %s and %s", storeVariable, s, Kubernetes, SQLite, Postgres)
	}
}

// OnDatabase says whether MESHI_TEST_STORE selects a database, and not
// Kubernetes.
func OnDatabase() bool {
	s, err := Selected()
	return err == nil && s != Kubernetes
}

// Database is the store for a test that needs a database whatever the run is
// for: the one that MESHI_TEST_STORE selects, and SQLite in a run with
// Kubernetes.
func Database() Store {
	if s, err := Selected(); err == nil && s != Kubernetes {
		return s
	}
	return SQLite
}

// SkipReason says why this run has no Environment, and is empty when it
// has one. A wrong MESHI_TEST_STORE, or envtest without its binaries, is no
// reason to skip: Start fails with it, so that nobody takes a run without
// tests for a good one. It needs the parsed flags (flag.Parse in a
// TestMain).
func SkipReason() string {
	s, err := Selected()
	switch {
	case testing.Short():
		return "meshi's suites, which need a store, do not run with -short"
	case err == nil && s == Kubernetes && os.Getenv(storeVariable) == "" && os.Getenv(assetsVariable) == "":
		return noAssets
	}
	return ""
}

// Need skips the test when no Environment can start in this run.
func Need(t testing.TB) {
	t.Helper()
	if reason := SkipReason(); reason != "" {
		t.Skip(reason)
	}
}

// KubernetesOnly skips a test on a database that is about Kubernetes itself;
// reason says what of it the database does not have.
func KubernetesOnly(t testing.TB, reason string) {
	t.Helper()
	if OnDatabase() {
		t.Skip("only with Kubernetes: " + reason)
	}
}

// Environment is one running store with meshi's kinds. The fields before
// Config are set before Start.
type Environment struct {
	// CRDDirectoryPaths are the directories and files of the CRDs.
	CRDDirectoryPaths []string
	// ErrorIfCRDPathMissing is envtest's option; with a database a missing
	// path is always an error.
	ErrorIfCRDPathMissing bool
	// Scheme is the scheme that envtest installs the CRDs with.
	Scheme *runtime.Scheme
	// AdmissionPlugins are those of the API server that are not on by themselves.
	// A database has none.
	AdmissionPlugins []string
	// Store is the store to start, for a test that chooses one itself;
	// empty is the one that MESHI_TEST_STORE selects.
	Store Store
	// FeedDelay is how much later than usual every watch of Config gets
	// its events: a cache that reads them is behind by as much.
	FeedDelay time.Duration

	// Config is what Start returned.
	Config *rest.Config

	api *envtest.Environment
	db  *sqlstore.Store
	dir string
	// users has AddUser make one user after the other.
	users sync.Mutex
	// postgres is the database on a server, which drop removes.
	postgres testpostgres.Database
	drop     func() error
}

// Start starts the store and returns a client configuration with every
// right.
func (e *Environment) Start() (*rest.Config, error) {
	selected, err := Selected()
	if err != nil {
		return nil, err
	}
	e.Store = cmp.Or(e.Store, selected)
	if e.Store == Kubernetes {
		err = e.startAPIServer()
	} else {
		err = e.startDatabase()
	}
	if err != nil {
		return nil, errors.Join(err, e.Stop())
	}
	if e.FeedDelay > 0 {
		e.Config = delayWatches(e.Config, e.FeedDelay)
	}
	return e.Config, nil
}

func (e *Environment) startAPIServer() (err error) {
	if os.Getenv(assetsVariable) == "" {
		return errors.New(noAssets)
	}
	// envtest tries again by itself, but each time with the port that it chose
	// for etcd at first: when something else has taken that port since, only
	// another environment gets another one.
	for try := 1; ; try++ {
		e.api = &envtest.Environment{
			CRDDirectoryPaths:     e.CRDDirectoryPaths,
			ErrorIfCRDPathMissing: e.ErrorIfCRDPathMissing,
			Scheme:                e.Scheme,
		}
		if len(e.AdmissionPlugins) > 0 {
			e.api.ControlPlane.GetAPIServer().Configure().Append("enable-admission-plugins", e.AdmissionPlugins...)
		}
		if e.Config, err = e.api.Start(); err == nil || try == 3 {
			return err
		}
		if stopped := e.api.Stop(); stopped != nil {
			return errors.Join(err, stopped)
		}
	}
}

func (e *Environment) startDatabase() error {
	crds, err := readFiles(e.CRDDirectoryPaths)
	if err != nil {
		return err
	}
	if e.dir, err = os.MkdirTemp("", "meshi-testenv-"); err != nil {
		return err
	}
	opts := sqlstore.Options{KeyFile: filepath.Join(e.dir, "meshi.key"), CRDs: crds, Log: databaseLog(os.Stderr)}
	if e.Store == Postgres {
		if e.postgres, e.drop, err = testpostgres.Create(); err != nil {
			return err
		}
		opts.Postgres = Server(e.postgres)
	} else {
		opts.File = filepath.Join(e.dir, "meshi.db")
	}
	if e.db, err = sqlstore.Open(context.Background(), opts); err != nil {
		return err
	}
	// As an API server names a client without a field manager: after its
	// program.
	e.Config = e.db.RESTConfig(filepath.Base(os.Args[0]))
	return nil
}

// Server is db for sqlstore. The tests have no certificates, wherever their
// server is.
func Server(db testpostgres.Database) *sqlstore.Postgres {
	return &sqlstore.Postgres{Host: db.Host, Port: db.Port, User: db.User, Password: db.Password, Database: db.Database, TLS: "disable"}
}

// databaseLog writes the database's errors to w, and nothing else. Their
// causes are only there: the answer to a request does not name them, so
// without the log nobody could tell why a suite failed.
func databaseLog(w io.Writer) logr.Logger {
	return funcr.New(func(_, args string) {
		_, _ = fmt.Fprintln(w, "the database of the tests:", args)
	}, funcr.Options{LogTimestamp: true, Verbosity: -1}) // Info has the verbosity 0
}

// Stop stops the store and removes what it kept.
func (e *Environment) Stop() error {
	var errs []error
	if e.api != nil {
		errs = append(errs, e.api.Stop())
	}
	if e.db != nil {
		errs = append(errs, e.db.Close())
	}
	if e.drop != nil {
		errs = append(errs, e.drop())
	}
	if e.dir != "" {
		errs = append(errs, os.RemoveAll(e.dir))
	}
	return errors.Join(errs...)
}

// DatabaseFiles are the files the database is in, for a test that searches
// them for what must not be there; none with an API server. Those of
// PostgreSQL are on its server: with it, it is one file, which has everything
// that is in the tables now.
func (e *Environment) DatabaseFiles() ([]string, error) {
	if e.db == nil {
		return nil, nil
	}
	if e.Store == Postgres {
		text, err := testpostgres.Dump(e.postgres)
		if err != nil {
			return nil, err
		}
		file := filepath.Join(e.dir, "meshi.tables")
		return []string{file}, os.WriteFile(file, []byte(text), 0o600)
	}
	return filepath.Glob(filepath.Join(e.dir, "meshi.db*"))
}

// AddUser makes a Kubernetes user without any right. Parallel tests may
// call it, which envtest's own does not allow. A database has no users: see
// Forbidden.
func (e *Environment) AddUser(name string) (*rest.Config, error) {
	if e.api == nil {
		return nil, errors.New("a database has no Kubernetes users")
	}
	e.users.Lock()
	defer e.users.Unlock()
	u, err := e.api.AddUser(envtest.User{Name: name}, nil)
	if err != nil {
		return nil, err
	}
	return u.Config(), nil
}

// CreateNamespace creates ns. A database has no Namespaces, and takes
// objects in any: there it does nothing but make up the name that
// GenerateName asks for.
func CreateNamespace(ctx context.Context, c client.Client, ns *corev1.Namespace) error {
	err := c.Create(ctx, ns)
	if !meta.IsNoMatchError(err) {
		return err
	}
	if ns.Name == "" {
		ns.Name = newName(ns.GenerateName)
	}
	return nil
}

// madeUp are the names newName gave out in this process, which has its
// databases for itself.
var madeUp sync.Map

// newName is prefix with five random characters, as an API server makes
// it, and never the same name twice. An API server looks whether a name is
// taken; without that two tests of a suite with some 700 namespaces share
// one in about one run of sixty.
func newName(prefix string) string {
	for {
		name := prefix + rand.String(5)
		if _, taken := madeUp.LoadOrStore(name, true); !taken {
			return name
		}
	}
}

// readFiles is a file system of the files at paths, and of the YAML files
// in those that are directories.
func readFiles(paths []string) (fs.FS, error) {
	out := fstest.MapFS{}
	for _, p := range paths {
		files := []string{p}
		st, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if st.IsDir() {
			if files, err = filepath.Glob(filepath.Join(p, "*.yaml")); err != nil {
				return nil, err
			}
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				return nil, err
			}
			out[filepath.Base(f)] = &fstest.MapFile{Data: b}
		}
	}
	return out, nil
}
