// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// readable has the server answer an inspection and an acquisition in the system
// on its disks and in the rescue system.
func (d *rescueHost) readable() {
	d.t.Helper()
	d.srv.Configure(func(o *installtest.Options) {
		before := o.Exec
		o.Exec = func(c *installtest.Command) (int, bool) {
			switch {
			case c.Line == inspect.Command, c.Line == inspect.AcquireCommand:
				_, _ = io.Copy(io.Discard, c.Stdin)
				d.mu.Lock()
				defer d.mu.Unlock()
				d.commands = append(d.commands, c.User+" "+c.Line)
				_, _ = io.WriteString(c.Stdout, d.output)
				return d.status, true
			case c.Line == inspect.LookCommand && c.System == installtest.SystemRunning:
				script, _ := io.ReadAll(c.Stdin)
				_, _ = io.WriteString(c.Stdout, inspecttest.DisksAnswer(inspecttest.DisksEmptyRunning, string(script)))
				return 0, true
			}
			return before(c)
		}
	})
}

// TestNeverWaiting: a server that nobody left in the rescue system costs no
// request to the ISP, no connection and no write of its status more than it did
// before a server could wait there. The numbers are those of that meshi, but for
// an acquire-rescue, which has the server shut down first since: they are its own.
//
// Each run of a step logs in anew, and one whose wait runs out is followed by
// another (docs/design.md, "OS installs": run-installer follows the installer for
// 45 seconds, and looks again later). So the runs wait as long as meshi's do here:
// with the short waits of the other tests, a machine that stands still for a tenth
// of a second would add a login that is no fault of meshi's.
func TestNeverWaiting(t *testing.T) {
	s := needSuite(t)
	inRescue, inInstall := rescueWaits, installWaits
	t.Cleanup(func() { rescueWaits, installWaits = inRescue, inInstall })
	rescueWaits.Rescue, rescueWaits.Down = hostWaits.Rescue, hostWaits.Down
	installWaits = hostWaits
	installWaits.Poll = inInstall.Poll
	type cost struct{ requests, connections, writes int32 }
	for _, tc := range []struct {
		action string
		typ    v1alpha1.ProviderType
		want   cost
	}{
		{v1alpha1.ActionAcquireRescue, robotType, cost{16, 17, 26}},
		{v1alpha1.ActionAcquireRescue, cloudType, cost{13, 17, 26}},
		{v1alpha1.ActionInspect, robotType, cost{0, 1, 2}},
		{v1alpha1.ActionAcquire, robotType, cost{1, 1, 2}},
		{v1alpha1.ActionReset, robotType, cost{3, 0, 2}},
		{v1alpha1.ActionPowerOffHard, cloudType, cost{2, 0, 2}},
		{v1alpha1.ActionInstall, robotType, cost{9, 16, 35}},
	} {
		t.Run(tc.action+", "+string(tc.typ), func(t *testing.T) {
			t.Parallel()
			d := s.installHost(t, rescueSetup{typ: tc.typ, machine: func(o *installtest.Options) {
				// a boot takes a number of connections, and no time
				o.BootTime, o.BootDials = time.Hour, 2
			}})
			if tc.action != v1alpha1.ActionInstall {
				d.readable()
			}
			var got struct{ requests, connections atomic.Int32 }
			var api http.Handler = d.robot
			credentials := map[string]string{"login": "#ws+meshitest", "password": stepsSecret}
			if tc.typ == cloudType {
				api, credentials = d.cloud, map[string]string{"token": stepsSecret}
			}
			credentials["url"] = newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got.requests.Add(1)
				api.ServeHTTP(w, r)
			}))
			s.updateSecret(t, d.key.Namespace, "rescue-credentials", credentials)
			d.through(func(way dialer) dialer {
				return func(ctx context.Context, network, addr string) (net.Conn, error) {
					got.connections.Add(1)
					return way(ctx, network, addr)
				}
			})
			if tc.action == v1alpha1.ActionInstall {
				d.keepSurvey()
				d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
			} else {
				d.ask(tc.action, nil)
			}
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			if n := (cost{got.requests.Load(), got.connections.Load(), int32(d.writes)}); n != tc.want {
				t.Errorf("%+v, before %+v", n, tc.want)
			}
		})
	}
}
