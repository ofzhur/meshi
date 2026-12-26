// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authtest

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/httpauth"
	"github.com/ofzhur/meshi/internal/auth/session"
)

// browser is a person's browser: cookies for 127.0.0.1 (every replica
// and publicURL, since cookies ignore the port), no redirects followed,
// the CSRF header on every request but a GET, as the UI sends it.
type browser struct {
	in   *installation
	t    *testing.T
	name string
	jar  *cookiejar.Jar
	c    *http.Client

	// page is the value of the page beside the cookies
	// (httpauth.PageHeader), which the UI keeps for its tab.
	mu   sync.Mutex
	page string
	// factor is the ticket of a second factor (httpauth.FactorHeader),
	// which the UI keeps in the page's memory.
	factor string
}

// factorTicket is the ticket that the browser's page has.
func (b *browser) factorTicket() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.factor
}

// setFactor gives the browser's page a ticket ("" for none).
func (b *browser) setFactor(ticket string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.factor = ticket
}

// pageValue is the value that the browser's page has.
func (b *browser) pageValue() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.page
}

// browser opens a new browser.
func (in *installation) browser(name string) *browser {
	jar, err := cookiejar.New(nil)
	if err != nil {
		in.t.Fatal(err)
	}
	return &browser{in: in, t: in.t, name: name, jar: jar, c: &http.Client{
		Timeout:       time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// call is one request.
type call struct {
	method string
	// path is a path on the replica, or an absolute URL.
	path string
	// body is sent as JSON when not nil.
	body any
	// header are more headers.
	header map[string]string
	// noCSRF leaves the CSRF header out.
	noCSRF bool
	// only, when set, are the only cookies sent (by name): a cross-site
	// navigation carries the Lax login cookie, not the session cookie.
	only []string
	// oneTime marks an answer that shows a secret once (a temporary
	// password, a TOTP secret, recovery codes): the leak check skips its
	// secret fields.
	oneTime bool
}

// answer is meshi's answer.
type answer struct {
	in   *installation
	what string
	code int
	loc  string
	body string
	hdr  http.Header
}

// String is the answer for messages, secrets masked.
func (a *answer) String() string {
	return a.in.mask(fmt.Sprintf("%s: %d %s", a.what, a.code, a.body))
}

// apiError is the error of an answer: its code and reason.
func (a *answer) apiError() (code, reason string) {
	var e struct {
		Error struct{ Code, Reason string }
	}
	_ = json.Unmarshal([]byte(a.body), &e)
	return e.Error.Code, e.Error.Reason
}

// decode decodes the answer's JSON into v.
func (a *answer) decode(t testing.TB, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(a.body), v); err != nil {
		t.Fatalf("%s: decoding %q: %v", a.what, a.body, err)
	}
}

// oneTimeFields are the fields of the answers that show a secret once.
var oneTimeFields = []string{"temporaryPassword", "recoveryCodes", "secret", "otpauthURI", "newAppTicket"}

// scrubbed is body without its one-time fields.
func scrubbed(body string) string {
	var m map[string]any
	if json.Unmarshal([]byte(body), &m) != nil {
		return body
	}
	for _, f := range oneTimeFields {
		delete(m, f)
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// ticketPaths are the requests whose answer may carry a ticket of a second
// factor: a sign-in in which a code of the app was part, a new app, and the
// code that a signed-in person types again.
var ticketPaths = []string{
	"/api/v1/auth/login/mfa", "/api/v1/auth/login/mfa-enrollment/confirm", "/api/v1/auth/login/password-change",
	"/api/v1/session/mfa/totp/confirm", "/api/v1/session/factor",
}

// ticketOf is the ticket in the answer body of a request to path ("" for
// none).
func ticketOf(path string, body []byte) string {
	if !slices.Contains(ticketPaths, path) {
		return ""
	}
	var m struct {
		Ticket string
		Factor struct{ Ticket string }
	}
	_ = json.Unmarshal(body, &m)
	return cmp.Or(m.Ticket, m.Factor.Ticket)
}

// withoutTicket is body without the ticket that an answer of path may carry:
// the leak check finds one in any other answer.
func withoutTicket(path, body string) string {
	if t := ticketOf(path, []byte(body)); t != "" {
		return strings.ReplaceAll(body, t, "(a ticket)")
	}
	return body
}

// do sends c to r (nil: c.path is absolute) and records the answer.
func (b *browser) do(r *replica, c call) *answer {
	b.t.Helper()
	target := c.path
	if !strings.HasPrefix(target, "http") {
		target = r.api + target
	}
	var rd io.Reader
	if c.body != nil {
		data, err := json.Marshal(c.body)
		if err != nil {
			b.t.Fatal(err)
		}
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequest(c.method, target, rd)
	if err != nil {
		b.t.Fatal(err)
	}
	if c.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.method != http.MethodGet && !c.noCSRF {
		req.Header.Set(apiserver.CSRFHeader, "1")
	}
	if v := b.pageValue(); v != "" {
		req.Header.Set(httpauth.PageHeader, v)
	}
	if v := b.factorTicket(); v != "" {
		req.Header.Set(httpauth.FactorHeader, v)
	}
	for k, v := range c.header {
		req.Header.Set(k, v)
	}
	for _, ck := range b.jar.Cookies(req.URL) {
		if c.only == nil || slices.Contains(c.only, ck.Name) {
			req.AddCookie(ck)
		}
	}
	// Errors, not fatal: requests are sent from goroutines too.
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Errorf("%s %s: %v", c.method, req.URL.Path, err)
		return &answer{in: b.in, what: c.method + " " + req.URL.Path}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Errorf("%s %s: %v", c.method, req.URL.Path, err)
	}
	for _, ck := range resp.Cookies() {
		b.in.secret("cookie "+ck.Name, ck.Value)
		if ck.Name == session.SessionCookie {
			if i := strings.LastIndexByte(ck.Value, '.'); i > 0 {
				b.in.secret("secret of a session cookie", ck.Value[i+1:])
			}
		}
	}
	b.jar.SetCookies(req.URL, resp.Cookies())
	if v := resp.Header.Get(httpauth.PageHeader); v != "" {
		b.in.secret("value of a page", v)
		b.mu.Lock()
		b.page = v
		b.mu.Unlock()
	}
	if t := ticketOf(req.URL.Path, data); t != "" {
		b.in.secret("ticket of a second factor", t)
		b.setFactor(t)
	}
	where := "on publicURL"
	if r != nil {
		where = "on replica " + r.name
	}
	a := &answer{
		in:   b.in,
		what: fmt.Sprintf("%s %s %s (%s)", c.method, req.URL.Path, where, b.name),
		code: resp.StatusCode, loc: resp.Header.Get("Location"), body: string(data), hdr: resp.Header,
	}
	body := a.body
	if c.oneTime {
		body = scrubbed(body)
	}
	body = withoutTicket(req.URL.Path, body)
	b.in.record(a.what + " " + body)
	return a
}

// get is a GET of path on r.
func (b *browser) get(r *replica, path string) *answer {
	b.t.Helper()
	return b.do(r, call{method: http.MethodGet, path: path})
}

// post is a POST of body to path on r.
func (b *browser) post(r *replica, path string, body any) *answer {
	b.t.Helper()
	return b.do(r, call{method: http.MethodPost, path: path, body: body})
}

// cookie is the value of the browser's cookie name ("" for none).
func (b *browser) cookie(name string) string {
	u, _ := url.Parse(b.in.publicURL)
	for _, c := range b.jar.Cookies(u) {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

// setCookie sets a cookie as a forger would.
func (b *browser) setCookie(name, value string) {
	u, _ := url.Parse(b.in.publicURL)
	b.jar.SetCookies(u, []*http.Cookie{{Name: name, Value: value, Path: "/"}})
}

// sessionName is the name of the browser's session, from its cookie.
func (b *browser) sessionName() string {
	b.t.Helper()
	c, err := session.ParseCookie(b.cookie(session.SessionCookie))
	if err != nil {
		b.t.Fatalf("%s has no session cookie", b.name)
	}
	return c.Name
}

// sessionView is GET /api/v1/session.
type sessionView struct {
	Principal struct {
		Name, Kind, User, Method, Provider string
		Groups                             []string
		MFA                                bool
	}
	Session *struct {
		Name, User                string
		CreatedAt, LastActivityAt time.Time
	}
	Permissions map[string][]string
	Roles       []struct {
		Role       string
		Namespaces []string
	}
}

// hasRole says whether the session holds role somewhere.
func (s *sessionView) hasRole(role string) bool {
	for _, r := range s.Roles {
		if r.Role == role {
			return true
		}
	}
	return false
}

// mustURL parses s.
func mustURL(t testing.TB, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// can says whether the session holds permission in namespace ns.
func (s *sessionView) can(permission, ns string) bool {
	return slices.Contains(s.Permissions[ns], permission) || slices.Contains(s.Permissions["*"], permission)
}

// session is GET /api/v1/session on r, which must answer 200.
func (b *browser) session(r *replica) *sessionView {
	b.t.Helper()
	a := b.get(r, "/api/v1/session")
	if a.code != http.StatusOK {
		b.t.Fatalf("%v", a)
	}
	var s sessionView
	a.decode(b.t, &s)
	if s.Session == nil {
		b.t.Fatalf("%s: no session: %s", a.what, a.body)
	}
	return &s
}

// works checks that the browser's session holds on r.
func (b *browser) works(r *replica) error {
	a := b.get(r, "/api/v1/session")
	if a.code != http.StatusOK {
		return fmt.Errorf("%v", a)
	}
	return nil
}

// ended checks that r answers the browser's session with 401
// session_ended and reason (any for "").
func (b *browser) ended(r *replica, reason string) error {
	a := b.get(r, "/api/v1/session")
	code, why := a.apiError()
	if a.code != http.StatusUnauthorized || code != "session_ended" || (reason != "" && why != reason) {
		return fmt.Errorf("want 401 session_ended %s, got %v", reason, a)
	}
	return nil
}

// refused checks that r answers the browser's session with 401 and the
// error code.
func (b *browser) refused(r *replica, code string) error {
	a := b.get(r, "/api/v1/session")
	if c, _ := a.apiError(); a.code != http.StatusUnauthorized || c != code {
		return fmt.Errorf("want 401 %s, got %v", code, a)
	}
	return nil
}

// bearer sends a request with a shared token.
func (in *installation) bearer(r *replica, token, method, path string, body any) *answer {
	in.t.Helper()
	return in.browser("bearer").do(r, call{method: method, path: path, body: body, header: map[string]string{"Authorization": "Bearer " + token}})
}

// expect fails the test unless the answer has status code.
func expect(t testing.TB, a *answer, code int) *answer {
	t.Helper()
	if a.code != code {
		t.Fatalf("want %d: %v", code, a)
	}
	return a
}

// expectError fails the test unless the answer has the status and the
// error code (and reason, when not "").
func expectError(t testing.TB, a *answer, status int, code, reason string) {
	t.Helper()
	c, why := a.apiError()
	if a.code != status || c != code || (reason != "" && why != reason) {
		t.Errorf("want %d %s %s: %v", status, code, reason, a)
	}
}
