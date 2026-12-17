// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package audit is meshi's audit log: one JSON line per event on stderr,
// from the logger named "audit", always on. It records sign-ins and their
// failures, sessions, changes of users, bindings and credentials, denied
// requests and every write, with who, from where, what and when (PCI DSS
// 10.2). No secret, password, code, token, cookie or provider token is
// ever in an event; an unknown user name is recorded as a keyed hash.
package audit

import (
	"context"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ofzhur/meshi/internal/auth/authz"
)

// LoggerName is the name of the audit logger: every line carries
// "logger":"audit", so a log pipeline can route it.
const LoggerName = "audit"

// Outcomes.
const (
	Success = "success"
	Failure = "failure"
)

// Event names.
const (
	// The audit logger started, or stops.
	AuditStarted  = "audit.started"
	AuditStopping = "audit.stopping"

	// Sign-ins, with method, provider and reason code.
	LoginSuccess = "auth.login.success"
	LoginFailure = "auth.login.failure"
	// The local MFA step.
	MFASuccess       = "auth.mfa.success"
	MFAFailure       = "auth.mfa.failure"
	RecoveryCodeUsed = "auth.recovery_code.used"
	// Credentials, with the reason a person gave.
	MFAEnrolled          = "auth.mfa.enrolled"
	MFAReset             = "auth.mfa.reset"
	RecoveryCodesRenewed = "auth.recovery_codes.renewed"
	PasswordChanged      = "auth.password.changed"
	PasswordReset        = "auth.password.reset"
	Lockout              = "auth.lockout"
	Unlock               = "auth.unlock"

	// TokenFailure is a failed bearer token: the first 10 per address
	// and minute one by one, the rest aggregated with "count".
	TokenFailure = "auth.token.failure"
	// TokensChanged is a token file that appeared, changed, went away or
	// was refused (too_short), with the first 8 hex digits of its
	// SHA-256.
	TokensChanged = "auth.tokens.changed"
	// SessionFailure is a session cookie that fails the check
	// (invalid_session), aggregated as TokenFailure.
	SessionFailure = "auth.session.failure"
	// Unavailable is the keyring or a user's Secret that could not be
	// read, once a minute while it lasts.
	Unavailable = "auth.unavailable"
	// TokenSession is a token exchanged for a UI session.
	TokenSession = "auth.token.session"
	// Throttled is the first refusal per address and window.
	Throttled        = "auth.throttled"
	ProviderTested   = "auth.provider.tested"
	IdentityConflict = "auth.identity_conflict"
	// ConfigLoaded and ConfigRejected carry the file's SHA-256 and the
	// values below their floor.
	ConfigLoaded   = "auth.config.loaded"
	ConfigRejected = "auth.config.rejected"
	// ExternalChange is a user or binding changed outside meshi's API
	// (the last field manager is not meshi's).
	ExternalChange = "auth.external-change"

	// Sessions; SessionEnded carries the reason (authz.Reason*).
	SessionCreated    = "session.created"
	SessionEnded      = "session.ended"
	SessionMACInvalid = "session.mac_invalid"

	// Users.
	UserCreated     = "user.created"
	UserUpdated     = "user.updated"
	UserDeleted     = "user.deleted"
	UserDisabled    = "user.disabled"
	UserEnabled     = "user.enabled"
	UserDeactivated = "user.deactivated"
	UserReactivated = "user.reactivated"

	// Bindings, with the binding before and after.
	BindingCreated = "binding.created"
	BindingUpdated = "binding.updated"
	BindingDeleted = "binding.deleted"

	// The keyring, with key IDs only.
	KeyringCreated = "keyring.created"
	KeyringRotated = "keyring.rotated"

	// The bootstrap password.
	BootstrapCreated = "bootstrap.created"
	BootstrapUsed    = "bootstrap.used"
	BootstrapExpired = "bootstrap.expired"

	// AccessDenied is every 403: permission, namespace, path.
	AccessDenied = "access.denied"
	// APIWrite is every write to accounts, hosts and OS profiles,
	// successful or not: method, path, target, status.
	APIWrite = "api.write"
	// APIRead is every read, with audit.reads only.
	APIRead = "api.read"

	// Operations on hosts that ended, recorded by the host controller
	// (actor meshi:host-controller) when the host's history records
	// them: action, operationID, requestedBy, force, params, the message
	// and, for an operation of several steps, the step it ended at and
	// how its cleanup went.
	OperationSucceeded = "operation.succeeded"
	OperationFailed    = "operation.failed"
	// OperationCancelled is an operation that ended cancelled: its
	// request was removed or replaced while it ran, or withdrawn before
	// it ran.
	OperationCancelled = "operation.cancelled"
)

// Events are every event name.
var Events = []string{
	AuditStarted, AuditStopping,
	LoginSuccess, LoginFailure, MFASuccess, MFAFailure, RecoveryCodeUsed,
	MFAEnrolled, MFAReset, RecoveryCodesRenewed, PasswordChanged, PasswordReset,
	Lockout, Unlock, TokenFailure, TokensChanged, SessionFailure, Unavailable,
	TokenSession, Throttled, ProviderTested, IdentityConflict,
	ConfigLoaded, ConfigRejected, ExternalChange,
	SessionCreated, SessionEnded, SessionMACInvalid,
	UserCreated, UserUpdated, UserDeleted, UserDisabled, UserEnabled, UserDeactivated, UserReactivated,
	BindingCreated, BindingUpdated, BindingDeleted,
	KeyringCreated, KeyringRotated,
	BootstrapCreated, BootstrapUsed, BootstrapExpired,
	AccessDenied, APIWrite, APIRead,
	OperationSucceeded, OperationFailed, OperationCancelled,
}

// Event is one line of the audit log.
type Event struct {
	// Time of the event, in UTC.
	Time time.Time `json:"time"`
	// Event is the event's name: "auth.login.success".
	Event string `json:"event"`
	// Outcome is success or failure.
	Outcome string `json:"outcome"`
	// Actor is who did it.
	Actor Actor `json:"actor"`
	// Source is where the request came from.
	Source Source `json:"source"`
	// RequestID is the request's ID, which error pages show as reference.
	RequestID string `json:"requestID,omitempty"`
	// Target is what was acted on.
	Target *Target `json:"target,omitempty"`
	// Reason is a code, or the reason a person gave.
	Reason string `json:"reason,omitempty"`
	// Details are more facts, never a secret: "method", "provider",
	// "count", a binding before and after.
	Details map[string]string `json:"details,omitempty"`
}

// Actor is who did what an event records.
type Actor struct {
	// Name is the principal's name, "kubernetes:<field manager>" for a
	// change made outside meshi's API, or a component of meshi
	// ("meshi:keyring").
	Name string `json:"name"`
	// Kind is the principal's kind (User, Token, Proxy, Anonymous), or
	// Kubernetes, or System.
	Kind string `json:"kind"`
	// Method is how the principal signed in.
	Method string `json:"method,omitempty"`
	// Provider is the identity provider's ID.
	Provider string `json:"provider,omitempty"`
	// SessionID is the session's name.
	SessionID string `json:"session,omitempty"`
}

// Actor kinds besides authz.Kind.
const (
	// KindKubernetes is someone who changed an object with kubectl or
	// another client of the Kubernetes API.
	KindKubernetes = "Kubernetes"
	// KindSystem is meshi itself: the keyring rotation, the bootstrap,
	// the clean-up of sessions, the host controller.
	KindSystem = "System"
)

// ActorOf is the actor of a principal; a nil principal is anonymous.
func ActorOf(p *authz.Principal) Actor {
	if p == nil {
		return Actor{Name: authz.NameAnonymous, Kind: string(authz.KindAnonymous)}
	}
	return Actor{Name: p.Name, Kind: string(p.Kind), Method: string(p.Method), Provider: p.Provider, SessionID: p.SessionID}
}

// SystemActor is meshi's component named name ("keyring", "bootstrap").
func SystemActor(name string) Actor {
	return Actor{Name: "meshi:" + name, Kind: KindSystem}
}

// Source is where a request came from.
type Source struct {
	// Address is the source address: the peer, or the right-most address
	// in X-Forwarded-For that is not a trusted proxy.
	Address string `json:"address,omitempty"`
}

// NewSource is the source of a request from address.
func NewSource(address string) Source {
	return Source{Address: address}
}

// Truncate cuts s to at most n bytes without splitting a character.
func Truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// Target is what an event acted on.
type Target struct {
	// Kind of the target: MeshiUser, MeshiRoleBinding, MeshiSession,
	// MeshiAccount, MeshiHost, Secret, Provider.
	Kind string `json:"kind"`
	// Namespace of the target, if it has one.
	Namespace string `json:"namespace,omitempty"`
	// Name of the target.
	Name string `json:"name"`
}

// Recorder records audit events. A failed write is counted
// (meshi_audit_write_errors_total), never returned: meshi goes on serving.
type Recorder interface {
	Record(ctx context.Context, e Event)
}

// RecorderFunc is a function that is a Recorder.
type RecorderFunc func(ctx context.Context, e Event)

// Record calls f(ctx, e).
func (f RecorderFunc) Record(ctx context.Context, e Event) { f(ctx, e) }

// NopRecorder records nothing.
type NopRecorder struct{}

// Record does nothing.
func (NopRecorder) Record(context.Context, Event) {}

// MemoryRecorder keeps the events it records, for tests. The zero value
// is ready to use.
type MemoryRecorder struct {
	mu     sync.Mutex
	events []Event
}

// Record keeps e.
func (m *MemoryRecorder) Record(_ context.Context, e Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, e)
}

// Events returns the events recorded so far, oldest first.
func (m *MemoryRecorder) Events() []Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.events)
}

// Named returns the events of that name, oldest first.
func (m *MemoryRecorder) Named(name string) []Event {
	var out []Event
	for _, e := range m.Events() {
		if e.Event == name {
			out = append(out, e)
		}
	}
	return out
}

// Reset forgets the events recorded so far.
func (m *MemoryRecorder) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = nil
}
