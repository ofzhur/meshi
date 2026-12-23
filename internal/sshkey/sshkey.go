// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package sshkey is an account's SSH key: the key meshi makes for an
// account, the public half meshi shows of a key, and the loading of the
// key an account names. The API, both controllers and the operations
// that log in with the key share it, and internal/hostlogin its parser.
//
// Code that puts the account's key anywhere (a server's authorized_keys,
// a rescue system) takes the public line from the signer its own Load
// returned, never from the account's status.ssh, which is for display.
package sshkey

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/secrets"
)

// SecretName is the name of the Secret meshi keeps an account's key in:
// <account>-ssh.
func SecretName(account string) string { return account + "-ssh" }

// Comment is the comment of an account's key: meshi:<namespace>/<account>.
func Comment(namespace, account string) string {
	return "meshi:" + namespace + "/" + account
}

// Generate makes a new key for an account: an Ed25519 key pair, the
// private half in OpenSSH PEM form with the account's Comment. It
// returns the private half, for the account's Secret only, and the
// public half.
func Generate(namespace, account string) ([]byte, ssh.PublicKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generating an Ed25519 key: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, Comment(namespace, account))
	if err != nil {
		return nil, nil, fmt.Errorf("encoding the new key: %w", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return nil, nil, fmt.Errorf("encoding the new key's public half: %w", err)
	}
	return pem.EncodeToMemory(block), sshPub, nil
}

// Public is the public half of a key as meshi shows it.
type Public struct {
	// Line is the key as an authorized_keys line, without options and
	// without a line break: type, base64 and the comment
	// meshi:<namespace>/<account>.
	Line string
	// SHA256 is the key's SHA256 fingerprint, SHA256:...
	SHA256 string
	// MD5 is the key's MD5 fingerprint, aa:bb:..., as Hetzner Robot shows
	// keys.
	MD5 string
}

// Describe is the public half of an account's key as meshi shows it.
func Describe(pub ssh.PublicKey, namespace, account string) Public {
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	return Public{
		Line:   line + " " + Comment(namespace, account),
		SHA256: ssh.FingerprintSHA256(pub),
		MD5:    ssh.FingerprintLegacyMD5(pub),
	}
}

// Annotation is the value of an account's meshi.zhurko.de/ssh-key
// annotation for a key written into its Secret <account>-ssh: generated
// says whether meshi made it.
func Annotation(generated bool, pub ssh.PublicKey) string {
	word := v1alpha1.SSHKeyGiven
	if generated {
		word = v1alpha1.SSHKeyGenerated
	}
	return word + " " + ssh.FingerprintSHA256(pub)
}

// Generated says whether pub, the key read from sec, is one meshi made
// for the account: the account's sshKeyRef names <account>-ssh, sec is
// that Secret and one meshi manages for the account (ManagedSecret), and
// the account's meshi.zhurko.de/ssh-key annotation says generated with
// pub's SHA256 fingerprint. A key changed with kubectl is then given.
func Generated(acct *v1alpha1.MeshiAccount, sec *corev1.Secret, pub ssh.PublicKey) bool {
	name := SecretName(acct.Name)
	in := acct.Spec.Inspection
	if in == nil || in.SSHKeyRef == nil || in.SSHKeyRef.Name != name {
		return false
	}
	if sec == nil || sec.Name != name || sec.Namespace != acct.Namespace || !ManagedSecret(sec, acct) {
		return false
	}
	return acct.Annotations[v1alpha1.AnnotationSSHKey] == Annotation(true, pub)
}

// ManagedSecret says whether a Secret is one meshi made for the account,
// so that the API may replace or delete it: labeled managed-by meshi,
// with the account label naming this account, without meshi's
// system-secret label, and, when it has owners, owned by the account
// (its UID too, when the account has one). A Secret labeled for another
// account, or one without owners whose account label names another
// account, is not.
func ManagedSecret(sec *corev1.Secret, acct *v1alpha1.MeshiAccount) bool {
	if sec.Labels[v1alpha1.LabelManagedBy] != v1alpha1.ManagedByMeshi || ispclient.CheckAccountSecret(sec) != nil {
		return false
	}
	if sec.Labels[v1alpha1.LabelAccount] != v1alpha1.LabelValue(acct.Name) {
		return false
	}
	if len(sec.OwnerReferences) == 0 {
		return true
	}
	for _, ref := range sec.OwnerReferences {
		if ref.Kind == "MeshiAccount" && ref.Name == acct.Name && (acct.UID == "" || ref.UID == acct.UID) {
			return true
		}
	}
	return false
}

// Info is what Load says about the key besides the signer.
type Info struct {
	// Public is the key's public half (Describe).
	Public Public
	// Generated says that meshi made the key (Generated).
	Generated bool
}

// What is wrong with an account's key Secret: Load's errors match one of
// these (errors.Is), or ispclient.ErrSystemSecret for one meshi writes for
// itself, or ispclient.ErrHostSecret for that of a host's own login, or
// the API server's not-found error (apierrors.IsNotFound).
var (
	// ErrNoKeyRef: the account names no key Secret.
	ErrNoKeyRef = errors.New("the account names no SSH key secret (spec.inspection.sshKeyRef)")
	// ErrNoKey: the Secret has no ssh-privatekey.
	ErrNoKey = errors.New("the secret has no " + v1alpha1.SSHPrivateKey)
	// ErrUnusable: the Secret's ssh-privatekey is no key meshi can use.
	ErrUnusable = errors.New("the " + v1alpha1.SSHPrivateKey + " is no usable private key")
)

// loadError is an error of Load: its own message, and what it wraps
// for errors.Is and errors.As.
type loadError struct {
	msg  string
	errs []error
}

func (e *loadError) Error() string   { return e.msg }
func (e *loadError) Unwrap() []error { return e.errs }

// Load reads the key the account's spec.inspection.sshKeyRef names, by name
// through reader (the API reader: Secrets are not cached, listed or watched),
// refuses a Secret an account may not read (ispclient.CheckAccountSecret),
// and parses its ssh-privatekey. It returns the signer and what it is. Its
// errors name the Secret, never its data.
func Load(ctx context.Context, reader client.Reader, acct *v1alpha1.MeshiAccount) (ssh.Signer, Info, error) {
	in := acct.Spec.Inspection
	if in == nil || in.SSHKeyRef == nil {
		return nil, Info{}, fmt.Errorf("account %s: %w", acct.Name, ErrNoKeyRef)
	}
	key := types.NamespacedName{Namespace: acct.Namespace, Name: in.SSHKeyRef.Name}
	var sec corev1.Secret
	if err := reader.Get(ctx, key, &sec); err != nil {
		return nil, Info{}, fmt.Errorf("reading the inspection secret %s: %w", key, err)
	}
	if err := ispclient.CheckAccountSecret(&sec); err != nil {
		return nil, Info{}, &ispclient.Error{Reason: ispclient.ReasonSecretNotAllowed, Err: fmt.Errorf("the inspection secret %s: %w", key, err)}
	}
	data := sec.Data[v1alpha1.SSHPrivateKey]
	if len(data) == 0 {
		return nil, Info{}, &loadError{msg: fmt.Sprintf("the inspection secret %s has no %s", key, v1alpha1.SSHPrivateKey), errs: []error{ErrNoKey}}
	}
	signer, err := Parse(data, key.String())
	if err != nil {
		return nil, Info{}, err
	}
	pub := signer.PublicKey()
	return signer, Info{Public: Describe(pub, acct.Namespace, acct.Name), Generated: Generated(acct, &sec, pub)}, nil
}

// Parse reads the private key that a Secret holds under ssh-privatekey. Its
// error (ErrUnusable) names the Secret, never its data.
func Parse(data []byte, secret string) (ssh.Signer, error) {
	signer, err := ssh.ParsePrivateKey(data)
	if err != nil {
		return nil, &loadError{
			msg:  fmt.Sprintf("the %s of secret %s is no usable private key (a key with a passphrase is not): %v", v1alpha1.SSHPrivateKey, secret, err),
			errs: []error{ErrUnusable, err},
		}
	}
	return signer, nil
}

// Problem is what an account's status.ssh says for an error of Load, in
// meshi's own words, never key material: the Secret named is not there, is
// one meshi writes for itself or the one of a host's own login, has no
// ssh-privatekey, or holds no usable key. "" for an error that says nothing
// about the Secret (the API server could not be read).
func Problem(err error, secret string) string {
	var pme *ssh.PassphraseMissingError
	switch {
	case err == nil:
		return ""
	case apierrors.IsNotFound(err):
		return fmt.Sprintf("secret %s is not there", secret)
	case errors.Is(err, ispclient.ErrSystemSecret):
		return fmt.Sprintf("secret %s is one meshi writes for itself (label %s); an account cannot use it", secret, secrets.LabelSystemSecret)
	case errors.Is(err, ispclient.ErrHostSecret):
		return fmt.Sprintf("secret %s is the one of a host's own login (label %s); an account cannot use it", secret, v1alpha1.LabelHost)
	case errors.Is(err, ErrNoKey):
		return fmt.Sprintf("secret %s has no %s", secret, v1alpha1.SSHPrivateKey)
	case errors.As(err, &pme):
		return fmt.Sprintf("the %s of secret %s is protected by a passphrase; meshi needs a key without one", v1alpha1.SSHPrivateKey, secret)
	case errors.Is(err, ErrUnusable):
		return fmt.Sprintf("the %s of secret %s is no private key meshi can read (OpenSSH or PEM; ed25519, ECDSA or RSA)", v1alpha1.SSHPrivateKey, secret)
	}
	return ""
}
