// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/httpauth"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/sshlogin"
)

type openAPIDoc struct {
	OpenAPI    string                    `json:"openapi"`
	Paths      map[string]map[string]any `json:"paths"`
	Components struct {
		Schemas         map[string]any `json:"schemas"`
		Responses       map[string]any `json:"responses"`
		Parameters      map[string]any `json:"parameters"`
		SecuritySchemes map[string]any `json:"securitySchemes"`
	} `json:"components"`
}

func loadOpenAPI(t *testing.T) (openAPIDoc, map[string]any) {
	t.Helper()
	var doc openAPIDoc
	if err := yaml.Unmarshal(OpenAPI, &doc); err != nil {
		t.Fatalf("openapi.yaml does not parse: %v", err)
	}
	var raw map[string]any
	if err := yaml.Unmarshal(OpenAPI, &raw); err != nil {
		t.Fatal(err)
	}
	return doc, raw
}

var httpMethods = map[string]bool{"get": true, "put": true, "post": true, "delete": true, "options": true, "head": true, "patch": true, "trace": true}

// mountedRoutes are the routes of internal/auth/httpauth the server
// mounts with sign-in sessions: the sign-in and session routes, and the
// administration routes once the package serves them.
func mountedRoutes(t *testing.T) []Route {
	t.Helper()
	svc := &httpauth.Service{}
	var out []Route
	add := func(name string, routes func() []httpauth.Route) {
		defer func() {
			if v := recover(); v != nil {
				t.Fatalf("httpauth.Service.%s on a zero Service panicked: %v", name, v)
			}
		}()
		for _, rt := range routes() {
			out = append(out, Route{Method: rt.Method, Path: rt.Path, Permission: rt.Permission, Handler: rt.Handler})
		}
	}
	add("Routes", svc.Routes)
	if a, ok := any(svc).(interface{ AdminRoutes() []httpauth.Route }); ok {
		add("AdminRoutes", a.AdminRoutes)
	}
	return out
}

// documentedRoute is a route the document must name, with its permission.
type documentedRoute struct {
	method, path string
	permission   authz.Permission
}

func servedRoutes(t *testing.T) ([]documentedRoute, []Route) {
	t.Helper()
	var out []documentedRoute
	for _, rt := range apiRoutes {
		out = append(out, documentedRoute{rt.method, rt.path, rt.permission})
	}
	mounted := mountedRoutes(t)
	for _, rt := range mounted {
		out = append(out, documentedRoute{rt.Method, rt.Path, rt.Permission})
	}
	return out, mounted
}

// wantSecurity is the security an operation states: public routes none
// (and the CSRF header on unsafe ones), authenticated safe routes the
// document's default (a bearer token or a session), and unsafe ones a
// bearer token, or a session with the CSRF header. A terminal is for a session
// alone.
func wantSecurity(method, path string, permission authz.Permission) (any, bool) {
	safe := method == http.MethodGet || method == http.MethodHead
	switch {
	case path == terminalPath:
		return []any{map[string]any{"session": []any{}}}, true
	case permission == authz.Public && safe:
		return []any{}, true
	case permission == authz.Public:
		return []any{map[string]any{"csrf": []any{}}}, true
	case safe:
		return nil, false
	default:
		return []any{map[string]any{"bearer": []any{}}, map[string]any{"session": []any{}, "csrf": []any{}}}, true
	}
}

func TestOpenAPINamesEveryRoute(t *testing.T) {
	doc, raw := loadOpenAPI(t)
	if doc.OpenAPI != "3.1.0" {
		t.Errorf("openapi %q, want 3.1.0", doc.OpenAPI)
	}
	wantDefault := []any{map[string]any{"bearer": []any{}}, map[string]any{"session": []any{}}}
	if !reflect.DeepEqual(raw["security"], wantDefault) {
		t.Errorf("the document's security is %v, want %v", raw["security"], wantDefault)
	}
	for _, name := range []string{"bearer", "session", "csrf"} {
		if doc.Components.SecuritySchemes[name] == nil {
			t.Errorf("security scheme %s is missing", name)
		}
	}
	if s, _ := doc.Components.SecuritySchemes["session"].(map[string]any); s["in"] != "cookie" || s["name"] != "__Host-meshi-session" {
		t.Errorf("security scheme session = %v, want the cookie __Host-meshi-session", s)
	}
	if s, _ := doc.Components.SecuritySchemes["csrf"].(map[string]any); s["in"] != "header" || s["name"] != CSRFHeader {
		t.Errorf("security scheme csrf = %v, want the header %s", s, CSRFHeader)
	}

	routes, mounted := servedRoutes(t)
	registered := map[string]bool{}
	for _, rt := range routes {
		key := strings.ToLower(rt.method) + " " + rt.path
		if registered[key] {
			t.Errorf("%s %s is served twice", rt.method, rt.path)
		}
		registered[key] = true
		op, ok := doc.Paths[rt.path][strings.ToLower(rt.method)].(map[string]any)
		if !ok {
			t.Errorf("openapi.yaml lacks %s %s", rt.method, rt.path)
			continue
		}
		if op["operationId"] == nil || op["responses"] == nil {
			t.Errorf("%s %s: no operationId or responses", rt.method, rt.path)
		}
		if got := op["x-meshi-permission"]; got != string(rt.permission) {
			t.Errorf("%s %s: x-meshi-permission %v, the route needs %q", rt.method, rt.path, got, rt.permission)
		}
		sec, hasSec := op["security"]
		want, override := wantSecurity(rt.method, rt.path, rt.permission)
		switch {
		case !override && hasSec:
			t.Errorf("%s %s (%s) overrides security with %v; it takes the document's default", rt.method, rt.path, rt.permission, sec)
		case override && !reflect.DeepEqual(sec, want):
			t.Errorf("%s %s (%s): security %v, want %v", rt.method, rt.path, rt.permission, sec, want)
		}
	}

	// And nothing the server does not serve.
	for path, item := range doc.Paths {
		for m, v := range item {
			if !httpMethods[m] {
				continue
			}
			op, _ := v.(map[string]any)
			perm, _ := op["x-meshi-permission"].(string)
			if p := authz.Permission(perm); p != authz.Public && p != authz.Authenticated && !p.Valid() {
				t.Errorf("%s %s: x-meshi-permission %q is no permission", strings.ToUpper(m), path, perm)
			}
			sec, hasSec := op["security"]
			if want, override := wantSecurity(strings.ToUpper(m), path, authz.Permission(perm)); override != hasSec || (override && !reflect.DeepEqual(sec, want)) {
				t.Errorf("%s %s (%s): security %v, want %v", strings.ToUpper(m), path, perm, sec, want)
			}
			if registered[m+" "+path] {
				continue
			}
			t.Errorf("openapi.yaml describes %s %s, which the server does not register", strings.ToUpper(m), path)
		}
	}

	// The mux really has them, the mounted routes too.
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthRoutes = mounted }})
	params := strings.NewReplacer("{namespace}", "default", "{name}", "x", "{provider}", "corp", "{id}", "corp")
	for _, rt := range routes {
		req := newRequest(t, rt.method, params.Replace(rt.path), "")
		if _, pattern := e.srv.mux.Handler(req); pattern != rt.method+" "+rt.path {
			t.Errorf("%s %s routes to %q", rt.method, params.Replace(rt.path), pattern)
		}
	}
}

// enumOf is the enum of a schema property, reached by keys.
func enumOf(t *testing.T, raw map[string]any, keys ...string) []string {
	t.Helper()
	var cur any = raw
	for _, k := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			t.Fatalf("openapi.yaml has no %s", strings.Join(keys, "."))
		}
		cur = m[k]
	}
	m, _ := cur.(map[string]any)
	list, ok := m["enum"].([]any)
	if !ok {
		t.Fatalf("%s has no enum", strings.Join(keys, "."))
	}
	var out []string
	for _, v := range list {
		s, _ := v.(string)
		out = append(out, s)
	}
	return out
}

func TestOpenAPINamesEveryCode(t *testing.T) {
	_, raw := loadOpenAPI(t)
	errorProps := []string{"components", "schemas", "Error", "properties", "error", "properties"}
	for _, tc := range []struct {
		name string
		keys []string
		want []string
	}{{
		name: "error codes",
		keys: append(slices.Clone(errorProps), "code"),
		want: []string{
			CodeBadRequest, CodeUnauthorized, CodeForbidden, CodeNotFound, CodeMethodNotAllowed,
			CodeConflict, CodeInvalid, CodeInternal, CodeUnavailable,
			authz.CodeUnauthorized, authz.CodeInvalidToken, authz.CodeInvalidSession, authz.CodeSessionEnded,
			authz.CodePageValueRequired,
			authz.CodeInvalidCredentials, authz.CodeUserDisabled, authz.CodeUserInactive, authz.CodeForbidden,
			authz.CodeEscalation, authz.CodeSelfGrant, authz.CodeCSRFHeaderMissing, authz.CodeLastUserAdmin,
			authz.CodeMisdirectedHost, authz.CodePasswordPolicy, authz.CodeUnknownUser, authz.CodeTooManyFailures,
			authz.CodeTooManyStreams, authz.CodeAuthUnavailable,
			authz.CodeSecondFactorRequired, authz.CodeSecondFactorUnavailable, authz.CodeCodeUsed,
		},
	}, {
		name: "session end reasons, and those about the second factor",
		keys: append(slices.Clone(errorProps), "reason"),
		want: []string{
			authz.ReasonIdle, authz.ReasonAbsolute, authz.ReasonSignedOut, authz.ReasonRevoked,
			authz.ReasonEvicted, authz.ReasonReplaced, authz.ReasonUserDisabled, authz.ReasonUserDeleted,
			authz.ReasonCredentialsChanged, authz.ReasonMFARequired, authz.ReasonTokenRotated, authz.ReasonKeyRetired,
			httpauth.FactorByCode, httpauth.FactorBySignIn, httpauth.FactorSharedToken, httpauth.FactorNotSignedIn,
			httpauth.FactorNoApp, httpauth.FactorProvider, httpauth.FactorNoMaxAuthAge, httpauth.FactorLongMaxAuthAge, httpauth.FactorNotShown,
			httpauth.FactorProviderGone, httpauth.FactorTooManyCodes, local.ReasonClock,
		},
	}, {
		name: "how people get accounts",
		keys: []string{"components", "schemas", "PeopleSetup", "properties", "how"},
		want: []string{PeopleHere, PeopleByFlag, PeopleOverHTTPS, PeopleInFile, PeopleByChart},
	}, {
		name: "ways to sign in",
		keys: []string{"components", "schemas", "SignInWay", "properties", "kind"},
		want: []string{httpauth.WayLocal, httpauth.WayProvider, httpauth.WayToken},
	}, {
		name: "second factors",
		keys: []string{"components", "schemas", "SignInWay", "properties", "secondFactor"},
		want: []string{httpauth.SecondFactorRequired, httpauth.SecondFactorOptional, httpauth.SecondFactorUnseen, httpauth.SecondFactorNone},
	}, {
		name: "where the second factor is off",
		keys: []string{"components", "schemas", "SignInWay", "properties", "turnedOff"},
		want: []string{httpauth.OffByFlag, httpauth.OffInFile},
	}, {
		name: "who is asked again",
		keys: []string{"components", "schemas", "SignInWay", "properties", "askedAgain"},
		want: []string{httpauth.FactorByCode, httpauth.FactorBySignIn},
	}, {
		name: "who is not",
		keys: []string{"components", "schemas", "SignInWay", "properties", "notAsked"},
		want: []string{httpauth.FactorNoApp, httpauth.FactorProvider, httpauth.FactorNoMaxAuthAge, httpauth.FactorLongMaxAuthAge, httpauth.FactorNotShown, httpauth.FactorSharedToken},
	}, {
		name: "whose login a terminal takes",
		keys: []string{"components", "schemas", "HostSSH", "properties", "whose"},
		want: []string{sshlogin.WhoseRescue, sshlogin.WhoseHost, sshlogin.WhoseInstalled, sshlogin.WhoseAccount},
	}, {
		name: "what is known to keep a terminal from opening",
		keys: []string{"components", "schemas", "HostSSH", "properties", "terminalProblem"},
		want: []string{"", problemOperation, problemHalfWritten, problemNoIPv4, problemNoSSH, problemNoLogin},
	}, {
		name: "ends of a terminal",
		keys: []string{"components", "schemas", "TerminalEnded", "properties", "reason"},
		want: []string{endExited, endClosed, endServerGone, endIdle, endTimeLimit, endSessionEnded, endNotAllowed, endTurnedOff, endHostChanged, endNotChecked, endStopping, endNotOpened},
	}, {
		name: "why a terminal did not open",
		keys: []string{"components", "schemas", "TerminalEnded", "properties", "problem"},
		want: []string{
			problemOperation, problemHalfWritten, problemNoIPv4, problemNoSSH, problemNoLogin, problemNoHost, problemOwnServer,
			problemNoAnswer, problemNoHostKey, problemFactor, problemLoginChanged, problemNotLooked, problemConfirm,
			problemCredentials, problemHostKey, problemRefused, problemMoreAsked, problemNoTerminal, problemBroken,
			problemTooMany, problemMessage,
		},
	}, {
		name: "sign-in error codes",
		keys: []string{"components", "schemas", "SignInErrorCode"},
		want: append(slices.Clone(authz.SignInErrors), authz.CodeAuthUnavailable, authz.CodeTooManyFailures),
	}, {
		name: "password rules",
		keys: []string{"components", "schemas", "PasswordRule", "properties", "rule"},
		want: []string{
			password.RuleTooShort, password.RuleTooLong, password.RuleInvalid, password.RuleLettersAndDigits,
			password.RuleCommon, password.RuleContext, password.RuleReused,
		},
	}, {
		name: "permissions",
		keys: []string{"components", "schemas", "Permission"},
		want: permissionNames(),
	}} {
		got := enumOf(t, raw, tc.keys...)
		for _, w := range tc.want {
			if !slices.Contains(got, w) {
				t.Errorf("%s: openapi.yaml lacks %q", tc.name, w)
			}
		}
		for _, g := range got {
			if !slices.Contains(tc.want, g) {
				t.Errorf("%s: openapi.yaml names %q, which the server does not answer", tc.name, g)
			}
		}
	}
}

func permissionNames() []string {
	var out []string
	for _, p := range authz.Permissions {
		out = append(out, string(p))
	}
	return out
}

func TestOpenAPISchemas(t *testing.T) {
	doc, raw := loadOpenAPI(t)
	for _, name := range []string{"Host", "HostDetail", "Hardware", "Disk", "HostDMI", "HostBMC", "Account", "AccountSSH", "KeyAtISP", "AccountCreate", "AccountPatch", "HostPatch", "PriceInput", "Price", "HostArchive", "HostHold", "HostLogin", "HostLoginInput", "HostKeyRequest", "HostKeyAnswer", "HistoryEntry", "ArchiveRequest", "Action", "SetRDNSParams", "AcceptParams", "InstallParams", "InstallCheck", "MachineConfigFacts", "HoldParams", "AcquireRescueParams", "HostRescue", "HostInstall", "HostAcquisition", "AcquisitionRecord", "AccountAcquisition", "AcquisitionInput", "PTRRecord", "OSProfile", "OSProfileValid", "OSProfileList", "OSProfileCreate", "OSProfilePatch", "OSProfileCatalogue", "PublishedProfile", "PublishedProfileFile", "Operation", "Summary", "HostCounts", "Info", "InfoAuth", "PrincipalInfo", "ProviderType", "Error"} {
		if doc.Components.Schemas[name] == nil {
			t.Errorf("schema %s is missing", name)
		}
	}
	// Every $ref points at something.
	var refs []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, vv := range x {
				if k == "$ref" {
					refs = append(refs, vv.(string))
				}
				walk(vv)
			}
		case []any:
			for _, vv := range x {
				walk(vv)
			}
		}
	}
	walk(raw)
	sort.Strings(refs)
	for _, ref := range refs {
		parts := strings.Split(strings.TrimPrefix(ref, "#/"), "/")
		var cur any = raw
		for _, p := range parts {
			m, ok := cur.(map[string]any)
			if !ok {
				cur = nil
				break
			}
			cur = m[p]
		}
		if cur == nil {
			t.Errorf("$ref %s points at nothing", ref)
		}
	}
	// The schemas name every field the API sends, and the sign-in
	// routes' principal is Info's.
	if a, b := jsonFields(t, PrincipalInfo{}), jsonFields(t, httpauth.PrincipalInfo{}); !slices.Equal(sorted(a), sorted(b)) {
		t.Errorf("PrincipalInfo fields %v, httpauth's %v", a, b)
	}
	for name, v := range map[string]any{
		"Host":          Host{},
		"HostDetail":    HostDetail{},
		"Hardware":      Hardware{DMI: &HostDMI{}, BMC: &HostBMC{}},
		"Disk":          Disk{},
		"HostDMI":       HostDMI{},
		"HostBMC":       HostBMC{},
		"Price":         Price{},
		"HostArchive":   HostArchive{},
		"HistoryEntry":  HistoryEntry{},
		"PTRRecord":     PTRRecord{},
		"Operation":     Operation{},
		"Summary":       Summary{},
		"HostCounts":    HostCounts{},
		"Account":       Account{},
		"Info":          Info{Principal: PrincipalInfo{User: "u", DisplayName: "d", Provider: "p", Groups: []string{"g"}, AuthTime: &t0}, Auth: InfoAuth{BelowFloor: []config.BelowFloor{{}}, People: &PeopleSetup{}}},
		"PrincipalInfo": PrincipalInfo{User: "u", DisplayName: "d", Provider: "p", Groups: []string{"g"}, AuthTime: &t0},
		"InfoAuth":      InfoAuth{BelowFloor: []config.BelowFloor{{}}, People: &PeopleSetup{}},
		"BelowFloor":    config.BelowFloor{},
		// The sign-in routes' answers (internal/auth/httpauth).
		"AuthMethods":    httpauth.AuthMethods{PublicURL: "https://meshi.example.com", Local: &httpauth.LocalMethod{}, IdentityProvidersAt: "http://localhost:8080"},
		"LocalMethod":    httpauth.LocalMethod{},
		"ProviderButton": httpauth.ProviderButton{},
		"Session":        httpauth.Session{Session: &httpauth.SessionInfo{}},
		"SessionInfo":    httpauth.SessionInfo{User: "u", Provider: "p"},
		"SignInStep":     httpauth.SignInStep{RecoveryCodesLeft: new(int), RecoveryCodes: []string{"c"}},
		"LogoutAnswer":   httpauth.LogoutAnswer{ProviderLogoutURL: "https://idp.example.com/logout"},
		"TOTPEnrollment": httpauth.TOTPEnrollment{},
		"RecoveryCodes":  httpauth.RecoveryCodes{},
		"RoleGrant":      authz.RoleGrant{Bindings: []string{"b"}},
		"RoleDefinition": authz.RoleDefinition{},
	} {
		props := schemaProperties(t, raw, name)
		for _, f := range jsonFields(t, v) {
			if !slices.Contains(props, f) {
				t.Errorf("schema %s lacks %s", name, f)
			}
		}
	}
	// The inspection settings of an account, field for field in both
	// directions: the UI shows what the document says, and nothing more.
	if props, got := schemaProperties(t, raw, "AccountInspection"), jsonFields(t, AccountInspection{}); !slices.Equal(sorted(props), sorted(got)) {
		t.Errorf("schema AccountInspection names %v, the API sends %v", props, got)
	}
	// So is the account's key: its public half, never more.
	if props, got := schemaProperties(t, raw, "AccountSSH"), jsonFields(t, AccountSSH{}); !slices.Equal(sorted(props), sorted(got)) {
		t.Errorf("schema AccountSSH names %v, the API sends %v", props, got)
	}
	// So are a host's hold, login, installs and wait in the rescue system, and
	// a host's and an account's acquisition.
	for name, v := range map[string]any{
		"HostLogin":           HostLogin{},
		"HostKeyAnswer":       HostKeyAnswer{},
		"HostHold":            HostHold{},
		"HostRescue":          HostRescue{},
		"HostSSH":             HostSSH{},
		"HostInstall":         HostInstall{},
		"HostAcquisition":     HostAcquisition{},
		"AcquisitionRecord":   AcquisitionRecord{},
		"AcquisitionCheck":    AcquisitionCheck{},
		"AcquisitionOverride": AcquisitionOverride{},
		"AccountAcquisition":  AccountAcquisition{},
		"AccountRescue":       AccountRescue{},
		"KeyAtISP":            KeyAtISP{},
	} {
		if props, got := schemaProperties(t, raw, name), jsonFields(t, v); !slices.Equal(sorted(props), sorted(got)) {
			t.Errorf("schema %s names %v, the API sends %v", name, props, got)
		}
	}
	// So is what is on a host's disks.
	for name, v := range map[string]any{
		"DisksSummary": DisksSummary{},
		"HostDisks":    HostDisks{},
		"DiskSurvey":   DiskSurvey{},
		"DiskSystem":   DiskSystem{},
		"DiskIdentity": DiskIdentity{},
		"SurveyDisk":   SurveyDisk{},
		"DiskThing":    DiskThing{},
		"DiskGroup":    DiskGroup{},
		"SurveyNote":   SurveyNote{},
		// and what was decided about them
		"DisksFree":    DisksFree{},
		"DiskPlan":     DiskPlan{},
		"PlanDisk":     PlanDisk{},
		"PlanProblem":  PlanProblem{},
		"DiskItem":     DiskItem{},
		"DiskMount":    DiskMount{},
		"DiskLoss":     DiskLoss{},
		"DiskDecision": DiskDecision{},
		"DiskCheck":    DiskCheck{},
		// and what an install wrote and found afterwards
		"DisksWritten":    DisksWritten{},
		"WrittenDisk":     WrittenDisk{},
		"DisksAfterwards": DisksAfterwards{},
		"HostGiveBack":    HostGiveBack{},
	} {
		if props, got := schemaProperties(t, raw, name), jsonFields(t, v); !slices.Equal(sorted(props), sorted(got)) {
			t.Errorf("schema %s names %v, the API sends %v", name, props, got)
		}
	}
	if got := enumOf(t, raw, "components", "schemas", "DisksWord"); !slices.Equal(got, hostdisks.Words) {
		t.Errorf("openapi.yaml names the words %v, the API %v", got, hostdisks.Words)
	}
	// The document names the states, the actions and the checks' results.
	states := []string{""}
	for _, s := range acquisitionStates {
		states = append(states, s)
	}
	if got := enumOf(t, raw, "components", "schemas", "HostAcquisition", "properties", "state"); !slices.Equal(sorted(got), sorted(states)) {
		t.Errorf("openapi.yaml names the acquisition states %v, the API %v", got, states)
	}
	if got := enumOf(t, raw, "components", "schemas", "HostLoginAuth"); !slices.Equal(got, loginAuths) {
		t.Errorf("openapi.yaml names the kinds of login %v, the API takes %v", got, loginAuths)
	}
	if got := enumOf(t, raw, "components", "schemas", "ActionName"); !slices.Equal(got, v1alpha1.Actions) {
		t.Errorf("openapi.yaml names the actions %v, the API takes %v", got, v1alpha1.Actions)
	}
	// The OS profiles, field for field in both directions.
	for name, v := range map[string]any{
		"OSProfile":            OSProfile{},
		"OSProfileValid":       OSProfileValid{},
		"OSProfileList":        OSProfileList{},
		"OSProfileCatalogue":   OSProfileCatalogue{},
		"PublishedProfile":     PublishedProfile{},
		"PublishedProfileFile": PublishedProfileFile{},
	} {
		if props, got := schemaProperties(t, raw, name), jsonFields(t, v); !slices.Equal(sorted(props), sorted(got)) {
			t.Errorf("schema %s names %v, the API sends %v", name, props, got)
		}
	}
	// The bodies the API reads, field for field in both directions: a
	// field the document names and the API refuses is as wrong as one
	// the API takes and the document leaves out.
	for name, v := range map[string]any{
		"HostPatch":       hostPatch{},
		"PriceInput":      priceInput{},
		"ArchiveRequest":  archiveRequest{},
		"Action":          actionRequest{},
		"AccountCreate":   accountCreate{},
		"AccountPatch":    accountPatch{},
		"InspectionInput": inspectionInput{},
		"OSProfileCreate": osProfileCreate{},
		"OSProfilePatch":  osProfilePatch{},
		"DiskWish":        DiskWish{},
		"DiskWishKeep":    DiskWishKeep{},
		"HostLoginInput":  loginRequest{},
		"HostKeyRequest":  hostKeyRequest{},
		"TerminalOpen":    terminalOpen{},

		"AcquisitionInput": acquisitionInput{},
		"RescueInput":      rescueInput{},
		"NewSSHKey":        newKeyRequest{},
	} {
		props := schemaProperties(t, raw, name)
		got := jsonFields(t, v)
		for _, f := range got {
			if !slices.Contains(props, f) {
				t.Errorf("schema %s lacks %s, which the API takes", name, f)
			}
		}
		for _, f := range props {
			if !slices.Contains(got, f) {
				t.Errorf("schema %s names %s, which the API does not take", name, f)
			}
		}
	}
	// The administration answers (internal/auth/httpauth), field for
	// field in both directions: the UI reads them as the document says.
	for name, v := range map[string]any{
		"User":               httpauth.User{Subject: "s"},
		"UserList":           httpauth.UserList{OnlyManager: true},
		"UserCreated":        httpauth.UserCreated{},
		"TemporaryPassword":  httpauth.TemporaryPassword{},
		"RoleBinding":        httpauth.RoleBinding{YAML: "y"},
		"RoleBindingList":    httpauth.RoleBindingList{},
		"Subject":            authv1alpha1.Subject{Provider: "p"},
		"SessionList":        httpauth.SessionList{},
		"ProviderStatus":     httpauth.ProviderStatus{},
		"ProviderList":       httpauth.ProviderList{},
		"SignInSettings":     httpauth.SignInSettings{},
		"TerminalSettings":   httpauth.TerminalSettings{},
		"TerminalOpened":     terminalOpened{},
		"TerminalEnded":      terminalEnd{Problem: problemHostKey, Factor: "code", HostKey: "k", KnownHostKey: "k"},
		"SignInWay":          httpauth.SignInWay{Provider: "p", DisplayName: "P", TurnedOff: "file", MaxAuthAge: "12h", AnswersUnasked: true, AskedAgain: "code", NotAsked: "no_app"},
		"PeopleSetup":        PeopleSetup{Container: true, Replaces: "--sign-in=token", OwnNamespace: true},
		"RoleList":           httpauth.RoleList{},
		"ProviderTestResult": fullTestResult(),
		"TestCheck":          authv1alpha1.TestCheck{Detail: "d"},
	} {
		props := schemaProperties(t, raw, name)
		got := jsonFields(t, v)
		for _, f := range got {
			if !slices.Contains(props, f) {
				t.Errorf("schema %s lacks %s, which the API sends", name, f)
			}
		}
		for _, f := range props {
			if !slices.Contains(got, f) {
				t.Errorf("schema %s names %s, which the API does not send", name, f)
			}
		}
	}
}

// fullTestResult is a test sign-in result with every field set.
func fullTestResult() authv1alpha1.ProviderTestResult {
	return authv1alpha1.ProviderTestResult{
		Provider: "corp", Passed: true, Code: "restricted", Subject: "s", DisplayName: "d", Username: "u",
		Email: "e", EmailVerified: true, Groups: []string{"g"}, GroupsTotal: 1, MFA: true, AMR: []string{"pwd"},
		ACR: "a", Checks: []authv1alpha1.TestCheck{{Name: "issuer"}}, Matches: []string{"b"},
		Permissions: map[string][]string{"*": {"inventory.read"}}, Warnings: []string{"w"},
	}
}

// schemaProperties are the property names of a schema, through allOf.
func schemaProperties(t *testing.T, raw map[string]any, name string) []string {
	t.Helper()
	schemas := raw["components"].(map[string]any)["schemas"].(map[string]any)
	var out []string
	var walk func(s map[string]any)
	walk = func(s map[string]any) {
		if ref, ok := s["$ref"].(string); ok {
			next, _ := schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
			if next == nil {
				t.Fatalf("schema %s: $ref %s points at nothing", name, ref)
			}
			walk(next)
		}
		props, _ := s["properties"].(map[string]any)
		for k := range props {
			if !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
		for _, part := range func() []any { l, _ := s["allOf"].([]any); return l }() {
			walk(part.(map[string]any))
		}
	}
	s, ok := schemas[name].(map[string]any)
	if !ok {
		t.Fatalf("openapi.yaml has no schema %s", name)
	}
	walk(s)
	return out
}

func sorted(s []string) []string {
	s = slices.Clone(s)
	sort.Strings(s)
	return s
}

// jsonFields are the JSON names of a struct's fields.
func jsonFields(t *testing.T, v any) []string {
	t.Helper()
	b, err := yaml.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := yaml.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestOpenAPIServed(t *testing.T) {
	e := newEnv(t)
	rec := e.do(http.MethodGet, "/api/v1/openapi.yaml", "", nil)
	expectStatus(t, rec, http.StatusOK)
	if rec.Body.String() != string(OpenAPI) || rec.Header().Get("Content-Type") != "application/yaml" {
		t.Errorf("served %d bytes as %q", rec.Body.Len(), rec.Header().Get("Content-Type"))
	}
}
