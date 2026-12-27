// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"io"
	"io/fs"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/config/crd"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/sqlstore"
	"github.com/ofzhur/meshi/internal/testenv"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func needPostgres(t *testing.T) {
	t.Helper()
	testenv.Need(t)
	if testenv.Database() != testenv.Postgres {
		t.Skip("this test is about PostgreSQL: it runs with MESHI_TEST_STORE=postgres")
	}
}

// openLeading opens a store for leaders, on PostgreSQL in a run for that. On
// SQLite they take the lead in the same way, though meshi has no use for it.
func openLeading(t *testing.T) *Database {
	t.Helper()
	crds, err := fs.Sub(crd.Bases, "bases")
	must(t, err)
	path := filepath.Join(t.TempDir(), "meshi.db")
	opts := sqlstore.Options{File: path, KeyFile: path + ".key", CRDs: crds}
	if testenv.Database() == testenv.Postgres {
		db, drop, err := testpostgres.Create()
		must(t, err)
		t.Cleanup(func() { must(t, drop()) })
		opts.File, opts.Postgres = "", (*sqlstore.Postgres)(&db)
	}
	store, err := sqlstore.Open(t.Context(), opts)
	must(t, err)
	t.Cleanup(func() { must(t, store.Close()) })
	return TestDatabase(store, path, logr.Discard())
}

// everywhere is a runnable of every replica.
type everywhere struct{ manager.RunnableFunc }

func (everywhere) NeedLeaderElection() bool { return false }

// TestLeadingManager: what a manager runs in the leader only writes as the
// leader, and its events too. When another one has the Lease, nothing of that is
// stored any more, and the process ends. What runs in every replica writes on.
func TestLeadingManager(t *testing.T) {
	db := openLeading(t)
	scheme, err := NewScheme()
	must(t, err)
	exits := make(chan int, 100)
	mopts := ctrl.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"}, Logger: logr.Discard()}
	l, err := db.elect(&mopts, DefaultOptions().WithTesting(Testing{FasterElection: 10, Exit: func(code int) { exits <- code }}), nil)
	must(t, err)
	inner, err := ctrl.NewManager(db.Config(), mopts)
	must(t, err)
	mgr, err := newLeadingManager(inner, l)
	must(t, err)
	leads, runs := make(chan context.Context, 1), make(chan context.Context, 1)
	wait := func(started chan context.Context) manager.RunnableFunc {
		return func(ctx context.Context) error {
			started <- ctx
			<-ctx.Done()
			return nil
		}
	}
	must(t, mgr.Add(wait(leads)))
	must(t, mgr.Add(everywhere{wait(runs)}))
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- mgr.Start(ctx) }()
	defer func() { stop(); <-ended }()

	c := mgr.GetClient()
	write := func(ctx context.Context, name string) error {
		return c.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name}})
	}
	leading, running := <-leads, <-runs
	must(t, write(leading, "of-the-leader"))
	must(t, write(running, "of-everybody"))
	about := &corev1.Secret{}
	must(t, c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "of-the-leader"}, about))
	mgr.GetEventRecorder("test").Eventf(about, nil, corev1.EventTypeNormal, "Led", "Test", "it leads")
	waitFor(t, "the event", time.Minute, func() error {
		var list eventsv1.EventList
		if err := mgr.GetAPIReader().List(ctx, &list, client.InNamespace("default")); err != nil {
			return err
		}
		if len(list.Items) != 1 || list.Items[0].Reason != "Led" {
			return io.EOF
		}
		return nil
	})

	lease := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Namespace: DatabaseSystemNamespace, Name: LeaderElectionID}}
	must(t, c.Patch(ctx, lease, client.RawPatch("application/merge-patch+json", []byte(`{"spec":{"holderIdentity":"another"}}`))))
	for what, err := range map[string]error{
		"a write": write(leading, "too-late"),
		"an event": func() error {
			sink := &leadingSink{EventSink: sinkOf(t, db), leader: l}
			_, err := sink.Create(ctx, &eventsv1.Event{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "too-late"}, EventTime: metav1.NowMicro(),
				ReportingController: "test", ReportingInstance: "test-1", Action: "Test", Reason: "Late", Type: corev1.EventTypeNormal})
			return err
		}(),
	} {
		if err == nil || !strings.Contains(err.Error(), "another meshi has taken the lead") {
			t.Errorf("%s of a leader that has lost: %v", what, err)
		}
	}
	if code := <-exits; code != 1 {
		t.Errorf("the process ends with %d", code)
	}
	must(t, write(running, "of-everybody-later"))
}

// sinkOf is the sink of the events in db.
func sinkOf(t *testing.T, db *Database) events.EventSink {
	t.Helper()
	scheme, err := NewScheme()
	must(t, err)
	c, err := client.New(db.Config(), client.Options{Scheme: scheme})
	must(t, err)
	return createdBy{c}
}

// createdBy is a sink that only creates.
type createdBy struct{ client.Client }

func (c createdBy) Create(ctx context.Context, e *eventsv1.Event) (*eventsv1.Event, error) {
	return e, c.Client.Create(ctx, e)
}
func (createdBy) Update(context.Context, *eventsv1.Event) (*eventsv1.Event, error) { panic("unused") }
func (createdBy) Patch(context.Context, *eventsv1.Event, []byte) (*eventsv1.Event, error) {
	panic("unused")
}

// TestLeadingManagerUnfinished: a leader whose work does not end in time keeps
// the Lease, as that work may still do something.
func TestLeadingManagerUnfinished(t *testing.T) {
	db := openLeading(t)
	scheme, err := NewScheme()
	must(t, err)
	mopts := ctrl.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"}, Logger: logr.Discard(), GracefulShutdownTimeout: new(100 * time.Millisecond)}
	// The Lease is not given back, so that the watchdog ends this process later.
	l, err := db.elect(&mopts, DefaultOptions().WithTesting(Testing{Exit: func(int) {}}), nil)
	must(t, err)
	if lease, renewal, retry := *mopts.LeaseDuration, *mopts.RenewDeadline, *mopts.RetryPeriod; lease != 90*time.Second || renewal != 75*time.Second || retry != 5*time.Second || !mopts.LeaderElection {
		t.Errorf("the election has a Lease of %s, a renewal of %s and a try every %s", lease, renewal, retry)
	}
	inner, err := ctrl.NewManager(db.Config(), mopts)
	must(t, err)
	mgr, err := newLeadingManager(inner, l)
	must(t, err)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	finish, finished := make(chan struct{}), make(chan struct{})
	must(t, mgr.Add(manager.RunnableFunc(func(context.Context) error {
		defer close(finished)
		stop()
		<-finish
		return nil
	})))
	if err := mgr.Start(ctx); err == nil {
		t.Error("the manager says that everything has ended")
	}
	// (the elector of controller-runtime may take a moment to stop)
	time.Sleep(time.Second)
	lease := &coordinationv1.Lease{}
	must(t, mgr.GetAPIReader().Get(t.Context(), client.ObjectKey{Namespace: DatabaseSystemNamespace, Name: LeaderElectionID}, lease))
	if h := lease.Spec.HolderIdentity; h == nil || *h != l.Holder() {
		t.Errorf("the Lease names %v, want %s", h, l.Holder())
	}
	close(finish)
	<-finished
}

// TestLeadingDialer: a process that does not lead opens no connection to a
// server, and sends nothing over one that it has.
func TestLeadingDialer(t *testing.T) {
	db := openLeading(t)
	var mopts ctrl.Options
	l, err := db.elect(&mopts, DefaultOptions().WithTesting(Testing{FasterElection: 10, Exit: func(int) {}}), nil)
	must(t, err)
	dialed := 0
	here, there := net.Pipe()
	go func() { _, _ = io.Copy(io.Discard, there) }()
	defer func() { _, _ = here.Close(), there.Close() }()
	dial := leadingDialer(func(context.Context, string, string) (net.Conn, error) { dialed++; return here, nil }, l)
	if _, err := dial(t.Context(), "tcp", "192.0.2.1:22"); err == nil || dialed != 0 {
		t.Errorf("before it leads: %v, %d connections", err, dialed)
	}
	scheme, err := NewScheme()
	must(t, err)
	mopts.Scheme, mopts.Metrics.BindAddress, mopts.Logger = scheme, "0", logr.Discard()
	inner, err := ctrl.NewManager(db.Config(), mopts)
	must(t, err)
	mgr, err := newLeadingManager(inner, l)
	must(t, err)
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- mgr.Start(ctx) }()
	<-mgr.Elected()
	conn, err := dial(t.Context(), "tcp", "192.0.2.1:22")
	must(t, err)
	if _, err := conn.Write([]byte("while it leads")); err != nil {
		t.Error(err)
	}
	stop()
	must(t, <-ended)
	if _, err := conn.Write([]byte("later")); err == nil {
		t.Error("it wrote after it had handed the lead back")
	}
	if _, err := dial(t.Context(), "tcp", "192.0.2.1:22"); err == nil || dialed != 1 {
		t.Errorf("after it: %v, %d connections", err, dialed)
	}
}

// TestHalfMadeAdministrator: a meshi that finds a first administrator half made on a
// database that others have open too leaves them alone, as another one may be making them
// right now. In a file of its own it takes them away at once, to make them anew.
func TestHalfMadeAdministrator(t *testing.T) {
	db := openLeading(t)
	settings, err := config.BuiltIn("http://127.0.0.1:8080", true)
	must(t, err)
	opts := DefaultOptions()
	opts.SystemNamespace, opts.database, opts.builtIn = DatabaseSystemNamespace, db, settings
	scheme, err := NewScheme()
	must(t, err)
	mgr, err := ctrl.NewManager(db.Config(), ctrl.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"}, Logger: logr.Discard()})
	must(t, err)
	stack, err := newAuthStack(mgr, opts, audit.NewRecorder(io.Discard, audit.RecorderOptions{}), logr.Discard())
	must(t, err)
	must(t, stack.local.SetConfig(settings))

	c := clientOf(t, db)
	u := &authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{Namespace: opts.SystemNamespace, Name: stack.local.Settings().Bootstrap, Annotations: map[string]string{authv1alpha1.AnnotationUnfinished: ""}},
		Spec:       authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal},
	}
	must(t, c.Create(t.Context(), u))
	must(t, stack.local.SyncBootstrap(t.Context()))
	err = c.Get(t.Context(), client.ObjectKeyFromObject(u), u)
	if several := testenv.Database() == testenv.Postgres; several && err != nil || !several && !apierrors.IsNotFound(err) {
		t.Errorf("others have the database open: %t; the administrator: %v", several, err)
	}
}

// TestElectionFlagsRefused: on a database that several meshis share there is an
// election in any case.
func TestElectionFlagsRefused(t *testing.T) {
	needPostgres(t)
	db := openLeading(t)
	for _, set := range []func(*Options){
		func(o *Options) { o.LeaderElect = true },
		func(o *Options) { o.LeaderElectionNamespace = "a" },
	} {
		opts := DefaultOptions()
		opts.AuthMode, opts.MetricsBindAddress = "none", "0"
		set(&opts)
		if err := db.Run(t.Context(), opts); err == nil || !strings.Contains(err.Error(), "every meshi on it takes part in an election in any case") {
			t.Errorf("%+v: %v", opts, err)
		}
	}
}
