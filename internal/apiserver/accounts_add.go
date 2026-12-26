// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inprocess"
)

// Adding an account writes its Secrets first and the account after them, so
// that no account is there without its credentials. When the account is not
// made, its Secrets go again, as nobody would know of them. But a store can
// fail in the middle of a write, and then an error does not say whether the
// account is there. Its credentials, and a key that meshi generated, are
// nowhere else than in these Secrets. So the store is asked first, and the
// Secrets go only when the account is not there. When the store does not
// answer that either, all of it stays, and the answer names it.

const (
	// undoTime bounds what a request does after a write that failed. It is
	// time of its own: a store that does not answer takes all of writeTimeout.
	undoTime = 20 * time.Second
	// lookTime is how long a store that fails is asked whether something is
	// there, every lookPause.
	lookTime  = 10 * time.Second
	lookPause = time.Second
)

// undoContext is the context of what a request does after a write that failed,
// or whose end had to be looked up.
func undoContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), undoTime)
}

// newAccount is what a request that adds an account has written.
type newAccount struct {
	s   *Server
	key types.NamespacedName
	// secrets are those that the request made, as the store has them.
	secrets []*corev1.Secret
	// found says that the store did not say that it made the account, which was
	// there as sent when the request looked. Nobody can tell then who made it.
	found bool
}

// ref names the account in messages.
func (n *newAccount) ref() string { return accountRef(n.key.Namespace, n.key.Name) }

// addSecret makes a Secret of the account. After an error nothing of the
// request is left but what the error names.
func (n *newAccount) addSecret(ctx context.Context, sec *corev1.Secret) error {
	err := n.s.opts.Client.Create(ctx, sec)
	ref := secretRef(sec.Namespace, sec.Name)
	switch {
	case err == nil:
		n.secrets = append(n.secrets, sec)
		return nil
	case apierrors.IsAlreadyExists(err) && sec.Name == sshPasswordSecretName(n.key.Name):
		err = errConflict("%s already exists; delete it, or name it in the account's spec.inspection.passwordRef with kubectl", ref)
	case apierrors.IsAlreadyExists(err):
		err = errConflict("%s already exists; delete it, or name it as the existing Secret", ref)
	case inprocess.MayBeStored(err) && !n.secretMissing(ctx, sec):
		// Not deleted: a Secret of that name may have been there before, and
		// another account may use it.
		n.s.opts.Log.Error(err, "an account was not created, and one of its Secrets may be left", "account", n.key.String(), "secret", sec.Namespace+"/"+sec.Name)
		err = newError(http.StatusServiceUnavailable, CodeUnavailable,
			"%s was not created: there was no answer to the write of %s. That Secret may be there now: delete it before you try again, or give the account another name", n.ref(), ref)
	default:
		err = n.notCreated(fmt.Errorf("creating %s: %w", ref, err))
	}
	return n.undo(ctx, err)
}

// secretMissing says whether a Secret, whose write had no answer, is not there
// for certain.
func (n *newAccount) secretMissing(ctx context.Context, sec *corev1.Secret) bool {
	return apierrors.IsNotFound(n.find(ctx, sec, &corev1.Secret{}))
}

// create makes the account, whose Secrets are there. When the store does not
// say whether it did, create looks: acct is then the account as it is there.
// After an error nothing of the request is left but what the error names.
func (n *newAccount) create(ctx context.Context, acct *v1alpha1.MeshiAccount, opts ...client.CreateOption) error {
	err := n.s.opts.Client.Create(ctx, acct, opts...)
	if err == nil {
		return nil
	}
	taken := apierrors.IsAlreadyExists(err)
	switch {
	case taken && len(n.secrets) == 0:
		return errConflict("%s already exists", n.ref())
	case !taken && !inprocess.MayBeStored(err):
		return n.undo(ctx, refusedAccount(acct, err))
	}

	// An account that is there already may be this one all the same: a client
	// of a cluster repeats some writes by itself, and then finds its own.
	log := n.s.opts.Log.WithValues("account", n.key.String(), "secrets", secretNames(n.secrets))
	there, lookErr := n.look(ctx, acct)
	switch {
	case lookErr != nil && taken:
		log.Error(lookErr, "an account of the name of a new one is there, and cannot be read: the Secrets of the new one stay")
		return errConflict("%s already exists, and cannot be read now. %s of this request may be left: delete what that account does not name", n.ref(), secretRefs(n.secrets))
	case lookErr != nil:
		log.Error(errors.Join(err, lookErr), "nobody knows whether an account was created: nothing of it is deleted")
		return n.unknown()
	case there == nil && taken:
		return n.undo(ctx, errConflict("%s already exists", n.ref()))
	case there == nil:
		log.Error(err, "an account was not created: there was no answer to its write, and it is not there")
		return n.undo(ctx, n.notCreated(fmt.Errorf("creating %s: %w", n.ref(), err)))
	case !sameAccount(there, acct):
		return n.leaveTo(ctx, there)
	}
	log.Info("an account is there as it was sent, though its write ended with an error", "error", err.Error())
	n.found = true
	there.DeepCopyInto(acct)
	return nil
}

// refusedAccount is the answer to a request whose account the store refused.
func refusedAccount(acct *v1alpha1.MeshiAccount, err error) error {
	switch {
	case unknownRescueSetting(err):
		return errNoRescueSetting(err)
	case registersKey(acct.Spec.Inspection) && unknownFields(err):
		return errNoRegisterKey()
	}
	return fmt.Errorf("creating %s: %w", accountRef(acct.Namespace, acct.Name), err)
}

// notCreated is the answer to a request after a write without an answer of
// which nothing is there. What meshi's database says of such a write, that
// nobody knows, is not true any more.
func (n *newAccount) notCreated(err error) error {
	if !inprocess.IsUnknown(err) {
		return err
	}
	return newError(http.StatusServiceUnavailable, CodeUnavailable,
		"%s was not created: meshi's database did not answer the write, and has nothing of it; meshi's log says why. Try again later", n.ref())
}

// unknown is the answer to a request of whose account nobody knows whether
// it is there.
func (n *newAccount) unknown() error {
	msg := fmt.Sprintf("nobody knows whether %s was created: there was no answer to the write, and none to the question whether the account is there; meshi's log says why. Look before you try again", n.ref())
	if len(n.secrets) > 0 {
		msg += fmt.Sprintf(". When the account is not there, delete %s first, or give it another name", secretRefs(n.secrets))
	}
	return newError(http.StatusServiceUnavailable, CodeUnavailable, "%s", msg)
}

// sameAccount says whether there is the account that a request sent. It uses the
// Secrets that the request made. Somebody else may have made it at the same
// time, from a file that names these Secrets: for whoever sent the request that
// is as good.
func sameAccount(there, sent *v1alpha1.MeshiAccount) bool {
	return apiequality.Semantic.DeepEqual(there.Spec, sent.Spec) &&
		there.Annotations[v1alpha1.AnnotationSSHKey] == sent.Annotations[v1alpha1.AnnotationSSHKey]
}

// leaveTo ends a request whose name another account took at the same time, or
// whose account somebody changed by now. A Secret of the request that the
// account names stays: it may have no other.
func (n *newAccount) leaveTo(ctx context.Context, there *v1alpha1.MeshiAccount) error {
	var used, rest []*corev1.Secret
	for _, sec := range n.secrets {
		if usesSecret(there, sec.Name) {
			used = append(used, sec)
		} else {
			rest = append(rest, sec)
		}
	}
	n.secrets = rest
	if len(used) == 0 {
		return n.undo(ctx, errConflict("%s already exists", n.ref()))
	}
	n.s.opts.Log.Info("WARNING: an account of the name of a new one is there with other settings, and names Secrets that were made for the new one: they stay",
		"account", n.key.String(), "secrets", secretNames(used))
	return n.undo(ctx, errConflict("%s is there with other settings than these, and uses %s of this request: see that its settings and credentials are the right ones", n.ref(), secretRefs(used)))
}

// own makes the account the owner of its Secrets, so that they go with it.
// Where that fails the account goes again, and its Secrets once it is gone; but
// one that may be somebody else's stays, with its Secrets.
func (n *newAccount) own(ctx context.Context, acct *v1alpha1.MeshiAccount) error {
	ctx, cancel := undoContext(ctx)
	defer cancel()
	for _, sec := range n.secrets {
		err := n.s.setOwner(ctx, sec, acct)
		if err == nil {
			continue
		}
		if n.found {
			return n.stays(err)
		}
		err = n.notCreated(fmt.Errorf("making %s the owner of %s: %w", n.ref(), secretRef(sec.Namespace, sec.Name), err))
		derr := n.s.opts.Client.Delete(ctx, acct, client.Preconditions{UID: &acct.UID})
		if derr == nil || apierrors.IsNotFound(derr) {
			return n.undo(ctx, err)
		}
		there, lookErr := n.look(ctx, acct)
		switch {
		case lookErr != nil:
		case there == nil || there.UID == acct.UID && !there.DeletionTimestamp.IsZero():
			return n.undo(ctx, err)
		case there.UID != acct.UID:
			return n.leaveTo(ctx, there) // somebody deleted this one, and added another
		}
		return n.stays(errors.Join(err, derr, lookErr))
	}
	return nil
}

// stays is the answer to a request whose account and Secrets are there, and
// stay, though not all of the Secrets could be given to the account.
func (n *newAccount) stays(err error) error {
	n.s.opts.Log.Error(err, "an account is there, but its Secrets could not be given to it: all of it stays",
		"account", n.key.String(), "secrets", secretNames(n.secrets))
	return newError(http.StatusServiceUnavailable, CodeUnavailable,
		"%s was created with its credentials, but a write after that failed: when you delete the account, look whether %s went with it, and delete what is left", n.ref(), secretRefs(n.secrets))
}

// undo deletes the Secrets that the request made and returns err, with the
// names of those that may be left.
func (n *newAccount) undo(ctx context.Context, err error) error {
	ctx, cancel := undoContext(ctx)
	defer cancel()
	var left []*corev1.Secret
	for _, sec := range n.secrets {
		if derr := n.drop(ctx, sec); derr != nil {
			n.s.opts.Log.Error(derr, "removing the Secret of an account that was not created", "secret", sec.Namespace+"/"+sec.Name)
			left = append(left, sec)
		}
	}
	if len(left) == 0 {
		return err
	}
	out := *asAPIError(err)
	out.Message += fmt.Sprintf(". %s of this request could not be deleted: delete what is left before you try again, or give the account another name", secretRefs(left))
	return &out
}

// dropTries bounds the tries of drop.
const dropTries = 3

// drop deletes a Secret that the request made. One that somebody else wrote
// into since is theirs, and stays.
func (n *newAccount) drop(ctx context.Context, made *corev1.Secret) error {
	sec := made
	for try := 1; ; try++ {
		err := n.s.opts.Client.Delete(ctx, sec, client.Preconditions{UID: &sec.UID, ResourceVersion: &sec.ResourceVersion})
		if err == nil || apierrors.IsNotFound(err) {
			return nil
		}
		now := &corev1.Secret{}
		switch gerr := n.s.reader.Get(ctx, client.ObjectKeyFromObject(made), now); {
		case apierrors.IsNotFound(gerr):
			return nil
		case gerr != nil || try == dropTries:
			return err
		case now.UID != made.UID || !maps.EqualFunc(now.Data, made.Data, bytes.Equal):
			n.s.opts.Log.Info("somebody else wrote into the Secret of an account that was not created: it stays", "secret", made.Namespace+"/"+made.Name)
			return nil
		}
		sec = now
	}
}

// look reads the account past the cache, after a write of it whose end nobody
// knows; nil when there is none.
func (n *newAccount) look(ctx context.Context, sent *v1alpha1.MeshiAccount) (*v1alpha1.MeshiAccount, error) {
	there := &v1alpha1.MeshiAccount{}
	switch err := n.find(ctx, sent, there); {
	case apierrors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return there, nil
}

// find reads the object that a write sent, past the cache, into there. It asks
// until the store says that it is there or that it is not, for lookTime at most.
//
// A database may still have that write in hand, which a read does not show. So
// another write goes before the read, one that waits for the first and changes
// nothing: the same object once more, as a dry run. What an API server says to
// that does not matter, as nothing waits there.
func (n *newAccount) find(ctx context.Context, sent, there client.Object) error {
	ctx, cancel := undoContext(ctx)
	defer cancel()
	var last error
	if err := wait.PollUntilContextTimeout(ctx, lookPause, lookTime, true, func(ctx context.Context) (bool, error) {
		again := sent.DeepCopyObject().(client.Object)
		again.SetResourceVersion("")
		again.SetUID("")
		if last = n.s.opts.Client.Create(ctx, again, client.DryRunAll); inprocess.IsUnknown(last) || inprocess.IsFailure(last) {
			return false, nil
		}
		last = n.s.reader.Get(ctx, client.ObjectKeyFromObject(sent), there)
		return last == nil || apierrors.IsNotFound(last), nil
	}); err != nil {
		return errors.Join(err, last)
	}
	return last
}

// secretNames are the names of Secrets for the log.
func secretNames(secs []*corev1.Secret) string {
	names := make([]string, 0, len(secs))
	for _, sec := range secs {
		names = append(names, sec.Namespace+"/"+sec.Name)
	}
	return strings.Join(names, ", ")
}

// secretRefs names Secrets in messages.
func secretRefs(secs []*corev1.Secret) string {
	refs := make([]string, 0, len(secs))
	for _, sec := range secs {
		refs = append(refs, secretRef(sec.Namespace, sec.Name))
	}
	return strings.Join(refs, " and ")
}
