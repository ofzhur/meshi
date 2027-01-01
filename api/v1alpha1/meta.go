// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Domain is the prefix of meshi's labels, annotations and finalizers.
const Domain = "meshi.zhurko.de"

// System labels: the sync worker sets them on every MeshiHost and keeps
// them current (the host controller also sets a missing LabelArch when
// an operation finds the architecture); operators cannot set or remove
// them (the API refuses keys under Domain).
const (
	LabelAccount  = Domain + "/account"
	LabelProvider = Domain + "/provider"
	LabelServerID = Domain + "/server-id"
	LabelKind     = Domain + "/kind"
	LabelLocation = Domain + "/location"
	LabelProduct  = Domain + "/product"
	LabelArch     = Domain + "/arch"
	// LabelManagedBy (value ManagedByMeshi), with LabelAccount naming
	// the account, marks a Secret meshi created for an account; it is
	// owned by the account and goes with it. With LabelHost instead, it
	// marks a Secret that meshi made for a host.
	LabelManagedBy = Domain + "/managed-by"
	// LabelHost, with LabelManagedBy, names the host (LabelValue) that
	// meshi made a Secret for: <host>-login or <host>-install, which is owned
	// by the host and goes with it. It is a label of Secrets, not of hosts.
	LabelHost = Domain + "/host"
)

// ManagedByMeshi is the value of LabelManagedBy on the Secrets meshi
// creates for accounts (the API's <account>-credentials and
// <account>-ssh) and for hosts (<host>-login).
const ManagedByMeshi = "meshi"

// Annotations.
const (
	// AnnotationSyncRequested on a MeshiAccount asks for a sync now; any
	// new value does (the API writes the time). The account's
	// status.lastSyncRequest records the value it answered.
	AnnotationSyncRequested = Domain + "/sync-requested"
	// AnnotationOperation on a MeshiHost asks for an operation: its value
	// is an OperationRequest in JSON. The host controller runs it, records
	// it in status.lastOperation and removes the annotation.
	AnnotationOperation = Domain + "/operation"
	// AnnotationHostLabels on a MeshiHost lists, sorted and
	// comma-separated, the label keys the sync worker put on it from its
	// account's hostLabels, so that it can remove those the account no
	// longer has. Only the sync worker writes it.
	AnnotationHostLabels = Domain + "/host-labels"
	// AnnotationSSHKey on a MeshiAccount says who made the key the API
	// last wrote into the account's Secret <account>-ssh, and which key
	// that is: "generated SHA256:..." for a key meshi made, "given
	// SHA256:..." for one somebody gave (the SHA256 fingerprint of its
	// public half). The API writes it with every key it writes into that
	// Secret and removes it when the account stops naming the Secret. A
	// key is meshi's own only while the Secret is the one meshi manages
	// for the account and its key has the fingerprint the annotation
	// names after "generated" (internal/sshkey).
	AnnotationSSHKey = Domain + "/ssh-key"
)

// Values of AnnotationSSHKey: the word, a space, the key's SHA256
// fingerprint.
const (
	SSHKeyGenerated = "generated"
	SSHKeyGiven     = "given"
)

// Condition types.
const (
	// ConditionReady (MeshiAccount): the credentials resolved, the
	// provider was built, and the provider did not refuse the
	// credentials (False with reason AuthenticationFailed when it did).
	ConditionReady = "Ready"
	// ConditionSynced (MeshiAccount): the last listing went through.
	ConditionSynced = "Synced"
	// ConditionListed (MeshiHost): the account's last successful listing
	// had the server.
	ConditionListed = "Listed"
	// ConditionDescribed (MeshiHost): the provider's details were read.
	ConditionDescribed = "Described"
	// ConditionInspected (MeshiHost): an SSH inspection went through.
	ConditionInspected = "Inspected"
	// ConditionAcquired (MeshiHost): acquisition does not keep the host
	// from being Available (the Acquired... reasons).
	ConditionAcquired = "Acquired"
	// ConditionDeleting (MeshiHost): the object is being deleted, and stays until
	// its server was given back. Only a deleted host that is claimed has it.
	ConditionDeleting = "Deleting"
	// ConditionValid (MeshiOSProfile): meshi's ump takes the profile;
	// Unknown while the storage whose entries it names cannot be read.
	ConditionValid = "Valid"
)

// Secret keys.
const (
	// SSHPrivateKey is the key of the private key in an inspection
	// Secret, as in kubernetes.io/ssh-auth Secrets, and in the Secret of a
	// host's own login.
	SSHPrivateKey = "ssh-privatekey"
	// SSHPassword is the key of the login password in an inspection
	// password Secret, as in Secrets of type kubernetes.io/basic-auth, and
	// in the Secret of a host's own login.
	SSHPassword = "password"
)

// IsSystemLabel says whether a label key is meshi's own.
func IsSystemLabel(key string) bool {
	return key == Domain || strings.HasPrefix(key, Domain+"/") || strings.HasSuffix(strings.SplitN(key, "/", 2)[0], "."+Domain)
}

// OperationRequest is the value of the operation annotation.
//
// +kubebuilder:object:generate=false
type OperationRequest struct {
	// ID identifies the request; a new request needs a new ID.
	ID string `json:"id"`
	// Action is one of Actions.
	Action string `json:"action"`
	// RequestedBy is who asked: the API writes the principal's name
	// ("user:alice", "token:admin", "proxy:alice@example.com",
	// "anonymous"); kubectl users write what they like.
	RequestedBy string `json:"requestedBy,omitempty"`
	// RequestedAt is when, RFC 3339.
	RequestedAt time.Time `json:"requestedAt"`
	// Force lets a power action through on a claimed host.
	Force bool `json:"force,omitempty"`
	// Params are the action's parameters, strings by name (set-rdns: ip
	// and name; accept and hold: note; inspect: folders; release: disks;
	// acquire-rescue: then); an action that takes none has none. They are no
	// secrets: anyone who reads the host reads them.
	// CheckParams says what an action takes; a meshi older than the field
	// ignores it.
	Params map[string]string `json:"params,omitempty"`
	// Reason is why meshi asked for it by itself, where that needs a word:
	// ReasonRestarted or ReasonNewServer. A meshi older than the field ignores
	// it.
	Reason string `json:"reason,omitempty"`
}

// ParseOperationRequest reads an operation annotation's value and checks
// the action and its parameters, which it returns as the action uses
// them (CheckParams).
func ParseOperationRequest(value string) (*OperationRequest, error) {
	var r OperationRequest
	if err := json.Unmarshal([]byte(value), &r); err != nil {
		return nil, fmt.Errorf("operation request: %w", err)
	}
	if r.ID == "" {
		return nil, fmt.Errorf("operation request: id is empty")
	}
	if !slices.Contains(Actions, r.Action) {
		return nil, fmt.Errorf("operation request: unknown action %q (known: %s)", r.Action, strings.Join(Actions, ", "))
	}
	params, problems := CheckParams(r.Action, r.Params)
	if len(problems) > 0 {
		return nil, fmt.Errorf("operation request: %w", problems)
	}
	r.Params = params
	return &r, nil
}

// LostClocks is how far the clock of a meshi that took a request may be ahead of
// that of the database, which says when it lost its last changes.
const LostClocks = time.Minute

// MayHaveBegun says of a request that no record on its host speaks of whether its
// operation may have begun all the same, and have done something to the server: the
// database lost its last changes at lostAt, after the request was made, and the
// record may be among them. A give-back does not count: it begins anew, and looks at
// everything itself.
func (r *OperationRequest) MayHaveBegun(lostAt time.Time) bool {
	info, _ := LookupAction(r.Action)
	return (info.MultiStep() && r.Action != ActionGiveBack || IsPowerAction(r.Action)) && !r.RequestedAt.After(lostAt.Add(LostClocks))
}

// String renders the request as the annotation's value.
func (r OperationRequest) String() string {
	b, _ := json.Marshal(r)
	return string(b)
}

// IsPowerAction says whether an action changes a host's power.
func IsPowerAction(action string) bool { return slices.Contains(PowerActions, action) }

// StepsActive says whether an operation of several steps is under way on
// a host, forward or cleanup: its lastOperation is Running with a step.
// Its request may be gone (cancelled: it cleans up).
func StepsActive(h *MeshiHost) bool {
	op := h.Status.LastOperation
	return op != nil && op.State == OperationRunning && op.Step != ""
}

// OperationActive says whether a host has an operation requested or
// under way: a request in its operation annotation, or StepsActive.
func OperationActive(h *MeshiHost) bool {
	return h.Annotations[AnnotationOperation] != "" || StepsActive(h)
}

// HostName is the name of the MeshiHost of a server: the account's name
// and the server's ID, "robot-main-2345678". An ID that is not a valid
// name part as it is gets a hash of itself appended to its sanitized form.
func HostName(account, serverID string) string {
	part := sanitize(serverID)
	if part != serverID || part == "" {
		sum := sha256.Sum256([]byte(serverID))
		part = strings.Trim(part+"-"+hex.EncodeToString(sum[:])[:8], "-")
	}
	return cutName(account + "-" + part)
}

// cutName is an object's name; one that is longer than Kubernetes takes is
// cut and ends in 8 hexadecimal digits of its hash.
func cutName(name string) string {
	if len(name) <= validation.DNS1123SubdomainMaxLength {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return strings.TrimRight(name[:validation.DNS1123SubdomainMaxLength-9], "-.") + "-" + hex.EncodeToString(sum[:])[:8]
}

// LabelValue makes a label value of s: characters a label value may not
// have become '-', and it is cut to 63 characters; "" when nothing is left.
func LabelValue(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	v := b.String()
	if len(v) > validation.LabelValueMaxLength {
		v = v[:validation.LabelValueMaxLength]
	}
	return strings.Trim(v, "-_.")
}

// sanitize lower-cases s and turns what a DNS-1123 label may not hold
// into '-'.
func sanitize(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// ComputePhase is a host's phase from its spec and conditions, the first
// that applies: Archived when spec.archive is set (whatever the listing
// says), Missing when the last listing did not have it, then Claimed,
// Held (spec.hold), Maintenance, Pending until its details were read
// once, Pending while acquisition keeps it (its Acquired condition is
// there and False), Pending while something else keeps it, else Available.
// A host without the Acquired condition is one no sync has seen since meshi
// has acquisitions: it keeps the phase it had.
//
// What else keeps it depends on its InRescue condition, which the hosts have
// whose account wants them to wait in the ISP's rescue system. Without it, a
// host is Pending while it waits for a decision about its disks
// (status.disks.gate is set and its DisksFree condition is not True); without
// the gate it keeps its phase whatever is on its disks. With it, a host is
// Pending while the condition is not True, while nobody decided about disks
// that are not blank, and while an install with a decision that keeps the data
// cannot start in the rescue system (installableFrom).
func ComputePhase(h *MeshiHost) HostPhase {
	return phaseWith(h, InRescueCondition(h))
}

// PhaseWithoutRescue is the phase that a host would have if its account did
// not ask that its server waits in the rescue system.
func PhaseWithoutRescue(h *MeshiHost) HostPhase { return phaseWith(h, nil) }

func phaseWith(h *MeshiHost, inRescue *metav1.Condition) HostPhase {
	if h.Spec.Archive != nil {
		return HostArchived
	}
	if c := meta.FindStatusCondition(h.Status.Conditions, ConditionListed); c != nil && c.Status == "False" {
		return HostMissing
	}
	switch {
	case h.Spec.ConsumerRef != nil:
		return HostClaimed
	case IsHeld(h):
		return HostHeld
	case h.Spec.Maintenance:
		return HostMaintenance
	case h.Status.DetailsUpdated == nil, AwaitsAcquisition(h):
		return HostPending
	case inRescue != nil && !installableFrom(h, inRescue), inRescue == nil && DisksGated(h):
		return HostPending
	}
	return HostAvailable
}

// AppendHistory adds entries to the end of a host's status.history and
// drops the oldest beyond MaxHistory.
func AppendHistory(h *MeshiHost, entries ...HistoryEntry) {
	hist := append(h.Status.History, entries...)
	if n := len(hist) - MaxHistory; n > 0 {
		hist = append([]HistoryEntry(nil), hist[n:]...)
	}
	h.Status.History = hist
}

// Where a host's effective price and date come from.
const (
	// SourceManual: spec.price or spec.since, set by hand.
	SourceManual = "manual"
	// SourceProvider: status.price, the provider's.
	SourceProvider = "provider"
	// SourceFirstSeen: the date of status.firstSeen.
	SourceFirstSeen = "firstSeen"
)

// DateLayout is the layout of spec.since and of the dates Since returns.
const DateLayout = "2006-01-02"

// EffectivePrice is what a host costs: spec.price where it is set
// (source SourceManual), else status.price (SourceProvider); nil and ""
// without either. The price is a copy.
func EffectivePrice(h *MeshiHost) (*Price, string) {
	if p := h.Spec.Price; p != nil {
		return &Price{Amount: p.Amount, Currency: p.Currency, Period: p.Period}, SourceManual
	}
	if p := h.Status.Price; p != nil {
		out := *p
		return &out, SourceProvider
	}
	return nil, ""
}

// Since is when a host's server came, a date (DateLayout): spec.since
// where it is set (source SourceManual), else the UTC date of
// status.firstSeen (SourceFirstSeen); "" and "" without either. Never
// the object's creation, which says when the object was made.
func Since(h *MeshiHost) (string, string) {
	if h.Spec.Since != "" {
		return h.Spec.Since, SourceManual
	}
	if t := h.Status.FirstSeen; t != nil && !t.IsZero() {
		return t.UTC().Format(DateLayout), SourceFirstSeen
	}
	return "", ""
}

// IsAccountOwner says whether an owner reference names a MeshiAccount:
// the sync worker makes a host's account its controller, and an archived
// host has none, so that it outlives its account.
func IsAccountOwner(ref metav1.OwnerReference) bool {
	gv, err := schema.ParseGroupVersion(ref.APIVersion)
	return err == nil && ref.Kind == "MeshiAccount" && gv.Group == GroupVersion.Group
}

// NewArchive is the spec.archive that archives a host now: who, when and
// why, with the host's effective price and date at this moment.
func NewArchive(h *MeshiHost, reason, by string, at time.Time) *HostArchive {
	a := &HostArchive{Reason: reason, ArchivedBy: by, ArchivedAt: metav1.NewTime(at)}
	a.Price, a.PriceSource = EffectivePrice(h)
	a.Since, a.SinceSource = Since(h)
	return a
}

// FormatAmount writes an amount as a decimal string with at least two
// decimals: 39 is "39.00", 0.0119 is "0.0119".
func FormatAmount(amount float64) string {
	s := strconv.FormatFloat(amount, 'f', -1, 64)
	switch i := strings.IndexByte(s, '.'); {
	case i < 0:
		s += ".00"
	case len(s)-i == 2:
		s += "0"
	}
	return s
}
