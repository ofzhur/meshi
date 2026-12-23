// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/ump/pkg/provider"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// The credentials of the accounts of these tests.
const (
	keyLogin     = "#ws+meshikey"
	keyPassword  = "robot-password-5Zt2Qw"
	keyToken     = "cloud-token-8Hn4Lx"
	keyReadToken = "cloud-read-token-3Vb7"
)

// keyISP is a fake ISP with one server that these tests look at through its
// keys.
type keyISP struct {
	typ   v1alpha1.ProviderType
	robot *fakehetzner.Robot
	cloud *fakehetzner.Cloud
	url   string

	mu sync.Mutex
	// before runs before the fake answers a request; true: it answered
	// itself.
	before func(w http.ResponseWriter, req *http.Request) bool
}

func newKeyISP(t *testing.T, typ v1alpha1.ProviderType) *keyISP {
	t.Helper()
	p := &keyISP{typ: typ}
	if typ == cloudType {
		p.cloud = fakehetzner.NewCloud(keyToken, fakehetzner.DefaultCloud()[:1])
		p.cloud.SetActionDuration(0)
	} else {
		servers, catalog := fakehetzner.DefaultRobot()
		p.robot = fakehetzner.NewRobot(keyLogin, keyPassword, servers[:1], catalog)
	}
	p.url = newServer(t, http.HandlerFunc(p.serve))
	return p
}

func (p *keyISP) serve(w http.ResponseWriter, req *http.Request) {
	p.mu.Lock()
	before := p.before
	p.mu.Unlock()
	if before != nil && before(w, req) {
		return
	}
	if p.cloud != nil {
		p.cloud.ServeHTTP(w, req)
		return
	}
	p.robot.ServeHTTP(w, req)
}

// onRequest has fn see every request before the ISP answers it.
func (p *keyISP) onRequest(fn func(w http.ResponseWriter, req *http.Request) bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.before = fn
}

// atRegistration runs fn once, before the ISP takes a key; the ISP answers
// when it has returned.
func (p *keyISP) atRegistration(fn func()) {
	once := sync.OnceFunc(fn)
	p.onRequest(func(_ http.ResponseWriter, req *http.Request) bool {
		if req.Method == http.MethodPost && req.URL.Path == p.path() {
			once()
		}
		return false
	})
}

// path is where the ISP keeps the keys.
func (p *keyISP) path() string {
	if p.cloud != nil {
		return "/ssh_keys"
	}
	return "/key"
}

// listPath is where the ISP lists the servers.
func (p *keyISP) listPath() string {
	if p.cloud != nil {
		return "/servers"
	}
	return "/server"
}

func (p *keyISP) credentials() map[string]string {
	if p.cloud != nil {
		return map[string]string{"token": keyToken, "url": p.url}
	}
	return map[string]string{"login": keyLogin, "password": keyPassword, "url": p.url}
}

func (p *keyISP) keys() map[string]string {
	if p.cloud != nil {
		return p.cloud.Keys()
	}
	return p.robot.Keys()
}

func (p *keyISP) put(t *testing.T, name string, key sshkey.Public) {
	t.Helper()
	err := error(nil)
	if p.cloud != nil {
		err = p.cloud.PutKey(name, key.Line)
	} else {
		err = p.robot.PutKey(name, key.Line)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (p *keyISP) remove(t *testing.T, key sshkey.Public) {
	t.Helper()
	if p.cloud != nil && !p.cloud.RemoveKey(key.MD5) || p.robot != nil && !p.robot.RemoveKey(key.MD5) {
		t.Fatalf("the ISP has no key %s to remove", key.MD5)
	}
}

func (p *keyISP) fail(f fakehetzner.Failure) {
	if p.cloud != nil {
		p.cloud.Fail(f)
		return
	}
	p.robot.Fail(f)
}

func (p *keyISP) clearFailures() {
	if p.cloud != nil {
		p.cloud.ClearFailures()
		return
	}
	p.robot.ClearFailures()
}

// requests is how many requests about its keys the ISP got.
func (p *keyISP) requests() int {
	if p.cloud != nil {
		return p.cloud.Requests(p.path())
	}
	return p.robot.Requests(p.path())
}

// md5Digits are the digits a key's name at the ISP ends with.
func md5Digits(md5 string) string { return strings.ReplaceAll(md5, ":", "")[:8] }

// keyAccount makes an account of the ISP with a key that meshi made, which
// its syncs keep there.
func (s *testSuite) keyAccount(t *testing.T, ns, name string, p *keyISP, mutate func(*v1alpha1.MeshiAccount)) sshkey.Public {
	t.Helper()
	priv, pub := testKey(t, ns, name)
	s.keySecret(t, ns, name+"-ssh", map[string][]byte{v1alpha1.SSHPrivateKey: priv}, managedLabels(name))
	s.keySecret(t, ns, name+"-credentials", bytesOf(p.credentials()), nil)
	s.account(t, ns, name, p.typ, name+"-credentials", func(a *v1alpha1.MeshiAccount) {
		a.Annotations = map[string]string{v1alpha1.AnnotationSSHKey: sshkey.Annotation(true, pub)}
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: name + "-ssh"}, RegisterKey: true}
		if mutate != nil {
			mutate(a)
		}
	})
	return sshkey.Describe(pub, ns, name)
}

func bytesOf(m map[string]string) map[string][]byte {
	out := map[string][]byte{}
	for k, v := range m {
		out[k] = []byte(v)
	}
	return out
}

// newKey gives an account a new key as "New key…" does: the Secret, then the
// annotation.
func (s *testSuite) newKey(t *testing.T, ns, name string) sshkey.Public {
	t.Helper()
	priv, pub := testKey(t, ns, name)
	s.keySecret(t, ns, name+"-ssh", map[string][]byte{v1alpha1.SSHPrivateKey: priv}, managedLabels(name))
	s.annotateKey(t, ns, name, sshkey.Annotation(true, pub))
	return sshkey.Describe(pub, ns, name)
}

// waitKey waits until the account has a key and what the last sync found
// out about it at the ISP is want.
func (s *testSuite) waitKey(t *testing.T, ns, name string, key sshkey.Public, want v1alpha1.SSHKeyAtISP) *v1alpha1.MeshiAccount {
	t.Helper()
	return s.waitAccount(t, ns, name, fmt.Sprintf("the key at the ISP %+v", want), func(a *v1alpha1.MeshiAccount) error {
		st := a.Status.SSH
		if st == nil || st.FingerprintSHA256 != key.SHA256 || st.AtISP == nil || *st.AtISP != want {
			return fmt.Errorf("status.ssh %s, conditions %+v", asJSON(st), a.Status.Conditions)
		}
		return nil
	})
}

func asJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// listed is what an account's status lists, without the times.
func listed(a *v1alpha1.MeshiAccount) []v1alpha1.KeyAtISP {
	out := []v1alpha1.KeyAtISP{}
	for _, k := range a.Status.KeysAtISP {
		k.RegisteredAt = nil
		out = append(out, k)
	}
	return out
}

func entry(key sshkey.Public, name string) v1alpha1.KeyAtISP {
	return v1alpha1.KeyAtISP{FingerprintMD5: key.MD5, FingerprintSHA256: key.SHA256, Name: name}
}

func expectListed(t *testing.T, a *v1alpha1.MeshiAccount, want ...v1alpha1.KeyAtISP) {
	t.Helper()
	if got := listed(a); !slices.Equal(got, want) {
		t.Errorf("status.keysAtISP %+v, want %+v", got, want)
	}
}

func expectKeys(t *testing.T, p *keyISP, want map[string]string) {
	t.Helper()
	if got := p.keys(); !reflect.DeepEqual(got, want) {
		t.Errorf("keys at the ISP %v, want %v", got, want)
	}
}

func expectSynced(t *testing.T, a *v1alpha1.MeshiAccount) {
	t.Helper()
	for typ, reason := range map[string]string{v1alpha1.ConditionReady: ReasonProviderReady, v1alpha1.ConditionSynced: ReasonSynced} {
		if err := cond(a.Status.Conditions, typ, metav1.ConditionTrue, reason); err != nil {
			t.Error(err)
		}
	}
}

// eventsOf are the account's events of a reason, with their notes.
func (s *testSuite) eventsOf(t *testing.T, ns, account, reason string) []string {
	t.Helper()
	var list eventsv1.EventList
	if err := s.c.List(context.Background(), &list, client.InNamespace(ns)); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list.Items {
		if e.Regarding.Kind == "MeshiAccount" && e.Regarding.Name == account && e.Reason == reason {
			out = append(out, e.Type+" "+e.Action+": "+e.Note)
		}
	}
	return out
}

// registrations are the audit events of keys that were registered for an
// account.
func registrations(rec *audit.MemoryRecorder, ns, account string) []audit.Event {
	var out []audit.Event
	for _, e := range rec.Events() {
		if e.Event == audit.AccountKeyRegistered && e.Target.Namespace == ns && e.Target.Name == account {
			out = append(out, e)
		}
	}
	return out
}

// TestRegisterKey: the first sync of a new account has its key at the ISP,
// and says so once; the next one looks and writes nothing. A new key follows
// without waiting for the next sync, and the old one stays.
func TestRegisterKey(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			ns := s.namespace(t)
			p := newKeyISP(t, typ)
			first := s.keyAccount(t, ns, "main", p, nil)
			name := "meshi-" + ns + "-main-" + md5Digits(first.MD5)
			acct := s.waitKey(t, ns, "main", first, v1alpha1.SSHKeyAtISP{Name: name})
			expectKeys(t, p, map[string]string{first.MD5: name})
			expectListed(t, acct, entry(first, name))
			if at := acct.Status.KeysAtISP[0].RegisteredAt; at == nil || time.Since(at.Time) > time.Minute {
				t.Errorf("registered at %v", at)
			}
			s.waitSettled(t, ns, "main", 1)
			expectSynced(t, s.waitAccount(t, ns, "main", "synced", func(a *v1alpha1.MeshiAccount) error {
				return cond(a.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionTrue, ReasonSynced)
			}))

			s.waitEvent(t, ns, "main", ReasonKeyRegistered)
			note := "Normal Sync: registered the account's SSH key at the ISP as " + name + " (" + first.SHA256 + ")"
			if got := s.eventsOf(t, ns, "main", ReasonKeyRegistered); !slices.Equal(got, []string{note}) {
				t.Errorf("events %q, want %q", got, note)
			}
			got := registrations(s.audit, ns, "main")
			if len(got) != 1 || got[0].Outcome != audit.Success || got[0].Actor != audit.SystemActor("account-controller") ||
				*got[0].Target != (audit.Target{Kind: "MeshiAccount", Namespace: ns, Name: "main"}) ||
				!reflect.DeepEqual(got[0].Details, map[string]string{"type": string(typ), "name": name, "fingerprintSHA256": first.SHA256}) {
				t.Errorf("audit events %+v", got)
			}

			// the next sync looks once
			before := p.requests()
			acct = s.syncAndWait(t, ns, "main")
			expectListed(t, acct, entry(first, name))
			if n := p.requests() - before; n != 1 {
				t.Errorf("a sync that finds the key sent %d requests for it, want 1", n)
			}

			// a new key, without a sync that anybody asked for
			second := s.newKey(t, ns, "main")
			next := "meshi-" + ns + "-main-" + md5Digits(second.MD5)
			acct = s.waitKey(t, ns, "main", second, v1alpha1.SSHKeyAtISP{Name: next})
			expectKeys(t, p, map[string]string{first.MD5: name, second.MD5: next})
			expectListed(t, acct, entry(first, name), entry(second, next))
			if got := registrations(s.audit, ns, "main"); len(got) != 2 {
				t.Errorf("%d audit events for two keys", len(got))
			}
			if got := s.eventsOf(t, ns, "main", ReasonKeyNotRegistered); len(got) > 0 {
				t.Errorf("warnings: %q", got)
			}
		})
	}
}

// TestRegisterKeyOff: without the setting no sync asks the ISP about keys,
// and neither does one of an account without a key. Turned off, what the
// last look found goes, and the key stays at the ISP.
func TestRegisterKeyOff(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			ns := s.namespace(t)
			p := newKeyISP(t, typ)
			key := s.keyAccount(t, ns, "main", p, func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.RegisterKey = false })
			s.secret(t, ns, "root-password", map[string]string{v1alpha1.SSHPassword: "pw-root-7Jk2"})
			s.keyAccount(t, ns, "password", p, func(a *v1alpha1.MeshiAccount) {
				a.Spec.Inspection = &v1alpha1.InspectionSpec{PasswordRef: &v1alpha1.SecretReference{Name: "root-password"}, RegisterKey: true}
			})
			s.keyAccount(t, ns, "none", p, func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil })
			for _, name := range []string{"main", "password", "none"} {
				a := s.syncAndWait(t, ns, name)
				expectSynced(t, a)
				if st := a.Status.SSH; st != nil && st.AtISP != nil || len(a.Status.KeysAtISP) > 0 {
					t.Errorf("%s: status.ssh %s, keysAtISP %v", name, asJSON(st), a.Status.KeysAtISP)
				}
			}
			if n := p.requests(); n != 0 {
				t.Errorf("%d requests about keys without the setting", n)
			}

			set := func(on bool) {
				s.changeAccount(t, ns, "main", func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.RegisterKey = on })
			}
			name := "meshi-" + ns + "-main-" + md5Digits(key.MD5)
			// on: the change starts a sync, which registers it
			set(true)
			s.waitKey(t, ns, "main", key, v1alpha1.SSHKeyAtISP{Name: name})
			set(false)
			acct := s.waitAccount(t, ns, "main", "nothing known of the key at the ISP", func(a *v1alpha1.MeshiAccount) error {
				if a.Status.ObservedGeneration != a.Generation || a.Status.SSH == nil || a.Status.SSH.AtISP != nil {
					return fmt.Errorf("status.ssh %s", asJSON(a.Status.SSH))
				}
				return nil
			})
			expectListed(t, acct, entry(key, name))
			expectKeys(t, p, map[string]string{key.MD5: name})
			set(true)
			expectListed(t, s.waitKey(t, ns, "main", key, v1alpha1.SSHKeyAtISP{Name: name}), entry(key, name))
			if got := registrations(s.audit, ns, "main"); len(got) != 1 {
				t.Errorf("%d audit events for one key", len(got))
			}
		})
	}
}

// TestRegisterKeyAgain: an account deleted and added again under its name
// has another key, and so another name for it at the ISP.
func TestRegisterKeyAgain(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			ns := s.namespace(t)
			p := newKeyISP(t, typ)
			want := map[string]string{}
			for range 2 {
				key := s.keyAccount(t, ns, "main", p, nil)
				name := "meshi-" + ns + "-main-" + md5Digits(key.MD5)
				want[key.MD5] = name
				acct := s.waitKey(t, ns, "main", key, v1alpha1.SSHKeyAtISP{Name: name})
				expectListed(t, acct, entry(key, name))
				if err := s.c.Delete(context.Background(), acct); err != nil {
					t.Fatal(err)
				}
			}
			expectKeys(t, p, want)
		})
	}
}

// preparedAccount makes an account that a sync has not seen yet, for a test
// that has something in its status or at the ISP before that; run lets the
// syncs begin.
func (s *testSuite) preparedAccount(t *testing.T, ns string, p *keyISP) (key sshkey.Public, run func()) {
	t.Helper()
	key = s.keyAccount(t, ns, "main", p, func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true })
	s.waitAccount(t, ns, "main", "paused, with its key", func(a *v1alpha1.MeshiAccount) error {
		if a.Status.SSH == nil || a.Status.ObservedGeneration != a.Generation {
			return errors.New("not yet")
		}
		return nil
	})
	return key, func() {
		s.changeAccount(t, ns, "main", func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = false })
	}
}

func (s *testSuite) setAccountStatus(t *testing.T, ns, name string, mutate func(*v1alpha1.MeshiAccount)) {
	t.Helper()
	acct, err := s.getAccount(ns, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := patchStatus(context.Background(), patcher{c: s.c, reader: s.c}, acct, mutate); err != nil {
		t.Fatal(err)
	}
}

// TestRegisterKeyThere: a key that the ISP has already is found by its
// fingerprint and keeps its name. The status lists it only when meshi
// registered it.
func TestRegisterKeyThere(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			for what, name := range map[string]func(ns string, key sshkey.Public) string{
				"a person's name": func(string, sshkey.Public) string { return "ops laptop" },
				// meshi stopped before it wrote it down
				"meshi's name": func(ns string, key sshkey.Public) string { return "meshi-" + ns + "-main-" + md5Digits(key.MD5) },
			} {
				t.Run(what, func(t *testing.T) {
					ns := s.namespace(t)
					p := newKeyISP(t, typ)
					key, run := s.preparedAccount(t, ns, p)
					if n := p.requests(); n != 0 {
						t.Errorf("a paused account sent %d requests about keys", n)
					}
					at := name(ns, key)
					p.put(t, at, key)
					run()
					acct := s.waitKey(t, ns, "main", key, v1alpha1.SSHKeyAtISP{Name: at})
					if what == "meshi's name" {
						expectListed(t, acct, entry(key, at))
					} else {
						expectListed(t, acct)
					}
					expectKeys(t, p, map[string]string{key.MD5: at})
					if got := registrations(s.audit, ns, "main"); len(got) > 0 || len(s.eventsOf(t, ns, "main", ReasonKeyRegistered)) > 0 {
						t.Errorf("found, and said to be registered: %+v", got)
					}
				})
			}
		})
	}
}

// TestRegisterKeyOldNames: keys that a rescue boot registered before the
// names had the digits. Robot takes one name twice; the account's own key is
// found among them, and its entry stays. An entry under another name than
// the ISP's is put right.
func TestRegisterKeyOldNames(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	p := newKeyISP(t, robotType)
	key, run := s.preparedAccount(t, ns, p)
	_, other := testKey(t, ns, "main")
	old, name := sshkey.Describe(other, ns, "main"), "meshi-"+ns+"-main"
	p.put(t, name, old)
	p.put(t, name, key)
	at := metav1.NewTime(time.Now().Add(-48 * time.Hour).Truncate(time.Second))
	entries := []v1alpha1.KeyAtISP{entry(old, name), entry(key, name)}
	for i := range entries {
		entries[i].RegisteredAt = &at
	}
	s.setAccountStatus(t, ns, "main", func(a *v1alpha1.MeshiAccount) { a.Status.KeysAtISP = slices.Clone(entries) })
	run()
	acct := s.waitKey(t, ns, "main", key, v1alpha1.SSHKeyAtISP{Name: name})
	expectListed(t, acct, entry(old, name), entry(key, name))
	if got := acct.Status.KeysAtISP[1].RegisteredAt; got == nil || !got.Time.Equal(at.Time) {
		t.Errorf("the entry's time %v, want %v", got, at)
	}
	expectKeys(t, p, map[string]string{old.MD5: name, key.MD5: name})

	p.remove(t, key)
	p.put(t, "renamed by hand", key)
	acct = s.syncAndWait(t, ns, "main")
	expectListed(t, acct, entry(old, name), entry(key, "renamed by hand"))
	if got := acct.Status.SSH.AtISP; got == nil || *got != (v1alpha1.SSHKeyAtISP{Name: "renamed by hand"}) {
		t.Errorf("the key at the ISP %+v", got)
	}
}

// TestRegisterKeySources: whatever key the account has goes to the ISP, and
// only its public half: a pasted one, one changed in its Secret by hand (from
// the next sync on) and one in a Secret of its own.
func TestRegisterKeySources(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	p := newKeyISP(t, robotType)
	var sent []string
	p.onRequest(func(_ http.ResponseWriter, req *http.Request) bool {
		if req.Method == http.MethodPost && req.URL.Path == p.path() {
			_ = req.ParseForm()
			p.mu.Lock()
			sent = append(sent, asJSON(req.PostForm))
			p.mu.Unlock()
		}
		return false
	})
	first := s.keyAccount(t, ns, "main", p, nil)
	s.waitKey(t, ns, "main", first, v1alpha1.SSHKeyAtISP{Name: "meshi-" + ns + "-main-" + md5Digits(first.MD5)})
	private := func() (ssh.PublicKey, []byte) {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		block, err := ssh.MarshalPrivateKey(priv, "somebody's comment")
		if err != nil {
			t.Fatal(err)
		}
		signer, err := ssh.NewSignerFromKey(priv)
		if err != nil {
			t.Fatal(err)
		}
		return signer.PublicKey(), pem.EncodeToMemory(block)
	}
	var privates [][]byte
	expect := func(what string, pub ssh.PublicKey, priv []byte) {
		t.Helper()
		privates = append(privates, priv)
		key := sshkey.Describe(pub, ns, "main")
		name := "meshi-" + ns + "-main-" + md5Digits(key.MD5)
		acct := s.waitKey(t, ns, "main", key, v1alpha1.SSHKeyAtISP{Name: name})
		if got := listed(acct); len(got) != len(privates)+1 || got[len(got)-1] != entry(key, name) {
			t.Errorf("%s: status.keysAtISP %+v", what, got)
		}
		if p.keys()[key.MD5] != name {
			t.Errorf("%s: keys at the ISP %v", what, p.keys())
		}
	}

	pub, priv := private()
	s.keySecret(t, ns, "main-ssh", map[string][]byte{v1alpha1.SSHPrivateKey: priv}, managedLabels("main"))
	s.annotateKey(t, ns, "main", sshkey.Annotation(false, pub))
	expect("pasted", pub, priv)

	pub, priv = private()
	s.keySecret(t, ns, "main-ssh", map[string][]byte{v1alpha1.SSHPrivateKey: priv}, managedLabels("main"))
	s.requestSync(t, ns, "main")
	expect("changed in its Secret", pub, priv)

	pub, priv = private()
	s.keySecret(t, ns, "our-key", map[string][]byte{v1alpha1.SSHPrivateKey: priv}, nil)
	s.changeAccount(t, ns, "main", func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.SSHKeyRef.Name = "our-key" })
	expect("in a Secret of its own", pub, priv)

	acct, err := s.getAccount(ns, "main")
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	posted := slices.Clone(sent)
	p.mu.Unlock()
	everything := asJSON([]any{acct, posted, registrations(s.audit, ns, "main"), s.eventsOf(t, ns, "main", ReasonKeyRegistered)})
	for _, priv := range privates {
		if strings.Contains(everything, pemBody(priv)[40:120]) || strings.Contains(everything, "somebody's comment") {
			t.Errorf("a private key or its comment went out: %s", everything)
		}
	}
	if strings.Contains(everything, keyPassword) || len(posted) != 4 {
		t.Errorf("%d registrations: %s", len(posted), everything)
	}

	// without a usable key there is nothing to register, and what was known
	// of the one before goes
	before := p.robot.Requests(p.path())
	s.changeAccount(t, ns, "main", func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.SSHKeyRef.Name = "missing" })
	s.waitSSH(t, ns, "main", &v1alpha1.AccountSSH{Message: "secret missing is not there"})
	s.syncAndWait(t, ns, "main")
	if n := p.robot.Requests(p.path()) - before; n != 0 {
		t.Errorf("%d requests about a key that is not there", n)
	}
}

// TestRegisterKeyRemoved: a key that somebody removed at the ISP is back
// after the next sync.
func TestRegisterKeyRemoved(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			ns := s.namespace(t)
			p := newKeyISP(t, typ)
			key := s.keyAccount(t, ns, "main", p, nil)
			name := "meshi-" + ns + "-main-" + md5Digits(key.MD5)
			s.waitKey(t, ns, "main", key, v1alpha1.SSHKeyAtISP{Name: name})
			p.remove(t, key)
			acct := s.syncAndWait(t, ns, "main")
			expectKeys(t, p, map[string]string{key.MD5: name})
			expectListed(t, acct, entry(key, name))
			if got := registrations(s.audit, ns, "main"); len(got) != 2 {
				t.Errorf("%d audit events for two registrations", len(got))
			}
		})
	}
}

// The messages of a key that is not at the ISP.
const (
	readTokenMessage = "the account's Hetzner Cloud token has Read permission only, so meshi cannot add the key: add the public key in the project " +
		"under Security → SSH keys, or give the account a Read & Write token; meshi looks again at the next sync"
	rateLimitMessage = "the ISP's request limit is reached; meshi looks for the key again at the next sync"
)

// TestRegisterKeyReadToken: a Hetzner Cloud token with Read permission
// cannot add the key. The account stays Synced and has its hosts; a key that
// a person added is found, and another token registers the next one.
func TestRegisterKeyReadToken(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	p := newKeyISP(t, cloudType)
	p.cloud.SetReadToken(keyReadToken)
	setToken := func(token string) {
		s.keySecret(t, ns, "main-credentials", bytesOf(map[string]string{"token": token, "url": p.url}), nil)
	}
	key, run := s.preparedAccount(t, ns, p)
	setToken(keyReadToken)
	run()
	s.waitKey(t, ns, "main", key, v1alpha1.SSHKeyAtISP{Message: readTokenMessage})
	s.waitSettled(t, ns, "main", 1)
	acct := s.syncAndWait(t, ns, "main")
	expectSynced(t, acct)
	expectListed(t, acct)
	if acct.Status.LastSyncError != "" || acct.Status.Hosts != 1 {
		t.Errorf("status %+v", acct.Status)
	}
	s.waitEvent(t, ns, "main", ReasonKeyNotRegistered)
	want := "Warning Sync: the account's SSH key meshi-" + ns + "-main-" + md5Digits(key.MD5) + " (" + key.SHA256 + "): " + readTokenMessage
	// two syncs, one message
	if got := s.eventsOf(t, ns, "main", ReasonKeyNotRegistered); !slices.Equal(got, []string{want}) {
		t.Errorf("events %q, want %q", got, want)
	}

	p.put(t, "added by hand", key)
	acct = s.syncAndWait(t, ns, "main")
	if got := acct.Status.SSH.AtISP; got == nil || *got != (v1alpha1.SSHKeyAtISP{Name: "added by hand"}) {
		t.Errorf("added by hand: %+v", got)
	}
	expectListed(t, acct)

	second := s.newKey(t, ns, "main")
	s.waitKey(t, ns, "main", second, v1alpha1.SSHKeyAtISP{Message: readTokenMessage})
	setToken(keyToken)
	acct = s.syncAndWait(t, ns, "main")
	name := "meshi-" + ns + "-main-" + md5Digits(second.MD5)
	if got := acct.Status.SSH.AtISP; got == nil || *got != (v1alpha1.SSHKeyAtISP{Name: name}) {
		t.Errorf("with another token: %+v", got)
	}
	expectListed(t, acct, entry(second, name))
}

// TestRegisterKeyFailures: what the status says when the ISP refuses the key
// or does not answer, with and without a name from an earlier look. No
// failure touches the account's conditions, and the next sync tries again.
func TestRegisterKeyFailures(t *testing.T) {
	s := needSuite(t)
	type failure struct {
		name    string
		typ     v1alpha1.ProviderType
		failure fakehetzner.Failure
		// noAnswer: the connection ends instead
		noAnswer bool
		message  string
		keeps    bool
	}
	for _, tt := range []failure{
		{name: "Robot refuses it", typ: robotType, failure: fakehetzner.Failure{Status: http.StatusBadRequest, Code: "KEY_INVALID", Message: "The key\nis invalid"},
			message: "the ISP did not take the key: hetzner-robot: The key is invalid (KEY_INVALID, HTTP 400)"},
		{name: "the project takes no more keys", typ: cloudType,
			failure: fakehetzner.Failure{Status: http.StatusForbidden, Code: "resource_limit_exceeded", Message: "project limit exceeded"},
			message: "the ISP did not take the key: hetzner-cloud: project limit exceeded (resource_limit_exceeded, HTTP 403)"},
		{name: "Robot's request limit", typ: robotType, failure: fakehetzner.Failure{Status: http.StatusForbidden, Code: "RATE_LIMIT_EXCEEDED"},
			message: rateLimitMessage, keeps: true},
		{name: "Hetzner Cloud's request limit", typ: cloudType, failure: fakehetzner.Failure{Status: http.StatusTooManyRequests, Code: "rate_limit_exceeded"},
			message: rateLimitMessage, keeps: true},
		{name: "an outage", typ: robotType, failure: fakehetzner.Failure{Status: http.StatusServiceUnavailable, Message: "Maintenance"},
			message: "meshi could not ask the ISP for the key: hetzner-robot: Maintenance (MAINTENANCE, HTTP 503); it tries again at the next sync", keeps: true},
		{name: "no answer", typ: cloudType, noAnswer: true, keeps: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ns := s.namespace(t)
			p := newKeyISP(t, tt.typ)
			failing := func(on bool) {
				switch {
				case tt.noAnswer && on:
					p.onRequest(func(w http.ResponseWriter, req *http.Request) bool {
						if req.URL.Path != p.path() {
							return false
						}
						panic(http.ErrAbortHandler)
					})
				case tt.noAnswer:
					p.onRequest(nil)
				case on:
					f := tt.failure
					f.Path = p.path()
					p.fail(f)
				default:
					p.clearFailures()
				}
			}
			check := func(what string, a *v1alpha1.MeshiAccount, name string) {
				t.Helper()
				expectSynced(t, a)
				got := a.Status.SSH.AtISP
				if got == nil || got.Name != name {
					t.Errorf("%s: the key at the ISP %+v, want the name %q", what, got, name)
					return
				}
				if tt.noAnswer {
					if !strings.HasPrefix(got.Message, "meshi could not ask the ISP for the key: ") || !strings.HasSuffix(got.Message, "; it tries again at the next sync") {
						t.Errorf("%s: message %q", what, got.Message)
					}
				} else if got.Message != tt.message {
					t.Errorf("%s: message %q, want %q", what, got.Message, tt.message)
				}
			}

			key, run := s.preparedAccount(t, ns, p)
			failing(true)
			run()
			acct := s.waitAccount(t, ns, "main", "a message about the key", func(a *v1alpha1.MeshiAccount) error {
				if a.Status.SSH == nil || a.Status.SSH.AtISP == nil || cond(a.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionTrue, ReasonSynced) != nil {
					return fmt.Errorf("status %s", asJSON(a.Status))
				}
				return nil
			})
			check("the first try", acct, "")
			s.waitSettled(t, ns, "main", 1)
			expectKeys(t, p, map[string]string{})

			failing(false)
			name := "meshi-" + ns + "-main-" + md5Digits(key.MD5)
			acct = s.syncAndWait(t, ns, "main")
			if got := acct.Status.SSH.AtISP; got == nil || *got != (v1alpha1.SSHKeyAtISP{Name: name}) {
				t.Errorf("the next sync: %+v", got)
			}

			failing(true)
			kept := ""
			if tt.keeps {
				kept = name
			}
			acct = s.syncAndWait(t, ns, "main")
			check("after it was there", acct, kept)
			expectListed(t, acct, entry(key, name))

			// The setting off and on again: nothing is known of a look then, but
			// the list still has the key that meshi registered.
			s.changeAccount(t, ns, "main", func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.RegisterKey = false })
			s.waitAccount(t, ns, "main", "nothing known of the key at the ISP", func(a *v1alpha1.MeshiAccount) error {
				if a.Status.SSH == nil || a.Status.SSH.AtISP != nil {
					return fmt.Errorf("status.ssh %s", asJSON(a.Status.SSH))
				}
				return nil
			})
			s.changeAccount(t, ns, "main", func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.RegisterKey = true })
			acct = s.waitAccount(t, ns, "main", "another look for the key", func(a *v1alpha1.MeshiAccount) error {
				if a.Status.SSH == nil || a.Status.SSH.AtISP == nil {
					return fmt.Errorf("status.ssh %s", asJSON(a.Status.SSH))
				}
				return nil
			})
			check("after the setting was off", acct, kept)
			if got := registrations(s.audit, ns, "main"); len(got) != 1 {
				t.Errorf("%d audit events for one registration", len(got))
			}
		})
	}
}

// directAccount is a sync worker on the suite's store that a test calls
// itself, for an account that the suite's own does not see.
type directAccount struct {
	t      *testing.T
	s      *testSuite
	r      *AccountReconciler
	ns     string
	key    sshkey.Public
	audit  *audit.MemoryRecorder
	events *events.FakeRecorder
	log    *errorLog
}

func (s *testSuite) directKeyAccount(t *testing.T, p *keyISP, funcs interceptor.Funcs) *directAccount {
	t.Helper()
	d := &directAccount{t: t, s: s, ns: s.namespace(t), audit: &audit.MemoryRecorder{}, events: events.NewFakeRecorder(100), log: &errorLog{}}
	d.key = s.keyAccount(t, d.ns, "main", p, func(a *v1alpha1.MeshiAccount) { a.Labels = map[string]string{labelDirect: "true"} })
	d.r = s.directAccounts(t, funcs, d.events)
	d.r.Options.Audit = d.audit
	return d
}

func (d *directAccount) reconcile(ctx context.Context) ctrl.Result {
	d.t.Helper()
	res, err := d.r.Reconcile(logf.IntoContext(ctx, funcr.New(d.log.add, funcr.Options{})), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: d.ns, Name: "main"}})
	if err != nil {
		d.t.Fatalf("reconcile: %v", err)
	}
	return res
}

func (d *directAccount) account() *v1alpha1.MeshiAccount {
	d.t.Helper()
	acct, err := d.s.getAccount(d.ns, "main")
	if err != nil {
		d.t.Fatal(err)
	}
	return acct
}

func (d *directAccount) name(key sshkey.Public) string {
	return "meshi-" + d.ns + "-main-" + md5Digits(key.MD5)
}

// TestRegisterKeyWritesOnce: a sync that finds the key as the one before did
// writes the account's status once, for the sync itself.
func TestRegisterKeyWritesOnce(t *testing.T) {
	s := needSuite(t)
	p := newKeyISP(t, robotType)
	writes := 0
	d := s.directKeyAccount(t, p, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if _, ok := obj.(*v1alpha1.MeshiAccount); ok {
				writes++
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	d.reconcile(context.Background())
	expectListed(t, d.account(), entry(d.key, d.name(d.key)))
	writes = 0
	d.r.Options.Clock = shiftedClock(2 * time.Hour)
	before := p.requests()
	d.reconcile(context.Background())
	if n := p.requests() - before; writes != 1 || n != 1 {
		t.Errorf("a sync that found the key as before wrote the status %d times and sent %d requests for it, want once each", writes, n)
	}
}

// TestRegisterKeyAfterFailedListing: a sync whose listing fails does not
// look for the key; the one that is tried again and goes through does.
func TestRegisterKeyAfterFailedListing(t *testing.T) {
	s := needSuite(t)
	p := newKeyISP(t, robotType)
	d := s.directKeyAccount(t, p, interceptor.Funcs{})
	value := s.requestSync(t, d.ns, "main")
	p.fail(fakehetzner.Failure{Path: p.listPath(), Status: http.StatusInternalServerError, Times: 1})
	res := d.reconcile(context.Background())
	acct := d.account()
	if p.requests() != 0 || acct.Status.LastSyncRequest != value || acct.Status.SSH.AtISP != nil {
		t.Errorf("after a failed listing: %d requests about keys, status %s", p.requests(), asJSON(acct.Status))
	}
	if res.RequeueAfter != failureBackoffBase {
		t.Errorf("tried again in %s, want %s: a key that nobody looked for does not change it", res.RequeueAfter, failureBackoffBase)
	}
	d.r.Options.Clock = shiftedClock(res.RequeueAfter)
	d.reconcile(context.Background())
	acct = d.account()
	if got := acct.Status.SSH.AtISP; got == nil || got.Name != d.name(d.key) {
		t.Errorf("the key at the ISP %+v after the sync that went through", got)
	}
}

// TestRegisterKeyStopped: meshi stops while the ISP answers. That says
// nothing about the ISP, so nothing is written, and the next sync finds the
// key that is there. A registration that went through is written down all the
// same.
func TestRegisterKeyStopped(t *testing.T) {
	s := needSuite(t)
	t.Run("before the answer", func(t *testing.T) {
		p := newKeyISP(t, cloudType)
		d := s.directKeyAccount(t, p, interceptor.Funcs{})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		p.onRequest(func(w http.ResponseWriter, req *http.Request) bool {
			if req.Method != http.MethodPost || req.URL.Path != p.path() {
				return false
			}
			// the project takes the key, and nobody hears of it
			cancel()
			p.cloud.ServeHTTP(discard{}, req)
			panic(http.ErrAbortHandler)
		})
		_, _ = d.r.Reconcile(logf.IntoContext(ctx, funcr.New(d.log.add, funcr.Options{})), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: d.ns, Name: "main"}})
		acct := d.account()
		if acct.Status.SSH == nil || acct.Status.SSH.AtISP != nil || len(acct.Status.KeysAtISP) > 0 {
			t.Errorf("written while meshi stopped: %s", asJSON(acct.Status))
		}
		p.onRequest(nil)
		d.r.Options.Clock = shiftedClock(2 * time.Hour)
		d.reconcile(context.Background())
		acct = d.account()
		expectListed(t, acct, entry(d.key, d.name(d.key)))
		expectKeys(t, p, map[string]string{d.key.MD5: d.name(d.key)})
		if got := acct.Status.SSH.AtISP; got == nil || *got != (v1alpha1.SSHKeyAtISP{Name: d.name(d.key)}) {
			t.Errorf("the next sync: %+v", got)
		}
	})
	t.Run("after it", func(t *testing.T) {
		p := newKeyISP(t, cloudType)
		d := s.directKeyAccount(t, p, interceptor.Funcs{})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		acct := d.account()
		acct.Status.SSH = sshOf(mustPublic(t, d.key), d.ns, "main", true)
		if err := s.c.Status().Update(ctx, acct); err != nil {
			t.Fatal(err)
		}
		a, err := d.r.Options.Cache.Get(ctx, acct)
		if err != nil {
			t.Fatal(err)
		}
		a.Provider = stoppingProvider{Provider: a.Provider, KeyRegistrar: a.Provider.(provider.KeyRegistrar), stop: cancel}
		d.r.syncKey(ctx, acct, a)
		acct = d.account()
		expectListed(t, acct, entry(d.key, d.name(d.key)))
		if got := acct.Status.SSH.AtISP; got == nil || got.Name != d.name(d.key) {
			t.Errorf("the key at the ISP %+v", got)
		}
		if got := registrations(d.audit, d.ns, "main"); len(got) != 1 {
			t.Errorf("%d audit events", len(got))
		}
	})
}

// discard is an answer nobody reads.
type discard struct{}

func (discard) Header() http.Header         { return http.Header{} }
func (discard) Write(b []byte) (int, error) { return len(b), nil }
func (discard) WriteHeader(int)             {}

// stoppingProvider stops meshi when it has registered a key.
type stoppingProvider struct {
	provider.Provider
	provider.KeyRegistrar
	stop func()
}

func (p stoppingProvider) RegisterKey(ctx context.Context, key provider.PublicKey) (provider.RegisteredKey, error) {
	defer p.stop()
	return p.KeyRegistrar.RegisterKey(ctx, key)
}

func mustPublic(t *testing.T, key sshkey.Public) ssh.PublicKey {
	t.Helper()
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key.Line))
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

// TestRegisterKeyMeanwhile: what somebody changes during a sync counts. The
// key is not registered for an account that no longer wants it when the
// listing is through; one that the ISP has taken by then is listed, and what
// is known of a key is never said of another.
func TestRegisterKeyMeanwhile(t *testing.T) {
	s := needSuite(t)
	atListing := func(p *keyISP, fn func()) {
		once := sync.OnceFunc(fn)
		p.onRequest(func(_ http.ResponseWriter, req *http.Request) bool {
			if req.URL.Path == p.listPath() {
				once()
			}
			return false
		})
	}
	remove := func(d *directAccount) {
		if err := s.c.Delete(context.Background(), d.account()); err != nil {
			d.t.Error(err)
		}
	}

	for what, change := range map[string]func(d *directAccount){
		"turned off during the listing": func(d *directAccount) {
			s.changeAccount(d.t, d.ns, "main", func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.RegisterKey = false })
		},
		"paused during the listing": func(d *directAccount) {
			s.changeAccount(d.t, d.ns, "main", func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true })
		},
		"deleted during the listing": remove,
		"deleted and added again during the listing": func(d *directAccount) {
			remove(d)
			s.keyAccount(d.t, d.ns, "main", &keyISP{typ: robotType, robot: fakehetzner.NewRobot(keyLogin, keyPassword, nil, nil), url: "http://192.0.2.1"},
				func(a *v1alpha1.MeshiAccount) { a.Labels = map[string]string{labelDirect: "true"} })
		},
	} {
		t.Run(what, func(t *testing.T) {
			p := newKeyISP(t, robotType)
			d := s.directKeyAccount(t, p, interceptor.Funcs{})
			atListing(p, func() { change(d) })
			d.reconcile(context.Background())
			if n := p.requests(); n != 0 {
				t.Errorf("%d requests about keys, keys at the ISP %v", n, p.keys())
			}
			if lines := d.log.all(); len(lines) > 0 {
				t.Errorf("errors in the log:\n%s", strings.Join(lines, "\n"))
			}
		})
	}

	// The sync waits while another change of the account runs at the ISP, a
	// rescue boot's for example.
	whileWaiting := func(t *testing.T, p *keyISP, change func(d *directAccount)) *directAccount {
		t.Helper()
		d := s.directKeyAccount(t, p, interceptor.Funcs{})
		acct := d.account()
		acct.Status.SSH = sshOf(mustPublic(t, d.key), d.ns, "main", true)
		if err := s.c.Status().Update(context.Background(), acct); err != nil {
			t.Fatal(err)
		}
		a, err := d.r.Options.Cache.Get(context.Background(), acct)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		err = a.Change(context.Background(), func(context.Context) error {
			go func() {
				defer close(done)
				d.r.syncKey(logf.IntoContext(context.Background(), funcr.New(d.log.add, funcr.Options{})), acct, a)
			}()
			time.Sleep(200 * time.Millisecond)
			change(d)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		<-done
		return d
	}

	t.Run("turned off during another change of the account", func(t *testing.T) {
		p := newKeyISP(t, robotType)
		d := whileWaiting(t, p, func(d *directAccount) {
			s.changeAccount(d.t, d.ns, "main", func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.RegisterKey = false })
		})
		if n := p.requests(); n != 0 {
			t.Errorf("%d requests about keys, keys at the ISP %v", n, p.keys())
		}
		if acct := d.account(); acct.Status.SSH.AtISP != nil || len(acct.Status.KeysAtISP) > 0 {
			t.Errorf("status %s", asJSON(acct.Status))
		}
		if lines := d.log.all(); len(lines) > 0 {
			t.Errorf("errors in the log:\n%s", strings.Join(lines, "\n"))
		}
	})

	t.Run("another key during another change of the account", func(t *testing.T) {
		p := newKeyISP(t, robotType)
		var next sshkey.Public
		d := whileWaiting(t, p, func(d *directAccount) { next = s.newKey(t, d.ns, "main") })
		expectKeys(t, p, map[string]string{next.MD5: d.name(next)})
	})

	t.Run("deleted during the registration", func(t *testing.T) {
		p := newKeyISP(t, robotType)
		d := s.directKeyAccount(t, p, interceptor.Funcs{})
		p.atRegistration(func() { remove(d) })
		d.reconcile(context.Background())
		expectKeys(t, p, map[string]string{d.key.MD5: d.name(d.key)})
		if got := registrations(d.audit, d.ns, "main"); len(got) != 1 || got[0].Details["name"] != d.name(d.key) {
			t.Errorf("audit events %+v", got)
		}
		if lines := d.log.all(); len(lines) > 0 {
			t.Errorf("errors in the log:\n%s", strings.Join(lines, "\n"))
		}
	})

	t.Run("deleted and added again during the registration", func(t *testing.T) {
		p := newKeyISP(t, robotType)
		d := s.directKeyAccount(t, p, interceptor.Funcs{})
		old := d.key
		p.atRegistration(func() {
			remove(d)
			d.key = s.keyAccount(t, d.ns, "main", p, func(a *v1alpha1.MeshiAccount) { a.Labels = map[string]string{labelDirect: "true"} })
		})
		acct := d.account()
		acct.Status.SSH = sshOf(mustPublic(t, old), d.ns, "main", true)
		a, err := d.r.Options.Cache.Get(context.Background(), acct)
		if err != nil {
			t.Fatal(err)
		}
		d.r.syncKey(context.Background(), acct, a)
		expectKeys(t, p, map[string]string{old.MD5: d.name(old)})
		if now := d.account(); len(now.Status.KeysAtISP) > 0 || now.Status.SSH != nil {
			t.Errorf("the new account has the key of the old one: %s", asJSON(now.Status))
		}
	})

	t.Run("another key during the registration", func(t *testing.T) {
		p := newKeyISP(t, robotType)
		d := s.directKeyAccount(t, p, interceptor.Funcs{})
		var next sshkey.Public
		p.atRegistration(func() {
			next = s.newKey(t, d.ns, "main")
			// what the reconcile that follows reads, had it run already
			s.setAccountStatus(t, d.ns, "main", func(a *v1alpha1.MeshiAccount) {
				a.Status.SSH = sshOf(mustPublic(t, next), d.ns, "main", true)
			})
		})
		d.reconcile(context.Background())
		acct := d.account()
		expectListed(t, acct, entry(d.key, d.name(d.key)))
		if st := acct.Status.SSH; st == nil || st.FingerprintSHA256 != next.SHA256 || st.AtISP != nil {
			t.Errorf("status.ssh %s: the old key's name is said of the new one", asJSON(st))
		}
		// the annotation of the new key starts a reconcile: it syncs at once
		d.reconcile(context.Background())
		acct = d.account()
		expectListed(t, acct, entry(d.key, d.name(d.key)), entry(next, d.name(next)))
		if got := acct.Status.SSH.AtISP; got == nil || *got != (v1alpha1.SSHKeyAtISP{Name: d.name(next)}) {
			t.Errorf("the new key at the ISP %+v", got)
		}
	})
}

// TestRegisterKeyTogether: a sync and an acquire-rescue of one account at
// the same time register its key once. Two accounts with one key have it at
// the ISP once as well, and each finds it.
func TestRegisterKeyTogether(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ, account: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.RegisterKey = true }})
			ns := d.key.Namespace
			s.account(t, ns, "second", typ, "rescue-credentials", func(a *v1alpha1.MeshiAccount) {
				a.Labels = map[string]string{labelDirect: "true"}
				a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "rescue-ssh"}, RegisterKey: true}
			})
			r := s.directAccounts(t, interceptor.Funcs{}, events.NewFakeRecorder(1000))
			// one meshi process has one cache, whose lock the sync and the arm
			// share
			r.Options.Cache = d.r.Options.Cache
			syncBoth := func() {
				var wg sync.WaitGroup
				for _, name := range []string{"rescue", "second"} {
					wg.Go(func() {
						if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: ns, Name: name}}); err != nil {
							t.Errorf("syncing %s: %v", name, err)
						}
					})
				}
				wg.Wait()
			}
			var wg sync.WaitGroup
			wg.Go(syncBoth)
			d.request(false)
			wg.Go(func() { d.run("") })
			wg.Wait()
			if op := d.op(); op.State != v1alpha1.OperationSucceeded {
				t.Errorf("acquire-rescue ended %s: %s", op.State, op.Message)
			}
			r.Options.Clock = shiftedClock(2 * time.Hour)
			syncBoth()
			keys := d.keys()
			if len(keys) != 1 {
				t.Fatalf("keys at the ISP: %v", keys)
			}
			name := keys[d.pub.MD5]
			all := 0
			for _, account := range []string{"rescue", "second"} {
				acct, err := s.getAccount(ns, account)
				if err != nil {
					t.Fatal(err)
				}
				if got := acct.Status.SSH.AtISP; got == nil || *got != (v1alpha1.SSHKeyAtISP{Name: name}) {
					t.Errorf("%s: the key at the ISP %+v, want %s", account, got, name)
				}
				expectSynced(t, acct)
				all += len(acct.Status.KeysAtISP)
			}
			// the one that registered it lists it, by whichever way it did
			if all != 1 {
				t.Errorf("the key stands in %d lists, want 1", all)
			}
		})
	}
}

// TestRegisterKeySameMoment: somebody else registers the same key between
// meshi's look and its registration, which the ISP refuses then. The key is
// there, so the status has its name and nobody is warned. Where the refusal
// stays, another key has the names, and the status says so.
func TestRegisterKeySameMoment(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			p := newKeyISP(t, typ)
			d := s.directKeyAccount(t, p, interceptor.Funcs{})
			p.atRegistration(func() { p.put(t, "another account's", d.key) })
			d.reconcile(context.Background())
			acct := d.account()
			if got := acct.Status.SSH.AtISP; got == nil || *got != (v1alpha1.SSHKeyAtISP{Name: "another account's"}) {
				t.Errorf("the key at the ISP %+v", got)
			}
			expectListed(t, acct)
			expectKeys(t, p, map[string]string{d.key.MD5: "another account's"})
			if got := registrations(d.audit, d.ns, "main"); len(got) > 0 {
				t.Errorf("audit events %+v", got)
			}
			select {
			case e := <-d.events.Events:
				if strings.Contains(e, ReasonKeyNotRegistered) || strings.Contains(e, ReasonKeyRegistered) {
					t.Errorf("event %q", e)
				}
			default:
			}
			if lines := d.log.all(); len(lines) > 0 {
				t.Errorf("errors in the log:\n%s", strings.Join(lines, "\n"))
			}
		})
	}
	t.Run("the names are taken", func(t *testing.T) {
		p := newKeyISP(t, cloudType)
		d := s.directKeyAccount(t, p, interceptor.Funcs{})
		name := d.name(d.key)
		for _, taken := range []string{name, name + "-" + md5Digits(d.key.MD5)} {
			_, other := testKey(t, d.ns, "main")
			p.put(t, taken, sshkey.Describe(other, d.ns, "main"))
		}
		d.reconcile(context.Background())
		acct := d.account()
		if got := acct.Status.SSH.AtISP; got == nil || got.Name != "" || !strings.HasPrefix(got.Message, "the ISP did not take the key: ") {
			t.Errorf("the key at the ISP %+v", got)
		}
		expectListed(t, acct)
	})
}

// TestRegisterKeyAlone: while a sync looks for the key and registers it, no
// other change of the account at the ISP runs, as a rescue boot's is: it
// would find the key missing too.
func TestRegisterKeyAlone(t *testing.T) {
	s := needSuite(t)
	p := newKeyISP(t, robotType)
	d := s.directKeyAccount(t, p, interceptor.Funcs{})
	acct := d.account()
	registered, other := make(chan struct{}), make(chan struct{})
	p.atRegistration(func() {
		a, err := d.r.Options.Cache.Get(context.Background(), acct)
		if err != nil {
			t.Errorf("the account's client: %v", err)
			close(other)
			return
		}
		go func() {
			defer close(other)
			_ = a.Change(context.Background(), func(context.Context) error {
				select {
				case <-registered:
				default:
					t.Error("another change of the account ran while its key was registered")
				}
				return nil
			})
		}()
		time.Sleep(100 * time.Millisecond)
		// the sync has the ISP's answer after this
		close(registered)
	})
	d.reconcile(context.Background())
	select {
	case <-other:
	case <-time.After(10 * time.Second):
		t.Fatal("the other change did not run after the registration")
	}
	expectListed(t, d.account(), entry(d.key, d.name(d.key)))
}

// TestRegisterKeyNoRegistrar: a provider that keeps no keys.
func TestRegisterKeyNoRegistrar(t *testing.T) {
	s := needSuite(t)
	p := newKeyISP(t, robotType)
	d := s.directKeyAccount(t, p, interceptor.Funcs{})
	acct := d.account()
	acct.Status.SSH = sshOf(mustPublic(t, d.key), d.ns, "main", true)
	acct.Status.SSH.AtISP = &v1alpha1.SSHKeyAtISP{Name: "was there"}
	if err := s.c.Status().Update(context.Background(), acct); err != nil {
		t.Fatal(err)
	}
	a, err := d.r.Options.Cache.Get(context.Background(), acct)
	if err != nil {
		t.Fatal(err)
	}
	a.Provider = inventoryOnly{a.Provider}
	d.r.syncKey(context.Background(), acct, a)
	if got := d.account().Status.SSH.AtISP; got == nil || *got != (v1alpha1.SSHKeyAtISP{Message: "meshi cannot register keys at this ISP"}) {
		t.Errorf("the key at the ISP %+v", got)
	}
}

// TestRegisterKeyUnreadable: the key's Secret cannot be read when the sync
// comes to it: nothing goes to the ISP, and the hosts are written.
func TestRegisterKeyUnreadable(t *testing.T) {
	s := needSuite(t)
	p := newKeyISP(t, robotType)
	reads := 0
	d := s.directKeyAccount(t, p, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*corev1.Secret); ok && key.Name == "main-ssh" {
				if reads++; reads == 2 {
					return errors.New("connection refused")
				}
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	res := d.reconcile(context.Background())
	acct := d.account()
	expectSynced(t, acct)
	if p.requests() != 0 || acct.Status.SSH.AtISP != nil || acct.Status.Hosts != 1 || res.RequeueAfter != time.Hour {
		t.Errorf("%d requests about keys, back in %s, status %s", p.requests(), res.RequeueAfter, asJSON(acct.Status))
	}
	if lines := d.log.all(); len(lines) != 1 || !strings.Contains(lines[0], "connection refused") {
		t.Errorf("errors in the log: %q", lines)
	}
}

// TestNextSyncForKey: when the account's key makes a sync due at once.
func TestNextSyncForKey(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	account := func(mutate func(*v1alpha1.MeshiAccount)) *v1alpha1.MeshiAccount {
		a := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "main", Generation: 3}}
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "main-ssh"}, RegisterKey: true}
		a.Status = v1alpha1.MeshiAccountStatus{
			ObservedGeneration: 3, LastSyncAttempt: ptrTime(now), SSH: &v1alpha1.AccountSSH{PublicKey: "ssh-ed25519 AAAA", FingerprintSHA256: "SHA256:a"},
			Conditions: []metav1.Condition{{Type: v1alpha1.ConditionSynced, Status: metav1.ConditionTrue, Reason: ReasonSynced}},
		}
		mutate(a)
		return a
	}
	for what, tt := range map[string]struct {
		mutate func(*v1alpha1.MeshiAccount)
		due    time.Time
	}{
		"nobody looked for the key":         {func(*v1alpha1.MeshiAccount) {}, time.Time{}},
		"found":                             {func(a *v1alpha1.MeshiAccount) { a.Status.SSH.AtISP = &v1alpha1.SSHKeyAtISP{Name: "n"} }, now.Add(time.Hour)},
		"refused":                           {func(a *v1alpha1.MeshiAccount) { a.Status.SSH.AtISP = &v1alpha1.SSHKeyAtISP{Message: "m"} }, now.Add(time.Hour)},
		"the setting is off":                {func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.RegisterKey = false }, now.Add(time.Hour)},
		"no key":                            {func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.SSHKeyRef, a.Status.SSH = nil, nil }, now.Add(time.Hour)},
		"a key that cannot be read":         {func(a *v1alpha1.MeshiAccount) { a.Status.SSH = &v1alpha1.AccountSSH{Message: "m"} }, now.Add(time.Hour)},
		"no SSH settings":                   {func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil }, now.Add(time.Hour)},
		"the last sync hit the ISP's limit": {func(a *v1alpha1.MeshiAccount) { failedSync(a, ReasonRateLimited) }, now.Add(RateLimitDelay)},
		"the last sync failed twice":        {func(a *v1alpha1.MeshiAccount) { failedSync(a, ReasonListFailed) }, now.Add(2 * failureBackoffBase)},
	} {
		r := &AccountReconciler{}
		a := account(tt.mutate)
		r.setFailures(client.ObjectKeyFromObject(a), 2)
		if got := r.nextSync(a, time.Hour); !got.Equal(tt.due) {
			t.Errorf("%s: due at %v, want %v", what, got, tt.due)
		}
	}
}

func failedSync(a *v1alpha1.MeshiAccount, reason string) {
	a.Status.Conditions[0].Status, a.Status.Conditions[0].Reason = metav1.ConditionFalse, reason
}

// TestRegisterKeyNoLoop: a store that drops status.ssh.atISP, as a CRD older
// than meshi does, makes no loop: a sync comes back after the interval.
func TestRegisterKeyNoLoop(t *testing.T) {
	s := needSuite(t)
	p := newKeyISP(t, robotType)
	d := s.directKeyAccount(t, p, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if a, ok := obj.(*v1alpha1.MeshiAccount); ok && a.Status.SSH != nil {
				a.Status.SSH.AtISP = nil
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	for i := range 3 {
		if res := d.reconcile(context.Background()); res.RequeueAfter != time.Hour {
			t.Errorf("sync %d asks for the next one in %s, want the interval", i+1, res.RequeueAfter)
		}
		if got := d.account().Status.SSH; got == nil || got.AtISP != nil {
			t.Fatalf("status.ssh %s; this test no longer shows anything", asJSON(got))
		}
	}
	if got := registrations(d.audit, d.ns, "main"); len(got) != 1 {
		t.Errorf("%d audit events for one key", len(got))
	}
}

// TestKeysAtISPList: the list grows by a key once, forgets the oldest beyond
// its limit, and leaves the slice it was given alone.
func TestKeysAtISPList(t *testing.T) {
	var keys []v1alpha1.KeyAtISP
	for i := range v1alpha1.MaxKeysAtISP + 2 {
		keys = addKeyAtISP(keys, v1alpha1.KeyAtISP{FingerprintMD5: fmt.Sprintf("%02d", i)})
	}
	before := slices.Clone(keys)
	if len(keys) != v1alpha1.MaxKeysAtISP || keys[0].FingerprintMD5 != "02" {
		t.Errorf("%d keys, the oldest %s", len(keys), keys[0].FingerprintMD5)
	}
	if got := addKeyAtISP(keys, v1alpha1.KeyAtISP{FingerprintMD5: "05", Name: "again"}); !slices.Equal(got, before) {
		t.Errorf("a key that is there: %+v", got)
	}
	if addKeyAtISP(keys, v1alpha1.KeyAtISP{FingerprintMD5: "99"}); !slices.Equal(keys, before) {
		t.Errorf("the slice that was given changed: %+v", keys)
	}
}

// TestKeyFailure: the messages fit in what the CRD takes, whatever the ISP
// answers.
func TestKeyFailure(t *testing.T) {
	long := strings.Repeat("ü\n", 5000)
	for _, tt := range []struct {
		typ   v1alpha1.ProviderType
		err   error
		start string
		keeps bool
	}{
		{robotType, errNoKeyRegistrar, "meshi cannot register keys at this ISP", false},
		{robotType, &provider.APIError{Provider: "hetzner-robot", Status: 403, Code: "RATE_LIMIT_EXCEEDED"}, rateLimitMessage, true},
		{cloudType, &provider.APIError{Provider: "hetzner-cloud", Status: 429, Code: "rate_limit_exceeded"}, rateLimitMessage, true},
		{cloudType, &provider.APIError{Provider: "hetzner-cloud", Status: 403, Code: "forbidden", Message: long}, readTokenMessage, false},
		{robotType, &provider.APIError{Provider: "hetzner-robot", Status: 403, Code: "FORBIDDEN"}, "the ISP did not take the key: ", false},
		{cloudType, &provider.APIError{Provider: "hetzner-cloud", Status: 409, Code: "uniqueness_error", Message: long}, "the ISP did not take the key: ", false},
		{cloudType, &provider.APIError{Provider: "hetzner-cloud", Status: 401, Code: "unauthorized"}, "the ISP did not take the key: ", false},
		{cloudType, &provider.APIError{Provider: "hetzner-cloud", Status: 500, Message: long}, "meshi could not ask the ISP for the key: ", true},
		{cloudType, &provider.APIError{Provider: "hetzner-cloud", Status: 201}, "meshi could not ask the ISP for the key: ", true},
		{robotType, &provider.APIError{Provider: "hetzner-robot"}, "meshi could not ask the ISP for the key: ", true},
		{robotType, errors.New(long), "meshi could not ask the ISP for the key: ", true},
	} {
		message, keeps := keyFailure(tt.typ, tt.err)
		if !strings.HasPrefix(message, tt.start) || keeps != tt.keeps {
			t.Errorf("%.80v: %q, keeps the name: %v", tt.err, message, keeps)
		}
		if len(message) > 1024 || strings.Contains(message, "\n") {
			t.Errorf("%.80v: a message of %d bytes, or of more than one line", tt.err, len(message))
		}
	}
}

// TestRegisterKeyForeignName: a name that a person gave the key at the ISP
// is written as the CRD takes it.
func TestRegisterKeyForeignName(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	p := newKeyISP(t, robotType)
	key, run := s.preparedAccount(t, ns, p)
	p.put(t, strings.Repeat("é", 600)+"\n", key)
	run()
	acct := s.waitKey(t, ns, "main", key, v1alpha1.SSHKeyAtISP{Name: strings.Repeat("é", 512)})
	expectListed(t, acct)
}
