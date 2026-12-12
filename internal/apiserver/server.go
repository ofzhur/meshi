// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package apiserver is meshi's inventory API (docs/api.md): a JSON view
// of the MeshiAccounts and MeshiHosts, the live events of their changes,
// bearer-token authentication and the web UI's files.
//
// Nothing here talks to an ISP: changes are changes to the custom
// resources (an operation is a request annotation the host controller
// runs), so the server runs in every replica, not only the leader.
package apiserver

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

// The API's needs of the Kubernetes API.
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshiaccounts;meshihosts,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;create;update;patch;delete

// Defaults of Options.
const (
	DefaultBindAddress         = ":8080"
	DefaultNamespace           = "default"
	DefaultSyncInterval        = 15 * time.Minute
	defaultKeepalive           = 25 * time.Second
	defaultShutdownGracePeriod = 15 * time.Second
	// defaultMaxEventStreams bounds the event streams open at once (the UI
	// opens one per browser tab).
	defaultMaxEventStreams = 500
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
	// BindAddress is where Start listens (":8080").
	BindAddress string
	// AuthMode is "token" (the default) or "none".
	AuthMode string
	// TokensDir holds the files admin and viewer (token mode).
	TokensDir string
	// DefaultNamespace is the namespace of new accounts that name none.
	DefaultNamespace string
	// WatchNamespaces are the namespaces meshi watches (the manager's
	// cache holds); empty: all. Accounts are created there only, and
	// reads of other namespaces find nothing.
	WatchNamespaces []string
	// DefaultSyncInterval is an account's sync interval when it sets
	// none (15m).
	DefaultSyncInterval time.Duration
	// UI holds the web UI's build (index.html, assets/); nil serves a
	// page saying the UI was not built.
	UI fs.FS
	// Version is meshi's version, for GET /api/v1/info.
	Version string
	// Log receives the server's log lines.
	Log logr.Logger
}

// Server is the inventory API server: a manager.Runnable that runs in
// every replica.
type Server struct {
	opts   Options
	reader client.Reader
	tokens *tokenStore
	mux    *http.ServeMux

	// now is the clock; tests replace it.
	now func() time.Time
	// keepalive is how often an idle event stream gets a comment.
	keepalive time.Duration
	// maxStreams is how many event streams may be open at once; streams
	// counts them.
	maxStreams int
	streams    atomic.Int64
	// streamWriteTimeout is how long one write of an event stream may
	// take.
	streamWriteTimeout time.Duration

	addrMu sync.Mutex
	addr   net.Addr
}

var (
	_ manager.Runnable               = (*Server)(nil)
	_ manager.LeaderElectionRunnable = (*Server)(nil)
)

// route is one endpoint of the API.
type route struct {
	method  string
	path    string
	auth    bool
	handler func(*Server) apiHandler
}

// apiHandler is a handler that returns its error for the caller to
// answer.
type apiHandler func(w http.ResponseWriter, r *http.Request) error

// apiRoutes are the endpoints under /api/v1, as the ServeMux patterns
// take them.
var apiRoutes = []route{
	{http.MethodGet, "/api/v1/openapi.yaml", false, func(s *Server) apiHandler { return s.handleOpenAPI }},
	{http.MethodGet, "/api/v1/info", true, func(s *Server) apiHandler { return s.handleInfo }},
	{http.MethodGet, "/api/v1/provider-types", true, func(s *Server) apiHandler { return s.handleProviderTypes }},
	{http.MethodGet, "/api/v1/summary", true, func(s *Server) apiHandler { return s.handleSummary }},
	{http.MethodGet, "/api/v1/accounts", true, func(s *Server) apiHandler { return s.handleListAccounts }},
	{http.MethodPost, "/api/v1/accounts", true, func(s *Server) apiHandler { return s.handleCreateAccount }},
	{http.MethodGet, "/api/v1/accounts/{namespace}/{name}", true, func(s *Server) apiHandler { return s.handleGetAccount }},
	{http.MethodPatch, "/api/v1/accounts/{namespace}/{name}", true, func(s *Server) apiHandler { return s.handlePatchAccount }},
	{http.MethodDelete, "/api/v1/accounts/{namespace}/{name}", true, func(s *Server) apiHandler { return s.handleDeleteAccount }},
	{http.MethodPost, "/api/v1/accounts/{namespace}/{name}/sync", true, func(s *Server) apiHandler { return s.handleSyncAccount }},
	{http.MethodGet, "/api/v1/hosts", true, func(s *Server) apiHandler { return s.handleListHosts }},
	{http.MethodGet, "/api/v1/hosts/{namespace}/{name}", true, func(s *Server) apiHandler { return s.handleGetHost }},
	{http.MethodPatch, "/api/v1/hosts/{namespace}/{name}", true, func(s *Server) apiHandler { return s.handlePatchHost }},
	{http.MethodDelete, "/api/v1/hosts/{namespace}/{name}", true, func(s *Server) apiHandler { return s.handleDeleteHost }},
	{http.MethodPost, "/api/v1/hosts/{namespace}/{name}/actions", true, func(s *Server) apiHandler { return s.handleAction }},
	{http.MethodGet, "/api/v1/events", true, func(s *Server) apiHandler { return s.handleEvents }},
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
		if opts.TokensDir == "" {
			return nil, errors.New("api server: auth mode token needs Options.TokensDir")
		}
	case AuthModeNone:
	default:
		return nil, fmt.Errorf("api server: unknown auth mode %q (known: %s, %s)", opts.AuthMode, AuthModeToken, AuthModeNone)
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
	if opts.Version == "" {
		opts.Version = "dev"
	}
	if opts.Log.GetSink() == nil {
		opts.Log = logr.Discard()
	}
	if len(opts.WatchNamespaces) > 0 {
		opts.Client = watchedClient{Client: opts.Client, namespaces: opts.WatchNamespaces}
	}
	s := &Server{opts: opts, reader: opts.APIReader, now: time.Now, keepalive: defaultKeepalive, maxStreams: defaultMaxEventStreams, streamWriteTimeout: defaultStreamWriteTimeout}
	if s.reader == nil {
		s.reader = opts.Client
	}
	s.tokens = newTokenStore(opts.TokensDir, func() time.Time { return s.now() }, opts.Log.WithName("auth"))
	if opts.AuthMode == AuthModeToken {
		enabled := s.tokens.enabledRoles()
		if len(enabled) == 0 {
			opts.Log.Info("no API token is set; every API request is refused until one is", "tokensDir", opts.TokensDir)
		}
	} else {
		opts.Log.Info("API authentication is off (auth mode none): every request is an admin's; run behind an authenticating proxy only")
	}
	s.mux = s.buildMux()
	return s, nil
}

// buildMux registers the routes.
func (s *Server) buildMux() *http.ServeMux {
	mux := http.NewServeMux()
	for _, rt := range apiRoutes {
		var h http.Handler = s.serveAPI(rt.handler(s))
		if rt.auth {
			h = s.authenticate(h)
		}
		mux.Handle(rt.method+" "+rt.path, h)
	}
	mux.HandleFunc("/api/", s.handleNoRoute)
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /readyz", s.handleHealth)
	mux.Handle("/", s.uiHandler())
	return mux
}

// serveAPI turns an apiHandler into an http.Handler answering its error.
func (s *Server) serveAPI(h apiHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			ae := asAPIError(err)
			if ae.Status >= http.StatusInternalServerError {
				s.opts.Log.Error(err, "API request failed", "method", r.Method, "path", r.URL.Path)
			}
			writeError(w, ae)
		}
	})
}

// Handler is the server's HTTP handler: the API, the health checks and
// the UI, with the security headers.
func (s *Server) Handler() http.Handler {
	return s.securityHeaders(s.logRequests(s.recoverPanics(s.mux)))
}

// NeedLeaderElection implements manager.LeaderElectionRunnable: the API
// runs in every replica.
func (s *Server) NeedLeaderElection() bool { return false }

// Start implements manager.Runnable: it serves on BindAddress until ctx
// is done, then shuts down gracefully.
func (s *Server) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.opts.BindAddress)
	if err != nil {
		return fmt.Errorf("api server: listening on %s: %w", s.opts.BindAddress, err)
	}
	s.addrMu.Lock()
	s.addr = ln.Addr()
	s.addrMu.Unlock()
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		// Requests end when ctx does: event streams close at shutdown.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	s.opts.Log.Info("serving the inventory API and UI", "address", ln.Addr().String(), "authMode", s.opts.AuthMode)
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	select {
	case err := <-errCh:
		return fmt.Errorf("api server on %s: %w", ln.Addr(), err)
	case <-ctx.Done():
	}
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

// handleNoRoute answers /api/ paths that match no route: 405 when the
// path is right but not the method, else 404.
func (s *Server) handleNoRoute(w http.ResponseWriter, r *http.Request) {
	var allowed []string
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodDelete} {
		probe := r.Clone(r.Context())
		probe.Method = m
		if _, pattern := s.mux.Handler(probe); pattern != "" && pattern != "/api/" {
			allowed = append(allowed, m)
		}
	}
	if len(allowed) > 0 {
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		writeError(w, newError(http.StatusMethodNotAllowed, CodeMethodNotAllowed, "%s is not allowed on %s (allowed: %s)", r.Method, r.URL.Path, strings.Join(allowed, ", ")))
		return
	}
	writeError(w, errNotFound("no API endpoint %s %s", r.Method, r.URL.Path))
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok"))
}

// contentSecurityPolicy is the policy of every answer.
const contentSecurityPolicy = "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"

// securityHeaders sets the security headers of every answer and
// Cache-Control: no-store on everything but the UI's files (which set
// their own).
func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		if isAPIPath(r.URL.Path) || r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// isAPIPath says whether a path is the API's.
func isAPIPath(p string) bool { return p == "/api" || strings.HasPrefix(p, "/api/") }

// statusRecorder remembers an answer's status for the log.
type statusRecorder struct {
	http.ResponseWriter
	status int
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
// server's side at V(0).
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
		if status >= http.StatusInternalServerError {
			log = s.opts.Log
		}
		log.Info("request", "method", r.Method, "path", r.URL.Path, "status", status, "duration", time.Since(start).String(), "remote", r.RemoteAddr)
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
				s.opts.Log.Error(fmt.Errorf("panic: %v", v), "API handler panicked", "method", r.Method, "path", r.URL.Path, "stack", string(debug.Stack()))
				writeError(w, newError(http.StatusInternalServerError, CodeInternal, "the server failed on %s %s", r.Method, r.URL.Path))
			}
		}()
		next.ServeHTTP(w, r)
	})
}
