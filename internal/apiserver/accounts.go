// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/hostlogin"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// Limits of an account's fields.
const (
	maxAccountNameLength = 40
	// maxDescriptionLength is the CRDs' limit of a description, in
	// characters as Kubernetes counts them (Unicode code points).
	maxDescriptionLength = 1024
	// maxHostLabels is the CRD's limit of an account's hostLabels.
	maxHostLabels     = 64
	minSyncInterval   = time.Minute
	maxInspectionUser = 64
	// maxPassword is the longest login password the API takes, in
	// bytes.
	maxPassword = 1024
	// writeTimeout bounds the writes of one request, which go on when the
	// caller goes away (no half-made account).
	writeTimeout = 30 * time.Second
)

// accountCreate is the body of POST /api/v1/accounts.
type accountCreate struct {
	Namespace      string            `json:"namespace"`
	Name           string            `json:"name"`
	Type           string            `json:"type"`
	Description    string            `json:"description"`
	SyncInterval   string            `json:"syncInterval"`
	Paused         bool              `json:"paused"`
	HostLabels     map[string]string `json:"hostLabels"`
	Credentials    map[string]string `json:"credentials"`
	ExistingSecret string            `json:"existingSecret"`
	Inspection     *inspectionInput  `json:"inspection"`
	// Acquisition left out takes the server's default for new accounts
	// (--acquisition-for-new-accounts); null writes no setting (off).
	Acquisition Optional[acquisitionInput] `json:"acquisition"`
}

// inspectionInput is an account's inspection settings in a request: a
// key, a password or both. Settings for an account that has none (a new
// account, or a patch that adds them) with the key left out (or "") and
// no existingSecret get a key meshi generates; sshPrivateKey null means
// no key. In a patch of an account that has inspection settings, a key
// or password left out (or "") is kept, and null removes it.
type inspectionInput struct {
	SSHPrivateKey        Optional[string] `json:"sshPrivateKey"`
	ExistingSecret       string           `json:"existingSecret"`
	Password             Optional[string] `json:"password"`
	PasswordToNewHostKey bool             `json:"passwordToNewHostKey"`
	User                 string           `json:"user"`
	Port                 int32            `json:"port"`
	Auto                 bool             `json:"auto"`
	// RegisterKey left out is on for new settings with a key; null is off.
	RegisterKey Optional[bool] `json:"registerKey"`
}

// newKey is the private key the input gives; "": none.
func (in *inspectionInput) newKey() string {
	if in.SSHPrivateKey.HasValue() {
		return in.SSHPrivateKey.Value
	}
	return ""
}

// generates says whether the settings get a key meshi generates: old
// (the account's settings before) are none, and the input neither gives
// a key, names a Secret, nor says null.
func (in *inspectionInput) generates(old *v1alpha1.InspectionSpec) bool {
	return old == nil && !in.SSHPrivateKey.Null && in.newKey() == "" && in.ExistingSecret == ""
}

// registersKey says whether the settings have the account's syncs keep its
// key at the ISP (spec.inspection.registerKey). old are the account's
// settings before; hasKey says that the new ones end with a key. Left out
// without one it is off: a key made later would else be registered on a
// consent that nobody gave.
func (in *inspectionInput) registersKey(old *v1alpha1.InspectionSpec, hasKey bool) bool {
	switch {
	case in.RegisterKey.Set:
		return in.RegisterKey.HasValue() && in.RegisterKey.Value
	case !hasKey:
		return false
	}
	return old == nil || old.RegisterKey
}

// newPassword is the password the input gives; "": none.
func (in *inspectionInput) newPassword() string {
	if in.Password.HasValue() {
		return in.Password.Value
	}
	return ""
}

// accountPatch is the body of PATCH /api/v1/accounts/{namespace}/{name}.
type accountPatch struct {
	Description  Optional[string]            `json:"description"`
	Paused       Optional[bool]              `json:"paused"`
	SyncInterval Optional[string]            `json:"syncInterval"`
	HostLabels   Optional[map[string]string] `json:"hostLabels"`
	Credentials  Optional[map[string]string] `json:"credentials"`
	Inspection   Optional[inspectionInput]   `json:"inspection"`
	Acquisition  Optional[acquisitionInput]  `json:"acquisition"`
	// Force lets another key in Inspection through while servers wait in the
	// rescue system, which go on letting the old one in.
	Force bool `json:"force"`
}

// credentialsSecretName is the name of the Secret the API makes for an
// account's credentials.
func credentialsSecretName(account string) string { return account + "-credentials" }

// sshSecretName is the name of the Secret the API makes for an account's
// SSH key, given or generated.
func sshSecretName(account string) string { return sshkey.SecretName(account) }

// sshPasswordSecretName is the name of the Secret the API makes for an
// account's SSH login password.
func sshPasswordSecretName(account string) string { return account + "-ssh-password" }

// accountRef names an account in messages.
func accountRef(ns, name string) string { return "meshiaccount " + ns + "/" + name }

func (s *Server) getAccount(ctx context.Context, ns, name string) (*v1alpha1.MeshiAccount, error) {
	var a v1alpha1.MeshiAccount
	if err := s.opts.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &a); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, errNotFound("%s not found", accountRef(ns, name))
		}
		return nil, fmt.Errorf("reading %s: %w", accountRef(ns, name), err)
	}
	return &a, nil
}

// AccountList is the answer of GET /api/v1/accounts.
type AccountList struct {
	Items []Account `json:"items"`
}

// handleListAccounts answers the accounts of the namespaces where the
// principal holds inventory.read.
func (s *Server) handleListAccounts(w http.ResponseWriter, r *http.Request) error {
	var list v1alpha1.MeshiAccountList
	if err := listScope(r).list(r.Context(), s.opts.Client, &list); err != nil {
		return fmt.Errorf("listing meshiaccounts: %w", err)
	}
	sort.Slice(list.Items, func(i, j int) bool {
		a, b := &list.Items[i], &list.Items[j]
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.Name < b.Name
	})
	var hosts v1alpha1.MeshiHostList
	if err := listScope(r).list(r.Context(), s.opts.Client, &hosts, client.UnsafeDisableDeepCopy); err != nil {
		return fmt.Errorf("listing meshihosts: %w", err)
	}
	of := byAccount(hosts.Items)
	out := AccountList{Items: make([]Account, 0, len(list.Items))}
	for i := range list.Items {
		a := NewAccount(&list.Items[i], s.opts.DefaultSyncInterval)
		key, known := keyNow(&list.Items[i], a.SSH)
		a.Acquisition.count(of[client.ObjectKeyFromObject(&list.Items[i])], key, known)
		out.Items = append(out.Items, a)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) handleGetAccount(w http.ResponseWriter, r *http.Request) error {
	a, err := s.getAccount(r.Context(), r.PathValue("namespace"), r.PathValue("name"))
	if err != nil {
		return err
	}
	out, err := s.accountAnswer(r.Context(), a)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// problems collects validation failures, each naming its field.
type problems []string

func (p *problems) add(field, format string, args ...any) {
	*p = append(*p, field+": "+fmt.Sprintf(format, args...))
}

func (p problems) err() error {
	if len(p) == 0 {
		return nil
	}
	return errInvalid("%s", strings.Join(p, "; "))
}

// supportedType returns the ump type of a supported provider type name.
func supportedType(name string) (provider.Type, bool) {
	if !slices.Contains(v1alpha1.SupportedProviderTypes, v1alpha1.ProviderType(name)) {
		return provider.Type{}, false
	}
	return provider.Lookup(name)
}

func supportedTypeNames() string {
	names := make([]string, 0, len(v1alpha1.SupportedProviderTypes))
	for _, t := range v1alpha1.SupportedProviderTypes {
		names = append(names, string(t))
	}
	return strings.Join(names, ", ")
}

// checkSyncInterval parses a sync interval; "" is none.
func checkSyncInterval(p *problems, v string) *metav1.Duration {
	if v == "" {
		return nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		p.add("syncInterval", "%q is not a duration (e.g. 15m, 1h)", v)
		return nil
	}
	if d < minSyncInterval {
		p.add("syncInterval", "must be at least %s, not %s", minSyncInterval, d)
		return nil
	}
	return &metav1.Duration{Duration: d}
}

// checkLabelKey checks a label key an operator may set.
func checkLabelKey(p *problems, field, key string) {
	if v1alpha1.IsSystemLabel(key) {
		p.add(field, "key %q is meshi's own (%s/...); it cannot be set or removed", key, v1alpha1.Domain)
		return
	}
	for _, msg := range validation.IsQualifiedName(key) {
		p.add(field, "key %q: %s", key, msg)
	}
}

// checkLabelValue checks a label value.
func checkLabelValue(p *problems, field, key, value string) {
	for _, msg := range validation.IsValidLabelValue(value) {
		p.add(field, "value of %q: %s", key, msg)
	}
}

// checkHostLabels checks an account's hostLabels against what the CRD
// takes, and the values against what a label takes (the CRD checks only
// their length).
func checkHostLabels(p *problems, labels map[string]string) {
	if len(labels) > maxHostLabels {
		p.add("hostLabels", "must have at most %d entries, not %d", maxHostLabels, len(labels))
	}
	for _, k := range sortedKeys(labels) {
		checkLabelKey(p, "hostLabels", k)
		checkLabelValue(p, "hostLabels", k, labels[k])
	}
}

// checkDescription checks a description's length as Kubernetes counts it.
func checkDescription(p *problems, d string) {
	if n := utf8.RuneCountInString(d); n > maxDescriptionLength {
		p.add("description", "must be at most %d characters, not %d", maxDescriptionLength, n)
	}
}

// checkCredentials checks credentials against the type's settings: every
// key a setting of the type the API takes, every required one there.
// Hidden settings (url, the API's base URL) are not the API's: whoever
// sets url decides where meshi sends the account's requests and
// credentials, so only those who may write the Secret set it.
func checkCredentials(p *problems, t provider.Type, creds map[string]string) {
	for _, k := range sortedKeys(creds) {
		if f, ok := t.Field(k); !ok || f.Hidden {
			p.add("credentials."+k, "is not a setting of provider type %s (settings: %s)", t.Name, fieldKeys(t))
		}
	}
	for _, f := range t.Fields {
		v, ok := creds[f.Key]
		if f.Required && (!ok || strings.TrimSpace(v) == "") {
			p.add("credentials."+f.Key, "is required for provider type %s", t.Name)
			continue
		}
		if len(f.Choices) > 0 && ok && v != "" && !slices.Contains(f.Choices, v) {
			p.add("credentials."+f.Key, "must be one of %s", strings.Join(f.Choices, ", "))
		}
	}
}

// fieldKeys lists the settings of a type the API takes.
func fieldKeys(t provider.Type) string {
	keys := make([]string, 0, len(t.Fields))
	for _, f := range t.Fields {
		if !f.Hidden {
			keys = append(keys, f.Key)
		}
	}
	return strings.Join(keys, ", ")
}

func checkSecretName(p *problems, field, name string) {
	for _, msg := range validation.IsDNS1123Subdomain(name) {
		p.add(field, "%q is not a Secret name: %s", name, msg)
	}
}

// checkInspection checks inspection settings. old are the settings a
// patch changes (nil: a new account, or one without inspection): a key or
// password the input leaves out is kept from them, and without them a
// key left out is one meshi generates. The settings must end with a key,
// a password or both. No message holds the password.
func checkInspection(p *problems, in *inspectionInput, old *v1alpha1.InspectionSpec) {
	key := in.newKey()
	switch {
	case key != "" && in.ExistingSecret != "":
		p.add("inspection", "give sshPrivateKey or existingSecret, not both")
	case in.SSHPrivateKey.Null && in.ExistingSecret != "":
		p.add("inspection", "sshPrivateKey null removes the key and existingSecret names one; give one of them")
	case key != "":
		checkPrivateKey(p, "inspection.sshPrivateKey", key)
	case in.ExistingSecret != "":
		checkSecretName(p, "inspection.existingSecret", in.ExistingSecret)
	}
	if password := in.newPassword(); password != "" {
		checkPassword(p, "inspection.password", password)
	}
	var oldKey, oldPassword *v1alpha1.SecretReference
	if old != nil {
		oldKey, oldPassword = old.SSHKeyRef, old.PasswordRef
	}
	hasKey := key != "" || in.ExistingSecret != "" || in.generates(old) || (!in.SSHPrivateKey.Null && oldKey != nil)
	hasPassword := in.newPassword() != "" || (!in.Password.Null && oldPassword != nil)
	if !hasKey && !hasPassword {
		switch {
		case old == nil && in.SSHPrivateKey.Null:
			p.add("inspection", "the account would have neither a key nor a password to log in with; give a password, or leave sshPrivateKey out for a key meshi makes")
		case in.SSHPrivateKey.Null || in.Password.Null:
			p.add("inspection", "the account would have neither a key nor a password to log in with; keep one, or turn inspection off (inspection: null)")
		default:
			p.add("inspection", "give a key (sshPrivateKey: a private key in OpenSSH or PEM form; existingSecret: a Secret holding it under %s), a password, or both", v1alpha1.SSHPrivateKey)
		}
	}
	if len(in.User) > maxInspectionUser || strings.IndexFunc(in.User, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		p.add("inspection.user", "%q is not a login name", in.User)
	}
	if in.Port < 0 || in.Port > 65535 {
		p.add("inspection.port", "must be between 1 and 65535, not %d", in.Port)
	}
}

// checkPrivateKey checks an SSH private key: one that meshi can read, and
// so without a passphrase.
func checkPrivateKey(p *problems, field, key string) {
	_, err := ssh.ParsePrivateKey([]byte(key))
	var pme *ssh.PassphraseMissingError
	switch {
	case err == nil:
	case errors.As(err, &pme):
		p.add(field, "is protected by a passphrase; meshi needs a key without one")
	default:
		p.add(field, "is not an SSH private key meshi can read: %v", err)
	}
}

// checkPassword checks a login password without ever naming it: text of
// at most maxPassword bytes without control characters (a line break
// copied with it would never log in).
func checkPassword(p *problems, field, password string) {
	switch {
	case len(password) > maxPassword:
		p.add(field, "must be at most %d bytes, not %d", maxPassword, len(password))
	case !utf8.ValidString(password):
		p.add(field, "must be UTF-8 text")
	case strings.IndexFunc(password, unicode.IsControl) >= 0:
		p.add(field, "must not hold control characters (line breaks, tabs)")
	}
}

// inspectionSpec is the spec of checked inspection settings using the
// key in Secret keyName and the password in Secret passwordName ("":
// none). old are the account's settings before; nil for none.
func inspectionSpec(in *inspectionInput, old *v1alpha1.InspectionSpec, keyName, passwordName string) *v1alpha1.InspectionSpec {
	spec := &v1alpha1.InspectionSpec{
		User: in.User, Port: in.Port, Auto: in.Auto, PasswordToNewHostKey: in.PasswordToNewHostKey,
		RegisterKey: in.registersKey(old, keyName != ""),
	}
	if keyName != "" {
		spec.SSHKeyRef = &v1alpha1.SecretReference{Name: keyName}
	}
	if passwordName != "" {
		spec.PasswordRef = &v1alpha1.SecretReference{Name: passwordName}
	}
	if spec.User == "" {
		spec.User = defaultInspectionUser
	}
	if spec.Port == 0 {
		spec.Port = defaultInspectionPort
	}
	return spec
}

// refName is the name a Secret reference holds; "" for none.
func refName(ref *v1alpha1.SecretReference) string {
	if ref == nil {
		return ""
	}
	return ref.Name
}

// secretChange says, for the audit log, what a request did to a Secret
// reference: "set", "replaced", "removed", or "" for nothing. written
// says the request wrote new data into the Secret it names now.
func secretChange(before, after string, written bool) string {
	switch {
	case before == "" && after != "":
		return "set"
	case before != "" && after == "":
		return "removed"
	case after != "" && (before != after || written):
		return "replaced"
	}
	return ""
}

// managedLabels are the labels of a Secret the API makes for an account.
func managedLabels(account string) map[string]string {
	return map[string]string{v1alpha1.LabelManagedBy: v1alpha1.ManagedByMeshi, v1alpha1.LabelAccount: v1alpha1.LabelValue(account)}
}

// isSystemSecret says whether a Secret is one meshi writes for itself
// (the label secrets.LabelSystemSecret): the session keyring, a user's
// password hashes. No account may use one.
func isSystemSecret(sec *corev1.Secret) bool {
	_, ok := sec.Labels[secrets.LabelSystemSecret]
	return ok
}

// checkAccountSecret adds a problem when the Secret an account names
// (existingSecret, inspection.existingSecret) is a Secret meshi writes
// for itself, or the one it made for a host's own login. A Secret that is
// not there passes: the account controller reports it.
func (s *Server) checkAccountSecret(ctx context.Context, p *problems, field, ns, name string) error {
	var sec corev1.Secret
	if err := s.reader.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &sec); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("reading %s: %w", secretRef(ns, name), err)
	}
	switch {
	case isSystemSecret(&sec):
		p.add(field, "%s is a Secret meshi writes for itself (label %s); an account cannot use it", secretRef(ns, name), secrets.LabelSystemSecret)
	case hostlogin.OfHost(&sec):
		p.add(field, "%s is the one of a host's own login (label %s); an account cannot use it", secretRef(ns, name), v1alpha1.LabelHost)
	}
	return nil
}

// checkNewNamespace checks the namespace of a new object (what: "the
// account", "the profile"): a name, one that meshi watches, and not
// meshi's own (checkSystemNamespace).
func (s *Server) checkNewNamespace(p *problems, ns, what string) {
	for _, msg := range validation.IsDNS1123Label(ns) {
		p.add("namespace", "%q is not a namespace name: %s", ns, msg)
	}
	if w := s.opts.WatchNamespaces; len(w) > 0 && !slices.Contains(w, ns) {
		p.add("namespace", "meshi does not watch namespace %q (it watches %s)", ns, strings.Join(w, ", "))
	}
	s.checkSystemNamespace(p, ns, what)
}

// checkSystemNamespace adds a problem when a new object would be in
// meshi's own namespace while sign-in sessions are on: that namespace
// holds the users' credentials and the session keyring, and whoever
// writes accounts must not get near them. Accounts that are there already
// keep working (meshi logs a warning that names them).
func (s *Server) checkSystemNamespace(p *problems, ns, what string) {
	if sys := s.opts.SystemNamespace; sys != "" && ns == sys && s.site.Load().publicURL != "" {
		p.add("namespace", "%q is meshi's own namespace, which holds its sign-in data while sign-in sessions are on (publicURL); create %s in another namespace", ns, what)
	}
}

// warnSystemAccounts logs a warning that names the accounts in meshi's
// own namespace while sign-in sessions are on: the API creates no new
// ones there, and they should move to another namespace.
func (s *Server) warnSystemAccounts(ctx context.Context) {
	sys := s.opts.SystemNamespace
	if sys == "" || s.site.Load().publicURL == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	var list v1alpha1.MeshiAccountList
	if err := s.opts.Client.List(ctx, &list, client.InNamespace(sys)); err != nil {
		s.opts.Log.Error(err, "listing the accounts in meshi's own namespace", "namespace", sys)
		return
	}
	if len(list.Items) == 0 {
		return
	}
	names := make([]string, 0, len(list.Items))
	for i := range list.Items {
		names = append(names, list.Items[i].Name)
	}
	sort.Strings(names)
	s.opts.Log.Info("WARNING: accounts in meshi's own namespace, which holds its sign-in data while sign-in sessions are on; they keep working, but move them to another namespace (the API creates no new ones there)",
		"namespace", sys, "accounts", strings.Join(names, ", "))
}

func secretRef(ns, name string) string { return "secret " + ns + "/" + name }

func bytesMap(m map[string]string) map[string][]byte {
	out := make(map[string][]byte, len(m))
	for k, v := range m {
		out[k] = []byte(v)
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// writeContext is the context of a request's writes: it outlives the
// caller's going away, for a bounded time.
func writeContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), writeTimeout)
}

func (s *Server) handleCreateAccount(w http.ResponseWriter, r *http.Request) error {
	var in accountCreate
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	if in.Namespace == "" {
		in.Namespace = s.opts.DefaultNamespace
	}
	// The route needs accounts.write in some namespace; the account needs
	// it in its own.
	if err := s.require(r, authz.AccountsWrite, in.Namespace); err != nil {
		return err
	}
	var p problems
	s.checkNewNamespace(&p, in.Namespace, "the account")
	switch {
	case in.Name == "":
		p.add("name", "is required")
	case len(in.Name) > maxAccountNameLength:
		p.add("name", "must be at most %d characters (host names append the server ID), not %d", maxAccountNameLength, len(in.Name))
	default:
		for _, msg := range validation.IsDNS1123Subdomain(in.Name) {
			p.add("name", "%q is not a DNS-1123 subdomain: %s", in.Name, msg)
		}
	}
	t, typeOK := supportedType(in.Type)
	if !typeOK {
		p.add("type", "must be one of %s, not %q", supportedTypeNames(), in.Type)
	}
	checkDescription(&p, in.Description)
	interval := checkSyncInterval(&p, in.SyncInterval)
	checkHostLabels(&p, in.HostLabels)
	hasCreds := len(in.Credentials) > 0
	switch {
	case hasCreds && in.ExistingSecret != "":
		p.add("credentials", "give credentials or existingSecret, not both")
	case hasCreds:
		if typeOK {
			checkCredentials(&p, t, in.Credentials)
		}
	case in.ExistingSecret != "":
		checkSecretName(&p, "existingSecret", in.ExistingSecret)
	default:
		p.add("credentials", "give the account's credentials, or existingSecret naming a Secret that holds them")
	}
	if in.Inspection != nil {
		checkInspection(&p, in.Inspection, nil)
	}
	checkAcquisition(&p, in.Acquisition)
	if err := p.err(); err != nil {
		return err
	}
	if err := checkNewRequired(&in); err != nil {
		return err
	}
	if in.ExistingSecret != "" {
		if err := s.checkAccountSecret(r.Context(), &p, "existingSecret", in.Namespace, in.ExistingSecret); err != nil {
			return err
		}
	}
	if in.Inspection != nil && in.Inspection.ExistingSecret != "" {
		if err := s.checkAccountSecret(r.Context(), &p, "inspection.existingSecret", in.Namespace, in.Inspection.ExistingSecret); err != nil {
			return err
		}
	}
	if err := p.err(); err != nil {
		return err
	}

	// A clear answer for an account that is there, before any Secret is
	// touched.
	if _, err := s.getAccount(r.Context(), in.Namespace, in.Name); err == nil {
		return errConflict("%s already exists", accountRef(in.Namespace, in.Name))
	} else if ae := asAPIError(err); ae.Code != CodeNotFound {
		return err
	}

	ctx, cancel := writeContext(r)
	defer cancel()
	var created []*corev1.Secret
	cleanup := func() {
		for _, sec := range created {
			if err := s.opts.Client.Delete(ctx, sec); err != nil && !apierrors.IsNotFound(err) {
				s.opts.Log.Error(err, "removing the Secret of an account that was not created", "secret", sec.Namespace+"/"+sec.Name)
			}
		}
	}
	createSecret := func(sec *corev1.Secret) error {
		if err := s.opts.Client.Create(ctx, sec); err != nil {
			if apierrors.IsAlreadyExists(err) {
				if sec.Name == sshPasswordSecretName(in.Name) {
					return errConflict("%s already exists; delete it, or name it in the account's spec.inspection.passwordRef with kubectl", secretRef(sec.Namespace, sec.Name))
				}
				return errConflict("%s already exists; delete it, or name it as the existing Secret", secretRef(sec.Namespace, sec.Name))
			}
			return fmt.Errorf("creating %s: %w", secretRef(sec.Namespace, sec.Name), err)
		}
		created = append(created, sec)
		return nil
	}

	credName := in.ExistingSecret
	if hasCreds {
		credName = credentialsSecretName(in.Name)
		if err := createSecret(credentialsSecret(in.Namespace, in.Name, in.Credentials)); err != nil {
			return err
		}
	}
	var inspection *v1alpha1.InspectionSpec
	var key *newSSHKey
	var annotations map[string]string
	if in.Inspection != nil {
		var err error
		if key, err = keyOf(in.Inspection, nil, in.Namespace, in.Name); err != nil {
			cleanup()
			return err
		}
		keyName := in.Inspection.ExistingSecret
		if key != nil {
			keyName = sshSecretName(in.Name)
			if err := createSecret(sshSecret(in.Namespace, keyName, in.Name, key.private)); err != nil {
				cleanup()
				return err
			}
			annotations = map[string]string{v1alpha1.AnnotationSSHKey: key.annotation()}
		}
		var passwordName string
		if password := in.Inspection.newPassword(); password != "" {
			passwordName = sshPasswordSecretName(in.Name)
			if err := createSecret(sshPasswordSecret(in.Namespace, passwordName, in.Name, password)); err != nil {
				cleanup()
				return err
			}
		}
		inspection = inspectionSpec(in.Inspection, nil, keyName, passwordName)
		// the event's target has no name yet: the details name the account
		setAuditDetails(w, map[string]string{"account": in.Namespace + "/" + in.Name, "registerKey": onOff(inspection.RegisterKey)})
		auditSecretChanges(w, nil, inspection, in.Inspection, key)
	}

	acquisition := &v1alpha1.AcquisitionSpec{Enabled: s.opts.AcquisitionForNewAccounts}
	switch {
	case in.Acquisition.Null:
		acquisition = nil
	case in.Acquisition.Set:
		acquisition = in.Acquisition.Value.apply(nil)
	}

	acct := &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: in.Namespace, Name: in.Name, Annotations: annotations},
		Spec: v1alpha1.MeshiAccountSpec{
			Type:           v1alpha1.ProviderType(in.Type),
			CredentialsRef: v1alpha1.SecretReference{Name: credName},
			SyncInterval:   interval,
			Paused:         in.Paused,
			Description:    in.Description,
			HostLabels:     in.HostLabels,
			Inspection:     inspection,
			Acquisition:    acquisition,
		},
	}
	if acquisition != nil && !in.Acquisition.Value.answers() {
		if asked, trusts := requiredByDefault(rescueForNewAccounts, acct), acquisition.Rescue; asked != nil {
			asked.TrustFirstHostKey = trusts != nil && trusts.TrustFirstHostKey
			acquisition.Rescue = asked
		}
	}
	setAuditDetails(w, map[string]string{"acquisition": onOff(acquisition != nil && acquisition.Enabled)})
	setAuditDetails(w, rescueAudit(nil, acct))
	var opts []client.CreateOption
	if registersKey(inspection) || rescueSpec(acct) != nil {
		// Strict: a CRD older than meshi would drop the setting without a
		// word, and no key would ever be at the ISP, or a host be Available
		// whose server runs a system of its own.
		opts = append(opts, client.FieldValidation(metav1.FieldValidationStrict))
	}
	if err := s.opts.Client.Create(ctx, acct, opts...); err != nil {
		cleanup()
		switch {
		case apierrors.IsAlreadyExists(err):
			return errConflict("%s already exists", accountRef(in.Namespace, in.Name))
		case unknownRescueSetting(err):
			return errNoRescueSetting()
		case registersKey(inspection) && unknownFields(err):
			return errNoRegisterKey()
		}
		return fmt.Errorf("creating %s: %w", accountRef(in.Namespace, in.Name), err)
	}
	for _, sec := range created {
		if err := s.setOwner(ctx, sec, acct); err != nil {
			if derr := s.opts.Client.Delete(ctx, acct); derr != nil && !apierrors.IsNotFound(derr) {
				s.opts.Log.Error(derr, "removing an account whose Secrets could not be given to it", "account", acct.Namespace+"/"+acct.Name)
			}
			cleanup()
			return fmt.Errorf("making %s the owner of %s: %w", accountRef(acct.Namespace, acct.Name), secretRef(sec.Namespace, sec.Name), err)
		}
	}
	s.opts.Log.Info("account created", "account", acct.Namespace+"/"+acct.Name, "type", acct.Spec.Type, "by", principalOf(r))
	if key != nil && key.generated {
		s.opts.Log.Info("account SSH key generated", "account", acct.Namespace+"/"+acct.Name, "fingerprint", key.public.SHA256, "by", principalOf(r))
	}
	if inspection != nil && inspection.PasswordRef != nil {
		s.opts.Log.Info("account SSH password set", "account", acct.Namespace+"/"+acct.Name, "by", principalOf(r))
	}
	var written func() *AccountSSH
	if inspection != nil && inspection.SSHKeyRef != nil {
		written = func() *AccountSSH { return s.answerSSH(ctx, acct, key) }
	}
	out, err := s.accountWith(ctx, acct, written)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, out)
	return nil
}

// newSSHKey is a key a request writes into the account's Secret
// <account>-ssh: one it gives (pasted) or one meshi generates.
type newSSHKey struct {
	private   []byte
	public    sshkey.Public
	pub       ssh.PublicKey
	generated bool
}

// annotation is the account's meshi.zhurko.de/ssh-key for the key.
func (k *newSSHKey) annotation() string { return sshkey.Annotation(k.generated, k.pub) }

// keyOf is the key that settings write into <account>-ssh: the pasted
// one, a generated one where they get one (old: the account's settings
// before; nil for none), or nil where they write no key.
func keyOf(in *inspectionInput, old *v1alpha1.InspectionSpec, ns, account string) (*newSSHKey, error) {
	switch {
	case in.newKey() != "":
		signer, err := ssh.ParsePrivateKey([]byte(in.newKey()))
		if err != nil {
			// checked before: no key material in an answer
			return nil, errInvalid("inspection.sshPrivateKey: is not an SSH private key meshi can read")
		}
		pub := signer.PublicKey()
		return &newSSHKey{private: []byte(in.newKey()), pub: pub, public: sshkey.Describe(pub, ns, account)}, nil
	case in.generates(old):
		return generateKey(ns, account)
	}
	return nil, nil
}

// generateKey makes a new key for an account.
func generateKey(ns, account string) (*newSSHKey, error) {
	private, pub, err := sshkey.Generate(ns, account)
	if err != nil {
		return nil, fmt.Errorf("making a key for %s: %w", accountRef(ns, account), err)
	}
	return &newSSHKey{private: private, pub: pub, public: sshkey.Describe(pub, ns, account), generated: true}, nil
}

// registersKey says whether inspection settings (nil: none) have the
// account's syncs keep its key at the ISP.
func registersKey(in *v1alpha1.InspectionSpec) bool { return in != nil && in.RegisterKey }

// errNoRegisterKey is the answer to a request that turns registerKey on
// where the CRD in the cluster does not have it.
func errNoRegisterKey() error {
	return newError(http.StatusInternalServerError, CodeInternal,
		"the MeshiAccount CRD in the cluster (meshiaccounts.%s) is older than meshi and does not know spec.inspection.registerKey; "+
			"upgrade meshi's CRDs (docs/install.md), then try again, or send registerKey: false", v1alpha1.GroupVersion.Group)
}

// checkRegisterKey refuses inspection settings that turn registerKey on
// where the CRD in the cluster does not have it, which would drop it without
// a word. It asks before the request writes a Secret, in a dry run that
// changes nothing. Every other error is the patch's own to tell.
func (s *Server) checkRegisterKey(ctx context.Context, acct *v1alpha1.MeshiAccount, in *v1alpha1.InspectionSpec) error {
	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"inspection": in}})
	if err != nil {
		return fmt.Errorf("encoding the inspection settings of %s: %w", accountRef(acct.Namespace, acct.Name), err)
	}
	probe := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: acct.Namespace, Name: acct.Name}}
	err = s.opts.Client.Patch(ctx, probe, client.RawPatch(types.MergePatchType, patch), client.DryRunAll, client.FieldValidation(metav1.FieldValidationStrict))
	if unknownFields(err) {
		return errNoRegisterKey()
	}
	return nil
}

// answerSSH is the ssh of the answer to a request that wrote or changed
// the account's key, so that it never shows the key before: the key the
// request wrote, else the one the Secret sshKeyRef names (an
// existingSecret, read now; nil when it is not there yet). What the last
// sync found out at the ISP goes with it only when it is of the same key.
func (s *Server) answerSSH(ctx context.Context, acct *v1alpha1.MeshiAccount, key *newSSHKey) *AccountSSH {
	if key != nil {
		return &AccountSSH{PublicKey: key.public.Line, FingerprintSHA256: key.public.SHA256, FingerprintMD5: key.public.MD5, Generated: key.generated}
	}
	_, info, err := sshkey.Load(ctx, s.reader, acct)
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		if msg := sshkey.Problem(err, refName(acct.Spec.Inspection.SSHKeyRef)); msg != "" {
			return &AccountSSH{Message: msg}
		}
		return nil
	}
	out := &AccountSSH{PublicKey: info.Public.Line, FingerprintSHA256: info.Public.SHA256, FingerprintMD5: info.Public.MD5, Generated: info.Generated}
	if st := acct.Status.SSH; st != nil && st.FingerprintSHA256 == out.FingerprintSHA256 {
		out.AtISP = newSSHKeyAtISP(acct)
	}
	return out
}

// sshSecret is the Secret the API makes for an account's SSH key.
func sshSecret(ns, name, account string, key []byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: managedLabels(account)},
		Type:       corev1.SecretTypeSSHAuth,
		Data:       map[string][]byte{v1alpha1.SSHPrivateKey: key},
	}
}

// sshPasswordSecret is the Secret the API makes for an account's SSH
// login password.
func sshPasswordSecret(ns, name, account, password string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: managedLabels(account)},
		Type:       corev1.SecretTypeBasicAuth,
		Data:       map[string][]byte{v1alpha1.SSHPassword: []byte(password)},
	}
}

// auditSecretChanges records in the request's api.write event what it
// did to the inspection's key and password (sshKey: set, generated,
// replaced or removed; password: set, replaced or removed), never a
// value. key is the key the request writes; nil for none.
func auditSecretChanges(w http.ResponseWriter, before, after *v1alpha1.InspectionSpec, in *inspectionInput, key *newSSHKey) {
	ref := func(s *v1alpha1.InspectionSpec, key bool) string {
		if s == nil {
			return ""
		}
		if key {
			return refName(s.SSHKeyRef)
		}
		return refName(s.PasswordRef)
	}
	details := map[string]string{}
	wrotePassword := in != nil && in.newPassword() != ""
	if c := secretChange(ref(before, true), ref(after, true), key != nil); c != "" {
		if c == "set" && key != nil && key.generated {
			c = "generated"
		}
		details["sshKey"] = c
	}
	if c := secretChange(ref(before, false), ref(after, false), wrotePassword); c != "" {
		details["password"] = c
	}
	if len(details) > 0 {
		setAuditDetails(w, details)
	}
}

// setOwner makes the account an owner of a Secret, so the Secret goes
// with it.
func (s *Server) setOwner(ctx context.Context, sec *corev1.Secret, acct *v1alpha1.MeshiAccount) error {
	orig := sec.DeepCopy()
	if err := controllerutil.SetOwnerReference(acct, sec, s.opts.Client.Scheme()); err != nil {
		return err
	}
	return s.opts.Client.Patch(ctx, sec, client.MergeFrom(orig))
}

func (s *Server) handlePatchAccount(w http.ResponseWriter, r *http.Request) error {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	var in accountPatch
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	acct, err := s.getAccount(r.Context(), ns, name)
	if err != nil {
		return err
	}
	var p problems
	if in.Description.HasValue() {
		checkDescription(&p, in.Description.Value)
	}
	if in.Paused.Null {
		p.add("paused", "must be true or false")
	}
	var interval *metav1.Duration
	if in.SyncInterval.HasValue() {
		interval = checkSyncInterval(&p, in.SyncInterval.Value)
	}
	if in.HostLabels.HasValue() {
		checkHostLabels(&p, in.HostLabels.Value)
	}
	switch {
	case in.Credentials.Null:
		p.add("credentials", "cannot be removed; give new credentials to replace them")
	case in.Credentials.Set && len(in.Credentials.Value) == 0:
		p.add("credentials", "must not be empty")
	case in.Credentials.Set:
		t, ok := supportedType(string(acct.Spec.Type))
		if !ok {
			p.add("credentials", "the account's provider type %q is not supported", acct.Spec.Type)
		} else {
			checkCredentials(&p, t, in.Credentials.Value)
		}
	}
	oldInspection := acct.Spec.Inspection
	if in.Inspection.HasValue() {
		checkInspection(&p, &in.Inspection.Value, oldInspection)
	}
	checkAcquisition(&p, in.Acquisition)
	if err := p.err(); err != nil {
		return err
	}
	if in.Inspection.HasValue() && in.Inspection.Value.ExistingSecret != "" {
		if err := s.checkAccountSecret(r.Context(), &p, "inspection.existingSecret", ns, in.Inspection.Value.ExistingSecret); err != nil {
			return err
		}
		if err := p.err(); err != nil {
			return err
		}
	}

	ctx, cancel := writeContext(r)
	defer cancel()
	var newInspection *v1alpha1.InspectionSpec
	// the key and password Secrets the account used before
	var oldKey, oldPassword string
	if oldInspection != nil {
		oldKey, oldPassword = refName(oldInspection.SSHKeyRef), refName(oldInspection.PasswordRef)
	}
	var ii *inspectionInput
	// the key the request writes into <account>-ssh: pasted, or one meshi
	// generates for settings that add inspection
	var key *newSSHKey
	if in.Inspection.HasValue() {
		ii = &in.Inspection.Value
		var err error
		if key, err = keyOf(ii, oldInspection, acct.Namespace, acct.Name); err != nil {
			return err
		}
		var keyName string
		switch {
		case key != nil:
			keyName = sshSecretName(acct.Name)
		case ii.ExistingSecret != "":
			keyName = ii.ExistingSecret
		case !ii.SSHPrivateKey.Null:
			keyName = oldKey
		}
		passwordName := oldPassword
		switch {
		case ii.newPassword() != "":
			passwordName = sshPasswordSecretName(acct.Name)
		case ii.Password.Null:
			passwordName = ""
		}
		newInspection = inspectionSpec(ii, oldInspection, keyName, passwordName)
	}

	newKey := ""
	if newInspection != nil {
		newKey = refName(newInspection.SSHKeyRef)
	}
	if in.Inspection.Set && (key != nil || newKey != oldKey) {
		if err := s.checkKeyInUse(ctx, acct); err != nil {
			return err
		}
	}
	// what the request makes of the settings that the servers' waiting needs,
	// on a copy of the account
	settings := func(a *v1alpha1.MeshiAccount) {
		if in.Acquisition.Set {
			var acquisition *v1alpha1.AcquisitionSpec
			if in.Acquisition.HasValue() {
				acquisition = in.Acquisition.Value.apply(a.Spec.Acquisition)
			}
			a.Spec.Acquisition = acquisition
		}
		if in.Inspection.Set {
			a.Spec.Inspection = newInspection.DeepCopy()
		}
	}
	asks := in.Acquisition.HasValue() && in.Acquisition.Value.requires()
	after := acct.DeepCopy()
	settings(after)
	if err := checkRequired(acct, after, asks); err != nil {
		return err
	}
	if in.Inspection.Set && (key != nil || newKey != oldKey) {
		var next string
		if inspectionKeyRef(after) != "" {
			next, _ = keyNow(after, s.answerSSH(ctx, after, key))
		}
		if err := s.checkOldKeyOpens(ctx, w, acct, next, in.Force); err != nil {
			return err
		}
	}

	// Every Secret the request writes is checked before the first write:
	// one meshi may not write refuses the request with nothing changed.
	keyAdvice, passwordAdvice := sshKeyAdvice(acct, oldKey), sshPasswordAdvice(acct, oldPassword)
	if in.Credentials.HasValue() {
		if _, err := s.managedCredentials(ctx, acct); err != nil {
			return err
		}
	}
	if key != nil {
		if err := s.checkManagedSecret(ctx, acct, sshSecretName(acct.Name), keyAdvice); err != nil {
			return err
		}
	}
	// A new password goes only into the Secret the API makes: for a
	// password Secret of its own that the account names, the person
	// changes that Secret (a GitOps account's next sync would name it
	// again, and the new password would be lost).
	if ii != nil && ii.newPassword() != "" && oldPassword != "" && oldPassword != sshPasswordSecretName(acct.Name) {
		return errConflict("%s names %s for its password; %s",
			accountRef(acct.Namespace, acct.Name), secretRef(acct.Namespace, oldPassword), ownPasswordAdvice)
	}
	if ii != nil && ii.newPassword() != "" {
		if err := s.checkManagedSecret(ctx, acct, sshPasswordSecretName(acct.Name), passwordAdvice); err != nil {
			return err
		}
	}
	// Recorded before the writes: a request that fails part of the way
	// still says what it set out to change.
	if in.Inspection.Set {
		auditSecretChanges(w, oldInspection, newInspection, ii, key)
		if on := registersKey(newInspection); on != registersKey(oldInspection) {
			setAuditDetails(w, map[string]string{"registerKey": onOff(on)})
		}
	}
	if in.Acquisition.Set {
		setAuditDetails(w, map[string]string{"acquisition": onOff(v1alpha1.AcquisitionEnabled(after))})
		setAuditDetails(w, rescueAudit(acct, after))
	}

	if in.Acquisition.HasValue() && in.Acquisition.Value.Rescue.HasValue() {
		if err := s.checkRescueSetting(ctx, acct, after.Spec.Acquisition); err != nil {
			return err
		}
	}
	if registersKey(newInspection) && !registersKey(oldInspection) {
		if err := s.checkRegisterKey(ctx, acct, newInspection); err != nil {
			return err
		}
	}
	if in.Credentials.HasValue() {
		if err := s.rotateCredentials(ctx, acct, in.Credentials.Value); err != nil {
			return err
		}
	}
	// the resourceVersion of <account>-ssh after the request's key went in
	var keyWritten string
	if key != nil {
		if keyWritten, err = s.putManagedSecret(ctx, acct, sshSecret(acct.Namespace, sshSecretName(acct.Name), acct.Name, key.private), keyAdvice); err != nil {
			return err
		}
	}
	if ii != nil && ii.newPassword() != "" {
		if _, err := s.putManagedSecret(ctx, acct, sshPasswordSecret(acct.Namespace, sshPasswordSecretName(acct.Name), acct.Name, ii.newPassword()), passwordAdvice); err != nil {
			return err
		}
	}

	// set by an attempt that found another key in <account>-ssh than the
	// request's own, or could not read it: that attempt changes nothing
	var keyChanged bool
	var keyErr error
	// set by an attempt on an account that somebody changed meanwhile, so that
	// the request's change would leave it one whose servers cannot wait
	var lacks error
	patched, err := s.patchAccount(ctx, acct, func(a *v1alpha1.MeshiAccount) {
		lacks = nil
		if key != nil {
			if keyChanged, keyErr = s.keyChanged(ctx, a, keyWritten); keyChanged || keyErr != nil {
				return
			}
		}
		now := a.DeepCopy()
		settings(now)
		if lacks = checkRequired(a, now, asks); lacks != nil {
			return
		}
		if in.Acquisition.Set {
			// as it was when the write went out
			setAuditDetails(w, rescueAudit(a, now))
		}
		if in.Description.Set {
			a.Spec.Description = in.Description.Value
		}
		if in.Paused.Set {
			a.Spec.Paused = in.Paused.Value
		}
		if in.SyncInterval.Set {
			a.Spec.SyncInterval = interval
		}
		if in.HostLabels.Set {
			a.Spec.HostLabels = in.HostLabels.Value
		}
		if in.Acquisition.Set {
			a.Spec.Acquisition = now.Spec.Acquisition
		}
		if in.Credentials.HasValue() {
			// They are in the Secret alone: this has a sync use them, which
			// is what shows whether they are right.
			setAnnotation(a, v1alpha1.AnnotationSyncRequested, s.syncRequest())
		}
		if in.Inspection.Set {
			before := a.Spec.Inspection
			a.Spec.Inspection = newInspection.DeepCopy()
			if ii != nil && oldInspection != nil && before != nil {
				// left out, it stays as it is now: somebody may have turned it
				// on or off since the account was read
				a.Spec.Inspection.RegisterKey = ii.registersKey(before, newInspection.SSHKeyRef != nil)
			}
			// Says which key the API wrote into <account>-ssh, and goes
			// when the account names that Secret no more.
			switch {
			case key != nil:
				setAnnotation(a, v1alpha1.AnnotationSSHKey, key.annotation())
			case newInspection == nil || refName(newInspection.SSHKeyRef) != sshSecretName(a.Name):
				delete(a.Annotations, v1alpha1.AnnotationSSHKey)
			}
		}
	})
	switch {
	case err != nil:
		return err
	case keyErr != nil:
		return keyErr
	case keyChanged:
		return errKeyChanged(acct)
	case lacks != nil:
		return lacks
	}
	if in.Inspection.Set {
		// Only the key and password Secrets the API makes go, and only
		// when the account names them no more: a managed Secret named as
		// one of them may be the account's credentials.
		for _, drop := range []struct{ old, managed string }{
			{oldKey, sshSecretName(patched.Name)},
			{oldPassword, sshPasswordSecretName(patched.Name)},
		} {
			if drop.old != "" && drop.old == drop.managed && !usesSecret(patched, drop.old) {
				s.deleteManagedSecret(ctx, patched, drop.old)
			}
		}
		if c := secretChange(oldPassword, refName(inspectionPasswordRef(patched)), in.Inspection.HasValue() && in.Inspection.Value.newPassword() != ""); c != "" {
			s.opts.Log.Info("account SSH password "+c, "account", patched.Namespace+"/"+patched.Name, "by", principalOf(r))
		}
		if key != nil && key.generated {
			s.opts.Log.Info("account SSH key generated", "account", patched.Namespace+"/"+patched.Name, "fingerprint", key.public.SHA256, "by", principalOf(r))
		}
	}
	// A request that wrote or changed the key answers with that key, not
	// the one the sync worker last read.
	var written func() *AccountSSH
	if newRef := inspectionKeyRef(patched); newRef != "" && (key != nil || (ii != nil && ii.ExistingSecret != "") || newRef != oldKey) {
		written = func() *AccountSSH { return s.answerSSH(ctx, patched, key) }
	}
	out, err := s.accountWith(ctx, patched, written)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// inspectionKeyRef is the name of the account's key Secret; "" for none.
func inspectionKeyRef(a *v1alpha1.MeshiAccount) string {
	if a.Spec.Inspection == nil {
		return ""
	}
	return refName(a.Spec.Inspection.SSHKeyRef)
}

// setAnnotation sets an annotation of an object.
func setAnnotation(a *v1alpha1.MeshiAccount, key, value string) {
	if a.Annotations == nil {
		a.Annotations = map[string]string{}
	}
	a.Annotations[key] = value
}

// inspectionPasswordRef is the account's password Secret reference; nil
// for none.
func inspectionPasswordRef(a *v1alpha1.MeshiAccount) *v1alpha1.SecretReference {
	if a.Spec.Inspection == nil {
		return nil
	}
	return a.Spec.Inspection.PasswordRef
}

// usesSecret says whether the account names a Secret: as its
// credentials, its inspection key or its inspection password.
func usesSecret(a *v1alpha1.MeshiAccount, name string) bool {
	if a.Spec.CredentialsRef.Name == name {
		return true
	}
	if in := a.Spec.Inspection; in != nil {
		return refName(in.SSHKeyRef) == name || refName(in.PasswordRef) == name
	}
	return false
}

// patchAccount changes an account with a merge patch that holds only if
// nobody changed it meanwhile; on a conflict it reads the account again
// and retries.
func (s *Server) patchAccount(ctx context.Context, acct *v1alpha1.MeshiAccount, mutate func(*v1alpha1.MeshiAccount)) (*v1alpha1.MeshiAccount, error) {
	cur := acct.DeepCopy()
	key := client.ObjectKeyFromObject(acct)
	attempt := 0
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		if attempt > 0 {
			fresh := &v1alpha1.MeshiAccount{}
			if err := s.reader.Get(ctx, key, fresh); err != nil {
				if apierrors.IsNotFound(err) {
					return errNotFound("%s not found", accountRef(key.Namespace, key.Name))
				}
				return fmt.Errorf("reading %s: %w", accountRef(key.Namespace, key.Name), err)
			}
			cur = fresh
		}
		attempt++
		orig := cur.DeepCopy()
		mutate(cur)
		return s.opts.Client.Patch(ctx, cur, client.MergeFromWithOptions(orig, client.MergeFromWithOptimisticLock{}))
	})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, errNotFound("%s not found", accountRef(key.Namespace, key.Name))
		}
		if apierrors.IsConflict(err) {
			return nil, errConflict("%s keeps changing; try again", accountRef(key.Namespace, key.Name))
		}
		return nil, err
	}
	return cur, nil
}

// credentialsSecret is the Secret the API makes for an account's
// credentials.
func credentialsSecret(ns, account string, creds map[string]string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: credentialsSecretName(account), Labels: managedLabels(account)},
		Type:       corev1.SecretTypeOpaque,
		Data:       bytesMap(creds),
	}
}

// managedCredentials reads the account's credentials Secret, and
// refuses (409) one that meshi does not manage. nil is one that has the
// name of the API's own and is gone, such as with the lost key of a
// database: new credentials make it again. One of another name, which is
// somebody else's to make, is refused.
func (s *Server) managedCredentials(ctx context.Context, acct *v1alpha1.MeshiAccount) (*corev1.Secret, error) {
	key := types.NamespacedName{Namespace: acct.Namespace, Name: acct.Spec.CredentialsRef.Name}
	var sec corev1.Secret
	if err := s.reader.Get(ctx, key, &sec); err != nil {
		if apierrors.IsNotFound(err) {
			if key.Name == credentialsSecretName(acct.Name) {
				return nil, nil
			}
			return nil, errConflict("%s uses the existing %s, which is not there; make that Secret with the new credentials", accountRef(acct.Namespace, acct.Name), secretRef(key.Namespace, key.Name))
		}
		return nil, fmt.Errorf("reading %s: %w", secretRef(key.Namespace, key.Name), err)
	}
	if !sshkey.ManagedSecret(&sec, acct) {
		return nil, errConflict("%s uses the existing %s, which meshi does not manage; change that Secret instead", accountRef(acct.Namespace, acct.Name), secretRef(key.Namespace, key.Name))
	}
	return &sec, nil
}

// rotateCredentials replaces the data of the account's managed
// credentials Secret, or makes it when it is gone. Hidden settings (url),
// which the API does not take, stay as whoever wrote the Secret set them.
func (s *Server) rotateCredentials(ctx context.Context, acct *v1alpha1.MeshiAccount, creds map[string]string) error {
	key := types.NamespacedName{Namespace: acct.Namespace, Name: acct.Spec.CredentialsRef.Name}
	t, _ := supportedType(string(acct.Spec.Type))
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		sec, err := s.managedCredentials(ctx, acct)
		if err != nil {
			return err
		}
		if sec == nil {
			if _, err := s.createOwned(ctx, acct, credentialsSecret(acct.Namespace, acct.Name, creds)); err != nil {
				return err
			}
			s.opts.Log.Info("account credentials set, as their Secret was gone", "account", acct.Namespace+"/"+acct.Name, "secret", key.Name)
			return nil
		}
		data := bytesMap(creds)
		for _, f := range t.Fields {
			if v, ok := sec.Data[f.Key]; ok && f.Hidden {
				data[f.Key] = v
			}
		}
		sec.Data = data
		sec.StringData = nil
		if err := s.opts.Client.Update(ctx, sec); err != nil {
			if apierrors.IsConflict(err) {
				return err
			}
			return fmt.Errorf("updating %s: %w", secretRef(key.Namespace, key.Name), err)
		}
		s.opts.Log.Info("account credentials replaced", "account", acct.Namespace+"/"+acct.Name, "secret", sec.Name)
		return nil
	})
}

// sshKeyAdvice is what a 409 for a key Secret meshi does not manage
// advises: oldKey is the key Secret the account names.
func sshKeyAdvice(acct *v1alpha1.MeshiAccount, oldKey string) string {
	if oldKey == sshSecretName(acct.Name) {
		return "it is the account's own key Secret, which meshi does not write; change its " + v1alpha1.SSHPrivateKey + " with kubectl"
	}
	return "name it as the existing Secret, or delete it"
}

// ownPasswordAdvice is what a 409 for a new password advises when the
// account names a password Secret of its own.
const ownPasswordAdvice = "it is the account's own password Secret, which meshi does not write; change its " + v1alpha1.SSHPassword + " with kubectl"

// sshPasswordAdvice is what a 409 for a password Secret meshi does not
// manage advises: oldPassword is the password Secret the account names.
func sshPasswordAdvice(acct *v1alpha1.MeshiAccount, oldPassword string) string {
	if oldPassword == sshPasswordSecretName(acct.Name) {
		return ownPasswordAdvice
	}
	return "delete it, or name it in the account's spec.inspection.passwordRef with kubectl"
}

// unmanagedSecret is the answer (409) for a Secret meshi may not write.
func unmanagedSecret(nn types.NamespacedName, advice string) error {
	return errConflict("%s is there and meshi does not manage it; %s", secretRef(nn.Namespace, nn.Name), advice)
}

// checkManagedSecret refuses (409, with advice) a Secret of the name
// that is there and that meshi does not manage for the account; one
// that is not there passes.
func (s *Server) checkManagedSecret(ctx context.Context, acct *v1alpha1.MeshiAccount, name, advice string) error {
	_, err := s.managedSecretThere(ctx, acct, name, advice)
	return err
}

// managedSecretThere says whether a Secret of the name is there, and
// refuses (409, with advice) one that meshi does not manage for the
// account.
func (s *Server) managedSecretThere(ctx context.Context, acct *v1alpha1.MeshiAccount, name, advice string) (bool, error) {
	nn := types.NamespacedName{Namespace: acct.Namespace, Name: name}
	var sec corev1.Secret
	if err := s.reader.Get(ctx, nn, &sec); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("reading %s: %w", secretRef(nn.Namespace, nn.Name), err)
	}
	if !sshkey.ManagedSecret(&sec, acct) {
		return true, unmanagedSecret(nn, advice)
	}
	return true, nil
}

// createOwned makes a Secret like want that the account owns, and returns
// its resourceVersion. When there is one of that name by now, the error is
// a conflict: the caller looks again.
func (s *Server) createOwned(ctx context.Context, acct *v1alpha1.MeshiAccount, want *corev1.Secret) (string, error) {
	sec, ref := want.DeepCopy(), secretRef(want.Namespace, want.Name)
	if err := controllerutil.SetOwnerReference(acct, sec, s.opts.Client.Scheme()); err != nil {
		return "", fmt.Errorf("owning %s: %w", ref, err)
	}
	if err := s.opts.Client.Create(ctx, sec); err != nil {
		switch {
		case apierrors.IsAlreadyExists(err):
			return "", apierrors.NewConflict(corev1.Resource("secrets"), want.Name, err)
		case apierrors.IsNotFound(err):
			// deleted meanwhile: nothing is made for an owner that is gone
			return "", errNotFound("%s not found", accountRef(acct.Namespace, acct.Name))
		}
		return "", fmt.Errorf("creating %s: %w", ref, err)
	}
	return sec.ResourceVersion, nil
}

// putManagedSecret writes want's data into the Secret of its name that
// the API manages for the account, or makes it, owned by the account,
// and returns the Secret's resourceVersion after the write. A Secret of
// that name meshi does not manage is left alone, and the answer (409)
// gives advice. Errors never hold the data.
func (s *Server) putManagedSecret(ctx context.Context, acct *v1alpha1.MeshiAccount, want *corev1.Secret, advice string) (string, error) {
	nn := types.NamespacedName{Namespace: want.Namespace, Name: want.Name}
	var written string
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		var sec corev1.Secret
		err := s.reader.Get(ctx, nn, &sec)
		if apierrors.IsNotFound(err) {
			written, err = s.createOwned(ctx, acct, want)
			return err
		}
		if err != nil {
			return fmt.Errorf("reading %s: %w", secretRef(nn.Namespace, nn.Name), err)
		}
		if !sshkey.ManagedSecret(&sec, acct) {
			return unmanagedSecret(nn, advice)
		}
		sec.Data = want.Data
		sec.StringData = nil
		if err := s.opts.Client.Update(ctx, &sec); err != nil {
			if apierrors.IsConflict(err) {
				return err
			}
			return fmt.Errorf("updating %s: %w", secretRef(nn.Namespace, nn.Name), err)
		}
		written = sec.ResourceVersion
		return nil
	})
	return written, err
}

// keyChanged says whether the account's Secret <account>-ssh is no
// longer as the request's own write left it (written: the
// resourceVersion putManagedSecret returned): another request, or
// kubectl, wrote another key into it meanwhile, or deleted it. The
// account's patch reads it on every attempt and changes nothing when it
// did, so that the ssh-key annotation names the key the Secret holds:
// the request whose key landed last sets it.
func (s *Server) keyChanged(ctx context.Context, a *v1alpha1.MeshiAccount, written string) (bool, error) {
	nn := types.NamespacedName{Namespace: a.Namespace, Name: sshSecretName(a.Name)}
	var sec corev1.Secret
	if err := s.reader.Get(ctx, nn, &sec); err != nil {
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, fmt.Errorf("reading %s: %w", secretRef(nn.Namespace, nn.Name), err)
	}
	return sec.ResourceVersion != written, nil
}

// errKeyChanged is the answer (409) to a request whose key another
// write replaced before the account named it.
func errKeyChanged(a *v1alpha1.MeshiAccount) error {
	return errConflict("the SSH key of %s changed meanwhile; ask again", accountRef(a.Namespace, a.Name))
}

// deleteManagedSecret deletes a Secret the account no longer uses, when
// it is one the API made for it. Failures are logged only: the account
// owns the Secret, so it goes with the account at the latest.
func (s *Server) deleteManagedSecret(ctx context.Context, acct *v1alpha1.MeshiAccount, name string) {
	var sec corev1.Secret
	if err := s.reader.Get(ctx, types.NamespacedName{Namespace: acct.Namespace, Name: name}, &sec); err != nil {
		if !apierrors.IsNotFound(err) {
			s.opts.Log.Error(err, "reading a Secret the account no longer uses", "secret", acct.Namespace+"/"+name)
		}
		return
	}
	if !sshkey.ManagedSecret(&sec, acct) {
		return
	}
	if err := s.opts.Client.Delete(ctx, &sec, client.Preconditions{UID: &sec.UID}); err != nil && !apierrors.IsNotFound(err) {
		s.opts.Log.Error(err, "deleting a Secret the account no longer uses", "secret", acct.Namespace+"/"+name)
	}
}

func (s *Server) handleDeleteAccount(w http.ResponseWriter, r *http.Request) error {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	// Read first: what the API cannot read (a namespace meshi does not
	// watch) it does not delete.
	acct, err := s.getAccount(r.Context(), ns, name)
	if err != nil {
		return err
	}
	// The account's hosts go with it (the garbage collector deletes what
	// it owns), its archived hosts stay (they have no owner); a claimed or
	// held host cannot be deleted, so neither can its account, nor an
	// account one of whose hosts, archived ones included, has an operation
	// of several steps under way or requested: its cleanup needs the
	// account's credentials. The hosts are read from the cache, so a
	// request written at this moment can slip through.
	var hosts v1alpha1.MeshiHostList
	if err := s.opts.Client.List(r.Context(), &hosts, client.InNamespace(ns)); err != nil {
		return fmt.Errorf("listing the meshihosts of %s: %w", accountRef(ns, name), err)
	}
	var archived []*v1alpha1.MeshiHost
	for i := range hosts.Items {
		h := &hosts.Items[i]
		if h.Spec.AccountRef.Name != name {
			continue
		}
		if h.Spec.ConsumerRef != nil {
			return errConflict("%s is claimed by %s; %s cannot be deleted while one of its hosts is claimed", hostRef(ns, h.Name), claimedBy(h), accountRef(ns, name))
		}
		if v1alpha1.IsHeld(h) {
			return errConflict("%s cannot be deleted while one of its hosts is held: %s", accountRef(ns, name), v1alpha1.HeldRefusal(h, s.now()))
		}
		if action := stepsUnderWay(h); action != "" {
			return stepsRefusal(h, action)
		}
		if h.Spec.Archive != nil && slices.ContainsFunc(h.OwnerReferences, v1alpha1.IsAccountOwner) {
			archived = append(archived, h)
		}
	}
	ctx, cancel := writeContext(r)
	defer cancel()
	// An archived host still owned by the account (archived with kubectl
	// while the host controller had not run yet) is let go first.
	for _, h := range archived {
		if err := s.disownArchived(ctx, h); err != nil {
			return err
		}
	}
	opts := []client.DeleteOption{client.PropagationPolicy(metav1.DeletePropagationBackground)}
	if acct.UID != "" {
		opts = append(opts, client.Preconditions{UID: &acct.UID})
	}
	if err := s.opts.Client.Delete(ctx, acct, opts...); err != nil {
		if apierrors.IsNotFound(err) {
			return errNotFound("%s not found", accountRef(ns, name))
		}
		if apierrors.IsConflict(err) {
			return errConflict("%s was replaced meanwhile; try again", accountRef(ns, name))
		}
		return fmt.Errorf("deleting %s: %w", accountRef(ns, name), err)
	}
	s.opts.Log.Info("account deleted", "account", ns+"/"+name, "by", principalOf(r))
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// disownArchived removes an archived host's owner references to its
// account, so that deleting the account leaves the host.
func (s *Server) disownArchived(ctx context.Context, h *v1alpha1.MeshiHost) error {
	err := s.patchHostLocked(ctx, h.Namespace, h.Name, h.DeepCopy(), "metadata.ownerReferences", func(h *v1alpha1.MeshiHost) ([]map[string]any, error) {
		kept := slices.DeleteFunc(slices.Clone(h.OwnerReferences), v1alpha1.IsAccountOwner)
		switch {
		case h.Spec.Archive == nil || len(kept) == len(h.OwnerReferences):
			// restored meanwhile, or let go already
			return nil, nil
		case len(kept) == 0:
			return []map[string]any{{"op": "remove", "path": "/metadata/ownerReferences"}}, nil
		}
		return []map[string]any{{"op": "replace", "path": "/metadata/ownerReferences", "value": kept}}, nil
	})
	if ae, ok := err.(*apiError); ok && ae.Status == http.StatusNotFound {
		return nil // deleted meanwhile
	}
	return err
}

// newKeyRequest is the body of POST .../ssh-key, which may be left out.
type newKeyRequest struct {
	// Force makes a new key while servers wait in the rescue system, which go
	// on letting the old one in.
	Force bool `json:"force"`
}

// handleNewSSHKey makes a new key for an account and writes it into the
// account's Secret <account>-ssh (made, owned by the account, when it is
// not there), and points sshKeyRef at that Secret where it named none or
// a Secret of the account's own (which stays as it is). Servers that
// hold the key before keep it: meshi removes nothing from them. While servers
// wait in the rescue system, which go on letting that key in, the request has
// to say force.
func (s *Server) handleNewSSHKey(w http.ResponseWriter, r *http.Request) error {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	var in newKeyRequest
	if err := decodeOptionalBody(w, r, &in); err != nil {
		return err
	}
	acct, err := s.getAccount(r.Context(), ns, name)
	if err != nil {
		return err
	}
	if acct.Spec.Inspection == nil {
		return errInvalid("inspection: %s has no SSH settings (spec.inspection); turn SSH on first", accountRef(ns, name))
	}
	ctx, cancel := writeContext(r)
	defer cancel()
	if err := s.checkKeyInUse(ctx, acct); err != nil {
		return err
	}
	// a key that is made now, which no server lets in yet
	if err := s.checkOldKeyOpens(ctx, w, acct, "", in.Force); err != nil {
		return err
	}
	secret := sshSecretName(acct.Name)
	advice := sshKeyAdvice(acct, refName(acct.Spec.Inspection.SSHKeyRef))
	there, err := s.managedSecretThere(ctx, acct, secret, advice)
	if err != nil {
		return err
	}
	key, err := generateKey(ns, name)
	if err != nil {
		return err
	}
	change := "generated"
	if there {
		change = "rotated"
	}
	// Recorded before the writes, as for a patch.
	setAuditDetails(w, map[string]string{"sshKey": change})
	written, err := s.putManagedSecret(ctx, acct, sshSecret(ns, secret, name, key.private), advice)
	if err != nil {
		return err
	}
	// set as in a patch: an attempt that finds another key in the Secret
	// changes nothing
	var keyChanged bool
	var keyErr error
	patched, err := s.patchAccount(ctx, acct, func(a *v1alpha1.MeshiAccount) {
		keyChanged, keyErr = false, nil
		if a.Spec.Inspection == nil {
			// turned off meanwhile: nothing to point at the key
			return
		}
		if keyChanged, keyErr = s.keyChanged(ctx, a, written); keyChanged || keyErr != nil {
			return
		}
		a.Spec.Inspection.SSHKeyRef = &v1alpha1.SecretReference{Name: secret}
		setAnnotation(a, v1alpha1.AnnotationSSHKey, key.annotation())
	})
	if err != nil {
		return err
	}
	if patched.Spec.Inspection == nil {
		if !usesSecret(patched, secret) {
			s.deleteManagedSecret(ctx, patched, secret)
		}
		return errConflict("%s turned SSH off meanwhile; turn it on and ask again", accountRef(ns, name))
	}
	if keyErr != nil {
		return keyErr
	}
	if keyChanged {
		return errKeyChanged(patched)
	}
	s.opts.Log.Info("account SSH key "+change, "account", ns+"/"+name, "fingerprint", key.public.SHA256, "by", principalOf(r))
	out, err := s.accountWith(ctx, patched, func() *AccountSSH { return s.answerSSH(ctx, patched, key) })
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// syncRequest is the value of an account's sync-requested annotation that
// asks for a sync now.
func (s *Server) syncRequest() string { return s.now().UTC().Format(time.RFC3339Nano) }

func (s *Server) handleSyncAccount(w http.ResponseWriter, r *http.Request) error {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	if _, err := s.getAccount(r.Context(), ns, name); err != nil {
		return err
	}
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%q}}}`, v1alpha1.AnnotationSyncRequested, s.syncRequest())
	acct := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	ctx, cancel := writeContext(r)
	defer cancel()
	if err := s.opts.Client.Patch(ctx, acct, client.RawPatch(types.MergePatchType, patch)); err != nil {
		if apierrors.IsNotFound(err) {
			return errNotFound("%s not found", accountRef(ns, name))
		}
		return fmt.Errorf("asking %s for a sync: %w", accountRef(ns, name), err)
	}
	out, err := s.accountAnswer(ctx, acct)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, out)
	return nil
}
