// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kjson "sigs.k8s.io/json"
	"sigs.k8s.io/yaml"

	"github.com/ofzhur/meshi/internal/auth/authz"
)

// MaxFileSize is the largest auth.yaml meshi reads: a ConfigMap holds at
// most 1 MiB.
const MaxFileSize = 1 << 20

// Load reads auth.yaml at path and parses it (Parse). A file that does
// not exist gives an error that is fs.ErrNotExist (errors.Is): no
// configuration, tokens only.
func Load(path string) (*Config, error) {
	data, err := readFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse reads an auth.yaml: strictly (an unknown field, a field in the
// wrong case or a key given twice is an error), with the defaults filled
// in where the file leaves a setting out, every refusal of the design
// checked, each provider's preset resolved, and the settings below their
// floor listed. The error lists every problem, one per line, each with
// its path in the file.
func Parse(data []byte) (*Config, error) {
	if len(data) > MaxFileSize {
		return nil, fmt.Errorf("auth.yaml is larger than %d bytes", MaxFileSize)
	}
	f, raw, err := decodeFile(data)
	if err != nil {
		return nil, err
	}
	applyDefaults(f, raw)
	if errs := validate(f); len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	providers, errs := resolveProviders(f)
	if errs = append(errs, validateBindings(f, providers)...); len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	sum := sha256.Sum256(data)
	return &Config{
		File:       *f,
		Providers:  providers,
		BelowFloor: belowFloor(f),
		SHA256:     hex.EncodeToString(sum[:]),
	}, nil
}

// Default is the configuration without a file: no public URL, so shared
// tokens only, and every setting at its default.
func Default() *Config {
	f := &AuthConfig{APIVersion: APIVersion, Kind: Kind}
	applyDefaults(f, nil)
	return &Config{File: *f}
}

// decodeFile decodes the YAML document strictly into an AuthConfig, and
// also as a generic tree, to tell a setting left out from one set to its
// zero value.
func decodeFile(data []byte) (*AuthConfig, map[string]any, error) {
	j, err := yaml.YAMLToJSONStrict(data)
	if err != nil {
		return nil, nil, fmt.Errorf("auth.yaml is not valid YAML: %w", err)
	}
	var raw map[string]any
	d := json.NewDecoder(bytes.NewReader(j))
	d.UseNumber()
	if err := d.Decode(&raw); err != nil || raw == nil {
		return nil, nil, errors.New("auth.yaml is not a mapping: it starts with apiVersion: " + APIVersion + " and kind: " + Kind)
	}
	changed, errs := checkDurations(raw)
	if len(errs) > 0 {
		return nil, nil, errors.Join(errs...)
	}
	if changed {
		if j, err = json.Marshal(raw); err != nil {
			return nil, nil, fmt.Errorf("auth.yaml: %w", err)
		}
	}
	var f AuthConfig
	strict, err := kjson.UnmarshalStrict(j, &f, kjson.DisallowDuplicateFields, kjson.DisallowUnknownFields)
	if err != nil {
		return nil, nil, fmt.Errorf("auth.yaml: %w", err)
	}
	if len(strict) > 0 {
		errs := make([]error, len(strict))
		for i, e := range strict {
			errs[i] = fmt.Errorf("auth.yaml: %w", e)
		}
		return nil, nil, errors.Join(errs...)
	}
	dropEmpty(reflect.ValueOf(&f).Elem())
	return &f, raw, nil
}

// dropEmpty sets each empty list and map that its JSON tag marks
// omitempty to nil, in v and in everything v holds. Written back, such
// a field is left out and reads as nil, so the file means the same
// either way: "roleBindings: []" is no bindings, as is no roleBindings.
// Nothing in meshi tells the two apart.
func dropEmpty(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			dropEmpty(v.Elem())
		}
	case reflect.Slice:
		for i := range v.Len() {
			dropEmpty(v.Index(i))
		}
	case reflect.Struct:
		t := v.Type()
		for i := range t.NumField() {
			field, fv := t.Field(i), v.Field(i)
			if !field.IsExported() {
				continue
			}
			if k := fv.Kind(); (k == reflect.Slice || k == reflect.Map) && !fv.IsNil() && fv.Len() == 0 && omitEmpty(field) {
				fv.SetZero()
				continue
			}
			dropEmpty(fv)
		}
	}
}

// omitEmpty says whether a field's JSON tag has the omitempty option.
func omitEmpty(f reflect.StructField) bool {
	_, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
	return slices.Contains(strings.Split(opts, ","), "omitempty")
}

// durationPaths are the durations of the file, besides each provider's
// maxAuthAge.
var durationPaths = [][]string{
	{"sessions", "idleTimeout"},
	{"sessions", "absoluteTimeout"},
	{"sessions", "keyRotationInterval"},
	{"sessions", "codeValidFor"},
	{"users", "inactiveAfter"},
	{"local", "password", "maxAge"},
	{"local", "password", "temporaryLifetime"},
	{"local", "lockout", "duration"},
	{"terminal", "maxDuration"},
	{"terminal", "idleTimeout"},
}

// checkDurations checks that every duration of the file is one, with its
// path in the error, and removes the durations set to null (left out:
// the default applies), saying so with changed.
func checkDurations(raw map[string]any) (changed bool, errs []error) {
	check := func(m map[string]any, key, path string) {
		v, ok := m[key]
		if !ok {
			return
		}
		if v == nil {
			delete(m, key)
			changed = true
			return
		}
		if s, ok := v.(string); ok {
			if _, err := time.ParseDuration(s); err == nil {
				return
			}
		}
		errs = append(errs, fmt.Errorf("%s: %v is not a duration such as 90s, 15m or 2160h", path, v))
	}
	for _, path := range durationPaths {
		m := raw
		for _, k := range path[:len(path)-1] {
			if m, _ = m[k].(map[string]any); m == nil {
				break
			}
		}
		if m != nil {
			check(m, path[len(path)-1], strings.Join(path, "."))
		}
	}
	ps, _ := raw["identityProviders"].([]any)
	for i, p := range ps {
		if m, ok := p.(map[string]any); ok {
			check(m, "maxAuthAge", fmt.Sprintf("identityProviders[%d].maxAuthAge", i))
		}
	}
	return changed, errs
}

// present says whether the file sets the value at path (to anything but
// null).
func present(raw map[string]any, path ...string) bool {
	var cur any = raw
	for _, k := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return false
		}
		if cur, ok = m[k]; !ok {
			return false
		}
	}
	return cur != nil
}

func defaultDuration(d *metav1.Duration, def time.Duration, raw map[string]any, path ...string) {
	if !present(raw, path...) {
		*d = metav1.Duration{Duration: def}
	}
}

func defaultInt(v *int32, def int32, raw map[string]any, path ...string) {
	if !present(raw, path...) {
		*v = def
	}
}

func defaultString(v *string, def string, raw map[string]any, path ...string) {
	if !present(raw, path...) {
		*v = def
	}
}

func boolPtr(b bool) *bool { return &b }

// applyDefaults fills in every setting the file leaves out. A setting the
// file gives, even as 0, keeps its value: users.inactiveAfter: 0s means
// never, and lockout.attempts: 0 is refused rather than taken for 10.
func applyDefaults(f *AuthConfig, raw map[string]any) {
	if f.Tokens.UISignIn == nil {
		f.Tokens.UISignIn = boolPtr(DefaultUISignIn)
	}
	s := &f.Sessions
	defaultDuration(&s.IdleTimeout, DefaultIdleTimeout, raw, "sessions", "idleTimeout")
	defaultDuration(&s.AbsoluteTimeout, DefaultAbsoluteTimeout, raw, "sessions", "absoluteTimeout")
	defaultInt(&s.MaxPerUser, DefaultMaxPerUser, raw, "sessions", "maxPerUser")
	defaultDuration(&s.KeyRotationInterval, DefaultKeyRotationInterval, raw, "sessions", "keyRotationInterval")
	defaultDuration(&s.CodeValidFor, DefaultCodeValidFor, raw, "sessions", "codeValidFor")
	defaultDuration(&f.Users.InactiveAfter, DefaultInactiveAfter, raw, "users", "inactiveAfter")
	defaultInt(&f.Throttle.FailuresPerAddress, DefaultFailuresPerAddress, raw, "throttle", "failuresPerAddress")

	l := &f.Local
	if l.MFA.Required == nil {
		l.MFA.Required = boolPtr(DefaultMFARequired)
	}
	p := &l.Password
	defaultInt(&p.MinLength, DefaultMinLength, raw, "local", "password", "minLength")
	defaultInt(&p.MaxLength, DefaultMaxLength, raw, "local", "password", "maxLength")
	defaultString(&p.Composition, DefaultComposition, raw, "local", "password", "composition")
	defaultInt(&p.History, DefaultHistory, raw, "local", "password", "history")
	defaultDuration(&p.MaxAge, DefaultMaxAge, raw, "local", "password", "maxAge")
	defaultDuration(&p.TemporaryLifetime, DefaultTemporaryLifetime, raw, "local", "password", "temporaryLifetime")
	defaultInt(&l.Lockout.Attempts, DefaultLockoutAttempts, raw, "local", "lockout", "attempts")
	defaultDuration(&l.Lockout.Duration, DefaultLockoutDuration, raw, "local", "lockout", "duration")
	defaultString(&l.Hash.Algorithm, DefaultHashAlgorithm, raw, "local", "hash", "algorithm")

	t := &f.Terminal
	defaultDuration(&t.MaxDuration, DefaultTerminalMaxDuration, raw, "terminal", "maxDuration")
	defaultDuration(&t.IdleTimeout, s.IdleTimeout.Duration, raw, "terminal", "idleTimeout")

	for i := range f.IdentityProviders {
		applyProviderDefaults(&f.IdentityProviders[i])
	}
}

// MFARequired says whether local users need TOTP.
func (c *Config) MFARequired() bool {
	r := c.File.Local.MFA.Required
	return r == nil || *r
}

// UISignIn says whether the sign-in page shows the token field when
// sessions are on.
func (c *Config) UISignIn() bool {
	u := c.File.Tokens.UISignIn
	return u == nil || *u
}

// SessionsEnabled says whether sign-in sessions are on: the file sets
// publicURL.
func (c *Config) SessionsEnabled() bool { return c.File.PublicURL != "" }

// TerminalsEnabled says whether meshi gives terminals on hosts: the file turns
// them on, and people sign in (SessionsEnabled).
func (c *Config) TerminalsEnabled() bool { return c.SessionsEnabled() && c.File.Terminal.Enabled }

// AnswersUnasked says whether rp may take people in without a question when
// meshi sends them there for their second factor again: its maxAuthAge is
// longer than sessions.codeValidFor. Google is never asked for one.
func (c *Config) AnswersUnasked(rp *ResolvedProvider) bool {
	return rp.Preset != PresetGoogle && rp.MaxAuthAge > c.File.Sessions.CodeValidFor.Duration
}

// Provider returns the resolved provider of that ID.
func (c *Config) Provider(id string) (*ResolvedProvider, bool) {
	for i := range c.Providers {
		if c.Providers[i].ID == id {
			return &c.Providers[i], true
		}
	}
	return nil, false
}

// Bindings returns the file's role bindings, for the authorizer
// (authz.BindingAuthorizer.SetConfiguration).
func (c *Config) Bindings() []authz.Binding {
	out := make([]authz.Binding, 0, len(c.File.RoleBindings))
	for _, b := range c.File.RoleBindings {
		out = append(out, staticBinding(b))
	}
	return out
}

func staticBinding(b StaticBinding) authz.Binding {
	return authz.Binding{
		Name:        b.Name,
		Role:        authz.Role(b.Role),
		Namespaces:  slices.Clone(b.Namespaces),
		Subjects:    slices.Clone(b.Subjects),
		Description: b.Description,
		Source:      authz.SourceConfiguration,
	}
}

// ProviderRules returns what bindings need to know of each provider:
// GitHub's groups compare without case.
func (c *Config) ProviderRules() map[string]authz.ProviderRules {
	out := make(map[string]authz.ProviderRules, len(c.Providers))
	for _, p := range c.Providers {
		out[p.ID] = authz.ProviderRules{GroupsIgnoreCase: p.Preset == PresetGitHub}
	}
	return out
}
