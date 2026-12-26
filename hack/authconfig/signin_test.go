// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/yaml"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/testenv"
)

// These tests install, upgrade, roll back and remove the chart with helm
// against a kube-apiserver, as api.auth.signIn asks the cluster what is
// there. No meshi runs: what a release makes says how people sign in to it.

const (
	signInAnnotation = "auth.meshi.zhurko.de/sign-in"
	portForward      = "http://localhost:8080"
)

// chartBeforeVariable names the chart of a release to upgrade from, such as
// that of v0.1.0-rc.5, in place of the one that chartBefore makes.
const chartBeforeVariable = "MESHI_CHART_BEFORE"

// signIn is how people sign in to a release, read from its objects.
type signIn struct {
	// Mark is the annotation of the Deployment, and ConfigMark that of the
	// ConfigMap with auth.yaml.
	Mark, ConfigMark string
	// Address and Local are publicURL and local.enabled of auth.yaml, and
	// NoCode is a local user without a second factor.
	Address       string
	Local, NoCode bool
	// Own is a mounted ConfigMap that is not the chart's.
	Own string
	// Tokens says whether meshi accepts the shared tokens, those of the
	// Secret TokensOf; Token is the admin's of the chart's own.
	Tokens   bool
	TokensOf string
	Token    string
	// None is --auth-mode=none.
	None bool
}

// people is a new release: local users with an app code and no token.
func people(address string) signIn {
	return signIn{Mark: "two-factor", ConfigMark: "two-factor", Address: address, Local: true}
}

// cluster is a kube-apiserver, and helm with every right in it.
type cluster struct {
	env    *testenv.Environment
	client client.Client
	helm   string
	vars   []string
	// brings says that a release brings the CRDs; without it they are there.
	brings bool
	number atomic.Int32
}

func newCluster(t *testing.T, brings bool) *cluster {
	t.Helper()
	testenv.KubernetesOnly(t, "Helm releases")
	testenv.Need(t)
	ctrllog.SetLogger(logr.Discard())
	c := &cluster{env: &testenv.Environment{Scheme: runtime.NewScheme()}, helm: helmBinary(t), brings: brings}
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, authv1alpha1.AddToScheme} {
		if err := add(c.env.Scheme); err != nil {
			t.Fatal(err)
		}
	}
	if !brings {
		c.env.CRDDirectoryPaths = []string{filepath.Join(chartDir, "files", "crds")}
		c.env.ErrorIfCRDPathMissing = true
	}
	t.Cleanup(func() {
		if err := c.env.Stop(); err != nil {
			t.Error(err)
		}
	})
	cfg, err := c.env.Start()
	if err != nil {
		t.Fatal(err)
	}
	if c.client, err = client.New(cfg, client.Options{Scheme: c.env.Scheme}); err != nil {
		t.Fatal(err)
	}
	c.vars = helmVars(t, cfg)
	// Those that the value sets of charts/meshi/ci watch.
	for _, name := range []string{"infra", "team-a"} {
		if err := c.client.Create(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// helmVars is the environment of a helm that talks to the API server of cfg
// and writes nothing outside the test's directory.
func helmVars(t *testing.T, cfg *rest.Config) []string {
	t.Helper()
	dir := t.TempDir()
	config := clientcmdapi.NewConfig()
	config.Clusters["test"] = &clientcmdapi.Cluster{Server: cfg.Host, CertificateAuthorityData: cfg.CAData}
	config.AuthInfos["test"] = &clientcmdapi.AuthInfo{
		ClientCertificateData: cfg.CertData, ClientKeyData: cfg.KeyData, Token: cfg.BearerToken,
		Username: cfg.Username, Password: cfg.Password,
	}
	config.Contexts["test"] = &clientcmdapi.Context{Cluster: "test", AuthInfo: "test"}
	config.CurrentContext = "test"
	file := filepath.Join(dir, "kubeconfig")
	if err := clientcmd.WriteToFile(*config, file); err != nil {
		t.Fatal(err)
	}
	return append(os.Environ(), "KUBECONFIG="+file, "KUBECACHEDIR="+filepath.Join(dir, "kube"),
		"HELM_CACHE_HOME="+filepath.Join(dir, "cache"), "HELM_CONFIG_HOME="+filepath.Join(dir, "config"),
		"HELM_DATA_HOME="+filepath.Join(dir, "data"))
}

// release is a Helm release in a namespace of its own.
type release struct {
	*cluster
	t        *testing.T
	name, ns string
}

// release is a release that is not installed yet. Its name is new, as the
// chart's ClusterRoles carry it.
func (c *cluster) release(t *testing.T) *release {
	t.Helper()
	n := c.number.Add(1)
	r := &release{cluster: c, t: t, name: fmt.Sprintf("meshi-%d", n), ns: fmt.Sprintf("system-%d", n)}
	if err := c.client.Create(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: r.ns}}); err != nil {
		t.Fatal(err)
	}
	return r
}

// try runs helm in the release's namespace.
func (r *release) try(vars []string, args ...string) (string, error) {
	r.t.Helper()
	args = append(args, "-n", r.ns)
	if !r.brings && slices.Contains([]string{"install", "upgrade", "template"}, args[0]) {
		args = append(args, "--set", "crds.install=false")
	}
	cmd := exec.Command(r.helm, args...)
	cmd.Env = vars
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("helm %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	return string(out), nil
}

func (r *release) run(args ...string) string {
	r.t.Helper()
	out, err := r.try(r.vars, args...)
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *release) install(chart string, args ...string) string {
	r.t.Helper()
	return r.run(append([]string{"install", r.name, chart}, args...)...)
}

func (r *release) upgrade(args ...string) string {
	r.t.Helper()
	return r.run(append([]string{"upgrade", r.name, chartDir}, args...)...)
}

// fails is an install or upgrade that Kubernetes stops: annotations whose
// key is none, on the pods for the Deployment and on the ServiceAccount.
func (r *release) fails(command, where string, args ...string) {
	r.t.Helper()
	bad := map[string]string{
		"at the Deployment":     `podAnnotations={"no key":"x"}`,
		"at the ServiceAccount": `serviceAccount.annotations={"no key":"x"}`,
	}[where]
	_, err := r.try(r.vars, append([]string{command, r.name, chartDir, "--set-json", bad}, args...)...)
	if err == nil {
		r.t.Fatalf("helm %s did not fail %s", command, where)
	}
	if !strings.Contains(err.Error(), "no key") {
		r.t.Fatalf("helm %s failed otherwise than %s: %v", command, where, err)
	}
}

// get reads an object of the release's namespace; false when it is not there.
func (r *release) get(name string, into client.Object) bool {
	r.t.Helper()
	err := r.client.Get(r.t.Context(), client.ObjectKey{Namespace: r.ns, Name: name}, into)
	if err != nil && !apierrors.IsNotFound(err) {
		r.t.Fatal(err)
	}
	return err == nil
}

// live is how people sign in to the release as the cluster has it.
func (r *release) live() signIn {
	r.t.Helper()
	d, cm, s := &appsv1.Deployment{}, &corev1.ConfigMap{}, &corev1.Secret{}
	if !r.get(r.name, d) {
		r.t.Fatalf("no Deployment %s", r.name)
	}
	if !r.get(r.name+"-auth", cm) {
		cm = nil
	}
	if !r.get(r.name+"-api-tokens", s) {
		s = nil
	}
	return readSignIn(r.t, r.name, d, cm, s)
}

// want fails the test unless the release signs people in like want.
func (r *release) want(what string, want signIn) {
	r.t.Helper()
	if got := r.live(); got != want {
		r.t.Fatalf("%s:\n  got  %+v\n  want %+v", what, got, want)
	}
}

// readSignIn reads a signIn from the objects of the release name; cm and s
// may be missing.
func readSignIn(t *testing.T, name string, d *appsv1.Deployment, cm *corev1.ConfigMap, s *corev1.Secret) signIn {
	t.Helper()
	out := signIn{Mark: d.Annotations[signInAnnotation]}
	pod := d.Spec.Template.Spec
	config := false
	for _, arg := range pod.Containers[0].Args {
		switch {
		case arg == "--tokens-dir=/etc/meshi/tokens":
			out.Tokens = true
		case arg == "--auth-mode=none":
			out.None = true
		case arg == "--auth-config=/etc/meshi/auth/auth.yaml":
			config = true
		}
	}
	for _, v := range pod.Volumes {
		if v.Secret != nil && v.Name == "api-tokens" {
			out.TokensOf = v.Secret.SecretName
		}
		if v.ConfigMap != nil && v.Name == "auth-config" && v.ConfigMap.Name != name+"-auth" {
			out.Own = v.ConfigMap.Name
		}
	}
	if !config {
		cm = nil // an upgrade that failed may leave one behind, which no pod reads
	} else if cm == nil && out.Own == "" {
		t.Fatal("--auth-config is set, and no ConfigMap is there")
	}
	if out.Tokens != (out.TokensOf != "") {
		t.Fatalf("--tokens-dir says %t, and the volume holds the Secret %q", out.Tokens, out.TokensOf)
	}
	if s != nil {
		out.Token = string(s.Data["admin"])
	}
	if cm == nil {
		return out
	}
	out.ConfigMark = cm.Annotations[signInAnnotation]
	var file struct {
		PublicURL string `json:"publicURL"`
		Local     struct {
			Enabled bool `json:"enabled"`
			MFA     struct {
				Required bool `json:"required"`
			} `json:"mfa"`
			Password struct {
				MinLength int `json:"minLength"`
			} `json:"password"`
			Bootstrap struct {
				Username string `json:"username"`
			} `json:"bootstrap"`
		} `json:"local"`
	}
	if err := yaml.Unmarshal([]byte(cm.Data[Key]), &file); err != nil {
		t.Fatal(err)
	}
	out.Address, out.Local = file.PublicURL, file.Local.Enabled
	out.NoCode = file.Local.Enabled && !file.Local.MFA.Required
	if out.Mark == "two-factor" && file.Local.Bootstrap.Username == "" {
		t.Fatal("a release for people names no first administrator: nobody could sign in")
	}
	if out.NoCode && file.Local.Password.MinLength < 15 {
		t.Fatalf("passwords are the only factor and may have %d characters", file.Local.Password.MinLength)
	}
	return out
}

// rendered is how people sign in to what helm printed.
func (r *release) rendered(out string) signIn {
	r.t.Helper()
	var (
		d  *appsv1.Deployment
		cm *corev1.ConfigMap
		s  *corev1.Secret
	)
	out, _, _ = strings.Cut(out, "\nNOTES:\n")
	for _, doc := range strings.Split(out, "\n---\n") {
		var head metav1.PartialObjectMetadata
		if err := yaml.Unmarshal([]byte(doc), &head); err != nil {
			continue
		}
		var into any
		switch {
		case head.Kind == "Deployment":
			d = &appsv1.Deployment{}
			into = d
		case head.Kind == "ConfigMap" && head.Name == r.name+"-auth":
			cm = &corev1.ConfigMap{}
			into = cm
		case head.Kind == "Secret" && head.Name == r.name+"-api-tokens":
			s = &corev1.Secret{}
			into = s
		default:
			continue
		}
		if err := yaml.Unmarshal([]byte(doc), into); err != nil {
			r.t.Fatal(err)
		}
	}
	if d == nil {
		r.t.Fatalf("helm rendered no Deployment:\n%s", out)
	}
	return readSignIn(r.t, r.name, d, cm, s)
}

// tokensChecksum is the pods' annotation with the checksum of the tokens. An
// install makes the tokens once for the Secret and once for the checksum, so
// the first upgrade changes it.
var tokensChecksum = regexp.MustCompile(`(?m)^ +checksum/tokens: [0-9a-f]{64}\n`)

// manifest is what the release's latest revision made, without that checksum.
func (r *release) manifest() string {
	r.t.Helper()
	return tokensChecksum.ReplaceAllString(r.run("get", "manifest", r.name), "")
}

// deleteDeployment is somebody who deletes the Deployment to have an upgrade
// make it anew.
func (r *release) deleteDeployment() {
	r.t.Helper()
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: r.name, Namespace: r.ns}}
	if err := r.client.Delete(r.t.Context(), d); err != nil {
		r.t.Fatal(err)
	}
}

func (r *release) addUser(name string) {
	r.t.Helper()
	u := &authv1alpha1.MeshiUser{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: r.ns}}
	u.Spec.Type = authv1alpha1.UserLocal
	if err := r.client.Create(r.t.Context(), u); err != nil {
		r.t.Fatal(err)
	}
}

// says fails the test unless notes, whose lines helm wrapped, say each text.
func says(t *testing.T, notes string, texts ...string) {
	t.Helper()
	flat := strings.Join(strings.Fields(notes), " ")
	for _, text := range texts {
		if !strings.Contains(flat, text) {
			t.Fatalf("NOTES do not say %q:\n%s", text, notes)
		}
	}
}

// reaches waits for rights that were just given.
func reaches(t *testing.T, check func() error) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("the installer's rights do not reach the API server in 30 seconds: %v", err)
		}
	}
}

// chartBefore is the chart of a release from before api.auth.signIn: it has
// no such value, marks nothing, accepts the shared tokens, and has the values
// of that time, which helm upgrade --reuse-values brings back.
func chartBefore(t *testing.T) (dir string, same bool) {
	t.Helper()
	if dir := os.Getenv(chartBeforeVariable); dir != "" {
		return dir, false
	}
	dir = filepath.Join(t.TempDir(), "meshi")
	if err := os.CopyFS(dir, os.DirFS(chartDir)); err != nil {
		t.Fatal(err)
	}
	for file, changes := range map[string][][2]string{
		"templates/_signin.tpl": {
			{`{{- $signIn := default "" $a.signIn }}`, `{{- $signIn := "token" }}`},
			{`{{- $mark := $signIn }}`, `{{- $mark := "" }}`},
			{`{{- $running := include "meshi.signInMark" $deployment }}`, `{{- $running := "" }}`},
		},
		"values.yaml":        {{"    signIn: \"\"\n", ""}, {"      enabled: \"\"\n", "      enabled: true\n"}},
		"values.schema.json": {{`"signIn": { "enum": ["", "two-factor", "password", "token"] },`, ""}},
	} {
		raw, err := fs.ReadFile(os.DirFS(dir), file)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, c := range changes {
			if strings.Count(text, c[0]) != 1 {
				t.Fatalf("%s has %q %d times, want once: the chart of before cannot be made", file, c[0], strings.Count(text, c[0]))
			}
			text = strings.Replace(text, c[0], c[1], 1)
		}
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, true
}

// TestNewReleaseBringsTheKinds: the whole way of a new release in a cluster
// that does not know meshi's kinds.
func TestNewReleaseBringsTheKinds(t *testing.T) {
	c := newCluster(t, true)
	r := c.release(t)

	notes := r.install(chartDir)
	r.want("a new release", people(portForward))
	says(t, notes, "makes the first administrator admin.",
		"kubectl -n "+r.ns+" get secret meshi-auth-bootstrap -o jsonpath='{.data.password}' | base64 -d; echo",
		"Open "+portForward+"/ through a port-forward",
		"kubectl -n "+r.ns+" port-forward svc/"+r.name+" 8080:80",
		"No shared token is accepted.")

	first := r.manifest()
	r.upgrade()
	r.want("an upgrade", people(portForward))
	if got := r.manifest(); got != first {
		t.Fatalf("an upgrade without a change made other objects:\n%s", got)
	}

	// helm uninstall keeps the CRDs, and with them the people.
	r.run("uninstall", r.name)
	r.install(chartDir)
	r.want("installed again, without people", people(portForward))
	r.addUser("admin")
	r.upgrade()
	r.want("an upgrade with people", people(portForward))
	r.run("uninstall", r.name)
	notes = r.install(chartDir)
	got := r.live()
	r.want("installed again over people", signIn{Tokens: true, TokensOf: r.name + "-api-tokens", Token: got.Token})
	if len(got.Token) < 32 {
		t.Fatalf("the admin token has %d characters", len(got.Token))
	}
	says(t, notes, "No second factor", "Users of an earlier release are in "+r.ns, "api.auth.signIn: two-factor")
	r.upgrade()
	r.want("an upgrade of it", got)
	r.run("uninstall", r.name)
	r.install(chartDir, "--set", "api.auth.signIn=two-factor")
	r.want("installed again over people, with the value", people(portForward))
}

// TestSignIn has the chart's choice in one cluster that knows meshi's kinds.
func TestSignIn(t *testing.T) {
	c := newCluster(t, false)
	before, same := chartBefore(t)

	// keeps is that no upgrade which says nothing of sign-in changes it.
	keeps := func(r *release, want signIn) {
		r.t.Helper()
		for _, args := range [][]string{
			{"--reset-then-reuse-values"},
			{"--reuse-values"},
			{"--install", "--reset-then-reuse-values"},
			{"--reset-then-reuse-values", "--set", "replicaCount=2"},
		} {
			r.upgrade(args...)
			r.want("helm upgrade "+strings.Join(args, " "), want)
		}
	}

	t.Run("a new release keeps to people", func(t *testing.T) {
		t.Parallel()
		r := c.release(t)
		r.run("upgrade", "--install", r.name, chartDir)
		r.want("helm upgrade --install of a new release", people(portForward))
		keeps(r, people(portForward))
		r.run("rollback", r.name, "1")
		r.want("helm rollback", people(portForward))
		r.upgrade()
		r.want("an upgrade after a rollback", people(portForward))
		// A look at what an upgrade would do says the same.
		for _, args := range [][]string{{"template", r.name, chartDir, "--dry-run=server"}, {"upgrade", r.name, chartDir, "--dry-run=server"}} {
			if got := r.rendered(r.run(args...)); got != people(portForward) {
				t.Fatalf("helm %s: %+v", args[0], got)
			}
		}
	})

	t.Run("each way of signing in stays", func(t *testing.T) {
		t.Parallel()
		r := c.release(t)
		password := signIn{Mark: "password", ConfigMark: "password", Address: portForward, Local: true, NoCode: true}
		notes := r.install(chartDir, "--set", "api.auth.signIn=password")
		r.want("password", password)
		says(t, notes, "a local user's name and password, no second factor.")
		r.upgrade("--reset-values")
		r.want("an upgrade without the value", password)
		r.upgrade("--reset-values", "--set", "api.auth.signIn=two-factor")
		r.want("two-factor", people(portForward))
		r.upgrade("--reset-values", "--set", "api.auth.signIn=token")
		token := signIn{Mark: "token", Tokens: true, TokensOf: r.name + "-api-tokens", Token: r.live().Token}
		r.want("token", token)
		r.upgrade("--reset-values")
		r.want("an upgrade without the value", token)
		r.run("rollback", r.name, "1")
		r.want("back at the first revision", password)
	})

	t.Run("the address", func(t *testing.T) {
		t.Parallel()
		r := c.release(t)
		tls := []string{"--set", "ingress.enabled=true,ingress.hosts[0].host=meshi.example.com,ingress.tls[0].secretName=tls,ingress.tls[0].hosts[0]=*.example.com"}
		r.install(chartDir, tls...)
		r.want("behind an Ingress with TLS", people("https://meshi.example.com"))
		r.upgrade(append(tls, "--set", "api.auth.publicURL=https://meshi.internal.example.com")...)
		r.want("an address of one's own", people("https://meshi.internal.example.com"))
		r.upgrade("--reset-values")
		r.want("without the Ingress", people(portForward))
	})

	t.Run("a release from before stays as it is", func(t *testing.T) {
		t.Parallel()
		for name, values := range map[string][]string{
			"the chart's tokens":  nil,
			"tokens of one's own": {"--set", "api.auth.existingSecret=mine"},
			"no authentication":   {"-f", filepath.Join(chartDir, "ci", "auth-none-values.yaml")},
			"local users":         {"-f", filepath.Join(chartDir, "ci", "auth-local-values.yaml")},
			"providers":           {"-f", filepath.Join(chartDir, "ci", "auth-oidc-values.yaml")},
			"no tokens":           {"--set", "api.auth.publicURL=https://meshi.example.com,api.auth.local.enabled=true,api.auth.tokens.enabled=false"},
			"no tokens by null":   {"--set", "api.auth.publicURL=https://meshi.example.com,api.auth.local.enabled=true,api.auth.tokens.enabled=null"},
			"only an address":     {"--set", "api.auth.publicURL=https://meshi.example.com"},
			"an auth.yaml":        {"--set", "api.auth.existingConfigMap=mine"},
			"an Ingress with TLS": {"--set", "ingress.enabled=true,ingress.tls[0].secretName=tls,ingress.tls[0].hosts[0]=meshi.example.com"},
		} {
			t.Run(name, func(t *testing.T) {
				r := c.release(t)
				r.install(before, values...)
				was, first := r.live(), r.manifest()
				if was.Mark != "" || was.ConfigMark != "" {
					t.Fatalf("the chart of before marks its release: %+v", was)
				}
				if was.Tokens && strings.HasPrefix(name, "no tokens") {
					t.Fatalf("the shared tokens are on: %+v", was)
				}
				r.upgrade("--reset-then-reuse-values")
				if got := r.manifest(); same && got != first {
					t.Fatalf("the upgrade made other objects:\n%s\nbefore:\n%s", got, first)
				}
				keeps(r, was)

				// An upgrade to people that Kubernetes stops at the Deployment
				// changes nothing, and neither does the next one.
				if name == "the chart's tokens" || name == "only an address" {
					r.fails("upgrade", "at the Deployment", "--reset-then-reuse-values", "--set", "api.auth.signIn=two-factor")
					if got := r.live(); got.Mark != "" || !got.Tokens || got.Token != was.Token {
						t.Fatalf("an upgrade that failed: %+v, before it %+v", got, was)
					}
					r.upgrade("--reset-values", "--set", "api.auth.publicURL="+was.Address)
					r.want("an upgrade after one that failed", was)
					// Not even without the Deployment.
					cm := &corev1.ConfigMap{}
					if r.get(r.name+"-auth", cm) && cm.Annotations[signInAnnotation] != "" {
						t.Fatal("the upgrade that failed left its mark on the ConfigMap")
					}
				}
				r.run("rollback", r.name, "1")
				r.want("helm rollback", was)
				r.upgrade("--reset-then-reuse-values")
				r.want("an upgrade after a rollback", was)
			})
		}
	})

	t.Run("a release from before whose tokens Secret somebody deleted", func(t *testing.T) {
		t.Parallel()
		r := c.release(t)
		r.install(before)
		old := r.live().Token
		if err := r.client.Delete(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: r.name + "-api-tokens", Namespace: r.ns}}); err != nil {
			t.Fatal(err)
		}
		r.upgrade()
		got := r.live()
		if got.Mark != "" || !got.Tokens || len(got.Token) < 32 || got.Token == old {
			t.Fatalf("want new shared tokens, got %+v", got)
		}
	})

	t.Run("a release from before goes over to people", func(t *testing.T) {
		t.Parallel()
		r := c.release(t)
		r.install(before)
		was := r.live()
		notes := r.upgrade()
		says(t, notes, "No second factor", "an upgrade does not change by itself how people sign in", "api.auth.signIn: two-factor")
		// Only what runs says so: the upgrade might have failed.
		over := people(portForward)
		over.ConfigMark = ""
		over.Tokens, over.TokensOf, over.Token = true, was.TokensOf, was.Token
		notes = r.upgrade("--reuse-values", "--set", "api.auth.signIn=two-factor")
		r.want("with api.auth.signIn", over)
		says(t, notes, "the shared admin token", "It has no name and no second factor. api.auth.tokens.enabled: false turns the shared tokens off.")
		if strings.Contains(notes, was.Token) {
			t.Fatal("NOTES holds the admin token")
		}
		// The next one finds it in what runs, and says it in both places.
		over.ConfigMark = "two-factor"
		r.upgrade("--reset-values")
		r.want("an upgrade without the value", over)
		r.deleteDeployment()
		r.upgrade("--reset-values")
		r.want("an upgrade after somebody deleted the Deployment", over)
		r.upgrade("--reset-values", "--set", "api.auth.tokens.enabled=false")
		without := people(portForward)
		r.want("without the tokens", without)
		r.upgrade("--reset-values")
		r.want("an upgrade after that", without)
		r.deleteDeployment()
		r.upgrade("--reset-values")
		r.want("an upgrade without the tokens after somebody deleted the Deployment", without)
		r.run("rollback", r.name, "1")
		back := r.live()
		was.Token = back.Token
		r.want("back at the first revision", was)
		r.upgrade("--reset-values")
		r.want("an upgrade after the rollback", was)
	})

	t.Run("tokens for scripts beside people", func(t *testing.T) {
		t.Parallel()
		r := c.release(t)
		r.install(chartDir)
		// The Secret is made, the Deployment is not changed: the next upgrade
		// must not take the Secret for a token that somebody uses.
		r.fails("upgrade", "at the Deployment", "--set", "api.auth.tokens.enabled=true")
		if !r.get(r.name+"-api-tokens", &corev1.Secret{}) {
			t.Fatal("the upgrade failed before it made the Secret: the test shows nothing")
		}
		r.upgrade("--reset-values")
		if got := r.live(); got.Tokens {
			t.Fatalf("an upgrade that failed turned the shared tokens on: %+v", got)
		}
		r.upgrade("--reset-values", "--set", "api.auth.tokens.enabled=true")
		with := people(portForward)
		with.Tokens, with.TokensOf, with.Token = true, r.name+"-api-tokens", r.live().Token
		if len(with.Token) < 32 {
			t.Fatalf("the admin token has %d characters", len(with.Token))
		}
		r.want("with tokens", with)
		r.upgrade("--reset-values")
		r.want("an upgrade without the value", with)
		r.upgrade("--reset-values", "--set", "api.auth.existingSecret=mine")
		own := people(portForward)
		own.Tokens, own.TokensOf = true, "mine"
		r.want("with a Secret of one's own", own)
	})

	t.Run("a directory of tokens of one's own is not the chart's", func(t *testing.T) {
		t.Parallel()
		r := c.release(t)
		args := []string{"--set", "api.auth.signIn=two-factor", "--set", "extraArgs={--tokens-dir=/run/tokens}"}
		r.install(chartDir, args...)
		r.want("with --tokens-dir in extraArgs", people(portForward))
		r.upgrade(args...)
		r.want("the same values once more", people(portForward))
		r.upgrade("--reset-values")
		r.want("without the flag", people(portForward))
	})

	t.Run("two-factor is never without the app code", func(t *testing.T) {
		t.Parallel()
		r := c.release(t)
		refused := func(who string, args ...string) {
			t.Helper()
			_, err := r.try(r.vars, append(args, "--set", "api.auth.local.mfa.required=false")...)
			if want := "api.auth.signIn two-factor" + who + " comes with api.auth.local.mfa.required false: set signIn password"; err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("helm %s: %v, want %q", args[0], err, want)
			}
		}
		refused(", which a new release has,", "install", r.name, chartDir)
		r.install(chartDir)
		refused(", which this release has,", "upgrade", r.name, chartDir)
		r.want("an upgrade that was refused", people(portForward))
		r.upgrade("--set", "api.auth.signIn=password,api.auth.local.mfa.required=false")
		r.want("password", signIn{Mark: "password", ConfigMark: "password", Address: portForward, Local: true, NoCode: true})
	})

	t.Run("after an install that failed", func(t *testing.T) {
		t.Parallel()
		r := c.release(t)
		r.fails("install", "at the Deployment")
		r.run("upgrade", "--install", r.name, chartDir)
		r.want("helm upgrade --install after an install that failed at the Deployment", people(portForward))

		// Nothing is there that could say how the release was meant: Helm 3
		// ends at the first object that Kubernetes refuses, Helm 4 makes the
		// rest of them.
		r = c.release(t)
		r.fails("install", "at the ServiceAccount")
		for _, o := range []client.Object{&appsv1.Deployment{}, &corev1.ConfigMap{}} {
			o.SetNamespace(r.ns)
			o.SetName(r.name)
			if _, ok := o.(*corev1.ConfigMap); ok {
				o.SetName(r.name + "-auth")
			}
			if err := r.client.Delete(t.Context(), o); client.IgnoreNotFound(err) != nil {
				t.Fatal(err)
			}
		}
		notes := r.run("upgrade", "--install", r.name, chartDir)
		r.want("helm upgrade --install after an install that made nothing",
			signIn{Tokens: true, TokensOf: r.name + "-api-tokens", Token: r.live().Token})
		says(t, notes, "No second factor", "The chart found nothing of this release in the cluster", "api.auth.signIn: two-factor")
	})

	t.Run("a new name for the objects", func(t *testing.T) {
		t.Parallel()
		r := c.release(t)
		r.install(chartDir, "--set", "fullnameOverride=meshi-own")
		r.upgrade("--reset-values")
		r.want("an upgrade that takes the name back", people(portForward))

		r = c.release(t)
		r.install(before, "--set", "fullnameOverride=meshi-before")
		r.upgrade("--reset-values")
		r.want("an upgrade of a release from before that takes the name back",
			signIn{Tokens: true, TokensOf: r.name + "-api-tokens", Token: r.live().Token})
	})

	t.Run("what keeps the token", func(t *testing.T) {
		t.Parallel()
		for name, tt := range map[string]struct {
			values []string
			says   string
		}{
			"an Ingress without TLS":    {[]string{"ingress.enabled=true"}, "The Ingress has no TLS for meshi.example.com"},
			"TLS for another host":      {[]string{"ingress.enabled=true", "ingress.tls[0].hosts[0]=other.example.com"}, "The Ingress has no TLS for meshi.example.com"},
			"a wildcard host":           {[]string{"ingress.enabled=true", "ingress.hosts[0].host=*.example.com", "ingress.tls[0].hosts[0]=*.example.com"}, "which is no address to sign in at"},
			"names of one's own":        {[]string{"api.allowedHosts={meshi.internal.example.com}"}, "api.allowedHosts says that people open meshi at an address that the chart does not know"},
			"a load balancer":           {[]string{"service.type=LoadBalancer"}, "The Service is of the type LoadBalancer"},
			"a node port":               {[]string{"service.type=NodePort"}, "The Service is of the type NodePort"},
			"accounts beside the users": {[]string{"defaultNamespace=NS"}, "which would hold the users and their Secrets too"},
			"an account there":          {[]string{"accounts[0].name=a,accounts[0].type=hetzner-robot,accounts[0].existingSecret=s,accounts[0].namespace=NS"}, "which would hold the users and their Secrets too"},
			"tokens of one's own":       {[]string{"api.auth.existingSecret=mine"}, "api.auth.existingSecret names tokens of yours."},
			"flags of one's own":        {[]string{"extraArgs={--allowed-hosts=meshi.example.com}"}, "extraArgs say how people sign in"},
			"no rights from the chart":  {[]string{"rbac.create=false"}, "rbac.create is false"},
			"nothing cluster-wide":      {[]string{"watchNamespaces={infra}"}, "the chart makes nothing outside its namespaces"},
		} {
			t.Run(name, func(t *testing.T) {
				r := c.release(t)
				args := []string{"install", r.name, chartDir, "--dry-run=server"}
				for _, v := range tt.values {
					args = append(args, "--set", strings.ReplaceAll(v, "NS", r.ns))
				}
				out := r.run(args...)
				got := r.rendered(out)
				if got.Mark != "" || !got.Tokens || got.Local || got.Address != "" {
					t.Errorf("want the shared tokens and no mark, got %+v", got)
				}
				_, notes, _ := strings.Cut(out, "\nNOTES:\n")
				says(t, notes, "No second factor", tt.says, "api.auth.signIn: two-factor")
				if got.Token != "" && strings.Contains(notes, got.Token) {
					t.Error("NOTES holds the admin token")
				}

				// An address of one's own is an answer to those about it, and
				// people sign in where the value says so.
				out, err := r.try(r.vars, append(args, "--set", "api.auth.signIn=two-factor", "--set", "api.auth.publicURL=https://meshi.example.com")...)
				if strings.HasPrefix(name, "accounts") || strings.HasPrefix(name, "an account") {
					if err == nil || !strings.Contains(err.Error(), "which holds meshi's users, sessions and sign-in Secrets") &&
						!strings.Contains(err.Error(), "that namespace holds meshi's users, sessions and sign-in Secrets") {
						t.Errorf("accounts beside the users: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if got := r.rendered(out); got.Mark != "two-factor" || !got.Local || got.NoCode || got.Address != "https://meshi.example.com" ||
					got.Tokens != (name == "tokens of one's own") {
					t.Errorf("with api.auth.signIn and an address: %+v", got)
				}
			})
		}
	})

	t.Run("an address of one's own is enough for a new release", func(t *testing.T) {
		t.Parallel()
		r := c.release(t)
		for _, values := range []string{"service.type=LoadBalancer", "ingress.enabled=true", "api.allowedHosts={meshi.example.com}"} {
			got := r.rendered(r.run("install", r.name, chartDir, "--dry-run=server", "--set", values, "--set", "api.auth.publicURL=https://meshi.example.com"))
			if got != people("https://meshi.example.com") {
				t.Errorf("%s: %+v", values, got)
			}
		}
	})

	t.Run("values that say it themselves mean what they did", func(t *testing.T) {
		t.Parallel()
		for name, values := range map[string][]string{
			"no authentication": {"-f", filepath.Join(chartDir, "ci", "auth-none-values.yaml")},
			"local users":       {"-f", filepath.Join(chartDir, "ci", "auth-local-values.yaml")},
			"providers":         {"-f", filepath.Join(chartDir, "ci", "auth-oidc-values.yaml")},
			"an auth.yaml":      {"--set", "api.auth.existingConfigMap=mine"},
			"a role binding": {"--set", "api.auth.publicURL=https://meshi.example.com", "--set-json",
				`api.auth.roleBindings=[{"name":"admins","role":"admin","namespaces":["*"],"subjects":[{"kind":"User","name":"alice"}]}]`},
		} {
			r := c.release(t)
			was := r.rendered(r.run(append([]string{"install", r.name, before, "--dry-run=server"}, values...)...))
			r.install(chartDir, values...)
			// Each render makes other tokens.
			was.Token = r.live().Token
			r.want(name+", a new release", was)
			r.upgrade(values...)
			r.want(name+", an upgrade", was)
		}
	})

	t.Run("something of an earlier release", func(t *testing.T) {
		t.Parallel()
		for _, o := range []client.Object{&corev1.Secret{}, &corev1.ConfigMap{}, &authv1alpha1.MeshiUser{}} {
			r := c.release(t)
			want := "The Secret " + r.name + "-api-tokens or the ConfigMap " + r.name + "-auth was there before this release."
			switch o := o.(type) {
			case *corev1.Secret:
				o.Name = r.name + "-api-tokens"
			case *corev1.ConfigMap:
				o.Name = r.name + "-auth"
			case *authv1alpha1.MeshiUser:
				o.Name = "alice"
				o.Spec.Type = authv1alpha1.UserLocal
				want = "Users of an earlier release are in " + r.ns
			}
			o.SetNamespace(r.ns)
			// As an install that failed leaves them: Helm refuses others.
			o.SetLabels(map[string]string{"app.kubernetes.io/managed-by": "Helm"})
			o.SetAnnotations(map[string]string{"meta.helm.sh/release-name": r.name, "meta.helm.sh/release-namespace": r.ns})
			if err := r.client.Create(t.Context(), o); err != nil {
				t.Fatal(err)
			}
			out := r.run("install", r.name, chartDir, "--dry-run=server")
			if got := r.rendered(out); got.Mark != "" || !got.Tokens || got.Local {
				t.Errorf("%T: %+v", o, got)
			}
			says(t, out, "No second factor", want)
		}
	})

	t.Run("a role binding that was left behind", func(t *testing.T) {
		t.Parallel()
		user := authv1alpha1.Subject{Kind: authv1alpha1.SubjectUser, Name: "alice"}
		first := map[string]string{authv1alpha1.AnnotationFirstAdministrator: "b7c0"}
		for name, tt := range map[string]struct {
			role        string
			subjects    []authv1alpha1.Subject
			annotations map[string]string
			// keeps: meshi makes no first administrator beside it.
			keeps bool
		}{
			"somebody who manages the users":              {"user-admin", []authv1alpha1.Subject{user}, nil, true},
			"a group that manages the users":              {"user-admin", []authv1alpha1.Subject{{Kind: authv1alpha1.SubjectGroup, Provider: "corp", Name: "admins"}}, first, true},
			"an administrator who manages no users":       {"admin", []authv1alpha1.Subject{user}, nil, false},
			"the first administrator's, who is gone":      {"user-admin", []authv1alpha1.Subject{user}, first, false},
			"the first administrator's other, gone alike": {"admin", []authv1alpha1.Subject{user}, first, false},
		} {
			r := c.release(t)
			b := &authv1alpha1.MeshiRoleBinding{
				ObjectMeta: metav1.ObjectMeta{Name: "left", Namespace: r.ns, Annotations: tt.annotations},
				Spec:       authv1alpha1.MeshiRoleBindingSpec{Role: tt.role, Namespaces: []string{"*"}, Subjects: tt.subjects},
			}
			if err := r.client.Create(t.Context(), b); err != nil {
				t.Fatal(err)
			}
			notes := r.install(chartDir)
			got := r.live()
			if !tt.keeps {
				r.want(name, people(portForward))
				continue
			}
			r.want(name, signIn{Tokens: true, TokensOf: r.name + "-api-tokens", Token: got.Token})
			says(t, notes, "No second factor", "A role binding in "+r.ns+" gives user-admin (kubectl -n "+r.ns+" get mrb), and no user is there.",
				"delete it first", "api.auth.signIn: two-factor")
		}
	})

	t.Run("without the cluster", func(t *testing.T) {
		t.Parallel()
		r := c.release(t)
		// As Argo CD does it: the cluster's APIs are known, its objects are not.
		for _, args := range [][]string{nil, {"--api-versions", "auth.meshi.zhurko.de/v1alpha1/MeshiUser,rbac.authorization.k8s.io/v1/ClusterRole"}, {"--is-upgrade"}} {
			template := append([]string{"template", r.name, chartDir}, args...)
			if got := r.rendered(r.run(template...)); got.Mark != "" || !got.Tokens || got.Local {
				t.Errorf("helm template %v: %+v", args, got)
			}
			if got := r.rendered(r.run(append(template, "--set", "api.auth.signIn=two-factor")...)); got != people(portForward) {
				t.Errorf("helm template %v with api.auth.signIn: %+v", args, got)
			}
		}
	})

	t.Run("an installer that may not read what the chart asks for", func(t *testing.T) {
		t.Parallel()
		r := c.release(t)
		user := "installer-" + r.name
		cfg, err := c.env.AddUser(user)
		if err != nil {
			t.Fatal(err)
		}
		vars := helmVars(t, cfg)
		grant := func(cluster bool, rules ...rbacv1.PolicyRule) {
			t.Helper()
			subjects := []rbacv1.Subject{{Kind: "User", APIGroup: rbacv1.GroupName, Name: user}}
			name := metav1.ObjectMeta{GenerateName: user + "-"}
			var role, binding client.Object
			if cluster {
				cr := &rbacv1.ClusterRole{ObjectMeta: name, Rules: rules}
				role = cr
				if err := r.client.Create(t.Context(), role); err != nil {
					t.Fatal(err)
				}
				binding = &rbacv1.ClusterRoleBinding{ObjectMeta: name, Subjects: subjects, RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: cr.Name}}
			} else {
				name.Namespace = r.ns
				ro := &rbacv1.Role{ObjectMeta: name, Rules: rules}
				role = ro
				if err := r.client.Create(t.Context(), role); err != nil {
					t.Fatal(err)
				}
				binding = &rbacv1.RoleBinding{ObjectMeta: name, Subjects: subjects, RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: ro.Name}}
			}
			if err := r.client.Create(t.Context(), binding); err != nil {
				t.Fatal(err)
			}
		}
		all := []string{"*"}
		grant(false, rbacv1.PolicyRule{APIGroups: []string{"apps", "rbac.authorization.k8s.io", "networking.k8s.io"}, Resources: all, Verbs: all},
			rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"secrets", "services", "serviceaccounts", "pods"}, Verbs: all})

		// Helm itself reads each object before it makes it.
		grant(true, rbacv1.PolicyRule{APIGroups: []string{rbacv1.GroupName}, Resources: []string{"clusterroles", "clusterrolebindings"}, Verbs: []string{"get"}})

		install := []string{"install", r.name, chartDir, "--dry-run=server"}
		// The rights reach the authorizer a moment after they are made.
		reaches(t, func() error {
			_, err := r.try(vars, append(install, "--set", "api.auth.signIn=token")...)
			return err
		})

		// A release with the shared tokens has no ConfigMap, and its upgrade
		// asks for none.
		r.install(before)
		for _, args := range [][]string{{"--reset-then-reuse-values"}, {"--reset-values", "--set", "api.auth.signIn=token"}} {
			out, err := r.try(vars, append([]string{"upgrade", r.name, chartDir, "--dry-run=server"}, args...)...)
			if err != nil {
				t.Fatalf("a release with the shared tokens, without rights on ConfigMaps: %v", err)
			}
			if got := r.rendered(out); !got.Tokens || got.Local {
				t.Fatalf("a release with the shared tokens, without rights on ConfigMaps: %+v", got)
			}
		}
		r.run("uninstall", r.name)
		grant(false, rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: all})
		reaches(t, func() error {
			_, err := r.try(vars, append(install, "--set", "api.auth.signIn=two-factor")...)
			return err
		})
		if _, err := r.try(vars, install...); err == nil || !strings.Contains(err.Error(), "meshiusers.auth.meshi.zhurko.de is forbidden") {
			t.Fatalf("want helm's error that meshi's users are forbidden, got %v", err)
		}

		grant(false, rbacv1.PolicyRule{APIGroups: []string{authv1alpha1.Group}, Resources: []string{"meshiusers"}, Verbs: []string{"list"}})
		reaches(t, func() error {
			_, err := r.try(vars, install...)
			if err != nil && strings.Contains(err.Error(), "meshirolebindings.auth.meshi.zhurko.de is forbidden") {
				return nil
			}
			return fmt.Errorf("want helm's error that meshi's role bindings are forbidden, got %w", err)
		})

		// The value answers what the chart would ask.
		for _, v := range []string{"two-factor", "password", "token"} {
			out, err := r.try(vars, append(install, "--set", "api.auth.signIn="+v)...)
			if err != nil {
				t.Fatalf("with api.auth.signIn: %v", err)
			}
			if got := r.rendered(out); got.Mark != v {
				t.Fatalf("with api.auth.signIn %s: %+v", v, got)
			}
		}
		// And an upgrade needs no more than the release's own objects.
		r.install(chartDir)
		out, err := r.try(vars, "upgrade", r.name, chartDir, "--dry-run=server")
		if err != nil {
			t.Fatalf("a release that is there: %v", err)
		}
		if got := r.rendered(out); got != people(portForward) {
			t.Fatalf("a release that is there: %+v", got)
		}
	})
}

// TestNoSecretOfSignInIsWritten: the chart makes tokens in a release for
// people when asked, and meshi a one-time password. They are in their Secrets
// and nowhere else.
func TestNoSecretOfSignInIsWritten(t *testing.T) {
	r := newCluster(t, false).release(t)
	notes := r.install(chartDir, "--set", "api.auth.tokens.enabled=true")
	password := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "meshi-auth-bootstrap", Namespace: r.ns},
		StringData: map[string]string{"password": "the-one-time-password-of-this-test"},
	}
	if err := r.client.Create(t.Context(), password); err != nil {
		t.Fatal(err)
	}
	notes += r.upgrade("--reuse-values")
	s := &corev1.Secret{}
	if !r.get(r.name+"-api-tokens", s) {
		t.Fatal("no tokens Secret")
	}
	if len(s.Data) != 2 {
		t.Fatalf("the tokens Secret has %d keys, want admin and viewer", len(s.Data))
	}
	s.Data["one-time password"] = []byte("the-one-time-password-of-this-test")
	written := map[string]any{"NOTES": notes}
	for kind, list := range map[string]client.ObjectList{
		"ConfigMaps": &corev1.ConfigMapList{}, "Deployments": &appsv1.DeploymentList{}, "Events": &corev1.EventList{},
	} {
		if err := r.client.List(context.Background(), list, client.InNamespace(r.ns)); err != nil {
			t.Fatal(err)
		}
		written[kind] = list
	}
	for where, what := range written {
		raw, err := json.Marshal(what)
		if err != nil {
			t.Fatal(err)
		}
		for key, value := range s.Data {
			if strings.Contains(string(raw), string(value)) {
				t.Errorf("the %s hold a secret: %s", where, key)
			}
		}
	}
}
