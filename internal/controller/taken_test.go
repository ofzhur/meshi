// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	umpdisks "github.com/ofzhur/ump/pkg/disks"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
)

// These tests have two host controllers that both believe they run the
// operations of a host. The first one is paused right before one of its
// writes, the second one does what a leader does meanwhile, and the first one
// wakes up and goes on: nothing may be sent a second time, and nothing of what
// the second one wrote may be lost.

// pausedAt has the host controller sleep right before its n-th write of the
// host's status, and calls meanwhile with another one in its place.
func (d *directHost) pausedAt(n int, meanwhile func()) *bool {
	d.t.Helper()
	if d.c == nil {
		d.c = d.s.c
	}
	writes, slept := 0, false
	d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if _, ok := obj.(*v1alpha1.MeshiHost); ok {
				if writes++; writes == n {
					paused := d.r
					d.restart()
					slept = true
					meanwhile()
					d.r = paused
				}
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	d.restart()
	return &slept
}

// pausedAtDisks is pausedAt for the writes of the host's MeshiHostDisks.
func (d *directHost) pausedAtDisks(n int, meanwhile func()) *bool {
	d.t.Helper()
	writes, slept := 0, false
	sleep := func(obj client.Object) {
		if _, ok := obj.(*v1alpha1.MeshiHostDisks); !ok {
			return
		}
		if writes++; writes == n {
			paused := d.r
			d.restart()
			slept = true
			meanwhile()
			d.r = paused
		}
	}
	d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			sleep(obj)
			return c.Patch(ctx, obj, patch, opts...)
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			sleep(obj)
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	d.restart()
	return &slept
}

// dying is c for a controller that dies right before a write of its host: before
// the one of the operation's end, or before the one after it, which removes the
// request. die ends its context.
func dying(c client.Client, beforeEnd bool, die func()) client.Client {
	return interceptor.NewClient(c.(client.WithWatch), interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if h, ok := obj.(*v1alpha1.MeshiHost); ok && beforeEnd && isFinal(h.Status.LastOperation.State) {
				die()
				return context.Canceled
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if _, ok := obj.(*v1alpha1.MeshiHost); ok && !beforeEnd && patch.Type() == types.JSONPatchType {
				die()
				return context.Canceled
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	})
}

// expectOneEnd checks that the operation has one end, in the history, the audit
// log and the events, for a host that had no other operation.
func (d *directHost) expectOneEnd(h *v1alpha1.MeshiHost, req v1alpha1.OperationRequest) {
	d.t.Helper()
	d.expectOneEndTold(h, req, 1)
}

// expectOneEndTold is expectOneEnd for an end that somebody was told of at least
// so many times: a controller that dies right after the write of the end tells
// nobody.
func (d *directHost) expectOneEndTold(h *v1alpha1.MeshiHost, req v1alpha1.OperationRequest, least int) {
	d.t.Helper()
	op := h.Status.LastOperation
	if op.ID != req.ID || !isFinal(op.State) {
		d.t.Fatalf("the last operation is %+v", op)
	}
	if _, ok := h.Annotations[v1alpha1.AnnotationOperation]; ok {
		d.t.Errorf("the request is still there: %v", h.Annotations)
	}
	ends := 0
	for _, e := range h.Status.History {
		if e.OperationID == req.ID {
			ends++
			if e.State != string(op.State) {
				d.t.Errorf("history entry %+v of an operation that ended %s", e, op.State)
			}
		}
	}
	evs := drain(d.events)
	d.seen = append(d.seen, evs...)
	told := slices.DeleteFunc(slices.Clone(d.seen), func(e string) bool {
		return !strings.Contains(e, " "+EventOperationSucceeded+" ") && !strings.Contains(e, " "+EventOperationFailed+" ")
	})
	if got := d.audit.Events(); ends != 1 || len(got) != len(told) || len(got) > 1 || len(got) < least {
		d.t.Errorf("%d history entries, audit events %+v, events %q, want one of each", ends, got, told)
	}
}

// finishDying brings the operation to its end with a controller that dies before
// it removes the request.
func (d *directHost) finishDying() {
	d.t.Helper()
	was := d.c
	defer func() { d.c = was }()
	died := false
	d.c = dying(was, false, func() { died = true })
	d.restart()
	for range 20 {
		res, err := d.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: d.key})
		if died {
			return
		}
		if err != nil {
			d.t.Fatal(err)
		}
		d.clock.Add(res.RequeueAfter)
	}
	d.t.Fatal("the operation did not end")
}

// settle has the paused controller look at the host some more times after the
// operation ended.
func (d *directHost) settle() *v1alpha1.MeshiHost {
	d.t.Helper()
	for range 3 {
		d.next(d.reconcile())
	}
	return d.host()
}

// TestTakenSteps: an operation of several steps, taken over right before each
// write of the first controller. Each side effect happens once, with its record
// before it, and the operation has one end. It goes through, unless the second
// controller finds a step under way that nobody can take up again.
func TestTakenSteps(t *testing.T) {
	s := needSuite(t)
	count := 0
	alone := s.stepsHost(t, true, nil)
	alone.pausedAt(0, nil)
	alone.c = interceptor.NewClient(alone.c.(client.WithWatch), interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			count++
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	alone.restart()
	req := alone.request(false)
	alone.finish(alone.reconcile(), 20)
	alone.expectOneEnd(alone.host(), req)
	alone.expectEffects("arm", "copy-1", "copy-2", "boot")
	// its start, two records and an end each for arm and boot, the end of wait,
	// and three records and an end for copy
	if count != 9 {
		t.Errorf("the operation took %d writes", count)
	}
	for n := 1; n <= count; n++ {
		for _, how := range []string{"to its end", "one step", "all but the request"} {
			t.Run(fmt.Sprintf("%s before write %d", how, n), func(t *testing.T) {
				t.Parallel()
				d := s.stepsHost(t, true, nil)
				slept := d.pausedAt(n, func() {
					switch how {
					case "to its end":
						d.finish(d.reconcile(), 20)
					case "one step":
						d.reconcile()
					default:
						d.finishDying()
					}
				})
				req := d.request(false)
				d.finish(d.reconcile(), 30)
				h := d.settle()
				if !*slept {
					t.Fatal("nobody took over")
				}
				d.expectOneEnd(h, req)
				op := h.Status.LastOperation
				if op.State != v1alpha1.OperationSucceeded && !strings.HasPrefix(op.Message, "interrupted: meshi stopped during boot of ") {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				want := []string{"arm", "copy-1", "copy-2", "boot"}
				if op.State != v1alpha1.OperationSucceeded {
					want = append(want, "release")
				}
				d.expectEffects(want...)
			})
		}
	}
}

// TestTakenBeforeEachEffect: the second controller begins the step that the
// first one is about to record, and dies before or after the side effect. The
// first one sends nothing, leaves the operation alone for a while, whatever
// makes it look, and goes on with it then as after a crash.
func TestTakenBeforeEachEffect(t *testing.T) {
	s := needSuite(t)
	for _, effect := range []string{"arm", "copy-1", "copy-2", "boot"} {
		for _, at := range []string{"before", "after"} {
			t.Run("dies "+at+" "+effect, func(t *testing.T) {
				t.Parallel()
				d := s.stepsHost(t, true, nil)
				step, _, _ := strings.Cut(effect, "-")
				req := d.request(false)
				if step != "arm" { // (the first one, with the start of the operation)
					d.atStep(d.reconcile(), step)
				}
				// (the hook goes as it is called: it does not run in the other one)
				d.m.set(func(m *fakeMachine) {
					m.beforeRecord[effect] = func() {
						paused := d.r
						d.restart()
						d.reconcileStopped(effect + ":" + at)
						d.r = paused
					}
				})
				res := d.reconcile()
				before, sent := d.host(), d.m.get().effects
				if res.RequeueAfter != asideTime {
					t.Fatalf("the first controller looks again in %s, want %s", res.RequeueAfter, asideTime)
				}
				d.clock.Add(asideTime / 2)
				if res = d.reconcile(); res.RequeueAfter != asideTime/2 {
					t.Errorf("a look at it meanwhile: again in %s, want %s", res.RequeueAfter, asideTime/2)
				}
				if h := d.host(); h.ResourceVersion != before.ResourceVersion || !slices.Equal(d.m.get().effects, sent) {
					t.Errorf("the first controller did something meanwhile: %+v, side effects %q", h.Status.LastOperation, d.m.get().effects)
				}
				h := d.finish(res, 30)
				d.expectOneEnd(h, req)
				want := []string{"arm", "copy-1", "copy-2", "boot"}
				switch {
				case at == "before" && step == "copy":
					// its record says that it went through (resumeOwn)
					want = slices.DeleteFunc(want, func(e string) bool { return e == effect })
				case at == "before" && step == "boot":
					want[3] = "release"
				case step == "boot":
					want = append(want, "release")
				}
				d.expectEffects(want...)
				if op := h.Status.LastOperation; (op.State == v1alpha1.OperationSucceeded) == (step == "boot") {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
			})
		}
	}
}

// TestTakenCleanup: the same in the cleanup of an operation that was cancelled.
func TestTakenCleanup(t *testing.T) {
	s := needSuite(t)
	for _, effect := range []string{"disarm", "release"} {
		t.Run(effect, func(t *testing.T) {
			t.Parallel()
			d := s.stepsHost(t, true, nil)
			d.m.set(func(m *fakeMachine) { m.waitFor = time.Minute })
			req := d.request(false)
			res := d.atStep(d.reconcile(), "wait")
			d.removeRequest()
			d.m.set(func(m *fakeMachine) {
				m.beforeRecord[effect] = func() {
					paused := d.r
					d.restart()
					d.finish(d.reconcile(), 20)
					d.r = paused
				}
			})
			d.finish(res, 20)
			h := d.settle()
			d.expectOneEnd(h, req)
			d.expectEffects("arm", "disarm", "release")
			if op := h.Status.LastOperation; !strings.HasPrefix(op.Message, "cancelled: ") || !strings.HasSuffix(op.Message, "; cleanup: done") {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
		})
	}
}

// TestLostAnswers: a single controller whose n-th write of the host's status is
// stored, while it gets an error. It has the operation still: it does not take
// its own record for another one's, the operation ends, and nothing is sent
// twice.
func TestLostAnswers(t *testing.T) {
	s := needSuite(t)
	lost := errors.New("the connection was cut")
	run := func(t *testing.T, n int) (*directHost, *v1alpha1.MeshiHost, int) {
		d := s.stepsHost(t, true, nil)
		writes := 0
		d.c = interceptor.NewClient(d.s.c.(client.WithWatch), interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				sent := obj.DeepCopyObject().(client.Object)
				err := c.SubResource(sub).Patch(ctx, sent, patch, opts...)
				if writes++; err == nil && writes == n {
					return lost
				}
				if err == nil {
					sent.(*v1alpha1.MeshiHost).DeepCopyInto(obj.(*v1alpha1.MeshiHost))
				}
				return err
			},
		})
		d.restart()
		req := d.request(false)
		for range 40 {
			res, err := d.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: d.key})
			if err != nil && !errors.Is(err, lost) {
				t.Fatal(err)
			}
			if len(d.r.Options.asides.of) > 0 {
				t.Fatalf("the controller leaves its own operation alone: %+v", d.r.Options.asides.of)
			}
			h := d.host()
			if op := h.Status.LastOperation; op != nil && isFinal(op.State) && h.Annotations[v1alpha1.AnnotationOperation] == "" {
				if op.ID != req.ID {
					t.Errorf("the last operation is %+v", op)
				}
				return d, h, writes
			}
			d.clock.Add(res.RequeueAfter)
		}
		t.Fatalf("the operation did not end: %+v", d.host().Status.LastOperation)
		return nil, nil, 0
	}
	_, _, writes := run(t, 0)
	for n := 1; n <= writes; n++ {
		t.Run(fmt.Sprintf("write %d", n), func(t *testing.T) {
			t.Parallel()
			d, h, _ := run(t, n)
			effects := d.m.get().effects
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded && (op.Cleanup == nil || !strings.HasSuffix(op.Message, "; cleanup: done")) {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			for i, e := range effects {
				if slices.Contains(effects[:i], e) {
					t.Errorf("side effects %q", effects)
				}
			}
		})
	}
}

// losesAnswer has the n-th write of the host, or of its disks, be stored while
// the host controller gets an error.
func (d *rescueHost) losesAnswer(n int) (writes *int) {
	d.lost, writes = errors.New("the connection was cut"), new(int)
	lose := func(obj client.Object, write func() error) error {
		before := obj.DeepCopyObject()
		err := write()
		switch obj.(type) {
		case *v1alpha1.MeshiHost, *v1alpha1.MeshiHostDisks:
			if *writes++; *writes == n && err == nil {
				reflect.ValueOf(obj).Elem().Set(reflect.ValueOf(before).Elem())
				return d.lost
			}
		}
		return err
	}
	d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			return lose(obj, func() error { return c.Patch(ctx, obj, patch, opts...) })
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			return lose(obj, func() error { return c.SubResource(sub).Patch(ctx, obj, patch, opts...) })
		},
	})
	d.restart()
	return writes
}

// TestLostAnswersServer: TestLostAnswers for real servers: the way through the
// rescue system and back, and an install that keeps the data, which writes down
// what it knows of the shutdown after a record that failed, or starts in the rescue
// system that the server waits in. Every write of the host and of its disks may
// lose its answer.
func TestLostAnswersServer(t *testing.T) {
	s := needSuite(t)
	for name, start := range map[string]func(t *testing.T) (d *rescueHost, ask func()){
		"acquire-rescue on Robot": func(t *testing.T) (*rescueHost, func()) {
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			return d, func() { d.request(false) }
		},
		"acquire-rescue on Cloud": func(t *testing.T) (*rescueHost, func()) {
			d := s.rescueHost(t, rescueSetup{typ: cloudType})
			return d, func() { d.request(false) }
		},
		"an install that keeps the data": func(t *testing.T) (*rescueHost, func()) {
			d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
			return d, func() { d.install(decision) }
		},
		"an install that keeps the data of a server that waits": func(t *testing.T) (*rescueHost, func()) {
			d, decision, _ := s.keepWaiting(t, robotType)
			return d, func() { d.install(decision) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			run := func(t *testing.T, n int) (*rescueHost, *v1alpha1.OperationStatus, int) {
				d, ask := start(t)
				writes := d.losesAnswer(n)
				d.looked = func() {
					if of := d.r.Options.asides.of; len(of) > 0 {
						t.Fatalf("the controller leaves its own operation alone: %+v", of)
					}
				}
				ask()
				op := d.run("").Status.LastOperation
				if p := d.srv.Problems(); len(p) > 0 {
					t.Errorf("side effects without their record before them: %q", p)
				}
				if d.holds() {
					t.Errorf("ended %s: %s; the disks are held in the rescue system: %q", op.State, op.Message, d.useCalls)
				}
				return d, op, *writes
			}
			d, op, writes := run(t, 0)
			if op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			want := d.srv.Effects()
			for n := 1; n <= writes; n++ {
				t.Run(fmt.Sprintf("write %d", n), func(t *testing.T) {
					t.Parallel()
					d, op, _ := run(t, n)
					switch got := d.srv.Effects(); {
					case op.State == v1alpha1.OperationSucceeded:
						if !slices.Equal(got, want) {
							t.Errorf("the server saw %q, want %q", got, want)
						}
					case op.Cleanup == nil:
						t.Errorf("ended %s: %s", op.State, op.Message)
					case d.srv.Count("arm") > 1 || d.srv.Count("shutdown") > 1 || d.srv.Count("install") > 1:
						t.Errorf("the server saw %q", got)
					}
				})
			}
		})
	}
}

// TestTakenAcquireRescue: a server on its way through the rescue system, and
// back, taken over right before each write of the first controller: by one that
// brings it to its end, that takes one step, or that dies after one write. The
// server is armed, shut down and started at most as often as with one
// controller, and ends as it was.
func TestTakenAcquireRescue(t *testing.T) {
	s := needSuite(t)
	for _, fails := range []bool{false, true} {
		t.Run(map[bool]string{false: "goes through", true: "the script fails"}[fails], func(t *testing.T) {
			rescueCases(t, func(t *testing.T, setup rescueSetup) {
				start := func(t *testing.T) *rescueHost {
					d := s.rescueHost(t, setup)
					if fails {
						d.output, d.status = "", 1
					}
					return d
				}
				d := start(t)
				d.request(false)
				d.run("")
				want, first := d.srv.Effects(), 1
				if fails {
					first = d.cleanupWrite // the way there is that of the others
				}
				for n := first; n <= d.writes; n++ {
					for _, how := range []string{"to its end", "one step", "one write"} {
						t.Run(fmt.Sprintf("%s before write %d", how, n), func(t *testing.T) {
							d := start(t)
							d.pausedAt(n, func() { d.takeOver(how) })
							req := d.request(false)
							h := d.run("")
							d.expectAsBefore(setup.off)
							d.expectKeysListed()
							h = d.settle()
							d.expectOneEnd(h, req)
							op := h.Status.LastOperation
							// (the second one cannot know whether an arm went out
							// whose record it found)
							unsure := strings.Contains(op.Message, "does not arm it a second time")
							if !unsure && !slices.Equal(d.srv.Effects(), want) {
								t.Errorf("the server saw %q, want %q", d.srv.Effects(), want)
							}
							if (op.State == v1alpha1.OperationSucceeded) == fails && !unsure || op.State == v1alpha1.OperationFailed && !strings.HasSuffix(op.Message, "; cleanup: done") {
								t.Errorf("ended %s: %s", op.State, op.Message)
							}
						})
					}
				}
			})
		})
	}
}

// takeOver is what the second controller does with an operation. An action of
// one step it can also leave right before the write of its end, or before the
// request is removed.
func (d *rescueHost) takeOver(how string) {
	d.t.Helper()
	switch how {
	case "to its end":
		d.run("")
	case "one step":
		d.once()
	case "all but its end", "all but the request":
		was := d.c
		d.c = dying(was, how == "all but its end", func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.cancel()
		})
		d.restart()
		d.once()
		d.c = was
	default:
		d.mu.Lock()
		d.stopWrite = d.writes + 1
		d.mu.Unlock()
		d.once()
	}
}

// TestTakenInstall: the same with an install, on a server that runs its own
// system and on one that waits in the rescue system, whose data goes or is kept:
// one arm, one jump, one installer, one restart into the new system.
func TestTakenInstall(t *testing.T) {
	s := needSuite(t)
	for name, host := range map[string]func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision){
		"its own system": func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision) {
			d := s.installHost(t, rescueSetup{typ: robotType})
			d.keepSurvey()
			return d, d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase})
		},
		"it waits": func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision) {
			return s.waitingInstallHost(t, robotType, eraseWish, nil)
		},
		"it waits, and its data is kept": func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision) {
			d, decision, _ := s.keepWaiting(t, robotType)
			return d, decision
		},
	} {
		t.Run(name, func(t *testing.T) {
			d, decision := host(t)
			before := d.writes
			d.install(decision)
			if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			want := d.srv.Effects()
			for n := 1; n <= d.writes-before; n++ {
				for _, how := range []string{"to its end", "one step", "one write"} {
					t.Run(fmt.Sprintf("%s before write %d", how, n), func(t *testing.T) {
						t.Parallel()
						d, decision := host(t)
						audited := len(d.audit.Events())
						d.pausedAt(n, func() { d.takeOver(how) })
						req := d.install(decision)
						d.run("")
						h := d.settle()
						if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
							// as in TestInstallRestarts
							if !strings.Contains(op.Message, "look at the server") && !strings.Contains(op.Message, startedOwn+" again, not into the rescue system, or the reset did not restart it") {
								t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
							}
							if d.srv.Count("arm") > 1 || d.srv.Count("install") > 1 {
								t.Errorf("the server saw %q", d.srv.Effects())
							}
						} else if got := d.srv.Effects(); !slices.Equal(got, want) {
							t.Errorf("the server saw %q, want %q", got, want)
						}
						if p := d.srv.Problems(); len(p) > 0 {
							t.Errorf("side effects without their record before them: %q", p)
						}
						if got := d.audit.Events()[audited:]; len(got) != 1 || len(h.Status.Installs) > 1 {
							t.Errorf("audit events %+v, installs %+v", got, h.Status.Installs)
						}
						if d.holds() {
							t.Errorf("the disks are held in the rescue system: %q", d.useCalls)
						}
					})
				}
			}
		})
	}
}

// TestTakenDisks: an install, taken over right before each write of the first
// controller to the host's MeshiHostDisks, by one that brings it to its end, or
// finds it cancelled. The first one writes nothing there any more. A decision
// marked as used by the install that was cancelled, with what that one was to
// write to, would keep the next install from comparing the disks with it.
func TestTakenDisks(t *testing.T) {
	s := needSuite(t)
	const (
		through   = "to its end"
		cancelled = "cancelled before the installer"
		atOnce    = "cancelled at once"
	)
	for name, host := range map[string]func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision){
		"erase": func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision) {
			d := s.installHost(t, rescueSetup{typ: robotType})
			d.keepSurvey()
			return d, d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase})
		},
		"keep": func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision) {
			return s.keepHost(t, rescueSetup{typ: robotType}, nil)
		},
		"it waits": func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision) {
			return s.waitingInstallHost(t, robotType, eraseWish, nil)
		},
		"keep, and it waits": func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision) {
			d, decision, _ := s.keepWaiting(t, robotType)
			return d, decision
		},
	} {
		t.Run(name, func(t *testing.T) {
			d, decision := host(t)
			before := d.diskWrites
			d.install(decision)
			if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			writes := d.diskWrites - before
			if writes < 5 {
				t.Fatalf("only %d writes of the disks", writes)
			}
			for n := 1; n <= writes; n++ {
				for _, how := range []string{through, cancelled, atOnce} {
					t.Run(fmt.Sprintf("%s before write %d", how, n), func(t *testing.T) {
						t.Parallel()
						d, decision := host(t)
						var left *v1alpha1.MeshiHostDisks
						slept := d.pausedAtDisks(n, func() {
							d.clock.Add(asideTime)
							if d.host().Status.LastOperation.Step == v1alpha1.StepLookAfter && how != through {
								return
							}
							switch how {
							case cancelled:
								d.run(v1alpha1.StepRunInstaller)
								d.removeRequest()
							case atOnce:
								d.removeRequest()
							}
							d.run("")
							left = d.s.hostDisks(t, d.key)
						})
						d.install(decision)
						d.run("")
						d.settle()
						if !*slept {
							t.Fatal("nobody took over")
						}
						if left == nil {
							return // it was too late to cancel it
						}
						kept := d.s.hostDisks(t, d.key)
						// (what a write changes that nobody came before, it may)
						if how != atOnce && kept.ResourceVersion != left.ResourceVersion {
							t.Errorf("the first controller wrote %+v, decision %+v, over %+v, decision %+v", kept.Status, kept.Spec.Decision, left.Status, left.Spec.Decision)
						}
						if kept.Status.Written != nil {
							t.Errorf("the disks count as written to by %s", kept.Status.Written.OperationID)
						}
						if (kept.Spec.Decision == nil) != (how == through) {
							t.Errorf("the decision is %+v", kept.Spec.Decision)
						}
					})
				}
			}
		})
	}
}

// TestTakenChangedDisks: an install that finds other disks than those decided
// about, taken over right before each write of the first controller. That one
// writes nothing any more, also not what it found.
func TestTakenChangedDisks(t *testing.T) {
	s := needSuite(t)
	start := func(t *testing.T, refuses bool) (*rescueHost, *v1alpha1.DiskDecision) {
		d := s.installHost(t, rescueSetup{typ: robotType, refuses: refuses})
		d.keepSurvey()
		decision := d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase})
		survey := d.srv.Disks()
		survey.Disks[0].IDs = []umpdisks.Identity{{Kind: umpdisks.IDNAA, Value: "5000c500a1b2c3ff"}, {Kind: umpdisks.IDSerialVPD, Value: "zc1zyxwv"}}
		if err := d.srv.SetDisks(survey); err != nil {
			t.Fatal(err)
		}
		return d, decision
	}
	// refuses: only the rescue system lets meshi in to look
	for _, refuses := range []bool{false, true} {
		t.Run(map[bool]string{false: "in its own system", true: "in the rescue system"}[refuses], func(t *testing.T) {
			d, decision := start(t, refuses)
			d.install(decision)
			if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "Nothing was written") {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			for n := 1; n <= d.writes; n++ {
				t.Run(fmt.Sprintf("before write %d", n), func(t *testing.T) {
					t.Parallel()
					d, decision := start(t, refuses)
					var host *v1alpha1.MeshiHost
					var disks *v1alpha1.MeshiHostDisks
					d.pausedAt(n, func() {
						d.clock.Add(asideTime)
						host = d.run("")
						d.once() // (removes the request, where that is left)
						host, disks = d.host(), d.s.hostDisks(t, d.key)
					})
					req := d.install(decision)
					d.run("")
					h := d.settle()
					d.expectOneEnd(h, req)
					if host == nil {
						t.Fatal("nobody took over")
					}
					if h.ResourceVersion != host.ResourceVersion || d.s.hostDisks(t, d.key).ResourceVersion != disks.ResourceVersion {
						t.Errorf("the first controller wrote %+v over %+v", h.Status, host.Status)
					}
				})
			}
		})
	}
}

// TestTakenLooks: a look at the disks, and a release, whose first controller
// sleeps right before it writes to the host's MeshiHostDisks. What the second one
// found there, and what a person decided since, stays.
func TestTakenLooks(t *testing.T) {
	s := needSuite(t)
	decided := func(t *testing.T, setup rescueSetup) *rescueHost {
		d := s.installHost(t, setup)
		d.keepSurvey()
		d.decideInstall(eraseWish)
		return d
	}
	runs := func(t *testing.T) *rescueHost { return decided(t, rescueSetup{typ: robotType}) }
	held := func(t *testing.T) *rescueHost {
		return decided(t, rescueSetup{typ: robotType, host: func(h *v1alpha1.MeshiHost) {
			h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, OperationID: "0123456789abcdef", By: "admin", At: ptrTime(time.Now())}
		}})
	}
	for name, tt := range map[string]struct {
		start  func(t *testing.T) *rescueHost
		action string
		params map[string]string
	}{
		"inspect": {runs, v1alpha1.ActionInspect, nil},
		"inspect a server that waits": {func(t *testing.T) *rescueHost {
			d, _ := s.waitingInstallHost(t, robotType, eraseWish, nil)
			d.readable()
			return d
		}, v1alpha1.ActionInspect, nil},
		"acquire-rescue":          {runs, v1alpha1.ActionAcquireRescue, nil},
		"release":                 {held, v1alpha1.ActionRelease, map[string]string{v1alpha1.ParamDisks: v1alpha1.ReleaseAsk}},
		"release with disks=free": {held, v1alpha1.ActionRelease, map[string]string{v1alpha1.ParamDisks: v1alpha1.ReleaseFree}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := tt.start(t)
			audited := len(d.audit.Events())
			var left *v1alpha1.MeshiHostDisks
			d.pausedAtDisks(1, func() {
				d.clock.Add(asideTime)
				if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
					t.Fatalf("ended %s: %s", op.State, op.Message)
				}
				if tt.action == v1alpha1.ActionRelease {
					d.decideInstall(eraseWish)
				}
				left = d.s.hostDisks(t, d.key)
			})
			req := d.s.requestOperationWith(t, d.key.Namespace, d.key.Name, tt.action, tt.params)
			d.run("")
			h := d.settle()
			if left == nil {
				t.Fatal("nobody took over")
			}
			if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			if kept := d.s.hostDisks(t, d.key); kept.ResourceVersion != left.ResourceVersion {
				t.Errorf("the first controller wrote %+v, decision %+v, over %+v, decision %+v", kept.Status, kept.Spec.Decision, left.Status, left.Spec.Decision)
			}
			ends := 0
			for _, e := range d.audit.Events()[audited:] {
				if e.Event == audit.OperationSucceeded || e.Event == audit.OperationFailed {
					ends++
				}
			}
			if ends != 1 {
				t.Errorf("audit events %+v", d.audit.Events()[audited:])
			}
		})
	}
}

// oneStepCases are the actions of one step, with what they need, and a request
// that nobody can run.
func oneStepCases() map[string]struct {
	action string
	params map[string]string
} {
	type ask = struct {
		action string
		params map[string]string
	}
	cases := map[string]ask{"accept without a note": {action: v1alpha1.ActionAccept}}
	for _, action := range v1alpha1.Actions {
		if info, _ := lookupAction(action); info.MultiStep() {
			continue
		}
		c := ask{action: action}
		switch action {
		case v1alpha1.ActionSetRDNS:
			c.params = map[string]string{v1alpha1.ParamIP: "198.51.100.11", v1alpha1.ParamName: "web-1.example.com"}
		case v1alpha1.ActionHold, v1alpha1.ActionAccept:
			c.params = map[string]string{v1alpha1.ParamNote: "in use"}
		}
		cases[action] = c
	}
	return cases
}

// TestTakenOneStep: every action of one step, taken over right before each
// write of the first controller: the one that says that it runs it, and the one
// of its end. It is sent once, by one of them, and has one end; only what may be
// repeated after a crash is.
func TestTakenOneStep(t *testing.T) {
	s := needSuite(t)
	host := func(t *testing.T, action string) *rescueHost {
		return s.installHost(t, rescueSetup{typ: cloudType, off: action == v1alpha1.ActionPowerOn, host: func(h *v1alpha1.MeshiHost) {
			if action == v1alpha1.ActionRelease {
				h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, OperationID: "0123456789abcdef", By: "admin", At: ptrTime(time.Now())}
			}
		}})
	}
	for name, c := range oneStepCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ask := func(d *rescueHost) v1alpha1.OperationRequest {
				return d.s.requestOperationWith(d.t, d.key.Namespace, d.key.Name, c.action, c.params)
			}
			alone := host(t, c.action)
			req := ask(alone)
			alone.once()
			h := alone.host()
			alone.expectOneEnd(h, req)
			want, end, writes := alone.changes(), h.Status.LastOperation, alone.writes
			// its start and its end, or its end alone
			if (writes != 2 || end.StartedAt == nil) && (writes != 1 || end.StartedAt != nil) {
				t.Errorf("%d writes, and it ended as %+v", writes, end)
			}
			for n := 1; n <= writes; n++ {
				for _, how := range []string{"to its end", "one write", "all but its end", "all but the request"} {
					t.Run(fmt.Sprintf("%s before write %d", how, n), func(t *testing.T) {
						d := host(t, c.action)
						slept := d.pausedAt(n, func() { d.takeOver(how) })
						req := ask(d)
						res := d.once()
						if !*slept {
							t.Fatal("nobody took over")
						}
						was := d.host()
						running := was.Status.LastOperation.State == v1alpha1.OperationRunning
						if running {
							// the second one died after it began: this one looks again
							// once the other's time is over, and does nothing before
							if want := asideFor(was.Status.LastOperation); res.RequeueAfter != want {
								t.Errorf("the first controller looks again in %s, want %s", res.RequeueAfter, want)
							}
							d.clock.Add(time.Minute)
							if again := d.once().RequeueAfter; again != res.RequeueAfter-time.Minute || d.host().ResourceVersion != was.ResourceVersion {
								t.Errorf("the first controller did something meanwhile, and looks again in %s", again)
							}
						}
						d.run("")
						for range 3 {
							d.once()
						}
						h := d.host()
						op := h.Status.LastOperation
						told := 1
						if how == "one write" && !running {
							told = 0
						}
						d.expectOneEndTold(h, req, told)
						got := d.changes()
						if n == 2 && how == "all but its end" {
							// nothing of what the second one did is written
							if op.State != end.State {
								t.Errorf("ended %s: %s", op.State, op.Message)
							}
							return
						}
						if !repeatable(c.action) && (n == 2 || running) {
							// the second one found it at work
							if len(got) > len(want) || op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "interrupted: ") {
								t.Errorf("ended %s: %s; the ISP was asked %q", op.State, op.Message, got)
							}
							return
						}
						// (a release that is repeated finds the host released)
						if op.State != end.State || op.Message != end.Message && c.action != v1alpha1.ActionInspect && c.action != v1alpha1.ActionRelease {
							t.Errorf("ended %s: %s; with one controller %s: %s", op.State, op.Message, end.State, end.Message)
						}
						if again := running && how == "all but its end"; n == 1 && !again && !slices.Equal(got, want) {
							t.Errorf("the ISP was asked %q, want %q", got, want)
						}
					})
				}
			}
		})
	}
}

// TestTakenWait: a controller that still finds the account paused does not put
// an operation back that another one ran meanwhile.
func TestTakenWait(t *testing.T) {
	s := needSuite(t)
	d := s.installHost(t, rescueSetup{typ: cloudType, account: func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true }})
	d.pausedAt(1, func() {
		d.s.changeAccount(t, d.key.Namespace, "rescue", func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = false })
		d.once()
	})
	req := s.requestOperationWith(t, d.key.Namespace, d.key.Name, v1alpha1.ActionReboot, nil)
	d.once()
	h := d.settle()
	d.expectOneEnd(h, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || len(d.changes()) != 1 {
		t.Errorf("ended %s: %s; the ISP was asked %q", op.State, op.Message, d.changes())
	}
}

// TestTakenRelease: a controller that sleeps in a release does not take away the
// hold that a person asked for after another one released the host; nor does one
// that sleeps in a hold set it again after the host was released.
func TestTakenRelease(t *testing.T) {
	s := needSuite(t)
	for _, first := range []string{v1alpha1.ActionRelease, v1alpha1.ActionHold} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			second := v1alpha1.ActionHold
			if first == v1alpha1.ActionHold {
				second = v1alpha1.ActionRelease
			}
			d := s.installHost(t, rescueSetup{typ: robotType, host: func(h *v1alpha1.MeshiHost) {
				if first == v1alpha1.ActionRelease {
					h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, OperationID: "0123456789abcdef", By: "admin", At: ptrTime(time.Now())}
				}
			}})
			slept := false
			d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
				Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					if _, ok := obj.(*v1alpha1.MeshiHost); ok && !slept && patch.Type() == types.MergePatchType {
						slept = true
						paused := d.r
						d.restart()
						d.once()
						d.s.requestOperationWith(t, d.key.Namespace, d.key.Name, second, nil)
						d.once()
						d.r = paused
					}
					return c.Patch(ctx, obj, patch, opts...)
				},
			})
			d.restart()
			d.s.requestOperationWith(t, d.key.Namespace, d.key.Name, first, nil)
			d.once()
			h := d.settle()
			if held := h.Spec.Hold != nil; !slept || held != (second == v1alpha1.ActionHold) {
				t.Errorf("the hold is %+v after %s and then %s", h.Spec.Hold, first, second)
			}
			if op := h.Status.LastOperation; op.Action != second || op.State != v1alpha1.OperationSucceeded {
				t.Errorf("the last operation is %+v", op)
			}
			if got := d.audit.Events(); len(got) != 2 || got[0].Event != audit.OperationSucceeded || got[1].Event != audit.OperationSucceeded {
				t.Errorf("audit events %+v", got)
			}
		})
	}
}

// TestAsides: a process leaves an operation alone for as long as its record
// moves, and for a while after that; one that ended, or that waits, it does not.
func TestAsides(t *testing.T) {
	a := asides{of: map[types.NamespacedName]aside{}}
	key, now := types.NamespacedName{Namespace: "a", Name: "b"}, time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	op := &v1alpha1.OperationStatus{ID: "1", Action: v1alpha1.ActionInstall, State: v1alpha1.OperationRunning, Step: "check"}
	expect := func(what string, want time.Duration) {
		t.Helper()
		if got := a.left(key, op, now); got != want {
			t.Errorf("%s: %s left, want %s", what, got, want)
		}
	}
	expect("nobody else has it", 0)
	if got := a.begin(key, op, now); got != asideTime {
		t.Errorf("%s for an install", got)
	}
	now = now.Add(asideTime - time.Second)
	expect("just before its time is over", time.Second)
	op.Progress = "it goes on"
	expect("it moved", asideTime)
	now = now.Add(asideTime)
	expect("it did not move for a while", 0)
	expect("it is this one's now", 0)

	a.begin(key, op, now)
	op.State = v1alpha1.OperationFailed
	expect("it ended", 0)
	op.State = v1alpha1.OperationRunning
	expect("and is forgotten", 0)

	reboot := &v1alpha1.OperationStatus{ID: "2", Action: v1alpha1.ActionReboot, State: v1alpha1.OperationRunning}
	if got := a.begin(key, reboot, now); got <= OperationTimeout {
		t.Errorf("%s for a reboot, which may take %s", got, OperationTimeout)
	}
	// (the acquisition of a new server has more time: HostReconciler.run)
	info, _ := lookupAction(v1alpha1.ActionAcquire)
	acquire := &v1alpha1.OperationStatus{ID: "3", Action: v1alpha1.ActionAcquire, State: v1alpha1.OperationRunning}
	if got, may := a.begin(key, acquire, now), oneStepLimit(info, v1alpha1.ActionAcquire)+waitingLimit+newLoginLimit; got <= may {
		t.Errorf("%s for an acquisition, which may take %s", got, may)
	}
	a.drop(key)
	if len(a.of) != 0 {
		t.Errorf("%+v", a.of)
	}
}
