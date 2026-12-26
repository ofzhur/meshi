// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
)

// maxHostInMessage is how much of a refused Host header the 421 answer
// repeats.
const maxHostInMessage = 100

// hostCheck answers 421 misdirected_host to requests for a host meshi does
// not serve: a defence against DNS rebinding, where a page on another site
// reaches meshi through a name of its own, and against links and caches
// built from a forged Host. The allowed hosts are those of --allowed-hosts
// and, while that flag lists at least one, the host of publicURL and
// auth.yaml's allowedHosts. An empty flag turns the check off, whatever
// auth.yaml says. /healthz and /readyz are not checked: the kubelet asks
// for them by the pod's address.
type hostCheck struct {
	flag   map[string]bool
	config atomic.Pointer[map[string]bool]
	log    logr.Logger
	// warnedOff says the WARNING about a publicURL without the check was
	// logged.
	warnedOff atomic.Bool
}

// newHostCheck makes the check with the hosts of --allowed-hosts. With
// none, it logs one line that the check is off: a WARNING when publicURL
// is set, since sessions then rely on the host.
func newHostCheck(hosts []string, publicURL string, log logr.Logger) (*hostCheck, error) {
	names, err := ParseAllowedHosts(hosts)
	if err != nil {
		return nil, err
	}
	c := &hostCheck{flag: map[string]bool{}, log: log}
	for _, n := range names {
		c.flag[n] = true
	}
	c.config.Store(&map[string]bool{})
	if !c.enabled() {
		if publicURL != "" {
			c.warnedOff.Store(true)
			log.Info("WARNING: the Host header check is off (--allowed-hosts is empty) while publicURL is set; set --allowed-hosts to the names meshi is reached by")
		} else {
			log.Info("the Host header check is off (--allowed-hosts is empty)")
		}
	}
	return c, nil
}

// enabled says whether the check is on: --allowed-hosts lists a host.
func (c *hostCheck) enabled() bool { return len(c.flag) > 0 }

// setConfigHosts sets the hosts auth.yaml adds: the host of publicURL, with
// an http one every name of this machine (config.LoopbackNames), and
// allowedHosts. They count only while --allowed-hosts lists a host. A
// value that is no host is left out (auth.yaml's loader refuses them
// first).
func (c *hostCheck) setConfigHosts(publicURL string, hosts []string) {
	m := map[string]bool{}
	if publicURL != "" {
		if u, err := url.Parse(publicURL); err == nil && u.Host != "" {
			if h := normalizeHost(u.Host); h != "" {
				m[h] = true
			}
		}
	}
	for _, h := range slices.Concat(config.LoopbackNames(publicURL), hosts) {
		if n, err := parseAllowedHost(h); err == nil {
			m[n] = true
		}
	}
	c.config.Store(&m)
	if !c.enabled() && publicURL != "" && c.warnedOff.CompareAndSwap(false, true) {
		c.log.Info("WARNING: the Host header check is off (--allowed-hosts is empty) while publicURL is set; set --allowed-hosts to the names meshi is reached by")
	}
}

// allowed says whether a Host header (with a port or not) names a host
// meshi serves. Always true while the check is off.
func (c *hostCheck) allowed(host string) bool {
	if !c.enabled() {
		return true
	}
	h := normalizeHost(host)
	if h == "" {
		return false
	}
	return c.flag[h] || (*c.config.Load())[h]
}

// wrap refuses requests for other hosts with 421.
func (c *hostCheck) wrap(next http.Handler) http.Handler {
	if !c.enabled() {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" || c.allowed(r.Host) {
			next.ServeHTTP(w, r)
			return
		}
		c.log.V(1).Info("request for a host meshi does not serve refused", "method", r.Method, "path", r.URL.Path, "remote", r.RemoteAddr)
		host := r.Host
		if len(host) > maxHostInMessage {
			host = host[:maxHostInMessage] + "..."
		}
		writeError(w, newError(http.StatusMisdirectedRequest, authz.CodeMisdirectedHost, "meshi does not serve the host %q; use one of the names in --allowed-hosts", host))
	})
}

// normalizeHost turns a Host header into the form the allowlist holds:
// without the port, in lower case, without a trailing dot, IPv6 without
// brackets, IP addresses in canonical form. "" for an empty host.
func normalizeHost(host string) string {
	h := strings.TrimSpace(host)
	switch {
	case strings.HasPrefix(h, "["):
		if end := strings.IndexByte(h, ']'); end > 0 {
			h = h[1:end]
		} else {
			h = h[1:]
		}
	case strings.Count(h, ":") == 1:
		h = h[:strings.IndexByte(h, ':')]
	}
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if a, err := netip.ParseAddr(h); err == nil {
		return a.Unmap().WithZone("").String()
	}
	return h
}

// parseAllowedHost reads one entry of --allowed-hosts or allowedHosts: a
// host name or an IP address (IPv6 with or without brackets), without
// scheme, port or path.
func parseAllowedHost(h string) (string, error) {
	h = strings.TrimSpace(h)
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	if a, err := netip.ParseAddr(h); err == nil && a.Zone() == "" {
		return a.Unmap().String(), nil
	}
	n := strings.ToLower(strings.TrimSuffix(h, "."))
	if n == "" || len(validation.IsDNS1123Subdomain(n)) > 0 {
		return "", fmt.Errorf("allowed host %q is not a host name or an IP address (no scheme, port or path)", h)
	}
	return n, nil
}

// ParseAllowedHosts reads the hosts of --allowed-hosts: host names and IP
// addresses, without scheme, port or path. Empty entries are left out;
// names come back in lower case and addresses in canonical form.
func ParseAllowedHosts(hosts []string) ([]string, error) {
	var out []string
	for _, h := range hosts {
		if strings.TrimSpace(h) == "" {
			continue
		}
		n, err := parseAllowedHost(h)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}
