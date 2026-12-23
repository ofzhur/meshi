// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package hostlogin is the Secret of a host's own login (spec.login of a
// MeshiHost): <host>-login, with the password or the private key that meshi
// logs in to that one server with. The host controller reads and deletes
// it, the API writes it.
//
// The Secret says which login it is for (v1alpha1.LoginText), and meshi
// uses it for no other. Whoever may change a host, but not read Secrets,
// would otherwise change the user, the port or the host key and receive the
// password.
//
// Secrets are read by name through the API reader: they are not cached. No
// error holds a value of one.
package hostlogin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// secondLook is how long Load waits before it reads a Secret again that is
// missing or for another login. The API writes the host first and the
// Secret right after it, and a login may start in between.
const secondLook = 2 * time.Second

var (
	// ErrOtherLogin: the Secret is for another login than the host's, or
	// does not say for which.
	ErrOtherLogin = errors.New("the secret is not for this login")
	// ErrNotManaged: meshi did not make the Secret, and leaves it alone.
	ErrNotManaged = errors.New("the secret was not made by meshi")
)

// problem is an error with its own message, and what it is for errors.Is
// and errors.As.
type problem struct {
	msg string
	err error
}

func (p *problem) Error() string { return p.msg }
func (p *problem) Unwrap() error { return p.err }

// NeedsSecret says whether the host's own login has a password or a key of
// its own, and so a Secret. A kind of login that this meshi does not know
// counts: its Secret is not to be deleted as one that nothing needs.
func NeedsSecret(host *v1alpha1.MeshiHost) bool {
	l := host.Spec.Login
	return l != nil && v1alpha1.LoginAuth(l) != v1alpha1.LoginAccountKey
}

// labeled says whether a Secret is the one of the host's name and carries
// the labels of those meshi makes for a host, and not the one of those it
// writes for itself.
func labeled(sec *corev1.Secret, host *v1alpha1.MeshiHost) bool {
	return sec != nil && sec.Namespace == host.Namespace && sec.Name == v1alpha1.HostLoginSecretName(host.Name) &&
		sec.Labels[v1alpha1.LabelManagedBy] == v1alpha1.ManagedByMeshi && sec.Labels[v1alpha1.LabelHost] == v1alpha1.LabelValue(host.Name) &&
		!ofMeshi(sec)
}

// ofMeshi says whether a Secret is one that meshi writes for itself.
func ofMeshi(sec *corev1.Secret) bool {
	_, ok := sec.Labels[secrets.LabelSystemSecret]
	return ok
}

// owners are the UIDs of the hosts of the host's name that own a Secret.
func owners(sec *corev1.Secret, host *v1alpha1.MeshiHost) []types.UID {
	var out []types.UID
	for _, ref := range sec.OwnerReferences {
		gv, err := schema.ParseGroupVersion(ref.APIVersion)
		if err == nil && gv.Group == v1alpha1.GroupVersion.Group && ref.Kind == "MeshiHost" && ref.Name == host.Name {
			out = append(out, ref.UID)
		}
	}
	return out
}

// Managed says whether a Secret is the one meshi made for this host, so
// that meshi may overwrite and delete it: it has the labels of one and is
// owned by this host, not only by one of its name.
func Managed(sec *corev1.Secret, host *v1alpha1.MeshiHost) bool {
	if !labeled(sec, host) {
		return false
	}
	for _, uid := range owners(sec, host) {
		if uid == host.UID {
			return true
		}
	}
	return false
}

// Leftover says whether a Secret is one meshi made for an earlier host of
// this name, which is gone: the garbage collector has not come yet.
func Leftover(sec *corev1.Secret, host *v1alpha1.MeshiHost) bool {
	return labeled(sec, host) && len(owners(sec, host)) > 0 && !Managed(sec, host)
}

// OfHost says whether meshi made a Secret for the login of a host, whatever
// host that is. An account must not use one: its password would go to the
// servers of the account, and not only to the host key that somebody
// confirmed for the one server.
func OfHost(sec *corev1.Secret) bool {
	_, ok := sec.Labels[v1alpha1.LabelHost]
	return ok
}

// Check says why meshi does not write over a Secret (ErrNotManaged): it is
// one that somebody made by hand under this name. nil for no Secret, one
// that meshi manages for the host, and a leftover.
func Check(sec *corev1.Secret, host *v1alpha1.MeshiHost) error {
	if sec == nil || Managed(sec, host) || Leftover(sec, host) {
		return nil
	}
	return &problem{msg: fmt.Sprintf("the Secret %s was not made by meshi: change it there, or delete it", sec.Name), err: ErrNotManaged}
}

// Read reads the Secret of the host's login, whoever made it; nil when there
// is none.
func Read(ctx context.Context, reader client.Reader, host *v1alpha1.MeshiHost) (*corev1.Secret, error) {
	key := types.NamespacedName{Namespace: host.Namespace, Name: v1alpha1.HostLoginSecretName(host.Name)}
	var sec corev1.Secret
	if err := reader.Get(ctx, key, &sec); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading the Secret %s: %w", key.Name, err)
	}
	return &sec, nil
}

// Load is what the host's own login logs in with: the private key of a
// login with one, or the password. A login with the account's key has
// neither, and neither has a host without a login of its own. The Secret
// may be one that meshi made or one made by hand; it must name this login.
// One that is missing or names another login is read a second time after
// secondLook.
func Load(ctx context.Context, reader client.Reader, host *v1alpha1.MeshiHost) (ssh.Signer, string, error) {
	if !NeedsSecret(host) {
		return nil, "", nil
	}
	sec, err := forLogin(ctx, reader, host)
	if apierrors.IsNotFound(err) || errors.Is(err, ErrOtherLogin) {
		select {
		case <-ctx.Done():
			return nil, "", err
		case <-time.After(secondLook):
		}
		sec, err = forLogin(ctx, reader, host)
	}
	if err != nil {
		return nil, "", err
	}
	switch auth := v1alpha1.LoginAuth(host.Spec.Login); auth {
	case v1alpha1.LoginPassword:
		// a file written by echo ends in a line break; the password does not
		password := withoutLineBreak(sec.Data[v1alpha1.SSHPassword])
		if password == "" {
			return nil, "", fmt.Errorf("the Secret %s has no %s", sec.Name, v1alpha1.SSHPassword)
		}
		return nil, password, nil
	case v1alpha1.LoginKey:
		data := sec.Data[v1alpha1.SSHPrivateKey]
		if len(data) == 0 {
			return nil, "", fmt.Errorf("the Secret %s has no %s", sec.Name, v1alpha1.SSHPrivateKey)
		}
		signer, err := sshkey.Parse(data, sec.Name)
		return signer, "", err
	default:
		return nil, "", fmt.Errorf("the host's login has the auth %q, which this meshi does not know", auth)
	}
}

// forLogin is the Secret, once it may be used for the host's login: it is
// there (else a NotFound), is not one that meshi writes for itself, and
// names this login (else ErrOtherLogin).
func forLogin(ctx context.Context, reader client.Reader, host *v1alpha1.MeshiHost) (*corev1.Secret, error) {
	name := v1alpha1.HostLoginSecretName(host.Name)
	sec, err := Read(ctx, reader, host)
	switch {
	case err != nil:
		return nil, err
	case sec == nil:
		return nil, &problem{msg: fmt.Sprintf("the Secret %s of this host's login is not there: set the login again", name),
			err: apierrors.NewNotFound(corev1.Resource("secrets"), name)}
	case ofMeshi(sec):
		return nil, &ispclient.Error{Reason: ispclient.ReasonSecretNotAllowed, Err: &problem{
			msg: fmt.Sprintf("the Secret %s is one meshi writes for itself (label %s); a host's login cannot use it", name, secrets.LabelSystemSecret),
			err: ispclient.ErrSystemSecret}}
	}
	if want := v1alpha1.LoginText(host.Spec.Login); withoutLineBreak(sec.Data[v1alpha1.LoginSecretLogin]) != want {
		// not %q: whoever puts the text in copies it, and an escaped user
		// (CORP\\admin) would never be the login's
		return nil, &problem{msg: fmt.Sprintf(
			"the Secret %s is not for this login: set the login again, or, where you made the Secret yourself, put \"%s\" into its key %s",
			name, want, v1alpha1.LoginSecretLogin), err: ErrOtherLogin}
	}
	return sec, nil
}

// withoutLineBreak is a value of a Secret without one line break at its
// end.
func withoutLineBreak(value []byte) string {
	return strings.TrimSuffix(strings.TrimSuffix(string(value), "\n"), "\r")
}

// Put makes the Secret what the host's login, as the host has it now, asks
// for. credential is the password or the private key; a login that needs
// none has its Secret deleted. have is the Secret as Read returned it before
// the host was written, nil for none: only that one is replaced or deleted,
// and a leftover goes first. One that somebody made by hand is left alone
// (Check). The error of a Secret that is another one meanwhile is the API
// server's: Conflict, AlreadyExists or NotFound.
func Put(ctx context.Context, c client.Client, host *v1alpha1.MeshiHost, have *corev1.Secret, credential []byte) error {
	if err := Check(have, host); err != nil {
		return err
	}
	if have != nil && (!NeedsSecret(host) || Leftover(have, host)) {
		if err := Delete(ctx, c, have); err != nil {
			return err
		}
		have = nil
	}
	if !NeedsSecret(host) {
		return nil
	}
	key := v1alpha1.SSHPassword
	if v1alpha1.LoginAuth(host.Spec.Login) == v1alpha1.LoginKey {
		key = v1alpha1.SSHPrivateKey
	}
	name := v1alpha1.HostLoginSecretName(host.Name)
	if len(credential) == 0 {
		return fmt.Errorf("the host's login has no %s to put into the Secret %s", key, name)
	}
	// as a whole: the other kind's key goes with a change of the kind
	data := map[string][]byte{key: credential, v1alpha1.LoginSecretLogin: []byte(v1alpha1.LoginText(host.Spec.Login))}
	if have != nil {
		sec := have.DeepCopy()
		sec.Data, sec.StringData = data, nil
		if err := c.Update(ctx, sec); err != nil {
			return fmt.Errorf("writing the Secret %s: %w", name, quiet(err))
		}
		return nil
	}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: host.Namespace, Name: name, Labels: map[string]string{
			v1alpha1.LabelManagedBy: v1alpha1.ManagedByMeshi, v1alpha1.LabelHost: v1alpha1.LabelValue(host.Name),
		}},
		// not a type that names its data: a Secret's type cannot change, and
		// the kind of the login can
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}
	if err := controllerutil.SetOwnerReference(host, sec, c.Scheme()); err != nil {
		return fmt.Errorf("owning the Secret %s: %w", name, err)
	}
	if err := c.Create(ctx, sec); err != nil {
		return fmt.Errorf("making the Secret %s: %w", name, quiet(err))
	}
	return nil
}

// Delete deletes a Secret as it was read, one that is Managed or a Leftover:
// a write in between is a Conflict. One that is gone is no error.
func Delete(ctx context.Context, c client.Writer, sec *corev1.Secret) error {
	err := c.Delete(ctx, sec, client.Preconditions{UID: &sec.UID, ResourceVersion: &sec.ResourceVersion})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting the Secret %s: %w", sec.Name, err)
	}
	return nil
}

// Tidy deletes the Secret that meshi made for a login which the host does
// not have any more. The host is read again after the Secret, both past the
// cache: a login is written into the host first and into its Secret then,
// so one that somebody sets meanwhile is in the host that is read, or its
// Secret is another one by the time this one is to be deleted (a Conflict).
func Tidy(ctx context.Context, reader client.Reader, c client.Writer, host *v1alpha1.MeshiHost) error {
	sec, err := Read(ctx, reader, host)
	if err != nil || !Managed(sec, host) {
		return err
	}
	var now v1alpha1.MeshiHost
	switch err := reader.Get(ctx, client.ObjectKeyFromObject(host), &now); {
	case apierrors.IsNotFound(err):
		return nil // the Secret goes with it
	case err != nil:
		return fmt.Errorf("reading the MeshiHost %s/%s: %w", host.Namespace, host.Name, err)
	case NeedsSecret(&now):
		return nil
	}
	return Delete(ctx, c, sec)
}

// quiet is an error of a write without the words of an API server that
// refused the Secret itself: they may quote it.
func quiet(err error) error {
	if reason := apierrors.ReasonForError(err); reason == metav1.StatusReasonInvalid || reason == metav1.StatusReasonBadRequest {
		return fmt.Errorf("the API server refused it (%s)", reason)
	}
	return err
}
