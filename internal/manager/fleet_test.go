//go:build unix

// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/config/crd"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/controller"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
	"github.com/ofzhur/meshi/internal/sqlstore"
	"github.com/ofzhur/meshi/internal/sshkey"
	"github.com/ofzhur/meshi/internal/testenv"
	"github.com/ofzhur/meshi/internal/testport"
	"github.com/ofzhur/meshi/internal/testpostgres"
	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
)

// This file has what the tests of several meshis on one PostgreSQL database
// share. Each meshi is a process of its own, so that it can be killed and
// frozen. The database, the ISP and its server are the test's.

// patience is how long these tests wait for what happens at once, or after the
// times of the election, on a machine that has much else to do.
const patience = 2 * time.Minute

// faster divides the times of the election of these processes: a Lease of 9
// seconds, 7.5 for a leader that cannot renew it, and a try every half second.
const faster = 10

// processOrder is what a test starts its own program again with
// (TestMeshiProcess). It is in the variable processVariable, as JSON.
type processOrder struct {
	Database            testpostgres.Database
	KeyFile, Dir        string
	API, Health         string
	Road                string // to the server (fleet.serveRoad)
	Storage             string
	Faster              int
	DefaultSyncInterval time.Duration
}

const processVariable = "MESHI_TEST_PROCESS"

// TestMeshiProcess is no test but a meshi of one.
func TestMeshiProcess(t *testing.T) {
	text := os.Getenv(processVariable)
	if text == "" {
		t.Skip("run by other tests")
	}
	var order processOrder
	if err := json.Unmarshal([]byte(text), &order); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin) // until the test is over, or its process is
		os.Exit(3)
	}()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	opts, err := completed(t, "", "--database=sqlite:"+filepath.Join(order.Dir, "meshi.db"), "--auth-mode=none", "--ump-storage="+order.Storage,
		"--api-bind-address="+order.API, "--health-probe-bind-address="+order.Health, "--metrics-bind-address=0")
	if err != nil {
		t.Fatal(err)
	}
	opts.Logger, opts.AuditLog = ctrlzap.New(ctrlzap.WriteTo(os.Stderr)), os.Stderr
	if order.DefaultSyncInterval > 0 {
		opts.DefaultSyncInterval = order.DefaultSyncInterval
	}
	opts = opts.WithTesting(Testing{FasterElection: order.Faster, Dial: order.dial})
	crds, err := fs.Sub(crd.Bases, "bases")
	if err != nil {
		t.Fatal(err)
	}
	log := opts.Logger.WithName("database")
	var store *sqlstore.Store
	for store == nil { // a service would start it again
		if store, err = sqlstore.Open(ctx, sqlstore.Options{Postgres: testenv.Server(order.Database), KeyFile: order.KeyFile, CRDs: crds, Log: log,
			Lost: recordLosses(audit.NewRecorder(opts.AuditLog, audit.RecorderOptions{}), order.Database.Database)}); err != nil {
			log.Error(err, "opening the database")
			select {
			case <-ctx.Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
	db := TestDatabase(store, filepath.Join(order.Dir, "meshi.db"), log)
	if err := errors.Join(db.Run(ctx, opts), db.Close()); err != nil {
		t.Fatal(err)
	}
}

// dial reaches the server of the test.
func (o processOrder) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	conn, err := new(net.Dialer).DialContext(ctx, "tcp", o.Road)
	if err != nil {
		return nil, err
	}
	var answer [1]byte
	if _, err = fmt.Fprintln(conn, addr); err == nil {
		_, err = io.ReadFull(conn, answer[:])
	}
	switch {
	case err == nil && answer == roadOpen:
		return conn, nil
	case err == nil && answer == roadRefused:
		err = syscall.ECONNREFUSED
	default:
		err = os.ErrDeadlineExceeded // a server that is off does not answer
	}
	_ = conn.Close()
	return nil, &net.OpError{Op: "dial", Net: network, Err: err}
}

// The answers of the road.
var roadOpen, roadRefused, roadSilent = [1]byte{'o'}, [1]byte{'r'}, [1]byte{'s'}

// fleet is one PostgreSQL database, a fake Robot with a server that people can
// log in to, and the meshis on that database.
type fleet struct {
	*testing.T
	db testpostgres.Database
	// order is that of every meshi, but for what is its own.
	order processOrder
	// c is the test's own way into the database, and audit is its audit log.
	c       client.WithWatch
	audit   syncBuffer
	robot   *fakehetzner.Robot
	machine *installtest.Machine

	mu sync.Mutex
	// atCall is called with each request to the ISP before the ISP has it, and
	// atEffect with what has just happened to the server.
	atCall   func(method, path string)
	atEffect func(name string)
	// atRoad is called with each connection to the server before the meshi that
	// makes it hears that it is there, and says whether it keeps it.
	atRoad func(conn net.Conn) bool
}

// The server that people can log in to.
const (
	fleetServer  = fakehetzner.RobotWorker1
	fleetAddress = "192.0.2.11"
)

// fleetHost is its host.
var fleetHost = client.ObjectKey{Namespace: "default", Name: "isp-" + strconv.Itoa(fleetServer)}

// postgres is a PostgreSQL server for the fleets alone: each meshi has six
// connections, and the server of the other tests lets a hundred in.
var postgres struct {
	once sync.Once
	dir  string
	own  *testpostgres.Own
	err  error
}

func TestMain(m *testing.M) {
	code := m.Run()
	if program.dir != "" {
		_ = os.RemoveAll(program.dir)
	}
	if postgres.own != nil {
		if err := errors.Join(postgres.own.Remove(), os.RemoveAll(postgres.dir)); err != nil {
			fmt.Fprintln(os.Stderr, "removing the PostgreSQL server:", err)
			code = max(code, 1)
		}
	}
	os.Exit(code)
}

func startPostgres() (err error) {
	if postgres.dir, err = os.MkdirTemp("", "meshi-fleet-"); err != nil {
		return err
	}
	if postgres.own, err = testpostgres.StartOwn(postgres.dir); err != nil {
		return errors.Join(err, os.RemoveAll(postgres.dir))
	}
	return errors.Join(testpostgres.Run(postgres.own.Superuser, `ALTER SYSTEM SET max_connections = 500`), postgres.own.Stop(false), postgres.own.Start())
}

func newFleet(t *testing.T) *fleet {
	t.Helper()
	needPostgres(t)
	postgres.once.Do(func() { postgres.err = startPostgres() })
	needPlace(t, postgres.err)
	db, err := postgres.own.Create()
	must(t, err)
	return newFleetOn(t, db)
}

// needPlace ends the test for an err of testpostgres.StartOwn. Where nobody can
// start a server it is skipped, but not in CI.
func needPlace(t *testing.T, err error) {
	t.Helper()
	if errors.Is(err, testpostgres.ErrNoPlace) && os.Getenv("CI") == "" {
		t.Skip(err)
	}
	must(t, err)
}

// newFleetOn is newFleet on a database that is empty.
func newFleetOn(t *testing.T, db testpostgres.Database) *fleet {
	t.Helper()
	f := &fleet{T: t, db: db, robot: fakehetzner.NewDefaultRobot("#ws+meshitest", "robot-password")}
	isp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		f.mu.Lock()
		at := f.atCall
		f.mu.Unlock()
		if at != nil {
			at(req.Method, req.URL.Path)
		}
		f.robot.ServeHTTP(w, req)
	}))
	t.Cleanup(isp.Close)
	storage := httptest.NewServer(osprofiletest.New())
	t.Cleanup(storage.Close)
	var err error
	f.machine, err = installtest.Start(installtest.Options{
		Address: fleetAddress, BootTime: 20 * time.Millisecond, RunTime: 50 * time.Millisecond, ImageVersion: controller.DefaultRescueVersion,
		Exec: answerScripts, Effect: func(name string) {
			f.mu.Lock()
			at := f.atEffect
			f.mu.Unlock()
			if at != nil {
				at(name)
			}
		},
	})
	must(t, err)
	t.Cleanup(func() { _ = f.machine.Close() })
	must(t, f.robot.SetMachine(fleetServer, f.machine))
	road, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { _ = road.Close() })
	go f.serveRoad(road)
	f.order = processOrder{Database: db, KeyFile: filepath.Join(t.TempDir(), "meshi.key"), Road: road.Addr().String(), Storage: storage.URL, Faster: faster}
	f.c = f.connect(db)
	f.addAccount(isp.URL)
	return f
}

// answerScripts answers meshi's scripts on the server; the machine knows those
// of ump.
func answerScripts(c *installtest.Command) (int, bool) {
	switch c.Line {
	case inspect.LookCommand:
		c.Line = umpdisks.Command
		return 0, false
	case inspect.Command, inspect.AcquireCommand:
		_, _ = io.Copy(io.Discard, c.Stdin)
		_, _ = io.WriteString(c.Stdout, inspecttest.AcquireAMDRyzenNVMe)
		return 0, true
	case "sh -s -- stay": // closes the rescue system for passwords
		_, _ = io.Copy(io.Discard, c.Stdin)
		return 0, true
	}
	return 0, false
}

// serveRoad passes the connections of the meshis on to the server.
func (f *fleet) serveRoad(l net.Listener) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = conn.Close() }()
			f.mu.Lock()
			at := f.atRoad
			f.mu.Unlock()
			if at != nil && at(conn) {
				return
			}
			addr, err := bufio.NewReader(conn).ReadString('\n') // the process says no more until it has the answer
			if err != nil {
				return
			}
			server, err := f.machine.Dial(context.Background(), "tcp", strings.TrimSpace(addr))
			answer := roadOpen
			switch {
			case errors.Is(err, syscall.ECONNREFUSED):
				answer = roadRefused
			case err != nil:
				answer = roadSilent
			}
			if _, werr := conn.Write(answer[:]); err != nil || werr != nil {
				return
			}
			join(conn, server)
		}()
	}
}

// join passes on what a and b say until one of them is gone.
func join(a, b net.Conn) {
	done := make(chan struct{}, 2)
	for _, way := range [][2]net.Conn{{a, b}, {b, a}} {
		go func() {
			_, _ = io.Copy(way[0], way[1])
			done <- struct{}{}
		}()
	}
	<-done
	_, _ = a.Close(), b.Close()
	<-done
}

// connect opens the database for the test itself.
func (f *fleet) connect(db testpostgres.Database) client.WithWatch {
	f.Helper()
	crds, err := fs.Sub(crd.Bases, "bases")
	must(f.T, err)
	store, err := sqlstore.Open(f.Context(), sqlstore.Options{Postgres: testenv.Server(db), KeyFile: f.order.KeyFile, CRDs: crds,
		Lost: recordLosses(audit.NewRecorder(&f.audit, audit.RecorderOptions{}), db.Database)})
	must(f.T, err)
	f.Cleanup(func() { must(f.T, store.Close()) })
	scheme, err := NewScheme()
	must(f.T, err)
	c, err := client.NewWithWatch(store.RESTConfig("test"), client.Options{Scheme: scheme})
	must(f.T, err)
	return c
}

// addAccount gives meshi the account isp, with a key that every system of the
// server lets in.
func (f *fleet) addAccount(url string) {
	f.Helper()
	private, pub, err := sshkey.Generate(fleetHost.Namespace, "isp")
	must(f.T, err)
	f.machine.Allow(installtest.SystemRunning, "root", pub)
	for _, o := range []client.Object{
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: fleetHost.Namespace, Name: "isp-credentials"}, StringData: map[string]string{"login": "#ws+meshitest", "password": "robot-password", "url": url}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: fleetHost.Namespace, Name: "isp-ssh"}, StringData: map[string]string{v1alpha1.SSHPrivateKey: string(private)}},
		&v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: fleetHost.Namespace, Name: "isp"}, Spec: v1alpha1.MeshiAccountSpec{
			Type: v1alpha1.ProviderHetznerRobot, CredentialsRef: v1alpha1.SecretReference{Name: "isp-credentials"},
			Inspection: &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "isp-ssh"}},
		}},
	} {
		must(f.T, f.c.Create(f.Context(), o))
	}
}

// emptyDisks has nothing on the server's disks, and meshi know it, as after a
// look at them: an install needs nobody's decision then.
func (f *fleet) emptyDisks() {
	f.Helper()
	empty := &umpdisks.Survey{}
	for _, disk := range f.machine.Disks().Disks {
		disk.Table, disk.Samples, disk.Word = "", "", ""
		empty.Disks = append(empty.Disks, disk)
	}
	must(f.T, f.machine.SetDisks(empty))
	survey := f.machine.Disks()
	survey.From = umpdisks.FromRescue
	kept, err := hostdisks.Encode(survey, time.Now().UTC(), "look")
	must(f.T, err)
	disks := &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: fleetHost.Namespace, Name: fleetHost.Name}}
	must(f.T, controllerutil.SetControllerReference(f.getHost(), disks, f.c.Scheme()))
	must(f.T, f.c.Create(context.Background(), disks))
	disks.Status.Survey = kept
	must(f.T, f.c.Status().Update(context.Background(), disks))
}

// read reads an object of the store. The database may have just come back, or
// another server may have taken its place: then a connection from before gives
// one 503 more.
func (f *fleet) read(key client.ObjectKey, o client.Object) error {
	var err error
	for end := time.Now().Add(patience); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if err = f.c.Get(context.Background(), key, o); !apierrors.IsServiceUnavailable(err) {
			break
		}
	}
	return err
}

// getHost reads the server's host.
func (f *fleet) getHost() *v1alpha1.MeshiHost {
	f.Helper()
	h := &v1alpha1.MeshiHost{}
	must(f.T, f.read(fleetHost, h))
	return h
}

// waitListed waits until the server has its host, and meshi has looked at it.
func (f *fleet) waitListed() {
	f.Helper()
	waitFor(f.T, "the server's host", patience, func() error {
		h := &v1alpha1.MeshiHost{}
		if err := f.c.Get(context.Background(), fleetHost, h); err != nil {
			return err
		}
		if h.Status.Phase != v1alpha1.HostAvailable || h.Status.Addresses.IPv4 == "" {
			return fmt.Errorf("phase %q, addresses %+v", h.Status.Phase, h.Status.Addresses)
		}
		return f.idle()
	})
}

// idle fails while the server's host has an operation.
func (f *fleet) idle() error {
	h := f.getHost()
	if op := h.Status.LastOperation; h.Annotations[v1alpha1.AnnotationOperation] != "" || op != nil && op.FinishedAt == nil {
		return fmt.Errorf("it has an operation: %+v", op)
	}
	return nil
}

// waitOperation waits until an operation of the server has ended.
func (f *fleet) waitOperation(id string, timeout time.Duration) *v1alpha1.OperationStatus {
	f.Helper()
	var op *v1alpha1.OperationStatus
	waitFor(f.T, "the end of the operation", timeout, func() error {
		h := f.getHost()
		op = h.Status.LastOperation
		switch {
		case op == nil || op.ID != id:
			return fmt.Errorf("the last operation is %+v", op)
		case op.FinishedAt == nil:
			return fmt.Errorf("%s at %q: %s", op.State, op.Step, op.Message)
		case h.Annotations[v1alpha1.AnnotationOperation] != "":
			return errors.New("the request is still there")
		}
		return nil
	})
	return op
}

// lease is what is stored of the lead.
func (f *fleet) lease() coordinationv1.LeaseSpec {
	f.Helper()
	l := &coordinationv1.Lease{}
	must(f.T, client.IgnoreNotFound(f.read(client.ObjectKey{Namespace: DatabaseSystemNamespace, Name: LeaderElectionID}, l)))
	return l.Spec
}

// process is one of the meshis.
type process struct {
	f    *fleet
	name string
	api  string // URL
	cmd  *exec.Cmd
	log  *syncBuffer
	// ended is closed when the process is gone, with its exit code in code; -1
	// for one that was killed.
	ended chan struct{}
	code  int
}

// start starts a meshi. edit changes its order, or is nil.
func (f *fleet) start(name string, edit func(*processOrder)) *process {
	f.Helper()
	order := f.order
	order.Dir, order.API, order.Health = f.TempDir(), testport.Addr(f.T), "0"
	if edit != nil {
		edit(&order)
	}
	text, err := json.Marshal(order)
	must(f.T, err)
	p := &process{f: f, name: name, api: "http://" + order.API, log: &syncBuffer{}, ended: make(chan struct{})}
	p.cmd = exec.Command(os.Args[0], "-test.run=^TestMeshiProcess$", "-test.count=1", "-test.timeout=60m")
	p.cmd.Env = append(os.Environ(), processVariable+"="+string(text))
	p.cmd.Stdout, p.cmd.Stderr = p.log, p.log
	stdin, err := p.cmd.StdinPipe()
	must(f.T, err)
	must(f.T, p.cmd.Start())
	go func() {
		_ = p.cmd.Wait()
		p.code = p.cmd.ProcessState.ExitCode()
		close(p.ended)
	}()
	f.Cleanup(func() {
		p.signal(syscall.SIGKILL)
		<-p.ended
		_ = stdin.Close()
		if f.Failed() {
			f.Logf("the log of %s, which ended with %d:\n%s", name, p.code, p.log)
		}
	})
	return p
}

func (p *process) signal(s syscall.Signal) { _ = p.cmd.Process.Signal(s) }

// kill ends the process as a crash does.
func (p *process) kill() {
	p.signal(syscall.SIGKILL)
	<-p.ended
}

// waitEnd waits until the process has ended, and returns its exit code.
func (p *process) waitEnd(timeout time.Duration) int {
	p.f.Helper()
	select {
	case <-p.ended:
		return p.code
	case <-time.After(timeout):
		p.f.Fatalf("%s still runs after %s", p.name, timeout)
		return 0
	}
}

// running says whether the process has not ended.
func (p *process) running() bool {
	select {
	case <-p.ended:
		return false
	default:
		return true
	}
}

// holder is the name of the process in the Lease, "" while it has never led.
func (p *process) holder() string {
	for line := range strings.Lines(p.log.String()) {
		var entry struct{ Msg, Holder string }
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Msg == "this meshi leads now" {
			return entry.Holder
		}
	}
	return ""
}

// waitLeads waits until the process leads.
func (p *process) waitLeads(timeout time.Duration) {
	p.f.Helper()
	waitFor(p.f.T, p.name+" leads", timeout, func() error {
		if !p.running() {
			return fmt.Errorf("%s ended with %d", p.name, p.code)
		}
		if h := p.holder(); h == "" || *cmp.Or(p.f.lease().HolderIdentity, new(string)) != h {
			return fmt.Errorf("it is %q, and the Lease is %+v", h, p.f.lease())
		}
		return nil
	})
}

// ask asks this meshi's API for an operation on the server, and returns its ID.
func (p *process) ask(action string, params map[string]string) string {
	p.f.Helper()
	var answer apiserver.OperationAnswer
	waitFor(p.f.T, "the API of "+p.name, patience, func() error {
		code, body, err := send(http.MethodPost, p.api+"/api/v1/hosts/"+fleetHost.Namespace+"/"+fleetHost.Name+"/actions",
			map[string]any{"action": action, "params": params, "confirm": fleetHost.Name})
		switch {
		case err != nil:
			return err
		case code == http.StatusNotFound, code == http.StatusConflict:
			return errors.New(body) // its cache is behind, or meshi's own first operation is not done
		case code != http.StatusAccepted:
			p.f.Fatalf("%s of %s: %d %s", action, p.name, code, body)
		}
		return json.Unmarshal([]byte(body), &answer)
	})
	return answer.Operation.ID
}

// cable is the way of one process to PostgreSQL, which the test can cut.
type cable struct {
	listener net.Listener

	mu sync.Mutex
	// to is the server. While it is "", nobody answers there.
	to string
	// cut is closed when the cable is whole again, nil while it is.
	cut   chan struct{}
	conns map[net.Conn]struct{}
}

// newCable makes a cable to the database db, and changes the order of a process
// to use it.
func (f *fleet) newCable() *cable {
	f.Helper()
	listener, err := new(net.ListenConfig).Listen(f.Context(), "tcp", "127.0.0.1:0")
	must(f.T, err)
	l := &cable{listener: listener, conns: map[net.Conn]struct{}{}}
	l.lead(f.db)
	go l.serve()
	f.Cleanup(func() {
		_ = listener.Close()
		l.mend()
		l.lead(testpostgres.Database{})
	})
	return l
}

// use has a process reach its database over the cable.
func (l *cable) use(o *processOrder) {
	addr := l.listener.Addr().(*net.TCPAddr)
	o.Database.Host, o.Database.Port = "127.0.0.1", uint16(addr.Port)
}

// lead has the cable end at another server. The connections there are over.
func (l *cable) lead(db testpostgres.Database) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.to = ""
	if db.Host != "" {
		l.to = net.JoinHostPort(db.Host, strconv.Itoa(int(db.Port)))
	}
	for c := range l.conns {
		_ = c.Close()
	}
}

// sever cuts the cable: what is sent stays where it is until mend.
func (l *cable) sever() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cut == nil {
		l.cut = make(chan struct{})
	}
}

func (l *cable) mend() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cut != nil {
		close(l.cut)
		l.cut = nil
	}
}

// whole waits until the cable is not cut.
func (l *cable) whole() {
	l.mu.Lock()
	cut := l.cut
	l.mu.Unlock()
	if cut != nil {
		<-cut
	}
}

func (l *cable) serve() {
	for {
		conn, err := l.listener.Accept()
		if err != nil {
			return
		}
		go func() {
			l.whole()
			l.mu.Lock()
			to := l.to
			l.mu.Unlock()
			server, err := net.Dial("tcp", to)
			if err != nil {
				_ = conn.Close()
				return
			}
			l.mu.Lock()
			if l.to != to {
				_, _ = conn.Close(), server.Close()
			}
			l.conns[conn], l.conns[server] = struct{}{}, struct{}{}
			l.mu.Unlock()
			join(severable{conn, l}, severable{server, l})
			l.mu.Lock()
			delete(l.conns, conn)
			delete(l.conns, server)
			l.mu.Unlock()
		}()
	}
}

// severable passes nothing on while its cable is cut.
type severable struct {
	net.Conn
	cable *cable
}

func (c severable) Write(b []byte) (int, error) {
	c.cable.whole()
	return c.Conn.Write(b)
}
