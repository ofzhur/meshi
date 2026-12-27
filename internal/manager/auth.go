// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	toolscache "k8s.io/client-go/tools/cache"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/controllers"
	"github.com/ofzhur/meshi/internal/auth/httpauth"
	"github.com/ofzhur/meshi/internal/auth/idp"
	"github.com/ofzhur/meshi/internal/auth/idp/github"
	"github.com/ofzhur/meshi/internal/auth/idp/oidc"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/kubernetes"
)

const (
	// authRetryInterval is how often meshi tries again to turn sign-in
	// sessions on after a failure (the auth CRDs are missing, or meshi
	// may not watch them).
	authRetryInterval = time.Minute
	// authStartTimeout bounds one try: the informers of the users, role
	// bindings and sessions must have synced within it.
	authStartTimeout = time.Minute
)

// authStack is meshi's sign-in in auth mode token with --auth-config, or
// with the settings that meshi has built in for a database of its own, which
// take the place of auth.yaml (signin.go): auth.yaml and its watcher, the
// shared tokens and the throttle, the secret store, the keyring, the
// sessions, the role bindings, the identity providers, the local users, the
// sign-in and administration endpoints, and the auth controllers.
//
// Everything is made in New, and nothing of it runs or writes before
// auth.yaml sets publicURL: no informer of the auth kinds, no keyring
// Secret, no MeshiUser. When publicURL is set, at start or later, Start
// watches the users, role bindings and sessions in --system-namespace,
// reads (or makes) the keyring, adds the runnables to the manager and
// only then hands publicURL on (configGate), so that the API serves
// sessions once they work. Without the auth CRDs it logs an ERROR, keeps
// to shared tokens and tries again every minute. Once on, the parts run
// until meshi stops; a publicURL removed later turns sessions off at
// once (the endpoints and cookies follow auth.yaml).
type authStack struct {
	mgr   ctrl.Manager
	ns    string
	log   logr.Logger
	retry time.Duration

	watcher    *config.Watcher
	gate       *configGate
	tokenStore *token.Store
	tokens     *token.Authenticator
	throttle   *token.Throttle
	ring       *keyring.Keyring
	sessions   *session.Store
	authorizer *authz.BindingAuthorizer
	registry   *idp.Registry
	local      *local.Service
	svc        *httpauth.Service
	summary    *controllers.AccessSummary
	external   *controllers.ExternalChange
	noTokens   bool
	// builtIn says that there is no auth.yaml, and shared that other meshis may
	// have the database open, each with an auth.yaml of its own.
	builtIn, shared bool

	// terminals says that auth.yaml, as the gate gives it, turns terminals on.
	terminals atomic.Bool
	// settled is set once the start-up auth.yaml was read and, when it
	// sets publicURL, sessions were tried once: the readiness check.
	settled atomic.Bool
	// broken is set when the runnables could not all be added: another
	// try would add them twice, so sessions stay off.
	broken bool
	// bindingsInformer and bindingsReg are the authorizer's handler on the
	// MeshiRoleBinding informer, kept to take it away after a failed try.
	bindingsInformer cache.Informer
	bindingsReg      toolscache.ResourceEventHandlerRegistration
}

var (
	_ manager.Runnable               = (*authStack)(nil)
	_ manager.LeaderElectionRunnable = (*authStack)(nil)
)

// authKinds are the kinds of auth.meshi.zhurko.de meshi watches.
func authKinds() []client.Object {
	return []client.Object{&authv1alpha1.MeshiUser{}, &authv1alpha1.MeshiRoleBinding{}, &authv1alpha1.MeshiSession{}}
}

// newAuthStack makes the sign-in parts and adds the watcher, the shared
// tokens, the throttle and the stack itself to mgr. rec is the audit
// log.
func newAuthStack(mgr ctrl.Manager, opts Options, rec audit.Recorder, log logr.Logger) (*authStack, error) {
	ns := opts.SystemNamespace
	a := &authStack{mgr: mgr, ns: ns, log: log, retry: opts.authRetry, noTokens: opts.noTokens(), builtIn: opts.builtIn != nil, shared: opts.shared()}
	if a.retry <= 0 {
		a.retry = authRetryInterval
	}
	from := config.WatcherOptions{Interval: opts.authConfigInterval, Log: log.WithName("config"), Recorder: rec}
	if a.builtIn {
		a.watcher = config.NewBuiltInWatcher(opts.builtIn, from)
	} else {
		a.watcher = config.NewWatcher(opts.AuthConfig, from)
	}
	a.gate = newConfigGate(a.watcher, opts.DevelopmentIdleTimeout)

	// Secrets are read with GETs past the cache: meshi may not list or
	// watch them.
	ks, err := kubernetes.New(kubernetes.Options{
		Reader: mgr.GetAPIReader(), Writer: mgr.GetClient(), SystemNamespace: ns, Log: log.WithName("secrets"),
	})
	if err != nil {
		return nil, err
	}
	store := secrets.NewRouter(map[secrets.Backend]secrets.Store{secrets.Kubernetes: ks})

	tokenLog := log.WithName("tokens")
	a.tokenStore = token.NewStore(token.Options{Source: opts.tokenSource(mgr.GetAPIReader()), Log: tokenLog, Recorder: rec})
	a.throttle = token.NewThrottle(token.ThrottleOptions{Recorder: rec, Log: tokenLog})
	a.tokens = token.NewAuthenticator(token.AuthenticatorOptions{
		Store: a.tokenStore, Throttle: a.throttle, Origin: apiserver.RequestOrigin, Recorder: rec, Log: tokenLog,
	})

	a.ring = keyring.New(keyring.Options{Store: store, Log: log.WithName("keyring"), Recorder: rec})
	sessions := session.Options{
		Namespace: ns, Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Keys: a.ring, Tokens: a.tokenStore,
		Recorder: rec, Log: log.WithName("sessions"),
	}
	if opts.database != nil {
		sessions.Absences = opts.database.store.Absences
	}
	a.sessions = session.NewStore(sessions)
	a.authorizer = authz.NewBindingAuthorizer(ns, nil)
	a.registry = idp.NewRegistry(idp.RegistryOptions{
		Secrets: store, OIDC: oidc.Build, GitHub: github.Build, ReadTeams: a.readTeams, Log: log.WithName("providers"),
	})
	a.local, err = local.New(local.Options{
		Namespace: ns, Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Secrets: store,
		Sealer:   local.StepCookie(a.sessions.Sealer(), func() string { return a.svc.StepCookieName() }),
		Throttle: a.throttle, Bindings: a.authorizer, NameKey: a.ring, Recorder: rec, Log: log.WithName("local"),
		Hash: opts.passwordHash, Alone: opts.alone(),
	})
	if err != nil {
		return nil, err
	}
	a.svc, err = httpauth.New(httpauth.Options{
		Namespace: ns, Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Sessions: a.sessions, Tokens: a.tokens,
		Throttle: a.throttle, Bindings: a.authorizer, Providers: a.registry, Local: a.local, NameKey: a.ring,
		Recorder: rec, Origin: apiserver.RequestOrigin, Log: log.WithName("signin"), Terminals: a.terminals.Load,
	})
	if err != nil {
		return nil, err
	}
	a.summary, err = controllers.NewAccessSummary(controllers.AccessSummaryOptions{
		Namespace: ns, Client: mgr.GetClient(), Bindings: a.authorizer, Log: log.WithName("access-summary"),
	})
	if err != nil {
		return nil, err
	}
	a.external, err = controllers.NewExternalChange(controllers.ExternalChangeOptions{
		Namespace: ns, Informers: mgr.GetCache(), Recorder: rec, Log: log.WithName("external-change"),
	})
	if err != nil {
		return nil, err
	}
	a.gate.Subscribe(a.setConfig)
	for _, r := range []manager.Runnable{a.watcher, a.tokens, a.throttle, a} {
		if err := mgr.Add(r); err != nil {
			return nil, fmt.Errorf("adding the sign-in to the manager: %w", err)
		}
	}
	return a, nil
}

// setConfig hands auth.yaml, as the gate gives it, to the sign-in parts.
func (a *authStack) setConfig(c *config.Config) {
	a.authorizer.SetConfiguration(c.Bindings(), c.ProviderRules())
	a.ring.SetLimits(c.File.Sessions.KeyRotationInterval.Duration, c.File.Sessions.AbsoluteTimeout.Duration)
	if err := a.local.SetConfig(c); err != nil {
		a.log.Error(err, "the settings of local users could not be applied; the last ones stay")
	}
	a.registry.SetProviders(c.Providers)
	if on := c.TerminalsEnabled(); a.terminals.Swap(on) != on && a.shared {
		a.log.Info("terminal.enabled is a setting of this meshi alone: every other one on the database needs the same in its own auth.yaml. "+
			"Where terminals are off none opens, and whoever has no second factor that meshi can ask for still changes who may sign in", "enabled", on)
	}
	// SetConfig also gives the sessions their limits.
	a.svc.SetConfig(c)
}

// apiOptions sets the API server's options of sign-in.
func (a *authStack) apiOptions(o *apiserver.Options) {
	o.Tokens = a.tokens
	o.Throttle = a.throttle
	o.Authenticator = a.svc.Authenticator()
	o.Authorizer = a.authorizer
	o.Sessions = a.svc
	o.AuthConfig = a.gate
	o.SystemNamespace = a.ns
	for _, r := range slices.Concat(a.svc.Routes(), a.svc.AdminRoutes()) {
		rt := apiserver.Route(r)
		if !servedWhileOff(rt) {
			rt.Handler = a.whileOn(rt.Handler)
		}
		o.AuthRoutes = append(o.AuthRoutes, rt)
	}
}

// servedWhileOff says whether rt answers while sign-in sessions are off:
// the sign-in methods (the UI asks them first) and the caller's own
// principal, which read no user, role binding or session of a shared
// token.
func servedWhileOff(rt apiserver.Route) bool {
	return rt.Method == http.MethodGet && (rt.Path == "/api/v1/auth/methods" || rt.Path == "/api/v1/session")
}

// whileOn serves h once sign-in sessions are on, and answers 404 before:
// the users, role bindings and sessions are neither watched nor written
// while they are off.
func (a *authStack) whileOn(h http.Handler) http.Handler {
	message := "sign-in sessions are off: set publicURL in auth.yaml (and install the auth CRDs); meshi's log says why they are off"
	if a.builtIn {
		message = "nobody can sign in yet: meshi is starting, or its log says what is wrong"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.gate.isOpen() {
			h.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]map[string]string{"error": {
			"code":    "not_found",
			"message": message,
		}})
	})
}

// readTeams says whether a binding names a team of the GitHub provider
// id ("org/team-slug"), so that its sign-ins read the person's teams.
func (a *authStack) readTeams(id string) bool {
	for _, b := range a.authorizer.Snapshot().Bindings() {
		for _, s := range b.Subjects {
			if s.Kind == authv1alpha1.SubjectGroup && (s.Provider == id || s.Provider == "") && strings.Contains(s.Name, "/") {
				return true
			}
		}
	}
	return false
}

// ready is the readiness check "auth": it passes once the start-up
// auth.yaml was read and, when it sets publicURL, sign-in sessions were
// tried once, so that a new replica in a rolling update does not answer
// session cookies before it can check them. A failed try passes too:
// shared tokens work.
func (a *authStack) ready(*http.Request) error {
	if !a.settled.Load() {
		return errors.New("sign-in sessions are starting")
	}
	return nil
}

// started is a check that passes once people can sign in as auth.yaml says,
// or it is clear that they cannot. That is ready, and that the first
// administrator has been looked for: the one-time password takes a moment
// to make.
func (a *authStack) started(req *http.Request) error {
	if err := a.ready(req); err != nil {
		return err
	}
	if a.gate.isOpen() && !a.local.BootstrapChecked() {
		return errors.New("the first administrator is not there yet")
	}
	return nil
}

// NeedLeaderElection is false: every replica serves sign-ins.
func (a *authStack) NeedLeaderElection() bool { return false }

// Start reads auth.yaml, and turns sign-in sessions on when it sets
// publicURL: at once, after each change of the file, and every retry
// interval after a failed try, until they are on or ctx ends.
func (a *authStack) Start(ctx context.Context) error {
	c := a.watcher.Reload(ctx)
	switch {
	case a.noTokens && !c.SessionsEnabled():
		a.log.Info("WARNING: no shared tokens (--tokens-dir is empty) and auth.yaml sets no publicURL: every API request is refused until one of them is set")
	case a.noTokens && a.builtIn:
		a.log.Info("no shared tokens: --tokens-dir is empty; people sign in with accounts of their own")
	case a.noTokens:
		a.log.Info("no shared tokens: --tokens-dir is empty; people sign in with the methods of auth.yaml")
	}
	t := time.NewTicker(a.retry)
	defer t.Stop()
	for {
		select {
		case <-a.gate.wake:
		default:
		}
		if !a.broken && a.gate.wanted() {
			a.turnOn(ctx)
		}
		a.settled.Store(true)
		if a.gate.isOpen() {
			<-ctx.Done()
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-a.gate.wake:
		case <-t.C:
		}
	}
}

// errKindsMissing says that the auth CRDs are not installed.
var errKindsMissing = errors.New("the auth CRDs are not installed")

// turnOn tries once to turn sign-in sessions on, and logs why it could
// not.
func (a *authStack) turnOn(ctx context.Context) {
	err := a.checkKinds()
	if err == nil {
		wctx, cancel := context.WithTimeout(ctx, authStartTimeout)
		err = a.watch(wctx)
		cancel()
		if err != nil {
			a.unwatch(ctx)
		}
	}
	switch {
	case ctx.Err() != nil:
		return
	case errors.Is(err, errKindsMissing):
		a.log.Error(err, "sign-in sessions stay off: auth.yaml sets publicURL, but the CRDs of auth.meshi.zhurko.de are not installed; "+
			"shared tokens work. Install them (the chart's crds.install, or kubectl apply -f config/crd/bases); meshi tries again",
			"retryIn", a.retry.String())
		return
	case err != nil && a.builtIn:
		a.log.Error(err, "nobody can sign in with an account yet: meshi could not read the users, role bindings and sessions in its database; meshi tries again",
			"retryIn", a.retry.String())
		return
	case err != nil:
		a.log.Error(err, "sign-in sessions stay off: meshi could not watch the users, role bindings and sessions in its namespace "+
			"(its Role there must allow get, list and watch of them); shared tokens work; meshi tries again",
			"namespace", a.ns, "retryIn", a.retry.String())
		return
	}
	// The keyring is read (or made) before sessions go on, so that the
	// first sign-ins need not wait for it; Start reads it again.
	_ = a.ring.Load(ctx)
	if err := a.addRunnables(); err != nil {
		a.broken = true
		if ctx.Err() == nil {
			a.log.Error(err, "sign-in sessions stay off until meshi restarts; shared tokens work, where there are any")
		}
		return
	}
	a.gate.open()
	a.log.Info("sign-in sessions are on", "publicURL", a.gate.publicURL(), "namespace", a.ns)
}

// checkKinds checks that the API server serves the auth kinds.
func (a *authStack) checkKinds() error {
	var missing []string
	for _, obj := range authKinds() {
		gvk, err := apiutil.GVKForObject(obj, a.mgr.GetScheme())
		if err != nil {
			return err
		}
		if _, err := a.mgr.GetRESTMapper().RESTMapping(gvk.GroupKind(), gvk.Version); err != nil {
			if meta.IsNoMatchError(err) {
				missing = append(missing, gvk.Kind)
				continue
			}
			return fmt.Errorf("looking up %s: %w", gvk.Kind, err)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w (missing: %s)", errKindsMissing, strings.Join(missing, ", "))
	}
	return nil
}

// watch starts the informers of the sessions, users and role bindings
// in meshi's namespace, with their indexes, and the authorizer's handler
// of the role bindings; it returns once they have synced.
func (a *authStack) watch(ctx context.Context) error {
	indexer := a.mgr.GetFieldIndexer()
	if err := session.AddIndexes(ctx, indexer); err != nil {
		return fmt.Errorf("watching the sessions: %w", err)
	}
	if err := httpauth.AddIndexes(ctx, indexer); err != nil {
		return fmt.Errorf("watching the users: %w", err)
	}
	inf, err := a.mgr.GetCache().GetInformer(ctx, &authv1alpha1.MeshiRoleBinding{})
	if err != nil {
		return fmt.Errorf("watching the role bindings: %w", err)
	}
	reg, err := inf.AddEventHandler(a.authorizer.EventHandler())
	if err != nil {
		return fmt.Errorf("watching the role bindings: %w", err)
	}
	a.bindingsInformer, a.bindingsReg = inf, reg
	if !toolscache.WaitForCacheSync(ctx.Done(), reg.HasSynced) {
		return errors.New("the role bindings did not sync in time")
	}
	return nil
}

// unwatch undoes a watch that failed: the next try starts afresh.
func (a *authStack) unwatch(ctx context.Context) {
	if a.bindingsReg != nil {
		_ = a.bindingsInformer.RemoveEventHandler(a.bindingsReg)
	}
	a.bindingsInformer, a.bindingsReg = nil, nil
	a.authorizer.SetRoleBindings(nil)
	for _, obj := range authKinds() {
		_ = a.mgr.GetCache().RemoveInformer(ctx, obj)
	}
}

// addRunnables adds the parts that run while sign-in sessions are on:
// on every replica the keyring, the identity providers, the bootstrap
// user and the sign-in service's counts; on the leader the key rotation,
// the clean-up of sessions, the inactivity check, the access summary,
// the record of external changes and the controller of the users'
// credentials.
func (a *authStack) addRunnables() error {
	for _, r := range []manager.Runnable{
		a.ring, a.registry, a.local.Bootstrapper(0), a.svc,
		a.ring.Rotator(0), a.sessions.Cleanup(0), a.local.InactivityCheck(0), a.summary, a.external,
	} {
		if err := a.mgr.Add(r); err != nil {
			return fmt.Errorf("adding %T to the manager: %w", r, err)
		}
	}
	if err := a.local.SetupWithManager(a.mgr); err != nil {
		return fmt.Errorf("setting up the controller of the users' credentials: %w", err)
	}
	return nil
}

// configGate hands auth.yaml from the watcher to the API server and the
// sign-in parts. Until sign-in sessions are on (configGate.open), it
// hands the file on without publicURL, so that the API serves no
// session while nothing can check one: the host of publicURL is added
// to allowedHosts instead, so that people still reach meshi there with
// a shared token. Subscribers are called one at a time, in order.
type configGate struct {
	mu      sync.Mutex
	current *config.Config
	active  bool
	subs    []func(*config.Config)
	// idle, when positive, replaces sessions.idleTimeout
	// (Options.DevelopmentIdleTimeout).
	idle time.Duration
	// wake gets a value when auth.yaml sets publicURL while sessions are
	// off.
	wake chan struct{}
}

var _ apiserver.ConfigSource = (*configGate)(nil)

// newConfigGate makes a gate of src's configuration; a positive idle
// replaces sessions.idleTimeout of every configuration.
func newConfigGate(src apiserver.ConfigSource, idle time.Duration) *configGate {
	g := &configGate{current: config.Default(), wake: make(chan struct{}, 1), idle: idle}
	src.Subscribe(g.set)
	return g
}

// Subscribe calls fn with the configuration now and after every change.
func (g *configGate) Subscribe(fn func(*config.Config)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.subs = append(g.subs, fn)
	fn(g.view())
}

// set takes a new configuration from the watcher.
func (g *configGate) set(c *config.Config) {
	if c == nil {
		c = config.Default()
	}
	if g.idle > 0 {
		out := *c
		out.File.Sessions.IdleTimeout = metav1.Duration{Duration: g.idle}
		c = &out
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.current = c
	g.publish()
	if !g.active && c.SessionsEnabled() {
		select {
		case g.wake <- struct{}{}:
		default:
		}
	}
}

// open hands publicURL on from now on.
func (g *configGate) open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.active {
		g.active = true
		g.publish()
	}
}

// wanted says whether auth.yaml sets publicURL while sessions are off.
func (g *configGate) wanted() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.active && g.current.SessionsEnabled()
}

// isOpen says whether sessions are on.
func (g *configGate) isOpen() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.active
}

// publicURL is auth.yaml's publicURL.
func (g *configGate) publicURL() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.current.File.PublicURL
}

// tokenSignIn says whether people may type a shared token into the UI's
// sign-in page.
func (g *configGate) tokenSignIn() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.current.UISignIn()
}

// publish calls the subscribers with the view; the caller holds mu.
func (g *configGate) publish() {
	c := g.view()
	for _, fn := range g.subs {
		fn(c)
	}
}

// view is the configuration subscribers get; the caller holds mu.
func (g *configGate) view() *config.Config {
	if g.active || !g.current.SessionsEnabled() {
		return g.current
	}
	return withoutSessions(g.current)
}

// withoutSessions is c without publicURL, its host and the other names of
// the same place added to allowedHosts.
func withoutSessions(c *config.Config) *config.Config {
	out := *c
	out.File.PublicURL = ""
	out.File.AllowedHosts = slices.Clone(c.File.AllowedHosts)
	if u, err := url.Parse(c.File.PublicURL); err == nil && u.Hostname() != "" {
		out.File.AllowedHosts = append(out.File.AllowedHosts, u.Hostname())
		out.File.AllowedHosts = append(out.File.AllowedHosts, config.LoopbackNames(c.File.PublicURL)...)
	}
	return &out
}
