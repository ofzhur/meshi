// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/ump/pkg/provider"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// The sync worker keeps the public half of an account's key at the ISP, so
// that a person can choose it for the next server (docs/accounts.md, "The
// key at the ISP"). It looks in every sync that goes through: one request
// more, and a failed try, a new token, a key somebody removed there and a
// restart of meshi all heal the same way.

const (
	// accountAuditActor is the sync worker's name in the audit log
	// (meshi:account-controller).
	accountAuditActor = "account-controller"
	// maxKeyName is how many characters of a key's name at the ISP an
	// account's status keeps, as its CRD has it: a person may have named it.
	maxKeyName = 512
	// maxKeyError is how much of the ISP's error, in bytes, the message about
	// the key keeps, so that the whole fits in what the CRD takes.
	maxKeyError = 768
)

// Reasons of the events about an account's key at the ISP.
const (
	ReasonKeyRegistered    = "KeyRegistered"
	ReasonKeyNotRegistered = "KeyNotRegistered"
)

// errNoKeyRegistrar: the provider keeps no keys.
var errNoKeyRegistrar = errors.New("the provider keeps no SSH keys")

// keyName is the name meshi gives an account's key at the ISP: the account,
// and the first 8 hex digits of the key's MD5 fingerprint. By the digits, two
// keys of one account have two names, and a person sees which one it is.
func keyName(acct *v1alpha1.MeshiAccount, md5 string) string {
	digits := strings.ReplaceAll(md5, ":", "")
	return "meshi-" + acct.Namespace + "-" + acct.Name + "-" + digits[:min(8, len(digits))]
}

// addKeyAtISP is keys with a key that meshi registered, unless it is there
// already; the oldest go beyond v1alpha1.MaxKeysAtISP. keys itself stays as
// it is.
func addKeyAtISP(keys []v1alpha1.KeyAtISP, key v1alpha1.KeyAtISP) []v1alpha1.KeyAtISP {
	if keyAtISP(keys, key.FingerprintMD5) >= 0 {
		return keys
	}
	keys = append(slices.Clone(keys), key)
	return keys[max(0, len(keys)-v1alpha1.MaxKeysAtISP):]
}

// keyAtISP is where in keys the one with an MD5 fingerprint is; -1 for none.
func keyAtISP(keys []v1alpha1.KeyAtISP, md5 string) int {
	return slices.IndexFunc(keys, func(k v1alpha1.KeyAtISP) bool { return k.FingerprintMD5 == md5 })
}

// registersKey says whether the account has its syncs keep its key at the
// ISP.
func registersKey(acct *v1alpha1.MeshiAccount) bool {
	in := acct.Spec.Inspection
	return in != nil && in.RegisterKey && in.SSHKeyRef != nil
}

// keyNotLookedFor says whether the account's syncs keep its key at the ISP
// and none has looked for the present one yet.
func keyNotLookedFor(acct *v1alpha1.MeshiAccount) bool {
	st := acct.Status.SSH
	return registersKey(acct) && st != nil && st.PublicKey != "" && st.AtISP == nil
}

// syncKey sees to it that the ISP has the account's key, where the account
// says so, and writes down what it found. Nothing of it ends the sync or
// changes when the next one is, and no failure is a condition of the
// account: that would make the account look broken.
func (r *AccountReconciler) syncKey(ctx context.Context, acct *v1alpha1.MeshiAccount, a *ispclient.Account) {
	if st := acct.Status.SSH; !registersKey(acct) || st == nil || st.PublicKey == "" {
		return
	}
	var (
		cur  *v1alpha1.MeshiAccount
		pub  sshkey.Public
		have provider.RegisteredKey
	)
	// Change, as a rescue boot arms with it: two of one account at once
	// would both find the key missing.
	err := a.Change(ctx, func(ctx context.Context) error {
		if cur, pub = r.keyToRegister(ctx, acct); cur == nil {
			return nil
		}
		reg, ok := a.Provider.(provider.KeyRegistrar)
		if !ok {
			return errNoKeyRegistrar
		}
		key := provider.PublicKey{Name: keyName(cur, pub.MD5), Data: pub.Line}
		var err error
		have, err = reg.RegisterKey(ctx, key)
		if isKeyThere(err) {
			// Somebody registered the same key after ump had looked for it:
			// ump finds it now.
			have, err = reg.RegisterKey(ctx, key)
		}
		return err
	})
	if cur == nil || ctx.Err() != nil && !have.Created {
		// nothing to register, or meshi stops: that says nothing about the ISP
		return
	}
	r.recordKey(ctx, cur, pub, have, err)
}

// keyToRegister reads the account and its key anew, right before the key
// goes to the ISP: the listing before it and the wait for another change of
// the account may have taken minutes, and somebody who turned the setting
// off meanwhile, or deleted the account, wants no key there. No account:
// there is nothing to register.
func (r *AccountReconciler) keyToRegister(ctx context.Context, acct *v1alpha1.MeshiAccount) (*v1alpha1.MeshiAccount, sshkey.Public) {
	log := logf.FromContext(ctx)
	cur := &v1alpha1.MeshiAccount{}
	if err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(acct), cur); err != nil {
		if !apierrors.IsNotFound(err) {
			log.Error(err, "reading the account before its SSH key is registered at the ISP")
		}
		return nil, sshkey.Public{}
	}
	if cur.UID != acct.UID || !cur.DeletionTimestamp.IsZero() || cur.Spec.Paused || !registersKey(cur) {
		return nil, sshkey.Public{}
	}
	_, info, err := sshkey.Load(ctx, r.APIReader, cur)
	if err != nil {
		// the next reconcile's status.ssh says why
		log.Error(err, "reading the account's SSH key to register it at the ISP")
		return nil, sshkey.Public{}
	}
	return cur, info.Public
}

// isKeyThere says whether the ISP refused a key because it has it, or its
// name, already (ump, docs/library.md, "Keys at the provider").
func isKeyThere(err error) bool {
	var apiErr *provider.APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict
}

// recordKey writes what became of the account's key at the ISP to the
// account's status, and says it in an event, in the log and, when the key
// was registered, in the audit log. It writes also when the sync's context
// has ended: the key is registered then, and nothing else says by whom.
func (r *AccountReconciler) recordKey(ctx context.Context, acct *v1alpha1.MeshiAccount, pub sshkey.Public, have provider.RegisteredKey, failure error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keysTimeout)
	defer cancel()
	given := keyName(acct, pub.MD5)
	log := logf.FromContext(ctx).WithValues("fingerprint", pub.SHA256)
	// a key without a name is found at the ISP by its fingerprint
	name := cmp.Or(cutRunes(oneLine(have.Name), maxKeyName), pub.MD5)
	message, keepName := "", false
	if failure != nil {
		message, keepName = keyFailure(acct.Spec.Type, failure)
	}
	if have.Created {
		log.Info("the account's SSH key was registered at the ISP", "keyName", name)
		recordEvent(r.Recorder, acct, nil, corev1.EventTypeNormal, ReasonKeyRegistered, "Sync",
			"registered the account's SSH key at the ISP as %s (%s)", name, pub.SHA256)
		r.Options.Audit.Record(ctx, audit.Event{
			Event:   audit.AccountKeyRegistered,
			Outcome: audit.Success,
			Actor:   audit.SystemActor(accountAuditActor),
			Target:  &audit.Target{Kind: "MeshiAccount", Namespace: acct.Namespace, Name: acct.Name},
			Details: map[string]string{"type": string(acct.Spec.Type), "name": name, "fingerprintSHA256": pub.SHA256},
		})
	}

	uid, now := acct.UID, r.now()
	news := false
	err := patchStatus(ctx, r.patcher(), acct, func(a *v1alpha1.MeshiAccount) {
		news = false
		if a.UID != uid {
			return // deleted, and added again under its name
		}
		if failure == nil {
			// The list is of the keys that meshi registered. One under exactly
			// the name meshi gives it is, too: meshi stopped between the ISP's
			// answer and this write.
			keys := a.Status.KeysAtISP
			switch i := keyAtISP(keys, pub.MD5); {
			case i < 0 && (have.Created || name == given):
				a.Status.KeysAtISP = addKeyAtISP(keys, v1alpha1.KeyAtISP{
					FingerprintMD5: pub.MD5, FingerprintSHA256: pub.SHA256, Name: name, RegisteredAt: ptrTime(now),
				})
			case i >= 0 && keys[i].Name != name:
				a.Status.KeysAtISP = slices.Clone(keys)
				a.Status.KeysAtISP[i].Name = name
			}
		}
		// The account may have another key by now, or the setting be off.
		st := a.Status.SSH
		if st == nil || st.FingerprintSHA256 != pub.SHA256 || !registersKey(a) {
			return
		}
		at := &v1alpha1.SSHKeyAtISP{Message: message}
		switch {
		case failure == nil:
			at.Name = name
		case keepName && st.AtISP != nil:
			at.Name = st.AtISP.Name
		case keepName:
			// The first look since the setting was turned on: what meshi
			// registered before is the last that is known.
			if i := keyAtISP(a.Status.KeysAtISP, pub.MD5); i >= 0 {
				at.Name = a.Status.KeysAtISP[i].Name
			}
		}
		news = message != "" && (st.AtISP == nil || st.AtISP.Message != message)
		st.AtISP = at
	})
	switch {
	case apierrors.IsNotFound(err):
		// deleted meanwhile; a key that was registered stays at the ISP
	case err != nil:
		log.Error(err, "recording what became of the account's SSH key at the ISP failed", "keyName", given)
	case news:
		log.Error(failure, "the account's SSH key could not be registered at the ISP", "keyName", given)
		recordEvent(r.Recorder, acct, nil, corev1.EventTypeWarning, ReasonKeyNotRegistered, "Sync",
			"the account's SSH key %s (%s): %s", given, pub.SHA256, message)
	}
}

// keyFailure is what the account's status says of a look for its key, or a
// registration, that failed, and whether the name that is known still
// stands: it does where the ISP did not say anything about the key.
func keyFailure(typ v1alpha1.ProviderType, err error) (message string, keepName bool) {
	var apiErr *provider.APIError
	switch cut := truncate(oneLine(err.Error()), maxKeyError); {
	case errors.Is(err, errNoKeyRegistrar):
		return "meshi cannot register keys at this ISP", false
	case isRateLimited(err):
		return "the ISP's request limit is reached; meshi looks for the key again at the next sync", true
	case typ == v1alpha1.ProviderHetznerCloud && isForbidden(err):
		return "the account's Hetzner Cloud token has Read permission only, so meshi cannot add the key: add the public key in the project " +
			"under Security → SSH keys, or give the account a Read & Write token; meshi looks again at the next sync", false
	case errors.As(err, &apiErr) && apiErr.Status >= http.StatusBadRequest && apiErr.Status < http.StatusInternalServerError:
		return "the ISP did not take the key: " + cut, false
	default:
		return "meshi could not ask the ISP for the key: " + cut + "; it tries again at the next sync", true
	}
}
