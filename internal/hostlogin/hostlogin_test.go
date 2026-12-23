// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hostlogin

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// planted is a password no error may hold.
const planted = "Planted-Pw-7Qx"

var hostKey = "SHA256:" + strings.Repeat("k", 43)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, v1alpha1.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// host is default/robot-main-2345678 with a login of its own.
func host(login *v1alpha1.HostLogin) *v1alpha1.MeshiHost {
	return &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-2345678", UID: "uid-of-the-host"},
		Spec:       v1alpha1.MeshiHostSpec{Login: login},
	}
}

func passwordLogin() *v1alpha1.HostLogin {
	return &v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, User: "root", Port: 22, HostKey: hostKey}
}

// byHand is a Secret somebody made for the login that login says.
func byHand(login string, data map[string]string) *corev1.Secret {
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-2345678-login"}, Data: map[string][]byte{}}
	if login != "" {
		sec.Data["login"] = []byte(login)
	}
	for k, v := range data {
		sec.Data[k] = []byte(v)
	}
	return sec
}

// made is the Secret as meshi makes it for the host.
func made() *corev1.Secret {
	sec := byHand("Password root 22 "+hostKey, map[string]string{"password": planted})
	sec.Labels = map[string]string{"meshi.zhurko.de/managed-by": "meshi", "meshi.zhurko.de/host": "robot-main-2345678"}
	sec.OwnerReferences = []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiHost", Name: "robot-main-2345678", UID: "uid-of-the-host"}}
	return sec
}

func change(sec *corev1.Secret, f func(*corev1.Secret)) *corev1.Secret {
	f(sec)
	return sec
}

// TestManaged: whose a Secret of the login's name is.
func TestManaged(t *testing.T) {
	h := host(passwordLogin())
	long := host(passwordLogin())
	long.Name = strings.Repeat("a", 100) + "-2345678"
	longs := change(made(), func(s *corev1.Secret) {
		s.Name, s.OwnerReferences[0].Name = long.Name+"-login", long.Name
		s.Labels["meshi.zhurko.de/host"] = long.Name[:63]
	})
	for _, tt := range []struct {
		name              string
		host              *v1alpha1.MeshiHost
		sec               *corev1.Secret
		managed, leftover bool
	}{
		{"no Secret", h, nil, false, false},
		{"meshi's", h, made(), true, false},
		{"meshi's, of a long name", long, longs, true, false},
		{"an earlier host's", h, change(made(), func(s *corev1.Secret) { s.OwnerReferences[0].UID = "an-earlier-one" }), false, true},
		{"an earlier host's and this one's", h, change(made(), func(s *corev1.Secret) {
			s.OwnerReferences = append([]metav1.OwnerReference{s.OwnerReferences[0]}, s.OwnerReferences...)
			s.OwnerReferences[0].UID = "an-earlier-one"
		}), true, false},
		{"made by hand", h, byHand("Password root 22 "+hostKey, map[string]string{"password": planted}), false, false},
		{"labels alone", h, change(made(), func(s *corev1.Secret) { s.OwnerReferences = nil }), false, false},
		{"the owner alone", h, change(made(), func(s *corev1.Secret) { s.Labels = nil }), false, false},
		{"without managed-by", h, change(made(), func(s *corev1.Secret) { delete(s.Labels, "meshi.zhurko.de/managed-by") }), false, false},
		{"another host's label", h, change(made(), func(s *corev1.Secret) { s.Labels["meshi.zhurko.de/host"] = "robot-main-1" }), false, false},
		{"another host's Secret", h, change(made(), func(s *corev1.Secret) { s.Name = "robot-main-1-login" }), false, false},
		{"another namespace's", h, change(made(), func(s *corev1.Secret) { s.Namespace = "team-a" }), false, false},
		{"another host owns it", h, change(made(), func(s *corev1.Secret) { s.OwnerReferences[0].Name = "robot-main-1" }), false, false},
		{"an account with the UID owns it", h, change(made(), func(s *corev1.Secret) { s.OwnerReferences[0].Kind = "MeshiAccount" }), false, false},
		{"one meshi writes for itself", h, change(made(), func(s *corev1.Secret) { s.Labels[secrets.LabelSystemSecret] = "true" }), false, false},
	} {
		if got := Managed(tt.sec, tt.host); got != tt.managed {
			t.Errorf("%s: managed %v", tt.name, got)
		}
		if got := Leftover(tt.sec, tt.host); got != tt.leftover {
			t.Errorf("%s: a leftover %v", tt.name, got)
		}
		err := Check(tt.sec, tt.host)
		if free := tt.sec == nil || tt.managed || tt.leftover; free != (err == nil) || err != nil && !errors.Is(err, ErrNotManaged) {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
	if err := Check(byHand("", nil), h); err == nil || err.Error() != "the Secret robot-main-2345678-login was not made by meshi: change it there, or delete it" {
		t.Errorf("made by hand: %v", err)
	}
}

// TestOfHost: which Secrets an account must not name.
func TestOfHost(t *testing.T) {
	for name, tt := range map[string]struct {
		sec  *corev1.Secret
		want bool
	}{
		"meshi's":         {made(), true},
		"another host's":  {change(made(), func(s *corev1.Secret) { s.Labels["meshi.zhurko.de/host"] = "robot-main-1" }), true},
		"without managed": {change(made(), func(s *corev1.Secret) { delete(s.Labels, "meshi.zhurko.de/managed-by") }), true},
		"made by hand":    {byHand("Password root 22 "+hostKey, map[string]string{"password": planted}), false},
		"an account's": {change(made(), func(s *corev1.Secret) {
			s.Labels = map[string]string{"meshi.zhurko.de/managed-by": "meshi", "meshi.zhurko.de/account": "robot-main"}
		}), false},
	} {
		if got := OfHost(tt.sec); got != tt.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestNeedsSecret(t *testing.T) {
	for auth, want := range map[string]bool{"": false, v1alpha1.LoginAccountKey: false, v1alpha1.LoginPassword: true, v1alpha1.LoginKey: true, "Later": true} {
		if got := NeedsSecret(host(&v1alpha1.HostLogin{Auth: auth})); got != want {
			t.Errorf("auth %q: %v", auth, got)
		}
	}
	if NeedsSecret(host(nil)) {
		t.Error("a host without a login")
	}
}

// load is Load with a store that holds sec (nil: nothing), in a clock of
// its own; reads is how often it read.
func load(t *testing.T, h *v1alpha1.MeshiHost, sec *corev1.Secret) (key, password string, reads int, err error) {
	t.Helper()
	b := fake.NewClientBuilder().WithScheme(testScheme(t)).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			reads++
			return c.Get(ctx, key, obj, opts...)
		},
	})
	if sec != nil {
		b = b.WithObjects(sec)
	}
	c := b.Build()
	synctest.Test(t, func(t *testing.T) {
		signer, pw, lerr := Load(t.Context(), c, h)
		if signer != nil {
			key = sshkey.Describe(signer.PublicKey(), "", "").SHA256
		}
		password, err = pw, lerr
	})
	return key, password, reads, err
}

func TestLoad(t *testing.T) {
	private, pub, err := sshkey.Generate("default", "x")
	if err != nil {
		t.Fatal(err)
	}
	print := sshkey.Describe(pub, "", "").SHA256
	keyLogin := func() *v1alpha1.HostLogin {
		return &v1alpha1.HostLogin{Auth: v1alpha1.LoginKey, User: "debian", Port: 2222}
	}
	named := "Password root 22 " + hostKey
	for _, tt := range []struct {
		name          string
		login         *v1alpha1.HostLogin
		sec           *corev1.Secret
		key, password string
		reads         int
	}{
		{"meshi's Secret", passwordLogin(), made(), "", planted, 1},
		{"one made by hand", passwordLogin(), byHand(named, map[string]string{"password": planted}), "", planted, 1},
		{"files that end in line breaks", passwordLogin(), byHand(named+"\n", map[string]string{"password": planted + "\r\n"}), "", planted, 1},
		{"one line break alone goes", passwordLogin(), byHand(named, map[string]string{"password": planted + "\n\n"}), "", planted + "\n", 1},
		{"defaults", &v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: hostKey}, byHand(named, map[string]string{"password": planted}), "", planted, 1},
		{"a key", keyLogin(), byHand("Key debian 2222", map[string]string{"ssh-privatekey": string(private)}), print, "", 1},
		{"the account's key", &v1alpha1.HostLogin{}, made(), "", "", 0},
		{"no login", nil, made(), "", "", 0},
	} {
		key, password, reads, err := load(t, host(tt.login), tt.sec)
		if err != nil || key != tt.key || password != tt.password || reads != tt.reads {
			t.Errorf("%s: key %q, %d bytes of password, %d reads, %v", tt.name, key, len(password), reads, err)
		}
	}
}

// TestLoadRefuses: a Secret that is not for exactly this login is not used,
// and no error holds what it holds.
func TestLoadRefuses(t *testing.T) {
	const name = "the Secret robot-main-2345678-login "
	text := "Password root 22 " + hostKey
	other := name + `is not for this login: set the login again, or, where you made the Secret yourself, put "` + text + `" into its key login`
	secret := map[string]string{"password": planted}
	otherLogin := func(err error) bool { return errors.Is(err, ErrOtherLogin) }
	systems := func(err error) bool {
		var refused *ispclient.Error
		return errors.Is(err, ispclient.ErrSystemSecret) && errors.As(err, &refused) && refused.Reason == ispclient.ReasonSecretNotAllowed
	}
	for _, tt := range []struct {
		name  string
		login *v1alpha1.HostLogin
		sec   *corev1.Secret
		want  string
		is    func(error) bool
		reads int
	}{
		{"none", passwordLogin(), nil, name + "of this host's login is not there: set the login again", apierrors.IsNotFound, 2},
		{"an account's credentials", passwordLogin(), byHand("", map[string]string{"username": "u", "password": planted}), other, otherLogin, 2},
		{"another user", passwordLogin(), byHand("Password debian 22 "+hostKey, secret), other, otherLogin, 2},
		{"another port", passwordLogin(), byHand("Password root 2222 "+hostKey, secret), other, otherLogin, 2},
		{"another key", passwordLogin(), byHand("Password root 22 SHA256:"+strings.Repeat("x", 43), secret), other, otherLogin, 2},
		{"no host key", passwordLogin(), byHand("Password root 22", secret), other, otherLogin, 2},
		{"another kind", passwordLogin(), byHand("Key root 22 "+hostKey, secret), other, otherLogin, 2},
		{"another case", passwordLogin(), byHand(strings.ToLower(text), secret), other, otherLogin, 2},
		{"more words", passwordLogin(), byHand(text+" ", secret), other, otherLogin, 2},
		{"one meshi writes for itself", passwordLogin(), change(made(), func(s *corev1.Secret) { s.Labels[secrets.LabelSystemSecret] = "true" }),
			name + "is one meshi writes for itself (label meshi.zhurko.de/system-secret); a host's login cannot use it", systems, 1},
		{"no password", passwordLogin(), byHand(text, map[string]string{"ssh-privatekey": planted}), name + "has no password", nil, 1},
		{"an empty password", passwordLogin(), byHand(text, map[string]string{"password": "\n"}), name + "has no password", nil, 1},
		{"no key", &v1alpha1.HostLogin{Auth: v1alpha1.LoginKey}, byHand("Key root 22", secret), name + "has no ssh-privatekey", nil, 1},
		{"no usable key", &v1alpha1.HostLogin{Auth: v1alpha1.LoginKey}, byHand("Key root 22", map[string]string{"ssh-privatekey": planted}),
			"the ssh-privatekey of secret robot-main-2345678-login is no usable private key (a key with a passphrase is not): ",
			func(err error) bool { return errors.Is(err, sshkey.ErrUnusable) }, 1},
		{"a kind of a later meshi", &v1alpha1.HostLogin{Auth: "Later"}, byHand("Later root 22", secret), `the host's login has the auth "Later", which this meshi does not know`, nil, 1},
	} {
		key, password, reads, err := load(t, host(tt.login), tt.sec)
		if err == nil || key != "" || password != "" || reads != tt.reads {
			t.Errorf("%s: key %q, %d bytes of password, %d reads, %v", tt.name, key, len(password), reads, err)
			continue
		}
		if strings.Contains(err.Error(), planted) {
			t.Errorf("%s: the error holds the value", tt.name)
		} else if got := err.Error(); got != tt.want && !(strings.HasSuffix(tt.want, ": ") && strings.HasPrefix(got, tt.want)) {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
		if tt.is != nil && !tt.is(err) {
			t.Errorf("%s: another error than it should be: %v", tt.name, err)
		}
	}
}

// TestLoadAdvice: whoever made the Secret and does what the error says has a
// Secret for the login, whatever the user is called: the error quotes the
// text as it is, and escapes nothing in it.
func TestLoadAdvice(t *testing.T) {
	for _, user := range []string{"debian", "jürgen", `CORP\admin`, `o"brien`, "a\u200bb"} {
		h := host(&v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, User: user, Port: 2222, HostKey: hostKey})
		sec := byHand("root", map[string]string{"password": planted})
		_, _, _, err := load(t, h, sec)
		if !errors.Is(err, ErrOtherLogin) {
			t.Errorf("user %q: %v", user, err)
			continue
		}
		_, advice, _ := strings.Cut(err.Error(), `put "`)
		text, found := strings.CutSuffix(advice, `" into its key login`)
		if !found {
			t.Errorf("user %q: no text to put in: %v", user, err)
			continue
		}
		sec.Data["login"] = []byte(text)
		if _, password, _, err := load(t, h, sec); err != nil || password != planted {
			t.Errorf("user %q: after doing what the error said: %v", user, err)
		}
	}
}

// TestLoadWaits: a login that starts between the two writes of the API, the
// host's and the Secret's, reads the Secret a second time. A login that was
// given up does not wait.
func TestLoadWaits(t *testing.T) {
	h := host(passwordLogin())
	old := change(made(), func(s *corev1.Secret) { s.Data["login"] = []byte("Password root 2222 " + hostKey) })
	for name, before := range map[string]*corev1.Secret{"no Secret yet": nil, "the login before": old} {
		b := fake.NewClientBuilder().WithScheme(testScheme(t))
		if before != nil {
			b = b.WithObjects(before.DeepCopy())
		}
		c := b.Build()
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			time.AfterFunc(secondLook/2, func() {
				have, err := Read(t.Context(), c, h)
				if err == nil {
					err = Put(t.Context(), c, h, have, []byte(planted))
				}
				if err != nil {
					t.Errorf("%s: %v", name, err)
				}
			})
			_, password, err := Load(t.Context(), c, h)
			if err != nil || password != planted || time.Since(start) != secondLook {
				t.Errorf("%s: %v after %s", name, err, time.Since(start))
			}
		})
	}

	c := fake.NewClientBuilder().WithScheme(testScheme(t)).Build()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), secondLook/2)
		defer cancel()
		if _, _, err := Load(ctx, c, h); err == nil || time.Since(start) != secondLook/2 {
			t.Errorf("given up: %v after %s", err, time.Since(start))
		}
	})
}

// TestLoadReadFails: an API server that does not answer is no word about the
// login.
func TestLoadReadFails(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return apierrors.NewForbidden(corev1.Resource("secrets"), "robot-main-2345678-login", errors.New("no rights"))
		},
	}).Build()
	_, _, err := Load(t.Context(), c, host(passwordLogin()))
	if !apierrors.IsForbidden(err) || !strings.HasPrefix(err.Error(), "reading the Secret robot-main-2345678-login: ") {
		t.Errorf("%v", err)
	}
}

// TestPutLeftover: the Secret of an earlier host of the name goes, and the
// new one is this host's. The one of a login that needs none goes alone.
func TestPutLeftover(t *testing.T) {
	for _, login := range []*v1alpha1.HostLogin{passwordLogin(), {}} {
		h := host(login)
		left := change(made(), func(s *corev1.Secret) {
			s.OwnerReferences[0].UID, s.UID, s.Data["password"] = "an-earlier-one", "uid-of-the-leftover", []byte("the-earlier-one")
		})
		c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(left).Build()
		have, err := Read(t.Context(), c, h)
		if err != nil || !Leftover(have, h) {
			t.Fatalf("%+v, %v", have, err)
		}
		if err := Put(t.Context(), c, h, have, []byte(planted)); err != nil {
			t.Fatal(err)
		}
		got, err := Read(t.Context(), c, h)
		if err != nil {
			t.Fatal(err)
		}
		if want := NeedsSecret(h); Managed(got, h) != want || want && string(got.Data["password"]) != planted || !want && got != nil {
			t.Errorf("auth %q: owners %+v", login.Auth, got)
		}
	}
}

// TestPutRefused: a Secret made by hand is left alone whatever the login is,
// and an API server that refuses the Secret may quote it.
func TestPutRefused(t *testing.T) {
	theirs := byHand("Password root 22 "+hostKey, map[string]string{"password": "their-own"})
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(theirs).Build()
	for _, login := range []*v1alpha1.HostLogin{passwordLogin(), {}} {
		h := host(login)
		have, err := Read(t.Context(), c, h)
		if err != nil {
			t.Fatal(err)
		}
		if err := Put(t.Context(), c, h, have, []byte(planted)); !errors.Is(err, ErrNotManaged) {
			t.Errorf("auth %q: %v", login.Auth, err)
		}
		if got, err := Read(t.Context(), c, h); err != nil || got == nil || !bytes.Equal(got.Data["password"], []byte("their-own")) {
			t.Errorf("auth %q: the Secret changed (%v)", login.Auth, err)
		}
	}

	if err := Put(t.Context(), c, host(passwordLogin()), nil, nil); err == nil || err.Error() != "the host's login has no password to put into the Secret robot-main-2345678-login" {
		t.Errorf("nothing to put: %v", err)
	}

	invalid := apierrors.NewInvalid(corev1.SchemeGroupVersion.WithKind("Secret").GroupKind(), "robot-main-2345678-login",
		field.ErrorList{field.Invalid(field.NewPath("data"), planted, "is not allowed")})
	refusing := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(made()).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error { return invalid },
		Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error { return invalid },
	}).Build()
	h := host(passwordLogin())
	have, err := Read(t.Context(), refusing, h)
	if err != nil {
		t.Fatal(err)
	}
	for name, have := range map[string]*corev1.Secret{"create": nil, "update": have} {
		if err := Put(t.Context(), refusing, h, have, []byte(planted)); err == nil || strings.Contains(err.Error(), planted) || !strings.Contains(err.Error(), "robot-main-2345678-login: the API server refused it (Invalid)") {
			t.Errorf("%s: an error without the name, or with the value", name)
		}
	}
}

// TestTidy: the Secret of a login that the host does not have any more goes,
// and nothing else: not one that somebody made, and not the one of a login
// that somebody sets while Tidy reads.
func TestTidy(t *testing.T) {
	key := &v1alpha1.HostLogin{Auth: v1alpha1.LoginKey, User: "root", Port: 22}
	store := func(login *v1alpha1.HostLogin) func(*testing.T, client.Client) {
		return func(t *testing.T, c client.Client) {
			var h v1alpha1.MeshiHost
			if err := c.Get(t.Context(), client.ObjectKeyFromObject(host(nil)), &h); err != nil {
				t.Fatal(err)
			}
			h.Spec.Login = login
			if err := c.Update(t.Context(), &h); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tt := range []struct {
		name string
		// login is what the host in the store has, whose copy that Tidy is
		// given has none
		login *v1alpha1.HostLogin
		sec   *corev1.Secret
		// between changes the store after the Secret was read, and last
		// after the host was.
		between, last func(*testing.T, client.Client)
		stays         bool
		conflict      bool
	}{
		{name: "no Secret"},
		{name: "a removed login's", sec: made()},
		{name: "a login with the account's key", login: &v1alpha1.HostLogin{Auth: v1alpha1.LoginAccountKey, User: "debian", Port: 22}, sec: made()},
		{name: "a login that the copy does not have yet", login: passwordLogin(), sec: made(), stays: true},
		{name: "made by hand", sec: byHand("Password root 22 "+hostKey, map[string]string{"password": planted}), stays: true},
		{name: "an earlier host's", sec: change(made(), func(s *corev1.Secret) { s.OwnerReferences[0].UID = "an-earlier-one" }), stays: true},
		{name: "a login set after the Secret was read", sec: made(), between: store(key), stays: true},
		{name: "the host is gone", sec: made(), between: func(t *testing.T, c client.Client) {
			if err := c.Delete(t.Context(), host(nil)); err != nil {
				t.Fatal(err)
			}
		}, stays: true},
		{name: "a login set after the host was read", sec: made(), last: func(t *testing.T, c client.Client) {
			store(key)(t, c)
			h := host(key)
			have, err := Read(t.Context(), c, h)
			if err == nil {
				err = Put(t.Context(), c, h, have, []byte("the new one's"))
			}
			if err != nil {
				t.Fatal(err)
			}
		}, stays: true, conflict: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			objs := []client.Object{host(tt.login)}
			if tt.sec != nil {
				objs = append(objs, tt.sec)
			}
			c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
			reader := interceptor.NewClient(c, interceptor.Funcs{Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				err := cl.Get(ctx, key, obj, opts...)
				then := tt.last
				if _, ok := obj.(*corev1.Secret); ok {
					then = tt.between
				}
				if then != nil {
					then(t, c)
				}
				return err
			}})
			if err := Tidy(t.Context(), reader, c, host(nil)); apierrors.IsConflict(err) != tt.conflict || err != nil && !tt.conflict {
				t.Errorf("%v", err)
			}
			if sec, err := Read(t.Context(), c, host(nil)); err != nil || (sec != nil) != tt.stays {
				t.Errorf("the Secret is there: %v (%v), want %v", sec != nil, err, tt.stays)
			}
		})
	}

	// a store that does not answer for the host deletes nothing
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(made()).Build()
	reader := interceptor.NewClient(c, interceptor.Funcs{Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*v1alpha1.MeshiHost); ok {
			return apierrors.NewServiceUnavailable("the store does not answer")
		}
		return cl.Get(ctx, key, obj, opts...)
	}})
	if err := Tidy(t.Context(), reader, c, host(nil)); !apierrors.IsServiceUnavailable(err) || !strings.HasPrefix(err.Error(), "reading the MeshiHost default/robot-main-2345678: ") {
		t.Errorf("%v", err)
	}
	if sec, err := Read(t.Context(), c, host(nil)); err != nil || sec == nil {
		t.Errorf("the Secret is gone (%v)", err)
	}
}
