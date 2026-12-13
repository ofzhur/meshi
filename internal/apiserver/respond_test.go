// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/ofzhur/meshi/internal/auth/authz"
)

func TestAsAPIError(t *testing.T) {
	gr := schema.GroupResource{Group: "infrastructure.cluster.x-k8s.io", Resource: "meshihosts"}
	gk := schema.GroupKind{Group: "infrastructure.cluster.x-k8s.io", Kind: "MeshiHost"}
	for _, tt := range []struct {
		err    error
		status int
		code   string
	}{
		{errConflict("x"), http.StatusConflict, CodeConflict},
		{fmt.Errorf("wrapped: %w", errInvalid("x")), http.StatusUnprocessableEntity, CodeInvalid},
		{apierrors.NewNotFound(gr, "x"), http.StatusNotFound, CodeNotFound},
		{fmt.Errorf("reading: %w", apierrors.NewNotFound(gr, "x")), http.StatusNotFound, CodeNotFound},
		{apierrors.NewAlreadyExists(gr, "x"), http.StatusConflict, CodeConflict},
		{apierrors.NewConflict(gr, "x", errors.New("changed")), http.StatusConflict, CodeConflict},
		{apierrors.NewInvalid(gk, "x", field.ErrorList{field.Invalid(field.NewPath("spec", "serverID"), "", "must not be empty")}), http.StatusUnprocessableEntity, CodeInvalid},
		{apierrors.NewBadRequest("bad"), http.StatusBadRequest, CodeBadRequest},
		{apierrors.NewForbidden(gr, "x", errors.New("RBAC")), http.StatusInternalServerError, CodeInternal},
		{&http.MaxBytesError{Limit: 10}, http.StatusBadRequest, CodeBadRequest},
		{authz.ErrNoCredentials, http.StatusUnauthorized, CodeUnauthorized},
		{fmt.Errorf("sign-in: %w", &authz.AuthError{Status: http.StatusTooManyRequests, Code: authz.CodeTooManyFailures, Message: "x"}), http.StatusTooManyRequests, authz.CodeTooManyFailures},
		{&authz.AuthError{}, http.StatusUnauthorized, CodeUnauthorized},
		{&authz.RuleError{AuthError: authz.AuthError{Status: http.StatusForbidden, Code: authz.CodeEscalation, Message: "x"}, Permission: authz.HostsDelete, Namespace: "team-a"}, http.StatusForbidden, authz.CodeEscalation},
		{errors.New("boom"), http.StatusInternalServerError, CodeInternal},
	} {
		got := asAPIError(tt.err)
		if got.Status != tt.status || got.Code != tt.code || got.Message == "" {
			t.Errorf("asAPIError(%v) = %+v, want %d %s", tt.err, got, tt.status, tt.code)
		}
	}
	if got := asAPIError(apierrors.NewNotFound(gr, "x")).Message; got != `meshihosts.infrastructure.cluster.x-k8s.io "x" not found` {
		t.Errorf("message %q", got)
	}
}

func TestRecoverPanics(t *testing.T) {
	e := newEnv(t)
	h := e.srv.securityHeaders(e.srv.recoverPanics(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("handler bug")
	})))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/info", nil))
	expectError(t, rec, http.StatusInternalServerError, CodeInternal, "GET /api/v1/info")
}

// Authentication and authorization errors answer with their status, code,
// reason, permission and namespace, and Retry-After when they say when to
// come back.
func TestWriteAuthErrors(t *testing.T) {
	for _, tt := range []struct {
		err                                error
		status                             int
		code, reason, perm, ns, retry, www string
	}{
		{&authz.AuthError{Status: http.StatusUnauthorized, Code: authz.CodeSessionEnded, Reason: authz.ReasonIdle, Message: "You were signed out after 15 minutes without activity."},
			http.StatusUnauthorized, authz.CodeSessionEnded, "idle", "", "", "", `Bearer realm="meshi"`},
		{&authz.AuthError{Status: http.StatusTooManyRequests, Code: authz.CodeTooManyFailures, Message: "x", RetryAfter: 90*time.Second + time.Millisecond},
			http.StatusTooManyRequests, authz.CodeTooManyFailures, "", "", "", "91", ""},
		{&authz.AuthError{Status: http.StatusServiceUnavailable, Code: authz.CodeAuthUnavailable, Message: "x", RetryAfter: authz.UnavailableRetryAfter},
			http.StatusServiceUnavailable, authz.CodeAuthUnavailable, "", "", "", "30", ""},
		{&authz.RuleError{AuthError: authz.AuthError{Status: http.StatusForbidden, Code: authz.CodeEscalation, Message: "x"}, Permission: authz.HostsDelete, Namespace: "team-a"},
			http.StatusForbidden, authz.CodeEscalation, "", "hosts.delete", "team-a", "", ""},
	} {
		rec := httptest.NewRecorder()
		writeError(rec, tt.err)
		d := checkErrorAnswer(t, rec, tt.status, tt.code)
		if d.Reason != tt.reason || d.Permission != tt.perm || d.Namespace != tt.ns || d.Message == "" {
			t.Errorf("%v: answer %+v", tt.err, d)
		}
		if got := rec.Header().Get("Retry-After"); got != tt.retry {
			t.Errorf("%v: Retry-After %q, want %q", tt.err, got, tt.retry)
		}
		if got := rec.Header().Get("WWW-Authenticate"); got != tt.www {
			t.Errorf("%v: WWW-Authenticate %q, want %q", tt.err, got, tt.www)
		}
	}
	// Without the optional fields, the body has none of them.
	rec := httptest.NewRecorder()
	writeError(rec, errConflict("x"))
	if got := rec.Body.String(); got != `{"error":{"code":"conflict","message":"x"}}`+"\n" {
		t.Errorf("body %s", got)
	}
}
