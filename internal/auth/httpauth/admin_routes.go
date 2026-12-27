// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/controllers"
	"github.com/ofzhur/meshi/internal/auth/local"
)

// AdminRoutes are the administration endpoints (design section 10.1),
// for the API server to mount with Routes:
//
//	GET    /api/v1/users                           access.read
//	POST   /api/v1/users                           access.manage: a local user
//	GET    /api/v1/users/{name}                    access.read
//	PATCH  /api/v1/users/{name}                    access.manage
//	DELETE /api/v1/users/{name}?reason=            access.manage
//	POST   /api/v1/users/{name}/password-reset     access.manage, not oneself
//	POST   /api/v1/users/{name}/mfa-reset          access.manage, not oneself
//	POST   /api/v1/users/{name}/unlock             access.manage
//	POST   /api/v1/users/{name}/reactivate         access.manage
//	POST   /api/v1/users/{name}/sign-out           access.manage
//	GET    /api/v1/rolebindings                    access.read
//	POST   /api/v1/rolebindings                    access.manage
//	GET    /api/v1/rolebindings/{name}             access.read, with the manifest
//	PUT    /api/v1/rolebindings/{name}             access.manage
//	DELETE /api/v1/rolebindings/{name}             access.manage
//	GET    /api/v1/roles                           any principal
//	GET    /api/v1/identity-providers              access.read
//	GET    /api/v1/identity-providers/{id}/test    access.manage: the caller's last test sign-in
//	GET    /api/v1/auth/settings                   access.read
//	GET    /api/v1/sessions                        own sessions; all with access.read
//	DELETE /api/v1/sessions/{name}                 own sessions; others' with access.manage
//
// The server checks the route's permission first (access.read and
// access.manage hold in all namespaces only); the handlers apply the
// rules of section 4.4 and record every refusal with 403 as
// access.denied, and every change with its audit event. Writes to
// MeshiUsers and MeshiRoleBindings carry the field manager
// controllers.FieldManager, which tells them from changes made with
// kubectl.
func (s *Service) AdminRoutes() []Route {
	return []Route{
		{http.MethodGet, "/api/v1/users", authz.AccessRead, s.admin(s.handleListUsers)},
		{http.MethodPost, "/api/v1/users", authz.AccessManage, s.admin(s.handleCreateUser)},
		{http.MethodGet, "/api/v1/users/{name}", authz.AccessRead, s.admin(s.handleGetUser)},
		{http.MethodPatch, "/api/v1/users/{name}", authz.AccessManage, s.admin(s.handlePatchUser)},
		{http.MethodDelete, "/api/v1/users/{name}", authz.AccessManage, s.admin(s.handleDeleteUser)},
		{http.MethodPost, "/api/v1/users/{name}/password-reset", authz.AccessManage, s.admin(s.handlePasswordReset)},
		{http.MethodPost, "/api/v1/users/{name}/mfa-reset", authz.AccessManage, s.admin(s.handleMFAReset)},
		{http.MethodPost, "/api/v1/users/{name}/unlock", authz.AccessManage, s.admin(s.handleUnlock)},
		{http.MethodPost, "/api/v1/users/{name}/reactivate", authz.AccessManage, s.admin(s.handleReactivate)},
		{http.MethodPost, "/api/v1/users/{name}/sign-out", authz.AccessManage, s.admin(s.handleSignOutUser)},
		{http.MethodGet, "/api/v1/rolebindings", authz.AccessRead, s.admin(s.handleListBindings)},
		{http.MethodPost, "/api/v1/rolebindings", authz.AccessManage, s.admin(s.handleCreateBinding)},
		{http.MethodGet, "/api/v1/rolebindings/{name}", authz.AccessRead, s.admin(s.handleGetBinding)},
		{http.MethodPut, "/api/v1/rolebindings/{name}", authz.AccessManage, s.admin(s.handleUpdateBinding)},
		{http.MethodDelete, "/api/v1/rolebindings/{name}", authz.AccessManage, s.admin(s.handleDeleteBinding)},
		{http.MethodGet, "/api/v1/roles", authz.Authenticated, s.admin(s.handleRoles)},
		{http.MethodGet, "/api/v1/identity-providers", authz.AccessRead, s.admin(s.handleProviders)},
		{http.MethodGet, "/api/v1/identity-providers/{id}/test", authz.AccessManage, s.admin(s.handleProviderTest)},
		{http.MethodGet, "/api/v1/auth/settings", authz.AccessRead, s.admin(s.handleSettings)},
		{http.MethodGet, "/api/v1/sessions", authz.Authenticated, s.admin(s.handleListSessions)},
		{http.MethodDelete, "/api/v1/sessions/{name}", authz.Authenticated, s.admin(s.handleDeleteSession)},
	}
}

// admin answers h's error as JSON and records a 403 as access.denied,
// with the permission and namespace it names.
func (s *Service) admin(h handlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := h(w, r)
		if err == nil {
			return
		}
		if d, ok := deniedBy(err); ok {
			s.recordDenied(r, d)
		}
		s.writeError(w, r, err)
	})
}

// denial is what a 403 refuses.
type denial struct {
	code       string
	permission string
	namespace  string
}

// deniedBy says whether err answers 403, and what it refuses.
func deniedBy(err error) (denial, bool) {
	var (
		re *authz.RuleError
		ae *authz.AuthError
		he *httpError
	)
	switch {
	case errors.As(err, &re):
		return denial{code: re.Code, permission: string(re.Permission), namespace: re.Namespace}, re.Status == http.StatusForbidden
	case errors.As(err, &ae):
		return denial{code: ae.Code}, ae.Status == http.StatusForbidden
	case errors.As(err, &he):
		return denial{code: he.code, permission: string(he.permission)}, he.status == http.StatusForbidden
	}
	return denial{}, false
}

// recordDenied records access.denied for a refused administration
// request, as the API server does for its own routes.
func (s *Service) recordDenied(r *http.Request, d denial) {
	p, _ := authz.FromContext(r.Context())
	o := s.origin(r)
	details := map[string]string{"method": r.Method, "path": r.URL.Path, "status": strconv.Itoa(http.StatusForbidden)}
	if d.permission != "" {
		details["permission"] = d.permission
	}
	if d.namespace != "" {
		details["namespace"] = d.namespace
	}
	s.rec.Record(r.Context(), audit.Event{
		Time:      s.now().UTC(),
		Event:     audit.AccessDenied,
		Outcome:   audit.Failure,
		Actor:     audit.ActorOf(p),
		Source:    o.Source(),
		RequestID: o.RequestID,
		Target:    s.adminTarget(r),
		Reason:    d.code,
		Details:   details,
	})
}

// adminTarget is the object an administration request names.
func (s *Service) adminTarget(r *http.Request) *audit.Target {
	path := r.URL.Path
	switch {
	case strings.HasPrefix(path, "/api/v1/users"):
		return &audit.Target{Kind: "MeshiUser", Namespace: s.ns, Name: r.PathValue("name")}
	case strings.HasPrefix(path, "/api/v1/rolebindings"):
		return &audit.Target{Kind: "MeshiRoleBinding", Namespace: s.ns, Name: r.PathValue("name")}
	case strings.HasPrefix(path, "/api/v1/sessions"):
		return &audit.Target{Kind: "MeshiSession", Namespace: s.ns, Name: r.PathValue("name")}
	case strings.HasPrefix(path, "/api/v1/identity-providers"):
		return &audit.Target{Kind: "IdentityProvider", Name: r.PathValue("id")}
	}
	return nil
}

// record records an administration change by p.
func (s *Service) record(r *http.Request, p *authz.Principal, event string, target *audit.Target, reason string, details map[string]string) {
	o := s.origin(r)
	s.rec.Record(r.Context(), audit.Event{
		Time:      s.now().UTC(),
		Event:     event,
		Outcome:   audit.Success,
		Actor:     audit.ActorOf(p),
		Source:    o.Source(),
		RequestID: o.RequestID,
		Target:    target,
		Reason:    reason,
		Details:   details,
	})
}

// caller is the request's principal.
func caller(r *http.Request) (*authz.Principal, error) {
	p, ok := authz.FromContext(r.Context())
	if !ok {
		return nil, authz.ErrNoCredentials
	}
	return p, nil
}

// errInvalid is a 422 invalid.
func errInvalid(format string, args ...any) error {
	return &httpError{status: http.StatusUnprocessableEntity, code: codeInvalid, message: fmt.Sprintf(format, args...)}
}

// errConflict is a 409 conflict.
func errConflict(format string, args ...any) error {
	return &httpError{status: http.StatusConflict, code: codeConflict, message: fmt.Sprintf(format, args...)}
}

// errNeeds is the 403 of a request that needs perm in all namespaces.
func errNeeds(perm authz.Permission, msg string) error {
	return &authz.RuleError{
		AuthError:  authz.AuthError{Status: http.StatusForbidden, Code: authz.CodeForbidden, Message: msg},
		Permission: perm,
		Namespace:  authz.AllNamespaces,
	}
}

// reasonOf checks the reason a person gave: 3 to 500 characters, spaces
// around it removed. An empty reason is allowed when it is optional.
func reasonOf(reason string, required bool) (string, error) {
	r := strings.TrimSpace(reason)
	if r == "" && !required {
		return "", nil
	}
	if n := utf8.RuneCountInString(r); n < authv1alpha1.MinReasonLength || n > authv1alpha1.MaxReasonLength {
		return "", errInvalid("reason: %d to %d characters are required", authv1alpha1.MinReasonLength, authv1alpha1.MaxReasonLength)
	}
	return r, nil
}

// ownWrite is the field manager of the API's writes.
var ownWrite = client.FieldOwner(controllers.FieldManager)

// bindingsSnapshot is the role bindings now; an error without Bindings,
// where nobody manages access.
func (s *Service) bindingsSnapshot() (*authz.Snapshot, error) {
	snap := s.snapshot()
	if snap == nil {
		return nil, errors.New("httpauth: no role bindings are configured")
	}
	return snap, nil
}

// listUsers lists the MeshiUsers from the cache.
func (s *Service) listUsers(ctx context.Context) ([]authv1alpha1.MeshiUser, error) {
	var l authv1alpha1.MeshiUserList
	if err := s.client.List(ctx, &l, client.InNamespace(s.ns)); err != nil {
		return nil, fmt.Errorf("listing users: %w", err)
	}
	return l.Items, nil
}

// liveUser reads a MeshiUser from the API server; nil when there is none
// or it is being deleted.
func (s *Service) liveUser(ctx context.Context, name string) (*authv1alpha1.MeshiUser, error) {
	u := &authv1alpha1.MeshiUser{}
	err := s.reader.Get(ctx, client.ObjectKey{Namespace: s.ns, Name: name}, u)
	switch {
	case apierrors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("reading user %s: %w", name, err)
	case u.DeletionTimestamp != nil:
		return nil, nil
	}
	return u, nil
}

// cachedUser reads a MeshiUser from the cache, else from the API server;
// nil when there is none or it is being deleted.
func (s *Service) cachedUser(ctx context.Context, name string) (*authv1alpha1.MeshiUser, error) {
	u := &authv1alpha1.MeshiUser{}
	err := s.client.Get(ctx, client.ObjectKey{Namespace: s.ns, Name: name}, u)
	switch {
	case apierrors.IsNotFound(err):
		return s.liveUser(ctx, name)
	case err != nil:
		return nil, fmt.Errorf("reading user %s: %w", name, err)
	case u.DeletionTimestamp != nil:
		return nil, nil
	}
	return u, nil
}

// deleteMarked deletes obj (as read, with its UID and resourceVersion)
// through the API: it first sets controllers.AnnotationDeletedBy to the
// principal's name, so that the deletion is not taken for one made with
// kubectl, and then deletes exactly the object it marked. A change
// meanwhile answers 409.
func (s *Service) deleteMarked(ctx context.Context, obj client.Object, by string) error {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{
		"resourceVersion": obj.GetResourceVersion(),
		"annotations":     map[string]string{controllers.AnnotationDeletedBy: audit.Truncate(by, 253)},
	}})
	if err != nil {
		return err
	}
	if err := s.client.Patch(ctx, obj, client.RawPatch(types.MergePatchType, patch), ownWrite); err != nil {
		return err
	}
	uid, rv := obj.GetUID(), obj.GetResourceVersion()
	return s.client.Delete(ctx, obj, client.Preconditions{UID: &uid, ResourceVersion: &rv})
}

// writeFailed maps the API server's answer to a write: a conflict to
// 409, an invalid object to 422 with the API server's message, a
// missing one to 404; others as they are.
func writeFailed(err error, kind, name string) error {
	switch {
	case apierrors.IsConflict(err):
		return errConflict("%s %s changed since it was read; read it again", kind, name)
	case apierrors.IsAlreadyExists(err):
		return errConflict("a %s named %s exists", kind, name)
	case apierrors.IsInvalid(err):
		return errInvalid("%s", err.Error())
	case apierrors.IsNotFound(err):
		return errNotFound("no %s %s", kind, name)
	}
	return err
}

// localService is the service of local users; 404 when they are off.
func (s *Service) localService() (*local.Service, error) {
	if s.local == nil {
		return nil, errNotFound("local users are off")
	}
	return s.local, nil
}
