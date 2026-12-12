// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package oidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/ofzhur/meshi/internal/auth/idp"
)

// discovery is what meshi reads of a discovery document (OpenID Connect
// Discovery 1.0, RFC 8414, RFC 9207).
type discovery struct {
	Issuer                string    `json:"issuer"`
	AuthorizationEndpoint string    `json:"authorization_endpoint"`
	TokenEndpoint         string    `json:"token_endpoint"`
	UserinfoEndpoint      string    `json:"userinfo_endpoint"`
	JWKSURI               string    `json:"jwks_uri"`
	EndSessionEndpoint    string    `json:"end_session_endpoint"`
	SigningAlgs           []string  `json:"id_token_signing_alg_values_supported"`
	CodeChallengeMethods  *[]string `json:"code_challenge_methods_supported"`
	ISSParameterSupported bool      `json:"authorization_response_iss_parameter_supported"`
	TokenAuthMethods      []string  `json:"token_endpoint_auth_methods_supported"`
}

// discover reads and checks the discovery document of issuer.
func discover(ctx context.Context, client *http.Client, issuer string) (*discovery, error) {
	where := strings.TrimSuffix(issuer, "/") + "/.well-known/openid-configuration"
	var d discovery
	if err := getJSON(ctx, client, where, "the discovery document", &d); err != nil {
		return nil, err
	}
	if d.Issuer != issuer {
		return nil, fmt.Errorf("the discovery document names the issuer %q, not %q (compared exactly)",
			idp.Clip(idp.Printable(d.Issuer), idp.MaxErrorDetail), issuer)
	}
	iu, err := url.Parse(issuer)
	if err != nil {
		return nil, fmt.Errorf("the issuer %q is not a URL", issuer)
	}
	for _, ep := range []struct {
		name, value string
		required    bool
	}{
		{"authorization_endpoint", d.AuthorizationEndpoint, true},
		{"token_endpoint", d.TokenEndpoint, true},
		{"jwks_uri", d.JWKSURI, true},
		{"userinfo_endpoint", d.UserinfoEndpoint, false},
		{"end_session_endpoint", d.EndSessionEndpoint, false},
	} {
		if ep.value == "" {
			if ep.required {
				return nil, fmt.Errorf("the discovery document has no %s", ep.name)
			}
			continue
		}
		if err := checkEndpoint(iu, ep.value); err != nil {
			return nil, fmt.Errorf("the discovery document's %s: %w", ep.name, err)
		}
	}
	if d.CodeChallengeMethods != nil && !slices.Contains(*d.CodeChallengeMethods, "S256") {
		return nil, fmt.Errorf("the discovery document lists code_challenge_methods_supported without S256 (%s): meshi sends PKCE S256 only",
			idp.Clip(strings.Join(*d.CodeChallengeMethods, ", "), idp.MaxErrorDetail))
	}
	return &d, nil
}

// checkEndpoint checks an endpoint of the discovery document: an
// absolute URL without user or fragment, https unless the issuer is
// plain http (on a loopback address, which auth.yaml allows).
func checkEndpoint(issuer *url.URL, raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return errors.New("not a URL")
	case !u.IsAbs() || u.Host == "":
		return errors.New("not an absolute URL")
	case u.User != nil:
		return errors.New("has a user name")
	case u.Fragment != "":
		return errors.New("has a fragment")
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && issuer.Scheme == "http":
		return nil
	}
	return fmt.Errorf("%s://%s is not https", u.Scheme, u.Host)
}

// checkKeys reads the keys once, so that a provider whose keys cannot be
// read is not ready. go-oidc reads them again for a key ID it does not
// know.
func checkKeys(ctx context.Context, client *http.Client, jwksURI string) error {
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := getJSON(ctx, client, jwksURI, "the keys (jwks_uri)", &set); err != nil {
		return err
	}
	if len(set.Keys) == 0 {
		return errors.New("the keys (jwks_uri) list no key")
	}
	return nil
}

// getJSON reads a JSON document of the provider into v: what names it
// in errors, which hold no body.
func getJSON(ctx context.Context, client *http.Client, where, what string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, where, nil)
	if err != nil {
		return fmt.Errorf("%s: %q is not a URL", what, where)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return errors.New(idp.TransportError(what+" at "+where, err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, idp.MaxResponseSize))
		return fmt.Errorf("%s at %s answered %d", what, where, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, idp.MaxResponseSize+1))
	if err != nil {
		return errors.New(idp.TransportError(what+" at "+where, err))
	}
	if len(body) > idp.MaxResponseSize {
		return fmt.Errorf("%s at %s is larger than %d bytes", what, where, idp.MaxResponseSize)
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("%s at %s is not the JSON meshi expects", what, where)
	}
	return nil
}
