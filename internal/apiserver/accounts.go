// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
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
	"github.com/ofzhur/meshi/internal/secrets"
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
}

// inspectionInput is an account's inspection settings in a request.
type inspectionInput struct {
	SSHPrivateKey  string `json:"sshPrivateKey"`
	ExistingSecret string `json:"existingSecret"`
	User           string `json:"user"`
	Port           int32  `json:"port"`
	Auto           bool   `json:"auto"`
}

// accountPatch is the body of PATCH /api/v1/accounts/{namespace}/{name}.
type accountPatch struct {
	Description  Optional[string]            `json:"description"`
	Paused       Optional[bool]              `json:"paused"`
	SyncInterval Optional[string]            `json:"syncInterval"`
	HostLabels   Optional[map[string]string] `json:"hostLabels"`
	Credentials  Optional[map[string]string] `json:"credentials"`
	Inspection   Optional[inspectionInput]   `json:"inspection"`
}

// credentialsSecretName is the name of the Secret the API makes for an
// account's credentials.
func credentialsSecretName(account string) string { return account + "-credentials" }

// sshSecretName is the name of the Secret the API makes for an account's
// SSH key.
func sshSecretName(account string) string { return account + "-ssh" }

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
	out := AccountList{Items: make([]Account, 0, len(list.Items))}
	for i := range list.Items {
		out.Items = append(out.Items, NewAccount(&list.Items[i], s.opts.DefaultSyncInterval))
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) handleGetAccount(w http.ResponseWriter, r *http.Request) error {
	a, err := s.getAccount(r.Context(), r.PathValue("namespace"), r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, NewAccount(a, s.opts.DefaultSyncInterval))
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

// checkInspection checks inspection settings. A patch may leave out the
// key when the account has one (keep is true).
func checkInspection(p *problems, in *inspectionInput, keep bool) {
	switch {
	case in.SSHPrivateKey != "" && in.ExistingSecret != "":
		p.add("inspection", "give sshPrivateKey or existingSecret, not both")
	case in.SSHPrivateKey != "":
		if _, err := ssh.ParsePrivateKey([]byte(in.SSHPrivateKey)); err != nil {
			var pme *ssh.PassphraseMissingError
			if errors.As(err, &pme) {
				p.add("inspection.sshPrivateKey", "is protected by a passphrase; meshi needs a key without one")
			} else {
				p.add("inspection.sshPrivateKey", "is not an SSH private key meshi can read: %v", err)
			}
		}
	case in.ExistingSecret != "":
		checkSecretName(p, "inspection.existingSecret", in.ExistingSecret)
	case !keep:
		p.add("inspection", "give sshPrivateKey (a private key in OpenSSH or PEM form) or existingSecret (a Secret holding it under %s)", v1alpha1.SSHPrivateKey)
	}
	if len(in.User) > maxInspectionUser || strings.IndexFunc(in.User, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		p.add("inspection.user", "%q is not a login name", in.User)
	}
	if in.Port < 0 || in.Port > 65535 {
		p.add("inspection.port", "must be between 1 and 65535, not %d", in.Port)
	}
}

// inspectionSpec is the spec of checked inspection settings using the
// key in Secret keyName.
func inspectionSpec(in *inspectionInput, keyName string) *v1alpha1.InspectionSpec {
	spec := &v1alpha1.InspectionSpec{SSHKeyRef: v1alpha1.SecretReference{Name: keyName}, User: in.User, Port: in.Port, Auto: in.Auto}
	if spec.User == "" {
		spec.User = defaultInspectionUser
	}
	if spec.Port == 0 {
		spec.Port = defaultInspectionPort
	}
	return spec
}

// managedLabels are the labels of a Secret the API makes for an account.
func managedLabels(account string) map[string]string {
	return map[string]string{v1alpha1.LabelManagedBy: v1alpha1.ManagedByMeshi, v1alpha1.LabelAccount: v1alpha1.LabelValue(account)}
}

// isManagedSecret says whether a Secret is one meshi made for the
// account, so that the API may replace or delete it: labeled managed-by
// meshi, with the account label naming this account, without meshi's
// system-secret label, and, when it has owners, owned by the account (its
// UID too, when the account has one). A Secret labeled for another
// account, or one without owners whose account label names another
// account, is not.
func isManagedSecret(sec *corev1.Secret, a *v1alpha1.MeshiAccount) bool {
	if sec.Labels[v1alpha1.LabelManagedBy] != v1alpha1.ManagedByMeshi || isSystemSecret(sec) {
		return false
	}
	if sec.Labels[v1alpha1.LabelAccount] != v1alpha1.LabelValue(a.Name) {
		return false
	}
	if len(sec.OwnerReferences) == 0 {
		return true
	}
	for _, ref := range sec.OwnerReferences {
		if ref.Kind == "MeshiAccount" && ref.Name == a.Name && (a.UID == "" || ref.UID == a.UID) {
			return true
		}
	}
	return false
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
// for itself. A Secret that is not there passes: the account controller
// reports it.
func (s *Server) checkAccountSecret(ctx context.Context, p *problems, field, ns, name string) error {
	var sec corev1.Secret
	if err := s.reader.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &sec); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("reading %s: %w", secretRef(ns, name), err)
	}
	if isSystemSecret(&sec) {
		p.add(field, "%s is a Secret meshi writes for itself (label %s); an account cannot use it", secretRef(ns, name), secrets.LabelSystemSecret)
	}
	return nil
}

// checkSystemNamespace adds a problem when a new account would be in
// meshi's own namespace while sign-in sessions are on: that namespace
// holds the users' credentials and the session keyring, and whoever
// writes accounts must not get near them. Accounts that are there already
// keep working (meshi logs a warning that names them).
func (s *Server) checkSystemNamespace(p *problems, ns string) {
	if sys := s.opts.SystemNamespace; sys != "" && ns == sys && s.site.Load().publicURL != "" {
		p.add("namespace", "%q is meshi's own namespace, which holds its sign-in data while sign-in sessions are on (publicURL); create the account in another namespace", ns)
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
	for _, msg := range validation.IsDNS1123Label(in.Namespace) {
		p.add("namespace", "%q is not a namespace name: %s", in.Namespace, msg)
	}
	if w := s.opts.WatchNamespaces; len(w) > 0 && !slices.Contains(w, in.Namespace) {
		p.add("namespace", "meshi does not watch namespace %q (it watches %s)", in.Namespace, strings.Join(w, ", "))
	}
	s.checkSystemNamespace(&p, in.Namespace)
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
		checkInspection(&p, in.Inspection, false)
	}
	if err := p.err(); err != nil {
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
		sec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: in.Namespace, Name: credName, Labels: managedLabels(in.Name)},
			Type:       corev1.SecretTypeOpaque,
			Data:       bytesMap(in.Credentials),
		}
		if err := createSecret(sec); err != nil {
			return err
		}
	}
	var inspection *v1alpha1.InspectionSpec
	if in.Inspection != nil {
		keyName := in.Inspection.ExistingSecret
		if in.Inspection.SSHPrivateKey != "" {
			keyName = sshSecretName(in.Name)
			sec := sshSecret(in.Namespace, keyName, in.Name, in.Inspection.SSHPrivateKey)
			if err := createSecret(sec); err != nil {
				cleanup()
				return err
			}
		}
		inspection = inspectionSpec(in.Inspection, keyName)
	}

	acct := &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: in.Namespace, Name: in.Name},
		Spec: v1alpha1.MeshiAccountSpec{
			Type:           v1alpha1.ProviderType(in.Type),
			CredentialsRef: v1alpha1.SecretReference{Name: credName},
			SyncInterval:   interval,
			Paused:         in.Paused,
			Description:    in.Description,
			HostLabels:     in.HostLabels,
			Inspection:     inspection,
		},
	}
	if err := s.opts.Client.Create(ctx, acct); err != nil {
		cleanup()
		if apierrors.IsAlreadyExists(err) {
			return errConflict("%s already exists", accountRef(in.Namespace, in.Name))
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
	writeJSON(w, http.StatusCreated, NewAccount(acct, s.opts.DefaultSyncInterval))
	return nil
}

// sshSecret is the Secret the API makes for an account's SSH key.
func sshSecret(ns, name, account, key string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: managedLabels(account)},
		Type:       corev1.SecretTypeSSHAuth,
		Data:       map[string][]byte{v1alpha1.SSHPrivateKey: []byte(key)},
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
		checkInspection(&p, &in.Inspection.Value, oldInspection != nil)
	}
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
	if in.Credentials.HasValue() {
		if err := s.rotateCredentials(ctx, acct, in.Credentials.Value); err != nil {
			return err
		}
	}
	var newInspection *v1alpha1.InspectionSpec
	var dropKey string // a key Secret the account no longer uses
	if in.Inspection.Set {
		if in.Inspection.HasValue() {
			ii := &in.Inspection.Value
			var keyName string
			switch {
			case ii.SSHPrivateKey != "":
				keyName = sshSecretName(acct.Name)
				if err := s.putSSHKey(ctx, acct, keyName, ii.SSHPrivateKey); err != nil {
					return err
				}
			case ii.ExistingSecret != "":
				keyName = ii.ExistingSecret
			default:
				keyName = oldInspection.SSHKeyRef.Name
			}
			newInspection = inspectionSpec(ii, keyName)
		}
		if oldInspection != nil && (newInspection == nil || newInspection.SSHKeyRef.Name != oldInspection.SSHKeyRef.Name) {
			dropKey = oldInspection.SSHKeyRef.Name
		}
	}

	patched, err := s.patchAccount(ctx, acct, func(a *v1alpha1.MeshiAccount) {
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
		if in.Inspection.Set {
			a.Spec.Inspection = newInspection
		}
	})
	if err != nil {
		return err
	}
	// Only the SSH key Secret the API makes goes: a managed Secret named
	// as the key Secret may be the account's credentials.
	if dropKey != "" && dropKey == sshSecretName(patched.Name) && dropKey != patched.Spec.CredentialsRef.Name {
		s.deleteManagedSecret(ctx, patched, dropKey)
	}
	writeJSON(w, http.StatusOK, NewAccount(patched, s.opts.DefaultSyncInterval))
	return nil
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

// rotateCredentials replaces the data of the account's managed
// credentials Secret. Hidden settings (url), which the API does not
// take, stay as whoever wrote the Secret set them.
func (s *Server) rotateCredentials(ctx context.Context, acct *v1alpha1.MeshiAccount, creds map[string]string) error {
	key := types.NamespacedName{Namespace: acct.Namespace, Name: acct.Spec.CredentialsRef.Name}
	t, _ := supportedType(string(acct.Spec.Type))
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		var sec corev1.Secret
		if err := s.reader.Get(ctx, key, &sec); err != nil {
			if apierrors.IsNotFound(err) {
				return errConflict("%s of %s is not there; meshi only replaces credentials it manages", secretRef(key.Namespace, key.Name), accountRef(acct.Namespace, acct.Name))
			}
			return fmt.Errorf("reading %s: %w", secretRef(key.Namespace, key.Name), err)
		}
		if !isManagedSecret(&sec, acct) {
			return errConflict("%s uses the existing %s, which meshi does not manage; change that Secret instead", accountRef(acct.Namespace, acct.Name), secretRef(key.Namespace, key.Name))
		}
		data := bytesMap(creds)
		for _, f := range t.Fields {
			if v, ok := sec.Data[f.Key]; ok && f.Hidden {
				data[f.Key] = v
			}
		}
		sec.Data = data
		sec.StringData = nil
		if err := s.opts.Client.Update(ctx, &sec); err != nil {
			if apierrors.IsConflict(err) {
				return err
			}
			return fmt.Errorf("updating %s: %w", secretRef(key.Namespace, key.Name), err)
		}
		s.opts.Log.Info("account credentials replaced", "account", acct.Namespace+"/"+acct.Name, "secret", sec.Name)
		return nil
	})
}

// putSSHKey writes the account's managed SSH key Secret, making it when
// it is not there.
func (s *Server) putSSHKey(ctx context.Context, acct *v1alpha1.MeshiAccount, name, key string) error {
	nn := types.NamespacedName{Namespace: acct.Namespace, Name: name}
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		var sec corev1.Secret
		err := s.reader.Get(ctx, nn, &sec)
		if apierrors.IsNotFound(err) {
			sec := sshSecret(acct.Namespace, name, acct.Name, key)
			if err := controllerutil.SetOwnerReference(acct, sec, s.opts.Client.Scheme()); err != nil {
				return fmt.Errorf("owning %s: %w", secretRef(nn.Namespace, nn.Name), err)
			}
			if err := s.opts.Client.Create(ctx, sec); err != nil {
				if apierrors.IsAlreadyExists(err) {
					return apierrors.NewConflict(corev1.Resource("secrets"), name, err)
				}
				return fmt.Errorf("creating %s: %w", secretRef(nn.Namespace, nn.Name), err)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading %s: %w", secretRef(nn.Namespace, nn.Name), err)
		}
		if !isManagedSecret(&sec, acct) {
			return errConflict("%s is there and meshi does not manage it; name it as the existing Secret, or delete it", secretRef(nn.Namespace, nn.Name))
		}
		sec.Data = map[string][]byte{v1alpha1.SSHPrivateKey: []byte(key)}
		sec.StringData = nil
		return s.opts.Client.Update(ctx, &sec)
	})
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
	if !isManagedSecret(&sec, acct) {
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
	// it owns), its archived hosts stay (they have no owner); a claimed
	// host cannot be deleted, so neither can its account.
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
	err := s.patchHostLocked(ctx, h.Namespace, h.Name, h.DeepCopy(), func(h *v1alpha1.MeshiHost) ([]map[string]any, error) {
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

func (s *Server) handleSyncAccount(w http.ResponseWriter, r *http.Request) error {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	if _, err := s.getAccount(r.Context(), ns, name); err != nil {
		return err
	}
	value := s.now().UTC().Format(time.RFC3339Nano)
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%q}}}`, v1alpha1.AnnotationSyncRequested, value)
	acct := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	ctx, cancel := writeContext(r)
	defer cancel()
	if err := s.opts.Client.Patch(ctx, acct, client.RawPatch(types.MergePatchType, patch)); err != nil {
		if apierrors.IsNotFound(err) {
			return errNotFound("%s not found", accountRef(ns, name))
		}
		return fmt.Errorf("asking %s for a sync: %w", accountRef(ns, name), err)
	}
	writeJSON(w, http.StatusAccepted, NewAccount(acct, s.opts.DefaultSyncInterval))
	return nil
}
