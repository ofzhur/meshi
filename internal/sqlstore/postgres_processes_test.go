//go:build unix

// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

// childOrder is what a test starts its own program again with, as another
// meshi on the same PostgreSQL database (TestPostgresChild). It is in the
// variable childDatabase, as JSON.
type childOrder struct {
	Database testpostgres.Database
	KeyFile  string
	// Name is in the names of the objects that the process makes, and Work is
	// what it does (childWork).
	Name, Work string
}

const childDatabase = "MESHI_TEST_CHILD_POSTGRES"

// childWork is what a second process does. It tells its test about it on the
// standard output, and hears from it on the standard input, line by line.
var childWork = map[string]func(p *childProcess){
	"write and watch": (*childProcess).writeAndWatch,
	"write":           (*childProcess).write,
	// These stop in the middle of a write, the first time that they come to it.
	"stop between statements": func(p *childProcess) { p.stopInside(func(*pgconn.PgConn) error { return nil }) },
	"stop in a message":       func(p *childProcess) { p.stopInside(halfMessage) },
	"stop reading":            func(p *childProcess) { p.stopInside(largeAnswer) },
}

// TestPostgresChild is no test but the second process.
func TestPostgresChild(t *testing.T) {
	text := os.Getenv(childDatabase)
	if text == "" {
		t.Skip("run by other tests")
	}
	var order childOrder
	must(t, json.Unmarshal([]byte(text), &order))
	log := &logLines{}
	s := openTest(t, Options{Postgres: (*Postgres)(&order.Database), KeyFile: order.KeyFile, CRDs: meshiCRDs(t), Log: log.logger()})
	p := &childProcess{T: t, store: s, api: newClient(t, s), name: order.Name, in: bufio.NewReader(os.Stdin)}
	childWork[order.Work](p)
	for line := range strings.Lines(log.String()) {
		p.say("log %s", strings.TrimSpace(line))
	}
	p.say("finished")
	_, _ = io.Copy(io.Discard, p.in) // until the test has no more use for it
}

// childProcess is what a second process works with.
type childProcess struct {
	*testing.T
	store *Store
	api   client.WithWatch
	name  string
	in    *bufio.Reader
	mu    sync.Mutex
}

func (p *childProcess) say(format string, args ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fmt.Printf("> "+format+"\n", args...)
}

// told waits until the test says word.
func (p *childProcess) told(word string) {
	p.Helper()
	if line, err := p.in.ReadString('\n'); err != nil || line != word+"\n" {
		p.Fatalf("told %q (%v), want %q", line, err, word)
	}
}

// surely does a write until the store has an answer, and tells the test of the
// object that is stored then. Only a write whose end nobody knows may find that
// it was done before.
func (p *childProcess) surely(what string, o client.Object, write func() error) {
	unknown := false
	for {
		err := write()
		switch {
		case what == "created" && unknown && apierrors.IsAlreadyExists(err):
			err = p.api.Get(context.Background(), client.ObjectKeyFromObject(o), o)
		case what == "deleted" && unknown && apierrors.IsNotFound(err):
			err = nil
		}
		if err == nil {
			p.say("%s %T %s %s", what, o, o.GetName(), o.GetResourceVersion())
			return
		}
		if !inprocess.IsFailure(err) {
			p.say("failed: %s %s: %v", what, o.GetName(), err)
			return
		}
		unknown = unknown || inprocess.IsUnknown(err)
		time.Sleep(50 * time.Millisecond)
	}
}

func (p *childProcess) create(o client.Object) {
	p.surely("created", o, func() error {
		o.SetResourceVersion("")
		return p.api.Create(context.Background(), o)
	})
}

// follow tells the test of every event of a watch, until it has seen the last
// objects of so many processes.
func (p *childProcess) follow(what string, list client.ObjectList, selector string, ends int) {
	w, err := p.api.Watch(context.Background(), list, &client.ListOptions{Raw: &metav1.ListOptions{LabelSelector: selector}})
	if err != nil {
		p.say("failed: %v", err)
		return
	}
	defer w.Stop()
	for ends > 0 {
		e, ok := <-w.ResultChan()
		if !ok {
			p.say("failed: the watch of %s ended", what)
			return
		}
		o, ok := e.Object.(client.Object)
		if !ok {
			p.say("failed: the watch of %s: %v", what, apierrors.FromObject(e.Object))
			return
		}
		p.say("%s: %s %s %s", what, e.Type, o.GetName(), o.GetResourceVersion())
		if strings.HasPrefix(o.GetName(), "end-") {
			ends--
		}
	}
}

// fleetSize is how many processes write and watch.
const fleetSize = 3

func teamed(name, team string) *v1alpha1.MeshiHost {
	o := newHost(name)
	o.Labels = map[string]string{"team": team}
	return o
}

func (p *childProcess) writeAndWatch() {
	var watching, writing sync.WaitGroup
	watching.Go(func() { p.follow("hosts", &v1alpha1.MeshiHostList{}, "", fleetSize) })
	watching.Go(func() { p.follow("team", &v1alpha1.MeshiHostList{}, "team=a", fleetSize) })
	watching.Go(func() { p.follow("secrets", &corev1.SecretList{}, "", fleetSize) })
	p.told("write")
	patch := func(o *v1alpha1.MeshiHost, patch string) {
		p.surely("changed", o, func() error { return p.api.Patch(context.Background(), o, client.RawPatch(mergePatch, []byte(patch))) })
	}
	var enough atomic.Bool
	for i := range 2 {
		writing.Go(func() {
			for n := 0; !enough.Load(); n++ {
				o := teamed(fmt.Sprintf("host-%s-%d-%d", p.name, i, n), []string{"a", "b"}[n%2])
				p.create(o)
				if n%3 == 0 {
					patch(o, `{"metadata":{"labels":{"team":"`+[]string{"b", "a"}[n%2]+`"}}}`)
				}
				if n%4 == 0 {
					patch(o, `{"spec":{"description":"changed"}}`)
				}
				if n%5 == 0 {
					p.surely("deleted", o, func() error { return p.api.Delete(context.Background(), o) })
				}
				if n%4 == 1 {
					p.create(newSecret(o.Name, planted))
				}
			}
		})
	}
	p.told("enough")
	enough.Store(true)
	writing.Wait()
	p.say("written")
	p.told("end")
	p.create(teamed("end-"+p.name, "a"))
	p.create(newSecret("end-"+p.name, planted))
	watching.Wait()
}

func (p *childProcess) write() {
	p.told("write")
	for n := 0; ; n++ {
		p.create(newHost(fmt.Sprintf("host-%s-%d", p.name, n)))
	}
}

// stopInside begins a write, brings its connection into some state, and stops
// until the test says go. Then it goes on as if nothing had happened.
func (p *childProcess) stopInside(state func(conn *pgconn.PgConn) error) {
	var watching sync.WaitGroup
	watching.Go(func() { p.follow("hosts", &v1alpha1.MeshiHostList{}, "", 1) })
	p.told("write")
	attempts := 0
	hosts := p.store.kinds.find(v1alpha1.GroupVersion, "meshihosts")
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(newHost("host-" + p.name))
	must(p, err)
	host := &unstructured.Unstructured{Object: raw}
	host.SetGroupVersionKind(hosts.gvk)
	prepareCreate(hosts, host)
	err = p.store.writeWhole(context.Background(), false, func(tx *writeTx) error {
		o := host.DeepCopy()
		if err := tx.insert(context.Background(), &record{kind: hosts, namespace: o.GetNamespace(), name: o.GetName(), uid: string(o.GetUID()), object: o}); err != nil {
			return err
		}
		if attempts++; attempts > 1 {
			return nil
		}
		if err := tx.transaction.(*postgresWrite).raw(state); err != nil {
			return err
		}
		p.say("inside")
		p.told("go")
		return nil
	})
	p.say("stored after %d attempts: %v", attempts, err)
	watching.Wait()
}

// halfMessage sends a message and the beginning of another one, so that the
// server waits for the rest.
func halfMessage(conn *pgconn.PgConn) error {
	b, err := (&pgproto3.Parse{Query: `SELECT 1`}).Encode(nil)
	if err != nil {
		return err
	}
	_, err = conn.Conn().Write(append(b, "B\x00\x01\x00\x00half of it"...))
	return err
}

// largeAnswer asks for an answer that no buffer holds, and does not read it.
func largeAnswer(conn *pgconn.PgConn) error {
	b, err := (&pgproto3.Query{String: `SELECT repeat('x', 100000000)`}).Encode(nil)
	if err != nil {
		return err
	}
	_, err = conn.Conn().Write(b)
	return err
}

// otherMeshi is a second process, as its test sees it.
type otherMeshi struct {
	t     *testing.T
	name  string
	where place
	cmd   *exec.Cmd
	in    io.WriteCloser
	read  sync.WaitGroup

	mu    sync.Mutex
	lines []string
}

// place is where a second process runs. command is the command of a program
// there, with its environment and its arguments. server is the address of the
// server there, when it is another one than here.
type place struct {
	server  netip.AddrPort
	command func(env []string, args ...string) *exec.Cmd
	kill    func(p *os.Process) error
}

// here is beside this process.
var here = place{
	command: func(env []string, args ...string) *exec.Cmd {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Env = append(os.Environ(), env...)
		return cmd
	},
	kill: (*os.Process).Kill, // also when it is stopped
}

// startMeshi starts a second process.
func startMeshi(t *testing.T, opts Options, where place, name, work string) *otherMeshi {
	t.Helper()
	db := testpostgres.Database(*opts.Postgres)
	if where.server.IsValid() {
		db.Host, db.Port = where.server.Addr().String(), where.server.Port()
	}
	order, err := json.Marshal(childOrder{Database: db, KeyFile: opts.KeyFile, Name: name, Work: work})
	must(t, err)
	cmd := where.command([]string{childDatabase + "=" + string(order), "MESHI_TEST_STORE=postgres"},
		os.Args[0], "-test.run=^TestPostgresChild$", "-test.count=1", "-test.timeout=10m")
	cmd.Stderr = os.Stderr
	m := &otherMeshi{t: t, name: name, where: where, cmd: cmd}
	m.in, err = cmd.StdinPipe()
	must(t, err)
	out, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	m.read.Go(func() {
		lines := bufio.NewScanner(out)
		for lines.Scan() {
			m.mu.Lock()
			m.lines = append(m.lines, lines.Text())
			m.mu.Unlock()
		}
	})
	t.Cleanup(m.kill)
	return m
}

func (m *otherMeshi) kill() {
	_ = m.where.kill(m.cmd.Process)
	m.read.Wait()
	_ = m.cmd.Wait()
}

func (m *otherMeshi) signal(s syscall.Signal) {
	m.t.Helper()
	must(m.t, m.cmd.Process.Signal(s))
}

func (m *otherMeshi) tell(word string) {
	m.t.Helper()
	_, err := io.WriteString(m.in, word+"\n")
	must(m.t, err)
}

// said are the lines that the process has said so far and that begin so,
// without that beginning.
func (m *otherMeshi) said(beginning string) (out []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, line := range m.lines {
		if rest, ok := strings.CutPrefix(line, "> "+beginning); ok {
			out = append(out, rest)
		}
	}
	return out
}

// wait waits until the process has said n lines that begin so. A process that
// has failed says why, or goes with the output of its test.
func (m *otherMeshi) wait(n int, beginning string) {
	m.t.Helper()
	for deadline := time.Now().Add(3 * time.Minute); len(m.said(beginning)) < n; time.Sleep(20 * time.Millisecond) {
		m.mu.Lock()
		lines := slices.Clone(m.lines)
		m.mu.Unlock()
		failed := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "--- FAIL") || strings.HasPrefix(l, "> failed") })
		if failed >= 0 || time.Now().After(deadline) {
			m.t.Fatalf("the process %s has said %d lines %q, want %d. Its last lines are\n%s", m.name, len(m.said(beginning)), beginning, n, strings.Join(lines[max(0, len(lines)-30):], "\n"))
		}
	}
}

// written is how many writes the process has told of.
func (m *otherMeshi) written() int {
	return len(m.said("created")) + len(m.said("changed")) + len(m.said("deleted"))
}

// seenEvent is a line that childProcess.follow has said.
type seenEvent struct {
	kind watch.EventType
	name string
	rev  int64
}

func (m *otherMeshi) events(what string) (out []seenEvent) {
	m.t.Helper()
	for _, line := range m.said(what + ": ") {
		var e seenEvent
		_, err := fmt.Sscan(line, &e.kind, &e.name, &e.rev)
		must(m.t, err)
		out = append(out, e)
	}
	return out
}

// checkEvents checks what a watch has got: rising revisions, nothing twice,
// nothing that its client could not follow, and at the end the state want, the
// revisions by name. gone are the names of what was created and deleted. It has
// to be among the events, unless the watch selects.
func checkEvents(t *testing.T, what string, events []seenEvent, want map[string]string, gone []string) {
	t.Helper()
	state, revisions, last := map[string]string{}, map[string]int64{}, int64(0)
	for _, e := range events {
		if e.rev < last {
			t.Errorf("%s: %s %s has the revision %d after %d", what, e.kind, e.name, e.rev, last)
		}
		last = e.rev
		if e.rev <= revisions[e.name] {
			t.Errorf("%s: %s %s comes with the revision %d after %d", what, e.kind, e.name, e.rev, revisions[e.name])
		}
		revisions[e.name] = e.rev
		if _, has := state[e.name]; has == (e.kind == watch.Added) {
			t.Errorf("%s: %s %s, and the client has it: %v", what, e.kind, e.name, has)
		}
		if state[e.name] = strconv.FormatInt(e.rev, 10); e.kind == watch.Deleted {
			delete(state, e.name)
		}
	}
	for name, rev := range want {
		if state[name] != rev {
			t.Errorf("%s: at the end %s has the revision %q, want %s", what, name, state[name], rev)
		}
	}
	if len(state) != len(want) {
		t.Errorf("%s: %d objects are there at the end, want %d", what, len(state), len(want))
	}
	for _, name := range gone {
		if revisions[name] == 0 {
			t.Errorf("%s: %s was never there", what, name)
		}
	}
}

// TestPostgresProcesses: three processes write and watch, a fourth one is
// killed while it writes, and one of the three stands still for a while,
// wherever it is at that moment. Each watch in each process has every change,
// once and in order, and every write that was answered is stored once.
func TestPostgresProcesses(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	opts := postgresOptions(t)
	t.Parallel()
	s := openTest(t, opts)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), teamed("begin", "a")))
	must(t, c.Create(t.Context(), newSecret("begin", planted)))
	var fleet []*otherMeshi
	for i := range fleetSize {
		fleet = append(fleet, startMeshi(t, opts, here, strconv.Itoa(i), "write and watch"))
	}
	victim := startMeshi(t, opts, here, "victim", "write")
	for _, m := range fleet { // so that no watch begins after a deletion
		for _, what := range []string{"hosts", "team", "secrets"} {
			m.wait(1, what+": ADDED begin ")
		}
	}
	before := newestRevision(t, opts)
	for _, m := range append(fleet, victim) {
		m.tell("write")
	}

	frozen := fleet[1]
	victim.wait(20, "created")
	victim.kill()
	frozen.wait(20, "created")
	frozen.signal(syscall.SIGSTOP)
	for _, m := range []*otherMeshi{fleet[0], fleet[2]} {
		m.wait(len(m.said("created"))+10, "created")
	}
	frozen.signal(syscall.SIGCONT)
	for _, m := range fleet {
		m.wait(100, "created")
	}
	for _, m := range fleet {
		m.tell("enough")
	}
	for _, m := range fleet {
		m.wait(1, "written")
	}
	for _, m := range fleet {
		m.tell("end")
	}
	for _, m := range fleet {
		m.wait(1, "finished")
	}

	// What the processes were told is stored.
	var list v1alpha1.MeshiHostList
	must(t, c.List(t.Context(), &list))
	hosts, team, victims := map[string]string{}, map[string]string{}, 0
	for _, o := range list.Items {
		hosts[o.Name] = o.ResourceVersion
		if o.Labels["team"] == "a" {
			team[o.Name] = o.ResourceVersion
		}
		if strings.HasPrefix(o.Name, "host-victim-") {
			victims++
		}
	}
	var secretList corev1.SecretList
	must(t, c.List(t.Context(), &secretList))
	secrets := map[string]string{}
	for _, o := range secretList.Items {
		secrets[o.Name] = o.ResourceVersion
	}
	var gone []string
	writes := victims
	if n := victim.written(); victims != n && victims != n+1 {
		t.Errorf("the killed process was told that %d hosts are stored, and there are %d", n, victims)
	}
	for _, m := range append(fleet, victim) {
		last := map[string]string{}
		for _, what := range []string{"created", "changed", "deleted"} {
			for _, line := range m.said(what) {
				var kind, name, rev string
				_, _ = fmt.Sscan(line, &kind, &name, &rev)
				switch {
				case what == "deleted":
					gone = append(gone, name)
				case kind == "*v1.Secret":
					if secrets[name] != rev {
						t.Errorf("the secret %s was stored with the revision %s and has %q", name, rev, secrets[name])
					}
				default:
					last[name] = rev // the changes come after the creations, and in their order
				}
			}
		}
		for name, rev := range last {
			if hosts[name] != rev && !slices.Contains(gone, name) {
				t.Errorf("the host %s was stored with the revision %s and has %q", name, rev, hosts[name])
			}
		}
		if m != victim {
			writes += m.written()
		}
	}
	if after := newestRevision(t, opts); after != before+int64(writes) {
		t.Errorf("the revision %d became %d after %d writes", before, after, writes)
	}
	for _, m := range fleet {
		checkEvents(t, "the hosts in process "+m.name, m.events("hosts"), hosts, gone)
		checkEvents(t, "the team in process "+m.name, m.events("team"), team, nil)
		checkEvents(t, "the secrets in process "+m.name, m.events("secrets"), secrets, nil)
	}
	t.Logf("%d writes, and %d events in a watch of all hosts", writes, len(fleet[0].events("hosts")))
}

// createAnyway creates o until the store takes it, and says how long that
// took. An answer in between has to say that nothing is stored.
func createAnyway(t *testing.T, c client.Client, o client.Object) time.Duration {
	t.Helper()
	for start := time.Now(); ; {
		err := c.Create(t.Context(), o)
		took := time.Since(start)
		if err == nil {
			return took
		}
		if !inprocess.IsFailure(err) || inprocess.IsUnknown(err) {
			t.Fatalf("a write beside one that stands still: %v", err)
		}
		if took > 3*time.Minute {
			t.Fatalf("after %s the writes still fail: %v", took, err)
		}
	}
}

// standsStill has another process stop in the middle of a write (work), and
// lets stop happen to it. The writes of this process go on after a while, and
// nothing of the other one is there. Then goOn happens to it, and its write
// begins again; it is nil for a process that is gone. The watches in both
// have everything once. The result is the log of this process.
func standsStill(t *testing.T, opts Options, where place, work string, stop, goOn func(m *otherMeshi)) string {
	t.Helper()
	log := &logLines{}
	opts.Log = log.logger()
	s := openTest(t, opts)
	c := newClient(t, s)
	w := hostWatch(t, c, "")
	must(t, c.Create(t.Context(), newHost("begin")))
	wantEvents(t, w, "ADDED begin")
	m := startMeshi(t, opts, where, "still", work)
	m.wait(1, "hosts: ADDED begin")
	m.tell("write")
	m.wait(1, "inside")
	stop(m)
	t.Logf("others wrote %s after the other process stood still", createAnyway(t, c, newHost("other")).Round(100*time.Millisecond))
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(newHost("host-still")), newHost("")); !apierrors.IsNotFound(err) {
		t.Errorf("half a write is there: %v", err)
	}
	wantEvents(t, w, "ADDED other")
	if goOn != nil {
		goOn(m)
		m.tell("go")
		m.wait(1, "stored after 2 attempts: <nil>")
		wantEvents(t, w, "ADDED host-still")
	}
	must(t, c.Create(t.Context(), newHost("end-0")))
	wantEvents(t, w, "ADDED end-0")
	if goOn != nil {
		m.wait(1, "finished")
		checkEvents(t, "the hosts in the process that stood still", m.events("hosts"), stored(t, s), nil)
	}
	return log.String()
}

// insides are where a process stops in the middle of a write: while the
// server waits for its next statement, for the rest of a message, or for it to
// read an answer. In the last two only a write that waits for the lock ends it
// (endAbandoned) while the kernel of the process still answers.
var insides = []struct {
	work    string
	endedBy string
}{
	{work: "stop between statements"},
	{work: "stop in a message", endedBy: "whose client did not go on: ended"},
	{work: "stop reading", endedBy: "whose client did not go on: ended"},
}

// TestPostgresFrozen: a process is stopped (SIGSTOP) in the middle of a write,
// and has the lock of the writes.
func TestPostgresFrozen(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	for _, inside := range insides {
		t.Run(inside.work, func(t *testing.T) {
			opts := postgresOptions(t)
			t.Parallel()
			log := standsStill(t, opts, here, inside.work,
				func(m *otherMeshi) { m.signal(syscall.SIGSTOP) },
				func(m *otherMeshi) { m.signal(syscall.SIGCONT) })
			wantText(t, log, inside.endedBy)
		})
	}
}

// TestPostgresKilled is the same with a process that is killed (SIGKILL).
func TestPostgresKilled(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	for _, inside := range insides {
		t.Run(inside.work, func(t *testing.T) {
			opts := postgresOptions(t)
			t.Parallel()
			standsStill(t, opts, here, inside.work, (*otherMeshi).kill, nil)
		})
	}
}

// TestPostgresOtherProgram: another program has the lock of the writes, and
// the server waits for what it copies into the database. Its transaction is
// not meshi's to end: the writes fail until it is over.
func TestPostgresOtherProgram(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the lock")
	}
	opts := postgresOptions(t)
	t.Parallel()
	log := &logLines{}
	opts.Log = log.logger()
	s := openTest(t, opts)
	c := newClient(t, s)
	config := s.db.(*postgresDialect).config.Copy()
	config.RuntimeParams["application_name"] = "psql"
	program, err := pgx.ConnectConfig(t.Context(), config)
	must(t, err)
	defer func() { _ = program.PgConn().Conn().Close() }()
	_, err = program.PgConn().Exec(t.Context(), `CREATE TABLE copied (line TEXT); BEGIN; UPDATE meta SET rev = rev`).ReadAll()
	must(t, err)
	b, err := (&pgproto3.Query{String: `COPY copied FROM STDIN`}).Encode(nil)
	must(t, err)
	_, err = program.PgConn().Conn().Write(b)
	must(t, err)

	checkFailure(t, c.Create(t.Context(), newHost("robot-main-1")), opts, log, http.StatusServiceUnavailable, "the write before this one does not end", "active ClientRead")
	if text := log.String(); strings.Contains(text, ": ended") {
		t.Errorf("the log says\n%s", text)
	}
	must(t, program.PgConn().Conn().Close())
	createAnyway(t, c, newHost("robot-main-1"))
}
