// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/controllers"
	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/auth/local/recovery"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/secrets"
)

// PolicyError is the answer to a new password that breaks the password
// policy: 422 password_policy, with the rules it breaks. errors.As finds
// the *authz.AuthError in it too.
type PolicyError struct {
	authz.AuthError
	// Violations are the rules broken, never with the password in them.
	Violations []password.Violation
}

func newPolicyError(v []password.Violation) *PolicyError {
	msgs := make([]string, 0, len(v))
	for _, x := range v {
		msgs = append(msgs, x.Message)
	}
	return &PolicyError{
		AuthError: authz.AuthError{
			Status:  http.StatusUnprocessableEntity,
			Code:    authz.CodePasswordPolicy,
			Message: "The new password does not meet the password policy: " + strings.Join(msgs, "; ") + ".",
		},
		Violations: v,
	}
}

func (e *PolicyError) Error() string { return e.AuthError.Error() }

// Unwrap returns the *authz.AuthError.
func (e *PolicyError) Unwrap() error { return &e.AuthError }

// setPassword sets a new password the user chose, on the credentials'
// version c (stale when it moved): the policy, the history (the
// temporary password is not kept in it, and may not be chosen), the hash,
// and the status. The credential generation goes up, so that every
// session of the user ends. A temporary password's reset secret, and the
// bootstrap secret of a user meshi made, go.
func (s *Service) setPassword(ctx context.Context, set Settings, u *authv1alpha1.MeshiUser, c *credentials, newPassword string, actor audit.Actor, origin token.Origin, stale error) (*authv1alpha1.MeshiUser, *credentials, error) {
	h := s.Hasher()
	wasTemporary := temporary(u)
	current, history := c.password(), c.history()
	kept := current
	if wasTemporary {
		kept = ""
	}
	who := password.User{Username: u.Name, DisplayName: u.Spec.DisplayName, Email: u.Spec.Email}
	v, err := set.Policy.Validate(ctx, h, newPassword, who, password.Recent(kept, history, set.Policy.History))
	if err != nil {
		return nil, nil, hashError(err)
	}
	if len(v) == 0 && wasTemporary && current != "" {
		same, _, err := h.Verify(ctx, current, newPassword)
		if err != nil && !errors.Is(err, password.ErrMalformed) {
			return nil, nil, hashError(err)
		}
		if same {
			v = []password.Violation{{Rule: password.RuleReused, Message: "the temporary password"}}
		}
	}
	if len(v) > 0 {
		return nil, nil, newPolicyError(v)
	}
	hash, err := h.Hash(ctx, newPassword)
	if err != nil {
		return nil, nil, hashError(err)
	}
	data := maps.Clone(c.data)
	data[password.Key] = []byte(hash)
	setHistory(data, password.NextHistory(kept, history, set.Policy.History))
	meta, err := s.store.Update(ctx, s.credentialsRef(u.UID), data, s.ownerOf(u), c.meta.Version)
	switch {
	case errors.Is(err, secrets.ErrConflict), errors.Is(err, secrets.ErrNotFound):
		return nil, nil, stale
	case err != nil:
		return nil, nil, s.storeError(ctx, err, u, origin)
	}
	now := s.now()
	changed := metav1.NewTime(now)
	var expires *metav1.Time
	if set.MaxAge > 0 {
		e := metav1.NewTime(now.Add(set.MaxAge))
		expires = &e
	}
	done, err := s.writeStatus(ctx, u, func(n *authv1alpha1.MeshiUser) error {
		if n.Status.CredentialGeneration != u.Status.CredentialGeneration {
			// A reset came after the new password's write: it holds.
			return errUserChanged
		}
		n.Status.CredentialGeneration++
		n.Status.Password = &authv1alpha1.PasswordStatus{ChangedAt: &changed, ExpiresAt: expires}
		return nil
	})
	if errors.Is(err, errUserChanged) {
		return nil, nil, stale
	}
	if err != nil {
		s.log.Error(err, "the new password of a local user is set, but not its status; its sessions go on until the next change", "user", u.Name)
		return nil, nil, errWriteFailed
	}
	if wasTemporary {
		s.dropResetSecret(ctx, done)
		if madeByMeshi(done) {
			s.consumeBootstrap(ctx, done)
		}
	}
	s.record(ctx, audit.Event{
		Event: audit.PasswordChanged, Outcome: audit.Success, Actor: actor,
		Source: origin.Source(), RequestID: origin.RequestID, Target: s.userTarget(done.Name),
	})
	return done, &credentials{meta: meta, data: data}, nil
}

// setHistory writes the history key, or removes it when empty.
func setHistory(data map[string][]byte, history []string) {
	if h := password.FormatHistory(history); h != nil {
		data[password.HistoryKey] = h
		return
	}
	delete(data, password.HistoryKey)
}

// OwnPasswordInput is a signed-in local user's password change:
// POST /api/v1/session/password.
type OwnPasswordInput struct {
	Principal   *authz.Principal
	Current     string
	NewPassword string
	// Code is a TOTP code or a recovery code; required when the user has
	// TOTP.
	Code   string
	Origin token.Origin
}

// ChangeOwnPassword sets a signed-in local user's new password, after
// the current password and, when the user has TOTP, a code. Wrong ones
// count as failed sign-ins. The credential generation goes up: every
// session of the user ends, the caller's too, and the caller makes a new
// session for the person from the returned user.
func (s *Service) ChangeOwnPassword(ctx context.Context, in OwnPasswordInput) (*authv1alpha1.MeshiUser, error) {
	set := s.Settings()
	if !set.Enabled {
		return nil, errLocalOff
	}
	if err := s.checkThrottle(ctx, in.Origin); err != nil {
		return nil, err
	}
	u, err := s.ownUser(ctx, in.Principal)
	if err != nil {
		return nil, err
	}
	u, c, err := s.checkOwnFactors(ctx, set, u, in.Current, in.Code, in.Origin)
	if err != nil {
		return nil, err
	}
	done, _, err := s.setPassword(ctx, set, u, c, in.NewPassword, userActor(u.Name), in.Origin, errChanged)
	return done, err
}

// TemporaryPassword is a temporary password made for a user: shown once
// to the user-admin, never stored in clear.
type TemporaryPassword struct {
	Password  string
	ExpiresAt time.Time
	// User is the user as written.
	User *authv1alpha1.MeshiUser
	// Reactivated says that the user was inactive, and is no more.
	Reactivated bool
}

// temporaryCredentials sets a new temporary password in u's credentials,
// and with mfa removes the TOTP seed and the recovery codes. The password
// it replaces goes into the history, unless it was temporary too.
func (s *Service) temporaryCredentials(ctx context.Context, set Settings, u *authv1alpha1.MeshiUser, mfa bool) (string, error) {
	temp := password.Generate(password.TemporaryLength)
	hash, err := s.Hasher().Hash(ctx, temp)
	if err != nil {
		return "", hashError(err)
	}
	wasTemporary := temporary(u)
	_, err = s.changeCredentials(ctx, u, func(data map[string][]byte) {
		if old := string(data[password.Key]); old != "" && !wasTemporary {
			setHistory(data, password.Recent(old, password.ParseHistory(data[password.HistoryKey]), set.Policy.History))
		}
		data[password.Key] = []byte(hash)
		if mfa {
			delete(data, totp.Key)
			delete(data, recovery.Key)
		}
	})
	if err != nil {
		return "", err
	}
	return temp, nil
}

// temporaryStatus is the status after a temporary password: valid for
// lifetime (none when not positive), to change at the next sign-in, a
// new credential generation, no lockout; with mfa no TOTP.
func temporaryStatus(n *authv1alpha1.MeshiUser, now time.Time, lifetime time.Duration, mfa bool) {
	changed := metav1.NewTime(now)
	p := &authv1alpha1.PasswordStatus{ChangedAt: &changed, MustChange: true}
	if lifetime > 0 {
		e := metav1.NewTime(now.Add(lifetime))
		p.ExpiresAt = &e
	}
	n.Status.Password = p
	n.Status.CredentialGeneration++
	n.Status.FailedAttempts = 0
	n.Status.LockedUntil = nil
	if mfa {
		n.Status.MFA = nil
	}
}

// credentialError is the answer when a user's credentials could not be
// written.
func (s *Service) credentialError(ctx context.Context, err error, u *authv1alpha1.MeshiUser, origin token.Origin) error {
	var ae *authz.AuthError
	switch {
	case errors.As(err, &ae):
		return err
	case errors.Is(err, errUserChanged):
		return errNoUser(u.Name)
	}
	return s.storeError(ctx, err, u, origin)
}

// checkReset applies the rules of a reset of someone else's credentials:
// not of oneself, and only of users whose bindings give nothing the
// caller lacks, nor would give it in the release before.
func (s *Service) checkReset(caller *authz.Principal, u *authv1alpha1.MeshiUser) error {
	if s.bindings == nil {
		return errors.New("local: no role bindings are configured")
	}
	if err := s.bindings.Snapshot().CheckCredentialReset(caller, u, s.now()); err != nil {
		return err
	}
	if !s.isBootstrapUser(u, s.Settings()) {
		return nil
	}
	// v0.1.0-rc.5 gives this user every role of a first administrator for as
	// long as the file names them, also one that was taken away since: as a
	// replica during an update, or after going back. So whoever lacks one of
	// them does not get into the account.
	for _, b := range administratorBindings {
		if err := authz.CheckCovers(caller, authz.FixedGrants(b.role)); err != nil {
			return err
		}
	}
	return nil
}

// ResetInput is a user-admin's reset of someone else's credentials:
// POST /api/v1/users/{name}/password-reset and
// POST /api/v1/users/{name}/mfa-reset.
type ResetInput struct {
	Caller *authz.Principal
	Name   string
	// Reason is required: 3 to 500 characters.
	Reason string
	// ResetMFA removes the TOTP authenticator and the recovery codes with
	// the password.
	ResetMFA bool
	Origin   token.Origin
	// Proof is asked last, before anything is written: its error ends the
	// request. It says whether the caller proved again that they have their
	// second factor. Nil asks nothing.
	Proof func(ctx context.Context) error
}

// prove asks proof, if there is one.
func prove(ctx context.Context, proof func(context.Context) error) error {
	if proof == nil {
		return nil
	}
	return proof(ctx)
}

// ResetPassword gives a local user a temporary password (20 characters,
// valid for local.password.temporaryLifetime) that the next sign-in
// changes. The TOTP authenticator stays unless ResetMFA, so the sign-in
// still asks for a code before the change. The credential generation
// goes up and every session of the user ends; the lockout ends too.
func (s *Service) ResetPassword(ctx context.Context, in ResetInput) (*TemporaryPassword, error) {
	set := s.Settings()
	if !set.Enabled {
		return nil, errLocalOff
	}
	if err := requireManager(in.Caller); err != nil {
		return nil, err
	}
	reason, err := requireReason(in.Reason)
	if err != nil {
		return nil, err
	}
	u, err := s.adminUser(ctx, in.Name, true)
	if err != nil {
		return nil, err
	}
	if err := s.checkReset(in.Caller, u); err != nil {
		return nil, err
	}
	if err := prove(ctx, in.Proof); err != nil {
		return nil, err
	}
	return s.giveTemporary(ctx, set, u, temporaryGrant{mfa: in.ResetMFA, reason: reason, actor: audit.ActorOf(in.Caller), origin: in.Origin})
}

// temporaryGrant is a temporary password to give.
type temporaryGrant struct {
	// mfa takes the TOTP authenticator and the recovery codes away.
	mfa bool
	// wake lets an inactive user sign in again: only for whoever runs
	// meshi. A user-admin reactivates a user on their own.
	wake   bool
	reason string
	// actor is who asked for it, and may.
	actor  audit.Actor
	origin token.Origin
}

// giveTemporary gives u a temporary password.
func (s *Service) giveTemporary(ctx context.Context, set Settings, u *authv1alpha1.MeshiUser, g temporaryGrant) (*TemporaryPassword, error) {
	temp, err := s.temporaryCredentials(ctx, set, u, g.mfa)
	if err != nil {
		return nil, s.credentialError(ctx, err, u, g.origin)
	}
	now := s.now()
	woke := false
	done, err := s.writeStatus(ctx, u, func(n *authv1alpha1.MeshiUser) error {
		woke = g.wake && s.wakeForReset(ctx, n, now)
		temporaryStatus(n, now, set.TemporaryLifetime, g.mfa)
		return nil
	})
	switch {
	case errors.Is(err, errUserChanged):
		return nil, errNoUser(u.Name)
	case err != nil:
		s.log.Error(err, "the temporary password of a local user is set, but not its status; reset it again", "user", u.Name)
		return nil, errWriteFailed
	}
	s.dropResetSecret(ctx, done)
	s.recordReset(ctx, done, g, woke, nil)
	tp := &TemporaryPassword{Password: temp, User: done, Reactivated: woke}
	if p := done.Status.Password; p != nil && p.ExpiresAt != nil {
		tp.ExpiresAt = p.ExpiresAt.Time
	}
	return tp, nil
}

// wakeForReset is wake for a reset, whose password is written already:
// what cannot be told now does not stop it.
func (s *Service) wakeForReset(ctx context.Context, n *authv1alpha1.MeshiUser, now time.Time) bool {
	was, err := s.wake(ctx, n, now)
	if err != nil {
		s.log.Error(err, "meshi cannot tell now whether a user is inactive", "user", n.Name)
	}
	return was
}

// recordReset records what a reset of u did: the password, the second
// factor, and the end of the inactivity.
func (s *Service) recordReset(ctx context.Context, u *authv1alpha1.MeshiUser, g temporaryGrant, woke bool, details map[string]string) {
	event := func(name string, more map[string]string) {
		d := maps.Clone(details)
		for k, v := range more {
			if d == nil {
				d = map[string]string{}
			}
			d[k] = v
		}
		s.record(ctx, audit.Event{
			Event: name, Outcome: audit.Success, Actor: g.actor,
			Source: g.origin.Source(), RequestID: g.origin.RequestID, Target: s.userTarget(u.Name),
			Reason: g.reason, Details: d,
		})
	}
	event(audit.PasswordReset, map[string]string{"mfa": strconv.FormatBool(g.mfa)})
	if g.mfa {
		event(audit.MFAReset, nil)
	}
	if woke {
		event(audit.UserReactivated, nil)
	}
}

// ResetMFA removes a local user's TOTP authenticator and recovery codes, and
// gives a temporary password with it: whoever knows the password the user
// had could else sign in with it alone and set up an app of their own. The
// credential generation goes up and every session of the user ends.
func (s *Service) ResetMFA(ctx context.Context, in ResetInput) (*TemporaryPassword, error) {
	in.ResetMFA = true
	return s.ResetPassword(ctx, in)
}

// NewUserInput is a user-admin's new local user: POST /api/v1/users.
type NewUserInput struct {
	Caller      *authz.Principal
	Name        string
	DisplayName string
	Email       string
	Origin      token.Origin
	// Proof is as that of ResetInput.
	Proof func(ctx context.Context) error
}

// CreateUser makes a local user with a temporary password, which the
// first sign-in changes (and enrols TOTP when MFA is required). It
// refuses a name that bindings already give permissions the caller
// lacks (403 escalation), and a name in use (409).
func (s *Service) CreateUser(ctx context.Context, in NewUserInput) (*TemporaryPassword, error) {
	set := s.Settings()
	if !set.Enabled {
		return nil, errLocalOff
	}
	if err := requireManager(in.Caller); err != nil {
		return nil, err
	}
	if !validName(in.Name) {
		return nil, errInvalidRequest("a user name is a DNS-1123 label: at most 63 lower-case letters, digits and '-', starting and ending with a letter or digit")
	}
	if s.bindings == nil {
		return nil, errors.New("local: no role bindings are configured")
	}
	if err := s.bindings.Snapshot().CheckUserCreation(in.Caller, in.Name, s.now()); err != nil {
		return nil, err
	}
	if err := prove(ctx, in.Proof); err != nil {
		return nil, err
	}
	u := &authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{Namespace: s.ns, Name: in.Name, Finalizers: []string{authv1alpha1.FinalizerCredentials}},
		Spec:       authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal, DisplayName: in.DisplayName, Email: in.Email},
	}
	if err := s.client.Create(ctx, u); err != nil {
		switch {
		case apierrors.IsAlreadyExists(err):
			return nil, &authz.AuthError{Status: http.StatusConflict, Code: "conflict", Message: fmt.Sprintf("a user named %s exists", in.Name)}
		case apierrors.IsInvalid(err):
			return nil, errInvalidRequest(err.Error())
		}
		return nil, fmt.Errorf("local: creating user %s: %w", in.Name, err)
	}
	temp, err := s.temporaryCredentials(ctx, set, u, false)
	if err != nil {
		s.abandon(ctx, u, in.Caller.Name)
		return nil, s.credentialError(ctx, err, u, in.Origin)
	}
	now := s.now()
	done, err := s.writeStatus(ctx, u, func(n *authv1alpha1.MeshiUser) error {
		n.Status.CreatedBy = in.Caller.Name
		temporaryStatus(n, now, set.TemporaryLifetime, false)
		return nil
	})
	if err != nil {
		s.log.Error(err, "a new local user could not be written; it is deleted again", "user", u.Name)
		s.abandon(ctx, u, in.Caller.Name)
		return nil, errWriteFailed
	}
	s.record(ctx, audit.Event{
		Event: audit.UserCreated, Outcome: audit.Success, Actor: audit.ActorOf(in.Caller),
		Source: in.Origin.Source(), RequestID: in.Origin.RequestID, Target: s.userTarget(done.Name),
		Details: map[string]string{"type": string(authv1alpha1.UserLocal)},
	})
	tp := &TemporaryPassword{Password: temp, User: done}
	if p := done.Status.Password; p != nil && p.ExpiresAt != nil {
		tp.ExpiresAt = p.ExpiresAt.Time
	}
	return tp, nil
}

// abandon deletes a user whose creation could not be finished; the
// finalizer then destroys what was written of its credentials. It marks
// the user with controllers.AnnotationDeletedBy (by, the principal that
// asked for the user) first, so the deletion is not taken for one made
// with kubectl. It does so also when ctx has ended: that may be why.
func (s *Service) abandon(ctx context.Context, u *authv1alpha1.MeshiUser, by string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bootstrapWriteTime)
	defer cancel()
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{
		"annotations": map[string]string{controllers.AnnotationDeletedBy: audit.Truncate(by, 253)},
	}})
	if err == nil {
		err = s.client.Patch(ctx, u, client.RawPatch(types.MergePatchType, patch), client.FieldOwner(controllers.FieldManager))
	}
	if err != nil && !apierrors.IsNotFound(err) {
		s.log.Error(err, "a user whose creation failed could not be marked as deleted by meshi", "user", u.Name)
	}
	if err := s.client.Delete(ctx, u, client.Preconditions{UID: &u.UID}); err != nil && !apierrors.IsNotFound(err) {
		s.log.Error(err, "a user whose creation failed could not be deleted; delete it", "user", u.Name)
	}
}

// ConditionCredentialReset is the condition of the last credential-reset
// annotation: True once handled, False when it is not valid.
const ConditionCredentialReset = "CredentialReset"

// SetupWithManager adds the leader's controller of MeshiUsers to mgr: it
// keeps the finalizer of local users and destroys their credentials when
// they go, handles the credential-reset annotation, writes the state
// the fields give, and removes the secret of an annotation reset once its
// temporary password expired.
func (s *Service) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("meshiuser-credentials").
		For(&authv1alpha1.MeshiUser{}, builder.WithPredicates(predicate.NewPredicateFuncs(func(o client.Object) bool {
			return o.GetNamespace() == s.ns
		}))).
		Complete(reconcile.Func(s.Reconcile))
}

// Reconcile handles one MeshiUser.
func (s *Service) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var u authv1alpha1.MeshiUser
	if err := s.client.Get(ctx, req.NamespacedName, &u); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !u.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, s.finalize(ctx, &u)
	}
	if u.Spec.Type == authv1alpha1.UserLocal && !controllerutil.ContainsFinalizer(&u, authv1alpha1.FinalizerCredentials) {
		orig := u.DeepCopy()
		controllerutil.AddFinalizer(&u, authv1alpha1.FinalizerCredentials)
		return ctrl.Result{}, s.client.Patch(ctx, &u, client.MergeFromWithOptions(orig, client.MergeFromWithOptimisticLock{}))
	}
	if v, ok := u.Annotations[authv1alpha1.AnnotationCredentialReset]; ok {
		return ctrl.Result{}, s.handleReset(ctx, &u, v)
	}
	done, err := s.syncState(ctx, &u)
	if err != nil {
		return ctrl.Result{}, err
	}
	return s.cleanReset(ctx, done)
}

// finalize destroys a deleted local user's credentials and the secret of
// an annotation reset, deletes the role bindings meshi made for them as the
// first administrator, then removes the finalizer.
func (s *Service) finalize(ctx context.Context, u *authv1alpha1.MeshiUser) error {
	if !controllerutil.ContainsFinalizer(u, authv1alpha1.FinalizerCredentials) {
		return nil
	}
	for _, ref := range []secrets.Ref{s.credentialsRef(u.UID), s.resetRef(u.UID)} {
		err := s.store.Destroy(ctx, ref, s.ownerOf(u))
		switch {
		case err == nil, errors.Is(err, secrets.ErrNotFound):
		case errors.Is(err, secrets.ErrNotManaged):
			s.log.Error(err, "a secret of a deleted user is not meshi's; meshi leaves it", "user", u.Name)
		default:
			return fmt.Errorf("local: destroying the credentials of user %s: %w", u.Name, err)
		}
	}
	if err := s.dropAdministratorBindings(ctx, u); err != nil {
		return err
	}
	s.cleanedMu.Lock()
	delete(s.cleaned, u.UID)
	s.cleanedMu.Unlock()
	orig := u.DeepCopy()
	controllerutil.RemoveFinalizer(u, authv1alpha1.FinalizerCredentials)
	if err := s.client.Patch(ctx, u, client.MergeFromWithOptions(orig, client.MergeFromWithOptimisticLock{})); err != nil {
		return client.IgnoreNotFound(err)
	}
	return nil
}

// handleReset handles the credential-reset annotation with the value
// value: once per ID, a temporary password in the reset secret, then the
// annotation goes.
func (s *Service) handleReset(ctx context.Context, cached *authv1alpha1.MeshiUser, value string) error {
	// The object past the cache: its managedFields name who asked, and the
	// version must be the newest for the writes below.
	u, err := s.liveUser(ctx, cached.Name)
	if err != nil {
		return err
	}
	if u == nil || u.UID != cached.UID || !u.DeletionTimestamp.IsZero() {
		return nil
	}
	if v, ok := u.Annotations[authv1alpha1.AnnotationCredentialReset]; !ok {
		return nil
	} else {
		value = v
	}
	if u.Spec.Type != authv1alpha1.UserLocal {
		return s.setResetCondition(ctx, u, metav1.ConditionFalse, "NotLocal",
			"only local users have credentials meshi resets; remove the annotation")
	}
	r, perr := authv1alpha1.ParseCredentialReset(value)
	if perr != nil {
		s.log.Error(perr, "a credential-reset annotation is not valid; fix it or remove it", "user", u.Name)
		return s.setResetCondition(ctx, u, metav1.ConditionFalse, "Invalid", perr.Error())
	}
	if r.ID == u.Status.ObservedResetID {
		return s.removeResetAnnotation(ctx, u, value)
	}
	set := s.Settings()
	actor := kubernetesActor(u)
	temp, err := s.temporaryCredentials(ctx, set, u, r.MFA)
	switch {
	case errors.Is(err, errUserChanged):
		return nil
	case err != nil:
		return err
	}
	now := s.now()
	var expires time.Time
	if set.TemporaryLifetime > 0 {
		expires = now.Add(set.TemporaryLifetime)
	}
	switch err := s.writeResetSecret(ctx, u, temp, expires); {
	case errors.Is(err, errUserChanged):
		return nil
	case err != nil:
		return err
	}
	where := s.resetLocation(u.UID)
	woke := false
	done, err := s.writeStatus(ctx, u, func(n *authv1alpha1.MeshiUser) error {
		woke = s.wakeForReset(ctx, n, now)
		temporaryStatus(n, now, set.TemporaryLifetime, r.MFA)
		n.Status.ObservedResetID = r.ID
		apimeta.SetStatusCondition(&n.Status.Conditions, metav1.Condition{
			Type:               ConditionCredentialReset,
			Status:             metav1.ConditionTrue,
			Reason:             "Done",
			Message:            fmt.Sprintf("reset %s is done; the temporary password is in %s", r.ID, where),
			ObservedGeneration: n.Generation,
		})
		return nil
	})
	switch {
	case errors.Is(err, errUserChanged):
		return nil
	case err != nil:
		return err
	}
	s.log.Info("a credential reset through the annotation is done", "user", done.Name, "id", r.ID, "mfa", r.MFA,
		"by", actor.Name, "secret", where)
	s.recordReset(ctx, done, temporaryGrant{mfa: r.MFA, reason: r.Reason, actor: actor}, woke, map[string]string{"id": r.ID})
	return s.removeResetAnnotation(ctx, done, value)
}

// resetLocation says where the temporary password of an annotation reset
// is, for people.
func (s *Service) resetLocation(uid types.UID) string {
	if s.backend == secrets.Kubernetes {
		return "Secret " + secrets.KubernetesSecretName(secrets.ResetItem(uid))
	}
	return "item " + secrets.ResetItem(uid)
}

// writeResetSecret writes the temporary password of an annotation reset;
// errUserChanged when the user is gone.
func (s *Service) writeResetSecret(ctx context.Context, u *authv1alpha1.MeshiUser, temp string, expires time.Time) error {
	ref, owner := s.resetRef(u.UID), s.ownerOf(u)
	data := map[string][]byte{
		KeyUsername: []byte(u.Name),
		KeyPassword: []byte(temp),
		KeyUID:      []byte(u.UID),
	}
	if !expires.IsZero() {
		data[KeyExpiresAt] = []byte(expires.UTC().Format(time.RFC3339))
	}
	_, err := s.store.Create(ctx, ref, data, owner)
	if errors.Is(err, secrets.ErrNotFound) {
		return errUserChanged
	}
	if errors.Is(err, secrets.ErrExists) {
		meta, herr := s.store.Head(ctx, ref)
		if herr != nil {
			return herr
		}
		_, err = s.store.Update(ctx, ref, data, owner, meta.Version)
	}
	if err != nil {
		return fmt.Errorf("local: writing the reset secret of user %s: %w", u.Name, err)
	}
	s.cleanedMu.Lock()
	delete(s.cleaned, u.UID)
	s.cleanedMu.Unlock()
	return nil
}

// removeResetAnnotation removes the annotation when it still has value,
// with the object's resourceVersion, so that a newer request stays.
func (s *Service) removeResetAnnotation(ctx context.Context, u *authv1alpha1.MeshiUser, value string) error {
	if u.Annotations[authv1alpha1.AnnotationCredentialReset] != value {
		return nil
	}
	n := u.DeepCopy()
	delete(n.Annotations, authv1alpha1.AnnotationCredentialReset)
	return client.IgnoreNotFound(s.client.Patch(ctx, n, client.MergeFromWithOptions(u, client.MergeFromWithOptimisticLock{})))
}

// setResetCondition writes the condition of the annotation, when it
// changes.
func (s *Service) setResetCondition(ctx context.Context, u *authv1alpha1.MeshiUser, status metav1.ConditionStatus, reason, msg string) error {
	_, err := s.writeStatus(ctx, u, func(n *authv1alpha1.MeshiUser) error {
		if c := apimeta.FindStatusCondition(n.Status.Conditions, ConditionCredentialReset); c != nil &&
			c.Status == status && c.Reason == reason && c.Message == msg {
			return errNoChange
		}
		apimeta.SetStatusCondition(&n.Status.Conditions, metav1.Condition{
			Type: ConditionCredentialReset, Status: status, Reason: reason, Message: msg, ObservedGeneration: n.Generation,
		})
		return nil
	})
	if errors.Is(err, errNoChange) || errors.Is(err, errUserChanged) {
		return nil
	}
	return err
}

// kubernetesActor is who set the credential-reset annotation: the field
// manager that owns it, newest first.
func kubernetesActor(u *authv1alpha1.MeshiUser) audit.Actor {
	manager := ""
	var at time.Time
	for _, mf := range u.ManagedFields {
		if mf.FieldsV1 == nil || !ownsAnnotation(mf.FieldsV1.Raw, authv1alpha1.AnnotationCredentialReset) {
			continue
		}
		var t time.Time
		if mf.Time != nil {
			t = mf.Time.Time
		}
		if manager == "" || t.After(at) {
			manager, at = mf.Manager, t
		}
	}
	if manager == "" {
		manager = "unknown"
	}
	return audit.Actor{Name: "kubernetes:" + audit.Truncate(manager, 128), Kind: audit.KindKubernetes}
}

// ownsAnnotation says whether a managedFields entry's fieldsV1 holds the
// annotation key.
func ownsAnnotation(raw []byte, key string) bool {
	var root, md, ann map[string]json.RawMessage
	if json.Unmarshal(raw, &root) != nil || json.Unmarshal(root["f:metadata"], &md) != nil ||
		json.Unmarshal(md["f:annotations"], &ann) != nil {
		return false
	}
	_, ok := ann["f:"+key]
	return ok
}

// cleanReset removes the secret of an annotation reset once its
// temporary password no longer works (expired, or changed), and says
// when to look again: at the end of the lockout or of the temporary
// password.
func (s *Service) cleanReset(ctx context.Context, u *authv1alpha1.MeshiUser) (ctrl.Result, error) {
	now := s.now()
	var next time.Duration
	later := func(t time.Time) {
		if d := t.Sub(now); d > 0 && (next == 0 || d < next) {
			next = d
		}
	}
	if locked(u, now) {
		later(u.Status.LockedUntil.Time)
	}
	if id := u.Status.ObservedResetID; id != "" && u.Spec.Type == authv1alpha1.UserLocal {
		if temporary(u) && !temporaryExpired(u, now) {
			if e := u.Status.Password.ExpiresAt; e != nil {
				later(e.Time)
			}
		} else if s.cleanedID(u.UID) != id {
			err := s.store.Destroy(ctx, s.resetRef(u.UID), s.ownerOf(u))
			if err != nil && !errors.Is(err, secrets.ErrNotFound) {
				return ctrl.Result{}, fmt.Errorf("local: removing the reset secret of user %s: %w", u.Name, err)
			}
			s.cleanedMu.Lock()
			s.cleaned[u.UID] = id
			s.cleanedMu.Unlock()
		}
	}
	if next > 0 {
		return ctrl.Result{RequeueAfter: next + time.Second}, nil
	}
	return ctrl.Result{}, nil
}

func (s *Service) cleanedID(uid types.UID) string {
	s.cleanedMu.Lock()
	defer s.cleanedMu.Unlock()
	return s.cleaned[uid]
}

// cleanedResets is the reset IDs whose secret this replica removed, so
// that it removes each once.
type cleanedResets struct {
	cleanedMu sync.Mutex
	cleaned   map[types.UID]string
}
