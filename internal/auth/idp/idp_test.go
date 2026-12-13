// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package idp_test

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/idp"
)

func TestAuthorizationError(t *testing.T) {
	if e := idp.AuthorizationError(url.Values{"code": {"c"}, "state": {"s"}}); e != nil {
		t.Errorf("an answer with a code: %v", e)
	}
	e := idp.AuthorizationError(url.Values{"error": {"access_denied\x00\""}, "error_description": {"The user\ncancelled " + strings.Repeat("x", 300)}})
	if e == nil || e.Code != authz.SignInProviderError || e.Check != "authorization" || e.ProviderError != "access_denied" {
		t.Fatalf("error %+v", e)
	}
	if strings.Contains(e.Message, "\n") || !strings.Contains(e.Message, "The user cancelled") || len(e.Message) > 300 {
		t.Errorf("message %q", e.Message)
	}
	if e := idp.AuthorizationError(url.Values{"error": {""}}); e == nil || e.ProviderError != "" {
		t.Errorf("an empty error parameter: %+v", e)
	}
}

func TestCode(t *testing.T) {
	cases := map[string]error{
		"":                                nil,
		authz.SignInProviderError:         errors.New("other"),
		authz.SignInRestricted:            &idp.Error{Code: authz.SignInRestricted},
		authz.SignInProviderUnavailable:   fmt.Errorf("wrapped: %w", &idp.Error{Code: authz.SignInProviderUnavailable}),
		authz.SignInInvalidToken + " too": &idp.Error{Code: authz.SignInInvalidToken + " too"},
	}
	for want, err := range cases {
		if got := idp.Code(err); got != want {
			t.Errorf("Code(%v) = %q, want %q", err, got, want)
		}
	}
	e := &idp.Error{Code: authz.SignInRestricted, Check: "teams", Message: "the person is in none of the teams [a/b]"}
	if e.Error() != "identity provider: restricted (teams): the person is in none of the teams [a/b]" {
		t.Errorf("Error() = %q", e.Error())
	}
	if (&idp.Error{Code: "x"}).Error() != "identity provider: x" {
		t.Error("Error() without check and message")
	}
}

func TestTokenError(t *testing.T) {
	body := []byte(`{"error":"invalid_grant","error_description":"secret-looking text from the body"}`)
	cases := []struct {
		name   string
		err    error
		code   string
		status int
		perr   string
	}{
		{"refused", &oauth2.RetrieveError{Response: &http.Response{StatusCode: 400}, Body: body, ErrorCode: "invalid_grant"}, authz.SignInProviderError, 400, "invalid_grant"},
		{"GitHub's 200 error", &oauth2.RetrieveError{Response: &http.Response{StatusCode: 200}, ErrorCode: "bad_verification_code"}, authz.SignInProviderError, 200, "bad_verification_code"},
		{"5xx", &oauth2.RetrieveError{Response: &http.Response{StatusCode: 502}, Body: body}, authz.SignInProviderUnavailable, 502, ""},
		{"temporarily unavailable", &oauth2.RetrieveError{Response: &http.Response{StatusCode: 400}, ErrorCode: "temporarily_unavailable"}, authz.SignInProviderUnavailable, 400, "temporarily_unavailable"},
		{"no answer", &url.Error{Op: "Post", URL: "https://idp.example.com/token", Err: errors.New("connection refused")}, authz.SignInProviderUnavailable, 0, ""},
		{"timeout", fmt.Errorf("x: %w", context.DeadlineExceeded), authz.SignInProviderUnavailable, 0, ""},
		{"no access token", errors.New("oauth2: server response missing access_token"), authz.SignInProviderError, 0, ""},
	}
	for _, tc := range cases {
		e := idp.TokenError(tc.err)
		if e.Code != tc.code || e.Check != "token" || e.Status != tc.status || e.ProviderError != tc.perr {
			t.Errorf("%s: %+v", tc.name, e)
		}
		if strings.Contains(e.Error(), "secret-looking") {
			t.Errorf("%s: the body is in the error", tc.name)
		}
	}
}

func TestTransportError(t *testing.T) {
	cases := map[string]error{
		"the token endpoint did not answer in time":             fmt.Errorf("x: %w", context.DeadlineExceeded),
		"the token endpoint: the sign-in was cancelled":         context.Canceled,
		"the token endpoint did not answer: connection refused": &url.Error{Op: "Post", URL: "https://x", Err: errors.New("connection\nrefused")},
	}
	for want, err := range cases {
		if got := idp.TransportError("the token endpoint", err); got != want {
			t.Errorf("TransportError(%v) = %q, want %q", err, got, want)
		}
	}
}

func TestExtraAuthParams(t *testing.T) {
	p := &config.ResolvedProvider{Preset: config.PresetGoogle, ExtraAuthParams: map[string]string{
		"prompt": "consent", "login_hint": "x", "STATE": "s", "hd": "evil.example", "": "y", "Code_Challenge": "c",
	}}
	got := fmt.Sprint(idp.ExtraAuthParams(p, idp.AuthOptions{}))
	if got != "[[login_hint x] [prompt consent]]" {
		t.Errorf("params %s", got)
	}
	got = fmt.Sprint(idp.ExtraAuthParams(p, idp.AuthOptions{Prompt: "login"}))
	if got != "[[login_hint x] [prompt login]]" {
		t.Errorf("params with the prompt option %s", got)
	}
	p.Preset = config.PresetOIDC
	if got := fmt.Sprint(idp.ExtraAuthParams(p, idp.AuthOptions{})); !strings.Contains(got, "[hd evil.example]") {
		t.Errorf("hd of a generic provider dropped: %s", got)
	}
}

func TestClipAndPrintable(t *testing.T) {
	if got := idp.Clip("äöü", 2); got != "äö" {
		t.Errorf("Clip = %q", got)
	}
	if idp.Clip("abc", 0) != "" || idp.Clip("abc", 5) != "abc" {
		t.Error("Clip at the edges")
	}
	if got := idp.Printable(" a\tb\r\nc d\x1b "); got != "a b  c d" {
		t.Errorf("Printable = %q", got)
	}
}

func TestNewHTTPClient(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()

	c, err := idp.NewHTTPClient("")
	if err != nil {
		t.Fatal(err)
	}
	if c.Timeout != idp.RequestTimeout || c.Transport.(*http.Transport).TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Error("the client's limits")
	}
	if _, err := c.Get(srv.URL); err == nil {
		t.Error("a self-signed server trusted without its CA")
	}

	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.crt")
	writeCert(t, ca, srv.Certificate().Raw)
	c, err = idp.NewHTTPClient(ca)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatalf("with the CA file: %v", err)
	}
	_ = resp.Body.Close()

	if _, err := idp.NewHTTPClient(filepath.Join(dir, "missing.crt")); err == nil || !strings.Contains(err.Error(), "no such file") || strings.Count(err.Error(), "missing.crt") != 1 {
		t.Errorf("a missing CA file: %v", err)
	}
	junk := filepath.Join(dir, "junk.crt")
	if err := os.WriteFile(junk, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := idp.NewHTTPClient(junk); err == nil || !strings.Contains(err.Error(), "holds no PEM certificate") {
		t.Errorf("a CA file without a certificate: %v", err)
	}
}

func writeCert(t *testing.T, path string, der []byte) {
	t.Helper()
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}
