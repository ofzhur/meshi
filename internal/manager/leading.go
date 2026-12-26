// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"fmt"
	"net"

	"github.com/go-logr/logr"
	eventsv1 "k8s.io/api/events/v1"
	eventsclient "k8s.io/client-go/kubernetes/typed/events/v1"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/recorder"

	"github.com/ofzhur/meshi/internal/leader"
)

// elect has a manager with mopts take part in the election among the processes
// that have the database of d open. flush writes what must not be lost when
// this process ends as a leader that has lost.
func (d *Database) elect(mopts *ctrl.Options, opts Options, flush func()) (*leader.Leader, error) {
	l, err := leader.New(leader.Options{
		Store: d.store, Namespace: DatabaseSystemNamespace, Name: LeaderElectionID,
		Times: leader.DefaultTimes.Divided(max(1, opts.fasterElection)), Log: d.log.WithName("leader"), Flush: flush, Exit: opts.exit,
	})
	if err != nil {
		return nil, fmt.Errorf("the leader election: %w", err)
	}
	if mopts.LeaderElectionResourceLockInterface, err = l.Lock(); err != nil {
		return nil, fmt.Errorf("the leader election: %w", err)
	}
	times := l.Times()
	mopts.LeaderElection = true
	mopts.LeaseDuration, mopts.RenewDeadline, mopts.RetryPeriod = &times.Lease, &times.Renewal, &times.Retry
	// The Lease goes back when everything has ended (leadingManager.Start).
	// client-go would give it back as well when it was lost, which could take
	// it from the next one.
	mopts.LeaderElectionReleaseOnCancel = false
	return l, nil
}

// leadingManager is a manager on a database that several processes have open.
// Whatever it runs in the leader only, writes as the leader: the store refuses
// it once another process leads, and this one ends then. That holds for all
// that is added to it, so that nobody has to think of it.
type leadingManager struct {
	ctrl.Manager
	leader *leader.Leader
	events events.EventBroadcaster
	// stopEvents ends the writing of events.
	stopEvents context.CancelFunc
}

// newLeadingManager wraps mgr. Everything is added to the result.
func newLeadingManager(mgr ctrl.Manager, l *leader.Leader) (ctrl.Manager, error) {
	client, err := eventsclient.NewForConfigAndClient(mgr.GetConfig(), mgr.GetHTTPClient())
	if err != nil {
		return nil, fmt.Errorf("the client for the events: %w", err)
	}
	m := &leadingManager{Manager: mgr, leader: l, events: events.NewBroadcaster(&leadingSink{&events.EventSinkImpl{Interface: client}, l})}
	ctx, stop := context.WithCancel(logr.NewContext(context.Background(), mgr.GetLogger()))
	m.stopEvents = stop
	if err := m.events.StartRecordingToSinkWithContext(ctx); err != nil {
		stop()
		return nil, fmt.Errorf("the events: %w", err)
	}
	return m, nil
}

// Add implements manager.Manager.
func (m *leadingManager) Add(r manager.Runnable) error {
	if l, ok := r.(manager.LeaderElectionRunnable); !ok || l.NeedLeaderElection() {
		r = leading{r, m.leader}
	}
	return m.Manager.Add(r)
}

// GetEventRecorder implements recorder.Provider. The manager's own recorder
// writes with a context of its own, which says nothing of the leader. Only the
// controllers record events, so nobody does who does not lead.
func (m *leadingManager) GetEventRecorder(name string) recorder.EventRecorder {
	return m.events.NewRecorder(m.GetScheme(), name).(recorder.EventRecorder) // as controller-runtime does it
}

// Start implements manager.Manager. When the manager returns without an error,
// everything that it ran has ended, and another process may lead.
func (m *leadingManager) Start(ctx context.Context) error {
	if err := m.Manager.Start(ctx); err != nil {
		return err
	}
	m.events.Shutdown()
	m.leader.HandBack()
	m.stopEvents()
	return nil
}

// leading is a runnable of the leader.
type leading struct {
	manager.Runnable
	leader *leader.Leader
}

// NeedLeaderElection implements manager.LeaderElectionRunnable.
func (leading) NeedLeaderElection() bool { return true }

// Start implements manager.Runnable.
func (r leading) Start(ctx context.Context) error { return r.Runnable.Start(r.leader.Context(ctx)) }

// leadingSink writes the events of the leader.
type leadingSink struct {
	events.EventSink
	leader *leader.Leader
}

func (s *leadingSink) Create(ctx context.Context, e *eventsv1.Event) (*eventsv1.Event, error) {
	return s.EventSink.Create(s.leader.Context(ctx), e)
}

func (s *leadingSink) Update(ctx context.Context, e *eventsv1.Event) (*eventsv1.Event, error) {
	return s.EventSink.Update(s.leader.Context(ctx), e)
}

func (s *leadingSink) Patch(ctx context.Context, e *eventsv1.Event, data []byte) (*eventsv1.Event, error) {
	return s.EventSink.Patch(s.leader.Context(ctx), e, data)
}

type dialer func(ctx context.Context, network, addr string) (net.Conn, error)

// leadingDialer is dial, or a net.Dialer when that is nil, for the leader's
// connections to the servers. Each of them, and everything that is sent over
// it, asks first whether this process still leads: a command of an operation
// that goes on after the machine was frozen does not reach the server.
func leadingDialer(dial dialer, l *leader.Leader) dialer {
	if dial == nil {
		dial = new(net.Dialer).DialContext
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if err := l.Check(); err != nil {
			return nil, err
		}
		c, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return leadingConn{c, l}, nil
	}
}

type leadingConn struct {
	net.Conn
	leader *leader.Leader
}

func (c leadingConn) Write(b []byte) (int, error) {
	if err := c.leader.Check(); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}
