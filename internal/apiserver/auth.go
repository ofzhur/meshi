// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/token"
)

// Auth modes.
const (
	// AuthModeToken authenticates every request: shared bearer tokens,
	// and sign-in sessions when Options.Authenticator takes them.
	AuthModeToken = "token"
	// AuthModeNone takes every request for an admin's; only behind an
	// authenticating proxy.
	AuthModeNone = "none"
)

// maxProxyUserLength is the longest name the proxy user header may give.
const maxProxyUserLength = 256

// authenticate finds who sent r and what they hold, and returns r with
// the principal in its context. In auth mode token the authenticator
// decides (a shared bearer token, or a session through
// Options.Authenticator); its error is the answer: 401, 429 or 503. In
// auth mode none every request is admin's: anonymous, or proxy:<name>
// when a trusted proxy names the person in the proxy user header. The
// request's RequestInfo learns the principal, so the request log names
// it.
func (s *Server) authenticate(r *http.Request) (*authz.Principal, *http.Request, error) {
	var p *authz.Principal
	if s.opts.AuthMode == AuthModeNone {
		p = s.proxyPrincipal(r)
	} else {
		var err error
		if p, err = s.authn.Authenticate(r); err != nil {
			return nil, r, err
		}
		if p == nil {
			return nil, r, authz.ErrNoCredentials
		}
	}
	p.SetGrants(s.grantsOf(p))
	if info := RequestInfoFrom(r.Context()); info != nil {
		info.SetPrincipal(p)
	}
	return p, r.WithContext(authz.WithPrincipal(r.Context(), p)), nil
}

// grantsOf computes what p holds now. Grants are computed again for
// every request (and before every event of a stream), so a changed
// binding applies at once.
func (s *Server) grantsOf(p *authz.Principal) authz.Grants {
	switch {
	case s.opts.AuthMode == AuthModeNone:
		return authz.FixedGrants(authz.RoleAdmin)
	case s.opts.Authorizer != nil:
		return s.opts.Authorizer.Grants(p)
	case p.Kind == authz.KindToken && (p.TokenRole == authz.RoleAdmin || p.TokenRole == authz.RoleViewer):
		return authz.FixedGrants(p.TokenRole)
	}
	return authz.Grants{}
}

// proxyPrincipal is the principal of a request in auth mode none:
// proxy:<name> when the request comes from a trusted proxy that names the
// person in the proxy user header, else anonymous. The name is for the
// audit and requestedBy only: every request is admin's either way.
func (s *Server) proxyPrincipal(r *http.Request) *authz.Principal {
	if s.proxyHeader != "" && s.fromTrustedProxy(r) {
		if name, ok := proxyUserName(r.Header.Values(s.proxyHeader)); ok {
			return &authz.Principal{Name: authz.ProxyName(name), Kind: authz.KindProxy, Method: authz.MethodProxy, DisplayName: name}
		}
	}
	return &authz.Principal{Name: authz.NameAnonymous, Kind: authz.KindAnonymous, Method: authz.MethodNone}
}

// fromTrustedProxy says whether r's connection comes from a trusted
// proxy (--trusted-proxies or auth.yaml's trustedProxies).
func (s *Server) fromTrustedProxy(r *http.Request) bool {
	peer := token.PeerAddress(r.RemoteAddr)
	if info := RequestInfoFrom(r.Context()); info != nil {
		peer = info.Peer
	}
	a, err := netip.ParseAddr(peer)
	return err == nil && isTrusted(a, s.reqInfo.trusted())
}

// proxyUserName reads the proxy user header: one value, after trimming
// at most 256 bytes of UTF-8 without control characters. Anything else
// names nobody.
func proxyUserName(values []string) (string, bool) {
	if len(values) != 1 {
		return "", false
	}
	name := strings.TrimSpace(values[0])
	if name == "" || len(name) > maxProxyUserLength || !utf8.ValidString(name) {
		return "", false
	}
	for _, c := range name {
		if unicode.IsControl(c) {
			return "", false
		}
	}
	return name, true
}

// validHeaderName says whether s is an HTTP header field name (a token
// of RFC 9110).
func validHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", c):
		default:
			return false
		}
	}
	return true
}

// checkRoute checks a route's permission for the request's principal p:
// nothing for public and authenticated routes; in the namespace of the
// path for routes with one; in at least one namespace for the others
// (lists, whose handlers keep to the readable namespaces, and the
// access permissions, which apply to all namespaces only).
func (s *Server) checkRoute(r *http.Request, p *authz.Principal, perm authz.Permission) error {
	if perm == authz.Public || perm == authz.Authenticated {
		return nil
	}
	if ns := r.PathValue("namespace"); ns != "" {
		return s.requireIn(p, perm, ns, notFoundAt(r, ns))
	}
	if all, names := p.Namespaces(perm); all || len(names) > 0 {
		return nil
	}
	ae := newError(http.StatusForbidden, CodeForbidden, "%s %s needs the permission %s", r.Method, r.URL.Path, perm)
	ae.Permission = string(perm)
	ae.denial = &denial{permission: perm}
	return ae
}

// require checks that the request's principal holds perm in namespace ns
// ("" or "*": in all namespaces), for what a route's permission does not
// cover: a host action with force, an account's namespace in the body. A
// principal that cannot read ns gets a 404, as if nothing were there;
// one that can read it gets a 403 with the permission and the namespace.
func (s *Server) require(r *http.Request, perm authz.Permission, ns string) error {
	p, _ := authz.FromContext(r.Context())
	return s.requireIn(p, perm, ns, errNotFound("namespace %s not found", ns))
}

// requireIn is require with the 404 to answer when p cannot read ns.
func (s *Server) requireIn(p *authz.Principal, perm authz.Permission, ns string, notFound *apiError) error {
	if p.Can(perm, ns) {
		return nil
	}
	d := &denial{permission: perm, namespace: ns}
	if ns != "" && ns != authz.AllNamespaces && !p.Can(authz.InventoryRead, ns) {
		hidden := *notFound
		hidden.denial = d
		return &hidden
	}
	where := "namespace " + ns
	if ns == "" || ns == authz.AllNamespaces {
		where, ns = "all namespaces", authz.AllNamespaces
	}
	ae := newError(http.StatusForbidden, CodeForbidden, "%s does not hold the permission %s in %s", principalName(p), perm, where)
	ae.Permission, ae.Namespace = string(perm), ns
	ae.denial = d
	return ae
}

// notFoundAt is the 404 of a path whose namespace the principal cannot
// read: the same answer the handler gives when nothing is there.
func notFoundAt(r *http.Request, ns string) *apiError {
	name := r.PathValue("name")
	switch {
	case name != "" && strings.HasPrefix(r.URL.Path, "/api/v1/hosts/"):
		return errNotFound("%s not found", hostRef(ns, name))
	case name != "" && strings.HasPrefix(r.URL.Path, "/api/v1/accounts/"):
		return errNotFound("%s not found", accountRef(ns, name))
	case name != "" && strings.HasPrefix(r.URL.Path, "/api/v1/osprofiles/"):
		return errNotFound("%s not found", osProfileRef(ns, name))
	}
	return errNotFound("namespace %s not found", ns)
}

func principalName(p *authz.Principal) string {
	if p == nil {
		return authz.NameAnonymous
	}
	return p.Name
}

// answer answers a handler's error: logged when it is the server's
// fault, recorded as access.denied when it refuses a permission. A 503
// auth_unavailable answers every request while the keyring or the cache
// cannot be read, and the keyring logs why: its line comes at most once a
// minute, with the count of the ones held back.
func (s *Server) answer(w http.ResponseWriter, r *http.Request, err error) {
	ae := asAPIError(err)
	switch {
	case ae.Status < http.StatusInternalServerError:
	case ae.Code == authz.CodeAuthUnavailable:
		if ok, skipped := s.unavailableLog.Allow(s.now()); ok {
			s.opts.Log.Error(err, "API request failed", "method", r.Method, "path", r.URL.Path, "requestID", requestID(r), "skipped", skipped)
		}
	default:
		s.opts.Log.Error(err, "API request failed", "method", r.Method, "path", r.URL.Path, "requestID", requestID(r))
	}
	if ae.denial != nil || ae.Status == http.StatusForbidden {
		s.recordDenied(r, ae)
	}
	writeError(w, ae)
}

// recordDenied records access.denied for a refused permission.
func (s *Server) recordDenied(r *http.Request, ae *apiError) {
	perm, ns := ae.Permission, ae.Namespace
	if ae.denial != nil {
		perm, ns = string(ae.denial.permission), ae.denial.namespace
	}
	p, _ := authz.FromContext(r.Context())
	o := RequestOrigin(r)
	details := map[string]string{"method": r.Method, "path": r.URL.Path, "status": strconv.Itoa(ae.Status)}
	if perm != "" {
		details["permission"] = perm
	}
	if ns != "" {
		details["namespace"] = ns
	}
	s.recorder.Record(r.Context(), audit.Event{
		Time:      s.now(),
		Event:     audit.AccessDenied,
		Outcome:   audit.Failure,
		Actor:     audit.ActorOf(p),
		Source:    o.Source(),
		RequestID: o.RequestID,
		Target:    targetOf(r),
		Reason:    ae.Code,
		Details:   details,
	})
}

// recordCSRFDenied records access.denied for an unsafe request the CSRF
// guard refused (code forbidden for another origin, csrf_header_missing
// without X-Meshi-CSRF): per source address, the first
// audit.DefaultAggregateLimit a minute one by one, then their count. The
// guard runs before authentication, so the actor is the principal only
// when an earlier step found one, and anonymous otherwise.
func (s *Server) recordCSRFDenied(r *http.Request, code string) {
	p, _ := authz.FromContext(r.Context())
	o := RequestOrigin(r)
	s.csrfDenials.Record(r.Context(), o.Address, audit.Event{
		Time:      s.now(),
		Event:     audit.AccessDenied,
		Outcome:   audit.Failure,
		Actor:     audit.ActorOf(p),
		Source:    o.Source(),
		RequestID: o.RequestID,
		Target:    targetOf(r),
		Reason:    code,
		Details:   map[string]string{"method": r.Method, "path": r.URL.Path, "status": strconv.Itoa(http.StatusForbidden)},
	})
}

// recordRequest records api.write for every write to accounts, hosts and
// OS profiles by a principal, whatever its outcome, and, with auth.yaml's
// audit.reads, api.read for every read. reason is the reason a person
// gave (an archive's); a failed request has its error's code instead.
// details are what the handler adds to the event's own (a host action's
// action, force and params).
func (s *Server) recordRequest(r *http.Request, p *authz.Principal, start time.Time, status int, reason string, details map[string]string, err error) {
	event := audit.APIWrite
	if safeMethod(r.Method) {
		if !s.site.Load().auditReads {
			return
		}
		event = audit.APIRead
	}
	if status == 0 {
		status = http.StatusOK
	}
	e := audit.Event{
		Time:      start,
		Event:     event,
		Outcome:   audit.Success,
		Actor:     audit.ActorOf(p),
		Source:    RequestOrigin(r).Source(),
		RequestID: requestID(r),
		Target:    targetOf(r),
		Reason:    reason,
		Details:   map[string]string{},
	}
	for k, v := range details {
		e.Details[k] = v
	}
	e.Details["method"], e.Details["path"], e.Details["status"] = r.Method, r.URL.Path, strconv.Itoa(status)
	if status >= http.StatusBadRequest {
		e.Reason = ""
		e.Outcome = audit.Failure
		if err != nil {
			e.Reason = asAPIError(err).Code
		}
	}
	s.recorder.Record(r.Context(), e)
}

// targetOf is the object a request to the inventory API is about: the
// account, host or OS profile of its path (without a name for a new
// one); nil for other paths.
func targetOf(r *http.Request) *audit.Target {
	var kind string
	switch p := r.URL.Path; {
	case p == "/api/v1/accounts" || strings.HasPrefix(p, "/api/v1/accounts/"):
		kind = "MeshiAccount"
	case p == "/api/v1/hosts" || strings.HasPrefix(p, "/api/v1/hosts/"):
		kind = "MeshiHost"
	case p == "/api/v1/osprofiles" || strings.HasPrefix(p, "/api/v1/osprofiles/"):
		kind = "MeshiOSProfile"
	default:
		return nil
	}
	return &audit.Target{Kind: kind, Namespace: r.PathValue("namespace"), Name: r.PathValue("name")}
}

// requestID is the ID requestInfo gave r; "" for a request it did not
// see.
func requestID(r *http.Request) string {
	if info := RequestInfoFrom(r.Context()); info != nil {
		return info.ID
	}
	return ""
}
