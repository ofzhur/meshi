// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sshkey

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/secrets"
)

func TestGenerate(t *testing.T) {
	priv, pub, err := Generate("team-a", "robot-main")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(priv, []byte("-----BEGIN OPENSSH PRIVATE KEY-----\n")) {
		t.Errorf("not an OpenSSH private key: %.40q", priv)
	}
	block, _ := pem.Decode(priv)
	if block == nil || block.Type != "OPENSSH PRIVATE KEY" {
		t.Fatalf("PEM block %+v", block)
	}
	signer, err := ssh.ParsePrivateKey(priv)
	if err != nil {
		t.Fatalf("the key does not parse back: %v", err)
	}
	if signer.PublicKey().Type() != ssh.KeyAlgoED25519 || !bytes.Equal(signer.PublicKey().Marshal(), pub.Marshal()) {
		t.Errorf("signer %s, public half %s", signer.PublicKey().Type(), pub.Type())
	}
	raw, err := ssh.ParseRawPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := raw.(*ed25519.PrivateKey); !ok {
		t.Errorf("raw key %T, want ed25519", raw)
	}
	// The comment is in the key's body, which has no passphrase.
	if !bytes.Contains(block.Bytes, []byte("meshi:team-a/robot-main")) {
		t.Error("the key's comment is not meshi:team-a/robot-main")
	}
	// Every key is new.
	_, pub2, err := Generate("team-a", "robot-main")
	if err != nil {
		t.Fatal(err)
	}
	if ssh.FingerprintSHA256(pub) == ssh.FingerprintSHA256(pub2) {
		t.Error("two keys are the same")
	}
}

// signerOf parses a private key of any type for the tests.
func signerOf(t *testing.T, key crypto.Signer) ssh.Signer {
	t.Helper()
	s, err := ssh.NewSignerFromSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestDescribe(t *testing.T) {
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	md5 := regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){15}$`)
	for _, tt := range []struct {
		key  crypto.Signer
		typ  string
		name string
	}{
		{edKey, ssh.KeyAlgoED25519, "ed25519"},
		{ecKey, ssh.KeyAlgoECDSA256, "ECDSA"},
		{rsaKey, ssh.KeyAlgoRSA, "RSA"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pub := signerOf(t, tt.key).PublicKey()
			d := Describe(pub, "default", "cloud-main")
			if strings.ContainsAny(d.Line, "\n\r") || !strings.HasPrefix(d.Line, tt.typ+" ") || !strings.HasSuffix(d.Line, " meshi:default/cloud-main") {
				t.Errorf("line %q", d.Line)
			}
			if n := len(strings.Fields(d.Line)); n != 3 {
				t.Errorf("line %q has %d fields, want type, base64 and the comment", d.Line, n)
			}
			parsed, comment, options, rest, err := ssh.ParseAuthorizedKey([]byte(d.Line))
			if err != nil || comment != "meshi:default/cloud-main" || len(options) != 0 || len(rest) != 0 || !bytes.Equal(parsed.Marshal(), pub.Marshal()) {
				t.Errorf("the line does not parse back: %v, comment %q, options %v", err, comment, options)
			}
			if d.SHA256 != ssh.FingerprintSHA256(pub) || !strings.HasPrefix(d.SHA256, "SHA256:") {
				t.Errorf("SHA256 %q", d.SHA256)
			}
			if d.MD5 != ssh.FingerprintLegacyMD5(pub) || !md5.MatchString(d.MD5) {
				t.Errorf("MD5 %q", d.MD5)
			}
		})
	}
}

func testScheme(t *testing.T) *runtime.Scheme {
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

// account is default/robot-main with a key Secret named keyRef ("": none).
func account(keyRef, annotation string) *v1alpha1.MeshiAccount {
	a := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main", UID: "uid-robot-main"}}
	if keyRef != "" {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: keyRef}}
	}
	if annotation != "" {
		a.Annotations = map[string]string{v1alpha1.AnnotationSSHKey: annotation}
	}
	return a
}

// managed is the Secret robot-main-ssh as the API makes it, holding key.
func managed(key []byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default", Name: "robot-main-ssh",
			Labels:          map[string]string{v1alpha1.LabelManagedBy: v1alpha1.ManagedByMeshi, v1alpha1.LabelAccount: "robot-main"},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiAccount", Name: "robot-main", UID: "uid-robot-main"}},
		},
		Type: corev1.SecretTypeSSHAuth,
		Data: map[string][]byte{v1alpha1.SSHPrivateKey: key},
	}
}

func reader(t *testing.T, objs ...client.Object) client.Reader {
	t.Helper()
	return fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
}

func TestLoad(t *testing.T) {
	priv, pub, err := Generate("default", "robot-main")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	signer, info, err := Load(ctx, reader(t, managed(priv)), account("robot-main-ssh", Annotation(true, pub)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(signer.PublicKey().Marshal(), pub.Marshal()) || info.Public != Describe(pub, "default", "robot-main") || !info.Generated {
		t.Errorf("info %+v", info)
	}

	// A key given in a Secret of your own.
	own := managed(priv)
	own.Name, own.Labels, own.OwnerReferences = "my-key", nil, nil
	_, info, err = Load(ctx, reader(t, own), account("my-key", ""))
	if err != nil || info.Generated || info.Public.SHA256 != ssh.FingerprintSHA256(pub) {
		t.Errorf("a key of your own: %+v, %v", info, err)
	}

	passphrase, err := ssh.MarshalPrivateKeyWithPassphrase(ed25519.NewKeyFromSeed(make([]byte, 32)), "k", []byte("secret words"))
	if err != nil {
		t.Fatal(err)
	}
	system := managed(priv)
	system.Labels = map[string]string{secrets.LabelSystemSecret: secrets.SystemSecretValue}
	ofHost := managed(priv)
	ofHost.Labels = map[string]string{v1alpha1.LabelManagedBy: "meshi", v1alpha1.LabelHost: "robot-main-2345678"}
	for _, tt := range []struct {
		name    string
		secret  *corev1.Secret
		is      func(error) bool
		message string
		problem string
	}{
		{"missing", nil, apierrors.IsNotFound,
			`reading the inspection secret default/robot-main-ssh: secrets "robot-main-ssh" not found`,
			"secret robot-main-ssh is not there"},
		{"no ssh-privatekey", func() *corev1.Secret { s := managed(nil); s.Data = map[string][]byte{"id_ed25519": priv}; return s }(),
			func(err error) bool { return errors.Is(err, ErrNoKey) },
			"the inspection secret default/robot-main-ssh has no ssh-privatekey",
			"secret robot-main-ssh has no ssh-privatekey"},
		{"a broken key", managed([]byte("-----BEGIN OPENSSH PRIVATE KEY-----\nbroken\n-----END OPENSSH PRIVATE KEY-----\n")),
			func(err error) bool { return errors.Is(err, ErrUnusable) },
			"the ssh-privatekey of secret default/robot-main-ssh is no usable private key (a key with a passphrase is not): ",
			"the ssh-privatekey of secret robot-main-ssh is no private key meshi can read (OpenSSH or PEM; ed25519, ECDSA or RSA)"},
		{"a passphrase", managed(pem.EncodeToMemory(passphrase)),
			func(err error) bool {
				var pme *ssh.PassphraseMissingError
				return errors.As(err, &pme) && errors.Is(err, ErrUnusable)
			},
			"the ssh-privatekey of secret default/robot-main-ssh is no usable private key (a key with a passphrase is not): ",
			"the ssh-privatekey of secret robot-main-ssh is protected by a passphrase; meshi needs a key without one"},
		{"meshi's own Secret", system,
			func(err error) bool {
				var e *ispclient.Error
				return errors.Is(err, ispclient.ErrSystemSecret) && errors.As(err, &e) && e.Reason == ispclient.ReasonSecretNotAllowed
			},
			"the inspection secret default/robot-main-ssh: it is a Secret meshi writes for itself (label meshi.zhurko.de/system-secret)",
			"secret robot-main-ssh is one meshi writes for itself (label meshi.zhurko.de/system-secret); an account cannot use it"},
		{"a host's login", ofHost,
			func(err error) bool {
				var e *ispclient.Error
				return errors.Is(err, ispclient.ErrHostSecret) && errors.As(err, &e) && e.Reason == ispclient.ReasonSecretNotAllowed
			},
			"the inspection secret default/robot-main-ssh: it is a Secret that meshi made for a host (label meshi.zhurko.de/host)",
			"secret robot-main-ssh is a Secret that meshi made for a host (label meshi.zhurko.de/host); an account cannot use it"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var objs []client.Object
			if tt.secret != nil {
				objs = append(objs, tt.secret)
			}
			signer, _, err := Load(ctx, reader(t, objs...), account("robot-main-ssh", Annotation(true, pub)))
			if err == nil || signer != nil {
				t.Fatalf("signer %v, error %v", signer, err)
			}
			if !tt.is(err) {
				t.Errorf("error %v is not the expected kind", err)
			}
			if !strings.HasPrefix(err.Error(), tt.message) {
				t.Errorf("message %q, want %q", err, tt.message)
			}
			if got := Problem(err, "robot-main-ssh"); got != tt.problem {
				t.Errorf("problem %q, want %q", got, tt.problem)
			}
			for _, part := range []string{string(priv), "broken"} {
				if strings.Contains(Problem(err, "robot-main-ssh"), part) {
					t.Errorf("the problem holds the Secret's data")
				}
			}
		})
	}

	// No key Secret named.
	if _, _, err := Load(ctx, reader(t), account("", "")); !errors.Is(err, ErrNoKeyRef) {
		t.Errorf("no sshKeyRef: %v", err)
	}
	// An API server that cannot be read is no problem of the Secret.
	if got := Problem(errors.New("connection refused"), "robot-main-ssh"); got != "" {
		t.Errorf("problem of a read error %q", got)
	}
}

func TestGenerated(t *testing.T) {
	priv, pub, err := Generate("default", "robot-main")
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := Generate("default", "robot-main")
	if err != nil {
		t.Fatal(err)
	}
	generated := Annotation(true, pub)
	if generated != "generated "+ssh.FingerprintSHA256(pub) || Annotation(false, pub) != "given "+ssh.FingerprintSHA256(pub) {
		t.Fatalf("annotations %q, %q", generated, Annotation(false, pub))
	}
	for _, tt := range []struct {
		name   string
		acct   *v1alpha1.MeshiAccount
		secret func(*corev1.Secret)
		want   bool
	}{
		{"the annotation matches", account("robot-main-ssh", generated), nil, true},
		{"the annotation names another key", account("robot-main-ssh", Annotation(true, other)), nil, false},
		{"given", account("robot-main-ssh", Annotation(false, pub)), nil, false},
		{"no annotation", account("robot-main-ssh", ""), nil, false},
		{"an unmanaged Secret", account("robot-main-ssh", generated), func(s *corev1.Secret) { s.Labels = nil }, false},
		{"owned by another account", account("robot-main-ssh", generated), func(s *corev1.Secret) { s.OwnerReferences[0].UID = "uid-other" }, false},
		{"another Secret name", account("shared-key", generated), func(s *corev1.Secret) { s.Name = "shared-key" }, false},
	} {
		sec := managed(priv)
		if tt.secret != nil {
			tt.secret(sec)
		}
		if got := Generated(tt.acct, sec, pub); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
		// Load says the same.
		_, info, err := Load(context.Background(), reader(t, sec), tt.acct)
		if err != nil || info.Generated != tt.want {
			t.Errorf("%s: Load says generated %v (%v), want %v", tt.name, info.Generated, err, tt.want)
		}
	}
}

// ManagedSecret takes only a Secret meshi made for this very account.
func TestManagedSecret(t *testing.T) {
	acct := account("robot-main-ssh", "")
	owned := managed(nil)
	for _, tt := range []struct {
		name string
		mod  func(*corev1.Secret)
		want bool
	}{
		{"made for the account", func(*corev1.Secret) {}, true},
		{"no owners", func(s *corev1.Secret) { s.OwnerReferences = nil }, true},
		{"not managed", func(s *corev1.Secret) { delete(s.Labels, v1alpha1.LabelManagedBy) }, false},
		{"managed by another", func(s *corev1.Secret) { s.Labels[v1alpha1.LabelManagedBy] = "helm" }, false},
		{"labeled for another account", func(s *corev1.Secret) { s.Labels[v1alpha1.LabelAccount] = "cloud-main" }, false},
		{"no owners, labeled for another account", func(s *corev1.Secret) {
			s.OwnerReferences = nil
			s.Labels[v1alpha1.LabelAccount] = "cloud-main"
		}, false},
		{"no account label", func(s *corev1.Secret) { delete(s.Labels, v1alpha1.LabelAccount) }, false},
		{"owned by another account", func(s *corev1.Secret) {
			s.OwnerReferences[0].Name, s.OwnerReferences[0].UID = "cloud-main", "uid-cloud-main"
		}, false},
		{"owned by an earlier account of the name", func(s *corev1.Secret) { s.OwnerReferences[0].UID = "uid-old" }, false},
		{"a system Secret", func(s *corev1.Secret) { s.Labels[secrets.LabelSystemSecret] = secrets.SystemSecretValue }, false},
	} {
		sec := owned.DeepCopy()
		tt.mod(sec)
		if got := ManagedSecret(sec, acct); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}
