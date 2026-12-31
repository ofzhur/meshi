// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package manager runs meshi: one controller-runtime manager with the
// sync worker and the host controller (in the leader only), the
// inventory API and the web UI (in every replica), the audit log, health
// probes and metrics, and, with --auth-config in auth mode token, the
// sign-in (auth.go). cmd/meshi turns its flags into Options and calls
// Run, or with --database OpenDatabase and Database.Run (database.go);
// hack/devserver runs it on either store and against fake Hetzner APIs.
package manager

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/ofzhur/ump/pkg/profile"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/apiserver"
	authconfig "github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/controller"
	"github.com/ofzhur/meshi/internal/osprofile"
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

// Options configure Run. The exported fields up to DatabasePasswordFile are
// meshi's flags (BindFlags); the rest are for programs that embed the
// manager.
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
	// ClusterNamespaces are the namespaces whose clusters may take servers of
	// the inventory, which is DefaultNamespace: Cluster API's objects and
	// meshi's kinds for them are there. Empty: no clusters.
	ClusterNamespaces []string
	// MultiNamespace has the UI show namespaces even while one is in use
	// (GET /api/v1/info's multiNamespace). Without it, the UI shows them
	// once meshi watches several namespaces or accounts, hosts and OS
	// profiles are in several. It changes no permission and nothing meshi watches.
	MultiNamespace bool
	// DefaultSyncInterval is an account's sync interval when it sets none.
	DefaultSyncInterval time.Duration
	// MaxConcurrentOperations is how many host operation steps run at
	// once: an operation of one step is one step; operations of several
	// steps may be under way between their steps in any number.
	MaxConcurrentOperations int
	// MaxAutomaticOperationsPerAccount is how many hosts of an account
	// meshi acquires by itself at once.
	MaxAutomaticOperationsPerAccount int
	// AcquisitionForNewAccounts says whether an account created over the
	// API or in the UI without saying so has meshi examine its hosts
	// before they are Available. Accounts created with kubectl or the
	// chart say it themselves.
	AcquisitionForNewAccounts bool
	// UmpStorage is the base URL of ump's storage, which publishes the OS
	// profiles; empty: ump's own (profile.DefaultStorage). It is read
	// without credentials, and has none in it.
	UmpStorage string
	// UmpRescueVersion is the version of ump's rescue image an install
	// loads; empty: controller.DefaultRescueVersion.
	UmpRescueVersion string
	// AuthMode is the API's authentication: "token" or "none".
	AuthMode string
	// TokensDir holds the token files admin and viewer (auth mode token).
	// It may be empty with AuthConfig, and with a Database whose people have
	// accounts: no shared tokens.
	TokensDir string
	// UIDir, when set, serves the UI from this directory instead of the
	// build embedded into the binary.
	UIDir string
	// AuthConfig is the path of auth.yaml (kind AuthConfig), read at
	// start and again every 10 seconds. With its publicURL, in auth mode
	// token, meshi serves sign-in sessions: identity providers, local
	// users, the shared tokens typed into the UI, and role bindings.
	// Empty, or a file that does not exist: shared tokens only.
	AuthConfig string
	// SignIn is how people sign in to a meshi with Database that has no
	// AuthConfig: SignInTwoFactor, SignInPassword or SignInToken. Empty: as
	// the database notes, and SignInTwoFactor for a new one (signin.go).
	SignIn string
	// AllowedHosts are the host names and addresses the API answers for;
	// a request for another host gets 421. auth.yaml adds the host of
	// publicURL and its allowedHosts. Empty: the Host check is off.
	AllowedHosts []string
	// TrustedProxies are the CIDRs of proxies whose X-Forwarded-For names
	// the client's address (with auth.yaml's trustedProxies).
	TrustedProxies []string
	// NodeAddresses are the IP addresses of the machine that meshi runs on,
	// where it cannot see them itself: of the node of its pod, or of the host of
	// its container. And they are those of others whose root can take any role, such
	// as the machines of the other meshis on a PostgreSQL server. A terminal on a
	// host at one of them needs hosts.shell in all namespaces.
	NodeAddresses []string
	// ProxyUserHeader is the header a trusted proxy names the person in,
	// for the audit log and requestedBy; auth mode none only. It gives no
	// role.
	ProxyUserHeader string
	// SystemNamespace is meshi's own namespace, which holds the users,
	// role bindings, sessions and sign-in Secrets. Empty: the pod's
	// namespace, when AuthConfig is set in auth mode token; with Database
	// DatabaseSystemNamespace.
	SystemNamespace string
	// Database is where meshi keeps everything when it is not Kubernetes:
	// sqlite:<file>, or the URL of a database on a PostgreSQL server
	// (OpenDatabase). Empty: Kubernetes.
	Database string
	// DatabaseKeyFile holds the key that the Secrets in Database are
	// encrypted with; empty: <file>.key. A database on a server needs it.
	DatabaseKeyFile string
	// DatabasePasswordFile holds the password for a database on a server; it
	// is read for each new connection.
	DatabasePasswordFile string

	// Logger is the manager's logger; the zero value: controller-runtime's
	// (ctrl.Log, set with ctrl.SetLogger).
	Logger logr.Logger
	// DevelopmentProviderURLs, for hack/devserver only, is the API base
	// URL of a provider type for accounts whose Secret sets no url (its
	// fake Hetzner APIs). meshi's flags never set it.
	DevelopmentProviderURLs map[v1alpha1.ProviderType]string
	// AuditLog receives the audit log, one JSON line per event; nil is
	// os.Stderr.
	AuditLog io.Writer
	// DevelopmentIdleTimeout, for hack/devserver only, replaces
	// sessions.idleTimeout of auth.yaml, also below its range (1m to 8h),
	// so that a test sees the idle warning and the sign-out within
	// seconds. meshi's flags never set it. Zero keeps auth.yaml's.
	DevelopmentIdleTimeout time.Duration

	// database is the open database, when meshi runs on one.
	database *Database
	// databaseFrom is what named Database, for the messages; empty: the
	// flag --database.
	databaseFrom string
	// tokenSecret says that the shared tokens are not in files but in the
	// store itself (token.Secret), and TokensDir is empty: on a database that
	// several meshis have open, all of them need the same ones.
	tokenSecret bool
	// makeTokens has the first start make the shared tokens
	// (Database.makeTokens).
	makeTokens bool
	// defaultTokens says that TokensDir is the default of a database, as no
	// flag names it.
	defaultTokens bool
	// container says that meshi runs in a container of its image
	// (ContainerVariable).
	container bool
	// builtIn are the settings of the sign-in when no auth.yaml has them
	// (Database.settleSignIn).
	builtIn *authconfig.Config
	// settingsFile is the file that named Database for a command
	// (CompleteCommandFlags). Those are the service's settings, so what
	// they do not have, the service does not have either.
	settingsFile string
	// skipNameValidation lets the tests run several managers in one
	// process (controller names are unique per process).
	skipNameValidation bool
	// authRetry is how often meshi tries again to turn sign-in sessions
	// on after a failure; zero is authRetryInterval.
	authRetry time.Duration
	// authConfigInterval is how often auth.yaml is read again; zero is
	// config.DefaultWatchInterval.
	authConfigInterval time.Duration
	// clusterInterval is how often the controllers for clusters look for what no
	// watch tells them of; zero is clusters.DefaultInterval.
	clusterInterval time.Duration
	// passwordHash are the parameters of local users' password hashes;
	// the tests make them cheap. The zero value is the default.
	passwordHash password.Options
	// dial opens the host controller's connections to the servers; tests
	// and the dev server put servers of their own behind it. nil is a
	// net.Dialer.
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// fasterElection and exit are Testing.FasterElection and Testing.Exit.
	fasterElection int
	exit           func(code int)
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

		MaxAutomaticOperationsPerAccount: controller.DefaultMaxAutomaticOperationsPerAccount,
		AcquisitionForNewAccounts:        true,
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
	fs.Var((*listFlag)(&o.WatchNamespaces), "watch-namespaces", "comma-separated namespaces to watch (default: all)")
	fs.StringVar(&o.DefaultNamespace, "default-namespace", o.DefaultNamespace, `namespace of new accounts that name none (default: "default", or the first of --watch-namespaces)`)
	fs.Var((*listFlag)(&o.ClusterNamespaces), "cluster-namespaces", "comma-separated namespaces whose clusters (Cluster API) may take servers of --default-namespace; none of the inventory's, and not with --database (default: none, no clusters)")
	fs.BoolVar(&o.MultiNamespace, "multi-namespace", o.MultiNamespace, "show namespaces in the UI even while accounts, hosts and OS profiles are in one (default: only once they are in several)")
	fs.DurationVar(&o.DefaultSyncInterval, "default-sync-interval", o.DefaultSyncInterval, "sync interval of accounts that set none (at least 1m)")
	fs.IntVar(&o.MaxConcurrentOperations, "max-concurrent-operations", o.MaxConcurrentOperations, "host operation steps that run at once")
	fs.IntVar(&o.MaxAutomaticOperationsPerAccount, "max-automatic-operations-per-account", o.MaxAutomaticOperationsPerAccount, "hosts of an account meshi acquires by itself at once")
	fs.BoolVar(&o.AcquisitionForNewAccounts, "acquisition-for-new-accounts", o.AcquisitionForNewAccounts, "accounts created over the API or in the UI that do not say have their hosts acquired before they are Available; one with an SSH key also has its servers wait in the ISP's rescue system: a host is Available only there, and meshi moves its server back after a restart")
	fs.StringVar(&o.UmpStorage, "ump-storage", o.UmpStorage, "base URL of ump's storage, which publishes the OS profiles, without credentials (default: "+profile.DefaultStorage+")")
	fs.StringVar(&o.UmpRescueVersion, "ump-rescue-version", o.UmpRescueVersion, "version of ump's rescue image an install loads; its installer must run detached (default: "+controller.DefaultRescueVersion+")")
	fs.StringVar(&o.AuthMode, "auth-mode", o.AuthMode, "API authentication: token, or none (only behind an authenticating proxy)")
	fs.StringVar(&o.TokensDir, "tokens-dir", o.TokensDir, "directory of the API token files admin and viewer (auth mode token); may be empty with --auth-config, or where people have accounts (--sign-in): no shared tokens")
	fs.StringVar(&o.UIDir, "ui-dir", o.UIDir, "serve the UI from this directory instead of the embedded build (development)")
	fs.StringVar(&o.AuthConfig, "auth-config", o.AuthConfig, "path of auth.yaml: publicURL, identity providers, local users, role bindings (default: none, shared tokens only)")
	fs.StringVar(&o.SignIn, "sign-in", o.SignIn, "with --database, and without --auth-config, how people sign in: two-factor (a password and the code of an app), password (no second factor; a password then has 15 characters at least), or token (the shared tokens) (default: as the database has noted; two-factor for a new one, token for one from before this flag)")
	fs.Var((*listFlag)(&o.AllowedHosts), "allowed-hosts", "comma-separated host names and addresses the API answers for; others get 421 (default: none, the check is off)")
	fs.Var((*listFlag)(&o.TrustedProxies), "trusted-proxies", "comma-separated CIDRs of proxies whose X-Forwarded-For names the client's address")
	fs.Var((*listFlag)(&o.NodeAddresses), "node-addresses", "comma-separated IP addresses of the machine that meshi's container runs on, which it cannot see itself, and of others whose root can take any role, such as those of the other meshis on a PostgreSQL server: a terminal on these servers needs the role admin in all namespaces")
	fs.StringVar(&o.ProxyUserHeader, "proxy-user-header", o.ProxyUserHeader, "auth mode none: the header in which a trusted proxy names the person, for the audit log (it gives no role)")
	fs.StringVar(&o.SystemNamespace, "system-namespace", o.SystemNamespace, "meshi's own namespace, with its users, role bindings, sessions and sign-in Secrets (default: the pod's namespace; with --database: "+DatabaseSystemNamespace+")")
	fs.StringVar(&o.Database, "database", o.Database, "keep everything in a database of meshi's own instead of in Kubernetes: sqlite:<file>, or "+formPostgres+" for one on a PostgreSQL server, without the password (default: $"+DatabaseVariable+", else none: Kubernetes)")
	fs.StringVar(&o.DatabaseKeyFile, "database-key-file", o.DatabaseKeyFile, "file with the key that the credentials in --database are encrypted with; made at the first start. Needed with a PostgreSQL server, and every meshi on its database needs a copy (default: the database's file with .key after it)")
	fs.StringVar(&o.DatabasePasswordFile, "database-password-file", o.DatabasePasswordFile, "file with the password for --database on a PostgreSQL server; read for each new connection")
}

// listFlag is a flag of comma-separated values: blanks trimmed, empty
// values and repeats left out.
type listFlag []string

func (l *listFlag) String() string {
	if l == nil {
		return ""
	}
	return strings.Join(*l, ",")
}

func (l *listFlag) Set(v string) error {
	*l = nil
	for _, item := range strings.Split(v, ",") {
		if item = strings.TrimSpace(item); item != "" && !slices.Contains(*l, item) {
			*l = append(*l, item)
		}
	}
	return nil
}

// logger is Logger, or controller-runtime's.
func (o Options) logger() logr.Logger {
	if o.Logger.GetSink() == nil {
		return ctrl.Log.WithName("meshi")
	}
	return o.Logger
}

// auditLog is AuditLog, or os.Stderr.
func (o Options) auditLog() io.Writer {
	if o.AuditLog == nil {
		return os.Stderr
	}
	return o.AuditLog
}

// Complete fills in what is unset (the default namespace from
// WatchNamespaces, the controllers' defaults, the system namespace from
// the pod's when sign-in sessions may be on, or meshi's own with a
// database) and checks the options.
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
	if o.MaxAutomaticOperationsPerAccount == 0 {
		o.MaxAutomaticOperationsPerAccount = controller.DefaultMaxAutomaticOperationsPerAccount
	}
	if o.AuthMode == "" {
		o.AuthMode = apiserver.AuthModeToken
	}
	if o.SystemNamespace == "" && o.Database != "" {
		o.SystemNamespace = DatabaseSystemNamespace
	}
	var errs []error
	if o.SystemNamespace == "" && o.signInPossible() {
		ns, err := podNamespace()
		switch {
		case errors.Is(err, fs.ErrNotExist):
			errs = append(errs, errors.New("--auth-config needs --system-namespace when meshi does not run in a pod"))
		case err != nil:
			errs = append(errs, fmt.Errorf("--system-namespace: %w; set the flag", err))
		default:
			o.SystemNamespace = ns
		}
	}
	return o, errors.Join(append(errs, o.validate())...)
}

// signInPossible says whether these options can turn sign-in sessions
// on: auth mode token with an auth.yaml, which may set publicURL now or
// later, or with the settings that meshi has built in.
func (o Options) signInPossible() bool {
	return o.AuthMode == apiserver.AuthModeToken && (o.AuthConfig != "" || o.builtIn != nil)
}

// noTokens says whether these options leave the roles without shared tokens.
func (o Options) noTokens() bool { return o.TokensDir == "" && !o.tokenSecret }

// shared says whether other meshis may have the database open too, and alone
// that none has. On Kubernetes nobody says how many there are, so neither holds.
func (o Options) shared() bool { return o.database != nil && o.database.store.Shared() }
func (o Options) alone() bool  { return o.database != nil && !o.shared() }

func (o Options) validate() error {
	var errs []error
	if o.APIBindAddress == "" || o.APIBindAddress == "0" {
		errs = append(errs, errors.New("--api-bind-address is empty: the API and the UI need an address"))
	} else if _, _, err := splitAddress(o.APIBindAddress); err != nil {
		// Before a database is made: how people sign in to a new one depends on
		// the address.
		errs = append(errs, fmt.Errorf("--api-bind-address: %w: write it with a port, as in 127.0.0.1:8080", err))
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
	errs = append(errs, o.validateClusters()...)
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
	if o.MaxAutomaticOperationsPerAccount < 1 {
		errs = append(errs, fmt.Errorf("--max-automatic-operations-per-account %d: at least 1 (to acquire no hosts, turn the account's acquisition off)", o.MaxAutomaticOperationsPerAccount))
	}
	if o.UmpStorage != "" {
		if err := osprofile.CheckURL(o.UmpStorage); err != nil {
			errs = append(errs, fmt.Errorf("--ump-storage: %w", err))
		}
	}
	if o.UmpRescueVersion != "" {
		if err := controller.CheckRescueVersion(o.UmpRescueVersion); err != nil {
			errs = append(errs, fmt.Errorf("--ump-rescue-version: %w", err))
		}
	}
	switch o.AuthMode {
	case apiserver.AuthModeToken:
		if o.noTokens() && o.AuthConfig == "" && !o.people() && o.builtIn == nil {
			errs = append(errs, o.validateNoTokens()...)
		}
	case apiserver.AuthModeNone:
	default:
		errs = append(errs, fmt.Errorf("--auth-mode %q: use %s or %s", o.AuthMode, apiserver.AuthModeToken, apiserver.AuthModeNone))
	}
	if o.TokensDir != "" {
		if st, err := os.Stat(o.TokensDir); err == nil && !st.IsDir() {
			errs = append(errs, fmt.Errorf("--tokens-dir %s is not a directory: it holds the token files admin and viewer", o.TokensDir))
		}
	}
	if o.AuthConfig != "" {
		st, err := os.Stat(o.AuthConfig)
		switch {
		case err == nil && st.IsDir():
			errs = append(errs, fmt.Errorf("--auth-config %s is a directory; name the file, as %s/auth.yaml", o.AuthConfig, strings.TrimSuffix(o.AuthConfig, "/")))
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			errs = append(errs, fmt.Errorf("--auth-config: %w", err))
		}
	}
	for _, a := range o.NodeAddresses {
		if _, err := netip.ParseAddr(a); err != nil {
			errs = append(errs, fmt.Errorf("--node-addresses: %q is not an IP address", a))
		}
	}
	if _, err := apiserver.ParseAllowedHosts(o.AllowedHosts); err != nil {
		errs = append(errs, fmt.Errorf("--allowed-hosts: %w", err))
	}
	if _, err := apiserver.ParseTrustedProxies(o.TrustedProxies); err != nil {
		errs = append(errs, fmt.Errorf("--trusted-proxies: %w", err))
	}
	if h := o.ProxyUserHeader; h != "" {
		switch {
		case !headerName(h):
			errs = append(errs, fmt.Errorf("--proxy-user-header %q is not a header name", h))
		case o.AuthMode != apiserver.AuthModeNone:
			errs = append(errs, fmt.Errorf("--proxy-user-header %s needs --auth-mode %s: in auth mode %s the token or the session names the person", h, apiserver.AuthModeNone, o.AuthMode))
		case len(o.TrustedProxies) == 0 && o.AuthConfig == "":
			errs = append(errs, fmt.Errorf("--proxy-user-header %s needs the proxy's address in --trusted-proxies (or in trustedProxies of --auth-config): meshi reads the header only from a trusted proxy", h))
		}
	}
	if o.DevelopmentIdleTimeout < 0 {
		errs = append(errs, fmt.Errorf("the development idle timeout %s is negative", o.DevelopmentIdleTimeout))
	}
	if o.SystemNamespace != "" {
		if msgs := validation.IsDNS1123Label(o.SystemNamespace); len(msgs) > 0 {
			errs = append(errs, fmt.Errorf("--system-namespace: %q is not a namespace name: %s", o.SystemNamespace, strings.Join(msgs, "; ")))
		}
	}
	errs = append(errs, o.validateSignIn()...)
	return errors.Join(append(errs, o.validateDatabase()...)...)
}

// headerName says whether s is an HTTP header name (RFC 9110's token).
func headerName(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", c):
		default:
			return false
		}
	}
	return true
}
