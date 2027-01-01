// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

// This file holds what the machine of a cluster that claimed a host
// (spec.consumerRef) and meshi's host controller agree on: the name under
// which it asks for an install, and the ID that the server's node gets.

// requesterMachine begins the name of a machine that asks for an operation:
// "machine:<namespace>/<name>". The API gives such a name to nobody: every
// person and every program gets one there that begins with user:, token: or
// proxy:.
const requesterMachine = "machine:"

// consumerKind is the kind of the objects that claim hosts for a cluster and
// ask for installs of them.
const consumerKind = "MeshiMachine"

// HostConsumer names the object that claimed a host, in what outlasts the
// claim. It is known again by its namespace and name: its UID is another one
// after a restore from a backup.
type HostConsumer struct {
	// Namespace is the object's.
	// +kubebuilder:validation:MaxLength=253
	Namespace string `json:"namespace"`
	// Name is the object's.
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
	// UID is the object's when that was written.
	// +optional
	UID types.UID `json:"uid,omitempty"`
}

// ForMachine says whether a machine of a cluster asked for an operation, by
// the name of who asked (OperationRequest.RequestedBy).
func ForMachine(requestedBy string) bool { return strings.HasPrefix(requestedBy, requesterMachine) }

// ConsumerRequester is the name under which the machine that claimed the host
// asks for its install: "machine:<namespace>/<name>". "" for a host that no
// machine claimed, and for a claim that names it incompletely, or so that
// another one could have the same name: nobody installs such a host.
func ConsumerRequester(h *MeshiHost) string {
	c := h.Spec.ConsumerRef
	if c == nil || c.Kind != consumerKind || c.Namespace == "" || c.Name == "" || strings.Contains(c.Namespace+c.Name, "/") {
		return ""
	}
	if c.APIVersion != "" {
		if gv, err := schema.ParseGroupVersion(c.APIVersion); err != nil || gv.Group != GroupVersion.Group {
			return ""
		}
	}
	return requesterMachine + c.Namespace + "/" + c.Name
}

// AskedByConsumer says whether the machine that claimed the host asked for an
// operation.
func AskedByConsumer(h *MeshiHost, requestedBy string) bool {
	return requestedBy != "" && requestedBy == ConsumerRequester(h)
}

// NotConsumerText is why an install that a machine asked for does not run on a
// host: that machine has no claim on it; "" where it has.
func NotConsumerText(h *MeshiHost, requestedBy string) string {
	c := h.Spec.ConsumerRef
	switch {
	case AskedByConsumer(h, requestedBy):
		return ""
	case c == nil:
		return fmt.Sprintf("%s is not claimed: an install that %s asks for runs only on the host that it claimed", Title(h), requestedBy)
	}
	return fmt.Sprintf("%s is claimed by %s %s/%s, and %s asked for the install: it runs only for the machine that claimed the host",
		Title(h), c.Kind, c.Namespace, c.Name, requestedBy)
}

// ConsumerOf names a host's consumer for a record; nil for a host that nobody
// claimed.
func ConsumerOf(h *MeshiHost) *HostConsumer {
	c := h.Spec.ConsumerRef
	if c == nil {
		return nil
	}
	return &HostConsumer{Namespace: c.Namespace, Name: c.Name, UID: c.UID}
}

// Same says whether two records name the same object.
func (c HostConsumer) Same(o HostConsumer) bool {
	return c.Namespace == o.Namespace && c.Name == o.Name
}

// InstallsForConsumer says whether an install that the host's machine asked for
// is requested, waits, runs or cleans up on the host, or left it held: its
// server is half written then, and the next install goes on from there.
func InstallsForConsumer(h *MeshiHost) bool {
	if h.Spec.ConsumerRef == nil {
		return false
	}
	if hold := h.Spec.Hold; hold != nil && hold.Reason == HoldInstall {
		return true
	}
	if op := h.Status.LastOperation; StepsActive(h) && op.Action == ActionInstall && ForMachine(op.RequestedBy) {
		return true
	}
	req, err := ParseOperationRequest(h.Annotations[AnnotationOperation])
	return err == nil && req.Action == ActionInstall && ForMachine(req.RequestedBy)
}

// ProviderID is the ID that the node of a cluster gets for the server it runs
// on (spec.providerID of the Node, and of the objects of Cluster API): the type
// of the account and the ISP's ID of the server, "meshi://hetzner-robot/2345678".
func ProviderID(account ProviderType, serverID string) string {
	return fmt.Sprintf("meshi://%s/%s", account, serverID)
}
