// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package idp_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	dto "github.com/prometheus/client_model/go"
	"golang.org/x/oauth2"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/idp"
	"github.com/ofzhur/meshi/internal/auth/idp/oidc"
	"github.com/ofzhur/meshi/internal/auth/idp/oidctest"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/memory"
)

// stub is a provider the stub builder makes.
type stub struct {
	id        string
	secret    func() string
	readTeams func() bool
	built     int
}

func (s *stub) ID() string                                           { return s.id }
func (s *stub) AuthCodeURL(_, _, _ string, _ idp.AuthOptions) string { return "" }
func (s *stub) CheckResponseIssuer(url.Values) error                 { return nil }
func (s *stub) EndSessionURL(string) string                          { return "" }
func (s *stub) Exchange(context.Context, string, string, string) (*idp.Identity, error) {
	return nil, errors.New("stub")
}

// builder is a BuildFunc that can be told to fail.
type builder struct {
	mu    sync.Mutex
	fail  error
	calls int
	last  idp.BuildOptions
}

func (b *builder) build(_ context.Context, o idp.BuildOptions) (idp.Provider, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls++
	b.last = o
	if b.fail != nil {
		return nil, b.fail
	}
	return &stub{id: o.Provider.ID, secret: o.ClientSecret, readTeams: o.ReadTeams, built: b.calls}, nil
}

func (b *builder) setFail(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fail = err
}

func (b *builder) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

// logLines collects log lines.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lines = append(l.lines, prefix+" "+args)
	}, funcr.Options{})
}

func (l *logLines) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// world is a registry with a memory secret store and stub builders.
type world struct {
	t      *testing.T
	store  *memory.Store
	oidc   *builder
	github *builder
	logs   *logLines
	reg    *idp.Registry
	cancel context.CancelFunc
	done   chan error
}

const secretValue = "registry-client-secret-value"

func newWorld(t *testing.T, mutate func(*idp.RegistryOptions)) *world {
	t.Helper()
	w := &world{t: t, store: memory.New(secrets.Kubernetes), oidc: &builder{}, github: &builder{}, logs: &logLines{}}
	opts := idp.RegistryOptions{
		Secrets:        w.store,
		OIDC:           w.oidc.build,
		GitHub:         w.github.build,
		HTTPClient:     func(*config.ResolvedProvider) (*http.Client, error) { return http.DefaultClient, nil },
		Log:            w.logs.logger(),
		RetryMin:       5 * time.Millisecond,
		RetryMax:       40 * time.Millisecond,
		SecretInterval: 20 * time.Millisecond,
	}
	if mutate != nil {
		mutate(&opts)
	}
	w.reg = idp.NewRegistry(opts)
	return w
}

func (w *world) start() {
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	w.done = make(chan error, 1)
	go func() { w.done <- w.reg.Start(ctx) }()
	w.t.Cleanup(w.stop)
}

func (w *world) stop() {
	if w.cancel == nil {
		return
	}
	w.cancel()
	w.cancel = nil
	select {
	case err := <-w.done:
		if err != nil {
			w.t.Errorf("Start: %v", err)
		}
	case <-time.After(5 * time.Second):
		w.t.Error("Start did not return after its context ended")
	}
	if strings.Contains(w.logs.text(), secretValue) {
		w.t.Error("the client secret is in the log")
	}
}

func ref(name string) secrets.Ref { return secrets.SystemRef(secrets.Kubernetes, name) }

func (w *world) putSecret(name, key, value string) {
	w.store.Put(ref(name), map[string][]byte{key: []byte(value)})
}

func provider(id, preset string) config.ResolvedProvider {
	return config.ResolvedProvider{
		ID: id, DisplayName: "Provider " + id, Preset: preset, Icon: "key",
		ClientID: "meshi", ClientSecretRef: config.SecretKeyRef{Name: id + "-oidc", Key: "clientSecret"},
	}
}

// eventually waits until f holds.
func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (w *world) ready(id string) bool {
	s, ok := w.reg.StatusOf(id)
	return ok && s.Ready
}

func (w *world) reason(id string) string {
	s, _ := w.reg.StatusOf(id)
	return s.Reason
}

func (w *world) waitReason(id, want string) {
	w.t.Helper()
	eventually(w.t, id+" is not ready because "+want, func() bool {
		return !w.ready(id) && strings.Contains(w.reason(id), want)
	})
}

func (w *world) secretOf(id string) string {
	w.t.Helper()
	p, err := w.reg.Provider(id)
	if err != nil {
		w.t.Fatalf("provider %s: %v", id, err)
	}
	return p.(*stub).secret()
}

// gauge reads a gauge of controller-runtime's registry for a provider;
// ok is false when the series is absent.
func gauge(t *testing.T, name, provider string) (float64, bool) {
	t.Helper()
	families, err := metrics.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			if label(m, "provider") == provider {
				return m.GetGauge().GetValue(), true
			}
		}
	}
	return 0, false
}

func label(m *dto.Metric, name string) string {
	for _, l := range m.GetLabel() {
		if l.GetName() == name {
			return l.GetValue()
		}
	}
	return ""
}

func TestRegistryReady(t *testing.T) {
	w := newWorld(t, nil)
	w.putSecret("ready-oidc", "clientSecret", "  "+secretValue+"\n")
	rp := provider("ready", config.PresetOIDC)
	rp.ClientSecretExpires = time.Date(2027, 3, 31, 23, 59, 59, 0, time.UTC)
	w.reg.SetProviders([]config.ResolvedProvider{rp})

	// Before Start, nothing is built.
	_, err := w.reg.Provider("ready")
	var ie *idp.Error
	if !errors.As(err, &ie) || ie.Code != authz.SignInProviderUnavailable || ie.Check != "ready" || ie.Message != "not built yet" {
		t.Errorf("before Start: %v", err)
	}
	if v, ok := gauge(t, "meshi_auth_provider_ready", "ready"); !ok || v != 0 {
		t.Errorf("ready gauge %v, %v", v, ok)
	}

	w.start()
	eventually(t, "the provider is ready", func() bool { return w.ready("ready") })
	if got := w.secretOf("ready"); got != secretValue {
		t.Error("the provider does not get the trimmed client secret")
	}
	s, _ := w.reg.StatusOf("ready")
	if s.DisplayName != "Provider ready" || s.Preset != config.PresetOIDC || s.Icon != "key" || s.Reason != "" ||
		s.BuiltAt.IsZero() || s.Since.IsZero() || s.Failures != 0 || !s.ClientSecretExpires.Equal(rp.ClientSecretExpires) {
		t.Errorf("status %+v", s)
	}
	if v, _ := gauge(t, "meshi_auth_provider_ready", "ready"); v != 1 {
		t.Errorf("ready gauge %v", v)
	}
	if v, ok := gauge(t, "meshi_auth_provider_client_secret_expiry_timestamp_seconds", "ready"); !ok || v != float64(rp.ClientSecretExpires.Unix()) {
		t.Errorf("expiry gauge %v, %v", v, ok)
	}
	if _, err := w.reg.Provider("nope"); !errors.Is(err, idp.ErrUnknownProvider) {
		t.Errorf("unknown provider: %v", err)
	}
	if !strings.Contains(w.logs.text(), `"identity provider ready" "provider"="ready"`) {
		t.Errorf("log %q", w.logs.text())
	}
	if w.reg.NeedLeaderElection() {
		t.Error("the registry needs the leader")
	}
	if err := w.reg.Start(context.Background()); err == nil {
		t.Error("started twice")
	}
}

func TestRegistryClientSecret(t *testing.T) {
	t.Run("no Secret", func(t *testing.T) {
		w := newWorld(t, nil)
		w.reg.SetProviders([]config.ResolvedProvider{provider("nosecret", config.PresetOIDC)})
		w.start()
		w.waitReason("nosecret", "the client secret could not be read")
		w.putSecret("nosecret-oidc", "clientSecret", secretValue)
		eventually(t, "the provider is ready once the Secret exists", func() bool { return w.ready("nosecret") })
	})

	t.Run("no key", func(t *testing.T) {
		w := newWorld(t, nil)
		w.putSecret("nokey-oidc", "client-secret", secretValue)
		w.reg.SetProviders([]config.ResolvedProvider{provider("nokey", config.PresetOIDC)})
		w.start()
		w.waitReason("nokey", "has no key clientSecret")
		w.putSecret("nokey-oidc", "clientSecret", secretValue)
		eventually(t, "the provider is ready once the key exists", func() bool { return w.ready("nokey") })
	})

	t.Run("empty", func(t *testing.T) {
		w := newWorld(t, nil)
		w.putSecret("empty-oidc", "clientSecret", " \n")
		w.reg.SetProviders([]config.ResolvedProvider{provider("empty", config.PresetOIDC)})
		w.start()
		w.waitReason("empty", "the key clientSecret of")
	})

	t.Run("rotation", func(t *testing.T) {
		w := newWorld(t, nil)
		w.putSecret("rot-oidc", "clientSecret", secretValue)
		w.reg.SetProviders([]config.ResolvedProvider{provider("rot", config.PresetOIDC)})
		w.start()
		eventually(t, "ready", func() bool { return w.ready("rot") })
		w.putSecret("rot-oidc", "clientSecret", secretValue+"-2")
		eventually(t, "the new secret is used", func() bool { return w.secretOf("rot") == secretValue+"-2" })
		if w.oidc.count() != 1 {
			t.Errorf("%d builds: a new secret needs no build", w.oidc.count())
		}
	})

	t.Run("the store does not answer", func(t *testing.T) {
		w := newWorld(t, nil)
		w.putSecret("down-oidc", "clientSecret", secretValue)
		w.store.SetState(secrets.StateUnavailable)
		w.reg.SetProviders([]config.ResolvedProvider{provider("down", config.PresetOIDC)})
		w.start()
		w.waitReason("down", "could not be read")
		w.store.SetState(secrets.StateAvailable)
		eventually(t, "ready once the store answers", func() bool { return w.ready("down") })

		// A store that stops answering leaves the last secret in use.
		for _, state := range []string{secrets.StateUnavailable, secrets.StateSealed, secrets.StateAuthFailed} {
			w.store.SetState(state)
			n := len(w.store.Calls())
			eventually(t, "the secret is read again", func() bool { return len(w.store.Calls()) > n+1 })
			if !w.ready("down") || w.secretOf("down") != secretValue {
				t.Errorf("%s: the provider lost its secret", state)
			}
		}
		w.store.SetState(secrets.StateAvailable)
		if c := strings.Count(w.logs.text(), "keeps its last client secret"); c < 1 {
			t.Errorf("the store's outage is logged %d times", c)
		}
	})

	t.Run("a conflict keeps the secret", func(t *testing.T) {
		w := newWorld(t, nil)
		w.putSecret("conflict-oidc", "clientSecret", secretValue)
		w.reg.SetProviders([]config.ResolvedProvider{provider("conflict", config.PresetOIDC)})
		w.start()
		eventually(t, "ready", func() bool { return w.ready("conflict") })
		remove := w.store.Inject(memory.Fault{Err: secrets.ErrConflict})
		n := len(w.store.Calls())
		eventually(t, "the secret is read again", func() bool { return len(w.store.Calls()) > n+1 })
		remove()
		if !w.ready("conflict") {
			t.Error("a conflict dropped the secret")
		}
	})

	for _, cause := range []error{secrets.ErrForbidden, secrets.ErrNotFound} {
		t.Run(cause.Error()+" drops the secret", func(t *testing.T) {
			id := strings.ReplaceAll(cause.Error(), " ", "")
			w := newWorld(t, nil)
			w.putSecret(id+"-oidc", "clientSecret", secretValue)
			w.reg.SetProviders([]config.ResolvedProvider{provider(id, config.PresetOIDC)})
			w.start()
			eventually(t, "ready", func() bool { return w.ready(id) })
			remove := w.store.Inject(memory.Fault{Err: cause})
			w.waitReason(id, "could not be read")
			if _, err := w.reg.Provider(id); idp.Code(err) != authz.SignInProviderUnavailable {
				t.Errorf("Provider: %v", err)
			}
			remove()
			eventually(t, "ready once the secret can be read", func() bool { return w.ready(id) })
		})
	}

	t.Run("a deleted version drops the secret", func(t *testing.T) {
		w := newWorld(t, nil)
		w.putSecret("deleted-oidc", "clientSecret", secretValue)
		w.reg.SetProviders([]config.ResolvedProvider{provider("deleted", config.PresetOIDC)})
		w.start()
		eventually(t, "ready", func() bool { return w.ready("deleted") })
		w.store.SoftDelete(ref("deleted-oidc"))
		w.waitReason("deleted", "could not be read")
	})
}

func TestRegistryBuild(t *testing.T) {
	t.Run("backoff", func(t *testing.T) {
		w := newWorld(t, nil)
		w.putSecret("flaky-oidc", "clientSecret", secretValue)
		w.oidc.setFail(errors.New("the discovery document at https://idp.example.com answered 503"))
		w.reg.SetProviders([]config.ResolvedProvider{provider("flaky", config.PresetOIDC)})
		w.start()
		eventually(t, "three failed builds", func() bool {
			s, _ := w.reg.StatusOf("flaky")
			return s.Failures >= 3
		})
		s, _ := w.reg.StatusOf("flaky")
		if s.Ready || !strings.Contains(s.Reason, "answered 503") || s.NextAttempt.IsZero() {
			t.Errorf("status %+v", s)
		}
		w.oidc.setFail(nil)
		eventually(t, "ready after the provider recovers", func() bool { return w.ready("flaky") })
		if s, _ := w.reg.StatusOf("flaky"); s.Failures != 0 {
			t.Errorf("failures %d after a good build", s.Failures)
		}
	})

	t.Run("rebuild", func(t *testing.T) {
		w := newWorld(t, func(o *idp.RegistryOptions) { o.RebuildInterval = 30 * time.Millisecond })
		w.putSecret("again-oidc", "clientSecret", secretValue)
		w.reg.SetProviders([]config.ResolvedProvider{provider("again", config.PresetOIDC)})
		w.start()
		eventually(t, "built twice", func() bool { return w.oidc.count() >= 2 })
		w.oidc.setFail(errors.New("discovery failed"))
		n := w.oidc.count()
		eventually(t, "a failed rebuild", func() bool { return w.oidc.count() > n+1 })
		if !w.ready("again") {
			t.Error("a failed rebuild made the provider not ready")
		}
		if !strings.Contains(w.logs.text(), "the last one stays in use") {
			t.Errorf("log %q", w.logs.text())
		}
	})

	t.Run("no builder", func(t *testing.T) {
		w := newWorld(t, func(o *idp.RegistryOptions) { o.GitHub = nil })
		w.putSecret("gh-oidc", "clientSecret", secretValue)
		w.reg.SetProviders([]config.ResolvedProvider{provider("gh", config.PresetGitHub)})
		w.start()
		w.waitReason("gh", "cannot build providers of the preset github")
	})

	t.Run("a builder that returns nothing", func(t *testing.T) {
		w := newWorld(t, func(o *idp.RegistryOptions) {
			o.OIDC = func(context.Context, idp.BuildOptions) (idp.Provider, error) { return nil, nil }
		})
		w.putSecret("nil-oidc", "clientSecret", secretValue)
		w.reg.SetProviders([]config.ResolvedProvider{provider("nil", config.PresetOIDC)})
		w.start()
		w.waitReason("nil", "returned no provider")
	})

	t.Run("no HTTP client", func(t *testing.T) {
		w := newWorld(t, func(o *idp.RegistryOptions) { o.HTTPClient = nil })
		w.putSecret("ca-oidc", "clientSecret", secretValue)
		rp := provider("ca", config.PresetOIDC)
		rp.CAFile = "/nonexistent/ca.crt"
		w.reg.SetProviders([]config.ResolvedProvider{rp})
		w.start()
		w.waitReason("ca", "reading the CA bundle /nonexistent/ca.crt")
	})

	t.Run("presets and teams", func(t *testing.T) {
		w := newWorld(t, func(o *idp.RegistryOptions) { o.ReadTeams = func(id string) bool { return id == "gh-teams" } })
		w.putSecret("gh-teams-oidc", "clientSecret", secretValue)
		w.putSecret("gh-noteams-oidc", "clientSecret", secretValue)
		w.reg.SetProviders([]config.ResolvedProvider{provider("gh-teams", config.PresetGitHub), provider("gh-noteams", config.PresetGitHub)})
		w.start()
		eventually(t, "both ready", func() bool { return w.ready("gh-teams") && w.ready("gh-noteams") })
		for id, want := range map[string]bool{"gh-teams": true, "gh-noteams": false} {
			p, _ := w.reg.Provider(id)
			if got := p.(*stub).readTeams(); got != want {
				t.Errorf("%s reads teams: %v", id, got)
			}
		}
		if w.oidc.count() != 0 || w.github.count() != 2 {
			t.Errorf("builds: oidc %d, github %d", w.oidc.count(), w.github.count())
		}
	})
}

func TestRegistrySetProviders(t *testing.T) {
	w := newWorld(t, nil)
	for _, id := range []string{"a", "b", "c"} {
		w.putSecret(id+"-oidc", "clientSecret", secretValue)
	}
	a, b, c := provider("a", config.PresetOIDC), provider("b", config.PresetOIDC), provider("c", config.PresetOIDC)
	w.reg.SetProviders([]config.ResolvedProvider{b, a, {}, b})
	if ids := w.reg.IDs(); strings.Join(ids, ",") != "b,a" {
		t.Errorf("IDs %q", ids)
	}
	w.start()
	eventually(t, "a and b ready", func() bool { return w.ready("a") && w.ready("b") })
	pa, _ := w.reg.Provider("a")

	// a unchanged, b changed, c new.
	b.DisplayName = "B again"
	w.reg.SetProviders([]config.ResolvedProvider{a, b, c})
	if p, err := w.reg.Provider("a"); err != nil || p != pa {
		t.Errorf("an unchanged provider was replaced: %v", err)
	}
	eventually(t, "b and c ready", func() bool { return w.ready("b") && w.ready("c") })
	if s, _ := w.reg.StatusOf("b"); s.DisplayName != "B again" {
		t.Errorf("b's status %+v", s)
	}
	if got := w.reg.Status(); len(got) != 3 || got[0].ID != "a" || got[2].ID != "c" {
		t.Errorf("status order %+v", got)
	}

	// a gone.
	w.reg.SetProviders([]config.ResolvedProvider{b, c})
	if _, err := w.reg.Provider("a"); !errors.Is(err, idp.ErrUnknownProvider) {
		t.Errorf("a removed provider: %v", err)
	}
	if _, ok := gauge(t, "meshi_auth_provider_ready", "a"); ok {
		t.Error("the ready gauge of a removed provider stays")
	}
	if _, ok := w.reg.StatusOf("a"); ok {
		t.Error("the status of a removed provider stays")
	}
	w.stop()

	// After Start returned, providers are kept but not started.
	w.reg.SetProviders([]config.ResolvedProvider{a})
	if s, ok := w.reg.StatusOf("a"); !ok || s.Ready {
		t.Errorf("a provider added after the end: %+v", s)
	}
}

func TestBackoff(t *testing.T) {
	cases := []struct {
		n    int
		want time.Duration
	}{
		{0, time.Second}, {1, time.Second}, {2, 2 * time.Second}, {3, 4 * time.Second},
		{9, 256 * time.Second}, {10, 5 * time.Minute}, {1000, 5 * time.Minute},
	}
	for _, tc := range cases {
		if got := idp.Backoff(idp.DefaultRetryMin, idp.DefaultRetryMax, tc.n); got != tc.want {
			t.Errorf("Backoff(%d) = %v, want %v", tc.n, got, tc.want)
		}
	}
}

// TestRegistryWithOIDC runs the registry with oidc.Build against a fake
// provider whose discovery fails at first, and signs in with the
// provider it publishes: the client secret from the store reaches the
// token endpoint.
func TestRegistryWithOIDC(t *testing.T) {
	fake := oidctest.Start(t, oidctest.Options{
		Identities: oidctest.People(oidctest.Generic),
		Faults:     oidctest.Faults{Fail: map[oidctest.Endpoint]int{oidctest.EndpointDiscovery: 503}},
	})
	w := newWorld(t, func(o *idp.RegistryOptions) {
		o.OIDC = oidc.Build
		o.HTTPClient = func(*config.ResolvedProvider) (*http.Client, error) { return fake.Client(), nil }
	})
	w.putSecret("corp-oidc", "clientSecret", fake.ClientSecret())
	rp := provider("corp", config.PresetOIDC)
	rp.Issuer = fake.Issuer()
	rp.ClientID = fake.ClientID()
	rp.RedirectURL = "https://meshi.example.com/auth/callback/corp"
	rp.Scopes = config.ScopesOIDC
	rp.Subject = config.SubjectSub
	rp.UsernameClaims = []string{"preferred_username", "sub"}
	rp.RestrictedByProvider = true
	w.reg.SetProviders([]config.ResolvedProvider{rp})
	w.start()
	w.waitReason("corp", "answered 503")
	fake.SetFaults(oidctest.Faults{})
	eventually(t, "ready once discovery answers", func() bool { return w.ready("corp") })

	p, err := w.reg.Provider("corp")
	if err != nil {
		t.Fatal(err)
	}
	state, nonce, verifier := oauth2.GenerateVerifier(), oauth2.GenerateVerifier(), oauth2.GenerateVerifier()
	cb, err := fake.Authorize(t.Context(), p.AuthCodeURL(state, nonce, verifier, idp.AuthOptions{}), "alice")
	if err != nil {
		t.Fatal(err)
	}
	id, err := p.Exchange(t.Context(), cb.Query().Get("code"), verifier, nonce)
	if err != nil || id.Username != "alice" {
		t.Fatalf("sign-in: %v", err)
	}
}
