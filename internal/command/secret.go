// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/controllers"
	"github.com/ofzhur/meshi/internal/secrets"
)

// maxInput is the most that a command reads from its standard input: what
// a Secret holds at most.
const maxInput = corev1.MaxSecretSize

// ownPrefix begins the names of the Secrets that meshi writes for its
// sign-in, and which no provider can name.
const ownPrefix = "meshi-auth-"

func checkSecret(args []string) error {
	name, key := args[0], args[1]
	if msgs := validation.IsDNS1123Subdomain(name); len(msgs) > 0 {
		return fmt.Errorf("%q is not the name of a Secret: %s", name, strings.Join(msgs, "; "))
	}
	if msgs := validation.IsConfigMapKey(key); len(msgs) > 0 {
		return fmt.Errorf("%q is not a key of a Secret: %s", key, strings.Join(msgs, "; "))
	}
	if strings.HasPrefix(name, ownPrefix) {
		return fmt.Errorf("meshi writes the Secret %s itself: take another name for yours, such as meshi-idp-corp", name)
	}
	return nil
}

// secretSet writes one value. It stays away from the Secrets that meshi
// keeps for itself and for accounts: a person cannot know what belongs
// together in them.
func secretSet(ctx context.Context, e *Env, c Call, a *Answer) error {
	name, key := c.Args[0], c.Args[1]
	value := bytes.TrimSuffix(bytes.TrimSuffix(c.Input, []byte("\n")), []byte("\r"))
	switch {
	case len(value) == 0:
		return errors.New("the standard input is empty: give the value there, as in: meshi secret set " + name + " " + key + " < file (docker exec needs -i for that)")
	case len(value) > maxInput:
		return fmt.Errorf("the value has %d bytes, and a Secret holds %d at most", len(value), maxInput)
	}
	for attempt := 1; ; attempt++ {
		err := setValue(ctx, e, c, a, name, key, value)
		// Somebody wrote the Secret meanwhile, or made it.
		if (!apierrors.IsConflict(err) && !apierrors.IsAlreadyExists(err)) || attempt == maxAttempts {
			return err
		}
	}
}

// maxAttempts bounds a change of an object that somebody else changes at
// the same time.
const maxAttempts = 5

func setValue(ctx context.Context, e *Env, c Call, a *Answer, name, key string, value []byte) error {
	var s corev1.Secret
	err := e.Reader.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: name}, &s)
	isNew := apierrors.IsNotFound(err)
	if err != nil && !isNew {
		return fmt.Errorf("reading the Secret %s/%s: %w", e.Namespace, name, err)
	}
	for _, label := range []string{v1alpha1.LabelManagedBy, v1alpha1.LabelAccount, secrets.LabelSystemSecret} {
		if _, ok := s.Labels[label]; ok {
			return fmt.Errorf("the Secret %s/%s belongs to an account or to meshi itself: take another name for yours", e.Namespace, name)
		}
	}
	old, had := s.Data[key]
	if had && bytes.Equal(old, value) {
		a.line("The key %s of the Secret %s/%s has this value already: nothing has changed.", key, e.Namespace, name)
		return nil
	}
	if had && !c.Yes {
		return ask("the value that the key %s of the Secret %s/%s has now is lost", key, e.Namespace, name)
	}
	ctx = context.WithoutCancel(ctx)
	owner := client.FieldOwner(controllers.FieldManager)
	what := "made a new Secret"
	if isNew {
		s = corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: e.Namespace, Name: name}, Type: corev1.SecretTypeOpaque, Data: map[string][]byte{key: value}}
		err = e.Client.Create(ctx, &s, owner)
	} else {
		what = "added a key"
		if had {
			what = "replaced a value"
		}
		if s.Data == nil {
			s.Data = map[string][]byte{}
		}
		s.Data[key] = value
		err = e.Client.Update(ctx, &s, owner)
	}
	if err != nil {
		if apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err) {
			return err
		}
		return fmt.Errorf("writing the Secret %s/%s: %w", e.Namespace, name, err)
	}
	e.Audit.Record(ctx, audit.Event{
		Event: audit.SecretSet, Outcome: audit.Success, Actor: c.actor(), Reason: c.reason(),
		Target: &audit.Target{Kind: "Secret", Namespace: e.Namespace, Name: name}, Details: map[string]string{"key": key, "change": what},
	})
	a.line("Wrote the key %s of the Secret %s/%s (%s).", key, e.Namespace, name, what)
	a.line("In auth.yaml: clientSecretRef: {name: %s, key: %s}. meshi uses a new value within 5 minutes.", name, key)
	return nil
}
