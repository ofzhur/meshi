// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package apiserver is meshi's inventory API (docs/api.md): a JSON view
// of the MeshiAccounts and MeshiHosts, the live events of their changes,
// bearer-token authentication and the web UI's files.
//
// Nothing here talks to an ISP: changes are changes to the custom
// resources (an operation is a request annotation the host controller
// runs), so the server runs in every replica, not only the leader. It
// connects to a server of an ISP for two things: to read the host key that a
// person is to confirm, without logging in, and, where auth.yaml turns
// terminals on, to log in for the shell that an administrator opens
// (terminal.go).
package apiserver

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/ratelimit"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/osprofile"
)

// The API's needs of the Kubernetes API.
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshiaccounts;meshihosts;meshiosprofiles,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshihosts/status,verbs=patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshihostdisks,verbs=get;create;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;create;update;patch;delete

// Defaults of Options.
const (
	DefaultBindAddress         = ":8080"
	DefaultNamespace           = "default"
	DefaultSyncInterval        = 15 * time.Minute
	defaultKeepalive           = 25 * time.Second
	defaultShutdownGracePeriod = 15 * time.Second
	// defaultReadTimeout bounds reading a request, its body included.
	// Event streams clear it once they start.
	defaultReadTimeout = 30 * time.Second
	// defaultStreamWriteTimeout is how long one write of an event stream
	// may take before the stream ends.
	defaultStreamWriteTimeout = 30 * time.Second
)

// Options configure the API server.
type Options struct {
	// Client reads (through the manager's cache in production) and
	// writes the custom resources and the Secrets the API manages.
	Client client.Client
	// APIReader, when set, reads what must not come from the cache:
	// Secrets (meshi does not cache them) and objects re-read after a
	// conflict. The manager's GetAPIReader(). Nil uses Client.
	APIReader client.Reader
	// Events feeds GET /api/v1/events; nil answers it 503.
	Events EventSource
	// Ready says for GET /readyz whether meshi is ready: nil, or why not,
	// which nobody but the log learns. Each request asks it, anybody's, so
	// it has to be cheap and to answer soon. Nil: always ready.
	Ready func() error
	// BindAddress is where Start listens (":8080").
	BindAddress string
	// AuthMode is "token" (the default) or "none".
	AuthMode string
	// TokensDir holds the files admin and viewer, when Tokens is nil.
	TokensDir string
	// TokenFiles, when set, reads the files of TokensDir in place of
	// token.Files, or tokens that are elsewhere, when there is no TokensDir.
	TokenFiles token.Source
	// Tokens authenticates the shared bearer tokens. Nil: New makes one
	// on TokensDir (no shared tokens when TokensDir is empty), with
	// Throttle, Recorder and Log, and Start runs it.
	Tokens *token.Authenticator
	// Throttle counts failed authentications per source address. Nil:
	// New makes one, and Start runs it. The server sets its limit from
	// auth.yaml (throttle.failuresPerAddress). One throttle serves the
	// shared tokens, the session cookies and the local sign-ins.
	Throttle *token.Throttle
	// Authenticator, when set, finds the principal of a request in auth
	// mode token in place of Tokens: the authenticator of
	// internal/auth/httpauth, which takes a bearer token through Tokens
	// and, without an Authorization header, the session cookie. When it
	// also implements authz.Rechecker, event streams check their
	// principal again with it; otherwise with Tokens. Nil: shared tokens
	// only. Auth mode none does not use it.
	Authenticator authz.Authenticator
	// Authorizer computes what a principal holds from the role bindings.
	// Nil: shared tokens hold their role in every namespace, and other
	// principals nothing. Auth mode none gives every request admin in
	// every namespace and does not use it.
	Authorizer authz.Authorizer
	// AuthRoutes are endpoints the server mounts for another package: the
	// sign-in, session and administration routes of
	// internal/auth/httpauth. Nil: none (no sign-in sessions).
	AuthRoutes []Route
	// AuthConfig gives auth.yaml at once and after every change (a
	// *config.Watcher). The server takes publicURL (HSTS, the trusted
	// origin of the CSRF check, a host of the Host check),
	// allowedHosts, trustedProxies, throttle.failuresPerAddress and
	// audit.reads from it. Nil: no auth.yaml.
	AuthConfig ConfigSource
	// AllowedHosts are the hosts of --allowed-hosts: host names and IP
	// addresses. A request for another host gets 421 misdirected_host.
	// Empty: the Host check is off, whatever auth.yaml says.
	AllowedHosts []string
	// TrustedProxies are the CIDRs of --trusted-proxies (and addresses
	// alone): proxies whose X-Forwarded-For names the source address.
	TrustedProxies []string
	// ProxyUserHeader is the header that names the person in auth mode
	// none (--proxy-user-header), read only on requests from a trusted
	// proxy. The name goes to the audit log and requestedBy; it gives no
	// role. Only with auth mode none.
	ProxyUserHeader string
	// Recorder receives the audit events of requests (access.denied,
	// api.write, api.read) and, for the Tokens and Throttle New makes,
	// theirs. Nil records nothing.
	Recorder audit.Recorder
	// DefaultNamespace is the namespace of new accounts and OS profiles
	// that name none.
	DefaultNamespace string
	// SystemNamespace is meshi's own namespace (--system-namespace),
	// which holds its sign-in data. While auth.yaml sets publicURL, the
	// API creates no accounts and no OS profiles there, and Start logs a
	// warning that names the accounts that are. Empty: no such check.
	SystemNamespace string
	// WatchNamespaces are the namespaces meshi watches (the manager's
	// cache holds); empty: all. Accounts and OS profiles are created
	// there only, and reads of other namespaces find nothing.
	WatchNamespaces []string
	// MultiNamespace has Info say multiNamespace to every caller, so
	// that the UI shows namespaces even while one is in use
	// (--multi-namespace). Without it, Info says so when WatchNamespaces
	// has several, or when the caller reads accounts, hosts or OS profiles
	// in several.
	// Presentation only: the API takes and answers namespaces either way.
	MultiNamespace bool
	// DefaultSyncInterval is an account's sync interval when it sets
	// none (15m).
	DefaultSyncInterval time.Duration
	// AcquisitionForNewAccounts is the acquisition setting of an account
	// created without one.
	AcquisitionForNewAccounts bool
	// Profiles reads the OS profiles ump's storage publishes; nil: a
	// cache on ump's own storage.
	Profiles *osprofile.Cache
	// Dial opens the connection to a server whose host key a person is to
	// confirm (POST .../login/host-key), or on which they open a terminal, as
	// the host controller's Dial does for its logins; nil: a net.Dialer.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Sessions finds the session of a signed-in person for a terminal on a host
	// (GET .../terminal). Nil: there are no terminals, whatever auth.yaml says.
	Sessions authz.PersonSessions
	// NodeAddresses are IP addresses of the machine that meshi runs on and does
	// not see itself, in a container, and of others whose root can take any role. A
	// terminal there needs hosts.shell in all namespaces, as at the addresses that
	// meshi sees.
	NodeAddresses []string
	// Storage is where meshi keeps its objects, for GET /api/v1/info;
	// empty: StorageKubernetes.
	Storage string
	// People says how people get accounts of their own while the shared tokens
	// are the only way to sign in, for GET /api/v1/info. Its How is
	// PeopleByFlag, PeopleOverHTTPS, PeopleInFile or PeopleByChart, or empty
	// to say nothing. Where people have accounts the server sees it itself.
	People PeopleSetup
	// UI holds the web UI's build (index.html, assets/); nil serves a
	// page saying the UI was not built.
	UI fs.FS
	// Version is meshi's version, for GET /api/v1/info.
	Version string
	// Log receives the server's log lines.
	Log logr.Logger
}

// ConfigSource hands out auth.yaml: Subscribe calls fn with the current
// configuration at once, and with each new one after a change.
// *config.Watcher is one.
type ConfigSource interface {
	Subscribe(fn func(*config.Config))
}

var _ ConfigSource = (*config.Watcher)(nil)

// Route is an endpoint another package serves through the API server:
// the routes of internal/auth/httpauth. The server mounts Handler at
// Method and Path, a ServeMux pattern's path under /api/v1/ or /auth/
// ("/auth/login/{provider}"). Before Handler runs, the request passes
// the server's Host and CSRF checks, and, unless Permission is
// authz.Public, the server authenticates it and checks Permission: a
// principal for authz.Authenticated, else the permission in the
// namespace of the path, or in some namespace for paths without one (the
// access permissions apply to all namespaces only). The principal, with
// its grants, is then in the request's context (authz.FromContext).
// Handler writes its own answers, errors included.
//
// internal/auth/httpauth keeps a route table of the same fields, which
// converts to Route (apiserver.Route(r)).
type Route struct {
	Method     string
	Path       string
	Permission authz.Permission
	Handler    http.Handler
}

// Server is the inventory API server: a manager.Runnable that runs in
// every replica.
type Server struct {
	opts   Options
	reader client.Reader
	mux    *http.ServeMux

	// tokens authenticates shared bearer tokens; authn finds a request's
	// principal in auth mode token (Options.Authenticator, or tokens);
	// rechecker checks a stream's principal again.
	tokens    *token.Authenticator
	authn     authz.Authenticator
	rechecker authz.Rechecker
	throttle  *token.Throttle
	recorder  audit.Recorder
	// runnables are what New made and Start runs: the token
	// authenticator and the throttle when Options did not give them, and
	// csrfDenials, which records the counts of its windows.
	runnables []manager.Runnable

	hosts   *hostCheck
	reqInfo *requestInfo
	csrf    *csrfGuard
	// csrfDenials records the CSRF guard's refusals as access.denied, per
	// source address: the guard runs before authentication, so anyone
	// can cause them.
	csrfDenials *audit.Aggregator
	proxyHeader string
	// site is what auth.yaml says now.
	site atomic.Pointer[siteConfig]

	// now is the clock; tests replace it.
	now func() time.Time
	// unavailableLog limits the ERROR line of 503 auth_unavailable
	// answers to one a minute.
	unavailableLog ratelimit.LogLimiter
	// keepalive is how often an idle event stream gets a comment.
	keepalive time.Duration
	// readTimeout is the http.Server's ReadTimeout.
	readTimeout time.Duration
	// The caps on event streams open at once: in all, per session, per
	// shared token role, and per source address in auth mode none.
	// streams counts them.
	maxStreams           int
	maxStreamsPerSession int
	maxStreamsPerToken   int
	maxStreamsPerAddress int
	streams              streamCounter
	// streamWriteTimeout is how long one write of an event stream may
	// take.
	streamWriteTimeout time.Duration

	addrMu sync.Mutex
	addr   net.Addr
	// started is set once Start runs, and stopping when it begins to end.
	started, stopping atomic.Bool

	// inUse are the namespaces with accounts, hosts or OS profiles that
	// Info found last, comma-separated, so that a change to several is logged once.
	// inUseMu is held while Info reads them from the cache and logs.
	inUseMu sync.Mutex
	inUse   string

	// hostKeyReads are the slots of the host keys being read
	// (hostKeySlots).
	hostKeyReads chan struct{}

	// terminalPlaces counts the terminals of each session, and terminalsOpen all
	// that have not ended, so that Start waits for them. terminalLimits are their
	// times, and interfaceAddrs the addresses of this machine; tests replace
	// both. addrsLog limits the line that says that they cannot be read. ending
	// ends with EndTerminals.
	terminalPlaces streamCounter
	terminalsOpen  atomic.Int64
	terminalLimits terminalLimits
	interfaceAddrs func() ([]net.Addr, error)
	addrsLog       ratelimit.LogLimiter
	ending         context.Context
	endAll         context.CancelFunc
}

// siteConfig is what the server takes from auth.yaml besides the hosts,
// proxies and the throttle's limit.
type siteConfig struct {
	// hstsHost is the host of an https publicURL, whose answers carry
	// Strict-Transport-Security; "" for none.
	hstsHost string
	// auditReads records api.read for every read.
	auditReads bool
	// publicURL is auth.yaml's publicURL when sign-in sessions are on;
	// "" otherwise (none set, or auth mode none).
	publicURL string
	// config is auth.yaml, for GET /api/v1/info; never nil.
	config *config.Config
}

var (
	_ manager.Runnable               = (*Server)(nil)
	_ manager.LeaderElectionRunnable = (*Server)(nil)
)

// route is one endpoint of the API.
type route struct {
	method string
	path   string
	// permission is what the route needs: a permission, checked in the
	// namespace of the path for routes with one and in some namespace for
	// the others; authz.Authenticated (a principal); or authz.Public
	// (nothing). Handlers check what the route's permission does not
	// cover (s.require). openapi.yaml names it as x-meshi-permission.
	permission authz.Permission
	handler    func(*Server) apiHandler
	// own, when set, serves the route in place of handler, and does all of its
	// checks itself.
	own func(*Server) http.Handler
}

// apiRoute makes a route.
func apiRoute(method, path string, permission authz.Permission, handler func(*Server) apiHandler) route {
	return route{method: method, path: path, permission: permission, handler: handler}
}

// apiHandler is a handler that returns its error for the caller to
// answer.
type apiHandler func(w http.ResponseWriter, r *http.Request) error

// apiRoutes are the endpoints under /api/v1, as the ServeMux patterns
// take them, with the permission each needs.
var apiRoutes = []route{
	apiRoute(http.MethodGet, "/api/v1/openapi.yaml", authz.Public, func(s *Server) apiHandler { return s.handleOpenAPI }),
	apiRoute(http.MethodGet, "/api/v1/info", authz.Authenticated, func(s *Server) apiHandler { return s.handleInfo }),
	apiRoute(http.MethodGet, "/api/v1/provider-types", authz.Authenticated, func(s *Server) apiHandler { return s.handleProviderTypes }),
	apiRoute(http.MethodGet, "/api/v1/summary", authz.InventoryRead, func(s *Server) apiHandler { return s.handleSummary }),
	apiRoute(http.MethodGet, "/api/v1/accounts", authz.InventoryRead, func(s *Server) apiHandler { return s.handleListAccounts }),
	apiRoute(http.MethodPost, "/api/v1/accounts", authz.AccountsWrite, func(s *Server) apiHandler { return s.handleCreateAccount }),
	apiRoute(http.MethodGet, "/api/v1/accounts/{namespace}/{name}", authz.InventoryRead, func(s *Server) apiHandler { return s.handleGetAccount }),
	apiRoute(http.MethodPatch, "/api/v1/accounts/{namespace}/{name}", authz.AccountsWrite, func(s *Server) apiHandler { return s.handlePatchAccount }),
	apiRoute(http.MethodDelete, "/api/v1/accounts/{namespace}/{name}", authz.AccountsWrite, func(s *Server) apiHandler { return s.handleDeleteAccount }),
	apiRoute(http.MethodPost, "/api/v1/accounts/{namespace}/{name}/sync", authz.AccountsSync, func(s *Server) apiHandler { return s.handleSyncAccount }),
	apiRoute(http.MethodPost, "/api/v1/accounts/{namespace}/{name}/ssh-key", authz.AccountsWrite, func(s *Server) apiHandler { return s.handleNewSSHKey }),
	apiRoute(http.MethodGet, "/api/v1/hosts", authz.InventoryRead, func(s *Server) apiHandler { return s.handleListHosts }),
	apiRoute(http.MethodGet, "/api/v1/hosts/{namespace}/{name}", authz.InventoryRead, func(s *Server) apiHandler { return s.handleGetHost }),
	apiRoute(http.MethodPatch, "/api/v1/hosts/{namespace}/{name}", authz.HostsUpdate, func(s *Server) apiHandler { return s.handlePatchHost }),
	apiRoute(http.MethodDelete, "/api/v1/hosts/{namespace}/{name}", authz.HostsDelete, func(s *Server) apiHandler { return s.handleDeleteHost }),
	apiRoute(http.MethodGet, "/api/v1/hosts/{namespace}/{name}/disks", authz.InventoryRead, func(s *Server) apiHandler { return s.handleHostDisks }),
	apiRoute(http.MethodPost, "/api/v1/hosts/{namespace}/{name}/disks/plan", authz.InventoryRead, func(s *Server) apiHandler { return s.handleDisksPlan }),
	apiRoute(http.MethodPut, "/api/v1/hosts/{namespace}/{name}/disks/decision", authz.HostsInstall, func(s *Server) apiHandler { return s.handleSaveDecision }),
	apiRoute(http.MethodDelete, "/api/v1/hosts/{namespace}/{name}/disks/decision", authz.HostsUpdate, func(s *Server) apiHandler { return s.handleRemoveDecision }),
	apiRoute(http.MethodPost, "/api/v1/hosts/{namespace}/{name}/login/host-key", authz.HostsUpdate, func(s *Server) apiHandler { return s.handleHostKey }),
	apiRoute(http.MethodPut, "/api/v1/hosts/{namespace}/{name}/login", authz.HostsUpdate, func(s *Server) apiHandler { return s.handleSetLogin }),
	apiRoute(http.MethodDelete, "/api/v1/hosts/{namespace}/{name}/login", authz.HostsUpdate, func(s *Server) apiHandler { return s.handleRemoveLogin }),
	{method: http.MethodGet, path: terminalPath, permission: authz.HostsShell, own: (*Server).serveTerminalRoute},
	apiRoute(http.MethodPost, "/api/v1/hosts/{namespace}/{name}/actions", authz.HostsOperate, func(s *Server) apiHandler { return s.handleAction }),
	apiRoute(http.MethodDelete, "/api/v1/hosts/{namespace}/{name}/actions/{id}", authz.HostsOperate, func(s *Server) apiHandler { return s.handleCancelOperation }),
	apiRoute(http.MethodPost, "/api/v1/hosts/{namespace}/{name}/archive", authz.HostsUpdate, func(s *Server) apiHandler { return s.handleArchiveHost }),
	apiRoute(http.MethodDelete, "/api/v1/hosts/{namespace}/{name}/archive", authz.HostsUpdate, func(s *Server) apiHandler { return s.handleRestoreHost }),
	apiRoute(http.MethodGet, "/api/v1/osprofiles", authz.InventoryRead, func(s *Server) apiHandler { return s.handleListOSProfiles }),
	apiRoute(http.MethodPost, "/api/v1/osprofiles", authz.AccountsWrite, func(s *Server) apiHandler { return s.handleCreateOSProfile }),
	apiRoute(http.MethodGet, "/api/v1/osprofiles/{namespace}/{name}", authz.InventoryRead, func(s *Server) apiHandler { return s.handleGetOSProfile }),
	apiRoute(http.MethodPatch, "/api/v1/osprofiles/{namespace}/{name}", authz.AccountsWrite, func(s *Server) apiHandler { return s.handlePatchOSProfile }),
	apiRoute(http.MethodDelete, "/api/v1/osprofiles/{namespace}/{name}", authz.AccountsWrite, func(s *Server) apiHandler { return s.handleDeleteOSProfile }),
	apiRoute(http.MethodGet, "/api/v1/osprofile-catalogue", authz.InventoryRead, func(s *Server) apiHandler { return s.handleOSProfileCatalogue }),
	apiRoute(http.MethodGet, "/api/v1/osprofile-catalogue/{name}", authz.InventoryRead, func(s *Server) apiHandler { return s.handlePublishedProfile }),
	apiRoute(http.MethodGet, "/api/v1/events", authz.InventoryRead, func(s *Server) apiHandler { return s.handleEvents }),
}

// New checks the options, fills in defaults and builds the server.
func New(opts Options) (*Server, error) {
	if opts.Client == nil {
		return nil, errors.New("api server: Options.Client is required")
	}
	if opts.AuthMode == "" {
		opts.AuthMode = AuthModeToken
	}
	switch opts.AuthMode {
	case AuthModeToken:
		if opts.TokensDir == "" && opts.TokenFiles == nil && opts.Tokens == nil && opts.Authenticator == nil {
			return nil, errors.New("api server: auth mode token needs Options.TokensDir, Tokens or Authenticator")
		}
		if opts.ProxyUserHeader != "" {
			return nil, fmt.Errorf("api server: the proxy user header %q needs auth mode %s", opts.ProxyUserHeader, AuthModeNone)
		}
	case AuthModeNone:
	default:
		return nil, fmt.Errorf("api server: unknown auth mode %q (known: %s, %s)", opts.AuthMode, AuthModeToken, AuthModeNone)
	}
	if opts.ProxyUserHeader != "" && !validHeaderName(opts.ProxyUserHeader) {
		return nil, fmt.Errorf("api server: the proxy user header %q is not a header name", opts.ProxyUserHeader)
	}
	if opts.BindAddress == "" {
		opts.BindAddress = DefaultBindAddress
	}
	if opts.DefaultNamespace == "" {
		opts.DefaultNamespace = DefaultNamespace
	}
	if opts.DefaultSyncInterval <= 0 {
		opts.DefaultSyncInterval = DefaultSyncInterval
	}
	if opts.Profiles == nil {
		opts.Profiles = osprofile.New(osprofile.Options{})
	}
	if opts.Storage == "" {
		opts.Storage = StorageKubernetes
	}
	if opts.Version == "" {
		opts.Version = "dev"
	}
	if opts.Log.GetSink() == nil {
		opts.Log = logr.Discard()
	}
	if len(opts.WatchNamespaces) > 0 {
		scope := watchedClient{Client: opts.Client, namespaces: opts.WatchNamespaces}
		opts.Client = scope
		if opts.APIReader != nil {
			opts.APIReader = watchedReader{Reader: opts.APIReader, scope: scope}
		}
	}
	proxies, err := ParseTrustedProxies(opts.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("api server: %w", err)
	}
	hosts, err := newHostCheck(opts.AllowedHosts, "", opts.Log)
	if err != nil {
		return nil, fmt.Errorf("api server: %w", err)
	}
	s := &Server{
		opts:                 opts,
		reader:               opts.APIReader,
		recorder:             opts.Recorder,
		hosts:                hosts,
		reqInfo:              newRequestInfo(proxies),
		csrf:                 newCSRFGuard(opts.AuthMode),
		proxyHeader:          opts.ProxyUserHeader,
		now:                  time.Now,
		keepalive:            defaultKeepalive,
		readTimeout:          defaultReadTimeout,
		maxStreams:           defaultMaxEventStreams,
		maxStreamsPerSession: defaultMaxStreamsPerSession,
		maxStreamsPerToken:   defaultMaxStreamsPerToken,
		maxStreamsPerAddress: defaultMaxStreamsPerAddress,
		streamWriteTimeout:   defaultStreamWriteTimeout,
		hostKeyReads:         make(chan struct{}, hostKeySlots),
		terminalLimits:       defaultTerminalLimits,
		interfaceAddrs:       net.InterfaceAddrs,
	}
	s.ending, s.endAll = context.WithCancel(context.Background())
	if s.reader == nil {
		s.reader = opts.Client
	}
	if s.recorder == nil {
		s.recorder = audit.NopRecorder{}
	}
	s.site.Store(&siteConfig{config: config.Default()})
	// The clock of what New makes is s.now, so that tests can move it.
	clock := func() time.Time { return s.now() }
	s.csrfDenials = audit.NewAggregator(s.recorder, audit.AggregatorOptions{Window: time.Minute, Now: clock})
	s.csrf.denied = s.recordCSRFDenied
	s.runnables = append(s.runnables, s.csrfDenials)
	authLog := opts.Log.WithName("auth")
	s.throttle = opts.Throttle
	if s.throttle == nil {
		s.throttle = token.NewThrottle(token.ThrottleOptions{Now: clock, Recorder: s.recorder, Log: authLog})
		s.runnables = append(s.runnables, s.throttle)
	}
	s.tokens = opts.Tokens
	if s.tokens == nil {
		src := opts.TokenFiles
		if src == nil && opts.TokensDir != "" {
			src = token.Files{Dir: opts.TokensDir}
		}
		store := token.NewStore(token.Options{Source: src, Now: clock, Log: authLog, Recorder: s.recorder})
		s.tokens = token.NewAuthenticator(token.AuthenticatorOptions{
			Store: store, Throttle: s.throttle, Origin: RequestOrigin, Recorder: s.recorder, Log: authLog, Now: clock,
		})
		s.runnables = append(s.runnables, s.tokens)
	}
	s.authn, s.rechecker = s.tokens, s.tokens
	if opts.Authenticator != nil {
		s.authn = opts.Authenticator
		if rc, ok := opts.Authenticator.(authz.Rechecker); ok {
			s.rechecker = rc
		}
	}
	if s.mux, err = s.buildMux(); err != nil {
		return nil, err
	}
	if opts.AuthConfig != nil {
		opts.AuthConfig.Subscribe(s.applyAuthConfig)
	}
	switch {
	case opts.AuthMode == AuthModeNone:
		opts.Log.Info("API authentication is off (auth mode none): every request is an admin's; run behind an authenticating proxy only")
		if opts.ProxyUserHeader != "" {
			opts.Log.Info("the person's name is taken from the proxy user header on requests from a trusted proxy", "header", opts.ProxyUserHeader)
		}
	case opts.Authenticator == nil:
		// While nobody can tell, the store has a line of its own.
		if roles, err := s.tokens.Store().Enabled(context.Background()); len(roles) == 0 && err == nil {
			opts.Log.Info("no API token is set; every API request is refused until one is", "tokensDir", opts.TokensDir)
		}
	}
	return s, nil
}

// applyAuthConfig takes what the server needs of a new auth.yaml: the
// host of publicURL and allowedHosts for the Host check, trustedProxies
// for source addresses, the origin of publicURL for the CSRF check,
// throttle.failuresPerAddress, HSTS for an https publicURL, audit.reads, and
// whether there are terminals.
func (s *Server) applyAuthConfig(c *config.Config) {
	if c == nil {
		c = config.Default()
	}
	f := c.File
	publicURL := f.PublicURL
	if publicURL != "" && s.opts.AuthMode == AuthModeNone {
		s.opts.Log.Error(nil, "auth mode none does not take publicURL: sign-in sessions stay off; remove publicURL from auth.yaml, or use auth mode token", "publicURL", publicURL)
		publicURL = ""
	}
	if c.BuiltIn {
		// The check has nothing to add there, so nothing asks for it: people
		// sign in at the names of this machine only, whatever leads to it.
		s.hosts.warnedOff.Store(true)
	}
	s.hosts.setConfigHosts(publicURL, f.AllowedHosts)
	proxies, err := ParseTrustedProxies(f.TrustedProxies)
	if err != nil {
		s.opts.Log.Error(err, "auth.yaml's trustedProxies are not used")
		proxies = nil
	}
	s.reqInfo.setConfigProxies(proxies)
	if err := s.csrf.setPublicURL(publicURL); err != nil {
		s.opts.Log.Error(err, "the origin of publicURL is not trusted by the CSRF check")
	}
	s.throttle.SetLimit(int(f.Throttle.FailuresPerAddress))
	site := &siteConfig{auditReads: f.Audit.Reads, publicURL: publicURL, config: c}
	if u, err := url.Parse(publicURL); err == nil && publicURL != "" && strings.EqualFold(u.Scheme, "https") {
		site.hstsHost = normalizeHost(u.Host)
	}
	old := s.site.Swap(site)
	if s.terminalsOn() {
		_, _ = s.machineAddrs() // whoever turned them on learns now what is missing
	}
	if s.started.Load() && publicURL != "" && (old == nil || old.publicURL == "") {
		go s.warnSystemAccounts(context.Background())
	}
}

// buildMux registers the routes: the API's, those of Options.AuthRoutes,
// the health checks and the UI. A route that conflicts with another is
// an error.
func (s *Server) buildMux() (*http.ServeMux, error) {
	mux := http.NewServeMux()
	for _, rt := range apiRoutes {
		if err := handle(mux, rt.method+" "+rt.path, s.serveRoute(rt)); err != nil {
			return nil, err
		}
	}
	for _, rt := range s.opts.AuthRoutes {
		if err := checkMountedRoute(rt); err != nil {
			return nil, err
		}
		if err := handle(mux, rt.Method+" "+rt.Path, s.serveMounted(rt)); err != nil {
			return nil, err
		}
	}
	for pattern, h := range map[string]http.Handler{
		"/api/":        http.HandlerFunc(s.handleNoRoute),
		"/auth/":       http.HandlerFunc(s.handleNoRoute),
		"GET /healthz": http.HandlerFunc(s.handleHealth),
		"GET /readyz":  http.HandlerFunc(s.handleReady),
		"/":            s.uiHandler(),
	} {
		if err := handle(mux, pattern, h); err != nil {
			return nil, err
		}
	}
	return mux, nil
}

// handle registers a pattern, turning ServeMux's panic on a conflict
// into an error.
func handle(mux *http.ServeMux, pattern string, h http.Handler) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("api server: route %q: %v", pattern, v)
		}
	}()
	mux.Handle(pattern, h)
	return nil
}

// checkMountedRoute checks a route of Options.AuthRoutes.
func checkMountedRoute(rt Route) error {
	switch rt.Method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return fmt.Errorf("api server: route %s %s: the method is not GET, POST, PUT, PATCH or DELETE", rt.Method, rt.Path)
	}
	if !strings.HasPrefix(rt.Path, "/api/v1/") && !strings.HasPrefix(rt.Path, "/auth/") {
		return fmt.Errorf("api server: route %s %s: the path is not under /api/v1/ or /auth/", rt.Method, rt.Path)
	}
	if rt.Permission != authz.Public && rt.Permission != authz.Authenticated && !rt.Permission.Valid() {
		return fmt.Errorf("api server: route %s %s: %q is no permission", rt.Method, rt.Path, rt.Permission)
	}
	if rt.Handler == nil {
		return fmt.Errorf("api server: route %s %s has no handler", rt.Method, rt.Path)
	}
	return nil
}

// serveRoute is the handler of an API route: it authenticates the
// request (unless the route is public), checks the route's permission,
// runs the handler, answers its error, and records the request in the
// audit log.
func (s *Server) serveRoute(rt route) http.Handler {
	if rt.own != nil {
		return rt.own(s)
	}
	h := rt.handler(s)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rt.permission == authz.Public {
			if err := h(w, r); err != nil {
				s.answer(w, r, err)
			}
			return
		}
		start := s.now()
		p, r, err := s.authenticate(r)
		if err != nil {
			s.answer(w, r, err)
			return
		}
		rec := &statusRecorder{ResponseWriter: w}
		if err = s.checkRoute(r, p, rt.permission); err == nil {
			err = h(rec, r)
		}
		if err != nil {
			s.answer(rec, r, err)
		}
		if !rec.skipAudit {
			s.recordRequest(r, p, start, rec.status, rec.reason, rec.details, err)
		}
	})
}

// serveMounted is the handler of a route of Options.AuthRoutes: the
// route's handler, after authentication and the permission check unless
// the route is public.
func (s *Server) serveMounted(rt Route) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rt.Permission == authz.Public {
			rt.Handler.ServeHTTP(w, r)
			return
		}
		p, r, err := s.authenticate(r)
		if err == nil {
			err = s.checkRoute(r, p, rt.Permission)
		}
		if err != nil {
			s.answer(w, r, err)
			return
		}
		rt.Handler.ServeHTTP(w, r)
	})
}

// Handler is the server's HTTP handler: the API, the health checks and
// the UI, behind the request pipeline: the security headers, the Host
// check, the request's ID and source address, the request log, the
// recovery from panics, and the CSRF checks, on every path.
func (s *Server) Handler() http.Handler {
	return s.securityHeaders(s.hosts.wrap(s.reqInfo.wrap(s.logRequests(s.recoverPanics(s.csrf.wrap(s.mux))))))
}

// NeedLeaderElection implements manager.LeaderElectionRunnable: the API
// runs in every replica.
func (s *Server) NeedLeaderElection() bool { return false }

// httpServer is the http.Server Start serves with; requests end when ctx
// does, so event streams close at shutdown.
func (s *Server) httpServer(ctx context.Context) *http.Server {
	return &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       s.readTimeout,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
}

// Start implements manager.Runnable: it serves on BindAddress until ctx
// is done, then shuts down gracefully. It also runs the token
// authenticator and the throttle when New made them.
func (s *Server) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.opts.BindAddress)
	if err != nil {
		return fmt.Errorf("api server: listening on %s: %w", s.opts.BindAddress, err)
	}
	s.addrMu.Lock()
	s.addr = ln.Addr()
	s.addrMu.Unlock()
	var wg sync.WaitGroup
	defer wg.Wait()
	s.started.Store(true)
	wg.Go(func() { s.warnSystemAccounts(ctx) })
	for _, run := range s.runnables {
		wg.Go(func() {
			if err := run.Start(ctx); err != nil {
				s.opts.Log.Error(err, "a part of the API server stopped")
			}
		})
	}
	srv := s.httpServer(ctx)
	s.opts.Log.Info("serving the inventory API and UI", "address", ln.Addr().String(), "authMode", s.opts.AuthMode)
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	select {
	case err := <-errCh:
		return fmt.Errorf("api server on %s: %w", ln.Addr(), err)
	case <-ctx.Done():
	}
	s.stopping.Store(true)
	// Go does not wait for connections that were taken over.
	defer s.waitForTerminals()
	sctx, cancel := context.WithTimeout(context.Background(), defaultShutdownGracePeriod)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		_ = srv.Close()
		return fmt.Errorf("api server on %s: shutting down: %w", ln.Addr(), err)
	}
	if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("api server on %s: %w", ln.Addr(), err)
	}
	s.opts.Log.Info("inventory API stopped")
	return nil
}

// Addr is the address Start listens on; nil before it does.
func (s *Server) Addr() net.Addr {
	s.addrMu.Lock()
	defer s.addrMu.Unlock()
	return s.addr
}

// Listening says whether Start listens: from its beginning until it is told
// to end.
func (s *Server) Listening() bool { return s.Addr() != nil && !s.stopping.Load() }

// handleNoRoute answers /api/ and /auth/ paths that match no route (the
// sign-in routes are not mounted without sessions): 405 when the path is
// right but not the method, else 404.
func (s *Server) handleNoRoute(w http.ResponseWriter, r *http.Request) {
	var allowed []string
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		probe := r.Clone(r.Context())
		probe.Method = m
		_, pattern := s.mux.Handler(probe)
		if pattern == http.MethodGet+" "+terminalPath && !s.terminalsOn() {
			continue
		}
		if pattern != "" && pattern != "/api/" && pattern != "/auth/" {
			allowed = append(allowed, m)
		}
	}
	if len(allowed) > 0 {
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		writeError(w, newError(http.StatusMethodNotAllowed, CodeMethodNotAllowed, "%s is not allowed on %s (allowed: %s)", r.Method, r.URL.Path, strings.Join(allowed, ", ")))
		return
	}
	if isAuthPath(r.URL.Path) {
		writeError(w, errNotFound("no sign-in route %s %s", r.Method, r.URL.Path))
		return
	}
	writeError(w, errNotFound("no API endpoint %s %s", r.Method, r.URL.Path))
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok"))
}

// handleReady answers a load balancer or a monitor whether this meshi can
// serve people: ok, or 503 and not ready. Anybody may ask, so it says no
// more than that.
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	if s.opts.Ready == nil || s.opts.Ready() == nil {
		s.handleHealth(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte("not ready"))
}

// isHealthPath says whether a path is one of the health checks', or below
// one, where the probe port has the single checks (/readyz/database).
func isHealthPath(p string) bool {
	return p == "/healthz" || p == "/readyz" || strings.HasPrefix(p, "/healthz/") || strings.HasPrefix(p, "/readyz/")
}

// contentSecurityPolicy is the policy of every answer.
const contentSecurityPolicy = "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"

// hstsValue is the Strict-Transport-Security of answers for the host of
// an https publicURL: one year.
const hstsValue = "max-age=31536000"

// securityHeaders sets the security headers of every answer;
// Cache-Control: no-store on everything but the UI's files (which set
// their own); and, when publicURL is https, Strict-Transport-Security
// on the answers for its host (not for the Service's names, which are
// plain HTTP inside the cluster).
func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		if isAPIPath(r.URL.Path) || isAuthPath(r.URL.Path) || isHealthPath(r.URL.Path) {
			h.Set("Cache-Control", "no-store")
		}
		if host := s.site.Load().hstsHost; host != "" && normalizeHost(r.Host) == host {
			h.Set("Strict-Transport-Security", hstsValue)
		}
		next.ServeHTTP(w, r)
	})
}

// isAPIPath says whether a path is the API's.
func isAPIPath(p string) bool { return p == "/api" || strings.HasPrefix(p, "/api/") }

// isAuthPath says whether a path is one of the sign-in routes the
// browser navigates to (/auth/login/..., /auth/callback/...).
func isAuthPath(p string) bool { return p == "/auth" || strings.HasPrefix(p, "/auth/") }

// statusRecorder remembers an answer's status for the log, and the
// reason a person gave and the details of what was asked for the audit
// event (setAuditReason, setAuditDetails), or that there is to be none
// (setAuditSkipped).
type statusRecorder struct {
	http.ResponseWriter
	status    int
	reason    string
	details   map[string]string
	skipAudit bool
}

// recorderOf is the statusRecorder under w; nil when there is none.
func recorderOf(w http.ResponseWriter) *statusRecorder {
	for {
		switch rw := w.(type) {
		case *statusRecorder:
			return rw
		case interface{ Unwrap() http.ResponseWriter }:
			w = rw.Unwrap()
		default:
			return nil
		}
	}
}

// setAuditReason gives the request's api.write event the reason a person
// gave (an archive's): the event's reason when the request goes through,
// where a failed one has its error's code.
func setAuditReason(w http.ResponseWriter, reason string) {
	if rec := recorderOf(w); rec != nil {
		rec.reason = reason
	}
}

// setAuditDetails adds to the details of the request's api.write event
// what was asked (a host action's action, force and params), whatever
// its outcome; never a secret. The event's own details (method, path,
// status) win over keys of the same name.
func setAuditDetails(w http.ResponseWriter, details map[string]string) {
	rec := recorderOf(w)
	if rec == nil {
		return
	}
	if rec.details == nil {
		rec.details = map[string]string{}
	}
	for k, v := range details {
		rec.details[k] = v
	}
}

// setAuditSkipped leaves the request out of the audit log's api.write and
// api.read events: a check that writes nothing. A refused permission is
// recorded (access.denied) all the same.
func setAuditSkipped(w http.ResponseWriter) {
	if rec := recorderOf(w); rec != nil {
		rec.skipAudit = true
	}
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the connection (flushing
// event streams).
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// logRequests logs every request at V(1), and those that failed on the
// server's side at V(0): the method and path (never the query), the
// status, the request's ID, its source address and its principal. A
// /readyz that says no is no failure: anybody may ask it, again and again,
// and who answers it (Options.Ready) logs the cause.
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		log := s.opts.Log.V(1)
		if status >= http.StatusInternalServerError && r.URL.Path != "/readyz" {
			log = s.opts.Log
		}
		kv := []any{"method", r.Method, "path", r.URL.Path, "status", status, "duration", time.Since(start).String()}
		if info := RequestInfoFrom(r.Context()); info != nil {
			kv = append(kv, "requestID", info.ID, "address", info.Address)
			if info.Peer != info.Address {
				kv = append(kv, "peer", info.Peer)
			}
			if name := info.PrincipalName(); name != "" {
				kv = append(kv, "principal", name)
			}
		} else {
			kv = append(kv, "address", token.PeerAddress(r.RemoteAddr))
		}
		log.Info("request", kv...)
	})
}

// recoverPanics answers a handler's panic with a 500 and logs it.
func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.opts.Log.Error(fmt.Errorf("panic: %v", v), "API handler panicked", "method", r.Method, "path", r.URL.Path, "requestID", requestID(r), "stack", string(debug.Stack()))
				writeError(w, newError(http.StatusInternalServerError, CodeInternal, "the server failed on %s %s", r.Method, r.URL.Path))
			}
		}()
		next.ServeHTTP(w, r)
	})
}
