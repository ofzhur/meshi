// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authtest

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/go-logr/logr/funcr"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/ofzhur/meshi/internal/manager"
)

// The envtest every test of the package shares; testCfg is nil when it
// does not run, and skipReason says why.
var (
	testCfg    *rest.Config
	testClient client.Client
	skipReason string
)

// processLog holds what client-go (klog) and controller-runtime's global
// logger write: the leak tests search it as they search meshi's log.
var processLog = &syncBuffer{}

func TestMain(m *testing.M) {
	flag.Parse()
	os.Exit(runSuite(m))
}

// runSuite starts envtest with every CRD of config/crd/bases, runs the
// tests and stops it.
func runSuite(m *testing.M) int {
	global := funcr.New(func(prefix, args string) {
		_, _ = processLog.Write([]byte(prefix + " " + args + "\n"))
	}, funcr.Options{Verbosity: 10})
	klog.SetLogger(global)
	ctrl.SetLogger(global)

	switch {
	case testing.Short():
		skipReason = "envtest does not run with -short"
		return m.Run()
	case os.Getenv("KUBEBUILDER_ASSETS") == "":
		skipReason = "KUBEBUILDER_ASSETS is not set: these tests need kube-apiserver and etcd (make test sets it to bin/k8s/<version>)"
		return m.Run()
	}
	scheme, err := manager.NewScheme()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
		Scheme:                scheme,
	}
	cfg, err := env.Start()
	if err != nil {
		fmt.Fprintf(os.Stderr, "starting envtest: %v\n", err)
		return 1
	}
	defer func() {
		if err := env.Stop(); err != nil {
			fmt.Fprintf(os.Stderr, "stopping envtest: %v\n", err)
		}
	}()
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	testCfg, testClient = cfg, c
	return m.Run()
}

// needEnv skips the test without envtest.
func needEnv(t *testing.T) {
	t.Helper()
	if testCfg == nil {
		t.Skip(skipReason)
	}
}

// syncBuffer is a buffer the managers' goroutines write to.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
