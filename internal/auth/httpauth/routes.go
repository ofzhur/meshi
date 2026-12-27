// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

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

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/auth/ratelimit"
	"github.com/ofzhur/meshi/internal/inprocess"
)

// Route is an endpoint of the package for the API server to mount, with
// the fields of apiserver.Route, which it converts to
// (apiserver.Route(r)). Before Handler runs, the server checks the Host
// and the CSRF header, and, unless Permission is authz.Public,
// authenticates the request and checks Permission; the principal is then
// in the request's context. Handler writes its own answers, errors and
// audit events included.
type Route struct {
	Method     string
	Path       string
	Permission authz.Permission
	Handler    http.Handler
}

// Routes are the sign-in and session endpoints (design section 10.1):
//
//	GET  /auth/login/{provider}                     public: 302 to the provider
//	GET  /auth/callback/{provider}                  public: the provider's redirect back
//	GET  /api/v1/auth/methods                       public: AuthMethods
//	POST /api/v1/auth/login/token                   public: a shared token for a session
//	POST /api/v1/auth/login/password                public: a local user's first step
//	POST /api/v1/auth/login/mfa                     public: the code step
//	POST /api/v1/auth/login/mfa-enrollment          public: a new TOTP secret
//	POST /api/v1/auth/login/mfa-enrollment/confirm  public: its first code
//	POST /api/v1/auth/login/password-change         public: a new password
//	POST /api/v1/auth/logout                        public: sign-out
//	GET  /api/v1/session                            any principal
//	POST /api/v1/session/activity                   a session
//	POST /api/v1/session/factor                     a session: the second factor again
//	POST /api/v1/session/password                   a local user's session
//	POST /api/v1/session/mfa/totp                   a local user's session
//	POST /api/v1/session/mfa/totp/recovered         a local user's session, after a recovery code
//	POST /api/v1/session/mfa/totp/confirm           a local user's session
//	POST /api/v1/session/mfa/recovery-codes         a local user's session
//
// The sign-in steps are public: the server authenticates nothing for
// them, and the handlers read the step and session cookies themselves.
// Every POST needs the CSRF header, which the server checks first.
func (s *Service) Routes() []Route {
	return []Route{
		{http.MethodGet, "/auth/login/{provider}", authz.Public, http.HandlerFunc(s.handleLoginStart)},
		{http.MethodGet, "/auth/callback/{provider}", authz.Public, http.HandlerFunc(s.handleCallback)},
		{http.MethodGet, "/api/v1/auth/methods", authz.Public, s.serve(s.handleMethods)},
		{http.MethodPost, "/api/v1/auth/login/token", authz.Public, s.serve(s.handleTokenLogin)},
		{http.MethodPost, "/api/v1/auth/login/password", authz.Public, s.serve(s.handlePasswordLogin)},
		{http.MethodPost, "/api/v1/auth/login/mfa", authz.Public, s.serve(s.handleMFALogin)},
		{http.MethodPost, "/api/v1/auth/login/mfa-enrollment", authz.Public, s.serve(s.handleEnrollmentStart)},
		{http.MethodPost, "/api/v1/auth/login/mfa-enrollment/confirm", authz.Public, s.serve(s.handleEnrollmentConfirm)},
		{http.MethodPost, "/api/v1/auth/login/password-change", authz.Public, s.serve(s.handlePasswordChangeLogin)},
		{http.MethodPost, "/api/v1/auth/logout", authz.Public, s.serve(s.handleLogout)},
		{http.MethodGet, "/api/v1/session", authz.Authenticated, s.serve(s.handleSession)},
		{http.MethodPost, "/api/v1/session/activity", authz.Authenticated, s.serve(s.handleActivity)},
		{http.MethodPost, "/api/v1/session/factor", authz.Authenticated, s.serve(s.handleFactor)},
		{http.MethodPost, "/api/v1/session/password", authz.Authenticated, s.serve(s.handleOwnPassword)},
		{http.MethodPost, "/api/v1/session/mfa/totp", authz.Authenticated, s.serve(s.handleOwnTOTP)},
		{http.MethodPost, "/api/v1/session/mfa/totp/recovered", authz.Authenticated, s.serve(s.handleRecoveredTOTP)},
		{http.MethodPost, "/api/v1/session/mfa/totp/confirm", authz.Authenticated, s.serve(s.handleOwnTOTPConfirm)},
		{http.MethodPost, "/api/v1/session/mfa/recovery-codes", authz.Authenticated, s.serve(s.handleRecoveryCodes)},
	}
}

// handlerFunc is a JSON endpoint's handler: an error is its answer.
type handlerFunc func(w http.ResponseWriter, r *http.Request) error

// serve answers h's error as JSON.
func (s *Service) serve(h handlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			s.writeError(w, r, err)
		}
	})
}

// maxBodyBytes is the largest body a sign-in endpoint reads.
const maxBodyBytes = 64 << 10

// Error codes this package answers besides authz's.
const (
	codeBadRequest  = "bad_request"
	codeNotFound    = "not_found"
	codeInternal    = "internal"
	codeUnavailable = "unavailable"
	// codeConflict is a 409: a name in use, a stale resourceVersion, a
	// binding of the configuration.
	codeConflict = "conflict"
	// codeInvalid is a 422: a request the rules of its object refuse.
	codeInvalid = "invalid"
)

// errorBody is the JSON of every error answer, the API server's shape
// with the rules of a 422 password_policy.
type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	Reason     string `json:"reason,omitempty"`
	Permission string `json:"permission,omitempty"`
	Namespace  string `json:"namespace,omitempty"`
	// Rules are the rules a new password breaks (422 password_policy).
	Rules []password.Violation `json:"rules,omitempty"`
}

// httpError is an error answer of this package.
type httpError struct {
	status     int
	code       string
	message    string
	permission authz.Permission
}

func (e *httpError) Error() string { return e.code + ": " + e.message }

func errBadRequest(format string, args ...any) error {
	return &httpError{status: http.StatusBadRequest, code: codeBadRequest, message: fmt.Sprintf(format, args...)}
}

func errNotFound(format string, args ...any) error {
	return &httpError{status: http.StatusNotFound, code: codeNotFound, message: fmt.Sprintf(format, args...)}
}

func errForbidden(perm authz.Permission, format string, args ...any) error {
	return &httpError{status: http.StatusForbidden, code: authz.CodeForbidden, message: fmt.Sprintf(format, args...), permission: perm}
}

// errSessionsOff is the 404 of a sign-in endpoint where sign-in sessions
// are not served: no publicURL, or another host than publicURL's, which it
// then names.
func (s *Service) errSessionsOff() error {
	if c := s.config(); c.SessionsEnabled() {
		where := ""
		if !SecurePublicURL(c.File.PublicURL) {
			// It names the machine of whoever opens it.
			where = ", on a machine where that leads to meshi"
		}
		return errNotFound("sign-in sessions are not served on this host; open meshi at %s%s", publicURLOf(c), where)
	}
	return errNotFound("sign-in sessions are not served on this host; set publicURL in auth.yaml and open meshi at it")
}

// writeError answers err as JSON: an *authz.RuleError (403 escalation,
// self_grant or forbidden, 409 last_user_admin or conflict, 422 invalid)
// with the permission and namespace it names, an *authz.AuthError (401,
// 403, 404, 409, 422, 429, 503) with its code, reason and Retry-After, a
// *local.PolicyError as 422 with its rules, keyring.ErrUnavailable as
// 503 with Retry-After, this package's errors with theirs, and anything
// else as a 500 whose message names the request's ID, not the error
// (which goes to the log); when meshi's own database failed it is a 503.
func (s *Service) writeError(w http.ResponseWriter, r *http.Request, err error) {
	var (
		pe  *local.PolicyError
		re  *authz.RuleError
		ae  *authz.AuthError
		he  *httpError
		out errorDetail
	)
	status := http.StatusInternalServerError
	switch {
	case errors.As(err, &pe):
		status = pe.Status
		out = errorDetail{Code: pe.Code, Message: pe.Message, Rules: pe.Violations}
	case errors.As(err, &re):
		status = re.Status
		if status == 0 {
			status = http.StatusForbidden
		}
		out = errorDetail{Code: re.Code, Message: re.Message, Reason: re.Reason, Permission: string(re.Permission), Namespace: re.Namespace}
		if out.Code == "" {
			out.Code = authz.CodeForbidden
		}
	case errors.As(err, &ae):
		status = ae.Status
		if status == 0 {
			status = http.StatusUnauthorized
		}
		out = errorDetail{Code: ae.Code, Message: ae.Message, Reason: ae.Reason}
		if out.Code == "" {
			out.Code = authz.CodeUnauthorized
		}
		if ae.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfterSeconds(ae.RetryAfter)))
		}
	case errors.As(err, &he):
		status = he.status
		out = errorDetail{Code: he.code, Message: he.message, Permission: string(he.permission)}
	default:
		o := s.origin(r)
		s.log.Error(err, "a request failed", "method", r.Method, "path", r.URL.Path, "requestID", o.RequestID)
		out = errorDetail{Code: codeInternal, Message: "the request failed; the log has the details" + refSuffix(o.RequestID)}
		if inprocess.IsFailure(err) {
			status = http.StatusServiceUnavailable
			out = errorDetail{Code: codeUnavailable, Message: inprocess.FailureMessage(err) + refSuffix(o.RequestID)}
		}
	}
	if out.Message == "" {
		out.Message = http.StatusText(status)
	}
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer realm="meshi"`)
	}
	writeJSON(w, status, errorBody{Error: out})
}

// refSuffix is " (reference <id>)", or "" without an ID.
func refSuffix(id string) string {
	if id == "" {
		return ""
	}
	return " (reference " + id + ")"
}

// unavailable maps keyring.ErrUnavailable, and any error that wraps a
// 503 *authz.AuthError, to the 503 auth_unavailable answer; other errors
// as they are.
func unavailable(err error) error {
	var ae *authz.AuthError
	if errors.As(err, &ae) && ae.Status == http.StatusServiceUnavailable {
		return ae
	}
	if errors.Is(err, keyring.ErrUnavailable) {
		return keyring.ErrUnavailable
	}
	return err
}

// writeJSON answers v as JSON with the status, never cached.
func writeJSON(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		status = http.StatusInternalServerError
		buf.Reset()
		_ = json.NewEncoder(&buf).Encode(errorBody{Error: errorDetail{Code: codeInternal, Message: "the answer could not be encoded"}})
	}
	w.Header().Set("Content-Type", "application/json")
	noStore(w)
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// decodeBody reads a JSON request body into v strictly: the content type
// is JSON, the body at most maxBodyBytes and one object without unknown
// fields. Its errors never repeat a value of the body: it holds
// passwords and codes.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) error {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (mt != "application/json" && !strings.HasSuffix(mt, "+json")) {
		return errBadRequest("Content-Type must be application/json")
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return errBadRequest("the request body is larger than %d bytes", mbe.Limit)
		}
		return errBadRequest("the request body could not be read")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errBadRequest("request body: %s", jsonProblem(err))
	}
	if _, err := dec.Token(); err != io.EOF {
		return errBadRequest("request body: unexpected data after the JSON object")
	}
	return nil
}

// jsonProblem says what is wrong with a body, naming fields but no
// values.
func jsonProblem(err error) string {
	var se *json.SyntaxError
	var te *json.UnmarshalTypeError
	switch {
	case errors.As(err, &se):
		return fmt.Sprintf("malformed JSON at byte %d", se.Offset)
	case errors.As(err, &te):
		if te.Field != "" {
			return fmt.Sprintf("field %s: expected %s, got JSON %s", te.Field, te.Type, te.Value)
		}
		return fmt.Sprintf("expected %s, got JSON %s", te.Type, te.Value)
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "a JSON object is expected"
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		return "unknown field " + strings.TrimPrefix(err.Error(), "json: unknown field ")
	}
	return "malformed JSON"
}
