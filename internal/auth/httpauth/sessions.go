// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/session"
)

// SessionList is the answer of GET /api/v1/sessions.
type SessionList struct {
	Items []SessionInfo `json:"items"`
}

// handleListSessions answers GET /api/v1/sessions[?user=]: every
// session to a principal with access.read; to others their own: a
// person's are those of the same MeshiUser, a shared token's only the
// request's own (two people who signed in with the viewer token do not
// see each other's), and a bearer token without a session has none.
// ?user= keeps the sessions of that user. The request's session comes
// first, then the newest. Sessions that ended (past a limit, of a user
// disabled, deleted or whose credentials changed) are left out before
// the leader cleans them up.
func (s *Service) handleListSessions(w http.ResponseWriter, r *http.Request) error {
	p, err := caller(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var recs []authv1alpha1.MeshiSession
	switch {
	case p.Can(authz.AccessRead, authz.AllNamespaces):
		var l authv1alpha1.MeshiSessionList
		if err := s.client.List(ctx, &l, client.InNamespace(s.ns)); err != nil {
			return err
		}
		recs = l.Items
	case p.Kind == authz.KindUser && p.UserUID != "":
		if recs, err = s.sessions.UserSessions(ctx, p.UserUID); err != nil {
			return err
		}
	}
	// The request's own session, which the cache may not show yet.
	if p.SessionID != "" && !slices.ContainsFunc(recs, func(rec authv1alpha1.MeshiSession) bool { return rec.Name == p.SessionID }) {
		rec, err := s.sessionRecord(ctx, p.SessionID)
		if err != nil {
			return err
		}
		if rec != nil {
			recs = append(recs, *rec)
		}
	}
	users, err := s.usersByName(ctx)
	if err != nil {
		return err
	}
	user, now := r.URL.Query().Get("user"), s.now()
	out := SessionList{Items: []SessionInfo{}}
	for i := range recs {
		rec := &recs[i]
		if user != "" && (rec.Spec.User == nil || rec.Spec.User.Name != user) {
			continue
		}
		current := rec.Name == p.SessionID
		info := s.SessionInfoOf(ctx, rec, current)
		if !current && s.sessionEnded(rec, info, users, now) {
			continue
		}
		out.Items = append(out.Items, info)
	}
	slices.SortFunc(out.Items, func(a, b SessionInfo) int {
		switch {
		case a.Current != b.Current:
			if a.Current {
				return -1
			}
			return 1
		case !a.CreatedAt.Equal(b.CreatedAt):
			return b.CreatedAt.Compare(a.CreatedAt)
		}
		return strings.Compare(a.Name, b.Name)
	})
	writeJSON(w, http.StatusOK, out)
	return nil
}

// usersByName are the MeshiUsers of the cache by name.
func (s *Service) usersByName(ctx context.Context) (map[string]*authv1alpha1.MeshiUser, error) {
	users, err := s.listUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*authv1alpha1.MeshiUser, len(users))
	for i := range users {
		out[users[i].Name] = &users[i]
	}
	return out, nil
}

// sessionEnded says whether a session ended without its record being
// deleted yet: past its absolute or idle limit, or of a user who is
// gone, disabled or inactive, or whose credentials changed, or begun
// without the second factor that is required now (as the session check
// finds).
func (s *Service) sessionEnded(rec *authv1alpha1.MeshiSession, info SessionInfo, users map[string]*authv1alpha1.MeshiUser, now time.Time) bool {
	if !now.Before(info.ExpiresAt) || !now.Before(info.IdleExpiresAt) {
		return true
	}
	if rec.Spec.Kind == authv1alpha1.SessionToken {
		return false
	}
	ref := rec.Spec.User
	if ref == nil {
		return true
	}
	u := users[ref.Name]
	switch {
	case u == nil || u.UID != ref.UID || u.DeletionTimestamp != nil:
		return true
	case u.Spec.Disabled || u.Status.State == authv1alpha1.UserDisabled || u.Status.State == authv1alpha1.UserInactive:
		return true
	}
	return u.Status.CredentialGeneration != rec.Spec.CredentialGeneration ||
		rec.Spec.Method == authv1alpha1.MethodLocal && !rec.Spec.MFA && s.config().MFARequired()
}

// handleDeleteSession answers DELETE /api/v1/sessions/{name}: one's own
// session (the request's own is signed out, its cookie cleared), or with
// access.manage anyone's. Without it, a principal with access.read gets
// 403, others 404, as if there were no such session. It records
// session.ended (signed_out for the request's own, revoked otherwise).
func (s *Service) handleDeleteSession(w http.ResponseWriter, r *http.Request) error {
	p, err := caller(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	name := r.PathValue("name")
	rec, err := s.sessionRecord(ctx, name)
	if err != nil {
		return err
	}
	if rec == nil {
		return errNotFound("no session %s", name)
	}
	current := name == p.SessionID
	own := current || (p.Kind == authz.KindUser && p.UserUID != "" && rec.Spec.User != nil && rec.Spec.User.UID == p.UserUID)
	reason := authz.ReasonRevoked
	switch {
	case current:
		reason = authz.ReasonSignedOut
	case own, p.Can(authz.AccessManage, authz.AllNamespaces):
	case p.Can(authz.AccessRead, authz.AllNamespaces):
		return errNeeds(authz.AccessManage, "ending other people's sessions needs access.manage (role user-admin)")
	default:
		return errNotFound("no session %s", name)
	}
	o := s.origin(r)
	if err := s.sessions.End(ctx, rec, reason, audit.ActorOf(p), o); err != nil {
		return err
	}
	if current {
		clearCookie(w, s.config(), session.SessionCookie)
	}
	s.log.Info("session ended", "session", name, "reason", reason, "principal", p.Name, "requestID", o.RequestID)
	w.WriteHeader(http.StatusNoContent)
	return nil
}
