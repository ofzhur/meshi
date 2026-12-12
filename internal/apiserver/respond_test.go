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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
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
