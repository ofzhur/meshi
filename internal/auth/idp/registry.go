// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package idp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/secrets"
)

// Defaults of RegistryOptions.
const (
	// DefaultRetryMin is the first wait after a failed build or a client
	// secret that could not be read; each failure doubles it.
	DefaultRetryMin = time.Second
	// DefaultRetryMax is the longest wait between attempts.
	DefaultRetryMax = 5 * time.Minute
	// DefaultRebuildInterval is how often a ready provider is built again:
	// go-oidc reads the discovery document only when it is built.
	DefaultRebuildInterval = 24 * time.Hour
	// DefaultSecretInterval is how often the client secret is read again
	// (its values only when its version changed).
	DefaultSecretInterval = 5 * time.Minute
	// DefaultBuildTimeout bounds one build: discovery and the keys.
	DefaultBuildTimeout = 30 * time.Second
)

var (
	providerReady = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "meshi_auth_provider_ready",
		Help: "1 when the identity provider is ready for sign-ins (discovery read, client secret present); 0 when its button shows Unavailable.",
	}, []string{"provider"})
	providerSecretExpiry = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "meshi_auth_provider_client_secret_expiry_timestamp_seconds",
		Help: "When the identity provider's client secret expires (auth.yaml's clientSecretExpires, the end of that day in UTC), in seconds since the epoch; absent when not set.",
	}, []string{"provider"})
)

func init() {
	metrics.Registry.MustRegister(providerReady, providerSecretExpiry)
}

// RegistryOptions configure a Registry.
type RegistryOptions struct {
	// Secrets reads the client secrets (secrets.SystemRef of each
	// clientSecretRef); required.
	Secrets secrets.Reader
	// Backend holds the client secrets; default secrets.Kubernetes.
	Backend secrets.Backend
	// OIDC builds the providers of the OpenID Connect presets (oidc.Build).
	OIDC BuildFunc
	// GitHub builds the providers of the github preset (github.Build).
	GitHub BuildFunc
	// ReadTeams says whether bindings name a GitHub provider's teams, so
	// that its sign-ins read them; nil: always read them.
	ReadTeams func(provider string) bool
	// HTTPClient makes a provider's HTTP client; default
	// NewHTTPClient(p.CAFile).
	HTTPClient func(p *config.ResolvedProvider) (*http.Client, error)
	// Log gets a line when a provider becomes ready or not, and why.
	Log logr.Logger
	// Now is the clock of the status; default time.Now.
	Now func() time.Time

	// RetryMin and RetryMax bound the waits between failed attempts;
	// default DefaultRetryMin and DefaultRetryMax.
	RetryMin, RetryMax time.Duration
	// RebuildInterval is how often a provider is built again; default
	// DefaultRebuildInterval.
	RebuildInterval time.Duration
	// SecretInterval is how often a client secret is read again; default
	// DefaultSecretInterval.
	SecretInterval time.Duration
	// BuildTimeout bounds one build; default DefaultBuildTimeout.
	BuildTimeout time.Duration
}

// ProviderStatus is the state of a provider, for the sign-in page's
// buttons and the administration page.
type ProviderStatus struct {
	ID          string
	DisplayName string
	// Preset is google, github, entra, gitlab, okta, keycloak or oidc.
	Preset string
	// Icon is the button's icon.
	Icon string
	// Ready says that sign-ins can start: the provider is built and its
	// client secret was read.
	Ready bool
	// Reason says why the provider is not ready, for people; never a
	// secret.
	Reason string
	// Since is when Ready last changed (or the provider was added).
	Since time.Time
	// BuiltAt is when the provider was last built; zero before the first
	// build.
	BuiltAt time.Time
	// Failures counts the failed builds since the last good one.
	Failures int
	// NextAttempt is when the next build is due.
	NextAttempt time.Time
	// ClientSecretExpires is auth.yaml's clientSecretExpires, the end of
	// that day in UTC; zero when not set.
	ClientSecretExpires time.Time
}

// Registry builds the identity providers of auth.yaml in the background
// and keeps them: a provider that is not built yet, whose discovery
// failed or whose client secret is missing is not ready, and meshi
// starts and serves without it. A failed build is tried again after 1
// second, then twice as long each time, up to 5 minutes; a built provider
// is built again every 24 hours (when that fails, the last one stays).
// Client secrets are read every 5 minutes: when the secret store does not
// answer, the last value stays in use; when the Secret or its key is
// gone, or meshi may not read it, the provider is not ready.
//
// It is a manager runnable on every replica. SetProviders may be called
// before and while it runs. Its methods are safe for concurrent use.
type Registry struct {
	opts RegistryOptions
	log  logr.Logger
	now  func() time.Time

	mu      sync.RWMutex
	order   []string
	entries map[string]*entry
	ctx     context.Context // set while Start runs
	stopped bool
	wg      sync.WaitGroup
}

// entry is one provider of the configuration, with its worker.
type entry struct {
	rp     config.ResolvedProvider
	secret atomic.Pointer[string]
	cancel context.CancelFunc

	// Guarded by Registry.mu.
	provider    Provider
	builtAt     time.Time
	failures    int
	nextAttempt time.Time
	ready       bool
	reason      string
	since       time.Time
}

// NewRegistry returns a registry without providers.
func NewRegistry(opts RegistryOptions) *Registry {
	if opts.Backend == "" {
		opts.Backend = secrets.Kubernetes
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = func(p *config.ResolvedProvider) (*http.Client, error) { return NewHTTPClient(p.CAFile) }
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.RetryMin <= 0 {
		opts.RetryMin = DefaultRetryMin
	}
	if opts.RetryMax <= 0 {
		opts.RetryMax = DefaultRetryMax
	}
	opts.RetryMax = max(opts.RetryMax, opts.RetryMin)
	if opts.RebuildInterval <= 0 {
		opts.RebuildInterval = DefaultRebuildInterval
	}
	if opts.SecretInterval <= 0 {
		opts.SecretInterval = DefaultSecretInterval
	}
	if opts.BuildTimeout <= 0 {
		opts.BuildTimeout = DefaultBuildTimeout
	}
	return &Registry{opts: opts, log: opts.Log, now: opts.Now, entries: map[string]*entry{}}
}

// SetProviders makes ps the providers, in their order: a provider whose
// settings did not change keeps its state; a new or changed one starts
// again (not ready until built); one that is gone is dropped. It returns
// at once. Subscribe it to the configuration watcher.
func (r *Registry) SetProviders(ps []config.ResolvedProvider) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	order := make([]string, 0, len(ps))
	keep := map[string]bool{}
	for i := range ps {
		p := ps[i]
		if p.ID == "" || keep[p.ID] {
			continue
		}
		order = append(order, p.ID)
		keep[p.ID] = true
		if old := r.entries[p.ID]; old != nil {
			if reflect.DeepEqual(old.rp, p) {
				continue
			}
			r.stop(old)
		}
		e := &entry{rp: p, since: now, reason: "not built yet"}
		r.entries[p.ID] = e
		providerReady.WithLabelValues(p.ID).Set(0)
		if p.ClientSecretExpires.IsZero() {
			providerSecretExpiry.DeleteLabelValues(p.ID)
		} else {
			providerSecretExpiry.WithLabelValues(p.ID).Set(float64(p.ClientSecretExpires.Unix()))
		}
		if r.ctx != nil && !r.stopped {
			r.start(e)
		}
	}
	for id, e := range r.entries {
		if !keep[id] {
			r.stop(e)
			delete(r.entries, id)
			providerReady.DeleteLabelValues(id)
			providerSecretExpiry.DeleteLabelValues(id)
		}
	}
	r.order = order
}

// Start runs the providers' workers until ctx ends.
func (r *Registry) Start(ctx context.Context) error {
	r.mu.Lock()
	if r.ctx != nil || r.stopped {
		r.mu.Unlock()
		return errors.New("identity provider registry: started twice")
	}
	r.ctx = ctx
	for _, id := range r.order {
		r.start(r.entries[id])
	}
	r.mu.Unlock()

	<-ctx.Done()
	r.mu.Lock()
	r.stopped = true
	for _, e := range r.entries {
		r.stop(e)
	}
	r.mu.Unlock()
	r.wg.Wait()
	return nil
}

// NeedLeaderElection is false: every replica serves sign-ins.
func (r *Registry) NeedLeaderElection() bool { return false }

// Provider returns the provider of this ID when it is ready. The error is
// ErrUnknownProvider for an ID auth.yaml does not name, and an *Error
// with code provider_unavailable, saying why, for a provider that is not
// ready.
func (r *Registry) Provider(id string) (Provider, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e := r.entries[id]
	switch {
	case e == nil:
		return nil, ErrUnknownProvider
	case !e.ready:
		return nil, &Error{Code: authz.SignInProviderUnavailable, Check: "ready", Message: e.reason}
	}
	return e.provider, nil
}

// Status returns the state of every provider, in auth.yaml's order.
func (r *Registry) Status() []ProviderStatus {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ProviderStatus, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.status(r.entries[id]))
	}
	return out
}

// StatusOf returns the state of one provider.
func (r *Registry) StatusOf(id string) (ProviderStatus, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e := r.entries[id]
	if e == nil {
		return ProviderStatus{}, false
	}
	return r.status(e), true
}

// status is e's state; the caller holds mu.
func (r *Registry) status(e *entry) ProviderStatus {
	return ProviderStatus{
		ID:                  e.rp.ID,
		DisplayName:         e.rp.DisplayName,
		Preset:              e.rp.Preset,
		Icon:                e.rp.Icon,
		Ready:               e.ready,
		Reason:              e.reason,
		Since:               e.since,
		BuiltAt:             e.builtAt,
		Failures:            e.failures,
		NextAttempt:         e.nextAttempt,
		ClientSecretExpires: e.rp.ClientSecretExpires,
	}
}

// start runs e's worker; the caller holds mu.
func (r *Registry) start(e *entry) {
	ctx, cancel := context.WithCancel(r.ctx)
	e.cancel = cancel
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		r.run(ctx, e)
	}()
}

// stop ends e's worker, if it runs; the caller holds mu.
func (r *Registry) stop(e *entry) {
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
}

// Backoff is the wait after the n-th failure in a row (n from 1): min,
// doubled for each further failure, at most max.
func Backoff(minWait, maxWait time.Duration, n int) time.Duration {
	d := minWait
	for i := 1; i < n && d < maxWait; i++ {
		d *= 2
	}
	return min(d, maxWait)
}

// worker is the state of one provider's worker goroutine.
type worker struct {
	r *Registry
	e *entry

	provider       Provider
	builtAt        time.Time
	buildFailures  int
	buildDue       time.Time
	buildReason    string
	secretKnown    string // version of the last values read
	secretHeld     bool
	secretFailures int
	secretDue      time.Time
	secretReason   string
	storeDown      bool // the store did not answer at the last read
}

// run builds e's provider and reads its secret until ctx ends.
func (r *Registry) run(ctx context.Context, e *entry) {
	w := &worker{r: r, e: e}
	now := time.Now()
	w.buildDue, w.secretDue = now, now
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		now = time.Now()
		if !now.Before(w.secretDue) {
			w.readSecret(ctx)
		}
		if ctx.Err() != nil {
			return
		}
		if !now.Before(w.buildDue) {
			w.build(ctx)
		}
		if ctx.Err() != nil {
			return
		}
		w.publish()
		next := w.secretDue
		if w.buildDue.Before(next) {
			next = w.buildDue
		}
		timer.Reset(max(time.Until(next), 0))
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

// readSecret reads the client secret if its version changed, and
// schedules the next read.
func (w *worker) readSecret(ctx context.Context) {
	r, rp := w.r, &w.e.rp
	ref := secrets.SystemRef(r.opts.Backend, rp.ClientSecretRef.Name)
	rctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	meta, data, err := secrets.ReadIfChanged(rctx, r.opts.Secrets, ref, w.secretKnown)
	cancel()
	if ctx.Err() != nil {
		return
	}
	switch {
	case err != nil && keepSecretOn(err):
		if w.secretHeld {
			if !w.storeDown {
				r.log.Info("the secret store does not answer; the identity provider keeps its last client secret", "provider", rp.ID, "error", err.Error())
			}
			w.storeDown = true
			w.secretDue = time.Now().Add(r.opts.SecretInterval)
			return
		}
		w.storeDown = true
		w.dropSecret(fmt.Sprintf("the client secret could not be read: %v", err))
	case err != nil:
		w.storeDown = false
		w.secretKnown = ""
		w.dropSecret(fmt.Sprintf("the client secret could not be read: %v", err))
	case data == nil:
		// The version did not change: a secret held stays; one that was
		// unusable stays so, and is looked at less often.
		w.storeDown = false
		if !w.secretHeld {
			w.secretFailures++
		}
	default:
		w.storeDown = false
		w.secretKnown = meta.Version
		v, ok := data[rp.ClientSecretRef.Key]
		value := strings.TrimSpace(string(v))
		switch {
		case !ok:
			w.dropSecret(fmt.Sprintf("%s has no key %s", meta.Location, rp.ClientSecretRef.Key))
		case value == "":
			w.dropSecret(fmt.Sprintf("the key %s of %s is empty", rp.ClientSecretRef.Key, meta.Location))
		default:
			w.e.secret.Store(&value)
			w.secretHeld, w.secretFailures, w.secretReason = true, 0, ""
		}
	}
	if w.secretHeld {
		w.secretDue = time.Now().Add(r.opts.SecretInterval)
	} else {
		w.secretDue = time.Now().Add(Backoff(r.opts.RetryMin, r.opts.RetryMax, w.secretFailures))
	}
}

// dropSecret forgets the client secret, for reason.
func (w *worker) dropSecret(reason string) {
	w.e.secret.Store(nil)
	w.secretHeld = false
	w.secretFailures++
	w.secretReason = reason
}

// keepSecretOn says whether a read that failed with err keeps the last
// client secret: when the store does not answer, not when the secret is
// gone or meshi may not read it.
func keepSecretOn(err error) bool {
	return errors.Is(err, secrets.ErrUnavailable) || errors.Is(err, secrets.ErrSealed) ||
		errors.Is(err, secrets.ErrAuth) || errors.Is(err, secrets.ErrConflict) ||
		errors.Is(err, context.DeadlineExceeded)
}

// build builds the provider when it has none or its last build is
// RebuildInterval old, and schedules the next build.
func (w *worker) build(ctx context.Context) {
	r, e := w.r, w.e
	if w.provider != nil && time.Since(w.builtAt) < r.opts.RebuildInterval {
		w.buildDue = w.builtAt.Add(r.opts.RebuildInterval)
		return
	}
	p, err := w.buildOnce(ctx)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		w.buildFailures++
		w.buildReason = Clip(Printable(err.Error()), 2*MaxErrorDetail)
		w.buildDue = time.Now().Add(Backoff(r.opts.RetryMin, r.opts.RetryMax, w.buildFailures))
		if w.provider != nil {
			r.log.Info("building the identity provider again failed; the last one stays in use", "provider", e.rp.ID, "reason", w.buildReason)
		}
		return
	}
	w.provider, w.builtAt = p, time.Now()
	w.buildFailures, w.buildReason = 0, ""
	w.buildDue = w.builtAt.Add(r.opts.RebuildInterval)
}

// buildOnce makes the provider's HTTP client and builds it.
func (w *worker) buildOnce(ctx context.Context) (Provider, error) {
	r, e := w.r, w.e
	rp := e.rp
	build := r.opts.OIDC
	if rp.Preset == config.PresetGitHub {
		build = r.opts.GitHub
	}
	if build == nil {
		return nil, fmt.Errorf("meshi cannot build providers of the preset %s", rp.Preset)
	}
	client, err := r.opts.HTTPClient(&rp)
	if err != nil {
		return nil, err
	}
	opts := BuildOptions{
		Provider:     &rp,
		ClientSecret: e.clientSecret,
		HTTPClient:   client,
		Now:          r.opts.Now,
		Log:          r.log.WithValues("provider", rp.ID),
	}
	if r.opts.ReadTeams != nil {
		id := rp.ID
		opts.ReadTeams = func() bool { return r.opts.ReadTeams(id) }
	}
	bctx, cancel := context.WithTimeout(ctx, r.opts.BuildTimeout)
	defer cancel()
	p, err := build(bctx, opts)
	if err == nil && p == nil {
		err = errors.New("the builder returned no provider")
	}
	return p, err
}

// clientSecret is the client secret held now; "" when none.
func (e *entry) clientSecret() string {
	if s := e.secret.Load(); s != nil {
		return *s
	}
	return ""
}

// publish copies the worker's state into its entry, and logs and counts a
// change of readiness, unless the entry was replaced meanwhile.
func (w *worker) publish() {
	r, e := w.r, w.e
	ready := w.provider != nil && w.secretHeld
	reason := ""
	switch {
	case ready:
	case !w.secretHeld && w.secretReason != "":
		reason = w.secretReason
	case w.provider == nil && w.buildReason != "":
		reason = w.buildReason
	default:
		reason = "not built yet"
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries[e.rp.ID] != e {
		return
	}
	e.provider, e.builtAt = w.provider, w.builtAt
	e.failures = w.buildFailures
	e.nextAttempt = w.buildDue
	changed := ready != e.ready || (!ready && reason != e.reason)
	if ready != e.ready {
		e.since = r.now()
	}
	e.ready, e.reason = ready, reason
	if !changed {
		return
	}
	if ready {
		providerReady.WithLabelValues(e.rp.ID).Set(1)
		r.log.Info("identity provider ready", "provider", e.rp.ID)
		return
	}
	providerReady.WithLabelValues(e.rp.ID).Set(0)
	r.log.Info("identity provider not ready", "provider", e.rp.ID, "reason", reason)
}

// IDs returns the IDs of the providers, in auth.yaml's order.
func (r *Registry) IDs() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.order)
}
