// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// TestHostileServerKeepsNoWorker: a server that breaks the SSH protocol on purpose fails
// its operation once the time is over, and the worker goes on to the next host.
func TestHostileServerKeepsNoWorker(t *testing.T) {
	for _, tt := range []struct{ action, command, message string }{
		{v1alpha1.ActionInspect, inspect.Command, "the inspection script did not finish in time"},
		{v1alpha1.ActionAcquire, inspect.AcquireCommand, "the acquisition script did not finish in time"},
	} {
		t.Run(tt.action, func(t *testing.T) {
			g := newGate(t, []int{101, 102}, nil, nil)
			g.discover(101, 102)
			sshd := startSSH(t, inspecttest.AcquireAMDRyzenNVMe)
			g.logsInTo(sshd)
			held := make(chan struct{})
			sshd.SetHostile(inspecttest.Hostile{Started: func(command string, ch ssh.Channel, conn ssh.Conn) {
				if command == tt.command {
					inspecttest.Nonsense(ch, "exit-status")
					time.Sleep(200 * time.Millisecond) // for what came to be read
					close(held)
					_ = conn.Wait()
				}
			}})
			g.inspect = func(ctx context.Context, target inspect.Target) (*inspect.Result, error) {
				if target.Address != sshd.Host {
					return healthy(), nil
				}
				// the time is over once the server has done its worst
				ctx, late := context.WithCancel(ctx)
				defer late()
				go func() {
					<-held
					late()
				}()
				return inspect.Run(ctx, target)
			}
			g.ask(101, tt.action, nil)
			g.ask(102, tt.action, nil)
			worked := make(chan struct{})
			go func() { // the only worker there is
				defer close(worked)
				g.run(101)
				g.run(102)
			}()
			select {
			case <-worked:
			case <-time.After(30 * time.Second):
				t.Fatal("the worker does not come back from the server")
			}
			if op := g.host(101).Status.LastOperation; op == nil || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, tt.message) {
				t.Errorf("the server's operation: %+v, want %q", op, tt.message)
			}
			if op := g.host(102).Status.LastOperation; op == nil || op.Action != tt.action || op.State != v1alpha1.OperationSucceeded {
				t.Errorf("the next host's operation: %+v", op)
			}
		})
	}
}
