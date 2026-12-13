// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/token"
)

// CSRFHeader is the header every unsafe request without a bearer token
// carries, with the value "1". A page on another origin cannot add it
// without a CORS preflight, and meshi answers none.
const CSRFHeader = "X-Meshi-CSRF"

// csrfGuard refuses unsafe requests (all methods but GET, HEAD and
// OPTIONS) a page on another origin may have sent, on every path, the
// sign-in and sign-out routes included:
//
//   - crossOrigin: http.CrossOriginProtection refuses requests whose
//     Sec-Fetch-Site is neither same-origin nor none (same-site too: a
//     sibling host name is another origin), and, without that header,
//     those whose Origin does not match the Host. Requests with neither
//     header (not a browser) pass. The origin of publicURL is trusted, so
//     a proxy that rewrites the Host does not break the UI's writes.
//   - csrfHeader: the request must carry X-Meshi-CSRF: 1, unless meshi is
//     in auth mode token and the request has an Authorization header (of
//     any scheme: such a request is a bearer token's or a 401, and its
//     cookies are not read). In auth mode none the header is required on
//     every unsafe request: the proxy in front may add Authorization to
//     every request, a browser's too.
//
// Each refusal is passed to denied, when set: the server records it as
// access.denied.
type csrfGuard struct {
	authMode string
	cop      atomic.Pointer[http.CrossOriginProtection]
	denied   func(r *http.Request, code string)
}

// newCSRFGuard makes the guard for an auth mode (AuthModeToken or
// AuthModeNone), trusting no origin but the request's own.
func newCSRFGuard(authMode string) *csrfGuard {
	g := &csrfGuard{authMode: authMode}
	g.cop.Store(http.NewCrossOriginProtection())
	return g
}

// setPublicURL trusts the origin of publicURL ("" trusts none), in place
// of the origin trusted before.
func (g *csrfGuard) setPublicURL(publicURL string) error {
	cop := http.NewCrossOriginProtection()
	if publicURL != "" {
		origin, err := originOf(publicURL)
		if err != nil {
			return err
		}
		if err := cop.AddTrustedOrigin(origin); err != nil {
			return fmt.Errorf("publicURL %q: %w", publicURL, err)
		}
	}
	g.cop.Store(cop)
	return nil
}

// originOf is the origin a browser sends for pages of publicURL:
// scheme://host[:port], in lower case, without the scheme's default port.
func originOf(publicURL string) (string, error) {
	u, err := url.Parse(publicURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", fmt.Errorf("publicURL %q is not an http or https URL", publicURL)
	}
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host, nil
}

// safeMethod says whether a method only reads: GET, HEAD and OPTIONS, as
// http.CrossOriginProtection takes them.
func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// crossOrigin refuses unsafe requests from another origin with 403.
func (g *csrfGuard) crossOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := g.cop.Load().Check(r); err != nil {
			g.refused(r, authz.CodeForbidden)
			writeError(w, errForbidden("%s %s from another site is refused", r.Method, r.URL.Path))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// csrfHeader refuses unsafe requests without X-Meshi-CSRF: 1 with 403
// csrf_header_missing.
func (g *csrfGuard) csrfHeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if safeMethod(r.Method) || strings.TrimSpace(r.Header.Get(CSRFHeader)) == "1" {
			next.ServeHTTP(w, r)
			return
		}
		if g.authMode != AuthModeNone && token.HasAuthorization(r) {
			next.ServeHTTP(w, r)
			return
		}
		msg := "%s %s needs the header " + CSRFHeader + ": 1"
		if g.authMode != AuthModeNone {
			msg = "%s %s without a bearer token needs the header " + CSRFHeader + ": 1"
		}
		g.refused(r, authz.CodeCSRFHeaderMissing)
		writeError(w, newError(http.StatusForbidden, authz.CodeCSRFHeaderMissing, msg, r.Method, r.URL.Path))
	})
}

// refused passes a refusal to denied.
func (g *csrfGuard) refused(r *http.Request, code string) {
	if g.denied != nil {
		g.denied(r, code)
	}
}

// wrap applies both checks: crossOrigin, then csrfHeader.
func (g *csrfGuard) wrap(next http.Handler) http.Handler {
	return g.crossOrigin(g.csrfHeader(next))
}
