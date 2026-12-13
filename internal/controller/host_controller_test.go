// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
)

// TestAcceptedRebootIsNotSentAgain: Hetzner Cloud accepts the reboot,
// then refuses the polls of the action for its rate limit. The reboot
// went out, so the operation fails with a message that says so, and
// meshi never sends it again, as it would a reboot the provider refused.
func TestAcceptedRebootIsNotSentAgain(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	cloud := s.cloudAccount(t, ns, "cloud-main", nil, nil)
	s.waitSettled(t, ns, "cloud-main", 8)

	name := cloudHost(fakehetzner.CloudAPI)
	reboots := fmt.Sprintf("/servers/%d/actions/reboot", fakehetzner.CloudAPI)
	cloud.SetActionDuration(time.Minute)
	cloud.RateLimit("/servers/actions/*", 0)
	req := s.requestOperation(t, ns, name, v1alpha1.ActionReboot, false)
	h := s.waitOperation(t, ns, name, req)
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationFailed {
		t.Fatalf("accepted reboot: %+v", op)
	}
	for _, want := range []string{"action reboot was accepted", "waiting for it to finish failed", "rate limit", "check the power before asking again"} {
		if !strings.Contains(op.Message, want) {
			t.Errorf("message %q lacks %q", op.Message, want)
		}
	}
	if n := cloud.Requests(reboots); n != 1 {
		t.Errorf("%d reboots sent, want 1", n)
	}
	s.waitEvent(t, ns, name, EventOperationFailed)

	// the host is reconciled again (another operation), and the reboot
	// stays sent once
	req = s.requestOperation(t, ns, name, v1alpha1.ActionRefresh, false)
	if h = s.waitOperation(t, ns, name, req); h.Status.LastOperation.State != v1alpha1.OperationSucceeded {
		t.Errorf("refresh: %+v", h.Status.LastOperation)
	}
	if n := cloud.Requests(reboots); n != 1 {
		t.Errorf("%d reboots sent after another operation, want 1", n)
	}

	// a reboot refused for the rate limit did not happen: it waits and
	// runs again later
	cloud.ClearFailures()
	cloud.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/servers/*/actions/*", Status: http.StatusTooManyRequests, Code: "rate_limit_exceeded"})
	req = s.requestOperation(t, ns, name, v1alpha1.ActionReboot, false)
	s.waitHost(t, ns, name, "refused reboot waits", func(h *v1alpha1.MeshiHost) error {
		op := h.Status.LastOperation
		switch {
		case op == nil || op.ID != req.ID || op.State != v1alpha1.OperationPending:
			return fmt.Errorf("last operation %+v", op)
		case !strings.Contains(op.Message, "hit the provider's rate limit") || strings.Contains(op.Message, "accepted"):
			return fmt.Errorf("message %q", op.Message)
		case h.Annotations[v1alpha1.AnnotationOperation] == "":
			return errors.New("the waiting request was removed")
		}
		return nil
	})
}

// TestCloudPriceWithDatacenter: a Hetzner Cloud server whose answer
// names a datacenter (fsn1-dc14) is placed there, and priced from its
// type's price at the datacenter's location (fsn1).
func TestCloudPriceWithDatacenter(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	s.cloudAccount(t, ns, "cloud-main", nil, nil)
	s.waitSettled(t, ns, "cloud-main", 8)

	h, err := s.getHost(ns, cloudHost(fakehetzner.CloudDB))
	if err != nil {
		t.Fatal(err)
	}
	if p := h.Status.Price; p == nil || p.Amount != "48.49" || p.Currency != "EUR" || p.Period != "month" {
		t.Errorf("price %+v", p)
	}
	if h.Status.Provider.Location != "fsn1-dc14" || h.Labels[v1alpha1.LabelLocation] != "fsn1-dc14" {
		t.Errorf("location %q, label %q", h.Status.Provider.Location, h.Labels[v1alpha1.LabelLocation])
	}
	if err := cond(h.Status.Conditions, v1alpha1.ConditionDescribed, metav1.ConditionTrue, ReasonDescribed); err != nil {
		t.Error(err)
	}
	details := map[string]string{}
	for _, sec := range h.Status.Details {
		for _, f := range sec.Fields {
			details[sec.Name+"/"+f.Key] = f.Value
		}
	}
	// disks as they are sold, 1000-based
	if details["Location/datacenter"] != "fsn1-dc14" || details["Server/primary_disk"] != "240 GB" {
		t.Errorf("details %v", details)
	}
}
