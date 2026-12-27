// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package ispclient adapts ump's provider layer to meshi's accounts: it
// builds the ump provider of a MeshiAccount from the account and its
// credentials Secret, keeps it while neither changes, and limits how many
// calls of one account run at once.
package ispclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/ump/pkg/provider"
	_ "github.com/ofzhur/ump/pkg/provider/all" // registers ump's provider types

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/secrets"
)

// DefaultConcurrency is how many calls of one account run at once.
const DefaultConcurrency = 2

// settingURL is the (hidden) setting of ump's Hetzner types that
// overrides the API's base URL.
const settingURL = "url"

// Reasons of an Error, used as the reason of the account's Ready
// condition.
const (
	ReasonUnsupportedType  = "UnsupportedType"
	ReasonSecretNotFound   = "SecretNotFound"
	ReasonSecretUnreadable = "SecretUnreadable"
	ReasonInvalidSecret    = "InvalidSecret"
	ReasonBuildFailed      = "BuildFailed"
	// ReasonSecretNotAllowed: the credentials Secret is one meshi writes
	// for itself (label secrets.LabelSystemSecret: the session keyring,
	// a user's password), or that of a host's own login; an account cannot
	// use it.
	ReasonSecretNotAllowed = "SecretNotAllowed"
)

// Error says why the provider of an account could not be built.
type Error struct {
	// Reason is one of the Reason constants.
	Reason string
	Err    error
}

func (e *Error) Error() string { return e.Err.Error() }

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Err }

// Options configure a Cache.
type Options struct {
	// HTTPClient is the client the providers call their APIs with; nil:
	// ump's default (a minute's timeout).
	HTTPClient *http.Client
	// Logger receives a line per API call, at V(1).
	Logger logr.Logger
	// Concurrency is how many calls of one account run at once;
	// DefaultConcurrency when 0.
	Concurrency int
	// DefaultURLs, for development only, is the API base URL of a
	// provider type for accounts whose Secret sets no url: hack/devserver
	// points new accounts at its fake Hetzner APIs with it. The meshi
	// binary never sets it, so accounts talk to the ISPs' real APIs.
	DefaultURLs map[v1alpha1.ProviderType]string
	// Check is asked before every call, and before every request of one that
	// has several (asking); an error keeps it from going out. nil: everything
	// goes out.
	Check func() error
}

// Cache builds and keeps the ump provider of each account, keyed by the
// account's namespace and name, and rebuilds it when the account's
// generation or its Secret's resourceVersion changes. It is safe for
// concurrent use.
type Cache struct {
	reader   client.Reader
	opts     Options
	mu       sync.Mutex
	accounts map[types.NamespacedName]*Account
	slots    map[types.NamespacedName]chan struct{}
	kept     map[types.NamespacedName]*sync.RWMutex
}

// New returns a Cache that reads Secrets with reader. Hand it the
// manager's API reader (mgr.GetAPIReader()), which reads from the API
// server, so the manager's cache does not watch every Secret.
func New(reader client.Reader, opts Options) *Cache {
	if opts.Concurrency <= 0 {
		opts.Concurrency = DefaultConcurrency
	}
	if opts.Check != nil {
		opts.HTTPClient = asking(opts.HTTPClient, opts.Check)
	}
	return &Cache{
		reader: reader, opts: opts, accounts: map[types.NamespacedName]*Account{},
		slots: map[types.NamespacedName]chan struct{}{}, kept: map[types.NamespacedName]*sync.RWMutex{},
	}
}

// Account is the ump provider of an account.
type Account struct {
	// Provider is ump's provider of the account; check what it can do
	// with type assertions (provider.Inventory, provider.Power...).
	Provider provider.Provider
	// Type is the account's provider type.
	Type v1alpha1.ProviderType
	// Namespace and Name are the account's.
	Namespace string
	Name      string
	// Credentials names the credentials that the provider was built with: the UID of
	// their Secret and its version. Another Secret, and each change of it, has
	// another.
	Credentials string

	uid           types.UID
	generation    int64
	secretVersion string
	slots         chan struct{}
	// kept keeps Read calls apart from Change calls; shared, like slots,
	// with the account's provider built before and after.
	kept *sync.RWMutex
	// check is Options.Check.
	check func() error
}

// Capabilities are what the provider can do, as ump names them
// (inventory, describe, power, rescue, rename, rdns, hardware).
func (a *Account) Capabilities() []string {
	caps := a.Provider.Capabilities()
	out := make([]string, 0, len(caps))
	for _, c := range caps {
		out = append(out, string(c))
	}
	return out
}

// Has says whether the provider has a capability.
func (a *Account) Has(c provider.Capability) bool {
	return slices.Contains(a.Provider.Capabilities(), c)
}

// Do runs fn when one of the account's slots is free, so that no more
// than Options.Concurrency calls of the account run at once; it gives up
// when ctx ends first.
func (a *Account) Do(ctx context.Context, fn func(ctx context.Context) error) error {
	select {
	case a.slots <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("waiting for a free slot of account %s/%s: %w", a.Namespace, a.Name, ctx.Err())
	}
	defer func() { <-a.slots }()
	if a.check != nil {
		if err := a.check(); err != nil { // after the wait, which may be long
			return err
		}
	}
	return fn(ctx)
}

// Change runs fn like Do while no Read call of the account runs. fn
// changes something the provider keeps a copy of after reading it
// (Robot's list of reverse DNS entries, read for the whole account and
// kept for a while): a read that overlapped the change could fetch the
// list before the change arrived and keep that old copy. The wait for the
// other calls to end does not stop when ctx ends; each is one provider
// call.
func (a *Account) Change(ctx context.Context, fn func(ctx context.Context) error) error {
	a.kept.Lock()
	defer a.kept.Unlock()
	return a.Do(ctx, fn)
}

// Read runs fn like Do, but not while a Change call runs: fn reads what
// a Change call changes.
func (a *Account) Read(ctx context.Context, fn func(ctx context.Context) error) error {
	a.kept.RLock()
	defer a.kept.RUnlock()
	return a.Do(ctx, fn)
}

// Supported says whether meshi takes accounts of a provider type.
func Supported(t v1alpha1.ProviderType) bool {
	return slices.Contains(v1alpha1.SupportedProviderTypes, t)
}

func supportedNames() string {
	names := make([]string, 0, len(v1alpha1.SupportedProviderTypes))
	for _, t := range v1alpha1.SupportedProviderTypes {
		names = append(names, string(t))
	}
	return strings.Join(names, ", ")
}

// Get returns the provider of an account, building it when the cache
// has none for the account's generation and Secret version. The Secret
// is read every time (it is how a rotation is noticed). Errors are
// *Error.
func (c *Cache) Get(ctx context.Context, acct *v1alpha1.MeshiAccount) (*Account, error) {
	key := client.ObjectKeyFromObject(acct)
	if !Supported(acct.Spec.Type) {
		return nil, &Error{Reason: ReasonUnsupportedType, Err: fmt.Errorf("account %s: provider type %q is not supported (supported: %s)", key, acct.Spec.Type, supportedNames())}
	}
	var secret corev1.Secret
	secretKey := types.NamespacedName{Namespace: acct.Namespace, Name: acct.Spec.CredentialsRef.Name}
	if err := c.reader.Get(ctx, secretKey, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, &Error{Reason: ReasonSecretNotFound, Err: fmt.Errorf("account %s: the credentials secret %s does not exist", key, secretKey)}
		}
		return nil, &Error{Reason: ReasonSecretUnreadable, Err: fmt.Errorf("account %s: reading the credentials secret %s: %w", key, secretKey, err)}
	}
	if err := CheckAccountSecret(&secret); err != nil {
		return nil, &Error{Reason: ReasonSecretNotAllowed, Err: fmt.Errorf("account %s: the credentials secret %s: %w", key, secretKey, err)}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if a := c.accounts[key]; a != nil && a.uid == acct.UID && a.generation == acct.Generation && a.secretVersion == secret.ResourceVersion {
		return a, nil
	}
	settings, err := SettingsFromSecret(acct.Spec.Type, secret.Data)
	if err != nil {
		return nil, &Error{Reason: ReasonInvalidSecret, Err: fmt.Errorf("account %s: the credentials secret %s: %w", key, secretKey, err)}
	}
	if u := c.opts.DefaultURLs[acct.Spec.Type]; u != "" && settings[settingURL] == "" {
		settings[settingURL] = u
	}
	p, err := provider.Build(string(acct.Spec.Type), acct.Name, settings, c.providerOptions(key))
	if err != nil {
		return nil, &Error{Reason: ReasonBuildFailed, Err: fmt.Errorf("account %s: building the %s provider: %w", key, acct.Spec.Type, err)}
	}
	slots := c.slots[key]
	if slots == nil {
		slots = make(chan struct{}, c.opts.Concurrency)
		c.slots[key] = slots
	}
	kept := c.kept[key]
	if kept == nil {
		kept = &sync.RWMutex{}
		c.kept[key] = kept
	}
	a := &Account{
		Provider: p, Type: acct.Spec.Type, Namespace: acct.Namespace, Name: acct.Name,
		uid: acct.UID, generation: acct.Generation, secretVersion: secret.ResourceVersion, slots: slots, kept: kept, check: c.opts.Check,
		Credentials: CredentialsOf(&secret),
	}
	c.accounts[key] = a
	return a, nil
}

// CredentialsOf names the credentials in a Secret (Account.Credentials).
func CredentialsOf(sec *corev1.Secret) string {
	return string(sec.UID) + "/" + sec.ResourceVersion
}

// CheckAccountSecret's errors.
var (
	ErrSystemSecret = errors.New("it is a Secret meshi writes for itself (label " + secrets.LabelSystemSecret + "); an account cannot use it")
	ErrHostSecret   = errors.New("it is the Secret of a host's own login (label " + v1alpha1.LabelHost + "); an account cannot use it")
)

// CheckAccountSecret refuses a Secret an account may not read: one meshi
// writes for itself, with the label secrets.LabelSystemSecret, and one that
// it made for a host's own login, with the label v1alpha1.LabelHost
// (whatever their values). The password of the second would go to every
// server of the account, and not only to the host key that somebody
// confirmed for the one server. The account's credentials Secret, its
// inspection key and its inspection password are read only after it.
func CheckAccountSecret(sec *corev1.Secret) error {
	if _, ok := sec.Labels[secrets.LabelSystemSecret]; ok {
		return ErrSystemSecret
	}
	if _, ok := sec.Labels[v1alpha1.LabelHost]; ok {
		return ErrHostSecret
	}
	return nil
}

// Forget drops the provider of an account (one that was deleted).
func (c *Cache) Forget(key types.NamespacedName) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.accounts, key)
	delete(c.slots, key)
	delete(c.kept, key)
}

// Rebuild drops the provider of an account but keeps its slots, so that
// the next Get builds it again and the new provider reads afresh what
// the old one kept (Robot's list of reverse DNS entries). Calls running
// on the old provider finish on it.
func (c *Cache) Rebuild(key types.NamespacedName) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.accounts, key)
}

func (c *Cache) providerOptions(key types.NamespacedName) provider.Options {
	opts := provider.Options{HTTPClient: c.opts.HTTPClient}
	if c.opts.Logger.GetSink() != nil {
		log := c.opts.Logger.WithValues("account", key.String())
		opts.Logf = func(format string, args ...any) {
			log.V(1).Info(fmt.Sprintf(format, args...))
		}
	}
	return opts
}

// SettingsFromSecret maps a credentials Secret's data to the settings of
// a provider type (provider.Type.Fields): a key that is a field's is
// taken with one trailing newline trimmed (files written with an editor
// end with one), other keys are ignored, and required fields that are
// missing or empty are an error naming them, as is a url that is no
// absolute http or https URL.
func SettingsFromSecret(t v1alpha1.ProviderType, data map[string][]byte) (map[string]string, error) {
	if !Supported(t) {
		return nil, fmt.Errorf("provider type %q is not supported (supported: %s)", t, supportedNames())
	}
	typ, ok := provider.Lookup(string(t))
	if !ok {
		return nil, fmt.Errorf("ump has no provider type %q", t)
	}
	settings := map[string]string{}
	var missing []string
	for _, f := range typ.Fields {
		raw, ok := data[f.Key]
		v := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
		switch {
		case ok && strings.TrimSpace(v) != "":
			settings[f.Key] = v
		case f.Required:
			missing = append(missing, f.Key)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%s needs %s: missing %s", t, keyList(typ), strings.Join(missing, ", "))
	}
	if u, ok := settings[settingURL]; ok {
		if err := checkURL(u); err != nil {
			return nil, err
		}
	}
	return settings, nil
}

// checkURL says why a url setting is no absolute http or https URL with
// a host; the error leaves the value out, which may hold credentials.
func checkURL(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return errors.New("url is no valid URL")
	case u.Scheme != "http" && u.Scheme != "https":
		return errors.New("url must be an http or https URL (e.g. https://proxy.example:8443)")
	case u.Host == "" || u.Hostname() == "":
		return errors.New("url has no host")
	}
	return nil
}

// keyList names the required keys of a type: "login and password".
func keyList(t provider.Type) string {
	var keys []string
	for _, f := range t.Fields {
		if f.Required {
			keys = append(keys, f.Key)
		}
	}
	switch len(keys) {
	case 0:
		return "no keys"
	case 1:
		return "the key " + keys[0]
	}
	return "the keys " + strings.Join(keys[:len(keys)-1], ", ") + " and " + keys[len(keys)-1]
}

// Machine rebuilds ump's machine of a host from its spec and status, for
// the provider calls of operations.
func Machine(host *v1alpha1.MeshiHost) provider.Machine {
	st := host.Status
	m := provider.Machine{
		Provider: string(st.Provider.Type),
		Account:  host.Spec.AccountRef.Name,
		ID:       host.Spec.ServerID,
		Name:     st.Provider.ServerName,
		Kind:     provider.Kind(st.Provider.Kind),
		Arch:     st.Provider.Arch,
		IPv4:     st.Addresses.IPv4,
		IPv6:     st.Addresses.IPv6,
		Location: st.Provider.Location,
		Product:  st.Provider.Product,
		Status:   st.Provider.Status,
	}
	if len(st.Provider.Labels) > 0 {
		m.Labels = make(map[string]string, len(st.Provider.Labels))
		for k, v := range st.Provider.Labels {
			m.Labels[k] = v
		}
	}
	return m
}
