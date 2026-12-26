// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/ofzhur/meshi/internal/auth/audit"
)

// DefaultWatchInterval is how often the Watcher reads auth.yaml again.
// The kubelet updates a mounted ConfigMap a minute or two after a change,
// so a change takes effect within that, not within 10 seconds.
const DefaultWatchInterval = 10 * time.Second

// maxErrorDetail bounds the error text in an auth.config.rejected event.
const maxErrorDetail = 2048

var (
	configValid = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "meshi_auth_config_valid",
		Help: "1 when the last read of auth.yaml was valid or found no file; 0 when it was refused and the last valid configuration (or none: shared tokens only) stays in use.",
	})
	configBelowFloor = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "meshi_auth_config_below_floor",
		Help: "1 for each setting of the auth.yaml in use that is weaker than its floor (PCI DSS, or NIST SP 800-63B-4).",
	}, []string{"setting"})
)

func init() {
	metrics.Registry.MustRegister(configValid, configBelowFloor)
	configValid.Set(1)
}

// WatcherOptions configure a Watcher.
type WatcherOptions struct {
	// Interval between reads; DefaultWatchInterval when not positive.
	Interval time.Duration
	// Log gets the loaded, refused and WARNING lines.
	Log logr.Logger
	// Recorder gets auth.config.loaded and auth.config.rejected; none
	// when nil.
	Recorder audit.Recorder
	// Now is the clock of the audit events; nil is time.Now.
	Now func() time.Time
}

// Watcher reads auth.yaml at start and every interval, and swaps in each
// changed file that is valid. A file that is refused is logged and
// recorded once, and the last valid configuration stays in use: at
// start, that is Default (shared tokens only). A file that does not
// exist is no configuration: Default too. It is a manager runnable on
// every replica.
type Watcher struct {
	path     string
	interval time.Duration
	log      logr.Logger
	rec      audit.Recorder
	now      func() time.Time

	// builtIn are the settings when there is no file (NewBuiltInWatcher).
	builtIn *Config

	current atomic.Pointer[Config]
	valid   atomic.Bool
	loaded  atomic.Bool

	mu          sync.Mutex // one read at a time; guards the fields below
	read        bool       // read once
	absent      bool       // the last read found no file
	loadedSum   string     // SHA-256 of the file in use
	rejectedSum string     // SHA-256 of the last refused content
	subscribers []func(*Config)
}

// NewWatcher makes a watcher of the file at path. An empty path is no
// file: the configuration is Default, always. Until the first Reload the
// current configuration is Default.
func NewWatcher(path string, opts WatcherOptions) *Watcher {
	w := &Watcher{path: path, interval: opts.Interval, log: opts.Log, rec: opts.Recorder, now: opts.Now}
	if w.interval <= 0 {
		w.interval = DefaultWatchInterval
	}
	if w.rec == nil {
		w.rec = audit.NopRecorder{}
	}
	if w.now == nil {
		w.now = time.Now
	}
	w.current.Store(Default())
	w.valid.Store(true)
	return w
}

// NewBuiltInWatcher makes a watcher of settings that no file has. They come at
// the first Reload, as those of a file do, and stay as they are.
func NewBuiltInWatcher(c *Config, opts WatcherOptions) *Watcher {
	w := NewWatcher("", opts)
	w.builtIn = c
	return w
}

// Current returns the configuration in use; never nil.
func (w *Watcher) Current() *Config { return w.current.Load() }

// Valid says whether the last read found a valid file or none.
func (w *Watcher) Valid() bool { return w.valid.Load() }

// Loaded says whether the first read is over, whatever it found. Until then
// Current is Default, also where the file says something else.
func (w *Watcher) Loaded() bool { return w.loaded.Load() }

// Subscribe calls fn with the current configuration now, and with each
// new one after it is swapped in, in the watcher's goroutine, one call at
// a time and in order. fn must not call Reload.
func (w *Watcher) Subscribe(fn func(*Config)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.subscribers = append(w.subscribers, fn)
	fn(w.current.Load())
}

// NeedLeaderElection is false: every replica reads the file.
func (w *Watcher) NeedLeaderElection() bool { return false }

// Start reads the file now and then every interval until ctx ends.
func (w *Watcher) Start(ctx context.Context) error {
	w.Reload(ctx)
	if w.path == "" {
		<-ctx.Done()
		return nil
	}
	t := time.NewTicker(w.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			w.Reload(ctx)
		}
	}
}

// Reload reads the file once and returns the configuration in use
// afterwards.
func (w *Watcher) Reload(ctx context.Context) *Config {
	w.mu.Lock()
	defer w.mu.Unlock()
	defer w.loaded.Store(true)
	first := !w.read
	w.read = true
	if w.path == "" {
		w.setValid(true)
		switch {
		case first && w.builtIn != nil:
			w.log.Info("the settings of the sign-in are those that meshi has built in (--sign-in)",
				"publicURL", w.builtIn.File.PublicURL, "secondFactor", w.builtIn.MFARequired())
			w.use(ctx, w.builtIn, map[string]string{"secondFactor": strconv.FormatBool(w.builtIn.MFARequired())})
		case first:
			w.setBelowFloor(w.current.Load())
		}
		return w.current.Load()
	}

	data, err := readFile(w.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		w.setValid(true)
		w.rejectedSum = ""
		if first || !w.absent {
			w.absent, w.loadedSum = true, ""
			w.log.Info("auth configuration file not found; shared tokens only", "path", w.path)
			w.record(ctx, audit.ConfigLoaded, audit.Success, "absent", map[string]string{"path": w.path})
			w.swap(Default())
		}
		return w.current.Load()
	case err != nil:
		w.reject(ctx, "unreadable:"+err.Error(), err)
		return w.current.Load()
	}

	s := sha256.Sum256(data)
	sum := hex.EncodeToString(s[:])
	if sum == w.loadedSum {
		w.setValid(true)
		w.rejectedSum = ""
		return w.current.Load()
	}
	if sum == w.rejectedSum {
		return w.current.Load()
	}
	cfg, err := Parse(data)
	if err != nil {
		w.reject(ctx, sum, err)
		return w.current.Load()
	}
	w.absent, w.loadedSum, w.rejectedSum = false, sum, ""
	w.setValid(true)
	w.log.Info("auth configuration loaded", "path", w.path, "sha256", sum,
		"publicURL", cfg.File.PublicURL, "identityProviders", len(cfg.Providers),
		"roleBindings", len(cfg.File.RoleBindings), "localUsers", cfg.File.Local.Enabled)
	w.use(ctx, cfg, map[string]string{"path": w.path, "sha256": sum})
	return cfg
}

// use takes cfg, warns of its weak settings, and records it with details.
func (w *Watcher) use(ctx context.Context, cfg *Config, details map[string]string) {
	for _, b := range cfg.BelowFloor {
		w.log.Info("WARNING auth setting below its floor: "+b.String(), "setting", b.Setting)
	}
	for _, rp := range cfg.Providers {
		if rp.Preset != PresetGoogle && rp.MaxAuthAge > cfg.File.Sessions.CodeValidFor.Duration {
			w.log.Info("WARNING: the maxAuthAge of an identity provider is longer than sessions.codeValidFor: when meshi asks its people for the second factor again, the provider may answer from a sign-in of maxAuthAge ago, without asking them",
				"provider", rp.ID, "maxAuthAge", rp.MaxAuthAge.String(), "codeValidFor", cfg.File.Sessions.CodeValidFor.Duration.String())
		}
	}
	if len(cfg.BelowFloor) > 0 {
		parts := make([]string, len(cfg.BelowFloor))
		for i, b := range cfg.BelowFloor {
			parts[i] = b.String()
		}
		details["belowFloor"] = strings.Join(parts, "; ")
	}
	w.record(ctx, audit.ConfigLoaded, audit.Success, "", details)
	w.swap(cfg)
}

// reject logs and records a refused file once per content (key), and
// keeps the configuration in use.
func (w *Watcher) reject(ctx context.Context, key string, err error) {
	w.setValid(false)
	if key == w.rejectedSum {
		return
	}
	w.rejectedSum = key
	keeps := "the last valid configuration stays in use"
	if w.loadedSum == "" {
		keeps = "shared tokens only until it is fixed"
	}
	w.log.Error(err, "auth configuration refused; "+keeps, "path", w.path)
	details := map[string]string{"path": w.path, "error": audit.Truncate(err.Error(), maxErrorDetail)}
	if !strings.HasPrefix(key, "unreadable:") {
		details["sha256"] = key
	}
	w.record(ctx, audit.ConfigRejected, audit.Failure, "invalid", details)
}

// swap puts cfg in use and tells the subscribers.
func (w *Watcher) swap(cfg *Config) {
	w.current.Store(cfg)
	w.setBelowFloor(cfg)
	for _, fn := range w.subscribers {
		fn(cfg)
	}
}

func (w *Watcher) setValid(v bool) {
	w.valid.Store(v)
	if v {
		configValid.Set(1)
	} else {
		configValid.Set(0)
	}
}

func (w *Watcher) setBelowFloor(cfg *Config) {
	configBelowFloor.Reset()
	for _, b := range cfg.BelowFloor {
		configBelowFloor.WithLabelValues(b.Setting).Set(1)
	}
}

func (w *Watcher) record(ctx context.Context, event, outcome, reason string, details map[string]string) {
	w.rec.Record(ctx, audit.Event{
		Time:    w.now().UTC(),
		Event:   event,
		Outcome: outcome,
		Actor:   audit.SystemActor("config"),
		Target:  &audit.Target{Kind: Kind, Name: w.name()},
		Reason:  reason,
		Details: details,
	})
}

// name is what the audit log calls the settings.
func (w *Watcher) name() string {
	if w.builtIn != nil {
		return "built-in"
	}
	return w.path
}

// readFile reads at most MaxFileSize+1 bytes, so that Parse refuses a
// larger file.
func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return data, nil
}
