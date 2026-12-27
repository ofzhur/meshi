// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package httpauth serves sign-in over HTTP: the sign-in endpoints of
// identity providers, local users and shared tokens, sign-out, the
// session endpoints of a signed-in person, and the authenticator that
// finds a request's principal from a bearer token or the session cookie.
// The API server mounts its routes (Service.Routes) and uses its
// Authenticator; the package does not import the API server.
package httpauth

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/idp"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/ratelimit"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/auth/token"
)

// Results of a sign-in, the label result of meshi_auth_sign_ins_total.
const (
	ResultSuccess = "success"
	ResultFailure = "failure"
)

// MethodSession is the label method of meshi_auth_failures_total for a
// session cookie that fails the check.
const MethodSession = "session"

var (
	signIns = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "meshi_auth_sign_ins_total",
		Help: "Sign-ins by method (oidc, github, local, token), identity provider and result (success, failure).",
	}, []string{"method", "provider", "result"})
	failures = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "meshi_auth_failures_total",
		Help: "Failed authentications by method (oidc, github, local, token, session) and reason (an error code).",
	}, []string{"method", "reason"})
)

func init() {
	metrics.Registry.MustRegister(signIns, failures)
}

// countSignIn counts a sign-in that ended: a success, or a failure with
// its code.
func countSignIn(method authz.Method, provider, code string) {
	if code == "" {
		signIns.WithLabelValues(string(method), provider, ResultSuccess).Inc()
		return
	}
	signIns.WithLabelValues(string(method), provider, ResultFailure).Inc()
	failures.WithLabelValues(string(method), code).Inc()
}

// Providers are the identity providers that are ready, as *idp.Registry
// keeps them.
type Providers interface {
	// Provider returns the provider of id when it is ready:
	// idp.ErrUnknownProvider for an ID auth.yaml does not name, an
	// *idp.Error with code provider_unavailable for one that is not
	// ready.
	Provider(id string) (idp.Provider, error)
	// Status returns the state of every provider, in auth.yaml's order.
	Status() []idp.ProviderStatus
}

var _ Providers = (*idp.Registry)(nil)

// Bindings are the role bindings, as *authz.BindingAuthorizer keeps
// them: the grants of a principal, by the bindings that it has or by those that
// a reader lists now, and the snapshot that says whom they name.
type Bindings interface {
	authz.Authorizer
	GrantsFrom(ctx context.Context, r client.Reader, p *authz.Principal) (authz.Grants, error)
	Snapshot() *authz.Snapshot
}

var _ Bindings = (*authz.BindingAuthorizer)(nil)

// Options configure a Service.
type Options struct {
	// Namespace is meshi's own namespace (--system-namespace), where the
	// MeshiUsers and MeshiSessions are. Required.
	Namespace string
	// Client reads MeshiUsers and MeshiSessions from the manager's cache,
	// which has the indexes of AddIndexes and session.AddIndexes, and
	// writes them. Required.
	Client client.Client
	// APIReader reads a MeshiUser or MeshiSession the cache does not hold
	// yet: a provider user another replica made a moment ago. Nil reads
	// through Client.
	APIReader client.Reader
	// Sessions creates, checks and ends sessions. Required.
	Sessions *session.Store
	// Tokens authenticates bearer tokens, and its store the tokens typed
	// into the sign-in page. Required.
	Tokens *token.Authenticator
	// Throttle is the shared throttle of failed authentications per
	// source address (the one of Tokens and Local); nil throttles
	// nothing.
	Throttle *token.Throttle
	// Bindings are the role bindings: the grants of a principal, and
	// whether any binding allows a provider user. Nil: shared tokens
	// hold their role, and nobody else anything; no provider user signs
	// in.
	Bindings Bindings
	// Providers are the identity providers; nil: none.
	Providers Providers
	// Local signs local users in; nil: local users are off.
	Local *local.Service
	// Terminals says whether meshi gives terminals on hosts; nil: it does
	// not. While it does, whoever cannot prove their second factor lets
	// nobody in and gives no right (accessProof).
	Terminals func() bool
	// NameKey keys the hash of a provider's subject in the audit log
	// (the keyring); nil records "hmac:unavailable".
	NameKey audit.NameKey
	// Recorder receives the audit events of sign-ins; nil records
	// nothing.
	Recorder audit.Recorder
	// Origin says where a request came from; nil is token.PeerOrigin.
	// meshi's API server passes apiserver.RequestOrigin.
	Origin func(*http.Request) token.Origin
	// Log receives lines about sign-ins: names, codes and addresses,
	// never a secret, a code, a state or a token.
	Log logr.Logger
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Service serves sign-in: the routes of Routes and the Authenticator.
// SetConfig gives it auth.yaml. It is safe for concurrent use; one per
// replica.
type Service struct {
	ns        string
	client    client.Client
	reader    client.Reader
	sessions  *session.Store
	tokens    *token.Authenticator
	throttle  *token.Throttle
	bindings  Bindings
	providers Providers
	local     *local.Service
	terminals func() bool
	hasher    *audit.NameHasher
	rec       audit.Recorder
	origin    func(*http.Request) token.Origin
	log       logr.Logger
	now       func() time.Time

	cfg atomic.Pointer[config.Config]

	// sessionFailures records auth.session.failure per source address,
	// the first 10 a minute one by one; startRefusals records
	// auth.throttled for the throttle of provider sign-in starts.
	sessionFailures *audit.Aggregator
	starts          *startThrottle
	// wrongPages lets each wrong page value count once a minute.
	wrongPages *ratelimit.Window
	// unopened limits the ERROR line of a login cookie that cannot be
	// opened: a forged one with a key ID newer than the ring causes it on
	// every request.
	unopened ratelimit.LogLimiter

	authn *Authenticator
}

// New makes a service. It serves with config.Default (no publicURL, so
// no sessions) until SetConfig.
func New(opts Options) (*Service, error) {
	switch {
	case opts.Namespace == "":
		return nil, errors.New("httpauth: Options.Namespace is required")
	case opts.Client == nil:
		return nil, errors.New("httpauth: Options.Client is required")
	case opts.Sessions == nil:
		return nil, errors.New("httpauth: Options.Sessions is required")
	case opts.Tokens == nil:
		return nil, errors.New("httpauth: Options.Tokens is required")
	}
	if opts.APIReader == nil {
		opts.APIReader = opts.Client
	}
	if opts.Origin == nil {
		opts.Origin = token.PeerOrigin
	}
	if opts.Recorder == nil {
		opts.Recorder = audit.NopRecorder{}
	}
	if opts.Log.GetSink() == nil {
		opts.Log = logr.Discard()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Terminals == nil {
		opts.Terminals = func() bool { return false }
	}
	nameKey := opts.NameKey
	if nameKey == nil {
		nameKey = audit.NameKeyFunc(func() ([]byte, bool) { return nil, false })
	}
	s := &Service{
		ns:        opts.Namespace,
		client:    opts.Client,
		reader:    opts.APIReader,
		sessions:  opts.Sessions,
		tokens:    opts.Tokens,
		throttle:  opts.Throttle,
		bindings:  opts.Bindings,
		providers: opts.Providers,
		local:     opts.Local,
		terminals: opts.Terminals,
		hasher:    audit.NewNameHasher(nameKey),
		rec:       opts.Recorder,
		origin:    opts.Origin,
		log:       opts.Log,
		now:       opts.Now,
	}
	s.cfg.Store(config.Default())
	log, rec := opts.Log, opts.Recorder
	s.sessionFailures = audit.NewAggregator(audit.RecorderFunc(func(ctx context.Context, e audit.Event) {
		if n := e.Details["count"]; n != "" {
			log.Info("more session cookies refused", "address", aggregateAddress(e), "count", n, "window", e.Details["window"])
		} else {
			log.Info("session cookie refused", "address", e.Source.Address, "requestID", e.RequestID, "reason", e.Reason)
		}
		rec.Record(ctx, e)
	}), audit.AggregatorOptions{Limit: token.FailuresPerMinute, Window: time.Minute, Now: opts.Now})
	s.starts = newStartThrottle(opts.Recorder, opts.Log, opts.Now)
	s.wrongPages = ratelimit.NewWindow(1, time.Minute, 0, opts.Now)
	s.authn = &Authenticator{s: s}
	return s, nil
}

// SetConfig takes auth.yaml, at start and after every change: publicURL
// (sessions, the cookies' names and attributes), tokens.uiSignIn, the
// providers' settings, users.inactiveAfter, the sessions' limits and whether
// a local user's session needs a second factor.
// Subscribe it to the configuration watcher.
func (s *Service) SetConfig(c *config.Config) {
	if c == nil {
		c = config.Default()
	}
	s.cfg.Store(c)
	sc := c.File.Sessions
	s.sessions.SetLimits(session.Limits{
		IdleTimeout:     sc.IdleTimeout.Duration,
		AbsoluteTimeout: sc.AbsoluteTimeout.Duration,
		MaxPerUser:      int(sc.MaxPerUser),
		MFARequired:     c.MFARequired(),
	})
}

// config is auth.yaml now.
func (s *Service) config() *config.Config { return s.cfg.Load() }

// Authenticator returns the authenticator of bearer tokens and session
// cookies, for the API server's Options.Authenticator.
func (s *Service) Authenticator() *Authenticator { return s.authn }

// Start records the counts of refused session cookies and provider
// sign-in starts past the first of each address and window, until ctx
// ends. It is a manager runnable on every replica.
func (s *Service) Start(ctx context.Context) error {
	done := make(chan error, 1)
	go func() { done <- s.starts.refusals.Start(ctx) }()
	err := s.sessionFailures.Start(ctx)
	if err2 := <-done; err == nil {
		err = err2
	}
	return err
}

// NeedLeaderElection is false: every replica serves sign-ins.
func (s *Service) NeedLeaderElection() bool { return false }

// grantsOf is what p holds now, as the API server computes it in auth
// mode token.
func (s *Service) grantsOf(p *authz.Principal) authz.Grants {
	switch {
	case s.bindings != nil:
		return s.bindings.Grants(p)
	case p.Kind == authz.KindToken && (p.TokenRole == authz.RoleAdmin || p.TokenRole == authz.RoleViewer):
		return authz.FixedGrants(p.TokenRole)
	}
	return authz.Grants{}
}

// snapshot is the role bindings now; nil without Bindings.
func (s *Service) snapshot() *authz.Snapshot {
	if s.bindings == nil {
		return nil
	}
	return s.bindings.Snapshot()
}

// aggregateAddress is the address of an aggregated event: the addresses
// it counts when they are several.
func aggregateAddress(e audit.Event) string {
	if a := e.Details["sources"]; a != "" {
		return a
	}
	return e.Source.Address
}
