// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/ofzhur/ump/pkg/install/installtest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
)

// TestTakenLost: the cleanup of an operation whose last records the database lost,
// taken over right before each write of the first controller by one that brings it to
// its end: that one ends as with one controller, and the first one, which goes on later,
// does nothing more to the server, its disks or the host.
func TestTakenLost(t *testing.T) {
	s := needSuite(t)
	pressed := func(cp *rescueAcquisition) bool { return cp.pressed() && cp.Shut.Accepted }
	for name, start := range map[string]func(t *testing.T) (d *rescueHost, states *lostStates, at int){
		"a move, with its request only": func(t *testing.T) (*rescueHost, *lostStates, int) {
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			d.move(v1alpha1.ThenBack)
			states := d.keepStates()
			d.stopRecord = pressed
			d.untilStopped()
			return d, states, 0
		},
		"a move, with a record": func(t *testing.T) (*rescueHost, *lostStates, int) {
			d := s.rescueHost(t, rescueSetup{typ: cloudType})
			d.move(v1alpha1.ThenBack)
			states := d.keepStates()
			d.stopRecord = pressed
			d.untilStopped()
			return d, states, len(states.hosts) - 1
		},
		"an install that jumps, with its request only": func(t *testing.T) (*rescueHost, *lostStates, int) {
			d, decision, _ := s.keepWaiting(t, robotType)
			d.install(decision)
			states := d.keepStates()
			d.stopsAtJump()
			return d, states, 0
		},
		"an install that writes, with a record": func(t *testing.T) (*rescueHost, *lostStates, int) {
			d := s.installHost(t, rescueSetup{typ: robotType})
			d.keepSurvey()
			d.install(d.decideInstall(eraseWish))
			states := d.keepStates()
			d.stopEffect = "install 1"
			d.untilStopped()
			return d, states, len(states.hosts) - 1
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lost := func(t *testing.T) (*rescueHost, int) {
				d, states, at := start(t)
				d.awaitShutdown()
				d.awaitBoot()
				d.lose(states, at)
				return d, d.writes
			}
			says := func(d *rescueHost) string {
				h, kept := d.host(), d.s.hostDisks(d.t, d.key)
				used := ""
				if kept != nil && kept.Spec.Decision != nil {
					used = fmt.Sprintf("; decided by a person: %v, for a system of its own: %v, used: %v", kept.Spec.Decision.Source == v1alpha1.DecisionByPerson, hostdisks.KeptForOwn(kept.Spec.Decision), kept.Spec.Decision.UsedBy != "")
				}
				op, w := h.Status.LastOperation, h.Status.Waiting
				if w == nil {
					w = &v1alpha1.HostWaiting{}
				}
				return fmt.Sprintf("%s, %d installs, held %v, waits %s %s, power %s, the server runs %s, its disks held %v%s",
					op.State, len(h.Status.Installs), h.Spec.Hold != nil, w.State, w.Runs, h.Status.Power, d.srv.System(), d.holds(), used)
			}
			alone, first := lost(t)
			op := alone.run("").Status.LastOperation
			alone.awaitBoot()
			want, n := says(alone), alone.writes-first
			if op.State != v1alpha1.OperationFailed || n < 2 {
				t.Fatalf("with one controller, after %d writes: %s: %s", n, want, op.Message)
			}
			t.Logf("%d writes: %s: %s", n, want, op.Message)
			type left struct {
				host, says     string
				effects, calls []string
			}
			state := func(d *rescueHost) left {
				return left{d.host().ResourceVersion, says(d), d.srv.Effects(), d.changes()}
			}
			t.Run("as it begins, by one that dies", func(t *testing.T) {
				t.Parallel()
				d, _ := lost(t)
				var then left
				slept := d.pausedAt(1, func() {
					d.once()
					d.once()
					then = state(d)
				})
				d.once()
				if got := state(d); !*slept || !reflect.DeepEqual(got, then) {
					t.Errorf("slept: %v; the first controller did not stand aside: %+v, before %+v", *slept, got, then)
				}
				d.run("")
				if d.awaitBoot(); says(d) != want {
					t.Errorf("later it left %s, want %s: %s", says(d), want, d.host().Status.LastOperation.Message)
				}
			})
			for n := range n {
				t.Run(fmt.Sprintf("before write %d", n+1), func(t *testing.T) {
					t.Parallel()
					d, _ := lost(t)
					audited := len(d.audit.Events())
					var then left
					slept := d.pausedAt(n+1, func() {
						d.run("")
						d.once()
						d.awaitBoot()
						then = state(d)
					})
					d.run("")
					h := d.settle()
					switch {
					case !*slept && n > 3:
						t.Skip("it ended before") // (a server that starts takes some looks more or less)
					case !*slept:
						t.Fatal("nobody took over")
					}
					if got := state(d); !reflect.DeepEqual(got, then) {
						t.Errorf("the first controller did something after it woke up: %+v, before %+v", got, then)
					}
					if then.says != want {
						t.Errorf("it left %s, want %s: %s", then.says, want, h.Status.LastOperation.Message)
					}
					if got := d.audit.Events()[audited:]; len(got) != 1 {
						t.Errorf("audit events %+v", got)
					}
					if d.srv.System() == installtest.SystemOff {
						t.Error("the server is off")
					}
				})
			}
		})
	}
}

// TestTakenLostHold: the cleanup of an install whose last records the database lost
// holds the host. Where the controller sleeps right before that, another one ends the
// install, and a person who has looked at the server releases the host, nothing holds it
// again.
func TestTakenLostHold(t *testing.T) {
	s := needSuite(t)
	d := s.installHost(t, rescueSetup{typ: robotType})
	d.keepSurvey()
	d.install(d.decideInstall(eraseWish))
	states := d.keepStates()
	d.stopEffect = "install 1"
	d.untilStopped()
	d.awaitShutdown()
	d.awaitBoot()
	d.lose(states, 0)
	if d.c == nil {
		d.c = d.s.c
	}
	slept, released := false, ""
	d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if h, ok := obj.(*v1alpha1.MeshiHost); ok && !slept && h.Spec.Hold != nil {
				slept = true
				paused := d.r
				d.restart()
				if h := d.run(""); h.Spec.Hold == nil {
					t.Error("the other controller did not hold the host")
				}
				d.s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = nil })
				released = d.settle().ResourceVersion
				d.r = paused
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	})
	d.restart()
	d.run("")
	if h := d.settle(); !slept || h.Spec.Hold != nil || h.ResourceVersion != released {
		t.Errorf("slept: %v; the host is held by %+v, and was written to: %v", slept, h.Spec.Hold, h.ResourceVersion != released)
	}
}
