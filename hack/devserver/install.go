// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
)

// installedHost is the host on which the dev server has meshi have
// installed a system: the arm64 server of the fake Robot fleet, which
// neither the screenshots nor the other tests use. The fake servers let
// nobody in over SSH, so no install of the dev server gets that far; a
// recorded one stands in for it.
var installedHost = v1alpha1.HostName(robotAccount, strconv.Itoa(fakehetzner.RobotArm))

// The install the dev server records: its operation ID, the profile from
// the dev server's copy of ump's storage, and the new system's name, which
// is not the server's reverse DNS, so that the host page offers to point
// it there.
const (
	seededInstallID   = "0d5e7ed1a57a1100"
	seededProfile     = "ubuntu-24.04"
	seededHostname    = "shop-01.example.com"
	seededSystem      = "Ubuntu 24.04 LTS"
	seededInstallTook = 9 * time.Minute
)

// seedInstall waits for the first sync to bring installedHost in, and
// records an install on it as the host controller does when one ends
// well: the hold of the install, by the dev server, and its Succeeded
// entry in status.installs. The host is Held, its page shows the Installs
// panel and Release…, and nothing has run.
func seedInstall(ctx context.Context, c client.Client, done <-chan error) error {
	h, err := syncedHost(ctx, c, installedHost, done)
	if err != nil {
		return err
	}
	finished := time.Now().Add(-40 * time.Minute)
	orig := h.DeepCopy()
	h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInstall, OperationID: seededInstallID, By: "dev-server", At: new(metav1.NewTime(finished))}
	if err := c.Patch(ctx, h, client.MergeFrom(orig)); err != nil {
		return fmt.Errorf("holding host %s/%s: %w", namespace, installedHost, err)
	}
	was := h.DeepCopy()
	h.Status.Installs = append(h.Status.Installs, v1alpha1.HostInstall{
		OperationID:   seededInstallID,
		Profile:       seededProfile,
		ProfileSource: v1alpha1.ProfilePublished,
		Hostname:      seededHostname,
		System:        seededSystem,
		Admin:         "ump",
		RescueVersion: "2026.12.16",
		ImageVersion:  "2026.12.01",
		Way:           string(disks.WayErase),
		Decision:      strings.Repeat("5e", 32),
		By:            "dev-server",
		StartedAt:     new(metav1.NewTime(finished.Add(-seededInstallTook))),
		FinishedAt:    new(metav1.NewTime(finished)),
		State:         v1alpha1.InstallSucceeded,
		Message:       fmt.Sprintf("%s is installed as %s. Held until someone releases it", seededSystem, seededHostname),
	})
	if err := c.Status().Patch(ctx, h, client.MergeFrom(was)); err != nil {
		return fmt.Errorf("recording the install on host %s/%s: %w", namespace, installedHost, err)
	}
	return nil
}
