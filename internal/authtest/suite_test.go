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

	"github.com/ofzhur/meshi/internal/manager"
	"github.com/ofzhur/meshi/internal/testenv"
)

// The store every test of the package shares (internal/testenv): envtest
// or the database. testCfg is nil when it does not run, and skipReason
// says why.
var (
	testCfg    *rest.Config
	testClient client.Client
	skipReason string
	// testFiles are the files of the database; none with envtest.
	testFiles func() ([]string, error)
)

// processLog holds what client-go (klog) and controller-runtime's global
// logger write: the leak tests search it as they search meshi's log.
var processLog = &syncBuffer{}

func TestMain(m *testing.M) {
	flag.Parse()
	os.Exit(runSuite(m))
}

// runSuite starts the store with every CRD of config/crd/bases, runs the
// tests and stops it.
func runSuite(m *testing.M) int {
	global := funcr.New(func(prefix, args string) {
		_, _ = processLog.Write([]byte(prefix + " " + args + "\n"))
	}, funcr.Options{Verbosity: 10})
	klog.SetLogger(global)
	ctrl.SetLogger(global)

	if skipReason = testenv.SkipReason(); skipReason != "" {
		return m.Run()
	}
	scheme, err := manager.NewScheme()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	env := &testenv.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
		Scheme:                scheme,
	}
	cfg, err := env.Start()
	if err != nil {
		fmt.Fprintf(os.Stderr, "starting the store: %v\n", err)
		return 1
	}
	defer func() {
		if err := env.Stop(); err != nil {
			fmt.Fprintf(os.Stderr, "stopping the store: %v\n", err)
		}
	}()
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	testCfg, testClient, testFiles = cfg, c, env.DatabaseFiles
	return m.Run()
}

// needEnv skips the test without a store.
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
