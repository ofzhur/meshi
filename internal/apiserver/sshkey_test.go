// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// keyEnv records the private keys a test met and the answers it got, so
// that it can check that no private key is in an answer, a log line or
// an audit event.
type keyEnv struct {
	*testEnv
	answers []string
	keys    []string
}

func newKeyEnv(t *testing.T, objs ...client.Object) *keyEnv {
	return &keyEnv{testEnv: newEnv(t, objs...)}
}

// req sends a request as admin and keeps the answer.
func (e *keyEnv) req(method, path string, body any, status int) Account {
	e.t.Helper()
	rec := e.admin(method, path, body)
	e.answers = append(e.answers, rec.Body.String())
	expectStatus(e.t, rec, status)
	if status >= http.StatusBadRequest {
		return Account{}
	}
	return decode[Account](e.t, rec)
}

// key reads the key in a Secret, keeps its private half for noKeys, and
// returns its public half.
func (e *keyEnv) key(name string) (*corev1.Secret, ssh.PublicKey) {
	e.t.Helper()
	sec, ok := e.getSecret("default", name)
	if !ok {
		e.t.Fatalf("secret %s is not there", name)
	}
	priv := sec.Data[v1alpha1.SSHPrivateKey]
	signer, err := ssh.ParsePrivateKey(priv)
	if err != nil {
		e.t.Fatalf("the key in %s does not parse: %v", name, err)
	}
	e.keys = append(e.keys, string(priv))
	return sec, signer.PublicKey()
}

// noKeys fails when a private key the test met, its base64 body, or the
// base64 of the whole key (a []byte in a log line or in JSON), is in an
// answer, a log line or an audit event.
func (e *keyEnv) noKeys() {
	e.t.Helper()
	texts := map[string]string{"the log": strings.Join(e.logs.all(), "\n"), "the answers": strings.Join(e.answers, "\n")}
	for _, ev := range e.audit.Events() {
		for k, v := range ev.Details {
			texts["the audit event "+ev.Event+" "+k] += v
		}
	}
	for where, text := range texts {
		for _, k := range e.keys {
			if strings.Contains(text, k) || strings.Contains(text, pemBody(k)) ||
				strings.Contains(text, base64.RawStdEncoding.EncodeToString([]byte(k))) {
				e.t.Errorf("a private key is in %s", where)
			}
		}
	}
}

// pemBody is the base64 body of a PEM block on one line.
func pemBody(s string) string {
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		if l != "" && !strings.HasPrefix(l, "-----") {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "")
}

// sshOf is the answer's ssh for a key.
func sshOf(pub ssh.PublicKey, ns, account string, generated bool) AccountSSH {
	d := sshkey.Describe(pub, ns, account)
	return AccountSSH{PublicKey: d.Line, FingerprintSHA256: d.SHA256, FingerprintMD5: d.MD5, Generated: generated}
}

// checkSSH fails unless the answer's ssh is want (nil: null).
func checkSSH(t *testing.T, got *AccountSSH, want *AccountSSH) {
	t.Helper()
	switch {
	case want == nil && got != nil:
		t.Errorf("ssh %+v, want null", *got)
	case want != nil && (got == nil || *got != *want):
		t.Errorf("ssh %+v, want %+v", got, *want)
	}
}

func logged(e *testEnv, parts ...string) bool {
	return slices.ContainsFunc(e.logs.all(), func(l string) bool {
		for _, p := range parts {
			if !strings.Contains(l, p) {
				return false
			}
		}
		return true
	})
}

// TestCreateAccountGeneratesKey: settings without a key and without an
// existing Secret get a key meshi makes, in <name>-ssh like a pasted one;
// null means no key, which needs a password.
func TestCreateAccountGeneratesKey(t *testing.T) {
	e := newKeyEnv(t)
	for _, inspection := range []map[string]any{{}, {"sshPrivateKey": "", "auto": true}} {
		name := "cloud-gen"
		if len(inspection) > 0 {
			name = "cloud-gen-2"
		}
		got := e.req(http.MethodPost, "/api/v1/accounts", map[string]any{
			"name": name, "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"}, "inspection": inspection,
		}, http.StatusCreated)
		sec, pub := e.key(name + "-ssh")
		acct := e.getAccount("default", name)
		if sec.Type != corev1.SecretTypeSSHAuth || len(sec.Data) != 1 ||
			sec.Labels[v1alpha1.LabelManagedBy] != "meshi" || sec.Labels[v1alpha1.LabelAccount] != name ||
			len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].UID != acct.UID {
			t.Errorf("key secret %+v", sec.ObjectMeta)
		}
		if pub.Type() != ssh.KeyAlgoED25519 || !strings.Contains(string(sec.Data[v1alpha1.SSHPrivateKey]), "OPENSSH PRIVATE KEY") {
			t.Errorf("key of type %s", pub.Type())
		}
		if in := acct.Spec.Inspection; in == nil || refName(in.SSHKeyRef) != name+"-ssh" || in.PasswordRef != nil {
			t.Errorf("spec %+v", in)
		}
		if a := acct.Annotations[v1alpha1.AnnotationSSHKey]; a != "generated "+ssh.FingerprintSHA256(pub) {
			t.Errorf("annotation %q", a)
		}
		want := sshOf(pub, "default", name, true)
		checkSSH(t, got.SSH, &want)
		if !strings.HasSuffix(got.SSH.PublicKey, " meshi:default/"+name) {
			t.Errorf("public key %q", got.SSH.PublicKey)
		}
		if got.Inspection == nil || got.Inspection.SSHKeySecret != name+"-ssh" {
			t.Errorf("inspection %+v", got.Inspection)
		}
		if d := auditDetail(t, e.testEnv, "sshKey"); d != "generated" {
			t.Errorf("audit detail sshKey %q, want generated", d)
		}
		if !logged(e.testEnv, "account SSH key generated", "default/"+name, ssh.FingerprintSHA256(pub)) {
			t.Errorf("no log line of the key: %q", e.logs.all())
		}
	}

	// null: no key, with a password.
	got := e.req(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-pw", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
		"inspection": map[string]any{"sshPrivateKey": nil, "password": sshPassword1},
	}, http.StatusCreated)
	checkSSH(t, got.SSH, nil)
	if _, ok := e.getSecret("default", "cloud-pw-ssh"); ok {
		t.Error("a key was made for an account that asked for none")
	}
	if acct := e.getAccount("default", "cloud-pw"); acct.Spec.Inspection.SSHKeyRef != nil || acct.Annotations[v1alpha1.AnnotationSSHKey] != "" {
		t.Errorf("account %+v", acct)
	}
	// null without a password: nothing to log in with.
	rec := e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-none", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
		"inspection": map[string]any{"sshPrivateKey": nil},
	})
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "inspection: the account would have neither a key nor a password",
		"give a password, or leave sshPrivateKey out for a key meshi makes")
	if _, ok := e.getSecret("default", "cloud-none-credentials"); ok {
		t.Error("a refused account left its Secret")
	}
	e.noKeys()
	noPasswords(t, e.testEnv, e.answers...)
}

// TestCreateAccountGivenKey: a pasted key and an existing Secret are
// given; the answer shows the key the request named.
func TestCreateAccountGivenKey(t *testing.T) {
	pasted := testKey(t, "")
	e := newKeyEnv(t)
	e.keys = append(e.keys, pasted)
	got := e.req(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-paste", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
		"inspection": map[string]any{"sshPrivateKey": pasted},
	}, http.StatusCreated)
	_, pub := e.key("cloud-paste-ssh")
	want := sshOf(pub, "default", "cloud-paste", false)
	checkSSH(t, got.SSH, &want)
	if a := e.getAccount("default", "cloud-paste").Annotations[v1alpha1.AnnotationSSHKey]; a != "given "+ssh.FingerprintSHA256(pub) {
		t.Errorf("annotation %q", a)
	}
	if d := auditDetail(t, e.testEnv, "sshKey"); d != "set" {
		t.Errorf("audit detail sshKey %q, want set", d)
	}

	// An existing Secret that is not there yet: no key to show.
	got = e.req(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-later", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
		"inspection": map[string]any{"existingSecret": "later-key"},
	}, http.StatusCreated)
	checkSSH(t, got.SSH, nil)
	// One that is there: its key, given, read now; no annotation.
	theirs := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "my-key"},
		Data:       map[string][]byte{v1alpha1.SSHPrivateKey: []byte(pasted)},
	}
	if err := e.client.Create(context.Background(), theirs); err != nil {
		t.Fatal(err)
	}
	got = e.req(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-own", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
		"inspection": map[string]any{"existingSecret": "my-key"},
	}, http.StatusCreated)
	want = sshOf(pub, "default", "cloud-own", false)
	checkSSH(t, got.SSH, &want)
	if a := e.getAccount("default", "cloud-own").Annotations; a[v1alpha1.AnnotationSSHKey] != "" {
		t.Errorf("annotations %v", a)
	}
	if _, ok := e.getSecret("default", "cloud-own-ssh"); ok {
		t.Error("a key Secret was made for an account on an existing Secret")
	}

	// A Secret <name>-ssh meshi does not manage: 409, nothing made.
	e2 := newKeyEnv(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "cloud-x-ssh"}})
	rec := e2.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-x", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"}, "inspection": map[string]any{},
	})
	expectError(t, rec, http.StatusConflict, CodeConflict, "secret default/cloud-x-ssh already exists; delete it, or name it as the existing Secret")
	if _, ok := e2.getSecret("default", "cloud-x-credentials"); ok {
		t.Error("a refused account left its credentials Secret")
	}
	if sec, _ := e2.getSecret("default", "cloud-x-ssh"); len(sec.Data) != 0 || len(sec.Labels) != 0 {
		t.Error("a Secret meshi does not manage was changed")
	}
	e.noKeys()
}

// TestPatchAccountKeys: a patch that adds inspection generates as create
// does; on an account that has inspection, the key is as A2 left it: kept,
// replaced by a pasted one (given), moved to an existing Secret or
// removed, and a generated key goes with its Secret.
func TestPatchAccountKeys(t *testing.T) {
	e := newKeyEnv(t, robotAccount())
	path := "/api/v1/accounts/default/robot-main"

	got := e.req(http.MethodPatch, path, `{"inspection":{"auto":true}}`, http.StatusOK)
	sec, pub := e.key("robot-main-ssh")
	want := sshOf(pub, "default", "robot-main", true)
	checkSSH(t, got.SSH, &want)
	acct := e.getAccount("default", "robot-main")
	if acct.Annotations[v1alpha1.AnnotationSSHKey] != sshkey.Annotation(true, pub) || refName(acct.Spec.Inspection.SSHKeyRef) != "robot-main-ssh" {
		t.Errorf("account %+v", acct.ObjectMeta.Annotations)
	}
	if len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].UID != acct.UID {
		t.Errorf("owners %+v", sec.OwnerReferences)
	}
	if d := auditDetail(t, e.testEnv, "sshKey"); d != "generated" {
		t.Errorf("audit detail sshKey %q, want generated", d)
	}

	// Kept: the answer is what the sync worker last read (here another
	// key than the Secret's, given), not the Secret read now.
	lastRead := publicOf(t, testKey(t, ""))
	read := sshOf(lastRead, "default", "robot-main", false)
	acct.Status.SSH = &v1alpha1.AccountSSH{PublicKey: read.PublicKey, FingerprintSHA256: read.FingerprintSHA256, FingerprintMD5: read.FingerprintMD5}
	if err := e.client.Status().Update(context.Background(), acct); err != nil {
		t.Fatal(err)
	}
	got = e.req(http.MethodPatch, path, `{"inspection":{"auto":false}}`, http.StatusOK)
	checkSSH(t, got.SSH, &read)
	if _, again := e.key("robot-main-ssh"); !keysEqual(again, pub) {
		t.Error("a patch that keeps the key changed it")
	}
	if d := auditDetail(t, e.testEnv, "sshKey"); d != "" {
		t.Errorf("audit detail sshKey %q for a key kept", d)
	}

	// Pasted over it: the Secret's data, given.
	pasted := testKey(t, "")
	e.keys = append(e.keys, pasted)
	got = e.req(http.MethodPatch, path, map[string]any{"inspection": map[string]any{"sshPrivateKey": pasted}}, http.StatusOK)
	sec2, pub2 := e.key("robot-main-ssh")
	want = sshOf(pub2, "default", "robot-main", false)
	checkSSH(t, got.SSH, &want)
	if sec2.UID != sec.UID || string(sec2.Data[v1alpha1.SSHPrivateKey]) != pasted {
		t.Error("the pasted key did not replace the data of robot-main-ssh")
	}
	if a := e.getAccount("default", "robot-main").Annotations[v1alpha1.AnnotationSSHKey]; a != sshkey.Annotation(false, pub2) {
		t.Errorf("annotation %q", a)
	}
	if d := auditDetail(t, e.testEnv, "sshKey"); d != "replaced" {
		t.Errorf("audit detail sshKey %q, want replaced", d)
	}

	// The ways a generated key goes: with its Secret, and the annotation.
	for _, tt := range []struct {
		name, body string
		ref        string
		want       *AccountSSH
	}{
		{"null", `{"inspection":{"sshPrivateKey":null,"password":"` + sshPassword1 + `"}}`, "", nil},
		{"an existing Secret", `{"inspection":{"existingSecret":"shared-key"}}`, "shared-key", nil},
		{"inspection null", `{"inspection":null}`, "", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e.t = t
			// a generated key first, on an account without inspection
			e.req(http.MethodPatch, path, `{"inspection":null}`, http.StatusOK)
			e.req(http.MethodPatch, path, `{"inspection":{}}`, http.StatusOK)
			e.key("robot-main-ssh")
			got := e.req(http.MethodPatch, path, tt.body, http.StatusOK)
			checkSSH(t, got.SSH, tt.want)
			if _, ok := e.getSecret("default", "robot-main-ssh"); ok {
				t.Error("the Secret with the generated key is still there")
			}
			acct := e.getAccount("default", "robot-main")
			if a, ok := acct.Annotations[v1alpha1.AnnotationSSHKey]; ok {
				t.Errorf("annotation %q is still there", a)
			}
			if acct.Spec.Inspection != nil && refName(acct.Spec.Inspection.SSHKeyRef) != tt.ref {
				t.Errorf("sshKeyRef %+v", acct.Spec.Inspection.SSHKeyRef)
			}
			if d := auditDetail(t, e.testEnv, "sshKey"); d != "removed" && d != "replaced" {
				t.Errorf("audit detail sshKey %q", d)
			}
		})
	}
	e.t = t
	e.noKeys()
	noPasswords(t, e.testEnv, e.answers...)
}

func keysEqual(a, b ssh.PublicKey) bool { return string(a.Marshal()) == string(b.Marshal()) }

// publicOf is the public half of a private key in PEM form.
func publicOf(t *testing.T, private string) ssh.PublicKey {
	t.Helper()
	signer, err := ssh.ParsePrivateKey([]byte(private))
	if err != nil {
		t.Fatal(err)
	}
	return signer.PublicKey()
}

// TestStaleGeneratedKey: once the API wrote another key into <name>-ssh,
// or the account moved off it, a status.ssh with the generated key the
// account controller read before is in no answer (GET, the list, the
// event stream): ssh is null until the controller reads the key again.
// A key changed with kubectl, which the controller reports as given,
// shows.
func TestStaleGeneratedKey(t *testing.T) {
	e := newKeyEnv(t, robotAccount())
	base := "/api/v1/accounts/default/robot-main"
	// read is what the account controller writes for a key.
	read := func(want AccountSSH) {
		t.Helper()
		e.setStatusSSH(&v1alpha1.AccountSSH{
			PublicKey: want.PublicKey, FingerprintSHA256: want.FingerprintSHA256, FingerprintMD5: want.FingerprintMD5, Generated: want.Generated,
		})
	}
	shown := e.shown

	e.req(http.MethodPatch, base, `{"inspection":{}}`, http.StatusOK)
	_, pub := e.key("robot-main-ssh")
	first := sshOf(pub, "default", "robot-main", true)
	read(first)
	shown(&first)

	// A new key: the status still holds the old one, which shows nowhere.
	got := e.req(http.MethodPost, base+"/ssh-key", nil, http.StatusOK)
	sec, pub2 := e.key("robot-main-ssh")
	second := sshOf(pub2, "default", "robot-main", true)
	checkSSH(t, got.SSH, &second)
	shown(nil)
	read(second)
	shown(&second)

	// A key put into the Secret with kubectl: given, and shown, though
	// the annotation names the key before.
	theirs := testKey(t, "")
	e.keys = append(e.keys, theirs)
	sec.Data = map[string][]byte{v1alpha1.SSHPrivateKey: []byte(theirs)}
	if err := e.client.Update(context.Background(), sec); err != nil {
		t.Fatal(err)
	}
	_, pub3 := e.key("robot-main-ssh")
	changed := sshOf(pub3, "default", "robot-main", false)
	read(changed)
	shown(&changed)

	// A pasted key, an existing Secret: the generated key read before
	// shows nowhere.
	for _, body := range []string{
		`{"inspection":{"sshPrivateKey":` + strconv.Quote(theirs) + `}}`,
		`{"inspection":{"existingSecret":"shared-key"}}`,
	} {
		e.req(http.MethodPatch, base, `{"inspection":null}`, http.StatusOK)
		e.req(http.MethodPatch, base, `{"inspection":{}}`, http.StatusOK)
		_, pub := e.key("robot-main-ssh")
		generated := sshOf(pub, "default", "robot-main", true)
		read(generated)
		shown(&generated)
		e.req(http.MethodPatch, base, body, http.StatusOK)
		shown(nil)
	}
	e.noKeys()
}

// setStatusSSH writes robot-main's status.ssh, as the account controller
// (or anyone who may patch the status) does.
func (e *keyEnv) setStatusSSH(st *v1alpha1.AccountSSH) {
	e.t.Helper()
	acct := e.getAccount("default", "robot-main")
	acct.Status.SSH = st
	if err := e.client.Status().Update(context.Background(), acct); err != nil {
		e.t.Fatal(err)
	}
}

// shown checks the ssh of every answer about robot-main that takes
// status.ssh: GET, the list and the event stream.
func (e *keyEnv) shown(want *AccountSSH) {
	t := e.t
	t.Helper()
	checkSSH(t, e.req(http.MethodGet, "/api/v1/accounts/default/robot-main", nil, http.StatusOK).SSH, want)
	rec := e.admin(http.MethodGet, "/api/v1/accounts", nil)
	e.answers = append(e.answers, rec.Body.String())
	expectStatus(t, rec, http.StatusOK)
	list := decode[AccountList](t, rec)
	if len(list.Items) != 1 {
		t.Fatalf("list %+v", list.Items)
	}
	checkSSH(t, list.Items[0].SSH, want)
	data, ok := e.srv.encodeEvent(t.Context(), Event{Type: EventModified, Object: e.getAccount("default", "robot-main")})
	e.answers = append(e.answers, string(data))
	_, body, found := strings.Cut(string(data), "\ndata: ")
	var ev struct{ Object Account }
	if !ok || !found || json.Unmarshal([]byte(body), &ev) != nil {
		t.Fatalf("event %q", data)
	}
	checkSSH(t, ev.Object.SSH, want)
}

// TestStatusSSHShowsItsLine: the answers that take status.ssh work its
// line and both fingerprints out of the one key its publicKey holds, so
// the fingerprints shown are those of the line the UI copies. A status
// written by someone else than meshi (who may patch
// meshiaccounts/status) cannot show another key next to the
// fingerprints of the key meshi made, nor mark it made by meshi, nor
// slip a second line in.
func TestStatusSSHShowsItsLine(t *testing.T) {
	e := newKeyEnv(t, robotAccount())
	e.req(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"inspection":{}}`, http.StatusOK)
	_, real := e.key("robot-main-ssh")
	made := sshOf(real, "default", "robot-main", true)
	theirs := testKey(t, "")
	e.keys = append(e.keys, theirs)
	other := sshOf(publicOf(t, theirs), "default", "robot-main", false)
	// a line of their own, as they would write it: no meshi comment
	otherLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(publicOf(t, theirs)))) + " someone@elsewhere"

	for _, tt := range []struct {
		name string
		st   v1alpha1.AccountSSH
		want *AccountSSH
	}{
		{"as the account controller writes it",
			v1alpha1.AccountSSH{PublicKey: made.PublicKey, FingerprintSHA256: made.FingerprintSHA256, FingerprintMD5: made.FingerprintMD5, Generated: true},
			&made},
		{"another key with the fingerprints of meshi's, made by meshi",
			v1alpha1.AccountSSH{PublicKey: other.PublicKey, FingerprintSHA256: made.FingerprintSHA256, FingerprintMD5: made.FingerprintMD5, Generated: true},
			nil},
		{"another key with the fingerprints of meshi's, given",
			v1alpha1.AccountSSH{PublicKey: otherLine, FingerprintSHA256: made.FingerprintSHA256, FingerprintMD5: made.FingerprintMD5},
			&other},
		{"meshi's key, then another line",
			v1alpha1.AccountSSH{PublicKey: made.PublicKey + "\n" + other.PublicKey, FingerprintSHA256: made.FingerprintSHA256, FingerprintMD5: made.FingerprintMD5, Generated: true},
			nil},
		{"meshi's key, then another line, given",
			v1alpha1.AccountSSH{PublicKey: made.PublicKey + "\n" + otherLine, FingerprintSHA256: made.FingerprintSHA256, FingerprintMD5: made.FingerprintMD5},
			nil},
		{"meshi's key with options",
			v1alpha1.AccountSSH{PublicKey: `command="sh" ` + made.PublicKey, Generated: true},
			&made},
		{"meshi's key with a line break after it",
			v1alpha1.AccountSSH{PublicKey: made.PublicKey + "\n", Generated: true},
			&made},
		{"no key", v1alpha1.AccountSSH{PublicKey: "not a key", FingerprintSHA256: made.FingerprintSHA256, Generated: true}, nil},
		{"empty", v1alpha1.AccountSSH{FingerprintSHA256: made.FingerprintSHA256, FingerprintMD5: made.FingerprintMD5, Generated: true}, nil},
		{"a message comes alone",
			v1alpha1.AccountSSH{PublicKey: other.PublicKey, FingerprintSHA256: made.FingerprintSHA256, Generated: true, Message: "secret robot-main-ssh is not there"},
			&AccountSSH{Message: "secret robot-main-ssh is not there"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e.t = t
			st := tt.st
			e.setStatusSSH(&st)
			e.shown(tt.want)
		})
	}
	e.t = t
	e.noKeys()
}

// TestNewSSHKey: POST .../ssh-key makes a new key into <name>-ssh, only
// on request, and points the account at it.
func TestNewSSHKey(t *testing.T) {
	e := newKeyEnv(t, robotAccount())
	base := "/api/v1/accounts/default/robot-main"
	path := base + "/ssh-key"

	// Without inspection settings: turn SSH on first.
	rec := e.admin(http.MethodPost, path, nil)
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "inspection: meshiaccount default/robot-main has no SSH settings", "turn SSH on first")
	if _, ok := e.getSecret("default", "robot-main-ssh"); ok {
		t.Error("a refused request made a key")
	}

	// A generated key, then a new one: the Secret's data is replaced.
	e.req(http.MethodPatch, base, `{"inspection":{}}`, http.StatusOK)
	sec, pub := e.key("robot-main-ssh")
	got := e.req(http.MethodPost, path, nil, http.StatusOK)
	sec2, pub2 := e.key("robot-main-ssh")
	if keysEqual(pub, pub2) || sec2.UID != sec.UID {
		t.Error("the key was not replaced in robot-main-ssh")
	}
	want := sshOf(pub2, "default", "robot-main", true)
	checkSSH(t, got.SSH, &want)
	if got.SSH.FingerprintSHA256 == ssh.FingerprintSHA256(pub) {
		t.Error("the answer shows the old fingerprint")
	}
	if a := e.getAccount("default", "robot-main").Annotations[v1alpha1.AnnotationSSHKey]; a != sshkey.Annotation(true, pub2) {
		t.Errorf("annotation %q", a)
	}
	if d := auditDetail(t, e.testEnv, "sshKey"); d != "rotated" {
		t.Errorf("audit detail sshKey %q, want rotated", d)
	}
	if !logged(e.testEnv, "account SSH key rotated", "default/robot-main", "token:admin") {
		t.Errorf("no log line of the new key: %q", e.logs.all())
	}

	// A password-only account gets the key and keeps its password.
	e.req(http.MethodPatch, base, `{"inspection":{"sshPrivateKey":null,"password":"`+sshPassword1+`"}}`, http.StatusOK)
	if _, ok := e.getSecret("default", "robot-main-ssh"); ok {
		t.Fatal("the key Secret is still there")
	}
	got = e.req(http.MethodPost, path, nil, http.StatusOK)
	sec3, pub3 := e.key("robot-main-ssh")
	acct := e.getAccount("default", "robot-main")
	if in := acct.Spec.Inspection; refName(in.SSHKeyRef) != "robot-main-ssh" || refName(in.PasswordRef) != "robot-main-ssh-password" {
		t.Errorf("inspection %+v", in)
	}
	if len(sec3.OwnerReferences) != 1 || sec3.OwnerReferences[0].UID != acct.UID || sec3.Type != corev1.SecretTypeSSHAuth {
		t.Errorf("key secret %+v", sec3.ObjectMeta)
	}
	want = sshOf(pub3, "default", "robot-main", true)
	checkSSH(t, got.SSH, &want)
	if got.Inspection == nil || got.Inspection.SSHKeySecret != "robot-main-ssh" || !got.Inspection.PasswordSet {
		t.Errorf("inspection %+v", got.Inspection)
	}
	if d := auditDetail(t, e.testEnv, "sshKey"); d != "generated" {
		t.Errorf("audit detail sshKey %q, want generated", d)
	}
	if !logged(e.testEnv, "account SSH key generated", "default/robot-main", "token:admin") {
		t.Errorf("no log line of the new key: %q", e.logs.all())
	}

	// A key Secret of the account's own stays as it is; the account
	// points at meshi's key from then on.
	own := testKey(t, "")
	e.keys = append(e.keys, own)
	if err := e.client.Create(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "my-key"},
		Data:       map[string][]byte{v1alpha1.SSHPrivateKey: []byte(own)},
	}); err != nil {
		t.Fatal(err)
	}
	e.req(http.MethodPatch, base, `{"inspection":{"existingSecret":"my-key"}}`, http.StatusOK)
	got = e.req(http.MethodPost, path, nil, http.StatusOK)
	if mine, ok := e.getSecret("default", "my-key"); !ok || string(mine.Data[v1alpha1.SSHPrivateKey]) != own || len(mine.OwnerReferences) != 0 {
		t.Error("the account's own key Secret was changed")
	}
	_, pub4 := e.key("robot-main-ssh")
	if ref := refName(e.getAccount("default", "robot-main").Spec.Inspection.SSHKeyRef); ref != "robot-main-ssh" {
		t.Errorf("sshKeyRef %q", ref)
	}
	want = sshOf(pub4, "default", "robot-main", true)
	checkSSH(t, got.SSH, &want)

	// A viewer may not; an unknown account is 404.
	expectError(t, e.do(http.MethodPost, path, viewerToken, nil), http.StatusForbidden, CodeForbidden, "accounts.write")
	expectError(t, e.admin(http.MethodPost, "/api/v1/accounts/default/nope/ssh-key", nil), http.StatusNotFound, CodeNotFound, "meshiaccount default/nope not found")
	if _, again := e.key("robot-main-ssh"); !keysEqual(again, pub4) {
		t.Error("a refused request changed the key")
	}
	e.noKeys()
	noPasswords(t, e.testEnv, e.answers...)
}

// TestKeyWritesOverlap: when another write lands in <name>-ssh between a
// request's own key write and the account's patch, the request changes
// nothing on the account and answers 409, so that the ssh-key
// annotation (made by meshi or given) names the key the Secret holds,
// and no answer shows a key that is not in it.
func TestKeyWritesOverlap(t *testing.T) {
	var e *keyEnv
	// beforePatch, when set, runs once just before the next patch of the
	// account reaches the API server: after the request wrote its key,
	// before the account names it. afterWrite runs once just after the
	// next update of a Secret.
	var beforePatch, afterWrite func()
	once := func(f *func()) {
		if run := *f; run != nil {
			*f = nil
			run()
		}
	}
	funcs := interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if _, ok := obj.(*v1alpha1.MeshiAccount); ok {
				once(&beforePatch)
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if err := c.Update(ctx, obj, opts...); err != nil {
				return err
			}
			if _, ok := obj.(*corev1.Secret); ok {
				once(&afterWrite)
			}
			return nil
		},
	}
	e = &keyEnv{testEnv: newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{PasswordRef: &v1alpha1.SecretReference{Name: "robot-main-ssh-password"}}
	}))}
	base := "/api/v1/accounts/default/robot-main"
	changed := "the SSH key of meshiaccount default/robot-main changed meanwhile; ask again"
	// holds checks that the Secret holds the key other answered with,
	// and that the account names it, made by meshi.
	holds := func(other Account) ssh.PublicKey {
		t.Helper()
		_, pub := e.key("robot-main-ssh")
		want := sshOf(pub, "default", "robot-main", true)
		checkSSH(t, other.SSH, &want)
		acct := e.getAccount("default", "robot-main")
		if a := acct.Annotations[v1alpha1.AnnotationSSHKey]; a != sshkey.Annotation(true, pub) {
			t.Errorf("annotation %q, want %q", a, sshkey.Annotation(true, pub))
		}
		if ref := refName(acct.Spec.Inspection.SSHKeyRef); ref != "robot-main-ssh" {
			t.Errorf("sshKeyRef %q", ref)
		}
		return pub
	}

	// Two new keys: the second lands while the first waits for its patch.
	var other Account
	beforePatch = func() { other = e.req(http.MethodPost, base+"/ssh-key", nil, http.StatusOK) }
	rec := e.admin(http.MethodPost, base+"/ssh-key", nil)
	e.answers = append(e.answers, rec.Body.String())
	expectError(t, rec, http.StatusConflict, CodeConflict, changed)
	holds(other)

	// A pasted key, and a new key meanwhile: the new key stays.
	pasted := testKey(t, "")
	e.keys = append(e.keys, pasted)
	beforePatch = func() { other = e.req(http.MethodPost, base+"/ssh-key", nil, http.StatusOK) }
	rec = e.admin(http.MethodPatch, base, map[string]any{"inspection": map[string]any{"sshPrivateKey": pasted}})
	e.answers = append(e.answers, rec.Body.String())
	expectError(t, rec, http.StatusConflict, CodeConflict, changed)
	last := holds(other)

	// A key written with kubectl just after the request's own: the
	// account stays as it was, and shows the key as given.
	theirs := testKey(t, "")
	e.keys = append(e.keys, theirs)
	afterWrite = func() {
		sec, _ := e.getSecret("default", "robot-main-ssh")
		sec.Data = map[string][]byte{v1alpha1.SSHPrivateKey: []byte(theirs)}
		if err := e.client.Update(context.Background(), sec); err != nil {
			t.Fatal(err)
		}
	}
	rec = e.admin(http.MethodPost, base+"/ssh-key", nil)
	e.answers = append(e.answers, rec.Body.String())
	expectError(t, rec, http.StatusConflict, CodeConflict, changed)
	if a := e.getAccount("default", "robot-main").Annotations[v1alpha1.AnnotationSSHKey]; a != sshkey.Annotation(true, last) {
		t.Errorf("annotation %q, want the one before", a)
	}
	if sec, _ := e.getSecret("default", "robot-main-ssh"); string(sec.Data[v1alpha1.SSHPrivateKey]) != theirs {
		t.Error("the key written with kubectl is not in the Secret")
	}

	// Without an overlap, the same requests go through.
	e.req(http.MethodPost, base+"/ssh-key", nil, http.StatusOK)
	e.req(http.MethodPatch, base, map[string]any{"inspection": map[string]any{"sshPrivateKey": pasted}}, http.StatusOK)
	if a := e.getAccount("default", "robot-main").Annotations[v1alpha1.AnnotationSSHKey]; a != sshkey.Annotation(false, publicOf(t, pasted)) {
		t.Errorf("annotation %q after a pasted key", a)
	}
	e.noKeys()
}

// TestNewSSHKeyTaken: a Secret <name>-ssh meshi does not manage is
// neither replaced nor used; the account stays as it was.
func TestNewSSHKeyTaken(t *testing.T) {
	theirs := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-ssh"},
		Data:       map[string][]byte{v1alpha1.SSHPrivateKey: []byte("theirs")},
	}
	e := newKeyEnv(t, robotAccount(func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "shared-key"}}
	}), theirs)
	rec := e.admin(http.MethodPost, "/api/v1/accounts/default/robot-main/ssh-key", nil)
	expectError(t, rec, http.StatusConflict, CodeConflict, "secret default/robot-main-ssh is there and meshi does not manage it; name it as the existing Secret, or delete it")
	if sec, _ := e.getSecret("default", "robot-main-ssh"); string(sec.Data[v1alpha1.SSHPrivateKey]) != "theirs" {
		t.Error("a Secret meshi does not manage was changed")
	}
	acct := e.getAccount("default", "robot-main")
	if refName(acct.Spec.Inspection.SSHKeyRef) != "shared-key" || acct.Annotations[v1alpha1.AnnotationSSHKey] != "" {
		t.Errorf("a refused request changed the account: %+v %v", acct.Spec.Inspection, acct.Annotations)
	}
	// When the account names it, the advice says to change it with kubectl.
	acct.Spec.Inspection.SSHKeyRef.Name = "robot-main-ssh"
	if err := e.client.Update(context.Background(), acct); err != nil {
		t.Fatal(err)
	}
	rec = e.admin(http.MethodPost, "/api/v1/accounts/default/robot-main/ssh-key", nil)
	expectError(t, rec, http.StatusConflict, CodeConflict, "it is the account's own key Secret, which meshi does not write; change its ssh-privatekey with kubectl")
}
