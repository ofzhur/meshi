// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/ratelimit"
	"github.com/ofzhur/meshi/internal/inprocess"
)

// maxBodyBytes is the largest request body the API reads.
const maxBodyBytes = 1 << 20

// Error codes of the API's error answers (docs/api.md). The codes of
// authentication and authorization (invalid_token, session_ended,
// too_many_failures, ...) are authz's Code constants.
const (
	CodeBadRequest       = "bad_request"
	CodeUnauthorized     = "unauthorized"
	CodeForbidden        = "forbidden"
	CodeNotFound         = "not_found"
	CodeMethodNotAllowed = "method_not_allowed"
	CodeConflict         = "conflict"
	CodeInvalid          = "invalid"
	CodeInternal         = "internal"
	CodeUnavailable      = "unavailable"
)

// apiError is an error answer: its HTTP status, code and message, and
// what the answer adds for some codes.
type apiError struct {
	Status  int
	Code    string
	Message string
	// Reason details the code of a 401: why a session ended.
	Reason string
	// Permission and Namespace name what a 403 lacks: the permission, and
	// the namespace where the principal lacks it ("" when the route needs
	// it in some namespace).
	Permission string
	Namespace  string
	// RetryAfter, when set, becomes the Retry-After header (429, 503).
	RetryAfter time.Duration

	// denial makes the answer an access.denied audit event. A 404 for a
	// namespace the principal cannot read carries one too, but shows
	// nothing of it.
	denial *denial
}

// denial is a refusal for a permission the principal lacks.
type denial struct {
	permission authz.Permission
	namespace  string
}

func (e *apiError) Error() string { return e.Code + ": " + e.Message }

func newError(status int, code, format string, args ...any) *apiError {
	return &apiError{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

func errBadRequest(format string, args ...any) *apiError {
	return newError(http.StatusBadRequest, CodeBadRequest, format, args...)
}

func errNotFound(format string, args ...any) *apiError {
	return newError(http.StatusNotFound, CodeNotFound, format, args...)
}

func errConflict(format string, args ...any) *apiError {
	return newError(http.StatusConflict, CodeConflict, format, args...)
}

func errInvalid(format string, args ...any) *apiError {
	return newError(http.StatusUnprocessableEntity, CodeInvalid, format, args...)
}

func errForbidden(format string, args ...any) *apiError {
	return newError(http.StatusForbidden, CodeForbidden, format, args...)
}

// errorBody is the JSON of every error answer.
type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Reason details a 401: why a session ended (idle, absolute, ...).
	Reason string `json:"reason,omitempty"`
	// Permission and Namespace name what a 403 lacks.
	Permission string `json:"permission,omitempty"`
	Namespace  string `json:"namespace,omitempty"`
}

// asAPIError maps an error to the answer it makes: an apiError as it is,
// an authz.RuleError and an authz.AuthError with their status, code,
// reason, permission and namespace, the Kubernetes API's refusals to
// their codes, a failure of meshi's own database to a 503 that does not
// say more, and anything else internal.
func asAPIError(err error) *apiError {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	var re *authz.RuleError
	if errors.As(err, &re) {
		out := fromAuthError(&re.AuthError)
		out.Permission, out.Namespace = string(re.Permission), re.Namespace
		return out
	}
	var aue *authz.AuthError
	if errors.As(err, &aue) {
		return fromAuthError(aue)
	}
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return errBadRequest("request body is larger than %d bytes", mbe.Limit)
	}
	switch {
	case inprocess.IsFailure(err):
		return newError(http.StatusServiceUnavailable, CodeUnavailable, "%s", inprocess.FailureMessage(err))
	case apierrors.IsNotFound(err):
		return errNotFound("%s", apiStatusMessage(err))
	case apierrors.IsAlreadyExists(err), apierrors.IsConflict(err):
		return errConflict("%s", apiStatusMessage(err))
	case apierrors.IsInvalid(err):
		return errInvalid("%s", apiStatusMessage(err))
	case apierrors.IsBadRequest(err):
		return errBadRequest("%s", apiStatusMessage(err))
	}
	return newError(http.StatusInternalServerError, CodeInternal, "%s", err.Error())
}

// fromAuthError is the answer of a refused authentication or
// authorization.
func fromAuthError(e *authz.AuthError) *apiError {
	status := e.Status
	if status == 0 {
		status = http.StatusUnauthorized
	}
	code := e.Code
	if code == "" {
		code = CodeUnauthorized
	}
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(status)
	}
	return &apiError{Status: status, Code: code, Message: msg, Reason: e.Reason, RetryAfter: e.RetryAfter}
}

// apiStatusMessage is the message of a Kubernetes API error.
func apiStatusMessage(err error) string {
	var se apierrors.APIStatus
	if errors.As(err, &se) && se.Status().Message != "" {
		return se.Status().Message
	}
	return err.Error()
}

// writeJSON answers v as JSON with the status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		status = http.StatusInternalServerError
		buf.Reset()
		_ = json.NewEncoder(&buf).Encode(errorBody{Error: errorDetail{Code: CodeInternal, Message: "encoding the answer: " + err.Error()}})
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// writeError answers an error as JSON: a 401 with WWW-Authenticate, a
// 429 or 503 that says when to come back with Retry-After (in seconds).
func writeError(w http.ResponseWriter, err error) {
	ae := asAPIError(err)
	if ae.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer realm="meshi"`)
	}
	if ae.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfterSeconds(ae.RetryAfter)))
	}
	writeJSON(w, ae.Status, errorBody{Error: errorDetail{
		Code:       ae.Code,
		Message:    ae.Message,
		Reason:     ae.Reason,
		Permission: ae.Permission,
		Namespace:  ae.Namespace,
	}})
}

// decodeBody reads a JSON request body into v strictly: the content type
// must be JSON, the body at most maxBodyBytes, one value, no unknown
// fields.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) error {
	return decodeBodyUpTo(w, r, v, maxBodyBytes)
}

// decodeBodyUpTo is decodeBody for a body of at most limit bytes.
func decodeBodyUpTo(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || (mt != "application/json" && !strings.HasSuffix(mt, "+json")) {
			return errBadRequest("Content-Type must be application/json, not %q", ct)
		}
	} else {
		return errBadRequest("Content-Type must be application/json")
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return errBadRequest("request body is larger than %d bytes", mbe.Limit)
		}
		return errBadRequest("reading the request body: %v", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return errBadRequest("request body is empty; a JSON object is expected")
	}
	if err := strictUnmarshal(body, v); err != nil {
		return errBadRequest("request body: %s", jsonErrorMessage(err))
	}
	return nil
}

// strictUnmarshal decodes one JSON value refusing unknown fields and
// anything after the value.
func strictUnmarshal(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("unexpected data after the JSON value")
	}
	return nil
}

// jsonErrorMessage says what is wrong with a JSON document.
func jsonErrorMessage(err error) string {
	var se *json.SyntaxError
	var te *json.UnmarshalTypeError
	switch {
	case errors.As(err, &se):
		return fmt.Sprintf("malformed JSON at byte %d: %v", se.Offset, se)
	case errors.As(err, &te):
		if te.Field != "" {
			return fmt.Sprintf("field %s: expected %s, got JSON %s", te.Field, te.Type, te.Value)
		}
		return fmt.Sprintf("expected %s, got JSON %s", te.Type, te.Value)
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return "malformed JSON: unexpected end of the body"
	}
	return err.Error()
}

// Optional is a JSON field of a patch that tells apart being absent,
// being null and holding a value.
type Optional[T any] struct {
	// Set says the field was in the document.
	Set bool
	// Null says it was null.
	Null bool
	// Value is the value when it was neither absent nor null.
	Value T
}

// UnmarshalJSON implements json.Unmarshaler, strictly.
func (o *Optional[T]) UnmarshalJSON(b []byte) error {
	o.Set = true
	if string(bytes.TrimSpace(b)) == "null" {
		o.Null = true
		return nil
	}
	return strictUnmarshal(b, &o.Value)
}

// HasValue says the field was there and not null.
func (o Optional[T]) HasValue() bool { return o.Set && !o.Null }
