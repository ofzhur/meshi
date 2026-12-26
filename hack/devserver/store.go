// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/manager"
)

// The stores of --store.
const (
	// storeSQLite is a database in the temporary directory, as with
	// meshi's --database.
	storeSQLite = apiserver.StorageSQLite
	// storeKubernetes is a Kubernetes API server and etcd from envtest.
	storeKubernetes = apiserver.StorageKubernetes
)

// store is where the dev server's meshi keeps everything while it is
// open.
type store struct {
	cfg *rest.Config
	// run runs meshi on the store until ctx ends.
	run func(ctx context.Context, opts manager.Options) error
	// close stops the store; a second call does nothing.
	close func() error

	// database is the file of storeSQLite, kubeconfig that of an admin of
	// storeKubernetes; the other one is empty.
	database, kubeconfig string
}

// openStore opens the store of cfg, a new one in the directory tmp.
func openStore(ctx context.Context, cfg config, tmp string, scheme *runtime.Scheme, stderr io.Writer) (*store, error) {
	if cfg.store == storeKubernetes {
		return openKubernetes(tmp, scheme, stderr)
	}
	return openSQLite(ctx, tmp)
}

func openSQLite(ctx context.Context, tmp string) (*store, error) {
	file := filepath.Join(tmp, "meshi.db")
	opts := manager.DefaultOptions()
	opts.Database = "sqlite:" + file
	opts.APIBindAddress = "127.0.0.1:0" // run has its own
	// Only with -v, and errors always: the advice to back the key up is
	// not for a directory that goes away.
	opts.Logger = ctrl.Log.WithName("meshi").V(1)
	db, err := manager.OpenDatabase(ctx, opts)
	if err != nil {
		return nil, err
	}
	closed := false
	return &store{
		cfg: db.Config(),
		run: func(ctx context.Context, opts manager.Options) error {
			opts.Database = "sqlite:" + file
			return db.Run(ctx, opts)
		},
		close: func() error {
			if closed {
				return nil
			}
			closed = true
			return db.Close()
		},
		database: file,
	}, nil
}

func openKubernetes(tmp string, scheme *runtime.Scheme, stderr io.Writer) (_ *store, err error) {
	repo, err := repoRoot()
	if err != nil {
		return nil, err
	}
	assets, err := envtestAssets(repo)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(stderr, "devserver: starting kube-apiserver and etcd from %s\n", assets)
	env := &envtest.Environment{
		BinaryAssetsDirectory: assets,
		CRDDirectoryPaths:     []string{filepath.Join(repo, "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
		Scheme:                scheme,
	}
	s := &store{}
	if s.cfg, err = env.Start(); err != nil {
		return nil, fmt.Errorf("starting envtest (kube-apiserver and etcd from %s): %w", assets, err)
	}
	s.run = func(ctx context.Context, opts manager.Options) error { return manager.Run(ctx, s.cfg, opts) }
	stopped := false
	s.close = func() error {
		if stopped {
			return nil
		}
		stopped = true
		if err := env.Stop(); err != nil {
			return fmt.Errorf("stopping envtest: %w", err)
		}
		return nil
	}
	if s.kubeconfig, err = writeKubeconfig(env, tmp); err != nil {
		return nil, errors.Join(err, s.close())
	}
	return s, nil
}

// createNamespace creates a namespace where there are some: a database of
// meshi's takes objects in any.
func createNamespace(ctx context.Context, c client.Client, name string) error {
	err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}})
	if err != nil && !apierrors.IsAlreadyExists(err) && !meta.IsNoMatchError(err) {
		return fmt.Errorf("creating namespace %s: %w", name, err)
	}
	return nil
}

// title is the store in the banner's first line.
func (s *store) title() string {
	if s.kubeconfig != "" {
		return "envtest"
	}
	return "a new SQLite database"
}

// printObjects says in the banner how to look at what meshi keeps. base
// is meshi's address; token is the admin token, empty in auth mode none.
func (s *store) printObjects(w io.Writer, base, token string) {
	if s.kubeconfig != "" {
		fmt.Fprintf(w, "  kubectl       kubectl --kubeconfig %s get macct,mhost,mdisks,mosp\n", s.kubeconfig)
		return
	}
	var header string
	if token != "" {
		header = "-H 'Authorization: Bearer " + token + "' "
	}
	fmt.Fprintf(w, "  objects       curl -s %s%s/api/v1/hosts (also accounts and osprofiles)\n", header, base)
	fmt.Fprintf(w, "  database      %s (for kubectl: make dev DEV_STORE=%s)\n", s.database, storeKubernetes)
}

// meshiFlags are the flags with which a meshi of one's own runs on the
// store (--no-meshi).
func (s *store) meshiFlags() string {
	if s.kubeconfig != "" {
		return "--kubeconfig " + s.kubeconfig
	}
	return "--database sqlite:" + s.database
}
