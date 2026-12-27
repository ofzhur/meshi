// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	authconfig "github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/kubernetes"
)

// The sign-in modes of --auth.
const (
	// authToken is today's dev server: the shared tokens only.
	authToken = "token"
	// authAll turns sign-in sessions on: fake identity providers, local
	// users, role bindings, and the shared tokens.
	authAll = "all"
	// authNone is auth mode none, for a test proxy in front that names
	// the person.
	authNone = "none"
)

// What --auth=all sets up.
const (
	// systemNamespace is meshi's own namespace: users, role bindings,
	// sessions and the sign-in Secrets.
	systemNamespace = "meshi-system"
	// bootstrapUser is local.bootstrap.username: meshi makes this user
	// with a one-time password.
	bootstrapUser = "admin"
	// maxSessionsPerUser is sessions.maxPerUser: high, so that repeated
	// test sign-ins of one user do not end each other's sessions.
	maxSessionsPerUser = 20
	// codeValidFor is sessions.codeValidFor, the most there is: the code of a
	// test sign-in counts for the whole run of the browser tests.
	codeValidFor = "1h"
	// failuresPerAddress is throttle.failuresPerAddress, the most there
	// is: every test signs in from 127.0.0.1, and the lockout tests fail
	// on purpose.
	failuresPerAddress = 1000

	// teamNamespace holds a second account, for bindings in one
	// namespace.
	teamNamespace = "team-b"
	teamAccount   = "cloud-team-b"
	// TeamCloudToken is the token of team-b's fake Cloud project.
	TeamCloudToken = "dev-team-b-cloud-token"
)

// browserProjects are the Playwright projects: each has its own local
// users, so that projects running at once share no lockout counter and
// no session limit.
var browserProjects = []string{"chromium", "firefox", "webkit"}

// devUser is a local user --auth=all makes, with a fixed password and
// a fixed TOTP seed.
type devUser struct {
	name        string
	displayName string
	password    string
	// temporary users have a temporary password and no TOTP yet: their
	// first sign-in enrols TOTP, shows the recovery codes and changes the
	// password.
	temporary bool
	// roles says what the dev server's role bindings give the user.
	roles string
}

// The local users' passwords. They follow the password policy (12
// characters, a letter and a digit, no part of the user name).
const (
	alicePassword     = "Orchard-lantern-2026"
	bobPassword       = "Harbor-violet-2026"
	oliviaPassword    = "Granite-meadow-2026"
	lockedPassword    = "Copper-willow-2026"
	temporaryPassword = "Temporary-cobalt-2026"
)

// The roles the dev server's bindings give, for the banner.
const (
	rolesAdmin    = "user-admin and admin in all namespaces"
	rolesViewer   = "viewer in all namespaces"
	rolesOperator = "operator in default, viewer in " + teamNamespace
)

// devUsers are the local users of --auth=all: alice, bob and olivia,
// then per Playwright project alice-<project> (as alice),
// locked-<project> (a viewer for the lockout test) and new-<project> (a
// temporary password, for the first sign-in).
func devUsers() []devUser {
	users := []devUser{
		{name: "alice", displayName: "Alice Example", password: alicePassword, roles: rolesAdmin},
		{name: "bob", displayName: "Bob Example", password: bobPassword, roles: rolesViewer},
		{name: "olivia", displayName: "Olivia Example", password: oliviaPassword, roles: rolesOperator},
	}
	for _, p := range browserProjects {
		users = append(users,
			devUser{name: "alice-" + p, displayName: "Alice Example (" + p + ")", password: alicePassword, roles: rolesAdmin},
			devUser{name: "locked-" + p, displayName: "Lockout Test (" + p + ")", password: lockedPassword, roles: rolesViewer},
			devUser{name: "new-" + p, displayName: "New User (" + p + ")", password: temporaryPassword, temporary: true, roles: rolesViewer},
		)
	}
	return users
}

// findDevUser returns the local user of that name.
func findDevUser(name string) (devUser, bool) {
	for _, u := range devUsers() {
		if u.name == name {
			return u, true
		}
	}
	return devUser{}, false
}

// totpSeed is a user's TOTP seed, the same in every run: the first
// totp.SeedSize bytes of SHA-256("meshi dev server totp\x00" + name).
func totpSeed(name string) []byte {
	sum := sha256.Sum256([]byte("meshi dev server totp\x00" + name))
	return sum[:totp.SeedSize]
}

// seedText is u's TOTP seed in base32, as authenticator apps take it;
// "" for a user without TOTP.
func (u devUser) seedText() string {
	if u.temporary {
		return ""
	}
	return totp.EncodeSeed(totpSeed(u.name))
}

// devBindings are the MeshiRoleBindings of the local users. They are
// made after the bootstrap user: a binding that gives user-admin makes
// the installation not fresh, and meshi would make no bootstrap user.
func devBindings() []*authv1alpha1.MeshiRoleBinding {
	users := func(names ...string) []authv1alpha1.Subject {
		out := make([]authv1alpha1.Subject, 0, len(names))
		for _, n := range names {
			out = append(out, authv1alpha1.Subject{Kind: authv1alpha1.SubjectUser, Name: n})
		}
		return out
	}
	admins := []string{"alice"}
	viewers := []string{"bob"}
	for _, p := range browserProjects {
		admins = append(admins, "alice-"+p)
		viewers = append(viewers, "locked-"+p, "new-"+p)
	}
	b := func(name, role, description string, namespaces []string, subjects []authv1alpha1.Subject) *authv1alpha1.MeshiRoleBinding {
		return &authv1alpha1.MeshiRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Namespace: systemNamespace, Name: name},
			Spec:       authv1alpha1.MeshiRoleBindingSpec{Role: role, Namespaces: namespaces, Subjects: subjects, Description: description},
		}
	}
	all := []string{authv1alpha1.AllNamespaces}
	return []*authv1alpha1.MeshiRoleBinding{
		b("dev-user-admins", authv1alpha1.RoleUserAdmin, "Local administrators of the dev server", all, users(admins...)),
		b("dev-admins", authv1alpha1.RoleAdmin, "Local administrators of the dev server", all, users(admins...)),
		b("dev-viewers", authv1alpha1.RoleViewer, "Local viewers of the dev server", all, users(viewers...)),
		b("dev-operators", authv1alpha1.RoleOperator, "An operator in one namespace", []string{namespace}, users("olivia")),
		b("dev-team-b-viewers", authv1alpha1.RoleViewer, "A viewer in another namespace", []string{teamNamespace}, users("olivia")),
	}
}

// authYAML renders auth.yaml of --auth=all: publicURL, the fakes, local
// users with the bootstrap user, and the bindings of the providers'
// people. The bindings of local users are MeshiRoleBindings (devBindings),
// which the administration pages can change. terminals turns terminals on hosts
// on. They wait for a key as long as the sessions of --auth-idle-timeout, or their
// minimum: a terminal that waits longer keeps its session as long.
func authYAML(publicURL string, idps []*fakeIDP, terminals bool, idle time.Duration) ([]byte, error) {
	providers := make([]any, 0, len(idps))
	var admins, viewers []any
	for _, p := range idps {
		providers = append(providers, p.config)
		admins = append(admins, p.admins)
		viewers = append(viewers, p.viewers)
	}
	all := []string{authv1alpha1.AllNamespaces}
	doc := map[string]any{
		"apiVersion": authconfig.APIVersion,
		"kind":       authconfig.Kind,
		"publicURL":  publicURL,
		"sessions":   map[string]any{"maxPerUser": maxSessionsPerUser, "codeValidFor": codeValidFor},
		"throttle":   map[string]any{"failuresPerAddress": failuresPerAddress},
		"local": map[string]any{
			"enabled":   true,
			"bootstrap": map[string]any{"username": bootstrapUser},
		},
		"identityProviders": providers,
		"roleBindings": []any{
			map[string]any{"name": "provider-admins", "role": authv1alpha1.RoleAdmin, "namespaces": all, "subjects": admins,
				"description": "The fake providers' administrators"},
			map[string]any{"name": "provider-viewers", "role": authv1alpha1.RoleViewer, "namespaces": all, "subjects": viewers,
				"description": "The fake providers' viewers"},
		},
	}
	if terminals {
		t := map[string]any{"enabled": true}
		if idle > 0 {
			t["idleTimeout"] = max(idle, time.Minute).String()
		}
		doc["terminal"] = t
	}
	b, err := yaml.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("rendering auth.yaml: %w", err)
	}
	head := "# auth.yaml of the dev server (--auth=all). meshi reads it again every\n" +
		"# 10 seconds: change a setting here to try it.\n"
	return append([]byte(head), b...), nil
}

// writeAuthYAML writes auth.yaml into dir and checks that meshi takes
// it.
func writeAuthYAML(dir, publicURL string, idps []*fakeIDP, terminals bool, idle time.Duration) (string, error) {
	data, err := authYAML(publicURL, idps, terminals, idle)
	if err != nil {
		return "", err
	}
	if _, err := authconfig.Parse(data); err != nil {
		return "", fmt.Errorf("the dev server's auth.yaml is not valid: %w", err)
	}
	path := filepath.Join(dir, "auth.yaml")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", fmt.Errorf("writing %s: %w", path, err)
	}
	return path, nil
}

// teamServers are team-b's fake Cloud project.
func teamServers() []fakehetzner.CloudServer {
	created := time.Date(2026, time.November, 2, 9, 30, 0, 0, time.UTC)
	return []fakehetzner.CloudServer{
		{ID: 52000001, Name: "team-b-app-1", Type: "cx22", Location: "fsn1", IPv4: "198.51.100.41", IPv6Net: "2001:db8:c2:1::/64",
			Labels: map[string]string{"team": "b", "role": "app"}, Image: "ubuntu-24.04", Created: created},
		{ID: 52000002, Name: "team-b-db-1", Type: "cpx31", Location: "nbg1", IPv4: "198.51.100.42", IPv6Net: "2001:db8:c2:2::/64",
			Labels: map[string]string{"team": "b", "role": "db"}, Image: "debian-12", Created: created},
	}
}

// prepareAuth makes what meshi reads at start with --auth=all: its
// namespace with the providers' client secrets, and team-b's namespace
// with an account of its own fake Cloud project.
func prepareAuth(ctx context.Context, c client.Client, idps []*fakeIDP, teamCloudURL string) error {
	for _, ns := range []string{systemNamespace, teamNamespace} {
		if err := createNamespace(ctx, c, ns); err != nil {
			return err
		}
	}
	for _, p := range idps {
		sec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: systemNamespace, Name: p.secretName()},
			Type:       corev1.SecretTypeOpaque,
			StringData: map[string]string{clientSecretKey: p.clientSecret},
		}
		if err := c.Create(ctx, sec); err != nil {
			return fmt.Errorf("creating the client secret of provider %s: %w", p.id, err)
		}
	}
	secretName := teamAccount + "-credentials"
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: teamNamespace, Name: secretName},
		Type:       corev1.SecretTypeOpaque,
		StringData: map[string]string{"token": TeamCloudToken, "url": teamCloudURL},
	}
	if err := c.Create(ctx, sec); err != nil {
		return fmt.Errorf("creating secret %s/%s: %w", teamNamespace, secretName, err)
	}
	acct := &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: teamNamespace, Name: teamAccount},
		Spec: v1alpha1.MeshiAccountSpec{
			Type: v1alpha1.ProviderHetznerCloud, SyncInterval: &metav1.Duration{Duration: syncInterval},
			Description:    "Team B's project of the fake Cloud API (dev server)",
			HostLabels:     map[string]string{"pool": "cloud"},
			CredentialsRef: v1alpha1.SecretReference{Name: secretName},
			Acquisition:    answered(false),
		},
	}
	if err := c.Create(ctx, acct); err != nil {
		return fmt.Errorf("creating account %s/%s: %w", teamNamespace, teamAccount, err)
	}
	return nil
}

// bootstrap is the bootstrap user's one-time password, as meshi wrote
// it.
type bootstrap struct {
	password  string
	expiresAt string
}

// seedAuth waits until meshi at base has turned sign-in sessions on at publicURL
// and made the bootstrap user, then makes the local users and their role
// bindings.
func seedAuth(ctx context.Context, c client.Client, base, publicURL string, done <-chan error, log logr.Logger) (*bootstrap, error) {
	if err := waitSessions(ctx, base, publicURL, done); err != nil {
		return nil, err
	}
	boot, err := waitBootstrap(ctx, c, done)
	if err != nil {
		return nil, err
	}
	store, err := kubernetes.New(kubernetes.Options{Reader: c, Writer: c, SystemNamespace: systemNamespace, Log: log})
	if err != nil {
		return nil, err
	}
	hasher, err := password.NewHasher(password.Options{})
	if err != nil {
		return nil, err
	}
	now := time.Now().Truncate(time.Second)
	for _, u := range devUsers() {
		if err := seedUser(ctx, c, store, hasher, u, now); err != nil {
			return nil, err
		}
	}
	for _, b := range devBindings() {
		if err := c.Create(ctx, b); err != nil {
			return nil, fmt.Errorf("creating role binding %s: %w", b.Name, err)
		}
	}
	return boot, nil
}

// seedUser makes the local user u, as meshi keeps one: the MeshiUser,
// its credentials Secret (password hash and TOTP seed) and its status.
func seedUser(ctx context.Context, c client.Client, store secrets.Store, h *password.Hasher, u devUser, now time.Time) error {
	obj := &authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{Namespace: systemNamespace, Name: u.name, Finalizers: []string{authv1alpha1.FinalizerCredentials}},
		Spec:       authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal, DisplayName: u.displayName},
	}
	if err := c.Create(ctx, obj); err != nil {
		return fmt.Errorf("creating user %s: %w", u.name, err)
	}
	hash, err := h.Hash(ctx, u.password)
	if err != nil {
		return fmt.Errorf("hashing the password of user %s: %w", u.name, err)
	}
	data := map[string][]byte{password.Key: []byte(hash)}
	if s := u.seedText(); s != "" {
		data[totp.Key] = []byte(s)
	}
	ref := secrets.SystemManagedRef(secrets.Kubernetes, secrets.UserItem(obj.UID))
	if _, err := store.Create(ctx, ref, data, secrets.UserOwner(systemNamespace, obj.Name, obj.UID)); err != nil {
		return fmt.Errorf("writing the credentials of user %s: %w", u.name, err)
	}
	at := metav1.NewTime(now)
	// meshi's controller of the users' credentials may write the state
	// in between: read again on a conflict.
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur authv1alpha1.MeshiUser
		if err := c.Get(ctx, client.ObjectKeyFromObject(obj), &cur); err != nil {
			return err
		}
		cur.Status.Password = &authv1alpha1.PasswordStatus{ChangedAt: &at}
		cur.Status.State = authv1alpha1.UserActive
		if u.temporary {
			expires := metav1.NewTime(now.Add(authconfig.DefaultTemporaryLifetime))
			cur.Status.Password.ExpiresAt = &expires
			cur.Status.Password.MustChange = true
			cur.Status.State = authv1alpha1.UserPendingPasswordChange
		} else {
			cur.Status.MFA = &authv1alpha1.MFAStatus{TOTP: true, EnrolledAt: &at}
		}
		return c.Status().Update(ctx, &cur)
	})
	if err != nil {
		return fmt.Errorf("writing the status of user %s: %w", u.name, err)
	}
	return nil
}

// sessionsWait bounds the waits for meshi's sign-in sessions and its
// bootstrap user.
const sessionsWait = 2 * time.Minute

// waitSessions waits until GET /api/v1/auth/methods says that sign-in
// sessions are on. It asks meshi itself, by the name of publicURL: they are
// nowhere else, and what is between the two may not be there yet.
func waitSessions(ctx context.Context, base, publicURL string, done <-chan error) error {
	u, err := url.Parse(publicURL)
	if err != nil {
		return fmt.Errorf("--public-url: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/auth/methods", nil)
	if err != nil {
		return err
	}
	req.Host = u.Host
	hc := &http.Client{Timeout: 5 * time.Second}
	return poll(ctx, done, "meshi did not turn sign-in sessions on (see its log)", func() (bool, error) {
		resp, err := hc.Do(req)
		if err != nil {
			return false, nil
		}
		defer resp.Body.Close()
		var m struct {
			Sessions bool `json:"sessions"`
		}
		if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&m) != nil {
			return false, nil
		}
		return m.Sessions, nil
	})
}

// waitBootstrap waits for the Secret in which meshi puts the bootstrap
// user's one-time password, and reads it.
func waitBootstrap(ctx context.Context, c client.Client, done <-chan error) (*bootstrap, error) {
	var sec corev1.Secret
	key := client.ObjectKey{Namespace: systemNamespace, Name: secrets.KubernetesSecretName(secrets.ItemBootstrap)}
	err := poll(ctx, done, "meshi made no bootstrap user (see its log)", func() (bool, error) {
		err := c.Get(ctx, key, &sec)
		switch {
		case apierrors.IsNotFound(err):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("reading secret %s/%s: %w", key.Namespace, key.Name, err)
		}
		return len(sec.Data[local.KeyPassword]) > 0, nil
	})
	if err != nil {
		return nil, err
	}
	return &bootstrap{password: string(sec.Data[local.KeyPassword]), expiresAt: string(sec.Data[local.KeyExpiresAt])}, nil
}

// poll calls ok until it is true, fails, meshi stops or sessionsWait
// passes (an error saying what).
func poll(ctx context.Context, done <-chan error, what string, ok func() (bool, error)) error {
	deadline := time.Now().Add(sessionsWait)
	for {
		yes, err := ok()
		switch {
		case err != nil:
			return err
		case yes:
			return nil
		case time.Now().After(deadline):
			return fmt.Errorf("%s within %s", what, sessionsWait)
		}
		select {
		case err := <-done:
			if err == nil {
				err = errors.New("it returned")
			}
			return fmt.Errorf("meshi stopped: %w", err)
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// defaultPublicURL is publicURL for meshi on address:port: plain http on
// a loopback address.
func defaultPublicURL(address string, port int) (string, error) {
	host := address
	switch address {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	case "127.0.0.1", "localhost", "::1":
	default:
		return "", fmt.Errorf("--auth=%s on --address %s needs --public-url: plain http works only on localhost, 127.0.0.1 or [::1]", authAll, address)
	}
	u := url.URL{Scheme: "http", Host: net.JoinHostPort(host, strconv.Itoa(port))}
	return u.String(), nil
}

// printAuthBanner prints how to sign in with each method of --auth=all.
func printAuthBanner(w io.Writer, cfg config, boot *bootstrap, idps []*fakeIDP, authFile string, st *store) {
	fmt.Fprintf(w, `
Sign-in sessions are on at %s, and at localhost, 127.0.0.1 and
[::1] with the same port where that is one of them; other hosts get the
shared tokens.
Open it and sign in:

  Shared token     the admin or viewer token above, unless off: a session of token:admin or token:viewer
  Bootstrap user   %s, one-time password %s (until %s);
                   the first sign-in changes it and enrols TOTP

  Local users      password, then the code of the TOTP seed (go run ./hack/devserver totp <user>)
`, cfg.publicURL, bootstrapUser, boot.password, boot.expiresAt)
	for _, u := range devUsers() {
		seed := u.seedText()
		if seed == "" {
			seed = "(none yet)"
		}
		fmt.Fprintf(w, "    %-16s %-22s %-32s  %s\n", u.name, u.password, seed, u.roles)
	}
	fmt.Fprintf(w, `    The users of a Playwright project end in -%s: new-* have a temporary
    password, and their first sign-in enrols TOTP, shows the recovery codes
    and changes the password; locked-* are for the lockout test.

  Identity providers: fakes on %s; their page asks which person signs in.
`, strings.Join(browserProjects, ", -"), otherLoopback(cfg.publicURL))
	for _, p := range idps {
		fmt.Fprintf(w, "    %-9s %s: %s\n", p.id, p.kind, p.url)
		fmt.Fprintf(w, "              %s\n", p.people)
	}
	idle := "15m (auth.yaml's default)"
	if cfg.idleTimeout > 0 {
		idle = cfg.idleTimeout.String() + " (--auth-idle-timeout)"
	}
	fmt.Fprintf(w, `
  auth.yaml        %s
  idle limit       %s
  team-b           account %s, its own fake Cloud project (token %s)
`, authFile, idle, teamAccount, TeamCloudToken)
	if st.kubeconfig != "" {
		fmt.Fprintf(w, "  kubectl          kubectl --kubeconfig %s -n %s get meshiusers,meshirolebindings,meshisessions\n", st.kubeconfig, systemNamespace)
	} else {
		fmt.Fprintln(w, "  users, bindings  sign in as alice, and open Administration")
	}
}
