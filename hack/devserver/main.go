// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Command devserver runs meshi on a developer's machine with nothing
// else: a Kubernetes API server and etcd from envtest (no cluster, no
// kubelet), the fake Hetzner Robot and Cloud APIs of internal/fakehetzner
// with their made-up fleets, and meshi's controllers, API and UI against
// them. It is `make dev`, and the stack the UI's Playwright tests run
// against.
//
//	go run ./hack/devserver [--port 8080] [--token T] [--viewer-token T] [--ui-dir ui/dist]
//
// It needs envtest's kube-apiserver and etcd: KUBEBUILDER_ASSETS, else
// bin/k8s/<version> of the checkout (make envtest downloads them there).
// Nothing reaches a real ISP: accounts added in the UI talk to the fakes.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"go.uber.org/zap/zapcore"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/manager"
	"github.com/ofzhur/meshi/internal/version"
)

// The credentials the fakes take. The seeded accounts use them; an
// account added in the UI with them lists the fakes' servers too.
const (
	RobotLogin    = "dev-robot-login"
	RobotPassword = "dev-robot-password"
	CloudToken    = "e2e-cloud-token"
)

// The seeded accounts, in the namespace "default".
const (
	namespace    = "default"
	robotAccount = "robot-demo"
	cloudAccount = "cloud-demo"
)

// syncInterval is the seeded accounts' sync interval, and the default of
// new ones: short, for a demo.
const syncInterval = time.Minute

// modulePath identifies the checkout's go.mod.
const modulePath = "module github.com/ofzhur/meshi"

type config struct {
	address     string
	port        int
	token       string
	viewerToken string
	uiDir       string
	verbose     bool
	noMeshi     bool
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	var cfg config
	fs := flag.NewFlagSet("devserver", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&cfg.address, "address", "127.0.0.1", "address meshi's API and UI listen on")
	fs.IntVar(&cfg.port, "port", 8080, "port of meshi's API and UI")
	fs.StringVar(&cfg.token, "token", "dev-admin-token-for-local-development-only", "the API's admin token")
	fs.StringVar(&cfg.viewerToken, "viewer-token", "dev-viewer-token-for-local-development-only", "the API's viewer token; empty turns the role off")
	fs.StringVar(&cfg.uiDir, "ui-dir", "", "serve the UI from this directory (a build, ui/dist) instead of the one embedded at compile time")
	fs.BoolVar(&cfg.verbose, "v", false, "log the controllers' and the providers' details")
	fs.BoolVar(&cfg.noMeshi, "no-meshi", false, "run the stack without meshi (the API server, the fakes, the demo accounts), to run meshi yourself against its kubeconfig")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage: devserver [flags]\n\nRuns meshi against an envtest API server and fake Hetzner APIs (make dev).\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "devserver: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if cfg.token == "" {
		fmt.Fprintln(stderr, "devserver: --token is empty: the API would refuse every request")
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx, cfg, stdout, stderr); err != nil {
		fmt.Fprintln(stderr, "devserver:", err)
		return 1
	}
	return 0
}

// serve runs the stack until ctx ends, then takes it down.
func serve(ctx context.Context, cfg config, stdout, stderr io.Writer) (err error) {
	// Info, or with -v the details (logr's V(1), the providers' calls).
	opts := zap.Options{Development: true, DestWriter: stderr, Level: zapcore.InfoLevel}
	if cfg.verbose {
		opts.Level = zapcore.Level(-1)
	}
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	log := ctrl.Log.WithName("devserver")

	apiAddr := net.JoinHostPort(cfg.address, fmt.Sprint(cfg.port))
	if !cfg.noMeshi {
		if err := portFree(apiAddr); err != nil {
			return err
		}
	}
	repo, err := repoRoot()
	if err != nil {
		return err
	}
	assets, err := envtestAssets(repo)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "meshi-dev-")
	if err != nil {
		return fmt.Errorf("creating a temporary directory: %w", err)
	}
	defer func() {
		if rerr := os.RemoveAll(tmp); rerr != nil {
			err = errors.Join(err, fmt.Errorf("removing %s: %w", tmp, rerr))
		}
	}()

	// The fake Hetzner APIs.
	robot := fakehetzner.NewDefaultRobot(RobotLogin, RobotPassword)
	cloud := fakehetzner.NewDefaultCloud(CloudToken)
	robotURL, stopRobot, err := serveFake(robot)
	if err != nil {
		return fmt.Errorf("starting the fake Robot API: %w", err)
	}
	defer stopRobot()
	cloudURL, stopCloud, err := serveFake(cloud)
	if err != nil {
		return fmt.Errorf("starting the fake Cloud API: %w", err)
	}
	defer stopCloud()

	// The Kubernetes API server.
	scheme, err := manager.NewScheme()
	if err != nil {
		return err
	}
	fmt.Fprintf(stderr, "devserver: starting kube-apiserver and etcd from %s\n", assets)
	env := &envtest.Environment{
		BinaryAssetsDirectory: assets,
		CRDDirectoryPaths:     []string{filepath.Join(repo, "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
		Scheme:                scheme,
	}
	restCfg, err := env.Start()
	if err != nil {
		return fmt.Errorf("starting envtest (kube-apiserver and etcd from %s): %w", assets, err)
	}
	defer func() {
		if serr := env.Stop(); serr != nil {
			err = errors.Join(err, fmt.Errorf("stopping envtest: %w", serr))
		}
	}()
	kubeconfig, err := writeKubeconfig(env, tmp)
	if err != nil {
		return err
	}
	c, err := client.New(restCfg, client.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("creating a client of the envtest API server: %w", err)
	}
	if err := seed(ctx, c, robotURL, cloudURL); err != nil {
		return err
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go collectOrphans(runCtx, c, log.WithName("gc"))
	if cfg.noMeshi {
		printStackBanner(stdout, kubeconfig, robotURL, cloudURL, tmp)
		<-ctx.Done()
		fmt.Fprintln(stderr, "devserver: stopping")
		return nil
	}

	// meshi.
	tokens := filepath.Join(tmp, "tokens")
	if err := writeTokens(tokens, cfg.token, cfg.viewerToken); err != nil {
		return err
	}
	mopts := manager.DefaultOptions()
	mopts.APIBindAddress = apiAddr
	mopts.HealthProbeBindAddress = "0"
	mopts.MetricsBindAddress = "0"
	mopts.DefaultNamespace = namespace
	mopts.DefaultSyncInterval = syncInterval
	mopts.TokensDir = tokens
	mopts.UIDir = cfg.uiDir
	mopts.Logger = ctrl.Log.WithName("meshi")
	mopts.DevelopmentProviderURLs = map[v1alpha1.ProviderType]string{
		v1alpha1.ProviderHetznerRobot: robotURL,
		v1alpha1.ProviderHetznerCloud: cloudURL,
	}
	done := make(chan error, 1)
	go func() { done <- manager.Run(runCtx, restCfg, mopts) }()

	base := "http://" + apiAddr
	if err := waitHealthy(ctx, base+"/healthz", done); err != nil {
		cancel()
		return err
	}
	printBanner(stdout, base, cfg, kubeconfig, robotURL, cloudURL, tmp)

	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("meshi stopped: %w", err)
		}
		return errors.New("meshi stopped")
	case <-ctx.Done():
	}
	fmt.Fprintln(stderr, "devserver: stopping")
	cancel()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("meshi stopped: %w", err)
		}
	case <-time.After(30 * time.Second):
		return errors.New("meshi did not stop within 30s")
	}
	return nil
}

// repoRoot finds the checkout: the working directory or one above it
// holding meshi's go.mod.
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("reading the working directory: %w", err)
	}
	for d := dir; ; d = filepath.Dir(d) {
		if b, err := os.ReadFile(filepath.Join(d, "go.mod")); err == nil && strings.Contains(string(b), modulePath+"\n") {
			return d, nil
		}
		if filepath.Dir(d) == d {
			return "", fmt.Errorf("%s is not in a checkout of meshi (no go.mod of github.com/ofzhur/meshi in it or above it): run the dev server from the checkout", dir)
		}
	}
}

// envtestAssets is the directory of kube-apiserver and etcd:
// KUBEBUILDER_ASSETS, else the newest bin/k8s/<version> of the checkout.
func envtestAssets(repo string) (string, error) {
	if dir := os.Getenv("KUBEBUILDER_ASSETS"); dir != "" {
		if _, err := os.Stat(filepath.Join(dir, "kube-apiserver")); err != nil {
			return "", fmt.Errorf("KUBEBUILDER_ASSETS=%s has no kube-apiserver: %w", dir, err)
		}
		return dir, nil
	}
	matches, _ := filepath.Glob(filepath.Join(repo, "bin", "k8s", "*", "kube-apiserver"))
	if len(matches) == 0 {
		return "", fmt.Errorf("no envtest binaries: run `make envtest` in %s (it downloads kube-apiserver and etcd into bin/k8s/<version>), or set KUBEBUILDER_ASSETS to a directory holding them", repo)
	}
	sort.Slice(matches, func(i, j int) bool {
		return versionLess(filepath.Base(filepath.Dir(matches[i])), filepath.Base(filepath.Dir(matches[j])))
	})
	return filepath.Dir(matches[len(matches)-1]), nil
}

// versionLess compares dotted versions ("1.34.1" < "1.35.0").
func versionLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		var x, y int
		_, errA := fmt.Sscan(pa[i], &x)
		_, errB := fmt.Sscan(pb[i], &y)
		if errA != nil || errB != nil {
			if pa[i] != pb[i] {
				return pa[i] < pb[i]
			}
			continue
		}
		if x != y {
			return x < y
		}
	}
	return len(pa) < len(pb)
}

// portFree checks that addr can be listened on, before the slow start.
func portFree(addr string) error {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("meshi cannot listen on %s (another dev server? use --port): %w", addr, err)
	}
	return l.Close()
}

// serveFake serves a fake API on a free port of 127.0.0.1.
func serveFake(h http.Handler) (string, func(), error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(l) }()
	stop := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
	return "http://" + l.Addr().String(), stop, nil
}

// writeKubeconfig writes a kubeconfig of an admin of the envtest API
// server, for kubectl.
func writeKubeconfig(env *envtest.Environment, dir string) (string, error) {
	user, err := env.AddUser(envtest.User{Name: "dev-admin", Groups: []string{"system:masters"}}, nil)
	if err != nil {
		return "", fmt.Errorf("adding a kubectl user to the envtest API server: %w", err)
	}
	b, err := user.KubeConfig()
	if err != nil {
		return "", fmt.Errorf("making a kubeconfig for the envtest API server: %w", err)
	}
	path := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return "", fmt.Errorf("writing %s: %w", path, err)
	}
	return path, nil
}

// writeTokens writes the API's token files.
func writeTokens(dir, admin, viewer string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	for name, token := range map[string]string{"admin": admin, "viewer": viewer} {
		if token == "" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(token+"\n"), 0o600); err != nil {
			return fmt.Errorf("writing the %s token: %w", name, err)
		}
	}
	return nil
}

// seed creates the namespace and the two demo accounts with their
// Secrets, pointing at the fakes.
func seed(ctx context.Context, c client.Client, robotURL, cloudURL string) error {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}
	if err := c.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating namespace %s: %w", namespace, err)
	}
	interval := &metav1.Duration{Duration: syncInterval}
	accounts := []struct {
		secret  map[string]string
		account v1alpha1.MeshiAccountSpec
		name    string
	}{
		{
			name:   robotAccount,
			secret: map[string]string{"login": RobotLogin, "password": RobotPassword, "url": robotURL},
			account: v1alpha1.MeshiAccountSpec{
				Type: v1alpha1.ProviderHetznerRobot, SyncInterval: interval,
				Description: "Dedicated servers of the fake Robot API (dev server)",
				HostLabels:  map[string]string{"pool": "dedicated"},
			},
		},
		{
			name:   cloudAccount,
			secret: map[string]string{"token": CloudToken, "url": cloudURL},
			account: v1alpha1.MeshiAccountSpec{
				Type: v1alpha1.ProviderHetznerCloud, SyncInterval: interval,
				Description: "A project of the fake Cloud API (dev server)",
				HostLabels:  map[string]string{"pool": "cloud"},
			},
		},
	}
	for _, a := range accounts {
		secretName := a.name + "-credentials"
		sec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: secretName},
			Type:       corev1.SecretTypeOpaque,
			StringData: a.secret,
		}
		if err := c.Create(ctx, sec); err != nil {
			return fmt.Errorf("creating secret %s/%s: %w", namespace, secretName, err)
		}
		spec := a.account
		spec.CredentialsRef = v1alpha1.SecretReference{Name: secretName}
		acct := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: a.name}, Spec: spec}
		if err := c.Create(ctx, acct); err != nil {
			return fmt.Errorf("creating account %s/%s: %w", namespace, a.name, err)
		}
	}
	return nil
}

// waitHealthy waits for meshi's API to answer, or for meshi to stop.
func waitHealthy(ctx context.Context, url string, done <-chan error) error {
	hc := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(2 * time.Minute)
	for {
		resp, err := hc.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("meshi's API at %s did not answer within 2 minutes", url)
		}
		select {
		case err := <-done:
			if err == nil {
				err = errors.New("it returned")
			}
			return fmt.Errorf("meshi stopped before its API answered: %w", err)
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func printBanner(w io.Writer, base string, cfg config, kubeconfig, robotURL, cloudURL, tmp string) {
	viewer := cfg.viewerToken
	if viewer == "" {
		viewer = "(off)"
	}
	fmt.Fprintf(w, `
meshi (version %s) is running against envtest and fake Hetzner APIs.

  UI and API    %s
  admin token   %s
  viewer token  %s

  kubectl       kubectl --kubeconfig %s get macct,mhost
  fake Robot    %s  (login %s, password %s)
  fake Cloud    %s  (token %s)

Accounts robot-demo and cloud-demo sync every %s. Accounts you add talk to
the fakes: a Hetzner Cloud account with the token above lists the fake
project's servers, a Robot account with the login and password above the
fake dedicated servers. Nothing reaches a real ISP.

Ctrl-C stops the dev server and removes %s.
`, version.Version, base, cfg.token, viewer, kubeconfig, robotURL, RobotLogin, RobotPassword, cloudURL, CloudToken, syncInterval, tmp)
}

func printStackBanner(w io.Writer, kubeconfig, robotURL, cloudURL, tmp string) {
	fmt.Fprintf(w, `
The dev stack is running without meshi (--no-meshi).

  kubeconfig    %s
  fake Robot    %s  (login %s, password %s)
  fake Cloud    %s  (token %s)

Run meshi against it, for instance:

  go run ./cmd/meshi --kubeconfig %s --auth-mode none

Accounts robot-demo and cloud-demo name the fakes in their Secrets.
Ctrl-C stops the stack and removes %s.
`, kubeconfig, robotURL, RobotLogin, RobotPassword, cloudURL, CloudToken, kubeconfig, tmp)
}
