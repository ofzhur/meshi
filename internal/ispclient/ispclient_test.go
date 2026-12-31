// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package ispclient

import (
	"context"
	"errors"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/ofzhur/ump/pkg/provider"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/secrets"
)

func TestSettingsFromSecret(t *testing.T) {
	got, err := SettingsFromSecret(v1alpha1.ProviderHetznerRobot, map[string][]byte{
		"login": []byte("#ws+example\n"), "password": []byte("pa ss\r\n"), "url": []byte("http://192.0.2.1:8080"), "note": []byte("ignored"),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"login": "#ws+example", "password": "pa ss", "url": "http://192.0.2.1:8080"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	got, err = SettingsFromSecret(v1alpha1.ProviderHetznerCloud, map[string][]byte{"token": []byte("abc\n\n")})
	if err != nil || got["token"] != "abc\n" {
		t.Errorf("only one newline is trimmed: %q, %v", got["token"], err)
	}

	_, err = SettingsFromSecret(v1alpha1.ProviderHetznerRobot, map[string][]byte{"login": []byte("x"), "password": []byte("\n")})
	if err == nil || err.Error() != "hetzner-robot needs the keys login and password: missing password" {
		t.Errorf("missing password: %v", err)
	}
	_, err = SettingsFromSecret(v1alpha1.ProviderHetznerCloud, nil)
	if err == nil || !strings.Contains(err.Error(), "missing token") {
		t.Errorf("missing token: %v", err)
	}
	_, err = SettingsFromSecret("vultr", map[string][]byte{"token": []byte("x")})
	if err == nil || !strings.Contains(err.Error(), `"vultr" is not supported`) {
		t.Errorf("unsupported type: %v", err)
	}
}

// TestSettingsFromSecretURL: url must be an absolute http or https URL,
// refused before any request with an error that does not repeat it (it
// may hold a proxy's credentials).
func TestSettingsFromSecretURL(t *testing.T) {
	for _, u := range []string{"https://proxy.example:8443/robot", "http://127.0.0.1:2", "http://[2001:db8::1]:8080"} {
		if _, err := SettingsFromSecret(v1alpha1.ProviderHetznerCloud, map[string][]byte{"token": []byte("abc"), "url": []byte(u)}); err != nil {
			t.Errorf("url %q: %v", u, err)
		}
	}
	for _, u := range []string{"api.example.com", "ftp://files.example/robot", "https://", "https:///v1", "://x", "https://user:s3cret@proxy.example:%zz"} {
		_, err := SettingsFromSecret(v1alpha1.ProviderHetznerCloud, map[string][]byte{"token": []byte("abc"), "url": []byte(u)})
		if err == nil || !strings.Contains(err.Error(), "url") {
			t.Errorf("url %q: %v", u, err)
		} else if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("the error repeats the url: %v", err)
		}
	}
}

func scheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func account(typ v1alpha1.ProviderType, secret string) *v1alpha1.MeshiAccount {
	return &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "main", UID: "uid-1", Generation: 1},
		Spec:       v1alpha1.MeshiAccountSpec{Type: typ, CredentialsRef: v1alpha1.SecretReference{Name: secret}},
	}
}

func TestCacheGet(t *testing.T) {
	cloud := fakehetzner.NewDefaultCloud("tok")
	srv := httptest.NewServer(cloud)
	defer srv.Close()
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "main-credentials"},
		Data:       map[string][]byte{"token": []byte("tok\n"), "url": []byte(srv.URL)},
	}
	c := fake.NewClientBuilder().WithScheme(scheme(t)).WithObjects(secret).Build()
	cache := New(c, Options{})
	ctx := context.Background()
	acct := account(v1alpha1.ProviderHetznerCloud, "main-credentials")

	a, err := cache.Get(ctx, acct)
	if err != nil {
		t.Fatal(err)
	}
	if a.Type != v1alpha1.ProviderHetznerCloud || a.Name != "main" || a.Namespace != "default" || a.Provider.Account() != "main" {
		t.Errorf("account: %+v", a)
	}
	caps := a.Capabilities()
	if len(caps) == 0 || caps[0] != "inventory" || !a.Has(provider.CapHardware) || !a.Has(provider.CapPower) {
		t.Errorf("capabilities %v", caps)
	}
	ms, err := a.Provider.(provider.Inventory).List(ctx)
	if err != nil || len(ms) != 8 {
		t.Fatalf("listing through the built provider: %d, %v", len(ms), err)
	}

	if b, err := cache.Get(ctx, acct); err != nil || b != a {
		t.Errorf("unchanged account and secret: rebuilt (%v)", err)
	}
	acct.Generation = 2
	b, err := cache.Get(ctx, acct)
	if err != nil || b == a {
		t.Errorf("new generation: not rebuilt (%v)", err)
	}
	secret.Data["token"] = []byte("other")
	if err := c.Update(ctx, secret); err != nil {
		t.Fatal(err)
	}
	d, err := cache.Get(ctx, acct)
	if err != nil || d == b {
		t.Fatalf("new secret version: not rebuilt (%v)", err)
	}
	if _, err := d.Provider.(provider.Inventory).List(ctx); err == nil {
		t.Error("the rotated (wrong) token was not used")
	}
	if d.slots != a.slots || d.kept != a.kept {
		t.Error("a rebuilt account must share the slots and the lock of the old one")
	}
	key := types.NamespacedName{Namespace: "default", Name: "main"}
	cache.Rebuild(key)
	f, err := cache.Get(ctx, acct)
	if err != nil || f == d || f.Provider == d.Provider {
		t.Errorf("after Rebuild: not built again (%v)", err)
	}
	if f.slots != d.slots || f.kept != d.kept {
		t.Error("Rebuild must keep the slots and the lock")
	}
	cache.Forget(key)
	e, err := cache.Get(ctx, acct)
	if err != nil || e == f {
		t.Errorf("after Forget: %v", err)
	}
	if e.slots == f.slots || e.kept == f.kept {
		t.Error("Forget must drop the slots and the lock")
	}
}

func TestCacheDefaultURLs(t *testing.T) {
	cloud := fakehetzner.NewDefaultCloud("tok")
	srv := httptest.NewServer(cloud)
	defer srv.Close()
	other := fakehetzner.NewDefaultCloud("tok")
	otherSrv := httptest.NewServer(other)
	defer otherSrv.Close()
	c := fake.NewClientBuilder().WithScheme(scheme(t)).WithObjects(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "no-url"}, Data: map[string][]byte{"token": []byte("tok")}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "own-url"}, Data: map[string][]byte{"token": []byte("tok"), "url": []byte(otherSrv.URL)}},
	).Build()
	cache := New(c, Options{DefaultURLs: map[v1alpha1.ProviderType]string{v1alpha1.ProviderHetznerCloud: srv.URL}})
	ctx := context.Background()

	// A Secret without url: the default URL is used.
	a, err := cache.Get(ctx, account(v1alpha1.ProviderHetznerCloud, "no-url"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Provider.(provider.Inventory).List(ctx); err != nil {
		t.Fatalf("listing through the default URL: %v", err)
	}
	if cloud.TotalRequests() == 0 {
		t.Error("the default URL's fake got no request")
	}

	// A Secret with its own url keeps it.
	acct := account(v1alpha1.ProviderHetznerCloud, "own-url")
	acct.Name, acct.UID = "own", "uid-2"
	b, err := cache.Get(ctx, acct)
	if err != nil {
		t.Fatal(err)
	}
	before := cloud.TotalRequests()
	if _, err := b.Provider.(provider.Inventory).List(ctx); err != nil {
		t.Fatalf("listing through the Secret's URL: %v", err)
	}
	if other.TotalRequests() == 0 || cloud.TotalRequests() != before {
		t.Errorf("the Secret's url was not used: its fake got %d requests, the default's %d more", other.TotalRequests(), cloud.TotalRequests()-before)
	}
}

func TestCacheErrors(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(scheme(t)).WithObjects(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "half"},
		Data:       map[string][]byte{"login": []byte("#ws+x")},
	}).Build()
	cache := New(c, Options{})
	ctx := context.Background()
	for _, tc := range []struct {
		acct   *v1alpha1.MeshiAccount
		reason string
		msg    string
	}{
		{account(v1alpha1.ProviderHetznerRobot, "nope"), ReasonSecretNotFound, "account default/main: the credentials secret default/nope does not exist"},
		{account(v1alpha1.ProviderHetznerRobot, "half"), ReasonInvalidSecret, "missing password"},
		{account("ovh", "half"), ReasonUnsupportedType, `provider type "ovh" is not supported (supported: hetzner-robot, hetzner-cloud)`},
	} {
		_, err := cache.Get(ctx, tc.acct)
		var e *Error
		if !errors.As(err, &e) || e.Reason != tc.reason || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: got %v", tc.reason, err)
		}
	}
}

func TestCacheSystemSecret(t *testing.T) {
	// A Secret meshi writes for itself, and that of a host's own login, is
	// refused whatever the label's value, before its data is read: the
	// message names the Secret and the label, never a value.
	const refused = "account default/main: the credentials secret default/meshi-keyring: "
	for _, tc := range []struct {
		label, value string
		is           error
		want         string
	}{
		{secrets.LabelSystemSecret, "true", ErrSystemSecret, "it is a Secret meshi writes for itself (label meshi.zhurko.de/system-secret); an account cannot use it"},
		{secrets.LabelSystemSecret, "", ErrSystemSecret, "it is a Secret meshi writes for itself (label meshi.zhurko.de/system-secret); an account cannot use it"},
		{v1alpha1.LabelHost, "main-2345678", ErrHostSecret, "it is a Secret that meshi made for a host (label meshi.zhurko.de/host); an account cannot use it"},
	} {
		c := fake.NewClientBuilder().WithScheme(scheme(t)).WithObjects(&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "meshi-keyring", Labels: map[string]string{tc.label: tc.value}},
			Data:       map[string][]byte{"token": []byte("system-value-1")},
		}).Build()
		_, err := New(c, Options{}).Get(context.Background(), account(v1alpha1.ProviderHetznerCloud, "meshi-keyring"))
		var e *Error
		if !errors.As(err, &e) || e.Reason != ReasonSecretNotAllowed || !errors.Is(err, tc.is) {
			t.Fatalf("label %s=%q: got %v", tc.label, tc.value, err)
		}
		if err.Error() != refused+tc.want || strings.Contains(err.Error(), "system-value-1") {
			t.Errorf("label %s=%q: message %q, want %q", tc.label, tc.value, err, refused+tc.want)
		}
	}
}

func TestCheckAccountSecret(t *testing.T) {
	for _, tc := range []struct {
		labels map[string]string
		want   error
	}{
		{nil, nil},
		{map[string]string{v1alpha1.LabelAccount: "main"}, nil},
		{map[string]string{secrets.LabelSystemSecret: secrets.SystemSecretValue}, ErrSystemSecret},
		{map[string]string{secrets.LabelSystemSecret: "false"}, ErrSystemSecret},
		{map[string]string{v1alpha1.LabelManagedBy: "meshi", v1alpha1.LabelHost: "main-2345678"}, ErrHostSecret},
		{map[string]string{v1alpha1.LabelHost: ""}, ErrHostSecret},
	} {
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Labels: tc.labels}}
		if err := CheckAccountSecret(sec); !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
			t.Errorf("labels %v: got %v, want %v", tc.labels, err, tc.want)
		}
	}
}

// failingReader fails every read.
type failingReader struct{ client.Reader }

func (failingReader) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return errors.New("connection refused")
}

func TestCacheUnreadableSecret(t *testing.T) {
	_, err := New(failingReader{}, Options{}).Get(context.Background(), account(v1alpha1.ProviderHetznerCloud, "s"))
	var e *Error
	if !errors.As(err, &e) || e.Reason != ReasonSecretUnreadable || !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("got %v", err)
	}
}

func TestDo(t *testing.T) {
	a := &Account{Name: "main", Namespace: "default", slots: make(chan struct{}, 2)}
	var running, peak atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = a.Do(context.Background(), func(context.Context) error {
				n := running.Add(1)
				for {
					p := peak.Load()
					if n <= p || peak.CompareAndSwap(p, n) {
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
				running.Add(-1)
				return nil
			})
		}()
	}
	wg.Wait()
	if peak.Load() != 2 {
		t.Errorf("peak concurrency %d, want 2", peak.Load())
	}

	a.slots <- struct{}{}
	a.slots <- struct{}{}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := a.Do(ctx, func(context.Context) error { t.Error("ran without a slot"); return nil })
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "default/main") {
		t.Errorf("full slots: %v", err)
	}
	want := errors.New("boom")
	<-a.slots
	if err := a.Do(context.Background(), func(context.Context) error { return want }); err != want {
		t.Errorf("fn's error: %v", err)
	}
}

// TestChangeAndRead checks that a Change call never overlaps a Read call
// of the same account, while Read calls overlap each other.
func TestChangeAndRead(t *testing.T) {
	a := &Account{Name: "main", Namespace: "default", slots: make(chan struct{}, 4), kept: &sync.RWMutex{}}
	var changing, reading, readPeak atomic.Int32
	var overlaps atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%4 == 0 {
				_ = a.Change(context.Background(), func(context.Context) error {
					changing.Add(1)
					if reading.Load() > 0 {
						overlaps.Add(1)
					}
					time.Sleep(10 * time.Millisecond)
					if reading.Load() > 0 {
						overlaps.Add(1)
					}
					changing.Add(-1)
					return nil
				})
				return
			}
			_ = a.Read(context.Background(), func(context.Context) error {
				n := reading.Add(1)
				if changing.Load() > 0 {
					overlaps.Add(1)
				}
				for {
					p := readPeak.Load()
					if n <= p || readPeak.CompareAndSwap(p, n) {
						break
					}
				}
				time.Sleep(10 * time.Millisecond)
				reading.Add(-1)
				return nil
			})
		}()
	}
	wg.Wait()
	if overlaps.Load() != 0 {
		t.Errorf("a change overlapped a read %d times", overlaps.Load())
	}
	if readPeak.Load() < 2 {
		t.Errorf("reads ran one at a time (peak %d)", readPeak.Load())
	}

	// A read waits for the change that runs, and then sees it.
	started, release := make(chan struct{}), make(chan struct{})
	var value atomic.Int32
	go func() {
		_ = a.Change(context.Background(), func(context.Context) error {
			close(started)
			<-release
			value.Store(1)
			return nil
		})
	}()
	<-started
	// A plain call of the account does not wait for the change.
	if err := a.Do(context.Background(), func(context.Context) error { return nil }); err != nil {
		t.Errorf("Do during a change: %v", err)
	}
	read := make(chan int32)
	go func() {
		_ = a.Read(context.Background(), func(context.Context) error {
			read <- value.Load()
			return nil
		})
	}()
	select {
	case got := <-read:
		t.Fatalf("a read ran during the change (saw %d)", got)
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	if got := <-read; got != 1 {
		t.Errorf("the read after the change saw %d, want 1", got)
	}
}

func TestMachine(t *testing.T) {
	h := &v1alpha1.MeshiHost{
		Spec: v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "robot-main"}, ServerID: "2345601"},
		Status: v1alpha1.MeshiHostStatus{
			Provider: v1alpha1.ProviderInfo{Type: v1alpha1.ProviderHetznerRobot, ServerName: "fsn-worker-01", Kind: "bare-metal",
				Product: "AX41-NVMe", Location: "fsn1-dc14", Status: "running", Arch: "amd64", Labels: map[string]string{"a": "b"}},
			Addresses: v1alpha1.HostAddresses{IPv4: "192.0.2.11", IPv6: "2001:db8:10:1::/64"},
		},
	}
	want := provider.Machine{Provider: "hetzner-robot", Account: "robot-main", ID: "2345601", Name: "fsn-worker-01", Kind: provider.KindBareMetal,
		Arch: "amd64", IPv4: "192.0.2.11", IPv6: "2001:db8:10:1::/64", Location: "fsn1-dc14", Product: "AX41-NVMe", Status: "running",
		Labels: map[string]string{"a": "b"}}
	got := Machine(h)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	got.Labels["a"] = "c"
	if h.Status.Provider.Labels["a"] != "b" {
		t.Error("the machine shares the host's labels")
	}
}
