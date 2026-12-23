// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// seenDisks are the hosts of the fake Robot fleet on whose disks the dev
// server has meshi see something: the fake servers let nobody in over
// SSH, so recorded looks stand in for those of an inspection.
var seenDisks = []struct {
	server int
	// look is the recording, of a look made ago before the start.
	look string
	ago  time.Duration
}{
	{fakehetzner.RobotWorker2, inspecttest.DisksData, 12 * time.Minute},
	{fakehetzner.RobotApp, inspecttest.DisksKeep, 5 * time.Minute},
	{fakehetzner.RobotCI, inspecttest.DisksOldSystem, 3 * time.Hour},
	{fakehetzner.RobotAuction, inspecttest.DisksEmpty, 26 * time.Hour},
}

// seedDisks waits for the first sync to bring the hosts of seenDisks in,
// and writes what the looks found as the host controller does: the survey,
// the summary and the condition DisksFree. Nobody decided about them yet.
func seedDisks(ctx context.Context, c client.Client, done <-chan error) error {
	for _, seen := range seenDisks {
		h, err := syncedHost(ctx, c, v1alpha1.HostName(robotAccount, strconv.Itoa(seen.server)), done)
		if err != nil {
			return err
		}
		survey, err := inspecttest.SurveyOf(seen.look)
		if err != nil {
			return fmt.Errorf("the recorded look for host %s: %w", h.Name, err)
		}
		at := time.Now().Add(-seen.ago)
		kept, err := hostdisks.Encode(survey, at, "dev-server")
		if err != nil {
			return fmt.Errorf("the recorded look for host %s: %w", h.Name, err)
		}
		d := &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: h.Namespace, Name: h.Name}}
		if err := controllerutil.SetControllerReference(h, d, c.Scheme()); err != nil {
			return fmt.Errorf("making meshihostdisks %s the host's: %w", d.Name, err)
		}
		if err := c.Create(ctx, d); err != nil {
			return fmt.Errorf("creating meshihostdisks %s: %w", d.Name, err)
		}
		orig := d.DeepCopy()
		d.Status.Survey = kept
		if err := c.Status().Patch(ctx, d, client.MergeFrom(orig)); err != nil {
			return fmt.Errorf("writing meshihostdisks %s: %w", d.Name, err)
		}
		was := h.DeepCopy()
		h.Status.Disks = hostdisks.Summary(survey, at)
		// the condition as the host controller writes it after a look: an
		// inspection, which sets no gate
		v := hostdisks.Free(h, d, time.Now())
		meta.SetStatusCondition(&h.Status.Conditions, metav1.Condition{
			Type: v1alpha1.ConditionDisksFree, Status: v.Status, Reason: v.Reason, Message: v.Message, ObservedGeneration: h.Generation,
		})
		if err := c.Status().Patch(ctx, h, client.MergeFrom(was)); err != nil {
			return fmt.Errorf("writing what is on the disks of host %s: %w", h.Name, err)
		}
	}
	return nil
}
