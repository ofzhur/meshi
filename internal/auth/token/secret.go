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
	"strings"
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

// Key is where the Secret is.
func (s Secret) Key() client.ObjectKey {
	return client.ObjectKey{Namespace: s.Namespace, Name: secrets.KubernetesSecretName(secrets.ItemTokens)}
}

// Where implements Source.
func (s Secret) Where(role authz.Role) string {
	return "the key " + string(role) + " of the Secret " + s.Key().String()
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
	err := s.Reader.Get(ctx, s.Key(), &sec)
	if apierrors.IsNotFound(err) {
		return nil, "", fmt.Errorf("the Secret %s: %w", s.Key(), fs.ErrNotExist)
	}
	if err != nil {
		return nil, "", away{fmt.Errorf("reading the Secret %s: %w", s.Key(), err)}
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
	if err := s.Reader.Get(ctx, s.Key(), &there); !apierrors.IsNotFound(err) {
		return false, err
	}
	if err := w.Create(ctx, s.new(Roles...)); !apierrors.IsAlreadyExists(err) {
		return err == nil, err
	}
	return false, nil
}

// new is the Secret with a new random token for each of roles.
func (s Secret) new(roles ...authz.Role) *corev1.Secret {
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: s.Key().Namespace, Name: s.Key().Name,
			// The marks of a Secret that meshi writes for itself. No account
			// can be pointed at it.
			Labels:      map[string]string{secrets.LabelSystemSecret: secrets.SystemSecretValue},
			Annotations: map[string]string{secrets.AnnotationSystemItem: secrets.ItemTokens},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{},
	}
	for _, role := range roles {
		sec.Data[string(role)] = []byte((rand.Text() + rand.Text())[:secretTokenLength])
	}
	return sec
}

// Has says whether there is anything for role that may be a token. When nobody
// can open the Secret, the error is one of inprocess.IsUnreadable.
func (s Secret) Has(ctx context.Context, role authz.Role) (bool, error) {
	b, _, err := s.Read(ctx, role, "")
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return strings.TrimSpace(string(b)) != "", err
}

// Show returns role's token, as Files.Show does.
func (s Secret) Show(ctx context.Context, role authz.Role) (string, error) {
	b, _, err := s.Read(ctx, role, "")
	text := strings.TrimSpace(string(b))
	switch {
	case errors.Is(err, fs.ErrNotExist), err == nil && text == "":
		return "", noToken(fmt.Sprintf("the role %s has no token: there is none in %s", role, s.Where(role)))
	case err != nil:
		return "", err
	case strings.HasPrefix(strings.ToLower(text), VerifierPrefix):
		return "", fmt.Errorf("%s holds only the SHA-256 of the token: the token itself is where somebody has kept it", s.Where(role))
	case len(text) < MinLength:
		return "", fmt.Errorf("%s holds %d characters, which is too short for a token: the role %s is off", s.Where(role), len(text), role)
	}
	return text, nil
}

// replaceAttempts is how often Replace tries, while others write the Secret.
const replaceAttempts = 5

// Replace gives role a new random token, and makes the Secret when there is
// none. The other role keeps its token. Only when nobody can open the Secret any
// more, another one takes its place, and the token of the other role is gone too.
// had says whether role may have had a token until now.
func (s Secret) Replace(ctx context.Context, w client.Writer, role authz.Role) (had bool, err error) {
	for attempt := 1; ; attempt++ {
		if had, err = s.replace(ctx, w, role); attempt == replaceAttempts ||
			!apierrors.IsConflict(err) && !apierrors.IsAlreadyExists(err) && !apierrors.IsNotFound(err) {
			return had, err
		}
	}
}

func (s Secret) replace(ctx context.Context, w client.Writer, role authz.Role) (had bool, err error) {
	var there corev1.Secret
	err = s.Reader.Get(ctx, s.Key(), &there)
	fresh := s.new(role)
	switch {
	case inprocess.IsUnreadable(err):
		if err := w.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: s.Key().Namespace, Name: s.Key().Name}}); err != nil {
			return true, err
		}
		return true, w.Create(ctx, fresh)
	case apierrors.IsNotFound(err):
		return false, w.Create(ctx, fresh)
	case err != nil:
		return false, err
	}
	had = strings.TrimSpace(string(there.Data[string(role)])) != ""
	if there.Data == nil {
		there.Data = map[string][]byte{}
	}
	there.Data[string(role)] = fresh.Data[string(role)]
	return had, w.Update(ctx, &there)
}
