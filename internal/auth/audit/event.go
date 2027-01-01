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
	// MFAEnrollmentStarted is a new authenticator app that a person begins to
	// set up right after a sign-in with a recovery code, or may not.
	MFAEnrollmentStarted = "auth.mfa.enrollment.started"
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
	// TokenRotated is a new shared token that a command made.
	TokenRotated = "auth.token.rotated"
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
	// KeyringReplaced is a keyring with a new key and none of the old ones,
	// which a command made: every session ended.
	KeyringReplaced = "keyring.replaced"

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

	// A terminal on a host (docs/security.md, "The terminal"). Nothing that was
	// typed or shown is in them.
	//
	// ShellOpened is one that a person asked for, whether it opened or not: its
	// id, the login, the host key and whether the person confirmed it now, meshi's
	// own address of the connection, the proof of the second factor, and when it
	// ends at the latest; or the reason why it did not open.
	ShellOpened = "shell.opened"
	// ShellClosed is the end of one that opened: the id, the reason, how long it
	// was open and the bytes in each direction.
	ShellClosed = "shell.closed"

	// Operations on hosts that ended, recorded by the host controller
	// (actor meshi:host-controller) when the host's history records
	// them: action, operationID, requestedBy, reason, force, params, the message
	// and, for an operation of several steps, the step it ended at and
	// how its cleanup went.
	OperationSucceeded = "operation.succeeded"
	OperationFailed    = "operation.failed"
	// OperationCancelled is an operation that ended cancelled: its
	// request was removed or replaced while it ran, or withdrawn before
	// it ran.
	OperationCancelled = "operation.cancelled"

	// AccountKeyRegistered is the public half of an account's SSH key that
	// a sync registered at the ISP (actor meshi:account-controller): the
	// provider type, the key's name there and its SHA256 fingerprint.
	AccountKeyRegistered = "account.key.registered"

	// DisksDecided is a decision about a server's disks that a person
	// saved through the API, or that a release with disks=free wrote (by
	// the host controller, with the operation and requestedBy): its way,
	// source, free, hash, and how many things it loses, how much they hold
	// and up to 20 of their names; never a folder's name.
	// DisksDecisionRemoved is one taken back, through the API or by a
	// release with disks=ask.
	DisksDecided         = "disks.decided"
	DisksDecisionRemoved = "disks.decision-removed"

	// GiveBackOrdered is a claimed host that is to be given back, once for each
	// order, as the host controller first sees it (actor meshi:host-controller):
	// the consumer whose claim it is, disks (Erase or Keep), and what the order
	// says of itself: by, at, provisioned. GiveBackEnded is the end of the claim:
	// the consumer, erased, held, the operation, and what became of the disks. A
	// person who gave up comes before that as GiveBackGivenUp. Who wrote the
	// order is in the cluster's own audit log.
	GiveBackOrdered = "giveback.ordered"
	GiveBackEnded   = "giveback.ended"
	GiveBackGivenUp = "giveback.given-up"

	// HostClaimed is a host that a machine of a cluster claimed (actor
	// meshi:cluster-machines): the consumer. Its install is an operation, and has the
	// events of one. HostConsumerGone is a claim that nobody cares for any more, once
	// each time that meshi finds it: the consumer, and the reason of the host's
	// condition ConsumerFound. Nothing is done to the server then.
	HostClaimed      = "host.claimed"
	HostConsumerGone = "host.consumer-gone"

	// DatabaseChangesLost is a database on a PostgreSQL server that may lack
	// changes which were answered: another server has taken over, or a backup was
	// put back. One process records it (actor meshi:database): why, and lostAt and
	// the time of the last change that is there, by the clock of the database.
	DatabaseChangesLost = "database.changes-lost"

	// What meshi's commands change (internal/command), besides the events
	// above that they share with the API.
	//
	// SecretSet is a value that was written into a Secret of meshi's
	// namespace: the Secret and the key, never the value.
	SecretSet = "secret.set"
	// HostKeyForgotten is a server's SSH host key that meshi no longer
	// knows, with its fingerprint.
	HostKeyForgotten = "host.key.forgotten"
	// DatabaseRestored is a backup that took the database's place.
	DatabaseRestored = "database.restored"
	// DatabaseKeyAdded is a new key for a database on a PostgreSQL server that
	// seals nothing yet: the first of the two runs of a change of the key.
	DatabaseKeyAdded = "database.key.added"
	// DatabaseKeyRotated is a new key for the secrets in the database, with
	// the ids of the new key and of those that went, or that nothing needs any
	// more where several machines have copies of the key file.
	DatabaseKeyRotated = "database.key.rotated"
	// DatabaseKeyForgotten is a lost key of the database: the secrets that
	// only it could open are deleted. It has the ids of the lost key and of
	// a new one, how many secrets went, and for a database in a file the copy
	// from before.
	DatabaseKeyForgotten = "database.key.forgotten"
)

// Events are every event name.
var Events = []string{
	AuditStarted, AuditStopping,
	LoginSuccess, LoginFailure, MFASuccess, MFAFailure, RecoveryCodeUsed,
	MFAEnrollmentStarted, MFAEnrolled, MFAReset, RecoveryCodesRenewed, PasswordChanged, PasswordReset,
	Lockout, Unlock, TokenFailure, TokensChanged, TokenRotated, SessionFailure, Unavailable,
	TokenSession, Throttled, ProviderTested, IdentityConflict,
	ConfigLoaded, ConfigRejected, ExternalChange,
	SessionCreated, SessionEnded, SessionMACInvalid,
	UserCreated, UserUpdated, UserDeleted, UserDisabled, UserEnabled, UserDeactivated, UserReactivated,
	BindingCreated, BindingUpdated, BindingDeleted,
	KeyringCreated, KeyringRotated, KeyringReplaced,
	BootstrapCreated, BootstrapUsed, BootstrapExpired,
	AccessDenied, APIWrite, APIRead,
	ShellOpened, ShellClosed,
	OperationSucceeded, OperationFailed, OperationCancelled,
	AccountKeyRegistered,
	DisksDecided, DisksDecisionRemoved,
	GiveBackOrdered, GiveBackEnded, GiveBackGivenUp,
	HostClaimed, HostConsumerGone,
	DatabaseChangesLost,
	SecretSet, HostKeyForgotten, DatabaseRestored, DatabaseKeyAdded, DatabaseKeyRotated, DatabaseKeyForgotten,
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
	// Reason is a code, the reason a person gave, or the command of meshi's
	// that a person ran without one.
	Reason string `json:"reason,omitempty"`
	// Details are more facts, never a secret: "method", "provider",
	// "count", a binding before and after.
	Details map[string]string `json:"details,omitempty"`
}

// Actor is who did what an event records.
type Actor struct {
	// Name is the principal's name, "kubernetes:<field manager>" for a
	// change made outside meshi's API, "os:<user>" for one made with a
	// command of meshi's, or a component of meshi ("meshi:keyring").
	Name string `json:"name"`
	// Kind is the principal's kind (User, Token, Proxy, Anonymous), or
	// Kubernetes, or OSUser, or System.
	Kind string `json:"kind"`
	// Method is how the principal signed in.
	Method string `json:"method,omitempty"`
	// Provider is the identity provider's ID.
	Provider string `json:"provider,omitempty"`
	// SessionID is the session's name.
	SessionID string `json:"session,omitempty"`
	// SudoUser is who became the operating system's user in Name with sudo.
	// It is what sudo has told the command, and what anybody who runs it as
	// that user can tell it too: meshi cannot check it.
	SudoUser string `json:"sudoUser,omitempty"`
}

// Actor kinds besides authz.Kind.
const (
	// KindKubernetes is someone who changed an object with kubectl or
	// another client of the Kubernetes API.
	KindKubernetes = "Kubernetes"
	// KindOSUser is a user of the operating system who ran one of meshi's
	// commands.
	KindOSUser = "OSUser"
	// KindSystem is meshi itself: the keyring rotation, the bootstrap,
	// the clean-up of sessions, the account and the host controller.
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

// OSActor is the operating system's user name who ran a command of
// meshi's. sudoUser is who says to have used sudo for that, or empty.
func OSActor(name, sudoUser string) Actor {
	return Actor{Name: "os:" + Truncate(name, 128), Kind: KindOSUser, SudoUser: Truncate(sudoUser, 128)}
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
	// MeshiAccount, MeshiHost, Secret, Provider, Token, Database.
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
