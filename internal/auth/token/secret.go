// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package token

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/secrets"
)

// secretTimeout is how long a request waits for the tokens, at most, when
// the database neither answers nor fails. The next one that asks for them
// comes a check interval later.
const secretTimeout = 3 * time.Second

// Secret is the Source of a Secret of meshi's own with a key per role, admin
// and viewer. It has the name and the form of the one that the chart makes in
// a cluster, where its keys are mounted as Files. meshi reads it itself when
// it is in its own database: there it is encrypted, and the same for every
// meshi on that database.
type Secret struct {
	// Reader reads it, past every cache.
	Reader client.Reader
	// Namespace is meshi's own.
	Namespace string
}

var _ Source = Secret{}

// key is where the Secret is.
func (s Secret) key() client.ObjectKey {
	return client.ObjectKey{Namespace: s.Namespace, Name: secrets.KubernetesSecretName(secrets.ItemTokens)}
}

// Where implements Source.
func (s Secret) Where(role authz.Role) string {
	return "the key " + string(role) + " of the Secret " + s.key().String()
}

// What implements Source.
func (Secret) What() string { return "token" }

// Read implements Source. Only a database that answers says that a role has
// no token: whatever else goes wrong is an ErrUnavailable. When it answers and
// the Secret cannot be opened, as its key is missing here or it is damaged, it is
// an errUnreadable too. Read returns the value of a known version too, which has
// come with it.
func (s Secret) Read(ctx context.Context, role authz.Role, _ string) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(ctx, secretTimeout)
	defer cancel()
	var sec corev1.Secret
	err := s.Reader.Get(ctx, s.key(), &sec)
	if apierrors.IsNotFound(err) {
		return nil, "", fmt.Errorf("the Secret %s: %w", s.key(), fs.ErrNotExist)
	}
	if err != nil {
		return nil, "", away{fmt.Errorf("reading the Secret %s: %w", s.key(), err)}
	}
	value, ok := sec.Data[string(role)]
	switch {
	case !ok:
		return nil, "", fmt.Errorf("%s: %w", s.Where(role), fs.ErrNotExist)
	case len(value) > MaxFileSize:
		return nil, "", fmt.Errorf("%s holds more than %d bytes", s.Where(role), MaxFileSize)
	}
	return value, sec.ResourceVersion, nil
}

// errUnreadable is an ErrUnavailable of a database that is there. That may stay
// so until a person does something, and what was read before says less and less.
var errUnreadable = errors.New("the tokens are there, and cannot be read")

// away is the error of a source that cannot be read now: an ErrUnavailable
// that says why, for the log.
type away struct{ error }

// Is implements errors.Is.
func (a away) Is(target error) bool {
	return target == error(ErrUnavailable) || target == errUnreadable && inprocess.IsUnreadable(a.error)
}

// Unwrap implements errors.Is and errors.As.
func (a away) Unwrap() error { return a.error }

// secretTokenLength is how many characters a token of the chart has.
const secretTokenLength = 48

// Make makes the Secret with a new random token for each role, and says
// whether it did. One that is there stays as it is: a role whose key somebody
// has emptied or taken out of it is off, and stays off. So of several that
// make it at once one does, and all of them have its tokens. One that nobody can
// open (inprocess.IsUnreadable) is there too, and the error says so: only a person
// can take it away.
func (s Secret) Make(ctx context.Context, w client.Writer) (made bool, err error) {
	// Not at once with the write, which a database that is only read refuses.
	var there corev1.Secret
	if err := s.Reader.Get(ctx, s.key(), &there); !apierrors.IsNotFound(err) {
		return false, err
	}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: s.key().Namespace, Name: s.key().Name,
			// The marks of a Secret that meshi writes for itself. No account
			// can be pointed at it.
			Labels:      map[string]string{secrets.LabelSystemSecret: secrets.SystemSecretValue},
			Annotations: map[string]string{secrets.AnnotationSystemItem: secrets.ItemTokens},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{},
	}
	for _, role := range Roles {
		sec.Data[string(role)] = []byte((rand.Text() + rand.Text())[:secretTokenLength])
	}
	if err := w.Create(ctx, sec); !apierrors.IsAlreadyExists(err) {
		return err == nil, err
	}
	return false, nil
}
