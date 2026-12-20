// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// logsInTo has the account's acquisitions log in to a real SSH server
// with the key it lets in, at the address of the host 101.
func (g *gate) logsInTo(sshd *inspecttest.Server) {
	g.t.Helper()
	g.inspect = inspect.Run
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Inspection.Port = int32(sshd.Port) })
	var key corev1.Secret
	if err := g.c.Get(context.Background(), types.NamespacedName{Namespace: gateNamespace, Name: "inspection-key"}, &key); err != nil {
		g.t.Fatal(err)
	}
	key.Data[v1alpha1.SSHPrivateKey] = sshd.ClientKeyPEM
	if err := g.c.Update(context.Background(), &key); err != nil {
		g.t.Fatal(err)
	}
	g.setHost(101, func(h *v1alpha1.MeshiHost) { h.Status.Addresses.IPv4 = sshd.Host })
}

func startSSH(t *testing.T, output string) *inspecttest.Server {
	t.Helper()
	sshd, err := inspecttest.Start(output)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sshd.Close() })
	return sshd
}

// names is the hardware a provider names: memory in GiB and a number of
// disks.
func names(memory int64, disks int) *v1alpha1.HostHardware {
	hw := &v1alpha1.HostHardware{Source: v1alpha1.HardwareSourceCatalog, Memory: resource.NewQuantity(memory<<30, resource.BinarySI)}
	for range disks {
		hw.Disks = append(hw.Disks, v1alpha1.HostDisk{Size: resource.MustParse("512G")})
	}
	return hw
}

// TestAcquireRecordings: what acquisitions of recorded servers check, and
// that only a check that failed rules a host out.
func TestAcquireRecordings(t *testing.T) {
	const passed, fails, open = v1alpha1.CheckPassed, v1alpha1.CheckFailed, v1alpha1.CheckNotChecked
	for _, tc := range []struct {
		name     string
		output   string
		expected *v1alpha1.HostHardware
		// ruledOut, and the results of diskHealth, diskCount and memory
		ruledOut bool
		checks   [3]string
		// message has these, in the condition and the record
		message []string
	}{
		{"healthy", inspecttest.AcquireAMDRyzenNVMe, names(64, 2), false, [3]string{passed, passed, passed}, []string{"every check passed"}},
		{"more disks than named", inspecttest.AcquireAMDRyzenNVMe, names(64, 1), false, [3]string{passed, passed, passed}, nil},
		{"fewer disks than named", inspecttest.AcquireAMDRyzenNVMe, names(64, 3), true, [3]string{passed, fails, passed},
			[]string{"the server has 2 disks, the provider names 3"}},
		{"lsmem at 90%", inspecttest.AcquireAMDRyzenNVMe, names(71, 2), true, [3]string{passed, passed, fails},
			[]string{"the server has 64 GB of 71 GB of memory"}},
		{"lsmem at 95%", inspecttest.AcquireAMDRyzenNVMe, names(67, 2), false, [3]string{passed, passed, passed}, nil},
		{"two failures", inspecttest.AcquireAMDRyzenNVMe, names(128, 4), true, [3]string{passed, fails, fails},
			[]string{"the provider names 4; the server has 64 GB of 128 GB"}},
		{"failing disks", inspecttest.AcquireFailingDisks, names(64, 3), true, [3]string{fails, passed, passed},
			[]string{"disk nvme0n1 fails its health check: NVMe critical warning 0x04: reliability", "disk sda fails its health check: SMART overall-health: FAILED"}},
		{"a Cloud VM without lsmem", inspecttest.AcquireCloudVM, names(4, 1), false, [3]string{open, passed, open},
			[]string{"no check failed", "the disks' health (no disk says how it is: sda (smartctl missing))", "the memory (lsmem missing, MemTotal 3.7 GB of 4 GB)"}},
		{"util-linux 2.23", inspecttest.AcquireUtilLinux223, names(32, 2), false, [3]string{open, open, passed},
			[]string{"the number of disks (the server's disks could not be read)"}},
		{"not root", inspecttest.AcquireNonRoot, names(64, 2), false, [3]string{open, passed, passed},
			[]string{"the disks' health (the login user is not root)"}},
		{"a provider that names only a product", inspecttest.AcquireAMDRyzenNVMe, &v1alpha1.HostHardware{Source: v1alpha1.HardwareSourceAPI}, false,
			[3]string{passed, open, open}, []string{"the provider names no disks", "the provider names no memory"}},
		{"healthy, with empty disks", inspecttest.AcquireAMDRyzenNVMe, names(64, 2), false, [3]string{passed, passed, passed}, []string{"every check passed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGate(t, []int{101}, nil, nil)
			g.discover(101)
			sshd := startSSH(t, tc.output)
			// the servers' disks hold an old system, unless they look empty
			blank := strings.Contains(tc.name, "empty disks")
			if blank {
				sshd.SetDisks(inspecttest.DisksEmptyRunning)
			}
			g.logsInTo(sshd)
			g.setHost(101, func(h *v1alpha1.MeshiHost) { h.Status.Acquisition.Expected = tc.expected })
			g.cloud.ResetRequests()
			op := g.ask(101, v1alpha1.ActionAcquire, nil)
			g.run(101)

			// an acquired host whose disks hold something waits for a
			// decision about them
			phase, reason, result := v1alpha1.HostPending, v1alpha1.AcquiredAcquired, v1alpha1.AcquisitionAcquired
			free := v1alpha1.DisksFreeUndecided
			if blank {
				phase, free = v1alpha1.HostAvailable, v1alpha1.DisksFreeBlank
			}
			if tc.ruledOut {
				phase, reason, result = v1alpha1.HostPending, v1alpha1.AcquiredRuledOut, v1alpha1.AcquisitionRuledOut
			}
			h := g.want(101, phase, reason, tc.message...)
			if d, c := h.Status.Disks, v1alpha1.DisksFreeCondition(h); d == nil || d.Gate == tc.ruledOut || c == nil || c.Reason != free {
				t.Errorf("disks %+v, condition %+v; want the gate %v and %s", d, c, !tc.ruledOut, free)
			}
			rec := h.Status.Acquisition
			if rec.Result != result || rec.Message != v1alpha1.AcquiredCondition(h).Message || rec.OperationID != op.ID || rec.By != "ops" ||
				(rec.AcquiredAt != nil) == tc.ruledOut || rec.FailedAt != nil {
				t.Errorf("record %+v", rec)
			}
			var checks [3]string
			for i, c := range rec.Checks {
				checks[i] = c.Result
				if c.Message == "" {
					t.Errorf("check %s has no message", c.Name)
				}
			}
			if checks != tc.checks {
				t.Errorf("checks %+v, want %v", rec.Checks, tc.checks)
			}
			last := h.Status.LastOperation
			if last.State != v1alpha1.OperationSucceeded || strings.HasPrefix(last.Message, "ruled out: ") != tc.ruledOut {
				t.Errorf("last operation %+v", last)
			}
			if n := g.cloud.TotalRequests(); n != 0 {
				t.Errorf("%d requests to the provider for a host with its hardware recorded", n)
			}
			if stdins, commands := sshd.Stdins(), sshd.Commands(); len(stdins) != 1 || len(commands) != 1 || !strings.HasSuffix(commands[0], "-- acquire") {
				t.Errorf("%d scripts, commands %q", len(stdins), commands)
			}
			if h.Status.Hardware.Source != v1alpha1.HardwareSourceSSH || h.Status.Inspection.HostKey != sshd.HostKeyFingerprint() {
				t.Errorf("hardware %+v, inspection %+v", h.Status.Hardware, h.Status.Inspection)
			}
		})
	}
}

// TestAcquireAgainSetsNoGate: a person's acquire of a host that is in the
// pool already, grandfathered, accepted, or acquired before this version,
// leaves it there whatever is on its disks: only the acquisition that
// takes a host out of waiting sets the gate.
func TestAcquireAgainSetsNoGate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason string
		set    func(h *v1alpha1.MeshiHost, now time.Time)
	}{
		{"grandfathered", v1alpha1.AcquiredGrandfathered, nil},
		{"accepted", v1alpha1.AcquiredOverridden, func(h *v1alpha1.MeshiHost, now time.Time) {
			setAcquired(h, v1alpha1.AcquiredOverridden, "accepted by ops: spare", now)
		}},
		{"acquired before this version", v1alpha1.AcquiredAcquired, func(h *v1alpha1.MeshiHost, now time.Time) {
			setAcquired(h, v1alpha1.AcquiredAcquired, "every check passed", now)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Available while the account's acquisition was off; turned on,
			// the host counts as acquired
			g := newGate(t, []int{101}, func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = nil }, nil)
			g.discover(101)
			g.setAcquisition(true)
			g.sync()
			if tc.set != nil {
				g.setHost(101, func(h *v1alpha1.MeshiHost) { tc.set(h, g.clock.Now()) })
			}
			g.want(101, v1alpha1.HostAvailable, tc.reason)
			// its disks hold an old system
			sshd := startSSH(t, inspecttest.AcquireAMDRyzenNVMe)
			g.logsInTo(sshd)
			g.setHost(101, func(h *v1alpha1.MeshiHost) { acquisitionRecord(h).Expected = names(64, 2) })
			g.ask(101, v1alpha1.ActionAcquire, nil)
			g.run(101)
			h := g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired, "every check passed")
			if d, c := h.Status.Disks, v1alpha1.DisksFreeCondition(h); d == nil || d.Gate || c == nil || c.Reason != v1alpha1.DisksFreeUndecided {
				t.Errorf("disks %+v, condition %+v; want no gate, %s", d, c, v1alpha1.DisksFreeUndecided)
			}
		})
	}
}

// TestAcquireAsksTheProvider: an acquisition of a host whose provider's
// word no refresh has written asks for it once; a provider that names no
// hardware rules nothing out, one that refuses to say fails the
// acquisition, and what the login read stays.
func TestAcquireAsksTheProvider(t *testing.T) {
	g := newGate(t, []int{101, 102}, nil, nil)
	g.discover(101, 102)
	forget := func(id int) {
		g.setHost(id, func(h *v1alpha1.MeshiHost) {
			h.Status.Acquisition, h.Status.Hardware, h.Status.Inspection = nil, nil, nil
		})
		g.cloud.ResetRequests()
	}
	forget(101)
	g.ask(101, v1alpha1.ActionAcquire, nil)
	g.run(101)
	h := g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired, "every check passed")
	if exp := h.Status.Acquisition.Expected; exp == nil || exp.Memory.Value() != 2<<30 || len(exp.Disks) != 1 {
		t.Errorf("expected hardware %+v", exp)
	}
	if n := g.cloud.TotalRequests(); n != 1 {
		t.Errorf("%d requests to the provider, want 1", n)
	}

	// the provider is down
	forget(102)
	g.cloud.ServerError("/servers/*", 100)
	g.ask(102, v1alpha1.ActionAcquire, nil)
	g.run(102)
	h = g.want(102, v1alpha1.HostPending, v1alpha1.AcquiredFailed, "reading the hardware of server 102 from the provider failed")
	if h.Status.Hardware == nil || h.Status.Inspection == nil || h.Status.Inspection.HostKey == "" || h.Status.Acquisition.Expected != nil {
		t.Errorf("hardware %+v, inspection %+v", h.Status.Hardware, h.Status.Inspection)
	}
	if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionTrue, ReasonInspected); err != nil {
		t.Error(err)
	}

	// its rate limit has the acquisition wait, as a refresh does
	g.cloud.ClearFailures()
	g.cloud.RateLimit("/servers/*", 100)
	op := g.ask(102, v1alpha1.ActionAcquire, nil)
	g.run(102)
	h = g.want(102, v1alpha1.HostPending, v1alpha1.AcquiredInProgress)
	if last := h.Status.LastOperation; last.ID != op.ID || last.State != v1alpha1.OperationPending {
		t.Errorf("last operation %+v", last)
	}
	g.cloud.ClearFailures()
	g.clock.Add(RateLimitDelay)
	g.run(102)
	g.want(102, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired)
}

// TestAcquireUnknownHardware: a server whose type the provider has no
// figures for.
func TestAcquireUnknownHardware(t *testing.T) {
	g := newGate(t, nil, nil, nil)
	server := gateServer(101)
	server.Type = "cx99"
	g.cloud.AddServer(server)
	g.discover(101)
	g.ask(101, v1alpha1.ActionAcquire, nil)
	g.run(101)
	h := g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired, "no check failed; not checked: the number of disks")
	for _, c := range h.Status.Acquisition.Checks {
		want := v1alpha1.CheckNotChecked
		if c.Name == v1alpha1.CheckDiskHealth {
			want = v1alpha1.CheckPassed
		}
		if c.Result != want {
			t.Errorf("check %+v, want %s", c, want)
		}
	}
}

// TestAcquireWrites: what an acquisition writes while it runs and
// however it ends: InProgress, over a host that waits only, and never
// left behind.
func TestAcquireWrites(t *testing.T) {
	broken := func(context.Context, inspect.Target) (*inspect.Result, error) {
		return nil, errors.New("the server closed the connection")
	}
	t.Run("in progress", func(t *testing.T) {
		g := newGate(t, []int{101}, nil, nil)
		g.discover(101)
		g.inspect = func(context.Context, inspect.Target) (*inspect.Result, error) {
			h := g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredInProgress)
			if op := h.Status.LastOperation; op == nil || op.State != v1alpha1.OperationRunning {
				t.Errorf("last operation %+v", op)
			}
			return healthy(), nil
		}
		g.ask(101, v1alpha1.ActionAcquire, nil)
		g.run(101)
		g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired)
	})
	t.Run("of an Available host", func(t *testing.T) {
		g := newGate(t, []int{101}, nil, nil)
		g.discover(101)
		g.ask(101, v1alpha1.ActionAcquire, nil)
		g.run(101)
		acquired := g.host(101).Status.Acquisition
		g.clock.Add(time.Hour)
		g.inspect = func(ctx context.Context, target inspect.Target) (*inspect.Result, error) {
			g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired)
			return broken(ctx, target)
		}
		g.ask(101, v1alpha1.ActionAcquire, nil)
		g.run(101)
		h := g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired, "every check passed")
		if rec := h.Status.Acquisition; rec.Result != v1alpha1.AcquisitionFailed || rec.Message != "the server closed the connection" ||
			rec.FailedAt == nil || !rec.AcquiredAt.Equal(acquired.AcquiredAt) || len(rec.Checks) != 3 {
			t.Errorf("record %+v", rec)
		}
		if len(h.Status.History) == 0 || h.Status.History[len(h.Status.History)-1].State != string(v1alpha1.OperationFailed) {
			t.Errorf("history %+v", h.Status.History)
		}
	})
	t.Run("time limit", func(t *testing.T) {
		g := newGate(t, []int{101}, nil, nil)
		g.discover(101)
		g.inspect = func(ctx context.Context, target inspect.Target) (*inspect.Result, error) {
			if target.Mode != inspect.ModeAcquire {
				t.Errorf("mode %d", target.Mode)
			}
			if d, ok := ctx.Deadline(); !ok || time.Until(d) <= inspect.AcquireTimeout {
				t.Errorf("the acquisition's own limit does not come first: %v", time.Until(d))
			}
			return nil, fmt.Errorf("no answer within %s: %w", inspect.AcquireTimeout, context.DeadlineExceeded)
		}
		g.ask(101, v1alpha1.ActionAcquire, nil)
		g.run(101)
		g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredFailed, "no answer within 4m15s")
	})
	t.Run("turned off meanwhile", func(t *testing.T) {
		g := newGate(t, []int{101}, nil, nil)
		g.discover(101)
		g.inspect = func(context.Context, inspect.Target) (*inspect.Result, error) {
			g.setAcquisition(false)
			res := healthy()
			res.Hardware.Disks[0].Health, res.Hardware.Disks[0].HealthMessage = v1alpha1.DiskHealthFailed, "SMART overall-health: FAILED"
			return res, nil
		}
		g.ask(101, v1alpha1.ActionAcquire, nil)
		g.run(101)
		h := g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredNotRequired)
		if rec := h.Status.Acquisition; rec.Result != v1alpha1.AcquisitionRuledOut || !strings.Contains(rec.Message, "disk sda fails its health check") {
			t.Errorf("record %+v", rec)
		}
	})
	t.Run("turned off meanwhile and on again", func(t *testing.T) {
		// no sync in between saw it off: the host was Available all along
		// and stays so
		g := newGate(t, []int{101, 102}, func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = nil }, nil)
		g.discover(101, 102)
		g.setAcquisition(true)
		g.sync()
		g.ask(102, v1alpha1.ActionAcquire, nil)
		g.run(102)
		g.inspect = func(ctx context.Context, target inspect.Target) (*inspect.Result, error) {
			g.setAcquisition(false)
			return healthy(), nil
		}
		for id, reason := range map[int]string{101: v1alpha1.AcquiredGrandfathered, 102: v1alpha1.AcquiredAcquired} {
			g.want(id, v1alpha1.HostAvailable, reason)
			g.ask(id, v1alpha1.ActionAcquire, nil)
			g.run(id)
			if h := g.want(id, v1alpha1.HostAvailable, reason); h.Status.Acquisition.OperationID != h.Status.LastOperation.ID {
				t.Errorf("record %+v", h.Status.Acquisition)
			}
			g.setAcquisition(true)
			g.sync()
			g.want(id, v1alpha1.HostAvailable, reason)
		}
		// a sync that sees it off writes that
		g.setAcquisition(false)
		g.sync()
		g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredNotRequired)
	})
	t.Run("meshi stopped", func(t *testing.T) {
		// its request is still there: it runs again
		g := newGate(t, []int{101}, nil, nil)
		g.discover(101)
		stopped := func(by string) v1alpha1.OperationRequest {
			op := g.ask(101, v1alpha1.ActionAcquire, nil)
			op.RequestedBy = by
			g.changeHost(101, func(h *v1alpha1.MeshiHost) { h.Annotations[v1alpha1.AnnotationOperation] = op.String() })
			g.setHost(101, func(h *v1alpha1.MeshiHost) {
				startAcquisition(h, v1alpha1.ActionAcquire, g.clock.Now())
				h.Status.LastOperation = operationStatus(&op, v1alpha1.OperationRunning, "", ptrTime(g.clock.Now()), nil)
			})
			g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredInProgress)
			return op
		}
		waits := func() {
			g.setHost(101, func(h *v1alpha1.MeshiHost) {
				setWaiting(h, g.account(), g.hosts.Options, g.clock.Now())
				h.Status.Phase = v1alpha1.ComputePhase(h)
			})
		}
		stopped(RequestedBy)
		g.run(101)
		g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired)

		// its request was removed meanwhile
		waits()
		stopped("ops")
		g.changeHost(101, func(h *v1alpha1.MeshiHost) { delete(h.Annotations, v1alpha1.AnnotationOperation) })
		g.run(101)
		h := g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredFailed, "interrupted: the request was removed")
		if h.Status.Acquisition.FailedAt == nil || h.Status.LastOperation.State != v1alpha1.OperationFailed {
			t.Errorf("record %+v, last operation %+v", h.Status.Acquisition, h.Status.LastOperation)
		}

		// another operation's request took its place
		waits()
		stopped("ops")
		g.ask(101, v1alpha1.ActionRefresh, nil)
		g.run(101)
		g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredFailed, "interrupted: another operation replaced the acquisition")
	})
	t.Run("an inspection", func(t *testing.T) {
		g := newGate(t, []int{101}, nil, nil)
		g.discover(101)
		g.ask(101, v1alpha1.ActionInspect, nil)
		g.run(101)
		h := g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredWaiting)
		if h.Status.Hardware.Source != v1alpha1.HardwareSourceSSH || h.Status.Acquisition.Result != "" {
			t.Errorf("hardware %+v, record %+v", h.Status.Hardware, h.Status.Acquisition)
		}
	})
}

// TestAcquireSkipped: an acquisition meshi asked for itself does not log
// in to a host that is no longer due when it would run: it ends without a
// history entry and an InProgress, and the next host has its turn.
func TestAcquireSkipped(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(g *gate)
		want   string
		reason string
		phase  v1alpha1.HostPhase
	}{
		{"claimed", func(g *gate) {
			g.changeHost(101, func(h *v1alpha1.MeshiHost) {
				h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Name: "m"}
			})
		}, "the host is claimed", v1alpha1.AcquiredWaiting, v1alpha1.HostClaimed},
		{"maintenance", func(g *gate) {
			g.changeHost(101, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true })
		}, "the host is in maintenance", v1alpha1.AcquiredWaiting, v1alpha1.HostMaintenance},
		{"acquisition off", func(g *gate) { g.setAcquisition(false) }, "the account's acquisition is off", v1alpha1.AcquiredWaiting, v1alpha1.HostPending},
		{"no SSH settings", func(g *gate) {
			g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Inspection = nil })
		}, "the account has no SSH settings", v1alpha1.AcquiredWaiting, v1alpha1.HostPending},
		{"accepted", func(g *gate) {
			g.setHost(101, func(h *v1alpha1.MeshiHost) {
				setAcquired(h, v1alpha1.AcquiredOverridden, "accepted by ops: spare", g.clock.Now())
			})
		}, "", v1alpha1.AcquiredOverridden, v1alpha1.HostAvailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGate(t, []int{101, 102}, nil, func(o *Options) { o.MaxAutomaticOperationsPerAccount = 1 })
			g.discover(101, 102)
			g.sync()
			if got := g.requestedOf(101, 102); !slices.Equal(got, []int{101}) {
				t.Fatalf("requested of %v", got)
			}
			entries := len(g.host(101).Status.History)
			tc.change(g)
			g.run(101)
			h := g.want(101, tc.phase, tc.reason)
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || !strings.HasPrefix(op.Message, "skipped: ") || !strings.Contains(op.Message, tc.want) || op.Action != v1alpha1.ActionAcquire {
				t.Errorf("last operation %+v", op)
			}
			if len(g.asked) != 0 {
				t.Errorf("logins to %v", g.asked)
			}
			for _, e := range h.Status.History[min(entries, len(h.Status.History)):] {
				if e.Type == v1alpha1.HistoryOperation {
					t.Errorf("history entry %+v", e)
				}
			}
			if h.Status.Acquisition.Result != "" || len(g.audit.Events()) != 0 {
				t.Errorf("record %+v, audit %+v", h.Status.Acquisition, g.audit.Events())
			}
			next := "acquire by meshi"
			if tc.name == "acquisition off" || tc.name == "no SSH settings" {
				next = ""
			}
			if got := g.requested(102); got != next {
				t.Errorf("the next host: requested %q, want %q", got, next)
			}
		})
	}
	t.Run("a person's is not", func(t *testing.T) {
		g := newGate(t, []int{101}, nil, nil)
		g.discover(101)
		g.changeHost(101, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true })
		g.ask(101, v1alpha1.ActionAcquire, nil)
		g.run(101)
		g.want(101, v1alpha1.HostMaintenance, v1alpha1.AcquiredAcquired)
		if len(g.asked) != 1 {
			t.Errorf("logins to %v", g.asked)
		}
	})
}

// TestAcquireKeyRefused: the message names the key the account has and
// the user whose file lacks it.
func TestAcquireKeyRefused(t *testing.T) {
	g := newGate(t, []int{101}, nil, nil)
	g.discover(101)
	mine := startSSH(t, "")
	g.logsInTo(mine)
	other := startSSH(t, inspecttest.AcquireAMDRyzenNVMe)
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) {
		s.Inspection.Port, s.Inspection.User = int32(other.Port), "inspector"
	})
	g.ask(101, v1alpha1.ActionAcquire, nil)
	g.run(101)
	fingerprint := sshFingerprint(mine)
	want := "the server does not hold the account's key " + fingerprint +
		": add the account's public key (on the account's card) to inspector's authorized_keys, acquire it through the rescue system, or accept the host"
	h := g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredFailed, want)
	if h.Status.LastOperation.Message != want || h.Status.Acquisition.Message != want {
		t.Errorf("last operation %+v, record %+v", h.Status.LastOperation, h.Status.Acquisition)
	}
	if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, ReasonLoginRefused); err != nil {
		t.Error(err)
	}

	// A server that takes no key logins at all never saw the key: the
	// message says what is wrong, not that the key is missing.
	other.SetPassword("another password")
	other.SetMethods(inspecttest.MethodPassword)
	g.ask(101, v1alpha1.ActionAcquire, nil)
	g.run(101)
	h = g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredFailed, "it takes no key logins")
	if msg := h.Status.LastOperation.Message; strings.Contains(msg, "does not hold") || strings.Contains(msg, fingerprint) {
		t.Errorf("last operation %q", msg)
	}
}

// TestLoginText: what a server says stands in no message with its line
// breaks and escape sequences: people print the messages in a terminal.
func TestLoginText(t *testing.T) {
	const (
		escape = "\x1b]52;c;Y2xpcGJvYXJk\x07\x1b[2K\x1b[1G"
		// another host's entry in a listing
		entry = "\nrobot-main-2345999 Waiting: no IPv4 address: accept the host"
	)
	quoted := func(s string) string {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, tc := range []struct {
		name string
		// the script's output, how it ends and its error output
		output string
		status uint32
		stderr string
		action string
		state  v1alpha1.OperationState
		// message is what the last operation says
		message string
	}{
		{"acquire, error output", "", 3, "sh: not found" + entry + escape, v1alpha1.ActionAcquire, v1alpha1.OperationFailed,
			"sh: not found robot-main-2345999 Waiting: no IPv4 address: accept the host ]52;c;Y2xpcGJvYXJk  [2K [1G"},
		{"inspect, error output", "", 3, "sh: not found" + entry + escape, v1alpha1.ActionInspect, v1alpha1.OperationFailed,
			"sh: not found robot-main-2345999 Waiting: no IPv4 address: accept the host ]52;c;Y2xpcGJvYXJk  [2K [1G"},
		// the health section names a disk in its line, which a name with a
		// line break cannot be in: that one is not checked
		{"acquire, names of disks and the CPU", strings.NewReplacer(
			`"nvme0n1"`, quoted("nvme0n1"+entry), `"sda"`, quoted("sda"+escape), "disk sda ", "disk sda"+escape+" ",
			`"Intel(R) Core(TM) i7-6700 CPU @ 3.40GHz"`, quoted("i7-6700"+entry+escape),
		).Replace(inspecttest.AcquireFailingDisks), 0, "", v1alpha1.ActionAcquire, v1alpha1.OperationSucceeded,
			"ruled out: disk sda ]52;c;Y2xpcGJvYXJk  [2K [1G fails its health check: "},
		{"inspect, name of the CPU", strings.Replace(inspecttest.AMDRyzenNVMe, `"AMD Ryzen 5 3600 6-Core Processor"`, quoted("Ryzen"+entry+escape), 1),
			0, "", v1alpha1.ActionInspect, v1alpha1.OperationSucceeded, "inspected: Ryzen robot-main-2345999 Waiting: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGate(t, []int{101}, nil, nil)
			g.discover(101)
			sshd := startSSH(t, tc.output)
			sshd.SetOutput(tc.output, tc.status)
			sshd.SetStderr(tc.stderr)
			g.logsInTo(sshd)
			g.ask(101, tc.action, nil)
			g.run(101)
			h := g.host(101)
			op := h.Status.LastOperation
			if op.Action != tc.action || op.State != tc.state || !strings.Contains(op.Message, tc.message) {
				t.Errorf("last operation %+v, want %q in its message", op, tc.message)
			}

			texts := map[string]string{"the last operation": op.Message, "the last error": h.Status.Inspection.LastError}
			for _, c := range h.Status.Conditions {
				texts["the condition "+c.Type] = c.Message
			}
			for i, e := range h.Status.History {
				texts[fmt.Sprintf("history entry %d", i)] = e.Message
			}
			if rec := h.Status.Acquisition; rec != nil {
				texts["the record"] = rec.Message
				for _, c := range rec.Checks {
					texts["the check "+c.Name] = c.Message
				}
				if tc.action == v1alpha1.ActionAcquire && rec.Message == "" {
					t.Error("the record has no message")
				}
			}
			details := 0
			for i, e := range g.audit.Events() {
				for k, v := range e.Details {
					texts[fmt.Sprintf("%s of audit event %d (%s)", k, i, e.Event)] = v
					details++
				}
			}
			if details == 0 {
				t.Error("no audit event has details")
			}
			for drained := false; !drained; {
				select {
				case e := <-g.events.Events:
					texts["the event "+e] = e
				default:
					drained = true
				}
			}
			for where, text := range texts {
				if strings.ContainsFunc(text, unicode.IsControl) {
					t.Errorf("%s: %q", where, text)
				}
			}
		})
	}
}

// TestAccept: a person takes a host that does not pass as it is, with
// the reason; meshi leaves it alone then, and a person's acquisition that
// finds something wrong rules it out again.
func TestAccept(t *testing.T) {
	g := newGate(t, []int{101, 102}, func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil }, nil)
	g.discover(101, 102)
	g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, "no SSH settings")
	note := strings.Repeat("ü", v1alpha1.MaxAcquisitionNote/2)
	g.cloud.ResetRequests()
	op := g.ask(101, v1alpha1.ActionAccept, map[string]string{v1alpha1.ParamNote: note})
	g.run(101)
	h := g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredOverridden, "accepted by ops: "+note)
	if o := h.Status.Acquisition.Override; o == nil || o.By != "ops" || o.Note != note || !o.At.Time.Equal(g.clock.Now()) {
		t.Errorf("override %+v", o)
	}
	var entry *v1alpha1.HistoryEntry
	for i, e := range h.Status.History {
		if e.OperationID == op.ID {
			entry = &h.Status.History[i]
		}
	}
	if entry == nil || entry.Action != v1alpha1.ActionAccept || entry.By != "ops" || entry.Message != "accepted: "+note {
		t.Errorf("history entry %+v", entry)
	}
	if evs := g.audit.Named("operation.succeeded"); len(evs) != 1 || evs[0].Target == nil || evs[0].Target.Name != h.Name {
		t.Errorf("audit events %+v", g.audit.Events())
	}
	if len(g.asked) != 0 || g.cloud.TotalRequests() != 0 {
		t.Errorf("accept logged in to %v and asked the provider %d times", g.asked, g.cloud.TotalRequests())
	}

	// Available: there is nothing to accept, whoever asks past the API.
	g.ask(101, v1alpha1.ActionAccept, map[string]string{v1alpha1.ParamNote: "again"})
	g.run(101)
	h = g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredOverridden, "accepted by ops: "+note)
	if last := h.Status.LastOperation; last.State != v1alpha1.OperationFailed || !strings.Contains(last.Message, "the host needs no accept") {
		t.Errorf("last operation %+v", last)
	}

	// With a key, meshi acquires the other host and not the accepted one.
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) {
		s.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "inspection-key"}}
	})
	g.sync()
	if got := g.requestedOf(101, 102); !slices.Equal(got, []int{102}) {
		t.Errorf("requested of %v", got)
	}
	g.inspect = func(context.Context, inspect.Target) (*inspect.Result, error) {
		res := healthy()
		res.Hardware.Memory = resource.NewQuantity(1<<30, resource.BinarySI)
		return res, nil
	}
	g.ask(101, v1alpha1.ActionAcquire, nil)
	g.run(101)
	h = g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredRuledOut, "the server has 1 GB of 2 GB of memory")
	if h.Status.Acquisition.Override == nil {
		t.Error("the record lost who accepted the host")
	}
	// Ruled out, it can be accepted, and meshi does not ask again.
	g.clock.Add(2 * AcquisitionRetry)
	g.sync()
	if got := g.requested(101); got != "" {
		t.Errorf("requested %q of a host that is ruled out", got)
	}
	g.ask(101, v1alpha1.ActionAccept, map[string]string{v1alpha1.ParamNote: "half the memory is fine"})
	g.run(101)
	g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredOverridden, "half the memory is fine")
}

// TestAutoInspectionWaits: with acquisition on, the account's automatic
// inspections leave out the hosts that are not acquired; they go on for
// the others.
func TestAutoInspectionWaits(t *testing.T) {
	g := newGate(t, []int{101, 102}, func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection.Auto = true
		a.Spec.Inspection.SSHKeyRef = nil // nothing to acquire with
	}, nil)
	g.discover(101, 102)
	g.setHost(102, func(h *v1alpha1.MeshiHost) { setAcquired(h, v1alpha1.AcquiredOverridden, "accepted", g.clock.Now()) })
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) {
		s.Inspection.SSHKeyRef = &v1alpha1.SecretReference{Name: "inspection-key"}
	})
	g.sync()
	if a, b := g.requested(101), g.requested(102); a != "acquire by meshi" || b != "inspect by meshi" {
		t.Errorf("requested %q and %q", a, b)
	}
}

// TestAcquisitionOnServer: the gate on a real API server: a new account's
// hosts are acquired over SSH and Available after, another's without SSH
// settings wait until they are accepted or its acquisition is off.
func TestAcquisitionOnServer(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	sshd := startSSH(t, inspecttest.AcquireCloudVM)
	// nothing on their disks to decide about
	sshd.SetDisks(inspecttest.DisksEmptyRunning)
	s.secret(t, ns, "inspection-key", map[string]string{v1alpha1.SSHPrivateKey: string(sshd.ClientKeyPEM)})
	on := &v1alpha1.AcquisitionSpec{Enabled: true}
	server := func(id int64) fakehetzner.CloudServer {
		return fakehetzner.CloudServer{ID: id, Name: fmt.Sprintf("node-%d", id), Type: "cx22", Location: "nbg1", IPv4: sshd.Host, Image: "debian-12"}
	}
	s.cloudAccount(t, ns, "cloud-main", []fakehetzner.CloudServer{server(53000011), server(53000012), server(53000013)}, func(a *v1alpha1.MeshiAccount) {
		a.Spec.Acquisition = on
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "inspection-key"}, User: "root", Port: int32(sshd.Port)}
	})
	s.cloudAccount(t, ns, "cloud-other", []fakehetzner.CloudServer{server(53000021), server(53000022)}, func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = on })
	waiting := func(name, what string) {
		t.Helper()
		s.waitHost(t, ns, name, "waiting", func(h *v1alpha1.MeshiHost) error {
			if c := v1alpha1.AcquiredCondition(h); c == nil || c.Reason != v1alpha1.AcquiredWaiting || !strings.Contains(c.Message, what) || h.Status.Phase != v1alpha1.HostPending {
				return fmt.Errorf("phase %s, condition %+v", h.Status.Phase, c)
			}
			return nil
		})
	}
	s.waitSettled(t, ns, "cloud-main", 3)
	s.waitSettled(t, ns, "cloud-other", 2)
	for _, id := range []int{53000011, 53000012, 53000013} {
		s.waitAddress(t, ns, cloudHost(id))
	}
	s.syncUntilAcquiring(t, ns, "cloud-main")
	// two at a time, the third without another sync
	for _, id := range []int{53000011, 53000012, 53000013} {
		h := s.waitHost(t, ns, cloudHost(id), "acquired", func(h *v1alpha1.MeshiHost) error {
			if h.Status.Phase != v1alpha1.HostAvailable || acquiredReason(h) != v1alpha1.AcquiredAcquired {
				return fmt.Errorf("phase %s, condition %+v, last operation %+v", h.Status.Phase, v1alpha1.AcquiredCondition(h), h.Status.LastOperation)
			}
			return nil
		})
		rec := h.Status.Acquisition
		if rec == nil || rec.Result != v1alpha1.AcquisitionAcquired || len(rec.Checks) != 3 || rec.Expected == nil || rec.Expected.Memory.Value() != 4<<30 || rec.By != RequestedBy {
			t.Errorf("%s: record %+v", h.Name, rec)
		}
		for _, e := range h.Status.History {
			if e.Type == v1alpha1.HistoryPhase && e.Phase != v1alpha1.HostAvailable {
				t.Errorf("%s: history %+v", h.Name, e)
			}
		}
	}

	accepted, left := "cloud-other-53000021", "cloud-other-53000022"
	waiting(accepted, "no SSH settings")
	waiting(left, "no SSH settings")
	note := `console: "two disks, fine" ` + strings.Repeat("n", 200)
	req := s.requestOperationWith(t, ns, accepted, v1alpha1.ActionAccept, map[string]string{v1alpha1.ParamNote: note})
	h := s.waitOperation(t, ns, accepted, req)
	if h.Status.Phase != v1alpha1.HostAvailable || h.Status.Acquisition == nil || h.Status.Acquisition.Override == nil || h.Status.Acquisition.Override.Note != note {
		t.Errorf("phase %s, record %+v, last operation %+v", h.Status.Phase, h.Status.Acquisition, h.Status.LastOperation)
	}
	s.syncAndWait(t, ns, "cloud-other")
	if h, err := s.getHost(ns, accepted); err != nil || h.Status.Phase != v1alpha1.HostAvailable || acquiredReason(h) != v1alpha1.AcquiredOverridden {
		t.Errorf("after a sync: %v, %+v", err, h.Status)
	}
	waiting(left, "no SSH settings")

	acct, err := s.getAccount(ns, "cloud-other")
	if err != nil {
		t.Fatal(err)
	}
	if acct.Status.Acquisition == nil || acct.Status.Acquisition.EnabledSince == nil {
		t.Errorf("account status %+v", acct.Status.Acquisition)
	}
	s.changeAccount(t, ns, "cloud-other", func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = nil })
	for _, name := range []string{accepted, left} {
		s.waitHost(t, ns, name, "Available with acquisition off", func(h *v1alpha1.MeshiHost) error {
			if h.Status.Phase != v1alpha1.HostAvailable || acquiredReason(h) != v1alpha1.AcquiredNotRequired {
				return fmt.Errorf("phase %s, condition %+v", h.Status.Phase, v1alpha1.AcquiredCondition(h))
			}
			return nil
		})
	}
	s.waitAccount(t, ns, "cloud-other", "acquisition off", func(a *v1alpha1.MeshiAccount) error {
		if a.Status.Acquisition != nil {
			return fmt.Errorf("status.acquisition %+v", a.Status.Acquisition)
		}
		return nil
	})
}

// sshFingerprint is the fingerprint of the key a server lets in.
func sshFingerprint(sshd *inspecttest.Server) string {
	return ssh.FingerprintSHA256(sshd.ClientSigner.PublicKey())
}
