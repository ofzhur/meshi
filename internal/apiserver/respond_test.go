// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/rest"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/inprocess"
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

// TestDatabaseErrors: what the database failed is a 503 with a general
// text, also when the time of a request was over before it answered. The
// error then names the address of the store, which nobody can use.
func TestDatabaseErrors(t *testing.T) {
	release := make(chan struct{})
	srv := inprocess.NewServer(logr.Discard())
	defer srv.Close()
	defer close(release)
	cfg := srv.Config(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	c, err := rest.HTTPClientFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, cfg.Host+"/apis/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, late := c.Do(req)
	if late == nil || !strings.Contains(late.Error(), cfg.Host) {
		t.Fatalf("the late request: %v", late)
	}
	for err, want := range map[error]string{
		late: inprocess.UnavailableMessage,
		inprocess.Failure(http.StatusServiceUnavailable, "the disk is full"): inprocess.UnavailableMessage,
		inprocess.Failure(http.StatusInternalServerError, "x is damaged"):    inprocess.UnavailableMessage,
		inprocess.Unknown("no answer"):                                       inprocess.UnknownMessage,
	} {
		got := asAPIError(fmt.Errorf("changing meshiosprofile default/web: %w", err))
		if got.Status != http.StatusServiceUnavailable || got.Code != CodeUnavailable || got.Message != want {
			t.Errorf("asAPIError(%v) = %+v", err, got)
		}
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
