// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Command devserver runs meshi on a developer's machine with nothing
// else: a store, the fake Hetzner Robot and Cloud APIs of
// internal/fakehetzner with their made-up fleets, SSH servers of
// internal/inspect/inspecttest behind the addresses of four of the servers, a
// machine of ump's installtest behind that of a fifth, which restarts and has a
// rescue system, a small copy of ump's storage of OS profiles
// (internal/osprofile/osprofiletest), and meshi's controllers, API and UI
// against them. It is `make dev`, and the stack the UI's Playwright tests run
// against.
//
//	go run ./hack/devserver [--port 8080] [--token T] [--viewer-token T] [--ui-dir ui/dist]
//	go run ./hack/devserver --store=kubernetes
//	go run ./hack/devserver --auth=all [--public-url URL] [--auth-idle-timeout 30s] [--terminals]
//	go run ./hack/devserver totp <user>
//
// --auth=token (the default) serves the shared tokens only, as a quick
// start with Helm does. --auth=all turns sign-in sessions on (make dev-auth): fake
// identity providers (oidctest and githubtest) on localhost, local users
// with fixed passwords and TOTP seeds, the bootstrap user, and role
// bindings, so that every sign-in method and role can be tried in a
// browser. --auth=none runs auth mode none, for a proxy in front that
// names the person. The banner says how to sign in. --terminals turns the
// terminals on hosts on, with the account terminal-demo, whose servers have a
// made-up shell.
//
// --store=sqlite (the default) keeps everything in a database in the
// temporary directory, as meshi's --database does, and needs nothing.
// --store=kubernetes is a Kubernetes API server and etcd from envtest (no
// cluster, no kubelet), for kubectl: KUBEBUILDER_ASSETS, else
// bin/k8s/<version> of the checkout (make envtest downloads them there).
//
// Nothing reaches a real ISP, identity provider, storage or server: accounts
// added in the UI talk to the fakes, and meshi's logins go to the servers of the
// accounts existing-demo, takeover-demo, rescue-demo, new-servers-demo and
// terminal-demo, which the banner tells of, or nowhere.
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
	"strconv"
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
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/manager"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
	"github.com/ofzhur/meshi/internal/sshkey"
	"github.com/ofzhur/meshi/internal/version"
)

// The credentials the fakes take. The seeded accounts use them; an
// account added in the UI with them lists the fakes' servers too, but for
// those of existingAccount, takeoverAccount and rescueAccount, which have a
// fake Robot each, and of arrivalAccount, which has a project of its own.
const (
	RobotLogin    = "dev-robot-login"
	RobotPassword = "dev-robot-password"
	CloudToken    = "e2e-cloud-token"
)

// The seeded accounts, in the namespace "default", besides existingAccount,
// takeoverAccount, rescueAccount and arrivalAccount.
const (
	namespace    = "default"
	robotAccount = "robot-demo"
	cloudAccount = "cloud-demo"
)

// syncInterval is the sync interval of the seeded accounts but rescueAccount,
// and the default of new ones: short, for a demo.
const syncInterval = time.Minute

// modulePath identifies the checkout's go.mod.
const modulePath = "module github.com/ofzhur/meshi"

type config struct {
	// store is storeSQLite or storeKubernetes.
	store       string
	address     string
	port        int
	token       string
	viewerToken string
	uiDir       string
	verbose     bool
	noMeshi     bool
	// multiNamespace is meshi's --multi-namespace.
	multiNamespace bool
	// auth is authToken, authAll or authNone.
	auth string
	// publicURL is auth.yaml's publicURL with --auth=all; empty: meshi's
	// own address.
	publicURL string
	// idleTimeout replaces the sessions' idle limit with --auth=all.
	idleTimeout time.Duration
	// terminals turns terminals on hosts on with --auth=all, and adds
	// terminalAccount.
	terminals bool
	// auditLog is the audit log's file; "-" is stderr, empty a file in
	// the temporary directory.
	auditLog string
	// proxyUserHeader and trustedProxies are meshi's flags of the same
	// names, with --auth=none.
	proxyUserHeader string
	trustedProxies  string

	// ready, set by tests, gets the running stack once the banner is
	// out.
	ready func(*running)
	// again, set by tests, lets several dev servers run in one process, one
	// after another (manager.Testing.SkipNameValidation).
	again bool
}

// running is the stack serve runs, once meshi answers and, with
// --auth=all, the users are made.
type running struct {
	// base is meshi's address; publicURL is where sign-in sessions are,
	// with --auth=all.
	base, publicURL string
	client          client.Client
	idps            []*fakeIDP
	boot            *bootstrap
	auditLog        string
	ssh             *sshServers
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "totp" {
		return printTOTP(args[1:], time.Now(), stdout, stderr)
	}
	cfg, code := parseFlags(args, stderr)
	if code >= 0 {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx, cfg, stdout, stderr); err != nil {
		fmt.Fprintln(stderr, "devserver:", err)
		return 1
	}
	return 0
}

// parseFlags reads the flags into a config. code is the exit code when
// the dev server should not run (help, or a bad flag), else -1.
func parseFlags(args []string, stderr io.Writer) (cfg config, code int) {
	fs := flag.NewFlagSet("devserver", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&cfg.store, "store", storeSQLite, "where meshi keeps everything: sqlite (a new database in the temporary directory) or kubernetes (envtest's kube-apiserver and etcd, for kubectl)")
	fs.StringVar(&cfg.address, "address", "127.0.0.1", "address meshi's API and UI listen on")
	fs.IntVar(&cfg.port, "port", 8080, "port of meshi's API and UI")
	fs.StringVar(&cfg.token, "token", "dev-admin-token-for-local-development-only", "the API's admin token; empty turns the role off with --auth=all")
	fs.StringVar(&cfg.viewerToken, "viewer-token", "dev-viewer-token-for-local-development-only", "the API's viewer token; empty turns the role off")
	fs.StringVar(&cfg.uiDir, "ui-dir", "", "serve the UI from this directory (a build, ui/dist) instead of the one embedded at compile time")
	fs.BoolVar(&cfg.verbose, "v", false, "log the controllers' and the providers' details")
	fs.BoolVar(&cfg.multiNamespace, "multi-namespace", false, "meshi's --multi-namespace: the UI shows namespaces although the demo accounts are in one (--auth=all adds team-b, which shows them anyway)")
	fs.BoolVar(&cfg.noMeshi, "no-meshi", false, "run the stack without meshi (the store, the fakes, the demo accounts), to run meshi yourself on it")
	fs.StringVar(&cfg.auth, "auth", authToken, "sign-in: token (the shared tokens, as in a quick start), all (sign-in sessions: fake identity providers, local users and role bindings, with the shared tokens) or none (auth mode none, behind a proxy that names the person)")
	fs.StringVar(&cfg.publicURL, "public-url", "", "--auth=all: meshi's publicURL, where sign-in sessions are (default http://127.0.0.1:<port>; http://localhost:5173 through the UI's Vite dev server)")
	fs.DurationVar(&cfg.idleTimeout, "auth-idle-timeout", 0, "--auth=all: the sessions' idle limit, also below auth.yaml's minimum of 1m, so that a test sees the sign-out soon; with --terminals theirs too, 1m at least (default: auth.yaml's 15m)")
	fs.BoolVar(&cfg.terminals, "terminals", false, "--auth=all: turn terminals on hosts on, and add an account whose servers have a made-up shell")
	fs.StringVar(&cfg.auditLog, "audit-log", "", "file of meshi's audit log, one JSON line per event; - is stderr (default: audit.log in the temporary directory)")
	fs.StringVar(&cfg.proxyUserHeader, "proxy-user-header", "", "--auth=none: the header in which the proxy in front names the person, for the audit log")
	fs.StringVar(&cfg.trustedProxies, "trusted-proxies", "", "--auth=none: comma-separated CIDRs of the proxy in front (default with --proxy-user-header: 127.0.0.1/32,::1/128)")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage: devserver [flags]\n       devserver totp <user or base32 seed>\n\n"+
			"Runs meshi against fake Hetzner APIs, on a database or an envtest API server (make dev); with --auth=all,\n"+
			"also fake identity providers and local users (make dev-auth). totp prints the current TOTP\n"+
			"code of a local user of --auth=all, or of a seed.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return cfg, 0
		}
		return cfg, 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "devserver: unexpected arguments: %v\n", fs.Args())
		return cfg, 2
	}
	if err := cfg.check(); err != nil {
		fmt.Fprintln(stderr, "devserver:", err)
		return cfg, 2
	}
	return cfg, -1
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
	tmp, err := os.MkdirTemp("", "meshi-dev-")
	if err != nil {
		return fmt.Errorf("creating a temporary directory: %w", err)
	}
	defer func() {
		if rerr := os.RemoveAll(tmp); rerr != nil {
			err = errors.Join(err, fmt.Errorf("removing %s: %w", tmp, rerr))
		}
	}()

	// The audit log, while meshi writes it.
	auditPath, auditLog, closeAudit, err := openAuditLog(cfg.auditLog, tmp, stderr)
	if err != nil {
		return err
	}
	defer closeAudit()

	// The fake Hetzner APIs.
	robot := fakehetzner.NewDefaultRobot(RobotLogin, RobotPassword)
	cloud := fakehetzner.NewDefaultCloud(CloudToken)
	robotURL, stopRobot, err := serveFake(robot)
	if err != nil {
		return fmt.Errorf("starting the fake Robot API: %w", err)
	}
	defer stopRobot()
	project := newArrivals()
	cloudURL, stopCloud, err := serveFake(project.beside(cloud))
	if err != nil {
		return fmt.Errorf("starting the fake Cloud API: %w", err)
	}
	defer stopCloud()
	existingURL, stopExisting, err := serveFake(newExistingRobot(existingServers()))
	if err != nil {
		return fmt.Errorf("starting the fake Robot API of %s: %w", existingAccount, err)
	}
	defer stopExisting()
	takeoverURL, stopTakeover, err := serveFake(newExistingRobot(takeoverServers()))
	if err != nil {
		return fmt.Errorf("starting the fake Robot API of %s: %w", takeoverAccount, err)
	}
	defer stopTakeover()
	rescueRobot := newExistingRobot(rescueServers())
	rescueURL, stopRescue, err := serveFake(rescueRobot)
	if err != nil {
		return fmt.Errorf("starting the fake Robot API of %s: %w", rescueAccount, err)
	}
	defer stopRescue()
	arrivalURL, stopArrivals, err := serveFake(project)
	if err != nil {
		return fmt.Errorf("starting the fake Cloud API of %s: %w", arrivalAccount, err)
	}
	defer stopArrivals()
	// The storage of the published OS profiles.
	storageURL, stopStorage, err := serveFake(osprofiletest.New())
	if err != nil {
		return fmt.Errorf("starting the fake storage of OS profiles: %w", err)
	}
	defer stopStorage()

	// The store.
	scheme, err := manager.NewScheme()
	if err != nil {
		return err
	}
	st, err := openStore(ctx, cfg, tmp, scheme, stderr)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, st.close()) }()
	c, err := client.New(st.cfg, client.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("creating a client of the store: %w", err)
	}
	if err := seed(ctx, c, robotURL, cloudURL, existingURL, rescueURL); err != nil {
		return err
	}
	takeoverKey, err := seedTakeover(ctx, c, takeoverURL)
	if err != nil {
		return err
	}
	if err := seedArrivals(ctx, c, arrivalURL); err != nil {
		return err
	}
	if cfg.terminals {
		terminalURL, stopTerminals, err := serveFake(newExistingRobot(terminalServers()))
		if err != nil {
			return fmt.Errorf("starting the fake Robot API of %s: %w", terminalAccount, err)
		}
		defer stopTerminals()
		if err := seedTerminals(ctx, c, terminalURL); err != nil {
			return err
		}
	}

	// The sign-in of --auth=all: the fake identity providers, team-b's
	// account, the client secrets and auth.yaml.
	var idps []*fakeIDP
	var authFile string
	if cfg.auth == authAll {
		teamURL, stopTeam, err := serveFake(fakehetzner.NewCloud(TeamCloudToken, teamServers()))
		if err != nil {
			return fmt.Errorf("starting team-b's fake Cloud API: %w", err)
		}
		defer stopTeam()
		if idps, err = startIDPs(cfg.publicURL); err != nil {
			return err
		}
		defer closeIDPs(idps)
		if err := prepareAuth(ctx, c, idps, teamURL); err != nil {
			return err
		}
		if authFile, err = writeAuthYAML(tmp, cfg.publicURL, idps, cfg.terminals, cfg.idleTimeout); err != nil {
			return err
		}
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if st.kubeconfig != "" {
		go collectOrphans(runCtx, c, log.WithName("gc"))
	}
	if cfg.noMeshi {
		if st.database != "" {
			// Only one process at a time has a database open.
			if err := st.close(); err != nil {
				return err
			}
		}
		printStackBanner(stdout, st, robotURL, cloudURL, storageURL, tmp)
		<-ctx.Done()
		fmt.Fprintln(stderr, "devserver: stopping")
		return nil
	}

	// The servers that take SSH logins.
	sshd, err := startSSH(tmp)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, sshd.close()) }()
	if err := sshd.startTakeover(takeoverKey); err != nil {
		return err
	}
	rescueKey, err := accountKey(ctx, c, rescueAccount)
	if err != nil {
		return err
	}
	if err := sshd.startRescue(rescueRobot, rescueKey, tmp); err != nil {
		return err
	}
	arrivalKey, err := accountKey(ctx, c, arrivalAccount)
	if err != nil {
		return err
	}
	project.answersAt(sshd, arrivalKey)
	if cfg.terminals {
		terminalKey, err := accountKey(ctx, c, terminalAccount)
		if err != nil {
			return err
		}
		if err := sshd.startTerminals(terminalKey); err != nil {
			return err
		}
	}

	// meshi.
	mopts := manager.DefaultOptions().WithTesting(manager.Testing{Dial: sshd.dial, SkipNameValidation: cfg.again})
	mopts.APIBindAddress = apiAddr
	mopts.HealthProbeBindAddress = "0"
	mopts.MetricsBindAddress = "0"
	mopts.DefaultNamespace = namespace
	mopts.MultiNamespace = cfg.multiNamespace
	mopts.DefaultSyncInterval = syncInterval
	mopts.UmpStorage = storageURL
	mopts.UIDir = cfg.uiDir
	mopts.Logger = ctrl.Log.WithName("meshi")
	mopts.AuditLog = auditLog
	mopts.DevelopmentProviderURLs = map[v1alpha1.ProviderType]string{
		v1alpha1.ProviderHetznerRobot: robotURL,
		v1alpha1.ProviderHetznerCloud: cloudURL,
	}
	if cfg.auth == authNone {
		mopts.AuthMode = apiserver.AuthModeNone
		mopts.TokensDir = ""
		mopts.ProxyUserHeader = cfg.proxyUserHeader
		mopts.TrustedProxies = splitList(cfg.trustedProxies)
	} else {
		mopts.TokensDir = filepath.Join(tmp, "tokens")
		if err := writeTokens(mopts.TokensDir, cfg.token, cfg.viewerToken); err != nil {
			return err
		}
	}
	if cfg.auth == authAll {
		mopts.AuthConfig = authFile
		mopts.SystemNamespace = systemNamespace
		mopts.AllowedHosts = []string{"localhost", "127.0.0.1", "::1"}
		mopts.DevelopmentIdleTimeout = cfg.idleTimeout
	}
	done := make(chan error, 1)
	go func() { done <- st.run(runCtx, mopts) }()

	base := "http://" + apiAddr
	if err := waitHealthy(ctx, base+"/healthz", done); err != nil {
		cancel()
		return err
	}
	if err := seedHold(ctx, c, done); err != nil {
		cancel()
		return err
	}
	if err := seedInstall(ctx, c, done); err != nil {
		cancel()
		return err
	}
	if err := seedDisks(ctx, c, done); err != nil {
		cancel()
		return err
	}
	if cfg.terminals {
		if err := recordTerminals(ctx, c, sshd, done); err != nil {
			cancel()
			return err
		}
	}
	r := &running{base: base, client: c, auditLog: auditPath, ssh: sshd}
	var authBanner func(io.Writer)
	if cfg.auth == authAll {
		boot, err := seedAuth(ctx, c, base, cfg.publicURL, done, log.WithName("seed"))
		if err != nil {
			cancel()
			return err
		}
		r.publicURL, r.idps, r.boot = cfg.publicURL, idps, boot
		authBanner = func(w io.Writer) { printAuthBanner(w, cfg, boot, idps, authFile, st) }
	}
	printBanner(stdout, base, cfg, st, robotURL, cloudURL, rescueURL, arrivalURL, storageURL, tmp, auditPath, sshd, authBanner)
	if cfg.ready != nil {
		cfg.ready(r)
	}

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

// seed creates the namespace and the demo accounts with their Secrets,
// pointing at the fakes. cloud-demo and rescue-demo have a key as meshi makes
// one, which their first sync registers at their fakes.
func seed(ctx context.Context, c client.Client, robotURL, cloudURL, existingURL, rescueURL string) error {
	if err := createNamespace(ctx, c, namespace); err != nil {
		return err
	}
	interval := &metav1.Duration{Duration: syncInterval}
	accounts := []struct {
		secret  map[string]string
		account v1alpha1.MeshiAccountSpec
		name    string
		// registersKey gives the account a key and has meshi keep it at the ISP.
		registersKey bool
	}{
		{
			name:   robotAccount,
			secret: map[string]string{"login": RobotLogin, "password": RobotPassword, "url": robotURL},
			account: v1alpha1.MeshiAccountSpec{
				Type: v1alpha1.ProviderHetznerRobot, SyncInterval: interval,
				Description: "Dedicated servers of the fake Robot API (dev server)",
				HostLabels:  map[string]string{"pool": "dedicated"},
				Acquisition: answered(false),
			},
		},
		{
			name:   cloudAccount,
			secret: map[string]string{"token": CloudToken, "url": cloudURL},
			account: v1alpha1.MeshiAccountSpec{
				Type: v1alpha1.ProviderHetznerCloud, SyncInterval: interval,
				Description: "A project of the fake Cloud API, where meshi registers its key (dev server)",
				HostLabels:  map[string]string{"pool": "cloud"},
				Acquisition: answered(false),
			},
			registersKey: true,
		},
		{
			name:   existingAccount,
			secret: map[string]string{"login": RobotLogin, "password": RobotPassword, "url": existingURL},
			account: v1alpha1.MeshiAccountSpec{
				Type: v1alpha1.ProviderHetznerRobot, SyncInterval: interval,
				Description: "Servers that ran before meshi, each with a login of its own (dev server)",
				HostLabels:  map[string]string{"pool": "existing"},
				Acquisition: answered(true),
			},
		},
		{
			name:   rescueAccount,
			secret: map[string]string{"login": RobotLogin, "password": RobotPassword, "url": rescueURL},
			account: v1alpha1.MeshiAccountSpec{
				Type: v1alpha1.ProviderHetznerRobot, SyncInterval: &metav1.Duration{Duration: rescueSyncInterval},
				Description: "A spare server that starts a rescue system (dev server)",
				HostLabels:  map[string]string{"pool": "spare"},
			},
			registersKey: true,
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
		if a.registersKey {
			if err := seedKey(ctx, c, acct); err != nil {
				return err
			}
		}
		if err := c.Create(ctx, acct); err != nil {
			return fmt.Errorf("creating account %s/%s: %w", namespace, a.name, err)
		}
	}
	return nil
}

// seedKey gives an account that is not created yet a new key in the Secret
// that meshi's API would make for it, and has its syncs keep it at the ISP.
func seedKey(ctx context.Context, c client.Client, acct *v1alpha1.MeshiAccount) error {
	priv, pub, err := sshkey.Generate(acct.Namespace, acct.Name)
	if err != nil {
		return fmt.Errorf("making the key of account %s: %w", acct.Name, err)
	}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: acct.Namespace, Name: acct.Name + "-ssh",
			Labels: map[string]string{v1alpha1.LabelManagedBy: v1alpha1.ManagedByMeshi, v1alpha1.LabelAccount: v1alpha1.LabelValue(acct.Name)},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{v1alpha1.SSHPrivateKey: priv},
	}
	if err := c.Create(ctx, sec); err != nil {
		return fmt.Errorf("creating secret %s/%s: %w", sec.Namespace, sec.Name, err)
	}
	acct.Annotations = map[string]string{v1alpha1.AnnotationSSHKey: sshkey.Annotation(true, pub)}
	acct.Spec.Inspection = &v1alpha1.InspectionSpec{
		SSHKeyRef: &v1alpha1.SecretReference{Name: sec.Name}, User: "root", Port: 22, RegisterKey: true,
	}
	return nil
}

// heldHost is the host the dev server leaves alone (Held): the backup
// server of the fake Robot fleet.
var heldHost = v1alpha1.HostName(robotAccount, strconv.Itoa(fakehetzner.RobotStorage))

// seedHold waits for the first sync to bring heldHost in, and leaves it
// alone as kubectl would: in use, by the dev server.
func seedHold(ctx context.Context, c client.Client, done <-chan error) error {
	h, err := syncedHost(ctx, c, heldHost, done)
	if err != nil {
		return err
	}
	orig := h.DeepCopy()
	h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, By: "dev-server", At: new(metav1.Now()), Note: "the backups of the old shop"}
	if err := c.Patch(ctx, h, client.MergeFrom(orig)); err != nil {
		return fmt.Errorf("holding host %s/%s: %w", namespace, heldHost, err)
	}
	return nil
}

// syncedHost waits for the first sync of its account to bring a host in.
func syncedHost(ctx context.Context, c client.Client, name string, done <-chan error) (*v1alpha1.MeshiHost, error) {
	key := client.ObjectKey{Namespace: namespace, Name: name}
	deadline := time.After(time.Minute)
	for {
		h := &v1alpha1.MeshiHost{}
		err := c.Get(ctx, key, h)
		if err == nil {
			return h, nil
		}
		if !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("reading host %s: %w", key, err)
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case err := <-done:
			if err != nil {
				return nil, fmt.Errorf("meshi stopped: %w", err)
			}
			return nil, errors.New("meshi stopped")
		case <-deadline:
			return nil, fmt.Errorf("the first sync of its account brought no host %s/%s within a minute", namespace, name)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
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

func printBanner(w io.Writer, base string, cfg config, st *store, robotURL, cloudURL, rescueURL, arrivalURL, storageURL, tmp, auditLog string, logins *sshServers, auth func(io.Writer)) {
	fmt.Fprintf(w, `
meshi (version %s) is running, with %s and fake Hetzner APIs.

  UI and API    %s
`, version.Version, st.title(), base)
	if cfg.auth == authNone {
		fmt.Fprintln(w, "  auth mode     none: meshi takes every request as admin; put an authenticating proxy in front")
		if cfg.proxyUserHeader != "" {
			fmt.Fprintf(w, "  person        the header %s of a request from %s\n", cfg.proxyUserHeader, cfg.trustedProxies)
		}
	} else {
		admin, viewer := cfg.token, cfg.viewerToken
		if admin == "" {
			admin = "(off)"
		}
		if viewer == "" {
			viewer = "(off)"
		}
		fmt.Fprintf(w, "  admin token   %s\n  viewer token  %s\n", admin, viewer)
	}
	token := cfg.token
	if cfg.auth == authNone {
		token = ""
	}
	fmt.Fprintln(w)
	st.printObjects(w, base, token)
	fmt.Fprintf(w, `  fake Robot    %s  (login %s, password %s)
  fake Cloud    %s  (token %s)
  OS profiles   %s  (a small copy of ump's storage)
  audit log     %s

The accounts sync every %s, rescue-demo every %s. The keys of cloud-demo,
rescue-demo and new-servers-demo are registered at their fakes. Two hosts of
robot-demo are Held: somebody left nbg-backup-01 alone, and meshi installed a
system on fsn-arm-01 (recorded: its servers and those of cloud-demo answer no
SSH). What is on the disks was seen on four hosts: fsn-worker-02 has data that
only a decision disk by disk keeps, nbg-app-01 data that stays when its system is
replaced, hel-ci-01 an old system only, and those of auction-01 look empty.
Accounts you add talk to the fakes: a Hetzner Cloud account with the token
above lists the fake project's servers, a Robot account with the login and
password above the fake dedicated servers. Nothing reaches a real ISP or a
real server.
`, robotURL, RobotLogin, RobotPassword, cloudURL, CloudToken, storageURL, auditLog, syncInterval, rescueSyncInterval)
	logins.printLogins(w)
	logins.printTakeover(w)
	printRescue(w, rescueURL, logins.talosFile)
	printArrivals(w, arrivalURL)
	if cfg.terminals {
		logins.printTerminals(w)
	}
	if auth != nil {
		auth(w)
	}
	fmt.Fprintf(w, "\nCtrl-C stops the dev server and removes %s.\n", tmp)
}

func printStackBanner(w io.Writer, st *store, robotURL, cloudURL, storageURL, tmp string) {
	what, where := "database", st.database
	if st.kubeconfig != "" {
		what, where = "kubeconfig", st.kubeconfig
	}
	fmt.Fprintf(w, `
The dev stack is running without meshi (--no-meshi).

  %-13s %s
  fake Robot    %s  (login %s, password %s)
  fake Cloud    %s  (token %s)
  OS profiles   %s  (a small copy of ump's storage)

Run meshi against it, for instance:

  go run ./cmd/meshi %s --auth-mode none --ump-storage %s

Accounts robot-demo, cloud-demo, existing-demo, takeover-demo, rescue-demo and
new-servers-demo name the fakes in their Secrets. No server answers SSH there.
Ctrl-C stops the stack and removes %s.
`, what, where, robotURL, RobotLogin, RobotPassword, cloudURL, CloudToken, storageURL, st.meshiFlags(), storageURL, tmp)
}

// check checks the flags against each other and fills in publicURL and
// the trusted proxies.
func (c *config) check() error {
	switch c.store {
	case storeSQLite, storeKubernetes:
	default:
		return fmt.Errorf("--store %q: use %s or %s", c.store, storeSQLite, storeKubernetes)
	}
	switch c.auth {
	case authToken, authAll, authNone:
	default:
		return fmt.Errorf("--auth %q: use %s, %s or %s", c.auth, authToken, authAll, authNone)
	}
	switch {
	case c.auth == authToken && c.token == "":
		return errors.New("--token is empty: the API would refuse every request")
	case c.noMeshi && c.auth != authToken:
		return fmt.Errorf("--no-meshi runs no meshi, so --auth=%s has nothing to set up: run meshi yourself with --auth-mode or --auth-config", c.auth)
	case c.auth != authAll && c.publicURL != "":
		return fmt.Errorf("--public-url needs --auth=%s", authAll)
	case c.auth != authAll && c.idleTimeout != 0:
		return fmt.Errorf("--auth-idle-timeout needs --auth=%s", authAll)
	case c.auth != authAll && c.terminals:
		return fmt.Errorf("--terminals needs --auth=%s: a terminal is for a person who signed in", authAll)
	case c.idleTimeout < 0:
		return fmt.Errorf("--auth-idle-timeout %s is negative", c.idleTimeout)
	case c.auth != authNone && (c.proxyUserHeader != "" || c.trustedProxies != ""):
		return fmt.Errorf("--proxy-user-header and --trusted-proxies need --auth=%s", authNone)
	}
	if c.auth == authAll {
		if c.publicURL == "" {
			u, err := defaultPublicURL(c.address, c.port)
			if err != nil {
				return err
			}
			c.publicURL = u
		}
		c.publicURL = strings.TrimSuffix(c.publicURL, "/")
	}
	if c.auth == authNone && c.proxyUserHeader != "" && c.trustedProxies == "" {
		c.trustedProxies = "127.0.0.1/32,::1/128"
	}
	return nil
}

// splitList splits a comma-separated flag.
func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// openAuditLog opens the audit log of flag: "-" is stderr, "" the file
// audit.log in tmp. close closes the file.
func openAuditLog(flag, tmp string, stderr io.Writer) (path string, w io.Writer, close func(), err error) {
	if flag == "-" {
		return "stderr", stderr, func() {}, nil
	}
	path = flag
	if path == "" {
		path = filepath.Join(tmp, "audit.log")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return "", nil, nil, fmt.Errorf("opening the audit log: %w", err)
	}
	return path, f, func() { _ = f.Close() }, nil
}

// printTOTP prints the current TOTP code of a local user of --auth=all,
// or of a base32 seed, and says how long it stays valid.
func printTOTP(args []string, now time.Time, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "Usage: devserver totp <user or base32 seed>")
		return 2
	}
	var seed []byte
	if u, ok := findDevUser(args[0]); ok {
		if u.temporary {
			fmt.Fprintf(stderr, "devserver: %s has no TOTP seed yet: the first sign-in enrols one and shows it; pass that seed\n", u.name)
			return 2
		}
		seed = totpSeed(u.name)
	} else {
		s, err := totp.DecodeSeed(args[0])
		if err != nil {
			fmt.Fprintln(stderr, "devserver: the argument is neither a local user of --auth=all nor a base32 TOTP seed of 20 bytes")
			return 2
		}
		seed = s
	}
	fmt.Fprintln(stdout, totp.CodeAt(seed, totp.StepAt(now)))
	period := int64(totp.Period / time.Second)
	fmt.Fprintf(stderr, "valid for another %ds\n", period-now.Unix()%period)
	return 0
}
