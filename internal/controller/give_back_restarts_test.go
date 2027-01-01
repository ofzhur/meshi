// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ofzhur/ump/pkg/install/installtest"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// The tests of a give-back that does not run through in one go: meshi stops after each of
// its writes and requests, somebody else writes to the same objects, the API server's
// answers get lost, and another meshi took over.

// writing has before called right before each write of the host and of its MeshiHostDisks,
// whatever part of them it is of, and after right after it; both get its number.
func (d *takenHost) writing(before, after func(n int, obj client.Object)) (writes *int) {
	writes = new(int)
	around := func(obj client.Object, write func() error) error {
		switch obj.(type) {
		case *v1alpha1.MeshiHost, *v1alpha1.MeshiHostDisks:
		default:
			return write()
		}
		*writes++
		n := *writes
		if before != nil {
			before(n, obj)
		}
		err := write()
		if err == nil && after != nil {
			after(n, obj)
		}
		return err
	}
	d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			return around(obj, func() error { return c.Patch(ctx, obj, patch, opts...) })
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			return around(obj, func() error { return c.SubResource(sub).Patch(ctx, obj, patch, opts...) })
		},
	})
	d.restart()
	return writes
}

// stopsAt has meshi stop right after its n-th write.
func (d *takenHost) stopsAt(n int) {
	d.writing(nil, func(at int, _ client.Object) {
		if at != n {
			return
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.stopped = true
		d.cancel()
	})
}

// giveBackPaths are the ways that a give-back goes: how each begins, and what the host
// is in the end. The server sees each of effects once, however often meshi stops.
var giveBackPaths = map[string]struct {
	typ     v1alpha1.ProviderType
	starts  func(*takenHost)
	expects func(*takenHost, *v1alpha1.MeshiHost)
	effects []string
}{
	"erased on Robot": {
		typ: robotType, effects: []string{"erase"},
		starts: func(d *takenHost) {
			d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks = 2 })
			d.orders(v1alpha1.GiveBackErase, nil)
		},
		expects: (*takenHost).expectFree,
	},
	"erased on Cloud": {
		typ: cloudType, effects: []string{"erase"},
		starts:  func(d *takenHost) { d.orders(v1alpha1.GiveBackErase, nil) },
		expects: (*takenHost).expectFree,
	},
	"after a try that failed": {
		typ: robotType,
		starts: func(d *takenHost) {
			d.erasesAs(func(e *installtest.EraseAnswer) { e.Fail = map[string]string{"sda": "a write to block 4711 failed"} })
			d.looked = func() {
				if st := d.host().Status.GiveBack; st != nil && st.Tries > 0 {
					d.erasesAs(nil)
				}
			}
			d.orders(v1alpha1.GiveBackErase, nil)
		},
		expects: (*takenHost).expectFree,
	},
	"given up in the middle of the erase": {
		typ: robotType, effects: []string{"erase"},
		starts: func(d *takenHost) {
			d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks = -1 })
			d.looked = func() {
				h := d.host()
				if op := h.Status.LastOperation; op != nil && op.Step == v1alpha1.StepErase && op.Cleanup == nil && h.Spec.GiveBack != nil && !h.Spec.GiveBack.GiveUp {
					d.givesUp()
				}
			}
			d.orders(v1alpha1.GiveBackErase, nil)
		},
		expects: func(d *takenHost, h *v1alpha1.MeshiHost) {
			d.expectEnded(h, notErasedNote)
			far := "; 0 of 2 disks are done, "
			if h.Status.GiveBack.Tries > 0 {
				far = "" // (a write that failed ended the try, and the next one erased nothing)
			}
			d.expectHeldBack(h, notErasedNote+far)
		},
	},
	"kept": {
		typ: robotType, effects: []string{"power-off"},
		starts: func(d *takenHost) { d.orders(v1alpha1.GiveBackKeep, nil) },
		expects: func(d *takenHost, h *v1alpha1.MeshiHost) {
			d.expectKept(h, "the server was switched off; its disks were kept", "its disks were kept")
			d.expectServer(installtest.SystemOff)
		},
	},
	"something else on the disks": {
		typ: robotType,
		starts: func(d *takenHost) {
			d.anotherSystem()
			d.orders(v1alpha1.GiveBackErase, nil)
		},
		expects: func(d *takenHost, h *v1alpha1.MeshiHost) {
			d.expectKept(h, elseNote, elseNote)
		},
	},
	"nothing written": {
		typ: robotType,
		starts: func(d *takenHost) {
			d.neverInstalled()
			d.orders(v1alpha1.GiveBackErase, func(o *v1alpha1.HostGiveBack) { o.Provisioned = false })
		},
		expects: func(d *takenHost, h *v1alpha1.MeshiHost) {
			d.expectEnded(h, "nothing was written to the disks for it")
			d.expectNoneErased()
			if len(d.did()) > 0 || h.Spec.Hold != nil {
				d.t.Errorf("the server saw %q, and the host is held: %+v", d.did(), h.Spec.Hold)
			}
		},
	},
}

// expectOnce checks that the server saw each of these once.
func (d *takenHost) expectOnce(effects []string) {
	d.t.Helper()
	for _, e := range effects {
		if n := d.srv.Count(e); n != 1 {
			d.t.Errorf("the server saw %q", d.srv.Effects())
		}
	}
}

// TestGiveBackRestarts: meshi stops after each write of the host and of its disks, and
// after each request to the ISP. A new one goes on, and each give-back ends as one that
// nothing stops.
func TestGiveBackRestarts(t *testing.T) {
	s := needSuite(t)
	for name, path := range giveBackPaths {
		starts := func(t *testing.T) *takenHost { return s.takenHost(t, rescueSetup{typ: path.typ}) }
		var writes, requests int
		t.Run(name, func(t *testing.T) {
			d := starts(t)
			n := d.writing(nil, nil)
			path.starts(d)
			from := d.requests
			path.expects(d, d.given())
			writes, requests = *n, d.requests-from
			if writes < 5 {
				t.Fatalf("%d writes: nothing to stop at", writes)
			}
		})
		for n := 1; n <= writes; n++ {
			t.Run(fmt.Sprintf("%s, after write %d", name, n), func(t *testing.T) {
				t.Parallel()
				d := starts(t)
				d.stopsAt(n)
				path.starts(d)
				path.expects(d, d.given())
				d.expectOnce(path.effects)
			})
		}
		for n := 1; n <= requests; n++ {
			t.Run(fmt.Sprintf("%s, after request %d", name, n), func(t *testing.T) {
				t.Parallel()
				d := starts(t)
				path.starts(d)
				d.stopRequest = d.requests + n
				path.expects(d, d.given())
				d.expectOnce(path.effects)
			})
		}
	}
}

// TestGiveBackConflicts: somebody else writes to the host, or to its MeshiHostDisks, right
// before each write of meshi's; and the answer to each write is lost, though it was
// stored. Each give-back ends as one that nobody disturbs, and what the others wrote stays.
func TestGiveBackConflicts(t *testing.T) {
	s := needSuite(t)
	const mark = "example.com/note"
	for _, name := range []string{"erased on Robot", "given up in the middle of the erase", "kept"} {
		path := giveBackPaths[name]
		var writes int
		t.Run(name, func(t *testing.T) {
			d := s.takenHost(t, rescueSetup{typ: path.typ})
			n := d.writing(nil, nil)
			path.starts(d)
			d.given()
			writes = *n
		})
		for n := 1; n <= writes; n++ {
			t.Run(fmt.Sprintf("%s, a conflict at write %d", name, n), func(t *testing.T) {
				t.Parallel()
				d := s.takenHost(t, rescueSetup{typ: path.typ})
				var wrote client.Object
				d.writing(func(at int, obj client.Object) {
					if at != n {
						return
					}
					note := map[string]string{mark: "keep me"}
					if _, ok := obj.(*v1alpha1.MeshiHost); ok {
						wrote = &v1alpha1.MeshiHost{}
						s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Annotations = merged(h.Annotations, note) })
						return
					}
					wrote = &v1alpha1.MeshiHostDisks{}
					change(t, s.c, d.kept(), func(k *v1alpha1.MeshiHostDisks) { k.Annotations = merged(k.Annotations, note) })
				}, nil)
				path.starts(d)
				path.expects(d, d.given())
				d.expectOnce(path.effects)
				if wrote == nil {
					return // (a run whose server booted faster has fewer writes)
				}
				if err := s.c.Get(context.Background(), d.key, wrote); err != nil {
					t.Fatal(err)
				}
				if wrote.GetAnnotations()[mark] == "" {
					t.Error("what somebody else wrote is gone")
				}
			})
			t.Run(fmt.Sprintf("%s, no answer to write %d", name, n), func(t *testing.T) {
				t.Parallel()
				d := s.takenHost(t, rescueSetup{typ: path.typ})
				d.losesAnswer(n)
				path.starts(d)
				path.expects(d, d.given())
				d.expectOnce(path.effects)
			})
		}
	}
}

// merged is a map with more in it.
func merged(to, from map[string]string) map[string]string {
	if to == nil {
		to = map[string]string{}
	}
	for k, v := range from {
		to[k] = v
	}
	return to
}

// TestGiveBackTaken: a meshi that sleeps right before one of its writes, while another one
// gives the host back, and the next machine claims it. As it wakes up it does nothing to
// the server any more, and leaves the next claim alone.
func TestGiveBackTaken(t *testing.T) {
	s := needSuite(t)
	for _, name := range []string{"erased on Robot", "kept", "nothing written"} {
		path := giveBackPaths[name]
		var writes int
		t.Run(name, func(t *testing.T) {
			d := s.takenHost(t, rescueSetup{typ: path.typ})
			n := d.writing(nil, nil)
			path.starts(d)
			d.given()
			writes = *n
		})
		for n := 1; n <= writes; n++ {
			t.Run(fmt.Sprintf("%s, asleep before write %d", name, n), func(t *testing.T) {
				t.Parallel()
				d := s.takenHost(t, rescueSetup{typ: path.typ})
				var saw []string
				d.writing(func(at int, _ client.Object) {
					if at != n {
						return
					}
					paused := d.r
					d.restart()
					path.expects(d, d.given())
					s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) {
						h.Spec.Hold = nil // (somebody released it)
						h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "worker-2"}
					})
					saw = append([]string{}, d.srv.Effects()...)
					d.r = paused
				}, nil)
				path.starts(d)
				for range 200 {
					if saw != nil {
						break
					}
					d.awaitBoot()
					stopping := d.srv.System() == installtest.SystemStopping
					res := d.once()
					if stopping {
						d.awaitShutdown()
					}
					d.clock.Add(res.RequeueAfter)
				}
				if saw == nil {
					t.Skip("this run has fewer writes")
				}
				d.once()
				d.restart()
				for range 5 {
					d.clock.Add(d.once().RequeueAfter)
				}
				h := d.host()
				if c := h.Spec.ConsumerRef; c == nil || c.Name != "worker-2" || h.Spec.GiveBack != nil || !controllerutil.ContainsFinalizer(h, v1alpha1.FinalizerClaimed) {
					t.Errorf("the next claim is %+v, given back %+v, %q", c, h.Spec.GiveBack, h.Finalizers)
				}
				if st := h.Status.GiveBack; st == nil || st.State != v1alpha1.GiveBackEnded || st.Consumer.Name != "worker-1" {
					t.Errorf("status.giveBack %+v", st)
				}
				if now := d.srv.Effects(); !slices.Equal(now, saw) {
					t.Errorf("the server saw %q since the next claim", strings.Join(now[len(saw):], ", "))
				}
			})
		}
	}
}
