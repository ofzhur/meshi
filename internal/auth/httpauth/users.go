// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/local"
)

// maxEmail is the most characters of a user's email, as the CRD's (the
// display name's limit, maxDisplayName, is login_provider.go's).
const maxEmail = 254

// User is a MeshiUser as the administration pages show it.
type User struct {
	Name string `json:"name"`
	// Type is Local or External.
	Type        string `json:"type"`
	DisplayName string `json:"displayName"`
	// Email is a local user's contact address, or the email an Email
	// binding pinned for a provider user.
	Email string `json:"email"`
	// State is Active, Locked, Disabled, Inactive, PendingPasswordChange
	// or NoCredentials, as of now.
	State string `json:"state"`
	// Provider is a provider user's identity provider; "" for local users.
	Provider string `json:"provider"`
	// Username is the name the provider sent at the last sign-in.
	Username string `json:"username"`
	// Subject is a provider user's stable subject at the provider.
	Subject  string `json:"subject,omitempty"`
	Disabled bool   `json:"disabled"`
	// MFA says that a local user has a TOTP authenticator.
	MFA               bool       `json:"mfa"`
	RecoveryCodesLeft int        `json:"recoveryCodesLeft"`
	LastSignIn        *time.Time `json:"lastSignIn"`
	// LockedUntil is the end of a lockout that lasts.
	LockedUntil *time.Time `json:"lockedUntil"`
	// PasswordMustChange says that the password is temporary.
	PasswordMustChange bool `json:"passwordMustChange"`
	// Roles are what the bindings that name the user give outside a
	// sign-in (Group bindings count only at a sign-in).
	Roles []authz.RoleGrant `json:"roles"`
	// CreatedBy is the principal that made the user through the API,
	// "meshi" for the bootstrap user; "" for users made at a sign-in or
	// with kubectl.
	CreatedBy       string `json:"createdBy"`
	ResourceVersion string `json:"resourceVersion"`
}

// UserList is the answer of GET /api/v1/users.
type UserList struct {
	Items []User `json:"items"`
	// OnlyManager says that the caller is the one person who can manage
	// access. It is there for them alone.
	OnlyManager bool `json:"onlyManager,omitempty"`
}

// UserCreated is the answer of POST /api/v1/users: the user and its
// temporary password, shown once.
type UserCreated struct {
	User              User      `json:"user"`
	TemporaryPassword string    `json:"temporaryPassword"`
	ExpiresAt         time.Time `json:"expiresAt"`
}

// TemporaryPassword is the answer of a password reset, shown once.
type TemporaryPassword struct {
	TemporaryPassword string    `json:"temporaryPassword"`
	ExpiresAt         time.Time `json:"expiresAt"`
}

// userOf is u as the pages show it now.
func (s *Service) userOf(ctx context.Context, u *authv1alpha1.MeshiUser, snap *authz.Snapshot, now time.Time) User {
	out := User{
		Name:            u.Name,
		Type:            string(u.Spec.Type),
		DisplayName:     u.Spec.DisplayName,
		Email:           u.Spec.Email,
		State:           string(s.stateOf(ctx, u, snap, now)),
		Username:        u.Status.Username,
		Disabled:        u.Spec.Disabled,
		CreatedBy:       u.Status.CreatedBy,
		ResourceVersion: u.ResourceVersion,
		Roles:           []authz.RoleGrant{},
	}
	if ext := u.Spec.External; ext != nil && u.Spec.Type == authv1alpha1.UserExternal {
		out.Provider, out.Subject = ext.Provider, ext.Subject
		if ext.Email != "" {
			out.Email = ext.Email
		}
	}
	if m := u.Status.MFA; m != nil {
		out.MFA = m.TOTP
		out.RecoveryCodesLeft = int(m.RecoveryCodesLeft)
	}
	if l := u.Status.LastSignIn; l != nil && !l.Time.IsZero() {
		t := l.Time.UTC()
		out.LastSignIn = &t
	}
	if local.Locked(u, now) && u.Status.LockedUntil != nil {
		t := u.Status.LockedUntil.UTC()
		out.LockedUntil = &t
	}
	if p := u.Status.Password; p != nil {
		out.PasswordMustChange = p.MustChange
	}
	if snap != nil {
		if g := snap.Grants(authz.PrincipalOfUser(u), now); len(g.Roles) > 0 {
			out.Roles = g.Roles
		}
	}
	return out
}

// stateOf is u's state now, from its fields, as local's controller
// writes it: the status may be a moment behind (a lockout that ended, a
// user who became inactive).
func (s *Service) stateOf(ctx context.Context, u *authv1alpha1.MeshiUser, snap *authz.Snapshot, now time.Time) authv1alpha1.UserState {
	if u.Spec.Disabled {
		return authv1alpha1.UserDisabled
	}
	inactive, err := s.inactive(ctx, u, nil, snap, now, s.listUsers)
	if err != nil {
		s.log.Error(err, "meshi cannot tell now whether a user is inactive", "user", u.Name)
		inactive = u.Status.State == authv1alpha1.UserInactive
	}
	switch {
	case inactive:
		return authv1alpha1.UserInactive
	case u.Spec.Type != authv1alpha1.UserLocal:
		return authv1alpha1.UserActive
	case local.Locked(u, now):
		return authv1alpha1.UserLocked
	case u.Status.Password == nil || u.Status.Password.ChangedAt == nil:
		return authv1alpha1.UserNoCredentials
	case u.Status.Password.MustChange:
		return authv1alpha1.UserPendingPasswordChange
	}
	return authv1alpha1.UserActive
}

// inactive says whether u is refused for a time without a sign-in
// (local.Settings.Inactive): groups are those of the sign-in now, nil for
// those of the last one.
func (s *Service) inactive(ctx context.Context, u *authv1alpha1.MeshiUser, groups []string, snap *authz.Snapshot, now time.Time, users local.Users) (bool, error) {
	return local.SettingsFrom(s.config()).Inactive(ctx, u, groups, snap, users, now)
}

// liveUsers lists every MeshiUser past the cache.
func (s *Service) liveUsers(ctx context.Context) ([]authv1alpha1.MeshiUser, error) {
	var l authv1alpha1.MeshiUserList
	if err := s.reader.List(ctx, &l, client.InNamespace(s.ns)); err != nil {
		return nil, err
	}
	return l.Items, nil
}

// handleListUsers answers GET /api/v1/users: every user, by name, and for the
// one person who can manage access that they are alone with it.
func (s *Service) handleListUsers(w http.ResponseWriter, r *http.Request) error {
	users, err := s.listUsers(r.Context())
	if err != nil {
		return err
	}
	slices.SortFunc(users, func(a, b authv1alpha1.MeshiUser) int { return strings.Compare(a.Name, b.Name) })
	snap, now := s.snapshot(), s.now()
	out := UserList{Items: make([]User, 0, len(users))}
	for i := range users {
		if users[i].DeletionTimestamp == nil {
			out.Items = append(out.Items, s.userOf(r.Context(), &users[i], snap, now))
		}
	}
	out.OnlyManager = s.onlyManager(r, users, snap, now)
	writeJSON(w, http.StatusOK, out)
	return nil
}

// onlyManager says whether whoever sent r is the one of users who can manage
// access (local.Settings.OnlyManager, which is false for who cannot).
func (s *Service) onlyManager(r *http.Request, users []authv1alpha1.MeshiUser, snap *authz.Snapshot, now time.Time) bool {
	p, err := caller(r)
	if err != nil {
		return false
	}
	i := slices.IndexFunc(users, func(u authv1alpha1.MeshiUser) bool { return u.UID == p.UserUID })
	return i >= 0 && local.SettingsFrom(s.config()).OnlyManager(&users[i], p.Groups, snap, users, now)
}

// handleGetUser answers GET /api/v1/users/{name}.
func (s *Service) handleGetUser(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	u, err := s.cachedUser(r.Context(), name)
	if err != nil {
		return err
	}
	if u == nil {
		return errNotFound("no user %s", name)
	}
	writeJSON(w, http.StatusOK, s.userOf(r.Context(), u, s.snapshot(), s.now()))
	return nil
}

// newUserRequest is POST /api/v1/users.
type newUserRequest struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
	Email       string `json:"email,omitempty"`
}

// checkContact checks a display name and an email as the CRD would.
func checkContact(displayName, email *string) error {
	if displayName != nil {
		if n := utf8.RuneCountInString(*displayName); n > maxDisplayName {
			return errInvalid("displayName: %d characters, at most %d", n, maxDisplayName)
		}
	}
	if email != nil && *email != "" {
		e := *email
		at := strings.LastIndex(e, "@")
		if len(e) > maxEmail || at <= 0 || at == len(e)-1 || strings.ContainsAny(e, " \t\r\n") {
			return errInvalid("email: an address of at most %d characters is expected", maxEmail)
		}
	}
	return nil
}

// handleCreateUser answers POST /api/v1/users: a local user with a
// temporary password, shown once (201). local records user.created.
func (s *Service) handleCreateUser(w http.ResponseWriter, r *http.Request) error {
	p, err := caller(r)
	if err != nil {
		return err
	}
	var in newUserRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	in.DisplayName, in.Email = strings.TrimSpace(in.DisplayName), strings.TrimSpace(in.Email)
	if err := checkContact(&in.DisplayName, &in.Email); err != nil {
		return err
	}
	ls, err := s.localService()
	if err != nil {
		return err
	}
	tp, err := ls.CreateUser(r.Context(), local.NewUserInput{
		Caller: p, Name: in.Name, DisplayName: in.DisplayName, Email: in.Email, Origin: s.origin(r), Proof: s.proofOf(r, p),
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, UserCreated{
		User:              s.userOf(r.Context(), tp.User, s.snapshot(), s.now()),
		TemporaryPassword: tp.Password,
		ExpiresAt:         tp.ExpiresAt.UTC(),
	})
	return nil
}

// userPatch is PATCH /api/v1/users/{name}: the fields to change.
type userPatch struct {
	DisplayName *string `json:"displayName,omitempty"`
	Email       *string `json:"email,omitempty"`
	Disabled    *bool   `json:"disabled,omitempty"`
	// Reason is 3 to 500 characters, in the audit log: required with
	// disabled, as for a reset, and optional otherwise.
	Reason string `json:"reason,omitempty"`
}

// userAttempts is how often a change of a user, or its deletion, is tried
// when the user changes meanwhile (a sign-in and the access summary write
// its status). Every attempt reads the user and the role bindings again.
const userAttempts = 3

// handlePatchUser answers PATCH /api/v1/users/{name}: the display name,
// a local user's email, and whether the user is disabled (with a
// reason). Disabling the last enabled user with access.manage answers
// 409 last_user_admin; enabling a user wants the caller's second factor from
// now (accessProof). A disabled user's sessions are refused at once
// (user_disabled) and their records cleaned up by the leader. It records
// user.updated with the fields before and after, and user.disabled or
// user.enabled.
func (s *Service) handlePatchUser(w http.ResponseWriter, r *http.Request) error {
	p, err := caller(r)
	if err != nil {
		return err
	}
	name := r.PathValue("name")
	var in userPatch
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	reason, err := reasonOf(in.Reason, in.Disabled != nil)
	if err != nil {
		return err
	}
	if in.DisplayName != nil {
		v := strings.TrimSpace(*in.DisplayName)
		in.DisplayName = &v
	}
	if in.Email != nil {
		v := strings.TrimSpace(*in.Email)
		in.Email = &v
	}
	if err := checkContact(in.DisplayName, in.Email); err != nil {
		return err
	}
	ctx := r.Context()
	for attempt := 1; ; attempt++ {
		snap, err := s.bindingsSnapshot()
		if err != nil {
			return err
		}
		before, err := s.liveUser(ctx, name)
		if err != nil {
			return err
		}
		if before == nil {
			return errNotFound("no user %s", name)
		}
		if in.Email != nil && *in.Email != before.Spec.Email && before.Spec.Type != authv1alpha1.UserLocal {
			return errInvalid("%s is a provider user: its email is the provider's", name)
		}
		spec := map[string]any{}
		var fields []string
		if in.DisplayName != nil && *in.DisplayName != before.Spec.DisplayName {
			spec["displayName"] = nullIfEmpty(*in.DisplayName)
			fields = append(fields, "displayName")
		}
		if in.Email != nil && *in.Email != before.Spec.Email {
			spec["email"] = nullIfEmpty(*in.Email)
			fields = append(fields, "email")
		}
		disable := in.Disabled != nil && *in.Disabled != before.Spec.Disabled
		if disable {
			spec["disabled"] = *in.Disabled
		}
		if len(spec) == 0 {
			writeJSON(w, http.StatusOK, s.userOf(r.Context(), before, snap, s.now()))
			return nil
		}
		if disable && *in.Disabled {
			if err := s.checkUsersChange(ctx, snap, before, func(u *authv1alpha1.MeshiUser) { u.Spec.Disabled = true }); err != nil {
				return err
			}
		}
		if disable && !*in.Disabled {
			if err := s.accessProof(r, p); err != nil {
				return err
			}
		}
		body, err := json.Marshal(map[string]any{"metadata": map[string]any{"resourceVersion": before.ResourceVersion}, "spec": spec})
		if err != nil {
			return err
		}
		after := before.DeepCopy()
		err = s.client.Patch(ctx, after, client.RawPatch(types.MergePatchType, body), ownWrite)
		if apierrors.IsConflict(err) && attempt < userAttempts {
			continue
		}
		if err != nil {
			return writeFailed(err, "user", name)
		}
		target := &audit.Target{Kind: "MeshiUser", Namespace: s.ns, Name: name}
		if len(fields) > 0 {
			s.record(r, p, audit.UserUpdated, target, reason, map[string]string{
				"fields": strings.Join(fields, ","),
				"before": contactJSON(before, fields),
				"after":  contactJSON(after, fields),
			})
		}
		if disable {
			event := audit.UserEnabled
			if *in.Disabled {
				event = audit.UserDisabled
			}
			s.record(r, p, event, target, reason, nil)
			s.log.Info("user "+strings.TrimPrefix(event, "user."), "user", name, "principal", p.Name)
		}
		writeJSON(w, http.StatusOK, s.userOf(r.Context(), after, snap, s.now()))
		return nil
	}
}

// nullIfEmpty is v, or JSON null for "" (a merge patch that removes the
// field).
func nullIfEmpty(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// contactJSON is the fields of u's spec in JSON, for user.updated.
func contactJSON(u *authv1alpha1.MeshiUser, fields []string) string {
	m := map[string]string{}
	for _, f := range fields {
		switch f {
		case "displayName":
			m[f] = u.Spec.DisplayName
		case "email":
			m[f] = u.Spec.Email
		}
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// checkUsersChange applies the last user-admin rule to a change of
// target: every user from the cache, with target as read live, before
// and after change.
func (s *Service) checkUsersChange(ctx context.Context, snap *authz.Snapshot, target *authv1alpha1.MeshiUser, change func(*authv1alpha1.MeshiUser)) error {
	users, err := s.listUsers(ctx)
	if err != nil {
		return err
	}
	before := make([]authv1alpha1.MeshiUser, 0, len(users)+1)
	found := false
	for i := range users {
		if users[i].Name == target.Name {
			found = true
			before = append(before, *target.DeepCopy())
			continue
		}
		before = append(before, users[i])
	}
	if !found {
		before = append(before, *target.DeepCopy())
	}
	after := make([]authv1alpha1.MeshiUser, len(before))
	for i := range before {
		after[i] = *before[i].DeepCopy()
		if after[i].Name == target.Name {
			change(&after[i])
		}
	}
	return snap.CheckUserChange(before, after, s.now())
}

// handleDeleteUser answers DELETE /api/v1/users/{name}?reason=: the
// user goes, with its credentials (local's finalizer). Deleting the last
// enabled user with access.manage answers 409 last_user_admin. A user
// that changes meanwhile is read and checked again, as for a change. Its
// sessions are refused at once (user_deleted). Deleting a user of a provider
// who is disabled or inactive wants the caller's second factor from now
// (accessProof): the next sign-in makes the user anew when a binding matches
// them, so it does what enabling them does. It records user.deleted.
func (s *Service) handleDeleteUser(w http.ResponseWriter, r *http.Request) error {
	p, err := caller(r)
	if err != nil {
		return err
	}
	name := r.PathValue("name")
	reason, err := reasonOf(r.URL.Query().Get("reason"), true)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var u *authv1alpha1.MeshiUser
	var uid types.UID
	for attempt := 1; ; attempt++ {
		snap, err := s.bindingsSnapshot()
		if err != nil {
			return err
		}
		if u, err = s.liveUser(ctx, name); err != nil {
			return err
		}
		if u == nil {
			return errNotFound("no user %s", name)
		}
		if uid == "" {
			uid = u.UID
		}
		if u.UID != uid {
			return errConflict("user %s is another one now, made since it was read; read it again", name)
		}
		now := metav1.NewTime(s.now())
		if err := s.checkUsersChange(ctx, snap, u, func(x *authv1alpha1.MeshiUser) { x.DeletionTimestamp = &now }); err != nil {
			return err
		}
		if st := s.stateOf(ctx, u, snap, now.Time); u.Spec.Type == authv1alpha1.UserExternal && (st == authv1alpha1.UserDisabled || st == authv1alpha1.UserInactive) {
			if err := s.accessProof(r, p); err != nil {
				return err
			}
		}
		if err = s.deleteMarked(ctx, u, p.Name); err == nil {
			break
		}
		if !apierrors.IsConflict(err) || attempt == userAttempts {
			return writeFailed(err, "user", name)
		}
	}
	details := map[string]string{"type": string(u.Spec.Type)}
	if ext := u.Spec.External; ext != nil && u.Spec.Type == authv1alpha1.UserExternal {
		details["provider"] = ext.Provider
	}
	s.record(r, p, audit.UserDeleted, &audit.Target{Kind: "MeshiUser", Namespace: s.ns, Name: name}, reason, details)
	s.log.Info("user deleted", "user", name, "principal", p.Name)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// reasonRequest is the body of the user actions.
type reasonRequest struct {
	Reason string `json:"reason"`
}

// passwordResetRequest is POST /api/v1/users/{name}/password-reset.
type passwordResetRequest struct {
	Reason   string `json:"reason"`
	ResetMFA bool   `json:"resetMFA,omitempty"`
}

// handlePasswordReset answers POST /api/v1/users/{name}/password-reset:
// a temporary password for a local user, shown once. Not of oneself, and
// not of a user who holds a permission the caller lacks (403
// escalation). local records auth.password.reset; the user's sessions
// end with the credential generation (credentials_changed).
func (s *Service) handlePasswordReset(w http.ResponseWriter, r *http.Request) error {
	p, err := caller(r)
	if err != nil {
		return err
	}
	var in passwordResetRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	ls, err := s.localService()
	if err != nil {
		return err
	}
	tp, err := ls.ResetPassword(r.Context(), local.ResetInput{
		Caller: p, Name: r.PathValue("name"), Reason: in.Reason, ResetMFA: in.ResetMFA, Origin: s.origin(r), Proof: s.proofOf(r, p),
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, TemporaryPassword{TemporaryPassword: tp.Password, ExpiresAt: tp.ExpiresAt.UTC()})
	return nil
}

// handleMFAReset answers POST /api/v1/users/{name}/mfa-reset: a local
// user's TOTP authenticator and recovery codes go, and with them the
// password: the answer is a temporary password, shown once, as after a
// password reset with resetMFA. Whoever only knows the old password cannot
// set up an authenticator of their own then. The rules of a password reset
// apply; local records auth.mfa.reset and auth.password.reset.
func (s *Service) handleMFAReset(w http.ResponseWriter, r *http.Request) error {
	p, err := caller(r)
	if err != nil {
		return err
	}
	var in reasonRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	ls, err := s.localService()
	if err != nil {
		return err
	}
	tp, err := ls.ResetMFA(r.Context(), local.ResetInput{
		Caller: p, Name: r.PathValue("name"), Reason: in.Reason, Origin: s.origin(r), Proof: s.proofOf(r, p),
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, TemporaryPassword{TemporaryPassword: tp.Password, ExpiresAt: tp.ExpiresAt.UTC()})
	return nil
}

// handleUnlock answers POST /api/v1/users/{name}/unlock: a lockout ends
// before its time; local records auth.unlock.
func (s *Service) handleUnlock(w http.ResponseWriter, r *http.Request) error {
	p, err := caller(r)
	if err != nil {
		return err
	}
	var in reasonRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	ls, err := s.localService()
	if err != nil {
		return err
	}
	if _, err := ls.Unlock(r.Context(), local.UnlockInput{Caller: p, Name: r.PathValue("name"), Reason: in.Reason, Origin: s.origin(r)}); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// handleReactivate answers POST /api/v1/users/{name}/reactivate: an
// inactive user, local or of a provider, may sign in again; local
// records user.reactivated.
func (s *Service) handleReactivate(w http.ResponseWriter, r *http.Request) error {
	p, err := caller(r)
	if err != nil {
		return err
	}
	var in reasonRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	ls, err := s.localService()
	if err != nil {
		return err
	}
	if _, err := ls.Reactivate(r.Context(), local.ReactivateInput{
		Caller: p, Name: r.PathValue("name"), Reason: in.Reason, Origin: s.origin(r), Proof: s.proofOf(r, p),
	}); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// handleSignOutUser answers POST /api/v1/users/{name}/sign-out: every
// session of the user ends (session.ended, reason revoked, each). The
// reason is recorded as user.updated with the change signed-out and the
// number of sessions.
func (s *Service) handleSignOutUser(w http.ResponseWriter, r *http.Request) error {
	p, err := caller(r)
	if err != nil {
		return err
	}
	var in reasonRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	reason, err := reasonOf(in.Reason, true)
	if err != nil {
		return err
	}
	name := r.PathValue("name")
	ctx := r.Context()
	u, err := s.cachedUser(ctx, name)
	if err != nil {
		return err
	}
	if u == nil {
		return errNotFound("no user %s", name)
	}
	n, err := s.sessions.EndUser(ctx, u.UID, authz.ReasonRevoked, audit.ActorOf(p), s.origin(r))
	if err != nil {
		return err
	}
	s.record(r, p, audit.UserUpdated, &audit.Target{Kind: "MeshiUser", Namespace: s.ns, Name: name}, reason,
		map[string]string{"change": "signed-out", "sessions": strconv.Itoa(n)})
	s.log.Info("every session of a user ended", "user", name, "sessions", n, "principal", p.Name)
	w.WriteHeader(http.StatusNoContent)
	return nil
}
