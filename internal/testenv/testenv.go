// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package testenv gives a test suite the API that meshi keeps its objects
// in, on either of the two stores: a real kube-apiserver with etcd
// (envtest), or the SQLite database of internal/sqlstore.
//
// MESHI_TEST_STORE selects the store, for a whole run of go test:
//
//   - envtest, or nothing: kube-apiserver and etcd. They must be in
//     KUBEBUILDER_ASSETS (make envtest), else the suites skip when nothing
//     selects a store, and fail when envtest is selected.
//   - sqlite: a database in a temporary directory. It needs nothing.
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
)

// Store is one of the two stores.
type Store string

// The stores, as MESHI_TEST_STORE names them.
const (
	Kubernetes Store = "envtest"
	SQLite     Store = "sqlite"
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
	case SQLite:
		return SQLite, nil
	default:
		return "", fmt.Errorf("%s=%s: there are %s and %s", storeVariable, s, Kubernetes, SQLite)
	}
}

// OnSQLite says whether MESHI_TEST_STORE selects SQLite.
func OnSQLite() bool {
	s, err := Selected()
	return err == nil && s == SQLite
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

// KubernetesOnly skips a test on SQLite that is about Kubernetes itself;
// reason says what of it the database does not have.
func KubernetesOnly(t testing.TB, reason string) {
	t.Helper()
	if OnSQLite() {
		t.Skip("only with Kubernetes: " + reason)
	}
}

// Environment is one running store with meshi's kinds. The fields before
// Config are set before Start.
type Environment struct {
	// CRDDirectoryPaths are the directories and files of the CRDs.
	CRDDirectoryPaths []string
	// ErrorIfCRDPathMissing is envtest's option; on SQLite a missing path
	// is always an error.
	ErrorIfCRDPathMissing bool
	// Scheme is the scheme that envtest installs the CRDs with.
	Scheme *runtime.Scheme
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
}

// Start starts the store and returns a client configuration with every
// right.
func (e *Environment) Start() (*rest.Config, error) {
	selected, err := Selected()
	if err != nil {
		return nil, err
	}
	e.Store = cmp.Or(e.Store, selected)
	if e.Store == SQLite {
		err = e.startDatabase()
	} else {
		err = e.startAPIServer()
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
	e.api = &envtest.Environment{
		CRDDirectoryPaths:     e.CRDDirectoryPaths,
		ErrorIfCRDPathMissing: e.ErrorIfCRDPathMissing,
		Scheme:                e.Scheme,
	}
	e.Config, err = e.api.Start()
	return err
}

func (e *Environment) startDatabase() error {
	crds, err := readFiles(e.CRDDirectoryPaths)
	if err != nil {
		return err
	}
	if e.dir, err = os.MkdirTemp("", "meshi-testenv-"); err != nil {
		return err
	}
	e.db, err = sqlstore.Open(context.Background(), sqlstore.Options{
		File: filepath.Join(e.dir, "meshi.db"), KeyFile: filepath.Join(e.dir, "meshi.key"), CRDs: crds, Log: databaseLog(os.Stderr),
	})
	if err != nil {
		return err
	}
	// As an API server names a client without a field manager: after its
	// program.
	e.Config = e.db.RESTConfig(filepath.Base(os.Args[0]))
	return nil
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
	if e.dir != "" {
		errs = append(errs, os.RemoveAll(e.dir))
	}
	return errors.Join(errs...)
}

// DatabaseFiles are the files the database is in, for a test that searches
// them for what must not be there; none with an API server.
func (e *Environment) DatabaseFiles() ([]string, error) {
	if e.db == nil {
		return nil, nil
	}
	return filepath.Glob(filepath.Join(e.dir, "meshi.db*"))
}

// AddUser makes a Kubernetes user without any right. A database has no
// users: see Forbidden.
func (e *Environment) AddUser(name string) (*rest.Config, error) {
	if e.api == nil {
		return nil, errors.New("a database has no Kubernetes users")
	}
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
