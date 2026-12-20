// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// TestInstallWrites: what an install writes, which the database store
// keeps row by row. The host's MeshiHostDisks is written as often whatever
// how long the installer runs: the look, the check before the first write,
// the decision taken and what it writes to, the look afterwards and the
// decision gone. What a step found and its progress go with the step's own
// record of the host: a look again writes it once at most.
func TestInstallWrites(t *testing.T) {
	s := needSuite(t)
	type count struct{ writes, disks, reconciles int }
	install := func(t *testing.T, runTime time.Duration) count {
		d := s.installHost(t, rescueSetup{typ: robotType, machine: func(o *installtest.Options) { o.RunTime = runTime }})
		d.keepSurvey()
		d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
		reconciles := 1
		h := d.until("", func(*v1alpha1.MeshiHost) bool { reconciles++; return false })
		if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
			t.Fatalf("ended %s: %s", op.State, op.Message)
		}
		if d.usedBy != 1 {
			t.Errorf("%d writes marked the decision", d.usedBy)
		}
		return count{writes: d.writes, disks: d.diskWrites, reconciles: reconciles}
	}
	quick := install(t, 50*time.Millisecond)
	slow := install(t, 2*time.Second)
	t.Logf("quick %+v, slow %+v", quick, slow)
	if quick.disks != slow.disks || quick.disks > 6 {
		t.Errorf("the host's disks were written %d and %d times", quick.disks, slow.disks)
	}
	if more := slow.reconciles - quick.reconciles; slow.writes-quick.writes > max(more, 0) {
		t.Errorf("%d more writes of the host for %d more looks", slow.writes-quick.writes, more)
	}
}
