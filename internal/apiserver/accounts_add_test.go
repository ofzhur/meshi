// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/testenv"
)

// What a request to add an account gives, and what must be nowhere but in the
// Secrets.
const (
	givenToken    = "given-token-7f3a"
	givenPassword = "given-password-91bc"
)

// addsAccount is a request that makes three Secrets and the account cloud-main.
func addsAccount() map[string]any {
	return map[string]any{
		"name": "cloud-main", "type": "hetzner-cloud", "credentials": map[string]string{"token": givenToken},
		"inspection": map[string]any{"password": givenPassword},
	}
}

// unsureErrors are errors after which a write may be stored, or not.
func unsureErrors() map[string]error {
	return map[string]error{
		"the database does not say":  inprocess.Unknown("no answer to the COMMIT"),
		"the API server's time":      apierrors.NewTimeoutError("request did not complete within the allotted timeout", 0),
		"a server timeout":           apierrors.NewServerTimeout(schema.GroupResource{Resource: "meshiaccounts"}, "create", 1),
		"an internal error":          apierrors.NewInternalError(errors.New("etcdserver: request timed out")),
		"service unavailable":        apierrors.NewServiceUnavailable("the server is currently unable to handle the request"),
		"the connection is cut":      &url.Error{Op: "Post", URL: "https://192.0.2.1:6443/apis", Err: io.ErrUnexpectedEOF},
		"the request's own time":     &url.Error{Op: "Post", URL: "https://192.0.2.1:6443/apis", Err: context.DeadlineExceeded},
		"the client repeated itself": apierrors.NewAlreadyExists(schema.GroupResource{Resource: "meshiaccounts"}, "cloud-main"),
	}
}

// refusals are errors after which a write is not stored for certain.
func refusals() map[string]error {
	return map[string]error{
		"the database is away": inprocess.Failure(http.StatusServiceUnavailable, "the database did not answer in time"),
		"the database is full": inprocess.Failure(http.StatusInternalServerError, "the disk is full"),
		"forbidden":            apierrors.NewForbidden(schema.GroupResource{Resource: "meshiaccounts"}, "cloud-main", errors.New("no right")),
		"invalid":              apierrors.NewInvalid(schema.GroupKind{Kind: "MeshiAccount"}, "cloud-main", field.ErrorList{field.Required(field.NewPath("spec"), "")}),
		"too many requests":    apierrors.NewTooManyRequests("later", 1),
	}
}

// storeOf is what the store does with the writes and reads of a test; nil: as
// usual. write is given what does the write.
type storeOf struct {
	// made is called before the account is written; its error is the answer then.
	made    func(acct *v1alpha1.MeshiAccount) error
	account func(write func() error) error
	secret  func(name string, write func() error) error
	owner   func(write func() error) error
	remove  func(obj client.Object, write func() error) error
	read    func(obj client.Object) error
	reads   int
	// inHand is a write that nobody has an answer to yet: the next one waits
	// for it, also a dry run, and a read does not show it.
	inHand func() error
}

func (s *storeOf) funcs() *interceptor.Funcs {
	return &interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			write := func() error { return c.Create(ctx, obj, opts...) }
			acct, account := obj.(*v1alpha1.MeshiAccount)
			_, secret := obj.(*corev1.Secret)
			if late := s.inHand; late != nil {
				s.inHand = nil
				if err := late(); err != nil {
					return err
				}
			}
			switch {
			case len(new(client.CreateOptions).ApplyOptions(opts).DryRun) > 0:
			case account && s.made != nil:
				if err := s.made(acct); err != nil {
					return err
				}
			case account && s.account != nil:
				return s.account(write)
			case secret && s.secret != nil:
				return s.secret(obj.GetName(), write)
			}
			return write()
		},
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			write := func() error { return c.Patch(ctx, obj, patch, opts...) }
			if _, ok := obj.(*corev1.Secret); ok && s.owner != nil {
				return s.owner(write)
			}
			return write()
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			write := func() error { return c.Delete(ctx, obj, opts...) }
			if only := new(client.DeleteOptions).ApplyOptions(opts).Preconditions; only != nil && only.UID != nil {
				// (the fake client does not look at it)
				there := obj.DeepCopyObject().(client.Object)
				if err := c.Get(ctx, client.ObjectKeyFromObject(obj), there); err != nil {
					return err
				} else if there.GetUID() != *only.UID {
					return apierrors.NewConflict(schema.GroupResource{}, obj.GetName(), errors.New("another UID"))
				}
			}
			if s.remove != nil {
				return s.remove(obj, write)
			}
			return write()
		},
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if ctx.Value(liveKey{}) == nil {
				return c.Get(ctx, key, obj, opts...)
			}
			s.reads++
			if s.read != nil {
				if err := s.read(obj); err != nil {
					return err
				}
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}
}

// storeEnv is a server on a store that does what s says; reads past the cache
// count, and may fail.
func storeEnv(t *testing.T, s *storeOf, objs ...client.Object) *testEnv {
	t.Helper()
	return newEnvWith(t, envConfig{interceptors: s.funcs(), opts: func(o *Options) { o.APIReader = liveReader{o.Client} }}, objs...)
}

// add asks for the account, in the time of a bubble: a store that does not
// answer is asked for a while.
func (e *testEnv) add(body any) *httptest.ResponseRecorder {
	e.t.Helper()
	var rec *httptest.ResponseRecorder
	synctest.Test(e.t, func(*testing.T) { rec = e.admin(http.MethodPost, "/api/v1/accounts", body) })
	if text := rec.Body.String() + strings.Join(e.logs.all(), "\n"); strings.Contains(text, givenToken) || strings.Contains(text, givenPassword) {
		e.t.Errorf("the answer or the log has what was given: %s", text)
	}
	return rec
}

// addedSecrets are the names of the Secrets of a new account cloud-main.
var addedSecrets = []string{"cloud-main-credentials", "cloud-main-ssh", "cloud-main-ssh-password"}

// expectSecrets checks which of them are there.
func (e *testEnv) expectSecrets(want ...string) {
	e.t.Helper()
	var list corev1.SecretList
	if err := e.client.List(context.Background(), &list); err != nil {
		e.t.Fatal(err)
	}
	var got []string
	for i := range list.Items {
		got = append(got, list.Items[i].Name)
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		e.t.Errorf("the Secrets %q are there, want %q", got, want)
	}
}

// expectAdded checks that the account is there with all that it was given, and
// that its Secrets go with it.
func (e *testEnv) expectAdded(rec *httptest.ResponseRecorder, namespace string) {
	e.t.Helper()
	expectStatus(e.t, rec, http.StatusCreated)
	acct := e.getAccount(namespace, "cloud-main")
	if out := decode[Account](e.t, rec); out.Name != acct.Name || !out.CreatedAt.Equal(acct.CreationTimestamp.Time) || out.SSH == nil {
		e.t.Errorf("the answer is %+v", out)
	}
	for _, name := range addedSecrets {
		sec, ok := e.getSecret(namespace, name)
		if !ok {
			e.t.Errorf("the Secret %s is gone", name)
			continue
		}
		if len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].UID != acct.UID {
			e.t.Errorf("the Secret %s belongs to %+v", name, sec.OwnerReferences)
		}
	}
	if sec, ok := e.getSecret(namespace, addedSecrets[0]); ok && string(sec.Data["token"]) != givenToken {
		e.t.Error("the account has other credentials than those it was given")
	}
}

// expectNoAccount checks that the account is not there.
func (e *testEnv) expectNoAccount() {
	e.t.Helper()
	var list v1alpha1.MeshiAccountList
	if err := e.client.List(context.Background(), &list); err != nil {
		e.t.Fatal(err)
	}
	if len(list.Items) != 0 {
		e.t.Errorf("accounts are there: %+v", list.Items)
	}
}

// expectNamed checks that the answer and the log name what may be left.
func (e *testEnv) expectNamed(rec *httptest.ResponseRecorder, names ...string) {
	e.t.Helper()
	logs := strings.Join(e.logs.all(), "\n")
	for _, name := range names {
		if !strings.Contains(rec.Body.String(), "secret default/"+name) || !strings.Contains(logs, "default/"+name) {
			e.t.Errorf("the Secret %s is not named: %s\n%s", name, rec.Body.String(), logs)
		}
	}
}

// TestAddAccountWithoutAnAnswer: the write of the account ends with an error
// that does not say whether it was stored.
func TestAddAccountWithoutAnAnswer(t *testing.T) {
	for name, unsure := range unsureErrors() {
		t.Run(name, func(t *testing.T) {
			t.Run("it is there", func(t *testing.T) {
				e := storeEnv(t, &storeOf{account: func(write func() error) error { return errors.Join(write(), unsure) }})
				e.expectAdded(e.add(addsAccount()), "default")
			})
			t.Run("it is not there", func(t *testing.T) {
				e := storeEnv(t, &storeOf{account: func(func() error) error { return unsure }})
				rec := e.add(addsAccount())
				if rec.Code < 400 || strings.Contains(rec.Body.String(), inprocess.UnknownMessage) {
					t.Errorf("answer %d: %s", rec.Code, rec.Body.String())
				}
				e.expectNoAccount()
				e.expectSecrets()
			})
			t.Run("the store fails for good", func(t *testing.T) {
				s := &storeOf{read: func(client.Object) error { return errors.New("connection refused") }}
				s.account = func(write func() error) error { return errors.Join(write(), unsure) }
				e := storeEnv(t, s)
				rec := e.add(addsAccount())
				if name == "the client repeated itself" {
					expectError(t, rec, http.StatusConflict, CodeConflict, "meshiaccount default/cloud-main already exists, and cannot be read now")
				} else {
					expectError(t, rec, http.StatusServiceUnavailable, CodeUnavailable, "nobody knows whether meshiaccount default/cloud-main was created", "Look before you try again")
				}
				e.expectNamed(rec, addedSecrets...)
				e.expectSecrets(addedSecrets...)
			})
			t.Run("the store fails for a moment", func(t *testing.T) {
				s := &storeOf{account: func(write func() error) error { return errors.Join(write(), unsure) }}
				fails := 3
				s.read = func(client.Object) error {
					if fails--; fails >= 0 {
						return apierrors.NewServiceUnavailable("not yet")
					}
					return nil
				}
				e := storeEnv(t, s)
				e.expectAdded(e.add(addsAccount()), "default")
			})
		})
	}
}

// TestAddAccountInHand: the database still has the write of the account, or of a
// Secret, in hand when the API looks whether it is there.
func TestAddAccountInHand(t *testing.T) {
	late := inprocess.Unknown("no answer to the COMMIT")
	t.Run("the account", func(t *testing.T) {
		s := &storeOf{}
		s.account = func(write func() error) error { s.inHand = write; return late }
		e := storeEnv(t, s)
		e.expectAdded(e.add(addsAccount()), "default")
	})
	t.Run("an account without Secrets of its own", func(t *testing.T) {
		s := &storeOf{}
		s.account = func(write func() error) error { s.inHand = write; return late }
		e := storeEnv(t, s, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "theirs"}, Data: map[string][]byte{"token": []byte(givenToken)}})
		expectStatus(t, e.add(map[string]any{"name": "cloud-main", "type": "hetzner-cloud", "existingSecret": "theirs"}), http.StatusCreated)
		e.getAccount("default", "cloud-main")
	})
	t.Run("a Secret", func(t *testing.T) {
		s := &storeOf{}
		s.secret = func(name string, write func() error) error {
			if name == "cloud-main-ssh" {
				s.inHand = write
				return late
			}
			return write()
		}
		e := storeEnv(t, s)
		rec := e.add(addsAccount())
		expectError(t, rec, http.StatusServiceUnavailable, CodeUnavailable, "there was no answer to the write of secret default/cloud-main-ssh")
		e.expectNamed(rec, "cloud-main-ssh")
		e.expectSecrets("cloud-main-ssh")
	})
}

// TestAddAccountRefused: an error that says that nothing was stored needs no
// look, and leaves nothing.
func TestAddAccountRefused(t *testing.T) {
	for name, refusal := range refusals() {
		t.Run(name, func(t *testing.T) {
			s := &storeOf{account: func(func() error) error { return refusal }}
			e := storeEnv(t, s)
			if rec := e.add(addsAccount()); rec.Code < 400 {
				t.Errorf("answer %d: %s", rec.Code, rec.Body.String())
			}
			if s.reads != 0 {
				t.Errorf("%d reads", s.reads)
			}
			e.expectNoAccount()
			e.expectSecrets()
		})
	}
}

// TestAddAccountOlderCRD: a CRD older than meshi refuses a setting that it lacks. The
// answer names it, needs no look, and no Secret is left.
func TestAddAccountOlderCRD(t *testing.T) {
	const older = "the MeshiAccount CRD in the cluster (meshiaccounts.infrastructure.cluster.x-k8s.io) is older than meshi and does not know "
	for name, tt := range map[string]struct{ unknown, says string }{
		"new servers":    {`unknown field "spec.acquisition.rescue.newServers"`, "spec.acquisition.rescue.newServers; upgrade meshi's CRDs (docs/install.md), then try again, or send acquisition.rescue.newServers: false"},
		"rescue":         {`unknown field "spec.acquisition.rescue"`, "spec.acquisition.rescue; upgrade meshi's CRDs (docs/install.md), then try again, or send acquisition.rescue: null"},
		"key":            {`unknown field "spec.inspection.registerKey"`, "spec.inspection.registerKey; upgrade meshi's CRDs (docs/install.md), then try again, or send registerKey: false"},
		"rescue and key": {`unknown field "spec.acquisition.rescue", unknown field "spec.inspection.registerKey"`, "spec.acquisition.rescue; upgrade"},
	} {
		t.Run(name, func(t *testing.T) {
			s := &storeOf{account: func(func() error) error { return apierrors.NewBadRequest("strict decoding error: " + tt.unknown) }}
			e := storeEnv(t, s)
			body := addsAccount()
			body["acquisition"] = map[string]any{"enabled": true, "rescue": map[string]any{"required": true, "newServers": true, "trustFirstHostKey": true}}
			expectError(t, e.add(body), http.StatusInternalServerError, CodeInternal, older+tt.says)
			if s.reads != 0 {
				t.Errorf("%d reads", s.reads)
			}
			e.expectNoAccount()
			e.expectSecrets()
		})
	}
}

// TestAddAccountAlone: a store that works sees the writes that it always saw,
// and no question.
func TestAddAccountAlone(t *testing.T) {
	var writes []string
	note := func(what string, write func() error) error { writes = append(writes, what); return write() }
	s := &storeOf{
		account: func(write func() error) error { return note("account", write) },
		secret:  func(name string, write func() error) error { return note(name, write) },
		owner:   func(write func() error) error { return note("owner", write) },
		remove:  func(_ client.Object, write func() error) error { return note("delete", write) },
	}
	e := storeEnv(t, s)
	e.expectAdded(e.add(addsAccount()), "default")
	if got, want := strings.Join(writes, " "), strings.Join(addedSecrets, " ")+" account owner owner owner"; got != want {
		t.Errorf("the writes were %q, want %q", got, want)
	}
	if s.reads != 0 {
		t.Errorf("%d reads", s.reads)
	}
}

// TestAddAccountOfOneName: somebody else makes an account of the name while the
// request makes its Secrets.
func TestAddAccountOfOneName(t *testing.T) {
	for name, tt := range map[string]struct {
		theirs func(a *v1alpha1.MeshiAccount)
		stay   []string
	}{
		"with credentials of its own": {theirs: func(a *v1alpha1.MeshiAccount) { a.Spec.CredentialsRef.Name = "their-credentials" }},
		"that names a Secret of this request": {
			theirs: func(a *v1alpha1.MeshiAccount) { a.Spec.CredentialsRef.Name = "cloud-main-credentials" },
			stay:   []string{"cloud-main-credentials"},
		},
	} {
		for _, unsure := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "", true: ", and no answer"}[unsure], func(t *testing.T) {
				var e *testEnv
				s := &storeOf{}
				s.account = func(write func() error) error {
					s.account = nil
					acct := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "cloud-main"}, Spec: v1alpha1.MeshiAccountSpec{Type: v1alpha1.ProviderHetznerCloud}}
					tt.theirs(acct)
					if err := e.client.Create(context.Background(), acct); err != nil {
						t.Fatal(err)
					}
					if unsure {
						return apierrors.NewTimeoutError("no answer", 0)
					}
					return write()
				}
				e = storeEnv(t, s)
				rec := e.add(addsAccount())
				if len(tt.stay) == 0 {
					expectError(t, rec, http.StatusConflict, CodeConflict, "meshiaccount default/cloud-main already exists")
				} else {
					expectError(t, rec, http.StatusConflict, CodeConflict, "meshiaccount default/cloud-main is there with other settings than these")
				}
				e.expectNamed(rec, tt.stay...)
				e.expectSecrets(tt.stay...)
				if a := e.getAccount("default", "cloud-main"); a.Spec.Inspection != nil {
					t.Errorf("the account of somebody else is %+v", a.Spec)
				}
			})
		}
	}
	t.Run("somebody changed the account of this request", func(t *testing.T) {
		var e *testEnv
		s := &storeOf{account: func(write func() error) error {
			err := write()
			acct := e.getAccount("default", "cloud-main")
			acct.Spec.Paused = true
			if err := errors.Join(err, e.client.Update(context.Background(), acct)); err != nil {
				t.Fatal(err)
			}
			return apierrors.NewTimeoutError("no answer", 0)
		}}
		e = storeEnv(t, s)
		rec := e.add(addsAccount())
		expectError(t, rec, http.StatusConflict, CodeConflict, "meshiaccount default/cloud-main is there with other settings than these")
		e.expectNamed(rec, addedSecrets...)
		e.expectSecrets(addedSecrets...)
	})
	t.Run("somebody wrote into a Secret", func(t *testing.T) {
		var e *testEnv
		s := &storeOf{account: func(func() error) error {
			sec, _ := e.getSecret("default", "cloud-main-credentials")
			sec.Data["token"] = []byte("theirs")
			if err := e.client.Update(context.Background(), sec); err != nil {
				t.Fatal(err)
			}
			return apierrors.NewForbidden(schema.GroupResource{}, "cloud-main", errors.New("no right"))
		}}
		e = storeEnv(t, s)
		if rec := e.add(addsAccount()); rec.Code < 400 {
			t.Errorf("answer %d: %s", rec.Code, rec.Body.String())
		}
		e.expectSecrets("cloud-main-credentials")
	})
}

// TestAddAccountSecretWithoutAnAnswer: the write of its second Secret ends with
// an error. The first one goes; the second one, when it may be there, is named.
func TestAddAccountSecretWithoutAnAnswer(t *testing.T) {
	second := func(err error, stored bool) *storeOf {
		return &storeOf{secret: func(name string, write func() error) error {
			switch {
			case name != "cloud-main-ssh":
				return write()
			case stored:
				return errors.Join(write(), err)
			}
			return err
		}}
	}
	for name, unsure := range unsureErrors() {
		if name == "the client repeated itself" {
			continue // as one that was there before: 409
		}
		t.Run(name, func(t *testing.T) {
			t.Run("it is there", func(t *testing.T) {
				e := storeEnv(t, second(unsure, true))
				rec := e.add(addsAccount())
				expectError(t, rec, http.StatusServiceUnavailable, CodeUnavailable, "meshiaccount default/cloud-main was not created: there was no answer to the write of secret default/cloud-main-ssh")
				e.expectNamed(rec, "cloud-main-ssh")
				e.expectNoAccount()
				e.expectSecrets("cloud-main-ssh")
			})
			t.Run("it is not there", func(t *testing.T) {
				e := storeEnv(t, second(unsure, false))
				rec := e.add(addsAccount())
				if rec.Code < 400 || strings.Contains(rec.Body.String(), "delete") || strings.Contains(rec.Body.String(), inprocess.UnknownMessage) {
					t.Errorf("answer %d: %s", rec.Code, rec.Body.String())
				}
				e.expectNoAccount()
				e.expectSecrets()
			})
		})
	}
}

// TestAddAccountWithoutOwner: the account is there, and its Secrets cannot be
// given to it. They go only once it is gone.
func TestAddAccountWithoutOwner(t *testing.T) {
	away := apierrors.NewServiceUnavailable("away")
	noOwner := func(func() error) error { return inprocess.Unknown("no answer") }
	isAccount := func(obj client.Object) bool { _, ok := obj.(*v1alpha1.MeshiAccount); return ok }
	t.Run("the account goes", func(t *testing.T) {
		e := storeEnv(t, &storeOf{owner: noOwner})
		rec := e.add(addsAccount())
		expectError(t, rec, http.StatusServiceUnavailable, CodeUnavailable, "meshiaccount default/cloud-main was not created")
		e.expectNoAccount()
		e.expectSecrets()
	})
	t.Run("the account goes without an answer", func(t *testing.T) {
		e := storeEnv(t, &storeOf{owner: noOwner, remove: func(obj client.Object, write func() error) error {
			if isAccount(obj) {
				return errors.Join(write(), away)
			}
			return write()
		}})
		if rec := e.add(addsAccount()); rec.Code < 400 {
			t.Errorf("answer %d: %s", rec.Code, rec.Body.String())
		}
		e.expectNoAccount()
		e.expectSecrets()
	})
	t.Run("the account stays", func(t *testing.T) {
		e := storeEnv(t, &storeOf{owner: noOwner, remove: func(obj client.Object, write func() error) error {
			if isAccount(obj) {
				return away
			}
			return write()
		}})
		rec := e.add(addsAccount())
		expectError(t, rec, http.StatusServiceUnavailable, CodeUnavailable, "meshiaccount default/cloud-main was created with its credentials")
		e.expectNamed(rec, addedSecrets...)
		e.expectSecrets(addedSecrets...)
		e.getAccount("default", "cloud-main")
	})
	t.Run("somebody else's took its place", func(t *testing.T) {
		var e *testEnv
		theirs := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "cloud-main"}, Spec: v1alpha1.MeshiAccountSpec{Type: v1alpha1.ProviderHetznerCloud}}
		s := &storeOf{}
		s.owner = func(func() error) error {
			s.owner = nil
			theirs.Spec.CredentialsRef.Name = "cloud-main-credentials"
			if err := errors.Join(e.client.Delete(context.Background(), e.getAccount("default", "cloud-main")), e.client.Create(context.Background(), theirs)); err != nil {
				t.Fatal(err)
			}
			return inprocess.Unknown("no answer")
		}
		e = storeEnv(t, s)
		rec := e.add(addsAccount())
		expectError(t, rec, http.StatusConflict, CodeConflict, "meshiaccount default/cloud-main is there with other settings than these")
		if a := e.getAccount("default", "cloud-main"); a.UID != theirs.UID {
			t.Errorf("the account is %+v", a)
		}
		e.expectSecrets("cloud-main-credentials")
	})
}

// TestAddAccountMadeByAnother: somebody else makes the same account, with the
// Secrets that the request makes, at the same time. The request is answered as
// if it had made it. Where the Secrets cannot be given to the account then, it is
// not deleted: it may not be the request's.
func TestAddAccountMadeByAnother(t *testing.T) {
	for _, unsure := range []bool{false, true} {
		for _, fails := range []bool{false, true} {
			t.Run(fmt.Sprintf("no answer %v, the owner fails %v", unsure, fails), func(t *testing.T) {
				var e *testEnv
				s := &storeOf{}
				s.made = func(acct *v1alpha1.MeshiAccount) error {
					s.made = nil
					theirs := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: acct.Namespace, Name: acct.Name, Annotations: maps.Clone(acct.Annotations)}, Spec: *acct.Spec.DeepCopy()}
					if err := e.client.Create(context.Background(), theirs); err != nil {
						t.Fatal(err)
					}
					if unsure {
						return apierrors.NewTimeoutError("no answer", 0)
					}
					return nil
				}
				if fails {
					s.owner = func(func() error) error { return apierrors.NewServiceUnavailable("away") }
				}
				e = storeEnv(t, s)
				rec := e.add(addsAccount())
				if !fails {
					e.expectAdded(rec, "default")
					return
				}
				expectError(t, rec, http.StatusServiceUnavailable, CodeUnavailable, "meshiaccount default/cloud-main was created with its credentials, but a write after that failed")
				e.expectNamed(rec, addedSecrets...)
				e.expectSecrets(addedSecrets...)
				e.getAccount("default", "cloud-main")
			})
		}
	}
}

// TestAddAccountSecretsStay: Secrets that cannot be deleted are named.
func TestAddAccountSecretsStay(t *testing.T) {
	e := storeEnv(t, &storeOf{
		account: func(func() error) error {
			return apierrors.NewForbidden(schema.GroupResource{}, "cloud-main", errors.New("no right"))
		},
		remove: func(obj client.Object, write func() error) error {
			if obj.GetName() == "cloud-main-ssh" {
				return apierrors.NewServiceUnavailable("away")
			}
			return write()
		},
	})
	rec := e.add(addsAccount())
	expectError(t, rec, http.StatusInternalServerError, CodeInternal, "secret default/cloud-main-ssh of this request could not be deleted: delete what is left before you try again")
	e.expectNamed(rec, "cloud-main-ssh")
	e.expectSecrets("cloud-main-ssh")
}

// cutTransport loses the answers to some requests: the client gets an error
// instead, as when a connection breaks.
type cutTransport struct {
	http.RoundTripper
	// cut says of a request whether it reaches the store, and with lost that
	// its answer does not reach the client.
	cut func(req *http.Request) (reaches, lost bool)
	// status, when set, is the code of the answer that comes instead of an
	// error of the connection.
	status int
}

func (c *cutTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	reaches, lost := c.cut(req)
	if reaches {
		resp, err := c.RoundTripper.RoundTrip(req)
		if err != nil || !lost {
			return resp, err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	} else if req.Body != nil {
		_ = req.Body.Close()
	}
	if c.status == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	body := `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Timeout","code":504,"message":"request did not complete within the allotted timeout"}`
	return &http.Response{
		StatusCode: c.status, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader([]byte(body))), ContentLength: int64(len(body)), Request: req,
	}, nil
}

// TestAddAccountOnTheStore adds an account while the store's answers are lost,
// on an API server and on the databases.
func TestAddAccountOnTheStore(t *testing.T) {
	testenv.Need(t)
	env := &testenv.Environment{CRDDirectoryPaths: []string{crdDir}, ErrorIfCRDPathMissing: true}
	c := storeClient(t, env)
	cut := &cutTransport{}
	cfg := rest.CopyConfig(env.Config)
	cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper { cut.RoundTripper = rt; return cut })
	cutting, err := client.NewWithWatch(cfg, client.Options{Scheme: testScheme(t)})
	if err != nil {
		t.Fatal(err)
	}
	isAccount := func(req *http.Request) bool {
		return req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/meshiaccounts") && !req.URL.Query().Has("dryRun")
	}
	for name, tt := range map[string]struct {
		status        int
		reaches, away bool
	}{
		"the answer is lost":                     {reaches: true},
		"the server's time is over, it is there": {reaches: true, status: http.StatusGatewayTimeout},
		"the request is lost":                    {},
		"the server's time is over":              {status: http.StatusGatewayTimeout},
		"the store is away from then on":         {reaches: true, away: true},
	} {
		t.Run(name, func(t *testing.T) {
			nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "meshi-test-"}}
			if err := testenv.CreateNamespace(t.Context(), c, nsObj); err != nil {
				t.Fatal(err)
			}
			gone := false
			cut.status = tt.status
			cut.cut = func(req *http.Request) (bool, bool) {
				if isAccount(req) {
					gone = tt.away
					return tt.reaches, true
				}
				return !gone, gone
			}
			tokens := t.TempDir()
			writeFile(t, tokens+"/admin", adminToken)
			logs := &lineLog{}
			srv, err := New(Options{Client: cutting, APIReader: cutting, TokensDir: tokens, DefaultNamespace: nsObj.Name, Version: "v0.1.0-test", Log: logs.logger()})
			if err != nil {
				t.Fatal(err)
			}
			e := &testEnv{t: t, srv: srv, client: c, handler: srv.Handler(), dir: tokens, logs: logs}
			rec := e.admin(http.MethodPost, "/api/v1/accounts", addsAccount())
			if tt.reaches && !tt.away {
				e.expectAdded(rec, nsObj.Name)
				return
			}
			expectStatus(t, rec, map[bool]int{true: http.StatusServiceUnavailable, false: rec.Code}[tt.away])
			if rec.Code < 400 {
				t.Errorf("answer %d: %s", rec.Code, rec.Body.String())
			}
			for _, name := range addedSecrets {
				if _, there := e.getSecret(nsObj.Name, name); there != tt.away {
					t.Errorf("the Secret %s is there: %v", name, there)
				} else if there && !strings.Contains(rec.Body.String(), "secret "+nsObj.Name+"/"+name) {
					t.Errorf("the Secret %s is not named: %s", name, rec.Body.String())
				}
			}
			var a v1alpha1.MeshiAccount
			if err := c.Get(t.Context(), client.ObjectKey{Namespace: nsObj.Name, Name: "cloud-main"}, &a); (err == nil) != tt.reaches {
				t.Errorf("the account: %v", err)
			}
			if text := rec.Body.String() + strings.Join(logs.all(), "\n"); strings.Contains(text, givenToken) || strings.Contains(text, givenPassword) {
				t.Errorf("the answer or the log has what was given: %s", text)
			}
		})
	}
}
