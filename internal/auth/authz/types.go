// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package authz says who sent a request and what they may do: the
// principal of a request, the permissions routes check, the four
// built-in roles that hold them, and the interfaces that find a request's
// principal (Authenticator) and compute its grants from the role
// bindings (Authorizer).
//
// Roles apply per namespace: viewer, operator and admin in the
// namespaces a binding lists, or all; user-admin in all namespaces only.
// Shared tokens hold admin or viewer in all namespaces and never an
// access permission.
package authz

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"golang.org/x/text/unicode/norm"
	"k8s.io/apimachinery/pkg/types"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
)

// Kind is what kind of principal sent a request.
type Kind string

const (
	// KindUser is a MeshiUser, signed in with a session.
	KindUser Kind = "User"
	// KindToken is a shared token: a bearer token, or a session made from
	// one in the UI.
	KindToken Kind = "Token"
	// KindProxy is a person an authenticating proxy named (auth mode
	// none with --proxy-user-header).
	KindProxy Kind = "Proxy"
	// KindAnonymous is a request in auth mode none that no trusted proxy
	// named.
	KindAnonymous Kind = "Anonymous"
)

// Method is how a principal proved who it is.
type Method string

const (
	MethodToken  Method = authv1alpha1.MethodToken
	MethodLocal  Method = authv1alpha1.MethodLocal
	MethodOIDC   Method = authv1alpha1.MethodOIDC
	MethodGitHub Method = authv1alpha1.MethodGitHub
	MethodProxy  Method = "proxy"
	MethodNone   Method = "none"
)

// NameAnonymous is the name of an anonymous principal.
const NameAnonymous = "anonymous"

// UserName is the principal name of a MeshiUser: "user:alice".
func UserName(user string) string { return "user:" + user }

// TokenName is the principal name of a shared token: "token:admin".
func TokenName(role Role) string { return "token:" + string(role) }

// ProxyName is the principal name of a person an authenticating proxy
// named: "proxy:alice@example.com".
func ProxyName(name string) string { return "proxy:" + name }

// Permission is what a route needs. Permissions apply in a namespace,
// but access.read and access.manage, which apply to all namespaces.
type Permission string

const (
	// InventoryRead reads accounts, hosts, OS profiles (whole, their
	// userdata included), the summary and the event stream of a
	// namespace.
	InventoryRead Permission = "inventory.read"
	// HostsOperate runs host actions without force: refresh, inspect,
	// acquire, power-on, power-off, power-off-hard, reboot, reset; every
	// action needs it, those of HostsUpdate too.
	HostsOperate Permission = "hosts.operate"
	// HostsUpdate changes a host: labels, settings, its price and date;
	// it also archives and restores hosts, and, with hosts.operate, sets
	// their reverse DNS (the action set-rdns), accepts hosts that are not
	// acquired (the action accept), acquires them through the rescue
	// system, or leaves their servers there (the action acquire-rescue),
	// and leaves servers alone (the action hold).
	HostsUpdate Permission = "hosts.update"
	// AccountsSync asks for an account's sync.
	AccountsSync Permission = "accounts.sync"
	// HostsInstall installs an operating system on a server, decides what
	// happens to its disks, and releases held hosts (the action release;
	// all there is of the three yet), with hosts.operate.
	HostsInstall Permission = "hosts.install"
	// HostsForce runs host actions with force, and cancels an operation on
	// a host that a cluster claimed, with hosts.operate and the action's own
	// permission.
	HostsForce Permission = "hosts.force"
	// HostsShell opens a terminal on a host: a shell on its server, in the
	// browser. In a namespace it is for the hosts there; the host that is
	// meshi's own machine needs it in all namespaces. Only a signed-in person
	// uses it, with a second factor, and only while auth.yaml turns terminals
	// on: a shared token, which may hold it with the role admin, opens none.
	HostsShell Permission = "hosts.shell"
	// HostsDelete deletes hosts, archived ones included.
	HostsDelete Permission = "hosts.delete"
	// AccountsWrite creates, changes and deletes accounts and OS
	// profiles, and stores or replaces the accounts' credentials.
	AccountsWrite Permission = "accounts.write"
	// AccessRead lists users, bindings, sessions, identity providers and
	// the settings.
	AccessRead Permission = "access.read"
	// AccessManage creates and changes users and bindings, resets
	// credentials, ends other people's sessions and runs test sign-ins.
	AccessManage Permission = "access.manage"
)

// Route markers: what a route needs that is not a permission. Every
// principal holds both; no role lists them.
const (
	// Public routes need no principal: health, the OpenAPI document, the
	// sign-in routes.
	Public Permission = "public"
	// Authenticated routes need a principal and no permission: the
	// caller's own session, /api/v1/info.
	Authenticated Permission = "authenticated"
)

// Permissions are every permission, in the order of the role table.
var Permissions = []Permission{
	InventoryRead, HostsOperate, HostsUpdate, AccountsSync, HostsInstall,
	HostsForce, HostsShell, HostsDelete, AccountsWrite,
	AccessRead, AccessManage,
}

// Valid says whether p is a permission (not a route marker).
func (p Permission) Valid() bool { return slices.Contains(Permissions, p) }

// Role is a set of permissions a binding gives.
type Role string

const (
	RoleViewer    Role = authv1alpha1.RoleViewer
	RoleOperator  Role = authv1alpha1.RoleOperator
	RoleAdmin     Role = authv1alpha1.RoleAdmin
	RoleUserAdmin Role = authv1alpha1.RoleUserAdmin
)

// AllNamespaces, in grants and bindings, stands for every namespace meshi
// serves.
const AllNamespaces = authv1alpha1.AllNamespaces

// RoleDefinition is a built-in role.
type RoleDefinition struct {
	Name        Role         `json:"name"`
	Permissions []Permission `json:"permissions"`
	// AllNamespacesOnly: the role applies to all namespaces or none.
	AllNamespacesOnly bool `json:"allNamespacesOnly"`
}

var (
	viewerPermissions   = []Permission{InventoryRead}
	operatorPermissions = append(slices.Clone(viewerPermissions), HostsOperate, HostsUpdate, AccountsSync, HostsInstall)
	adminPermissions    = append(slices.Clone(operatorPermissions), HostsForce, HostsShell, HostsDelete, AccountsWrite)
	roleTable           = []RoleDefinition{
		{Name: RoleViewer, Permissions: viewerPermissions},
		{Name: RoleOperator, Permissions: operatorPermissions},
		{Name: RoleAdmin, Permissions: adminPermissions},
		{Name: RoleUserAdmin, Permissions: []Permission{AccessRead, AccessManage}, AllNamespacesOnly: true},
	}
)

// Roles returns the built-in roles, from viewer to user-admin, for
// GET /api/v1/roles. The caller may change the copy.
func Roles() []RoleDefinition {
	out := make([]RoleDefinition, len(roleTable))
	for i, d := range roleTable {
		out[i] = d
		out[i].Permissions = slices.Clone(d.Permissions)
	}
	return out
}

func (r Role) definition() (RoleDefinition, bool) {
	for _, d := range roleTable {
		if d.Name == r {
			return d, true
		}
	}
	return RoleDefinition{}, false
}

// Valid says whether r is a built-in role.
func (r Role) Valid() bool {
	_, ok := r.definition()
	return ok
}

// Permissions returns the role's permissions; nil for an unknown role.
func (r Role) Permissions() []Permission {
	d, _ := r.definition()
	return slices.Clone(d.Permissions)
}

// Has says whether the role holds p.
func (r Role) Has(p Permission) bool {
	d, _ := r.definition()
	return slices.Contains(d.Permissions, p)
}

// AllNamespacesOnly says whether the role applies to all namespaces only
// (user-admin).
func (r Role) AllNamespacesOnly() bool {
	d, _ := r.definition()
	return d.AllNamespacesOnly
}

// RoleGrant is a role a principal holds in some namespaces, and the
// bindings that give it.
type RoleGrant struct {
	Role Role `json:"role"`
	// Namespaces are namespace names, or ["*"] for all.
	Namespaces []string `json:"namespaces"`
	// Bindings are the names of the bindings that give the role; empty
	// for the fixed grants of shared tokens and auth mode none.
	Bindings []string `json:"bindings,omitempty"`
}

// Grants are what a principal holds. The zero value holds nothing.
type Grants struct {
	Roles []RoleGrant `json:"roles"`
}

// FixedGrants holds role in all namespaces, from no binding: what a
// shared token holds, and what every request holds in auth mode none
// (admin).
func FixedGrants(role Role) Grants {
	return Grants{Roles: []RoleGrant{{Role: role, Namespaces: []string{AllNamespaces}}}}
}

// Can says whether g holds perm in namespace. namespace "" or "*" asks
// for all namespaces, which access.read and access.manage always need.
// Route markers (Public, Authenticated) are always held. A role that
// applies to all namespaces only counts only where it is given for all.
func (g Grants) Can(perm Permission, namespace string) bool {
	if perm == Public || perm == Authenticated {
		return true
	}
	all := namespace == "" || namespace == AllNamespaces
	for _, rg := range g.Roles {
		if !rg.Role.Has(perm) {
			continue
		}
		for _, ns := range rg.Namespaces {
			if ns == AllNamespaces || (!all && !rg.Role.AllNamespacesOnly() && ns == namespace) {
				return true
			}
		}
	}
	return false
}

// Namespaces says where g holds perm: all namespaces, or the names,
// sorted.
func (g Grants) Namespaces(perm Permission) (all bool, names []string) {
	for _, rg := range g.Roles {
		if !rg.Role.Has(perm) {
			continue
		}
		for _, ns := range rg.Namespaces {
			switch {
			case ns == AllNamespaces:
				return true, nil
			case !rg.Role.AllNamespacesOnly() && ns != "" && !slices.Contains(names, ns):
				names = append(names, ns)
			}
		}
	}
	slices.Sort(names)
	return false, names
}

// Permissions lists what g holds per namespace ("*" for all), each list
// in the order of Permissions, for GET /api/v1/session. A permission held
// in all namespaces is listed under "*" only.
func (g Grants) Permissions() map[string][]Permission {
	out := map[string][]Permission{}
	for _, perm := range Permissions {
		all, names := g.Namespaces(perm)
		if all {
			out[AllNamespaces] = append(out[AllNamespaces], perm)
			continue
		}
		for _, ns := range names {
			out[ns] = append(out[ns], perm)
		}
	}
	return out
}

// Principal is who sent a request.
type Principal struct {
	// Name is the principal in logs, audit events, requestedBy and
	// X-Meshi-Actor: "user:alice", "token:admin",
	// "proxy:alice@example.com", "anonymous".
	Name string
	Kind Kind
	// User is the MeshiUser's name (Kind User).
	User string
	// UserUID is the MeshiUser's UID (Kind User).
	UserUID types.UID
	// DisplayName is the person's name for display.
	DisplayName string
	Method      Method
	// Provider is the identity provider's ID (methods oidc and github).
	Provider string
	// Subject is the provider's stable subject of the person (methods
	// oidc and github), for Subject bindings.
	Subject string
	// Email is the email Email bindings match: the provider's verified
	// email at sign-in, then the email pinned on the MeshiUser. Empty
	// when the provider does not verify emails.
	Email string
	// Groups are the provider's groups at sign-in; they do not change
	// until the next sign-in.
	Groups []string
	// MFA says whether a second factor was used: meshi's TOTP, or the
	// provider's MFA claim.
	MFA bool
	// AuthTime is when the person signed in; zero for bearer tokens.
	AuthTime time.Time
	// SessionID is the MeshiSession's name; "" for bearer tokens and
	// auth mode none.
	SessionID string
	// TokenRole is the role of a shared token: admin or viewer (Kind
	// Token, with or without a session).
	TokenRole Role

	// grants are set by the Authorizer, from the bindings at request
	// time.
	grants Grants
}

// NewTokenPrincipal is the principal of a bearer request with a shared
// token. A token session's principal also has SessionID and AuthTime.
func NewTokenPrincipal(role Role) *Principal {
	return &Principal{Name: TokenName(role), Kind: KindToken, Method: MethodToken, TokenRole: role}
}

// Grants returns what p holds; nothing for a nil principal.
func (p *Principal) Grants() Grants {
	if p == nil {
		return Grants{}
	}
	return p.grants
}

// SetGrants records what p holds now. The request pipeline calls it once
// per request with the Authorizer's answer.
func (p *Principal) SetGrants(g Grants) { p.grants = g }

// Can says whether p holds perm in namespace ("" or "*" for all
// namespaces). A nil principal holds nothing, not even the route
// markers.
func (p *Principal) Can(perm Permission, namespace string) bool {
	if p == nil {
		return false
	}
	return p.grants.Can(perm, namespace)
}

// Namespaces says where p holds perm: all namespaces, or the names,
// sorted.
func (p *Principal) Namespaces(perm Permission) (all bool, names []string) {
	if p == nil {
		return false, nil
	}
	return p.grants.Namespaces(perm)
}

type principalKey struct{}

// WithPrincipal returns a context that carries p.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// FromContext returns the principal of a request's context.
func FromContext(ctx context.Context) (*Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(*Principal)
	return p, ok && p != nil
}

// Authenticator finds who sent a request.
type Authenticator interface {
	// Authenticate returns the principal of r, without grants (the
	// Authorizer adds them). The error is an *AuthError: ErrNoCredentials
	// itself when r carries no credentials this authenticator takes
	// (another may), a 401 when it carries credentials that do not hold,
	// a 429 when the source address is throttled, and a 503
	// auth_unavailable when they cannot be checked now (never a 401 then,
	// so the UI keeps its session).
	Authenticate(r *http.Request) (*Principal, error)
}

// AuthenticatorFunc is a function that is an Authenticator.
type AuthenticatorFunc func(r *http.Request) (*Principal, error)

// Authenticate calls f(r).
func (f AuthenticatorFunc) Authenticate(r *http.Request) (*Principal, error) { return f(r) }

// Rechecker checks again that the credential a principal came with still
// holds: event streams call it before every write, so that a stream ends
// with its session or its token. It reads no more than the cache (no live
// read); the error is an *AuthError as Authenticate's.
type Rechecker interface {
	Recheck(r *http.Request, p *Principal) error
}

// Authorizer computes what a principal holds.
type Authorizer interface {
	// Grants returns what p holds now: for Kind Token, FixedGrants of its
	// token role; for Kind User, the roles of every binding (configuration
	// and MeshiRoleBinding) that matches p and has not expired. Kind Proxy
	// and Anonymous principals get nothing here: they exist only in auth
	// mode none, where the pipeline gives every request
	// FixedGrants(RoleAdmin) itself.
	Grants(p *Principal) Grants
}

// AuthorizerFunc is a function that is an Authorizer.
type AuthorizerFunc func(p *Principal) Grants

// Grants calls f(p).
func (f AuthorizerFunc) Grants(p *Principal) Grants { return f(p) }

// Error codes of authentication and authorization answers, in the API's
// {"error":{"code","reason","message"}}.
const (
	CodeUnauthorized       = "unauthorized"        // 401: no credentials
	CodeInvalidToken       = "invalid_token"       // 401: a bearer token that is no shared token
	CodeInvalidSession     = "invalid_session"     // 401: a malformed cookie, a wrong secret or MAC
	CodeSessionEnded       = "session_ended"       // 401: with a Reason
	CodePageValueRequired  = "page_value_required" // 401: with an http publicURL, a cookie without the value of its page
	CodeInvalidCredentials = "invalid_credentials" // 401: a failed local sign-in, no reason; a wrong code of who is signed in
	CodeUserDisabled       = "user_disabled"       // 401: a local sign-in of a disabled user
	CodeUserInactive       = "user_inactive"       // 401: a local sign-in of an inactive user
	CodeForbidden          = "forbidden"           // 403: a permission the principal lacks
	CodeEscalation         = "escalation"          // 403: a change that gives a permission the caller lacks
	CodeSelfGrant          = "self_grant"          // 403: a change of a binding that names the caller
	CodeCSRFHeaderMissing  = "csrf_header_missing" // 403: an unsafe request without X-Meshi-CSRF
	// 403: a request that wants a new proof of the person's second factor came
	// without one; the reason says how to give it.
	CodeSecondFactorRequired = "second_factor_required"
	// 403: this person cannot give that proof; the reason says why.
	CodeSecondFactorUnavailable = "second_factor_unavailable"
	CodeCodeUsed                = "code_used"         // 409: a code of the app that was used already
	CodeLastUserAdmin           = "last_user_admin"   // 409: a change that leaves no user-admin
	CodeMisdirectedHost         = "misdirected_host"  // 421: a Host not in the allowlist
	CodePasswordPolicy          = "password_policy"   // 422: a new password that breaks a rule
	CodeUnknownUser             = "unknown_user"      // 422: a binding written through the API names no user
	CodeTooManyFailures         = "too_many_failures" // 429: the address or user name throttle
	CodeTooManyStreams          = "too_many_streams"  // 429: an event stream limit
	CodeAuthUnavailable         = "auth_unavailable"  // 503: no keyring, or the secret store does not answer
)

// Reasons a session ended (code session_ended, and the audit event
// session.ended).
const (
	ReasonIdle               = "idle"
	ReasonAbsolute           = "absolute"
	ReasonSignedOut          = "signed_out"
	ReasonRevoked            = "revoked"
	ReasonEvicted            = "evicted"
	ReasonReplaced           = "replaced" // a new sign-in from the same browser
	ReasonUserDisabled       = "user_disabled"
	ReasonUserDeleted        = "user_deleted"
	ReasonCredentialsChanged = "credentials_changed"
	ReasonMFARequired        = "mfa_required" // begun without a second factor, which is required now
	ReasonTokenRotated       = "token_rotated"
	ReasonKeyRetired         = "key_retired"
)

// Sign-in error codes: the signin_error parameter a failed provider
// sign-in returns with (/?signin_error=<code>&ref=<request ID>). The UI
// shows a fixed sentence for each, and a generic one for any other value.
const (
	SignInStateMismatch       = "state_mismatch"
	SignInLoginExpired        = "login_expired"
	SignInProviderError       = "provider_error"
	SignInProviderUnavailable = "provider_unavailable"
	SignInRestricted          = "restricted"
	SignInNoAccess            = "no_access"
	SignInMFARequired         = "mfa_required"
	SignInAuthTooOld          = "auth_too_old"
	SignInEmailUnverified     = "email_unverified"
	SignInIdentityConflict    = "identity_conflict"
	SignInUserDisabled        = "user_disabled"
	SignInUserInactive        = "user_inactive"
	SignInTooManyGroups       = "too_many_groups"
	SignInInvalidToken        = "invalid_token"
)

// SignInErrors are every sign-in error code.
var SignInErrors = []string{
	SignInStateMismatch, SignInLoginExpired, SignInProviderError, SignInProviderUnavailable,
	SignInRestricted, SignInNoAccess, SignInMFARequired, SignInAuthTooOld, SignInEmailUnverified,
	SignInIdentityConflict, SignInUserDisabled, SignInUserInactive, SignInTooManyGroups, SignInInvalidToken,
}

// UnavailableRetryAfter is the Retry-After of a 503 auth_unavailable: the
// keyring is read again every 30 seconds.
const UnavailableRetryAfter = 30 * time.Second

// AuthError is a refused authentication or authorization: what the API
// answers, and nothing a log line may not hold (no token, no cookie, no
// password).
type AuthError struct {
	// Status is the HTTP status: 401, 403, 409, 421, 422, 429 or 503.
	Status int
	// Code is one of the Code constants.
	Code string
	// Reason details a code: why a session ended (the Reason constants).
	Reason string
	// Message is for people.
	Message string
	// RetryAfter, when set, becomes the Retry-After header (429, 503).
	RetryAfter time.Duration
}

func (e *AuthError) Error() string {
	s := fmt.Sprintf("%d %s", e.Status, e.Code)
	if e.Reason != "" {
		s += " (" + e.Reason + ")"
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}

// ErrNoCredentials is what an Authenticator returns, itself, for a request
// without credentials it takes. Do not change it.
var ErrNoCredentials = &AuthError{
	Status:  http.StatusUnauthorized,
	Code:    CodeUnauthorized,
	Message: "sign in, or send a token (Authorization: Bearer <token>)",
}

// Normalize returns s in Unicode normalization form NFKC. Names, emails,
// groups and domains from identity providers are compared in this form
// (and emails and domains without case).
func Normalize(s string) string { return norm.NFKC.String(s) }
