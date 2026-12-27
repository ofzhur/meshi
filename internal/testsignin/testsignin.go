// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package testsignin signs people in as the sign-in page does, step by step,
// for tests: with a password, a new authenticator app or a code of the one that
// they have, and a password of their own in the place of a one-time one.
package testsignin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/ofzhur/meshi/internal/auth/httpauth"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
)

// Person is somebody with a password, and with an authenticator app once they
// have set one up.
type Person struct {
	Name     string `json:"name"`
	Password string `json:"password"`
	// Next is the password that they choose when meshi asks for one of their
	// own.
	Next string `json:"-"`
	// Seed is the secret of the app; empty without one.
	Seed string `json:"seed,omitempty"`
	// Used is the time step of the last code, which works once.
	Used int64 `json:"used,omitempty"`
}

// Session is a browser in which somebody has signed in.
type Session struct {
	// URL is where meshi is, without a slash at the end.
	URL string
	// Steps are those that the sign-in had after the password.
	Steps  []string
	client *http.Client
	page   string
}

// Error is an answer that says that something failed.
type Error struct {
	Status int
	Body   string
}

func (e *Error) Error() string { return fmt.Sprintf("status %d: %s", e.Status, e.Body) }

// SignIn signs p in at url, through transport, or http.DefaultTransport.
func (p *Person) SignIn(ctx context.Context, url string, transport http.RoundTripper) (*Session, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	s := &Session{URL: strings.TrimSuffix(url, "/"), client: &http.Client{Jar: jar, Transport: transport, Timeout: time.Minute}}
	answer, err := s.password(ctx, p)
	for err == nil && answer.Next != local.NextDone {
		if len(s.Steps) == 4 {
			return nil, fmt.Errorf("the sign-in does not end: %v", s.Steps)
		}
		s.Steps = append(s.Steps, answer.Next)
		switch answer.Next {
		case local.NextMFA:
			answer, err = p.withCode(ctx, s, "mfa")
		case local.NextMFAEnrollment:
			var app httpauth.TOTPEnrollment
			if err = s.Do(ctx, http.MethodPost, "/api/v1/auth/login/mfa-enrollment", nil, &app); err != nil {
				break
			}
			p.Seed = app.Secret
			answer, err = p.withCode(ctx, s, "mfa-enrollment/confirm")
		case local.NextPasswordChange:
			if p.Next == "" {
				return nil, errors.New("meshi asks for a password of one's own")
			}
			answer, err = s.step(ctx, "password-change", map[string]string{"newPassword": p.Next})
			if err == nil {
				p.Password = p.Next
			}
		default:
			err = fmt.Errorf("an unknown step %q", answer.Next)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("signing in as %s at %s, after %v: %w", p.Name, s.URL, s.Steps, err)
	}
	return s, nil
}

// password sends the password, and again when meshi says to wait a moment, as
// it does right after a password that was wrong.
func (s *Session) password(ctx context.Context, p *Person) (*httpauth.SignInStep, error) {
	for end := time.Now().Add(20 * time.Second); ; {
		answer, err := s.step(ctx, "password", map[string]string{"username": p.Name, "password": p.Password})
		if refused := (*Error)(nil); !errors.As(err, &refused) || refused.Status != http.StatusTooManyRequests || time.Now().After(end) {
			return answer, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// withCode sends a code that the app has not shown yet.
func (p *Person) withCode(ctx context.Context, s *Session, step string) (*httpauth.SignInStep, error) {
	seed, err := totp.DecodeSeed(p.Seed)
	if err != nil {
		return nil, err
	}
	// meshi takes the code after this one too, for a clock that is not right.
	for at := totp.StepAt(time.Now()); p.Used > at; at = totp.StepAt(time.Now()) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	p.Used = max(p.Used+1, totp.StepAt(time.Now()))
	return s.step(ctx, step, map[string]string{"code": totp.CodeAt(seed, p.Used)})
}

// Terminal opens the WebSocket of a terminal, with its path in the API, as the page
// does, and says nothing there. It returns what meshi says of that.
func (s *Session) Terminal(ctx context.Context, path string) (string, error) {
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(s.URL, "http")+path, &websocket.DialOptions{
		HTTPClient: s.client, HTTPHeader: http.Header{"Origin": {s.URL}},
	})
	if err != nil {
		return "", err
	}
	defer func() { _ = ws.CloseNow() }()
	_, message, err := ws.Read(ctx)
	return string(message), err
}

func (s *Session) step(ctx context.Context, step string, body any) (*httpauth.SignInStep, error) {
	var out httpauth.SignInStep
	err := s.Do(ctx, http.MethodPost, "/api/v1/auth/login/"+step, body, &out)
	return &out, err
}

// Do sends a request to the API as the browser does, and reads the answer into
// out unless that is nil. An answer of 400 and above is an *Error.
func (s *Session) Do(ctx context.Context, method, path string, body, out any) error {
	var content io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		content = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.URL+path, content)
	if err != nil {
		return err
	}
	req.Header.Set("X-Meshi-CSRF", "1")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.page != "" {
		req.Header.Set(httpauth.PageHeader, s.page)
	}
	res, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if v := res.Header.Get(httpauth.PageHeader); v != "" {
		s.page = v
	}
	if res.StatusCode >= http.StatusBadRequest {
		return &Error{Status: res.StatusCode, Body: strings.TrimSpace(string(b))}
	}
	if out == nil || len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, out)
}
