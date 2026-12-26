// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/session"
)

// stepMaxAge and loginMaxAge are the Max-Age of the step and login
// cookies, in seconds: the time Open allows them.
const (
	loginMaxAge = int(session.SealedMaxAge / time.Second)
	stepMaxAge  = loginMaxAge
)

// SecurePublicURL says whether publicURL is https: meshi's cookies then
// carry the __Host- prefix and Secure. With an http loopback publicURL
// (the dev server, a port-forward) they carry neither: Chrome refuses
// __Host- cookies over http://localhost, and Safari may refuse Secure
// ones there.
func SecurePublicURL(publicURL string) bool {
	u, err := url.Parse(publicURL)
	return err == nil && strings.EqualFold(u.Scheme, "https")
}

// CookieName is the name of the cookie base (session.SessionCookie,
// session.LoginCookie or session.StepCookie) with the publicURL of c:
// "__Host-meshi-session", or "meshi-session" with an http publicURL.
// local.StepCookie takes the step cookie's name from it:
//
//	local.StepCookie(store.Sealer(), func() string {
//		return httpauth.CookieName(session.StepCookie, current())
//	})
func CookieName(base string, c *config.Config) string {
	return session.CookieName(base, c != nil && SecurePublicURL(c.File.PublicURL))
}

// StepCookieName is the step cookie's name with auth.yaml now, for
// local.StepCookie.
func (s *Service) StepCookieName() string { return CookieName(session.StepCookie, s.config()) }

// newCookie is one of meshi's cookies: HttpOnly, Path=/, no Domain, and
// Secure with an https publicURL. maxAge 0 sends no Max-Age (the cookie
// ends with the browser); negative expires it at once.
func newCookie(c *config.Config, base, value string, sameSite http.SameSite, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     CookieName(base, c),
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   SecurePublicURL(c.File.PublicURL),
		SameSite: sameSite,
		MaxAge:   maxAge,
	}
}

// setSessionCookie sets the session cookie: SameSite=Strict, without
// Max-Age (the server decides how long the session lasts).
func setSessionCookie(w http.ResponseWriter, c *config.Config, value string) {
	http.SetCookie(w, newCookie(c, session.SessionCookie, value, http.SameSiteStrictMode, 0))
	noStore(w)
}

// setLoginCookie sets the login cookie of a provider sign-in:
// SameSite=Lax, because the provider's redirect back is a cross-site
// navigation.
func setLoginCookie(w http.ResponseWriter, c *config.Config, value string) {
	http.SetCookie(w, newCookie(c, session.LoginCookie, value, http.SameSiteLaxMode, loginMaxAge))
	noStore(w)
}

// setStepCookie sets the step cookie of a local sign-in or a TOTP
// enrolment: SameSite=Strict.
func setStepCookie(w http.ResponseWriter, c *config.Config, value string) {
	http.SetCookie(w, newCookie(c, session.StepCookie, value, http.SameSiteStrictMode, stepMaxAge))
	noStore(w)
}

// clearCookie overwrites a cookie with an expired one. meshi sends no
// Clear-Site-Data: it would clear the cookies of other applications on
// the site too.
func clearCookie(w http.ResponseWriter, c *config.Config, base string) {
	sameSite := http.SameSiteStrictMode
	if base == session.LoginCookie {
		sameSite = http.SameSiteLaxMode
	}
	http.SetCookie(w, newCookie(c, base, "", sameSite, -1))
	noStore(w)
}

// cookieValue is the value of the request's cookie base; "" without one.
func cookieValue(r *http.Request, c *config.Config, base string) string {
	ck, err := r.Cookie(CookieName(base, c))
	if err != nil {
		return ""
	}
	return ck.Value
}

// noStore keeps an answer that sets a cookie or carries a secret out of
// caches.
func noStore(w http.ResponseWriter) { w.Header().Set("Cache-Control", "no-store") }

// publicHost is the host of publicURL, normalised; "" without one.
func publicHost(c *config.Config) string {
	if c == nil || c.File.PublicURL == "" {
		return ""
	}
	u, err := url.Parse(c.File.PublicURL)
	if err != nil {
		return ""
	}
	return normalizeHost(u.Host)
}

// onPublicHost says whether r is for publicURL's host, ports aside as
// cookies ignore them: sessions are served there only.
func onPublicHost(r *http.Request, c *config.Config) bool {
	h := publicHost(c)
	return h != "" && normalizeHost(r.Host) == h
}

// sessionsHere says whether sign-in sessions are on and r is for
// publicURL's host, or for another name of the same place.
func sessionsHere(r *http.Request, c *config.Config) bool {
	return c.SessionsEnabled() && (onPublicHost(r, c) || onOtherName(r, c))
}

// tokenSessionsHere says whether a shared token typed into the page becomes a
// session on r: at publicURL's own host only. Its cookie needs no page value
// (PageHeader), and a browser sends it to every program on that host name. At
// the other names the page keeps the token for its tab, as at every address
// without sessions.
func tokenSessionsHere(r *http.Request, c *config.Config) bool {
	return c.SessionsEnabled() && onPublicHost(r, c)
}

// onOtherName says whether r is for another name of an http publicURL, which
// is of this machine: localhost, 127.0.0.1 and [::1] with publicURL's port are
// one place. The browser keeps the cookies of each apart, so a person signs in
// at each. A sign-in with an identity provider starts at publicURL's own name:
// the provider knows one address to come back to.
//
// The settings that meshi has built in take every port. Nobody has written
// their publicURL: it has the port that meshi listens on, and a tunnel, or a
// container's port that is published as another one, leads there too.
func onOtherName(r *http.Request, c *config.Config) bool {
	names := config.LoopbackNames(c.File.PublicURL)
	if !slices.Contains(names, normalizeHost(r.Host)) {
		return false
	}
	if c.BuiltIn {
		return true
	}
	u, err := url.Parse(c.File.PublicURL)
	return err == nil && httpPort(r.Host) == httpPort(u.Host)
}

// httpPort is the port of a Host header or a URL's host over http.
func httpPort(host string) string {
	if _, p, err := net.SplitHostPort(strings.TrimSpace(host)); err == nil && p != "" {
		return p
	}
	return "80"
}

// normalizeHost is a Host header's or URL's host without port, brackets
// or trailing dot, in lower case, an IP address in its canonical form, as
// the API server's Host check compares them.
func normalizeHost(host string) string {
	h := strings.TrimSpace(host)
	if hp, _, err := net.SplitHostPort(h); err == nil {
		h = hp
	} else if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if a, err := netip.ParseAddr(h); err == nil {
		return a.Unmap().WithZone("").String()
	}
	return h
}

// publicURLOf is publicURL without a trailing slash, to put paths after.
func publicURLOf(c *config.Config) string { return strings.TrimSuffix(c.File.PublicURL, "/") }
