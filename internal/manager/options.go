// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package manager runs meshi: one controller-runtime manager with the
// sync worker and the host controller (in the leader only), the
// inventory API and the web UI (in every replica), health probes and
// metrics. cmd/meshi turns its flags into Options and calls Run;
// hack/devserver runs it against envtest and fake Hetzner APIs.
package manager

import (
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/controller"
)

// LeaderElectionID is the name of the Lease the replicas elect their
// leader with.
const LeaderElectionID = "meshi.zhurko.de"

// Defaults of the flags (docs/design.md, "Flags").
const (
	DefaultAPIBindAddress         = ":8080"
	DefaultHealthProbeBindAddress = ":8081"
	DefaultMetricsBindAddress     = ":8082"
	DefaultTokensDir              = "/etc/meshi/tokens"
)

// Options configure Run. The exported fields up to UIDir are meshi's
// flags (BindFlags); the rest are for programs that embed the manager.
type Options struct {
	// APIBindAddress is where the API and the UI listen.
	APIBindAddress string
	// HealthProbeBindAddress serves /healthz and /readyz; "0" turns it off.
	HealthProbeBindAddress string
	// MetricsBindAddress serves the Prometheus metrics; "0" turns them off.
	MetricsBindAddress string
	// LeaderElect elects a leader among the replicas; only the leader
	// runs the controllers.
	LeaderElect bool
	// LeaderElectionNamespace is where the Lease is; empty: the pod's
	// namespace (in a cluster).
	LeaderElectionNamespace string
	// WatchNamespaces limits meshi to these namespaces; empty: all.
	WatchNamespaces []string
	// DefaultNamespace is the namespace of new accounts that name none;
	// empty: "default", or the first of WatchNamespaces.
	DefaultNamespace string
	// DefaultSyncInterval is an account's sync interval when it sets none.
	DefaultSyncInterval time.Duration
	// MaxConcurrentOperations is how many host operations run at once.
	MaxConcurrentOperations int
	// AuthMode is the API's authentication: "token" or "none".
	AuthMode string
	// TokensDir holds the token files admin and viewer (auth mode token).
	TokensDir string
	// UIDir, when set, serves the UI from this directory instead of the
	// build embedded into the binary.
	UIDir string

	// Logger is the manager's logger; the zero value: controller-runtime's
	// (ctrl.Log, set with ctrl.SetLogger).
	Logger logr.Logger
	// DevelopmentProviderURLs, for hack/devserver only, is the API base
	// URL of a provider type for accounts whose Secret sets no url (its
	// fake Hetzner APIs). meshi's flags never set it.
	DevelopmentProviderURLs map[v1alpha1.ProviderType]string

	// skipNameValidation lets the tests run several managers in one
	// process (controller names are unique per process).
	skipNameValidation bool
}

// DefaultOptions are the flags' defaults.
func DefaultOptions() Options {
	return Options{
		APIBindAddress:          DefaultAPIBindAddress,
		HealthProbeBindAddress:  DefaultHealthProbeBindAddress,
		MetricsBindAddress:      DefaultMetricsBindAddress,
		DefaultSyncInterval:     controller.DefaultSyncInterval,
		MaxConcurrentOperations: controller.DefaultMaxConcurrentOperations,
		AuthMode:                apiserver.AuthModeToken,
		TokensDir:               DefaultTokensDir,
	}
}

// BindFlags registers meshi's flags on fs, with o's values as their
// defaults (DefaultOptions' for meshi).
func (o *Options) BindFlags(fs *flag.FlagSet) {
	fs.StringVar(&o.APIBindAddress, "api-bind-address", o.APIBindAddress, "address the API and the UI listen on")
	fs.StringVar(&o.HealthProbeBindAddress, "health-probe-bind-address", o.HealthProbeBindAddress, "address of /healthz and /readyz; 0 turns them off")
	fs.StringVar(&o.MetricsBindAddress, "metrics-bind-address", o.MetricsBindAddress, "address of the Prometheus metrics; 0 turns them off")
	fs.BoolVar(&o.LeaderElect, "leader-elect", o.LeaderElect, "elect a leader among the replicas; only the leader runs the controllers")
	fs.StringVar(&o.LeaderElectionNamespace, "leader-election-namespace", o.LeaderElectionNamespace, "namespace of the leader election Lease (default: the pod's namespace)")
	fs.Var((*namespaceList)(&o.WatchNamespaces), "watch-namespaces", "comma-separated namespaces to watch (default: all)")
	fs.StringVar(&o.DefaultNamespace, "default-namespace", o.DefaultNamespace, `namespace of new accounts that name none (default: "default", or the first of --watch-namespaces)`)
	fs.DurationVar(&o.DefaultSyncInterval, "default-sync-interval", o.DefaultSyncInterval, "sync interval of accounts that set none (at least 1m)")
	fs.IntVar(&o.MaxConcurrentOperations, "max-concurrent-operations", o.MaxConcurrentOperations, "host operations that run at once")
	fs.StringVar(&o.AuthMode, "auth-mode", o.AuthMode, "API authentication: token, or none (only behind an authenticating proxy)")
	fs.StringVar(&o.TokensDir, "tokens-dir", o.TokensDir, "directory of the API token files admin and viewer (auth mode token)")
	fs.StringVar(&o.UIDir, "ui-dir", o.UIDir, "serve the UI from this directory instead of the embedded build (development)")
}

// namespaceList is a flag of comma-separated namespaces.
type namespaceList []string

func (l *namespaceList) String() string {
	if l == nil {
		return ""
	}
	return strings.Join(*l, ",")
}

func (l *namespaceList) Set(v string) error {
	*l = nil
	for _, ns := range strings.Split(v, ",") {
		if ns = strings.TrimSpace(ns); ns != "" && !slices.Contains(*l, ns) {
			*l = append(*l, ns)
		}
	}
	return nil
}

// Complete fills in what is unset (the default namespace from
// WatchNamespaces, the controllers' defaults) and checks the options.
func (o Options) Complete() (Options, error) {
	if o.DefaultNamespace == "" {
		o.DefaultNamespace = apiserver.DefaultNamespace
		if len(o.WatchNamespaces) > 0 {
			o.DefaultNamespace = o.WatchNamespaces[0]
		}
	}
	if o.DefaultSyncInterval == 0 {
		o.DefaultSyncInterval = controller.DefaultSyncInterval
	}
	if o.MaxConcurrentOperations == 0 {
		o.MaxConcurrentOperations = controller.DefaultMaxConcurrentOperations
	}
	if o.AuthMode == "" {
		o.AuthMode = apiserver.AuthModeToken
	}
	return o, o.validate()
}

func (o Options) validate() error {
	var errs []error
	if o.APIBindAddress == "" || o.APIBindAddress == "0" {
		errs = append(errs, errors.New("--api-bind-address is empty: the API and the UI need an address"))
	}
	for _, ns := range o.WatchNamespaces {
		if msgs := validation.IsDNS1123Label(ns); len(msgs) > 0 {
			errs = append(errs, fmt.Errorf("--watch-namespaces: %q is not a namespace name: %s", ns, strings.Join(msgs, "; ")))
		}
	}
	if msgs := validation.IsDNS1123Label(o.DefaultNamespace); len(msgs) > 0 {
		errs = append(errs, fmt.Errorf("--default-namespace: %q is not a namespace name: %s", o.DefaultNamespace, strings.Join(msgs, "; ")))
	} else if len(o.WatchNamespaces) > 0 && !slices.Contains(o.WatchNamespaces, o.DefaultNamespace) {
		errs = append(errs, fmt.Errorf("--default-namespace %q is not one of --watch-namespaces %s: meshi would not see the accounts added there", o.DefaultNamespace, strings.Join(o.WatchNamespaces, ",")))
	}
	if o.LeaderElectionNamespace != "" {
		if msgs := validation.IsDNS1123Label(o.LeaderElectionNamespace); len(msgs) > 0 {
			errs = append(errs, fmt.Errorf("--leader-election-namespace: %q is not a namespace name: %s", o.LeaderElectionNamespace, strings.Join(msgs, "; ")))
		}
	}
	if o.DefaultSyncInterval < controller.MinSyncInterval {
		errs = append(errs, fmt.Errorf("--default-sync-interval %s is shorter than %s", o.DefaultSyncInterval, controller.MinSyncInterval))
	}
	if o.MaxConcurrentOperations < 1 {
		errs = append(errs, fmt.Errorf("--max-concurrent-operations %d: at least 1 operation must run at once", o.MaxConcurrentOperations))
	}
	switch o.AuthMode {
	case apiserver.AuthModeToken:
		if o.TokensDir == "" {
			errs = append(errs, errors.New("--tokens-dir is empty: auth mode token reads the tokens from there"))
		}
	case apiserver.AuthModeNone:
	default:
		errs = append(errs, fmt.Errorf("--auth-mode %q: use %s or %s", o.AuthMode, apiserver.AuthModeToken, apiserver.AuthModeNone))
	}
	return errors.Join(errs...)
}
