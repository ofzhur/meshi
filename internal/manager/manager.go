// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/controller"
	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/leader"
	"github.com/ofzhur/meshi/internal/osprofile"
	"github.com/ofzhur/meshi/internal/version"
	"github.com/ofzhur/meshi/ui"
)

// The leader election needs a Lease in --leader-election-namespace
// (coordination.k8s.io leases: get, create, update). That is a Role in
// one namespace, which the Helm chart grants; it is deliberately no
// kubebuilder marker, which would grant it in every namespace.

// namespaceFile is where a pod finds its namespace (a variable for the
// tests).
var namespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"

// cacheSyncTimeout is how long /readyz waits for the cache to sync.
const cacheSyncTimeout = time.Second

// terminalsEnd is how long a leader that has lost the lead waits for its open
// terminals. It ends within a second, and the end of the audit log comes after them.
const terminalsEnd = 500 * time.Millisecond

// NewScheme returns the scheme meshi reads and writes: client-go's
// types, meshi's own and those of its sign-in (auth.meshi.zhurko.de).
func NewScheme() (*runtime.Scheme, error) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("adding client-go's types to the scheme: %w", err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("adding meshi's types to the scheme: %w", err)
	}
	if err := authv1alpha1.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("adding the sign-in types to the scheme: %w", err)
	}
	return scheme, nil
}

// Run runs meshi against the API server of cfg until ctx ends: the
// controllers in the leader, the API and the UI in every replica. It
// returns when the manager stopped, with the error that stopped it.
func Run(ctx context.Context, cfg *rest.Config, opts Options) error {
	mgr, err := New(ctx, cfg, opts)
	if err != nil {
		return err
	}
	mgr.GetLogger().Info("starting meshi", "version", version.Version)
	if err := mgr.Start(ctx); err != nil {
		return fmt.Errorf("running the manager: %w", err)
	}
	return nil
}

// New builds meshi's manager with everything registered; Start runs it.
// ctx bounds the API's event source and the checks that it asks for /readyz
// (cancel it when the manager stops).
//
// In auth mode token with --auth-config, New also makes the sign-in
// (authStack), which watches the users, role bindings and sessions in
// --system-namespace only, and only once auth.yaml sets publicURL.
// Without publicURL meshi serves the shared tokens as without
// --auth-config, and needs none of the auth CRDs.
func New(ctx context.Context, cfg *rest.Config, opts Options) (ctrl.Manager, error) {
	opts, err := opts.Complete()
	if err != nil {
		return nil, err
	}
	log := opts.logger()
	scheme, err := NewScheme()
	if err != nil {
		return nil, err
	}

	mopts := ctrl.Options{
		Scheme:                 scheme,
		Logger:                 log,
		Metrics:                metricsserver.Options{BindAddress: opts.MetricsBindAddress},
		HealthProbeBindAddress: opts.HealthProbeBindAddress,
		// Secrets are read from the API server, never cached: meshi has no
		// rights to list or watch them. What is on the hosts' disks is
		// watched without the surveys and decisions (withoutTexts), so it
		// is read from the API server too.
		Client: client.Options{Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}, &v1alpha1.MeshiHostDisks{}}}},
		// Not ByObject: the manager would look the kind up at once and fail
		// without its CRD (systemCache).
		Cache: cache.Options{DefaultTransform: withoutTexts},
	}
	storage := apiserver.StorageKubernetes
	if inprocess.IsConfig(cfg) {
		mopts.NewClient = newSettlingClient
		storage = apiserver.StorageSQLite
	}
	if opts.shared() {
		storage = apiserver.StoragePostgres
	}
	if opts.skipNameValidation {
		mopts.Controller.SkipNameValidation = &opts.skipNameValidation
	}
	if len(opts.WatchNamespaces) > 0 {
		mopts.Cache.DefaultNamespaces = map[string]cache.Config{}
		for _, ns := range opts.WatchNamespaces {
			mopts.Cache.DefaultNamespaces[ns] = cache.Config{}
		}
	}
	// sysCache is the cache that keeps the sign-in kinds to the system
	// namespace, when sign-in sessions may be on.
	var sysCache *systemCache
	if opts.signInPossible() {
		mopts.NewCache = func(cfg *rest.Config, o cache.Options) (cache.Cache, error) {
			c, err := newSystemCache(cfg, o, opts.SystemNamespace)
			if err != nil {
				return nil, err
			}
			sysCache = c
			return c, nil
		}
	}
	if opts.LeaderElect {
		ns, err := leaderElectionNamespace(opts.LeaderElectionNamespace)
		if err != nil {
			return nil, err
		}
		mopts.LeaderElection = true
		mopts.LeaderElectionID = LeaderElectionID
		mopts.LeaderElectionNamespace = ns
		// Run returns, and the process ends, right after the manager
		// stops: a new leader need not wait for the lease to run out.
		mopts.LeaderElectionReleaseOnCancel = true
	}
	rec := audit.NewRecorder(opts.auditLog(), audit.RecorderOptions{})
	isp := ispclient.Options{Logger: log.WithName("ispclient"), DefaultURLs: opts.DevelopmentProviderURLs}
	dial := opts.dial // of the controllers
	var srv *apiserver.Server
	// lead is this process in the election of a database that several have
	// open. It is nil on every other one, and on Kubernetes.
	var lead *leader.Leader
	if opts.shared() {
		if lead, err = opts.database.elect(&mopts, opts, func() {
			srv.EndTerminals(terminalsEnd)
			rec.End(context.Background())
		}); err != nil {
			return nil, err
		}
		isp.Check, dial = lead.Check, leadingDialer(opts.dial, lead)
	}
	mgr, err := ctrl.NewManager(cfg, mopts)
	if err != nil {
		return nil, fmt.Errorf("creating the manager: %w", err)
	}
	if lead != nil {
		if mgr, err = newLeadingManager(mgr, lead); err != nil {
			return nil, err
		}
	}

	if err := mgr.AddHealthzCheck("ping", healthz.Ping); err != nil {
		return nil, fmt.Errorf("adding the liveness check: %w", err)
	}
	ready := newReadiness(ctx, mgr, log.WithName("readiness"))
	if err := ready.add("ping", healthz.Ping); err != nil {
		return nil, err
	}
	// The cache check leaves out the sign-in kinds: their informers start
	// when sign-in sessions do, which may be long after the replica is
	// ready.
	var synced cache.Cache = mgr.GetCache()
	if sysCache != nil {
		synced = sysCache.main
	}
	if err := ready.add("cache", cacheSynced(synced)); err != nil {
		return nil, err
	}

	// The audit log is always on (docs/design.md, "Audit"): in auth mode
	// none too, where it names the person of --proxy-user-header.
	if err := mgr.Add(rec); err != nil {
		return nil, fmt.Errorf("adding the audit log to the manager: %w", err)
	}

	// The API of every replica and the profile controller of the leader
	// read ump's storage through it, when someone needs it.
	profiles := osprofile.New(osprofile.Options{URL: opts.UmpStorage, Log: log.WithName("osprofile")})
	copts := controller.Options{
		DefaultSyncInterval:     opts.DefaultSyncInterval,
		MaxConcurrentOperations: opts.MaxConcurrentOperations,
		Cache:                   ispclient.New(mgr.GetAPIReader(), isp),
		Audit:                   rec,
		Profiles:                profiles,
		RescueVersion:           opts.UmpRescueVersion,
		Dial:                    dial,

		MaxAutomaticOperationsPerAccount: opts.MaxAutomaticOperationsPerAccount,
	}
	if lead != nil {
		copts.Lead = lead
	}
	if err := controller.Setup(mgr, copts); err != nil {
		return nil, fmt.Errorf("setting up the controllers: %w", err)
	}
	if err := addClusters(mgr, opts, profiles, rec, log); err != nil {
		return nil, err
	}

	events, err := apiserver.NewInformerEventSource(ctx, mgr.GetCache())
	if err != nil {
		return nil, fmt.Errorf("setting up the API's event source: %w", err)
	}
	uiFiles, err := uiFS(opts.UIDir)
	if err != nil {
		return nil, err
	}
	if _, err := fs.Stat(uiFiles, "index.html"); err != nil {
		log.Info("the UI has no index.html: the API serves a page saying it was not built", "uiDir", opts.UIDir)
	}
	apiOpts := apiserver.Options{
		Client:              mgr.GetClient(),
		APIReader:           mgr.GetAPIReader(),
		Events:              events,
		Ready:               ready.answer,
		BindAddress:         opts.APIBindAddress,
		AuthMode:            opts.AuthMode,
		TokensDir:           opts.TokensDir,
		TokenFiles:          opts.tokenSource(mgr.GetAPIReader()),
		AllowedHosts:        opts.AllowedHosts,
		TrustedProxies:      opts.TrustedProxies,
		ProxyUserHeader:     opts.ProxyUserHeader,
		Recorder:            rec,
		DefaultNamespace:    opts.DefaultNamespace,
		WatchNamespaces:     opts.WatchNamespaces,
		MultiNamespace:      opts.MultiNamespace,
		DefaultSyncInterval: opts.DefaultSyncInterval,
		Profiles:            profiles,
		UI:                  uiFiles,
		Version:             version.Version,
		Storage:             storage,
		People:              opts.peopleSetup(),
		Dial:                opts.dial,
		NodeAddresses:       opts.NodeAddresses,
		Log:                 log.WithName("api"),

		AcquisitionForNewAccounts: opts.AcquisitionForNewAccounts,
	}
	var stack *authStack
	var authReady healthz.Checker // nil: there is no auth.yaml to wait for
	switch {
	case opts.signInPossible():
		if stack, err = newAuthStack(mgr, opts, rec, log.WithName("auth")); err != nil {
			return nil, fmt.Errorf("setting up the sign-in: %w", err)
		}
		stack.apiOptions(&apiOpts)
		authReady = stack.ready
	case opts.AuthConfig != "":
		// Auth mode none takes allowedHosts, trustedProxies and the audit
		// settings of auth.yaml; it serves no sign-in.
		w := config.NewWatcher(opts.AuthConfig, config.WatcherOptions{
			Interval: opts.authConfigInterval, Log: log.WithName("auth").WithName("config"), Recorder: rec,
		})
		if err := mgr.Add(w); err != nil {
			return nil, fmt.Errorf("adding the auth configuration's watcher to the manager: %w", err)
		}
		apiOpts.AuthConfig = w
		authReady = configLoaded(w)
	}
	if srv, err = apiserver.New(apiOpts); err != nil {
		return nil, fmt.Errorf("setting up the API server: %w", err)
	}
	if err := mgr.Add(srv); err != nil {
		return nil, fmt.Errorf("adding the API server to the manager: %w", err)
	}
	if err := ready.add("api", apiListening(srv)); err != nil {
		return nil, err
	}
	if authReady != nil {
		if err := ready.add("auth", authReady); err != nil {
			return nil, err
		}
	}
	if opts.database != nil {
		if err := addDatabase(mgr, opts, ready, srv, stack, rec, log); err != nil {
			return nil, err
		}
	}
	return mgr, nil
}

// uiFS is the UI's build: the directory dir, else the embedded one.
func uiFS(dir string) (fs.FS, error) {
	if dir == "" {
		return ui.Dist(), nil
	}
	st, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("--ui-dir: %w", err)
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("--ui-dir: %s is not a directory", dir)
	}
	return os.DirFS(dir), nil
}

// leaderElectionNamespace is the namespace of the Lease: the flag's, else
// the pod's.
func leaderElectionNamespace(flagValue string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	ns, err := podNamespace()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", errors.New("--leader-elect needs --leader-election-namespace when meshi does not run in a pod")
	case err != nil:
		return "", fmt.Errorf("the leader election: %w; set --leader-election-namespace", err)
	}
	return ns, nil
}

// podNamespace is the pod's namespace, from namespaceFile; an error with
// fs.ErrNotExist when meshi does not run in a pod.
func podNamespace() (string, error) {
	b, err := os.ReadFile(namespaceFile)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		return "", fmt.Errorf("reading the pod's namespace: %w", err)
	}
	ns := strings.TrimSpace(string(b))
	if ns == "" {
		return "", fmt.Errorf("the pod's namespace file %s is empty", namespaceFile)
	}
	return ns, nil
}

// apiListening is a readiness check that passes while the API server
// listens.
func apiListening(srv *apiserver.Server) healthz.Checker {
	return func(*http.Request) error {
		if !srv.Listening() {
			return errors.New("the API server does not listen")
		}
		return nil
	}
}

// configLoaded is a readiness check that passes once auth.yaml has been
// read. Before that a proxy that only the file trusts is a stranger: what
// its people do would be in the audit log as anonymous.
func configLoaded(w *config.Watcher) healthz.Checker {
	return func(*http.Request) error {
		if !w.Loaded() {
			return errors.New("auth.yaml has not been read yet")
		}
		return nil
	}
}

// cacheSynced is a readiness check that passes once the manager's cache
// has synced its informers.
func cacheSynced(c cache.Cache) healthz.Checker {
	return func(req *http.Request) error {
		ctx, cancel := context.WithTimeout(req.Context(), cacheSyncTimeout)
		defer cancel()
		if !c.WaitForCacheSync(ctx) {
			return errors.New("the cache has not synced yet")
		}
		return nil
	}
}
