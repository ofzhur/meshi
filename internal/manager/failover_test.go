//go:build unix

// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/leader"
	"github.com/ofzhur/meshi/internal/testpostgres"
	"github.com/ofzhur/ump/pkg/install/installtest"
)

// thePOST and theGET are the requests to the ISP that a reboot of the server
// has.
var (
	thePOST = "POST /reset/" + strconv.Itoa(fleetServer)
	theGET  = "GET /reset/" + strconv.Itoa(fleetServer)
)

// once has do called with the first request of this kind to the ISP, which
// waits meanwhile.
func (f *fleet) once(request string, do func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var first sync.Once
	f.atCall = func(method, path string) {
		if method+" "+path == request {
			first.Do(do)
		}
	}
}

// expectReboots checks how often the ISP was asked to restart the server.
func (f *fleet) expectReboots(want int) {
	f.Helper()
	if got := f.robot.Resets(fleetServer); len(got) != want {
		f.Errorf("the server was restarted %d times, want %d: %q", len(got), want, got)
	}
}

// expectReboot asks p for a reboot, which happens once.
func (f *fleet) expectReboot(p *process) {
	f.Helper()
	before := len(f.robot.Resets(fleetServer))
	if op := f.waitOperation(p.ask(v1alpha1.ActionReboot, nil), patience); op.State != v1alpha1.OperationSucceeded {
		f.Errorf("the reboot asked of %s ended %s: %s", p.name, op.State, op.Message)
	}
	f.expectReboots(before + 1)
}

// expectLost checks that a process has ended as a leader that has lost the lead,
// and with a line that has text.
func (p *process) expectLost(text string) {
	p.f.Helper()
	if code := p.waitEnd(patience); code != 1 {
		p.f.Errorf("%s ended with %d, want 1", p.name, code)
	}
	if log := p.log.String(); !strings.Contains(log, "meshi ends at once, for it has lost the lead") || !strings.Contains(log, text) || !strings.Contains(log, "audit.stopping") {
		p.f.Errorf("%s does not say that it has lost the lead for %q, or audit.stopping", p.name, text)
	}
}

// TestLeadGoesOn: a meshi that stops hands the lead to the next one, and one
// that crashes leaves it when its Lease is over, also when the next one is the
// same after a restart. An operation that is asked of a meshi that does not
// lead is done by the one that does.
func TestLeadGoesOn(t *testing.T) {
	f := newFleet(t)
	a := f.start("a", nil)
	a.waitLeads(patience)
	b := f.start("b", nil)
	f.waitListed()
	f.expectReboot(b)
	var events eventsv1.EventList
	waitFor(t, "an event of the leader", patience, func() error {
		if err := f.c.List(context.Background(), &events, client.InNamespace(fleetHost.Namespace)); err != nil {
			return err
		}
		if len(events.Items) == 0 {
			return errors.New("there is none")
		}
		return nil
	})

	a.signal(syscall.SIGTERM)
	if code := a.waitEnd(patience); code != 0 || !strings.Contains(a.log.String(), "handed the lead back") {
		t.Errorf("a clean stop ended with %d", code)
	}
	b.waitLeads(patience)
	f.expectReboot(b)

	b.kill()
	last := f.lease().RenewTime.Time
	c := f.start("c", nil)
	waitFor(t, "the API of a meshi that waits for the lead", patience, func() error {
		code, body, err := get(c.api+"/api/v1/hosts/"+fleetHost.Namespace+"/"+fleetHost.Name, "")
		if err == nil && code != http.StatusOK {
			err = fmt.Errorf("%d: %s", code, body)
		}
		return err
	})
	c.waitLeads(patience)
	if after := f.lease().AcquireTime.Sub(last); after < f.times().Lease {
		t.Errorf("another meshi leads %s after the last renewal of one that crashed", after)
	}
	f.expectReboot(c)
}

// TestLeaderFrozen: the leader stands still in the middle of a reboot until
// another one leads. When it goes on, it calls nobody, writes nothing and ends.
// The reboot that it may have asked for is not asked for again.
func TestLeaderFrozen(t *testing.T) {
	for _, tc := range []struct {
		name, at string
		reboots  int
	}{
		{"before the call", theGET, 0},
		{"with the call on its way", thePOST, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFleet(t)
			a := f.start("a", nil)
			a.waitLeads(patience)
			f.waitListed()
			b := f.start("b", nil)
			frozen, leads := make(chan struct{}), make(chan struct{})
			f.once(tc.at, func() {
				a.signal(syscall.SIGSTOP)
				close(frozen)
				<-leads
			})
			id := b.ask(v1alpha1.ActionReboot, nil)
			<-frozen
			b.waitLeads(patience)
			op := f.waitOperation(id, patience)
			if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "interrupted") {
				t.Errorf("the reboot ended %s: %s", op.State, op.Message)
			}
			if !a.running() {
				t.Fatal("a did not stand still")
			}
			before, lease := f.getHost(), f.lease()
			close(leads)
			a.signal(syscall.SIGCONT)
			a.expectLost("")
			f.expectReboots(tc.reboots)
			if now := f.lease(); *now.HolderIdentity != b.holder() || *now.LeaseTransitions != *lease.LeaseTransitions {
				t.Errorf("the Lease was %+v, and is %+v", lease, now)
			}
			if op := f.getHost().Status.LastOperation; op.ID != id || op.Message != before.Status.LastOperation.Message {
				t.Errorf("the reboot has %+v now, and had %+v", op, before.Status.LastOperation)
			}
			f.expectReboot(b)
		})
	}
}

// TestLeaderFrozenLogin: the leader stands still as it connects to a server.
// When it goes on, the server hears nothing on that connection.
func TestLeaderFrozenLogin(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	a := f.start("a", nil)
	a.waitLeads(patience)
	f.waitListed()
	b := f.start("b", nil)
	frozen, leads, heard := make(chan struct{}), make(chan struct{}), make(chan []byte, 1)
	var first atomic.Bool
	f.mu.Lock()
	f.atRoad = func(conn net.Conn) bool {
		if first.Swap(true) {
			return false
		}
		a.signal(syscall.SIGSTOP)
		close(frozen)
		<-leads
		_, _ = conn.Write(roadOpen[:])
		a.signal(syscall.SIGCONT)
		all, _ := io.ReadAll(conn)
		_, said, _ := bytes.Cut(all, []byte("\n")) // the first line is for the road: where it wants to go
		heard <- said
		return true
	}
	f.mu.Unlock()
	id := b.ask(v1alpha1.ActionInspect, nil)
	<-frozen
	b.waitLeads(patience)
	if op := f.waitOperation(id, patience); op.State != v1alpha1.OperationSucceeded {
		t.Errorf("the inspection ended %s: %s", op.State, op.Message)
	}
	close(leads)
	a.expectLost("")
	if said := <-heard; len(said) > 0 {
		t.Errorf("the server heard %q of a leader that has lost", said)
	}
}

// TestLeaderCutOff: the leader reaches its database no more, with a reboot on
// its way. It ends in time, before another one leads. The cable may be whole
// again just when it gives up: then one of them leads, and never both.
func TestLeaderCutOff(t *testing.T) {
	for _, mended := range []bool{false, true} {
		t.Run(fmt.Sprintf("mended=%v", mended), func(t *testing.T) {
			t.Parallel()
			f := newFleet(t)
			l := f.newCable()
			a := f.start("a", l.use)
			a.waitLeads(patience)
			f.waitListed()
			b := f.start("b", nil)
			first := f.lease()
			f.once(thePOST, l.sever)
			id := b.ask(v1alpha1.ActionReboot, nil)
			waitFor(t, "the call", patience, func() error {
				if len(f.robot.Resets(fleetServer)) == 0 {
					return errors.New("not yet")
				}
				return nil
			})
			if mended {
				time.Sleep(f.times().Renewal - 500*time.Millisecond + rand.N(time.Second))
				l.mend()
			} else {
				a.expectLost("its last renewal of the Lease began")
				b.waitLeads(patience)
				l.mend()
			}
			op := f.waitOperation(id, patience)
			f.expectReboots(1)
			if a.running() {
				// it could renew the Lease, and knows how the reboot ended
				if now := f.lease(); *now.HolderIdentity != a.holder() || *now.LeaseTransitions != *first.LeaseTransitions || op.State != v1alpha1.OperationSucceeded {
					t.Errorf("a runs on, the reboot ended %s: %s, and the Lease is %+v", op.State, op.Message, now)
				}
				f.expectReboot(b)
				return
			}
			b.waitLeads(patience)
			if now := f.lease(); now.AcquireTime.Sub(first.RenewTime.Time) < f.times().Lease {
				t.Errorf("the Lease was %+v, and is %+v", first, now)
			}
			// (a may still have stored how the reboot ended, just before it gave up)
			if (op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "interrupted")) && !(mended && op.State == v1alpha1.OperationSucceeded) {
				t.Errorf("the reboot ended %s: %s", op.State, op.Message)
			}
			f.expectReboot(b)
		})
	}
}

// TestBothLead: the Lease is taken from a leader that goes on believing in it
// for seconds, while another one leads. Both see the request for a reboot, and
// one of them does it.
func TestBothLead(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	a := f.start("a", func(o *processOrder) { o.Faster = 1 }) // it looks at the Lease every 5 seconds
	a.waitLeads(patience)
	f.waitListed()
	b := f.start("b", nil)
	lease := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Namespace: DatabaseSystemNamespace, Name: LeaderElectionID}}
	must(t, f.c.Patch(context.Background(), lease, client.RawPatch("application/merge-patch+json", []byte(`{"spec":{"holderIdentity":"","leaseDurationSeconds":1}}`))))
	b.waitLeads(patience)
	f.expectReboot(b)
	a.expectLost("")
}

// TestDatabaseAway: a database that is away for a shorter time than the leader
// has for its renewals changes nothing. After a longer time the leader has
// ended, the others go on, and one of them leads when the database is back.
func TestDatabaseAway(t *testing.T) {
	t.Run("shortly", func(t *testing.T) {
		t.Parallel()
		f := newFleet(t)
		f.order.Faster = 5 // 15 seconds, which leave some for a machine that is busy
		l := f.newCable()
		a, b := f.start("a", l.use), f.start("b", l.use)
		p := f.waitLeader(a, b)
		f.waitListed()
		before := f.lease()
		l.lead(testpostgres.Database{})
		time.Sleep(6 * time.Second)
		l.lead(f.db)
		waitFor(t, "a renewal", patience, func() error {
			if now := f.lease(); !now.RenewTime.After(before.RenewTime.Add(6 * time.Second)) {
				return fmt.Errorf("the Lease is %+v", now)
			}
			return nil
		})
		if now := f.lease(); *now.HolderIdentity != p.holder() || *now.LeaseTransitions != *before.LeaseTransitions || !a.running() || !b.running() {
			t.Errorf("the Lease was %+v, and is %+v", before, now)
		}
		f.expectReboot(a)
		f.expectReboot(b)
	})
	t.Run("for longer", func(t *testing.T) {
		t.Parallel()
		f := newFleet(t)
		l := f.newCable()
		a, b := f.start("a", l.use), f.start("b", l.use)
		p := f.waitLeader(a, b)
		f.waitListed()
		l.lead(testpostgres.Database{})
		p.expectLost("its last renewal of the Lease began")
		others := []*process{f.start(p.name+" again", l.use), a, b}
		others = slices.DeleteFunc(others, func(o *process) bool { return o == p })
		time.Sleep(f.times().Lease)
		l.lead(f.db)
		f.waitLeader(others...)
		for _, o := range others {
			if !o.running() {
				t.Errorf("%s ended with %d", o.name, o.code)
				continue
			}
			f.expectReboot(o)
		}
	})
}

// waitLeader waits until one of the processes leads, and returns it.
func (f *fleet) waitLeader(of ...*process) (p *process) {
	f.Helper()
	waitFor(f.T, "a leader", patience, func() error {
		now := f.lease()
		for _, o := range of {
			if h := o.holder(); h != "" && now.HolderIdentity != nil && *now.HolderIdentity == h && o.running() {
				p = o
				return nil
			}
		}
		return fmt.Errorf("the Lease is %+v", now)
	})
	return p
}

// TestWritesFail: a database that can be read and takes no write, as with a
// full disk, has no leader. Everybody can still look at everything. When it
// takes writes again, one of them leads.
func TestWritesFail(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	a, b := f.start("a", nil), f.start("b", nil)
	p := f.waitLeader(a, b)
	f.waitListed()
	must(t, testpostgres.Run(f.db, `REVOKE INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public FROM `+f.db.User))
	p.expectLost("its last renewal of the Lease began")
	other := a
	if p == a {
		other = b
	}
	time.Sleep(f.times().Lease)
	held := f.lease()
	if code, body, err := get(other.api+"/api/v1/hosts/"+fleetHost.Namespace+"/"+fleetHost.Name, ""); err != nil || code != http.StatusOK {
		t.Errorf("a look at the host: %d %s (%v)", code, body, err)
	}
	if code, body, err := send(http.MethodPost, other.api+"/api/v1/hosts/"+fleetHost.Namespace+"/"+fleetHost.Name+"/actions", map[string]any{"action": v1alpha1.ActionReboot}); err != nil || code < http.StatusInternalServerError {
		t.Errorf("a reboot that cannot be stored: %d %s (%v)", code, body, err)
	}
	if *held.HolderIdentity != p.holder() || other.holder() != "" {
		t.Errorf("somebody leads: %+v", held)
	}
	must(t, testpostgres.Run(f.db, `GRANT INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO `+f.db.User))
	other.waitLeads(patience)
	f.expectReboots(0)
	f.expectReboot(other)
}

// TestFailoverWithoutTheReboot: a standby takes over that has the request for a
// reboot, but not what became of it, and nobody's Lease. The leader ends, also where
// he does not reach the standby and hears of nothing: then before the next one
// leads. That one does not ask for the reboot again, and until then nobody can withdraw
// the request, which would leave no trace of it.
func TestFailoverWithoutTheReboot(t *testing.T) {
	for _, reached := range []bool{true, false} {
		t.Run(fmt.Sprintf("reached=%v", reached), func(t *testing.T) {
			t.Parallel()
			failoverWithoutTheReboot(t, reached)
		})
	}
}

func failoverWithoutTheReboot(t *testing.T, reached bool) {
	needPostgres(t)
	primary, err := testpostgres.StartOwn(t.TempDir())
	needPlace(t, err)
	t.Cleanup(func() { must(t, primary.Remove()) })
	db, err := primary.Create()
	must(t, err)
	f := newFleetOn(t, db)
	l := f.newCable()
	l.use(&f.order) // so of every process
	f.c = f.connect(f.order.Database)
	a := f.start("a", nil)
	a.waitLeads(patience)
	f.waitListed()

	// The request, which comes while nobody runs, reaches the standby. What the
	// next leader does with it does not.
	standby, err := primary.Standby()
	must(t, err)
	t.Cleanup(func() { must(t, standby.Remove()) })
	a.signal(syscall.SIGTERM)
	a.waitEnd(patience)
	req := v1alpha1.OperationRequest{ID: "lost-reboot", Action: v1alpha1.ActionReboot, RequestedBy: "admin", RequestedAt: time.Now().UTC()}
	f.annotate(req)
	var position string
	must(t, askPostgres(primary.Superuser, `SELECT pg_current_wal_lsn()::text`, &position))
	waitFor(t, "the standby has the request", patience, func() error {
		var there bool
		if err := askPostgres(standby.Superuser, `SELECT coalesce(pg_last_wal_replay_lsn() >= '`+position+`', false)`, &there); err != nil || there {
			return err
		}
		return errors.New("not yet")
	})
	must(t, standby.Stop(false))
	b := f.start("b", nil)
	if op := f.waitOperation(req.ID, patience); op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("the reboot ended %s: %s", op.State, op.Message)
	}
	f.expectReboots(1)
	must(t, primary.Stop(true))
	must(t, standby.Start())
	must(t, standby.Promote())

	var c *process
	if reached {
		l.lead(db.On(standby))
		b.expectLost("")
		// Somebody withdraws the request from a meshi that waits for the lead, here
		// for the Lease of one that is gone.
		lease := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Namespace: DatabaseSystemNamespace, Name: LeaderElectionID}}
		must(t, f.c.Patch(context.Background(), lease, client.RawPatch("application/merge-patch+json", []byte(`{"spec":{"holderIdentity":"gone_1","leaseDurationSeconds":30}}`))))
		c = f.start("b again", nil)
		waitFor(t, "the answer to who withdraws the request", patience, func() error {
			code, body, err := send(http.MethodDelete, c.api+"/api/v1/hosts/"+fleetHost.Namespace+"/"+fleetHost.Name+"/actions/"+req.ID, nil)
			if err == nil && (code != http.StatusConflict || !strings.Contains(body, "the database lost its last changes, and the reboot may have begun before that")) {
				t.Errorf("the request can be withdrawn: %d %s", code, body)
			}
			return err
		})
		if c.holder() != "" {
			t.Error("b leads already")
		}
		c.waitLeads(patience)
	} else {
		l.lead(testpostgres.Database{})
		f.c = f.connect(db.On(standby))
		c = f.start("c", func(o *processOrder) { o.Database = db.On(standby) })
		c.waitLeads(patience)
		if b.running() {
			t.Error("another meshi leads, and the one before does not know it")
		}
		b.expectLost("its last renewal of the Lease began")
	}
	op := f.waitOperation(req.ID, patience)
	if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the database lost its last changes at ") || !strings.Contains(op.Message, "the reboot may have reached the provider before that") {
		t.Errorf("the reboot ended %s: %s", op.State, op.Message)
	}
	f.expectReboots(1)
	// The first to notice the loss is one of them, or the test's own store.
	logs := a.log.String() + b.log.String() + c.log.String() + f.audit.String()
	if n := strings.Count(logs, `"event":"`+audit.DatabaseChangesLost+`"`); n != 1 {
		t.Errorf("the audit logs have %d lines about the loss, want 1", n)
	}
	// An operation from more than a minute after the loss is one as any other.
	// Nobody waits for that here (TestLostChanges).
}

// annotate asks for an operation as the API does.
func (f *fleet) annotate(req v1alpha1.OperationRequest) {
	f.Helper()
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: fleetHost.Namespace, Name: fleetHost.Name}}
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, v1alpha1.AnnotationOperation, req.String())
	must(f.T, f.c.Patch(context.Background(), h, client.RawPatch("application/merge-patch+json", []byte(patch))))
}

// askPostgres is the answer to a query for one value.
func askPostgres(db testpostgres.Database, query string, into any) error {
	pool, err := testpostgres.Open(db)
	if err != nil {
		return err
	}
	return errors.Join(pool.QueryRow(query).Scan(into), pool.Close())
}

// times are those of the processes' election.
func (f *fleet) times() leader.Times { return leader.DefaultTimes.Divided(f.order.Faster) }

// TestLeaderKilledOnTheWay kills the leader of a move into the rescue system,
// with the way back or without it, and of an install: at everything that happens
// to the server, and at the beginning of each step. Another one goes on. Nothing
// happens to the server twice.
func TestLeaderKilledOnTheWay(t *testing.T) {
	thereAndBack := map[string]string{v1alpha1.ParamThen: v1alpha1.ThenBack}
	there := map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait}
	ubuntu := map[string]string{v1alpha1.ParamProfile: "ubuntu-24.04", v1alpha1.ParamHostname: "web-01"}
	var tests sync.WaitGroup
	// Most of the time they wait, so more of them run at once than there are
	// processors.
	slots := make(chan struct{}, 6)
	for _, way := range []struct {
		name, action string
		params       map[string]string
		effects      []string
		system       string
		// steps are those that it comes to after the first one, which begins with
		// the operation.
		steps []string
	}{
		{"there and back", v1alpha1.ActionAcquireRescue, thereAndBack, []string{"arm", "power-off", "power-on", "reset"}, installtest.SystemRunning,
			[]string{v1alpha1.StepArmRescue, v1alpha1.StepShutDown, v1alpha1.StepEnterRescue, v1alpha1.StepCollect, v1alpha1.StepLeaveRescue, v1alpha1.StepBootBack}},
		{"there", v1alpha1.ActionAcquireRescue, there, []string{"arm", "power-off", "power-on"}, installtest.SystemRescue, []string{v1alpha1.StepStay}},
		{"install", v1alpha1.ActionInstall, ubuntu, []string{"arm", "reset", "entry", "install", "reboot"}, installtest.SystemInstalled, nil},
	} {
		if way.steps == nil {
			info, _ := v1alpha1.LookupAction(way.action)
			for _, s := range info.Steps[1:] {
				way.steps = append(way.steps, s.Name)
			}
		}
		walk := func(t *testing.T, stop string, stopped func(f *fleet, leader *process, id string), prepare func(f *fleet, leader *process)) {
			f := newFleet(t)
			a := f.start("a", nil)
			a.waitLeads(patience)
			f.waitListed()
			if way.action == v1alpha1.ActionInstall {
				f.emptyDisks()
			}
			f.start("b", nil)
			prepare(f, a)
			id := a.ask(way.action, way.params)
			stopped(f, a, id)
			f.start("a again", nil)
			op := f.waitOperation(id, 2*patience)
			got := f.machine.Effects()
			switch {
			case op.State == v1alpha1.OperationSucceeded:
				if !slices.Equal(got, way.effects) || f.machine.System() != way.system {
					t.Errorf("the server saw %q and runs %s, want %q and %s", got, f.machine.System(), way.effects, way.system)
				}
			case stop != "at arm":
				t.Errorf("ended %s: %s; the server saw %q", op.State, op.Message, got)
			default:
				// Nobody can tell whose rescue system it is after an arm without
				// an answer, so meshi does not start the server into it.
				if f.machine.Count("arm") != 1 || f.machine.System() != installtest.SystemRunning || !strings.Contains(op.Message, "arm") {
					t.Errorf("ended %s: %s; the server saw %q and runs %s", op.State, op.Message, got, f.machine.System())
				}
			}
		}
		for _, effect := range way.effects {
			tests.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				stop := "at " + effect
				t.Run(way.name+" "+stop, func(t *testing.T) {
					walk(t, stop, func(f *fleet, a *process, _ string) { a.waitEnd(patience) }, func(f *fleet, a *process) {
						f.mu.Lock()
						defer f.mu.Unlock()
						f.atEffect = func(name string) {
							if name == effect {
								a.signal(syscall.SIGKILL)
							}
						}
					})
				})
			})
		}
		for _, step := range way.steps {
			tests.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				stop := "in " + step
				t.Run(way.name+" "+stop, func(t *testing.T) {
					walk(t, stop, func(f *fleet, a *process, id string) {
						f.waitStep(id, step)
						a.kill()
					}, func(*fleet, *process) {})
				})
			})
		}
	}
	tests.Wait()
}

// waitStep waits until an operation is at a step, or after it.
func (f *fleet) waitStep(id, step string) {
	f.Helper()
	w, err := f.c.Watch(f.Context(), &v1alpha1.MeshiHostList{}, client.InNamespace(fleetHost.Namespace))
	must(f.T, err)
	defer w.Stop()
	for timeout := time.After(patience); ; {
		if op := f.getHost().Status.LastOperation; op != nil && op.ID == id && op.Step == step {
			return
		}
		select {
		case <-w.ResultChan():
		case <-timeout:
			f.Fatalf("the operation did not come to %s", step)
		}
	}
}
