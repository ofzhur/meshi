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
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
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
	// owned by the account and goes with it.
	LabelManagedBy = Domain + "/managed-by"
)

// ManagedByMeshi is the value of LabelManagedBy on the Secrets meshi
// creates for accounts (the API's <account>-credentials and
// <account>-ssh).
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
)

// Secret keys.
const (
	// SSHPrivateKey is the key of the private key in an inspection
	// Secret, as in kubernetes.io/ssh-auth Secrets.
	SSHPrivateKey = "ssh-privatekey"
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
}

// ParseOperationRequest reads an operation annotation's value and checks
// the action.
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
	return &r, nil
}

// String renders the request as the annotation's value.
func (r OperationRequest) String() string {
	b, _ := json.Marshal(r)
	return string(b)
}

// IsPowerAction says whether an action changes a host's power.
func IsPowerAction(action string) bool { return slices.Contains(PowerActions, action) }

// HostName is the name of the MeshiHost of a server: the account's name
// and the server's ID, "robot-main-2345678". An ID that is not a valid
// name part as it is gets a hash of itself appended to its sanitized form.
func HostName(account, serverID string) string {
	part := sanitize(serverID)
	if part != serverID || part == "" {
		sum := sha256.Sum256([]byte(serverID))
		part = strings.Trim(part+"-"+hex.EncodeToString(sum[:])[:8], "-")
	}
	name := account + "-" + part
	if len(name) > validation.DNS1123SubdomainMaxLength {
		sum := sha256.Sum256([]byte(name))
		name = strings.TrimRight(name[:validation.DNS1123SubdomainMaxLength-9], "-.") + "-" + hex.EncodeToString(sum[:])[:8]
	}
	return name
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

// ComputePhase is a host's phase from its spec and conditions: Missing
// when the last listing did not have it, then Claimed, Maintenance,
// Pending until its details were read once, else Available.
func ComputePhase(h *MeshiHost) HostPhase {
	if c := meta.FindStatusCondition(h.Status.Conditions, ConditionListed); c != nil && c.Status == "False" {
		return HostMissing
	}
	switch {
	case h.Spec.ConsumerRef != nil:
		return HostClaimed
	case h.Spec.Maintenance:
		return HostMaintenance
	case h.Status.DetailsUpdated == nil:
		return HostPending
	}
	return HostAvailable
}
