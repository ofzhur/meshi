// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package leader has one process at a time do what must be done once, where
// several processes of meshi use one database: the controllers, and the few
// other things that write by themselves.
//
// The leader holds a Lease in the database, which client-go's elector takes and
// renews. That alone does not keep two leaders apart: a process that was
// frozen, or that has lost its network, goes on for a while after another one
// has taken the Lease. So this package adds:
//
//   - The fence. What the leader writes is stored only while the Lease names
//     this very process, which the database looks up in the transaction of the
//     write (Context, sqlstore.AsLeader).
//   - The lock around the Lease (Lock). Who has led, and finds another holder
//     in it, ends.
//   - The watchdog. The process ends a while after the start of its last
//     renewal that succeeded, before another one can lead. What acts outside
//     the database asks first (Check).
//   - The Lease is handed back only by a leader whose work has ended in order
//     (HandBack), and never by one that has lost it.
//
// The database may also have lost what the leader has stored, when a standby
// has taken over or a backup was put back. That ends the leader too, and LostAt
// tells the next one from when on it can trust what it reads. The Lease in such
// a database is an old one as well: it says nothing about who led when the
// changes were lost, and nothing of his last renewal. So the next one waits for
// as long as a Lease lasts after that moment, whomever this one names.
//
// To end means here: one line in the log, and the process is gone. An orderly
// stop would go on writing, and calling servers, for up to half a minute.
package leader

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
	coordinationv1 "k8s.io/client-go/kubernetes/typed/coordination/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/leaderelection/resourcelock"

	"github.com/ofzhur/meshi/internal/sqlstore"
)

// Times are those of the election.
type Times struct {
	// Lease is how long the others wait after the last renewal that they have
	// seen, Renewal how long the leader goes on after the start of its own
	// last one, and Retry how often both of them try. Renewal is well below
	// Lease: a leader has ended before the next one begins.
	Lease, Renewal, Retry time.Duration
}

// DefaultTimes let the leader stay when the database is away for a minute.
var DefaultTimes = Times{Lease: 90 * time.Second, Renewal: 75 * time.Second, Retry: 5 * time.Second}

// Divided are the times of a fast election, for tests. The Lease counts whole
// seconds.
func (t Times) Divided(by int) Times {
	d := time.Duration(by)
	return Times{Lease: t.Lease / d, Renewal: t.Renewal / d, Retry: t.Retry / d}
}

// request is how long one question to the database about the Lease may take. A
// leader has several tries before it has to end.
func (t Times) request() time.Duration { return 2 * t.Retry }

// lastWords is how long a process that ends waits for its last lines to be
// written. Nobody may read them any more.
const lastWords = time.Second

// handBackLimit is how long handing the lead back may take. It is no part of the
// Times: a renewal that was under way may have cost the connection to the
// database, and the store needs a while then, however short the Lease is.
const handBackLimit = 10 * time.Second

// Options configure a Leader.
type Options struct {
	// Store is the database, and Namespace and Name are those of the Lease.
	Store           *sqlstore.Store
	Namespace, Name string
	// Times are DefaultTimes when they are zero.
	Times Times
	Log   logr.Logger
	// Flush writes what must not be lost when the process ends all of a sudden.
	// It has lastWords for it. nil when there is nothing.
	Flush func()
	// Exit ends the process with a code for which its service starts it again.
	// nil is os.Exit. (For tests that run several leaders in one process.)
	Exit func(code int)
}

// exitCode is that of a leader that has lost the lead. systemd starts a
// service that has failed again (packaging/meshi.service), and Kubernetes a
// container in any case.
const exitCode = 1

// state is where a process is in its one life as a leader.
type state int

const (
	waiting state = iota // another one leads, or nobody
	leads
	over // it has handed the lead back, or lost it; there is no way back
)

// Leader is this process in the election.
type Leader struct {
	opts   Options
	holder string
	// config reaches the database for the Lease.
	config *rest.Config
	clock  func() instant

	mu    sync.Mutex
	state state
	// tried says that this process has tried to take the Lease.
	tried bool
	// self is what the writes of this process carry, since is when it took the
	// lead, and renewed the start of its last renewal that succeeded.
	self    *sqlstore.Leader
	since   time.Time
	renewed instant
	// heard is what the database said of lost changes when this process had the
	// Lease and did not lead yet, and heardAt when it said that first.
	heard   time.Time
	heardAt instant
	// end ends the watchdog.
	end chan struct{}
}

// New makes a Leader that does not lead yet.
func New(opts Options) (*Leader, error) {
	host, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("the name of this machine: %w", err)
	}
	if opts.Times == (Times{}) {
		opts.Times = DefaultTimes
	}
	if opts.Exit == nil {
		opts.Exit = os.Exit
	}
	l := &Leader{opts: opts, holder: host + "_" + string(uuid.NewUUID()), config: opts.Store.RESTConfig("meshi-leader"), clock: now, end: make(chan struct{})}
	// Until it leads, no write of it passes: the Lease does not name it.
	l.self = l.identity(time.Time{})
	return l, nil
}

func (l *Leader) identity(lostAt time.Time) *sqlstore.Leader {
	return &sqlstore.Leader{Namespace: l.opts.Namespace, Name: l.opts.Name, Holder: l.holder, LostAt: lostAt, Lost: func(cause error) { l.lose(cause) }}
}

// Holder is what the Lease has as its holder while this process leads: the name
// of its machine, and a part that is another one after each start.
func (l *Leader) Holder() string { return l.holder }

// Times are those of the election.
func (l *Leader) Times() Times { return l.opts.Times }

// Context is ctx for the work of the leader: a write with it is stored only
// while this process leads. When it does not, the process ends.
func (l *Leader) Context(ctx context.Context) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	return sqlstore.AsLeader(ctx, l.self)
}

// LostAt is when the database has lost changes the last time, before this
// process took the lead; the zero time if never. It is by the clock of the
// database, and may be ahead of any other (sqlstore.Store.LostAt).
func (l *Leader) LostAt() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.self.LostAt
}

// Since is when this process took the lead; the zero time while it has not.
func (l *Leader) Since() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.since
}

// errNotLeading is for what only the leader does.
var errNotLeading = errors.New("this meshi does not lead")

// Check fails when this process does not lead. Ask it before every call to
// something outside the database, which no fence protects. When the last
// renewal is too long ago, the process ends here.
func (l *Leader) Check() error {
	l.mu.Lock()
	state, age := l.state, l.clock().since(l.renewed)
	l.mu.Unlock()
	if state != leads {
		return errNotLeading
	}
	if age < l.opts.Times.Renewal {
		return nil
	}
	err := fmt.Errorf("%w any more: its last renewal of the Lease began %s ago", errNotLeading, age.Round(time.Millisecond))
	l.lose(err)
	return err
}

// watch asks Check until this process leads no more. A machine that was
// suspended does not count the time of it in the ticker, so the ticks are
// short.
func (l *Leader) watch() {
	tick := time.NewTicker(min(500*time.Millisecond, l.opts.Times.Renewal/20))
	defer tick.Stop()
	for {
		select {
		case <-l.end:
			return
		case <-tick.C:
			_ = l.Check()
		}
	}
}

// took notes that the Lease names this process since a request that began at
// asked. lostAt has to be asked for after that request: from then on no other
// process has stored anything as a leader.
func (l *Leader) took(asked instant, lostAt time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state != waiting {
		return
	}
	l.state, l.since, l.renewed, l.self = leads, asked.wall, asked, l.identity(lostAt)
	go l.watch()
}

// unsafeFor is how long this process, which has the Lease, has to wait yet
// before it may lead: until a Lease would be over whose last renewal came just
// before the database lost its last changes. A leader who cannot reach the
// database that has taken over reads nothing of that. He goes by his last renewal
// in the one before, which this one may lack: its Lease may be older, or
// nobody's, as after a leader who has stopped in order.
//
// lostAt and ago are from Store.LostAt. While lostAt is ahead of the database's
// clock, the time counts from when this process heard of it.
func (l *Leader) unsafeFor(lostAt time.Time, ago time.Duration) time.Duration {
	if lostAt.IsZero() {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	at := l.clock()
	if !l.heard.Equal(lostAt) {
		l.heard, l.heardAt = lostAt, at
	}
	// (who waits goes by the clock that nobody can put forward)
	return l.opts.Times.Lease - max(ago, at.monotonic-l.heardAt.monotonic)
}

// renewal notes a renewal that began at asked and succeeded.
func (l *Leader) renewal(asked instant) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.renewed = asked
}

func (l *Leader) leading() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state == leads
}

// lose ends the process, if it has led until now. It returns only in tests.
func (l *Leader) lose(cause error) {
	l.mu.Lock()
	if l.state != leads {
		l.mu.Unlock()
		return
	}
	l.state = over
	close(l.end)
	l.mu.Unlock()
	// Nothing may keep the process: neither a log that nobody reads, nor a
	// disk that does not answer.
	written := make(chan struct{})
	go func() {
		defer close(written)
		l.opts.Log.Error(cause, "meshi ends at once, for it has lost the lead; its service starts it again", "holder", l.holder)
		if l.opts.Flush != nil {
			l.opts.Flush()
		}
	}()
	select {
	case <-written:
	case <-time.After(lastWords):
	}
	l.opts.Exit(exitCode)
}

// HandBack gives the Lease back, so that another process can lead at once. Call
// it when all the work of the leader has ended. When it fails, the Lease ends
// by itself after its time. For a process that does not lead it does nothing.
func (l *Leader) HandBack() {
	l.mu.Lock()
	led, self := l.state == leads, l.self
	if !led && !(l.state == waiting && l.tried) {
		l.state = over
		l.mu.Unlock()
		return
	}
	if led {
		close(l.end)
	}
	l.state = over // Check refuses from here on, and lose does nothing
	l.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), handBackLimit)
	defer cancel()
	if err := l.giveBack(ctx, led, self); err != nil {
		l.opts.Log.Error(err, "the lead could not be handed back; another meshi has to wait until the Lease is over", "after", l.opts.Times.Lease.String())
	}
}

func (l *Leader) giveBack(ctx context.Context, led bool, self *sqlstore.Leader) error {
	lease, err := l.newLease()
	if err != nil {
		return err
	}
	if led {
		ctx = sqlstore.AsLeader(ctx, self)
	}
	for {
		record, _, err := lease.Get(ctx)
		if err != nil {
			return err
		}
		if record.HolderIdentity != l.holder {
			return nil // who has tried once may not have got it
		}
		// As client-go does it: a Lease of nobody, which is over at once.
		at := metav1.NewTime(time.Now())
		err = lease.Update(ctx, resourcelock.LeaderElectionRecord{LeaseDurationSeconds: 1, AcquireTime: at, RenewTime: at, LeaderTransitions: record.LeaderTransitions})
		switch {
		case err == nil:
			l.opts.Log.Info("handed the lead back", "holder", l.holder)
			return nil
		case !apierrors.IsConflict(err):
			return err
		}
		// The elector has stopped in the middle of a renewal, which was stored
		// all the same, after the Get here.
	}
}

func (l *Leader) newLease() (*resourcelock.LeaseLock, error) {
	c, err := coordinationv1.NewForConfig(l.config)
	if err != nil {
		return nil, fmt.Errorf("the client for the Lease: %w", err)
	}
	return &resourcelock.LeaseLock{
		LeaseMeta:  metav1.ObjectMeta{Namespace: l.opts.Namespace, Name: l.opts.Name},
		Client:     c,
		LockConfig: resourcelock.ResourceLockConfig{Identity: l.holder},
	}, nil
}

// Lock is the Lease for client-go's elector.
func (l *Leader) Lock() (resourcelock.Interface, error) {
	lease, err := l.newLease()
	if err != nil {
		return nil, err
	}
	return &lock{LeaseLock: lease, leader: l}, nil
}

// lock tells the Leader what the elector finds and does.
type lock struct {
	*resourcelock.LeaseLock
	leader *Leader
}

// Get implements resourcelock.Interface. The elector asks after a renewal that
// has failed.
func (k *lock) Get(ctx context.Context) (*resourcelock.LeaderElectionRecord, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, k.leader.opts.Times.request())
	defer cancel()
	record, raw, err := k.LeaseLock.Get(ctx)
	switch {
	case !k.leader.leading():
	case apierrors.IsNotFound(err):
		k.leader.lose(fmt.Errorf("there is no Lease %s any more", k.Describe()))
	case err == nil && record.HolderIdentity != k.leader.holder:
		k.leader.lose(fmt.Errorf("the Lease %s names another holder: %q", k.Describe(), record.HolderIdentity))
	}
	return record, raw, err
}

// Create implements resourcelock.Interface.
func (k *lock) Create(ctx context.Context, record resourcelock.LeaderElectionRecord) error {
	return k.write(ctx, func(ctx context.Context) error { return k.LeaseLock.Create(ctx, record) })
}

// Update implements resourcelock.Interface. The elector renews and takes the
// Lease with it. It fails when somebody else has written the Lease since the
// last Get.
func (k *lock) Update(ctx context.Context, record resourcelock.LeaderElectionRecord) error {
	return k.write(ctx, func(ctx context.Context) error { return k.LeaseLock.Update(ctx, record) })
}

// write stores the Lease with this process as its holder. The renewals pass the
// fence too: so a leader hears within one of them that the database has lost
// something.
func (k *lock) write(ctx context.Context, store func(ctx context.Context) error) error {
	l := k.leader
	ctx, cancel := context.WithTimeout(ctx, l.opts.Times.request())
	defer cancel()
	leading := l.leading()
	if leading {
		ctx = l.Context(ctx)
	}
	l.mu.Lock()
	l.tried = true
	asked := l.clock()
	l.mu.Unlock()
	if err := store(ctx); err != nil {
		return err
	}
	if leading {
		l.renewal(asked)
		return nil
	}
	// With an error the elector tries again, and finds itself in the Lease: so
	// it renews that, and does not lead.
	lostAt, ago, err := l.opts.Store.LostAt(ctx)
	if err != nil {
		return fmt.Errorf("asking the database whether it has lost changes: %w", err)
	}
	if wait := l.unsafeFor(lostAt, ago); wait > 0 {
		return fmt.Errorf("the database lost its last changes at %s, and whoever led then may not have ended yet: this meshi has the Lease, and leads in %s",
			lostAt.UTC().Format(time.RFC3339), wait.Round(time.Second))
	}
	l.took(asked, lostAt)
	l.opts.Log.Info("this meshi leads now", "holder", l.holder)
	return nil
}
