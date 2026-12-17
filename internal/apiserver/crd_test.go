// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/osprofile"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

// The API checks what it writes so that Kubernetes never refuses it: a
// refusal there would be a 500 instead of a 422 naming the field. These
// tests hold the API's checks against the CRDs on a real API server
// (envtest: KUBEBUILDER_ASSETS, e.g. bin/k8s/1.34.1) and skip without
// one.

// crdDir is where meshi's CRDs are.
var crdDir = filepath.Join("..", "..", "config", "crd", "bases")

// crdClient starts an API server with meshi's CRDs for one test.
func crdClient(t *testing.T) client.WithWatch {
	t.Helper()
	return crdClientWith(t, crdDir)
}

// crdClientWith starts an API server with the CRDs in dir for one test.
func crdClientWith(t *testing.T, dir string) client.WithWatch {
	t.Helper()
	switch {
	case testing.Short():
		t.Skip("envtest does not run with -short")
	case os.Getenv("KUBEBUILDER_ASSETS") == "":
		t.Skip("KUBEBUILDER_ASSETS is not set: this test needs kube-apiserver and etcd (make test sets it to bin/k8s/<version>)")
	}
	scheme := testScheme(t)
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{dir},
		ErrorIfCRDPathMissing: true,
		Scheme:                scheme,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("starting envtest: %v", err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Errorf("stopping envtest: %v", err)
		}
	})
	c, err := client.NewWithWatch(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// subdomain is a DNS subdomain of n characters.
func subdomain(n int) string {
	var b strings.Builder
	for b.Len() < n {
		if b.Len() > 0 {
			b.WriteByte('.')
		}
		b.WriteString(strings.Repeat("a", min(63, n-b.Len())))
	}
	return b.String()
}

func TestChecksAgreeWithTheCRDs(t *testing.T) {
	c := crdClient(t)
	ctx := context.Background()
	nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "meshi-test-"}}
	if err := c.Create(ctx, nsObj); err != nil {
		t.Fatal(err)
	}
	namespace := nsObj.Name
	dryRunAccount := func(mod func(*v1alpha1.MeshiAccountSpec)) error {
		a := &v1alpha1.MeshiAccount{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "robot-main"},
			Spec: v1alpha1.MeshiAccountSpec{
				Type:           v1alpha1.ProviderHetznerRobot,
				CredentialsRef: v1alpha1.SecretReference{Name: "robot-main-credentials"},
			},
		}
		mod(&a.Spec)
		return c.Create(ctx, a, client.DryRunAll)
	}
	dryRunHostSpec := func(mod func(*v1alpha1.MeshiHostSpec)) error {
		h := bareHost(namespace, "robot-main", "2345678")
		h.CreationTimestamp = metav1.Time{}
		mod(&h.Spec)
		return c.Create(ctx, h, client.DryRunAll)
	}
	dryRunHost := func(description string) error {
		return dryRunHostSpec(func(s *v1alpha1.MeshiHostSpec) { s.Description = description })
	}
	dryRunPrice := func(amount, currency, period string) error {
		return dryRunHostSpec(func(s *v1alpha1.MeshiHostSpec) {
			s.Price = &v1alpha1.PriceSpec{Amount: amount, Currency: currency, Period: period}
		})
	}

	t.Run("descriptions", func(t *testing.T) {
		for _, tt := range []struct {
			name, description string
			ok                bool
		}{
			{"empty", "", true},
			{"1024 ASCII characters", strings.Repeat("x", 1024), true},
			{"1025 ASCII characters", strings.Repeat("x", 1025), false},
			{"1024 two-byte characters", strings.Repeat("é", 1024), true},
			{"1025 two-byte characters", strings.Repeat("é", 1025), false},
			{"1024 three-byte characters", strings.Repeat("日", 1024), true},
			{"1024 four-byte characters", strings.Repeat("🐕", 1024), true},
			{"1025 four-byte characters", strings.Repeat("🐕", 1025), false},
			// A letter and its combining accent are two characters.
			{"512 accented letters", strings.Repeat("é", 512), true},
			{"513 accented letters", strings.Repeat("é", 513), false},
		} {
			var p problems
			checkDescription(&p, tt.description)
			if got := len(p) == 0; got != tt.ok {
				t.Errorf("%s: the API takes it: %v, want %v (%v)", tt.name, got, tt.ok, p)
			}
			if err := dryRunAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Description = tt.description }); (err == nil) != tt.ok {
				t.Errorf("%s: Kubernetes takes it on an account: %v, want %v (%v)", tt.name, err == nil, tt.ok, err)
			}
			if err := dryRunHost(tt.description); (err == nil) != tt.ok {
				t.Errorf("%s: Kubernetes takes it on a host: %v, want %v (%v)", tt.name, err == nil, tt.ok, err)
			}
		}
	})

	t.Run("hostLabels", func(t *testing.T) {
		for _, tt := range []struct {
			name     string
			labels   map[string]string
			api, crd bool
		}{
			{"a label", map[string]string{"env": "prod"}, true, true},
			{"prefixed, and an empty value", map[string]string{"example.com/env": "prod", "notmeshi.zhurko.de/x": "y", "team": ""}, true, true},
			{"names with capitals", map[string]string{"a.b-c.d/Some_Name.1": "Value_1.x-y"}, true, true},
			{"a domain that only starts like meshi's", map[string]string{"meshi.zhurko.de.example.com/x": "y", "xmeshi.zhurko.de/a": "b"}, true, true},
			{"63-character name and value", map[string]string{strings.Repeat("n", 63): strings.Repeat("v", 63)}, true, true},
			{"253-character prefix", map[string]string{subdomain(253) + "/env": "x"}, true, true},
			{"64 entries", manyLabels(64), true, true},
			{"65 entries", manyLabels(65), false, false},
			{"meshi's key", map[string]string{v1alpha1.LabelAccount: "hijack"}, false, false},
			{"meshi's domain", map[string]string{v1alpha1.Domain: "x"}, false, false},
			{"a subdomain of meshi's", map[string]string{"x.meshi.zhurko.de/foo": "bar"}, false, false},
			{"a subdomain of meshi's as a name", map[string]string{"x.meshi.zhurko.de": "bar"}, false, false},
			{"a space in the key", map[string]string{"bad key": "v"}, false, false},
			{"an empty prefix", map[string]string{"/env": "v"}, false, false},
			{"a prefix with capitals", map[string]string{"Example.com/env": "v"}, false, false},
			{"two slashes", map[string]string{"a/b/c": "v"}, false, false},
			{"64-character name", map[string]string{strings.Repeat("n", 64): "v"}, false, false},
			{"a name starting with -", map[string]string{"-env": "v"}, false, false},
			{"64-character value", map[string]string{"env": strings.Repeat("v", 64)}, false, false},
			// Kubernetes checks the values' length only (a pattern would go
			// over its cost budget); the API takes label values only.
			{"a value with a space", map[string]string{"env": "has space"}, false, true},
			{"a value that is not ASCII", map[string]string{"env": "prod-ü"}, false, true},
			{"254-character prefix", map[string]string{subdomain(254) + "/env": "x"}, false, true},
		} {
			var p problems
			checkHostLabels(&p, tt.labels)
			apiOK := len(p) == 0
			err := dryRunAccount(func(s *v1alpha1.MeshiAccountSpec) { s.HostLabels = tt.labels })
			if apiOK != tt.api {
				t.Errorf("%s: the API takes them: %v, want %v (%v)", tt.name, apiOK, tt.api, p)
			}
			if (err == nil) != tt.crd {
				t.Errorf("%s: Kubernetes takes them: %v, want %v (%v)", tt.name, err == nil, tt.crd, err)
			}
			if apiOK && err != nil {
				t.Errorf("%s: the API takes what Kubernetes refuses: %v", tt.name, err)
			}
		}
	})

	// The API takes amounts as numbers and stores them as strings: what
	// it takes, the CRD takes, and what it refuses would not be stored.
	t.Run("prices", func(t *testing.T) {
		amountProblems := func(p problems) bool {
			return slices.ContainsFunc(p, func(s string) bool { return strings.HasPrefix(s, "price.amount:") })
		}
		for _, tt := range []struct {
			amount float64
			ok     bool
		}{
			{0, true}, {39, true}, {39.9, true}, {49.5, true}, {0.0119, true}, {0.000001, true},
			{999999999, true}, {999999999.999999, true}, {1234.5, true},
			{-1, false}, {-0.01, false}, {1e9, false}, {1234567890, false}, {1.1234567, false}, {0.0000001, false},
		} {
			var p problems
			checkPrice(&p, priceInput{Amount: &tt.amount, Currency: "EUR", Period: "month"})
			stored := v1alpha1.FormatAmount(tt.amount)
			apiOK := !amountProblems(p)
			err := dryRunPrice(stored, "EUR", "month")
			if apiOK != tt.ok {
				t.Errorf("amount %v: the API takes it: %v, want %v (%v)", tt.amount, apiOK, tt.ok, p)
			}
			if (err == nil) != tt.ok {
				t.Errorf("amount %v (%q): Kubernetes takes it: %v, want %v (%v)", tt.amount, stored, err == nil, tt.ok, err)
			}
		}
		// The amounts kubectl can write: the CRD's pattern, which the
		// API's own pattern copies.
		for _, tt := range []struct {
			amount string
			ok     bool
		}{
			{"0", true}, {"39", true}, {"39.90", true}, {"0.000001", true}, {"39.900000", true}, {"999999999.999999", true},
			{"1234567890", false}, {"-1", false}, {"39,90", false}, {"1e3", false}, {" 39", false}, {"39 ", false},
			{"", false}, {"01", false}, {"39.", false}, {".5", false}, {"1.1234567", false}, {"+1", false},
		} {
			err := dryRunPrice(tt.amount, "EUR", "month")
			if (err == nil) != tt.ok {
				t.Errorf("amount %q: Kubernetes takes it: %v, want %v (%v)", tt.amount, err == nil, tt.ok, err)
			}
			if got := amountPattern.MatchString(tt.amount); got != tt.ok {
				t.Errorf("amount %q: the API's pattern takes it: %v, want %v", tt.amount, got, tt.ok)
			}
		}
		one := 1.0
		for _, tt := range []struct {
			currency, period string
			ok               bool
		}{
			{"EUR", "month", true}, {"USD", "hour", true},
			{"eur", "month", false}, {"EURO", "month", false}, {"", "month", false}, {"E1R", "month", false}, {"EU", "month", false},
			{"EUR", "week", false}, {"EUR", "", false}, {"EUR", "Month", false},
		} {
			var p problems
			checkPrice(&p, priceInput{Amount: &one, Currency: tt.currency, Period: tt.period})
			err := dryRunPrice("1.00", tt.currency, tt.period)
			if (len(p) == 0) != tt.ok {
				t.Errorf("%q %q: the API takes it: %v, want %v (%v)", tt.currency, tt.period, len(p) == 0, tt.ok, p)
			}
			if (err == nil) != tt.ok {
				t.Errorf("%q %q: Kubernetes takes it: %v, want %v (%v)", tt.currency, tt.period, err == nil, tt.ok, err)
			}
		}
	})

	t.Run("since", func(t *testing.T) {
		// Far ahead, so that only the form decides.
		later := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
		for _, tt := range []struct {
			since string
			ok    bool
		}{
			{"2024-02-29", true}, {"2024-03-01", true}, {"1999-12-31", true},
			{"2023-02-29", false}, {"2024-13-01", false}, {"2024-04-31", false}, {"2024-3-1", false}, {"2024-03-1", false},
			{"2024-03-01T00:00:00", false}, {"2024-03-01T00:00:00Z", false}, {"01.03.2024", false}, {"20240301", false},
			{"2024-03-01 ", false}, {" 2024-03-01", false}, {"2024/03/01", false},
		} {
			var p problems
			checkSince(&p, tt.since, later)
			err := dryRunHostSpec(func(s *v1alpha1.MeshiHostSpec) { s.Since = tt.since })
			if (len(p) == 0) != tt.ok {
				t.Errorf("since %q: the API takes it: %v, want %v (%v)", tt.since, len(p) == 0, tt.ok, p)
			}
			if (err == nil) != tt.ok {
				t.Errorf("since %q: Kubernetes takes it: %v, want %v (%v)", tt.since, err == nil, tt.ok, err)
			}
		}
	})

	t.Run("through the API", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "admin"), adminToken)
		srv, err := New(Options{Client: c, TokensDir: dir, DefaultNamespace: namespace, Version: "v0.1.0-test"})
		if err != nil {
			t.Fatal(err)
		}
		e := &testEnv{t: t, srv: srv, client: c, handler: srv.Handler(), dir: dir}

		desc := strings.Repeat("é", 1024)
		rec := e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
			"name": "cloud-main", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
			"description": desc, "hostLabels": manyLabels(64),
		})
		expectStatus(t, rec, http.StatusCreated)
		if a := e.getAccount(namespace, "cloud-main"); a.Spec.Description != desc || len(a.Spec.HostLabels) != 64 {
			t.Errorf("stored description of %d bytes, %d host labels", len(a.Spec.Description), len(a.Spec.HostLabels))
		}
		rec = e.admin(http.MethodPatch, "/api/v1/accounts/"+namespace+"/cloud-main", map[string]any{"hostLabels": manyLabels(65)})
		expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "hostLabels: must have at most 64 entries, not 65")

		h := bareHost(namespace, "cloud-main", "4711")
		h.CreationTimestamp = metav1.Time{}
		if err := c.Create(ctx, h); err != nil {
			t.Fatal(err)
		}
		desc = strings.Repeat("🐕", 1024)
		rec = e.admin(http.MethodPatch, "/api/v1/hosts/"+namespace+"/"+h.Name, map[string]any{"description": desc})
		expectStatus(t, rec, http.StatusOK)
		if got := e.getHost(namespace, h.Name).Spec.Description; got != desc {
			t.Errorf("stored description of %d bytes, want %d", len(got), len(desc))
		}

		// A price and a date, written as the API's own (managedFields),
		// and removed again.
		rec = e.admin(http.MethodPatch, "/api/v1/hosts/"+namespace+"/"+h.Name, map[string]any{
			"price": map[string]any{"amount": 999999999.999999, "currency": "EUR", "period": "month"}, "since": "2024-02-29",
		})
		expectStatus(t, rec, http.StatusOK)
		if d := decode[HostDetail](t, rec); d.Price == nil || d.Price.Source != "manual" || d.Since == nil || *d.Since != "2024-02-29" {
			t.Errorf("answer price %+v since %v", d.Price, d.Since)
		}
		stored := e.getHost(namespace, h.Name)
		if p := stored.Spec.Price; p == nil || *p != (v1alpha1.PriceSpec{Amount: "999999999.999999", Currency: "EUR", Period: "month"}) || stored.Spec.Since != "2024-02-29" {
			t.Errorf("stored price %+v since %q", stored.Spec.Price, stored.Spec.Since)
		}
		if !slices.ContainsFunc(stored.ManagedFields, func(m metav1.ManagedFieldsEntry) bool {
			return m.Manager == fieldManager && m.FieldsV1 != nil && strings.Contains(string(m.FieldsV1.Raw), `"f:price"`)
		}) {
			t.Errorf("managedFields %+v: the price is not the API's (%s)", stored.ManagedFields, fieldManager)
		}
		rec = e.admin(http.MethodPatch, "/api/v1/hosts/"+namespace+"/"+h.Name, `{"price": null, "since": null}`)
		expectStatus(t, rec, http.StatusOK)
		if stored := e.getHost(namespace, h.Name); stored.Spec.Price != nil || stored.Spec.Since != "" || stored.Spec.Description != desc {
			t.Errorf("stored spec %+v after removing the price and the date", stored.Spec)
		}
	})

	// Inspection needs a key, a password or both, in the CRD as in the
	// API; what the API writes for each, Kubernetes takes.
	t.Run("inspection", func(t *testing.T) {
		key := testKey(t, "")
		for _, tt := range []struct {
			name string
			in   inspectionInput
			ok   bool
		}{
			{"a key", inspectionInput{SSHPrivateKey: Optional[string]{Set: true, Value: key}}, true},
			{"an existing key Secret", inspectionInput{ExistingSecret: "shared-key"}, true},
			{"a password", inspectionInput{Password: Optional[string]{Set: true, Value: "pw-crd-test"}, PasswordToNewHostKey: true}, true},
			{"both", inspectionInput{ExistingSecret: "shared-key", Password: Optional[string]{Set: true, Value: "pw-crd-test"}}, true},
			{"a key meshi makes", inspectionInput{User: "root"}, true},
			{"neither", inspectionInput{SSHPrivateKey: Optional[string]{Set: true, Null: true}, User: "root"}, false},
		} {
			var p problems
			checkInspection(&p, &tt.in, nil)
			if got := len(p) == 0; got != tt.ok {
				t.Errorf("%s: the API takes it: %v, want %v (%v)", tt.name, got, tt.ok, p)
			}
			keyName, passwordName := tt.in.ExistingSecret, ""
			if tt.in.newKey() != "" || tt.in.generates(nil) {
				keyName = "robot-main-ssh"
			}
			if tt.in.newPassword() != "" {
				passwordName = "robot-main-ssh-password"
			}
			err := dryRunAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Inspection = inspectionSpec(&tt.in, keyName, passwordName) })
			if (err == nil) != tt.ok {
				t.Errorf("%s: Kubernetes takes it: %v, want %v (%v)", tt.name, err == nil, tt.ok, err)
			}
			if err != nil && !strings.Contains(err.Error(), "give sshKeyRef, passwordRef or both") {
				t.Errorf("%s: Kubernetes refuses it with %v", tt.name, err)
			}
		}
	})

	// A profile's YAML: the CRD counts characters, the API bytes, so the
	// API takes nothing Kubernetes refuses. Its name is any object's, but
	// for the names of ump's files of named entries.
	t.Run("OS profiles", func(t *testing.T) {
		const base = "os: debian-13\ndisks: lvm-linear\nusers: [ump]\n#"
		for _, tt := range []struct {
			what, name, yaml string
			api, crd         bool
		}{
			{"a profile", "web", base, true, true},
			{"a dotted name", "ubuntu-24.04", base, true, true},
			{"65536 bytes", "web", base + strings.Repeat("x", v1alpha1.MaxOSProfileYAML-len(base)), true, true},
			{"65537 bytes", "web", base + strings.Repeat("x", v1alpha1.MaxOSProfileYAML+1-len(base)), false, false},
			{"65536 characters of more bytes", "web", base + strings.Repeat("é", v1alpha1.MaxOSProfileYAML-len(base)), false, true},
			{"no YAML", "web", "", false, false},
			{"a name with capitals", "Web", base, false, false},
			{"a name with an underscore", "a_b", base, false, false},
			{"a name of 253 characters", subdomain(253), base, true, true},
			{"a name of 254 characters", subdomain(254), base, false, false},
			{"a file of named entries", "users", base, false, true},
		} {
			var p problems
			checkOSProfileYAML(&p, tt.name, tt.yaml)
			apiOK := len(p) == 0 && osprofile.CheckName(tt.name) == nil
			if apiOK != tt.api {
				t.Errorf("%s: the API takes it: %v, want %v (%v)", tt.what, apiOK, tt.api, p)
			}
			err := c.Create(ctx, &v1alpha1.MeshiOSProfile{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: tt.name}, Spec: v1alpha1.MeshiOSProfileSpec{YAML: tt.yaml}}, client.DryRunAll)
			if (err == nil) != tt.crd {
				t.Errorf("%s: Kubernetes takes it: %v, want %v (%v)", tt.what, err == nil, tt.crd, err)
			}
		}
	})

	// The note the API takes is what the host controller writes into
	// spec.hold.
	t.Run("a hold's note", func(t *testing.T) {
		for _, tt := range []struct {
			what, note string
			api, crd   bool
		}{
			{"empty", "", true, true},
			{"quotes", `runs "the old shop"`, true, true},
			{"256 bytes", strings.Repeat("n", v1alpha1.MaxHoldNote), true, true},
			{"257 bytes", strings.Repeat("n", v1alpha1.MaxHoldNote+1), false, false},
			{"256 characters of more bytes", strings.Repeat("é", v1alpha1.MaxHoldNote), false, true},
			{"a newline", "two\nlines", false, false},
			{"a tab", "two\twords", false, false},
			{"delete", "a\x7fb", false, false},
			{"a C1 control", "a\u0085b", false, false},
			{"a line separator", "a\u2028b", true, true},
		} {
			_, problems := v1alpha1.CheckParams(v1alpha1.ActionHold, map[string]string{v1alpha1.ParamNote: tt.note})
			if got := len(problems) == 0; got != tt.api {
				t.Errorf("%s: the API takes it: %v, want %v (%v)", tt.what, got, tt.api, problems)
			}
			err := dryRunHostSpec(func(s *v1alpha1.MeshiHostSpec) {
				s.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, Note: tt.note}
			})
			if got := err == nil; got != tt.crd {
				t.Errorf("%s: Kubernetes takes it: %v, want %v (%v)", tt.what, got, tt.crd, err)
			}
		}
	})

	// What the API refuses on a held host, and what it never checks (a
	// claim), the CRD refuses too, whoever writes.
	t.Run("a held host", func(t *testing.T) {
		hold := &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, By: "user:bob", At: mtime(t0)}
		for want, mod := range map[string]func(*v1alpha1.MeshiHostSpec){
			"a held host cannot be claimed; release it first": func(s *v1alpha1.MeshiHostSpec) {
				s.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Name: "worker-1"}
			},
			"a held host cannot be archived; release it first": func(s *v1alpha1.MeshiHostSpec) {
				s.Archive = &v1alpha1.HostArchive{ArchivedAt: metav1.NewTime(t0)}
			},
		} {
			if err := dryRunHostSpec(mod); err != nil {
				t.Errorf("without the hold: %v", err)
			}
			err := dryRunHostSpec(func(s *v1alpha1.MeshiHostSpec) { mod(s); s.Hold = hold })
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%v, want %q", err, want)
			}
		}
		if err := dryRunHostSpec(func(s *v1alpha1.MeshiHostSpec) { s.Hold, s.Maintenance = hold, true }); err != nil {
			t.Errorf("held and in maintenance: %v", err)
		}
	})

	t.Run("OS profiles through the API", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "admin"), adminToken)
		opts := Options{Client: c, TokensDir: dir, DefaultNamespace: namespace, Version: "v0.1.0-test"}
		withStorage(t, osprofiletest.New())(&opts)
		srv, err := New(opts)
		if err != nil {
			t.Fatal(err)
		}
		e := &testEnv{t: t, srv: srv, client: c, handler: srv.Handler(), dir: dir}
		at := "/api/v1/osprofiles/" + namespace + "/web"

		// a check stores nothing
		rec := e.admin(http.MethodPost, "/api/v1/osprofiles?dryRun=true", map[string]any{"name": "web", "yaml": webProfile})
		expectStatus(t, rec, http.StatusOK)
		if p := decode[OSProfile](t, rec); p.Valid.Status != "True" || !p.Checked {
			t.Errorf("checked %+v", p)
		}
		expectStatus(t, e.admin(http.MethodGet, at, nil), http.StatusNotFound)

		expectStatus(t, e.admin(http.MethodPost, "/api/v1/osprofiles", map[string]any{"name": "web", "yaml": webProfile}), http.StatusCreated)
		expectError(t, e.admin(http.MethodPost, "/api/v1/osprofiles?dryRun=true", map[string]any{"name": "web", "yaml": webProfile}), http.StatusConflict, CodeConflict)
		changed := strings.Replace(webProfile, "ubuntu-24.04", "archlinux", 1)
		rec = e.admin(http.MethodPatch, at+"?dryRun=true", map[string]any{"yaml": changed})
		expectStatus(t, rec, http.StatusOK)
		if p := decode[OSProfile](t, rec); p.OS != "archlinux" || p.YAML != changed {
			t.Errorf("checked change %+v", p)
		}
		if got := e.getOSProfile(namespace, "web"); got.Spec.YAML != webProfile || got.Generation != 1 {
			t.Errorf("a check changed the profile: generation %d, %q", got.Generation, got.Spec.YAML)
		}

		// a checked profile is unchecked once its YAML changes
		p := e.getOSProfile(namespace, "web")
		p.Status.ObservedGeneration = p.Generation
		p.Status.Conditions = []metav1.Condition{condition(v1alpha1.ConditionValid, metav1.ConditionTrue, osprofile.ReasonValid, "")}
		if err := c.Status().Update(ctx, p); err != nil {
			t.Fatal(err)
		}
		if got := decode[OSProfile](t, e.admin(http.MethodGet, at, nil)); !got.Checked {
			t.Errorf("not checked: %+v", got)
		}
		rec = e.admin(http.MethodPatch, at, map[string]any{"yaml": changed})
		expectStatus(t, rec, http.StatusOK)
		if got := decode[OSProfile](t, rec); got.Checked || got.YAML != changed {
			t.Errorf("changed %+v", got)
		}
		expectStatus(t, e.admin(http.MethodDelete, at, nil), http.StatusNoContent)
		expectStatus(t, e.admin(http.MethodGet, at, nil), http.StatusNotFound)
	})
}

// TestOlderCRDRefusesPriceAndSince: on a cluster whose MeshiHost CRD
// predates spec.price and spec.since (crds.install false, the CRDs not
// applied before the upgrade), the API's PATCH fails naming the CRD
// instead of losing the fields, which a plain write would.
func TestOlderCRDRefusesPriceAndSince(t *testing.T) {
	dir := t.TempDir()
	files, err := filepath.Glob(filepath.Join(crdDir, "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("CRDs in %s: %v %v", crdDir, files, err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(f, "_meshihosts.yaml") {
			var crd map[string]any
			if err := yaml.Unmarshal(data, &crd); err != nil {
				t.Fatal(err)
			}
			for _, v := range crd["spec"].(map[string]any)["versions"].([]any) {
				schema := v.(map[string]any)["schema"].(map[string]any)["openAPIV3Schema"].(map[string]any)
				spec := schema["properties"].(map[string]any)["spec"].(map[string]any)["properties"].(map[string]any)
				if spec["price"] == nil || spec["since"] == nil {
					t.Fatal("the CRD has no spec.price or spec.since to take away")
				}
				delete(spec, "price")
				delete(spec, "since")
			}
			if data, err = yaml.Marshal(crd); err != nil {
				t.Fatal(err)
			}
		}
		writeFile(t, filepath.Join(dir, filepath.Base(f)), string(data))
	}
	c := crdClientWith(t, dir)
	ctx := context.Background()
	nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "meshi-test-"}}
	if err := c.Create(ctx, nsObj); err != nil {
		t.Fatal(err)
	}
	namespace := nsObj.Name
	h := bareHost(namespace, "robot-main", "2345678")
	h.CreationTimestamp = metav1.Time{}
	if err := c.Create(ctx, h); err != nil {
		t.Fatal(err)
	}
	tokens := t.TempDir()
	writeFile(t, filepath.Join(tokens, "admin"), adminToken)
	srv, err := New(Options{Client: c, TokensDir: tokens, DefaultNamespace: namespace, Version: "v0.1.0-test"})
	if err != nil {
		t.Fatal(err)
	}
	e := &testEnv{t: t, srv: srv, client: c, handler: srv.Handler(), dir: tokens}
	path := "/api/v1/hosts/" + namespace + "/" + h.Name

	// What the old CRD knows still goes through.
	rec := e.admin(http.MethodPatch, path, map[string]any{"description": "rack 4"})
	expectStatus(t, rec, http.StatusOK)

	for body, fields := range map[string]string{
		`{"price": {"amount": 49, "currency": "EUR", "period": "month"}}`:                       "spec.price",
		`{"since": "2024-03-01", "description": "moved"}`:                                       "spec.since",
		`{"price": {"amount": 1, "currency": "EUR", "period": "month"}, "since": "2024-03-01"}`: "spec.price or spec.since",
	} {
		rec = e.admin(http.MethodPatch, path, body)
		expectError(t, rec, http.StatusInternalServerError, CodeInternal,
			"the MeshiHost CRD in the cluster (meshihosts.infrastructure.cluster.x-k8s.io) is older than meshi and does not know "+fields,
			"upgrade meshi's CRDs")
	}
	if stored := e.getHost(namespace, h.Name); stored.Spec.Description != "rack 4" {
		t.Errorf("description %q: a refused patch changed it", stored.Spec.Description)
	}

	// Without Strict, the old CRD drops the price without a word: what
	// the API's PATCH avoids.
	patch := client.RawPatch(types.MergePatchType, []byte(`{"spec":{"price":{"amount":"49.00","currency":"EUR","period":"month"}}}`))
	if err := c.Patch(ctx, &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: h.Name}}, patch); err != nil {
		t.Fatalf("a plain patch: %v", err)
	}
	if stored := e.getHost(namespace, h.Name); stored.Spec.Price != nil {
		t.Errorf("the old CRD kept spec.price %+v; this test no longer shows what Strict is for", stored.Spec.Price)
	}
}
