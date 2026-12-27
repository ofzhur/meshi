// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inprocess"
)

// checkFailure checks an error that the database is the cause of: its
// status, and that it names neither files nor statements, while the log
// has the cause.
func checkFailure(t *testing.T, err error, opts Options, log *logLines, code int32, want, cause string) {
	t.Helper()
	st, ok := err.(apierrors.APIStatus)
	if !ok || st.Status().Code != code {
		t.Fatalf("error %v, want a status with the code %d", err, code)
	}
	if !inprocess.IsFailure(err) {
		t.Errorf("the error %v does not say that the store failed", err)
	}
	wantText(t, err.Error(), want)
	names := []string{filepath.Dir(opts.File), "meshi.db"}
	if at := opts.Postgres; at != nil {
		names = []string{at.Host, at.User, at.Password, "server_"}
	}
	for _, word := range append(names, "SQL", "UPDATE", "INSERT", "objects", "constraint") {
		if strings.Contains(err.Error(), word) {
			t.Errorf("the error %q names %q", err, word)
		}
	}
	wantText(t, strings.ReplaceAll(log.String(), `\"`, `"`), cause)
}

// TestFullDisk: the writes fail with a word about why, reads go on, and
// when there is room again the writes do too.
func TestFullDisk(t *testing.T) {
	log := &logLines{}
	opts := testOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	c := newClient(t, s)
	o := newHost("robot-main-1")
	must(t, c.Create(t.Context(), o))

	fillDisk(t, s, true)
	cause := "database or disk is full"
	if onPostgres() {
		cause = "No space left on device (SQLSTATE 53100)"
	}
	big := newHost("robot-main-2")
	big.Annotations = map[string]string{"note": strings.Repeat("x", 100<<10)}
	checkFailure(t, c.Create(t.Context(), big.DeepCopy()), opts, log, http.StatusServiceUnavailable, "the disk of the database is full", cause)
	var list v1alpha1.MeshiHostList
	must(t, c.List(t.Context(), &list))
	if len(list.Items) != 1 {
		t.Errorf("%d hosts", len(list.Items))
	}
	fillDisk(t, s, false)
	must(t, c.Create(t.Context(), big))
}

// TestLockedFile: another program that keeps a lock on the file, such as
// a shell with an open transaction, makes writes fail after a while.
func TestLockedFile(t *testing.T) {
	old := busyTimeout
	busyTimeout = 50 * time.Millisecond
	defer func() { busyTimeout = old }()
	log := &logLines{}
	opts := fileOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), newHost("robot-main-1")))

	other, readers, err := connect(opts.File)
	must(t, err)
	must(t, readers.Close())
	defer func() { must(t, other.Close()) }()
	tx, err := other.BeginTx(t.Context(), nil)
	must(t, err)
	checkFailure(t, c.Create(t.Context(), newHost("robot-main-2")), opts, log, http.StatusServiceUnavailable, "another program has locked the database", "locked")
	must(t, c.Get(t.Context(), client.ObjectKeyFromObject(newHost("robot-main-1")), newHost("")))
	must(t, tx.Rollback())
	must(t, c.Create(t.Context(), newHost("robot-main-2")))
}

// readElsewhere begins a read of the database as another program does, and
// returns what ends it.
func readElsewhere(t *testing.T, opts Options) (end func()) {
	t.Helper()
	writer, readers, err := connect(opts.File)
	must(t, err)
	tx, err := readers.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	must(t, err)
	_, err = revision(t.Context(), tx) // only a statement makes it begin
	must(t, err)
	return func() { must(t, errors.Join(tx.Rollback(), readers.Close(), writer.Close())) }
}

// TestLongRead: while another program reads the database, the log cannot
// be emptied of deleted Secrets. That holds no write up for long, and the
// log is empty soon after the read has ended.
func TestLongRead(t *testing.T) {
	opts := fileOptions(t)
	s := openTest(t, opts)
	c := newClient(t, s)
	secret := newSecret("robot-main-credentials", planted)
	must(t, c.Create(t.Context(), secret))
	old := sealedData(t, s)[0][keyIDSize:]

	end := readElsewhere(t, opts)
	start := time.Now()
	var beside sync.WaitGroup
	beside.Go(func() {
		if err := c.Create(t.Context(), newHost("robot-main-1")); err != nil {
			t.Error(err)
		}
	})
	for i := range 5 {
		secret.Data["password"] = fmt.Appendf(nil, "%s-%d", planted, i)
		must(t, c.Update(t.Context(), secret))
	}
	beside.Wait()
	if took := time.Since(start); took > busyTimeout/2 {
		t.Errorf("the writes beside the read took %s", took)
	}
	if !strings.Contains(rawFiles(t, opts.File), old) {
		t.Fatal("the read did not keep the log: this test tests nothing")
	}
	end()
	for deadline := time.Now().Add(10 * time.Second); strings.Contains(rawFiles(t, opts.File), old); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the replaced secret is still in the files 10 seconds after the read")
		}
	}
	must(t, c.Delete(t.Context(), secret)) // by now a write empties the log itself again
	if st, err := os.Stat(opts.File + "-wal"); err != nil || st.Size() != 0 {
		t.Errorf("after the next delete the log is %v, %v", st, err)
	}
}

// TestLongReadAtStart: a program that reads the database, such as a
// backup, does not keep meshi from starting. When the read goes on, the
// log says what that means.
func TestLongReadAtStart(t *testing.T) {
	log := &logLines{}
	opts := fileOptions(t)
	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newSecret("x", planted)))
	end := readElsewhere(t, opts)
	closeTest(t, s)

	opts.Log = log.logger()
	s = openTest(t, opts)
	must(t, newClient(t, s).Delete(t.Context(), newSecret("x", "")))
	if !sqliteOf(s).logWaits.Load() {
		t.Error("nobody is to empty the log later")
	}
	ctx, stop := context.WithCancel(t.Context())
	var done sync.WaitGroup
	done.Go(func() { sqliteOf(s).keepLogClean(ctx, time.Millisecond) })
	for deadline := time.Now().Add(20 * time.Second); log.String() == "" && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	wantText(t, log.String(), "deleted secrets are still in the database's write-ahead log", errLogInUse.Error())
	end()
	stop()
	done.Wait()
}

// TestDamagedRow: the error names the object, the log has the cause, and
// the other objects can still be read.
func TestDamagedRow(t *testing.T) {
	log := &logLines{}
	opts := testOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	c := newClient(t, s)
	for _, name := range []string{"good", "bad"} {
		must(t, c.Create(t.Context(), newHost(name)))
		must(t, c.Create(t.Context(), newSecret(name, planted)))
	}
	shorter := `CAST(substr(sealed, 1, length(sealed) - 1) AS BLOB)`
	if onPostgres() {
		shorter = `substr(sealed, 1, length(sealed) - 1)`
	}
	for _, stmt := range []string{
		`UPDATE objects SET data = substr(data, 1, 20) WHERE name = 'bad' AND kind LIKE 'meshihosts%'`,
		`UPDATE objects SET sealed = ` + shorter + ` WHERE name = 'bad' AND kind = 'secrets'`,
	} {
		changeDatabase(t, s, stmt)
	}
	bad := newHost("bad")
	const want = "meshi/bad in the database cannot be read"
	checkFailure(t, c.Get(t.Context(), client.ObjectKeyFromObject(bad), bad), opts, log, http.StatusInternalServerError, want, "unexpected end of JSON input")
	checkFailure(t, c.List(t.Context(), &v1alpha1.MeshiHostList{}), opts, log, http.StatusInternalServerError, want, "meshihosts")
	secret := newSecret("bad", "")
	err := c.Get(t.Context(), client.ObjectKeyFromObject(secret), secret)
	checkFailure(t, err, opts, log, http.StatusInternalServerError, want, "message authentication failed")
	if !inprocess.IsUnreadable(err) {
		t.Errorf("a client takes %v for a database that is away", err)
	}
	must(t, c.Get(t.Context(), client.ObjectKeyFromObject(newHost("good")), newHost("")))
	must(t, c.Get(t.Context(), client.ObjectKeyFromObject(newSecret("good", "")), newSecret("", "")))
	checkNotPlanted(t, "the log", log.String())
}

// TestMissingTable stands for every error of the database that nobody
// thought of.
func TestMissingTable(t *testing.T) {
	log := &logLines{}
	opts := testOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	changeDatabase(t, s, `DROP TABLE owners`)
	err := newClient(t, s).Create(t.Context(), newHost("robot-main-1"))
	checkFailure(t, err, opts, log, http.StatusInternalServerError, "the database failed", noTable("owners"))
	if inprocess.IsUnreadable(err) {
		t.Errorf("a client takes %v for an object that cannot be read", err)
	}
}

// panicking are rules with a bug.
type panicking struct{ rules }

func (panicking) upgrade(*unstructured.Unstructured) { panic("a bug with " + planted) }

// TestPanic: a bug fails its request, and only that one.
func TestPanic(t *testing.T) {
	log := &logLines{}
	opts := testOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), newHost("robot-main-1")))
	k := s.kinds.find(v1alpha1.GroupVersion, "meshihosts")
	k.rules = panicking{k.rules}
	for range 2 * readConnections { // and no connection stays in use
		err := c.Get(t.Context(), client.ObjectKeyFromObject(newHost("robot-main-1")), newHost(""))
		if !apierrors.IsInternalError(err) {
			t.Fatalf("error %v", err)
		}
		checkNotPlanted(t, "the error", err.Error())
	}
	wantText(t, log.String(), "panic", "goroutine")
	must(t, c.Create(t.Context(), newSecret("x", planted)))
}

// TestClose: it ends the watches and the running requests, waits for
// nothing else, and refuses what comes later.
func TestClose(t *testing.T) {
	log := &logLines{}
	opts := testOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	log.lines = nil // the word about the new key
	c := newClient(t, s)
	var writers, watchers sync.WaitGroup
	begun := make(chan struct{}, 100)
	for i := range 8 {
		w, err := c.Watch(t.Context(), &v1alpha1.MeshiHostList{})
		must(t, err)
		watchers.Go(func() {
			for range w.ResultChan() {
			}
		})
		writers.Go(func() {
			for n := 0; ; n++ {
				err := c.Create(context.Background(), newHost(fmt.Sprintf("host-%d-%d", i, n)))
				if n == 0 {
					begun <- struct{}{}
				}
				if err != nil {
					if !apierrors.IsServiceUnavailable(err) {
						t.Errorf("a write during the close: %v", err)
					}
					return
				}
			}
		})
	}
	for range 8 {
		<-begun
	}
	start := time.Now()
	closeTest(t, s)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("closing took %s", took)
	}
	checkClosed(t, s, opts)
	writers.Wait()
	watchers.Wait()
	if err := c.List(t.Context(), &v1alpha1.MeshiHostList{}); !apierrors.IsServiceUnavailable(err) {
		t.Errorf("a list after the close: %v", err)
	}
	if _, err := c.Watch(t.Context(), &v1alpha1.MeshiHostList{}); !apierrors.IsServiceUnavailable(err) {
		t.Errorf("a watch after the close: %v", err)
	}
	closeTest(t, s) // again
	if log.String() != "" {
		t.Errorf("the log has %s", log)
	}
}

// checkClosed checks that Close has left nothing behind: no connection is
// open any more, so the next process may have the file, and what was in the
// write-ahead log is in the database.
func checkClosed(t *testing.T, s *Store, opts Options) {
	t.Helper()
	if onPostgres() {
		d := postgresOf(s)
		if w, r := d.writer.Stats().OpenConnections, d.readers.Stats().OpenConnections; w+r > 0 {
			t.Errorf("after the close, %d connections for writing and %d for reading are open", w, r)
		}
		return
	}
	if w, r := sqliteOf(s).writer.Stats().OpenConnections, sqliteOf(s).readers.Stats().OpenConnections; w+r > 0 {
		t.Errorf("after the close, %d connections for writing and %d for reading are open", w, r)
	}
	if _, err := os.Stat(opts.File + "-wal"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after the close, the write-ahead log is still there (error %v)", err)
	}
}

// TestCloseWaits: the transaction of a cancelled request may still be
// rolled back when no request is running any more. Close waits for it.
func TestCloseWaits(t *testing.T) {
	for what, begin := range map[string]func(s *Store) (*sql.Tx, error){
		"a read": func(s *Store) (*sql.Tx, error) {
			return sqliteOf(s).readers.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		},
		"a write": func(s *Store) (*sql.Tx, error) { return sqliteOf(s).writer.BeginTx(t.Context(), nil) },
	} {
		t.Run(what, func(t *testing.T) {
			opts := fileOptions(t)
			s := openTest(t, opts)
			tx, err := begin(s)
			must(t, err)
			closed := make(chan struct{})
			go func() {
				defer close(closed)
				closeTest(t, s)
			}()
			select {
			case <-closed:
				t.Error("Close did not wait")
			case <-time.After(50 * time.Millisecond):
			}
			must(t, tx.Rollback())
			<-closed
			checkClosed(t, s, opts)
		})
	}
}

// TestCloseAfterInterrupt: a request that was cancelled in the middle of a
// statement does not keep the last close from emptying the log.
func TestCloseAfterInterrupt(t *testing.T) {
	opts := fileOptions(t)
	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newHost("robot-main-1")))
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := sqliteOf(s).writer.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n) SELECT COUNT(*) FROM n`); err == nil {
		t.Fatal("an endless statement has ended")
	}
	closeTest(t, s)
	checkClosed(t, s, opts)
}

// TestCancelledTransaction: when the context of a transaction ends,
// database/sql rolls it back in the background, at any moment. What comes
// after that fails for this reason, and stores nothing.
func TestCancelledTransaction(t *testing.T) {
	s := openTest(t, fileOptions(t))
	// rolledBack cancels tx and waits until it is rolled back. A statement
	// in the middle of that may fail with another error.
	rolledBack := func(cancel func(), tx querier) (err error) {
		cancel()
		for !errors.Is(err, sql.ErrTxDone) {
			_, err = revision(context.Background(), tx)
		}
		return err
	}
	before, err := revision(t.Context(), s.readers)
	must(t, err)
	for what, run := range map[string]func(ctx context.Context, cancel func()) error{
		"before the commit": func(ctx context.Context, cancel func()) error {
			return s.write(ctx, false, func(tx *writeTx) error {
				if _, err := tx.next(ctx); err != nil {
					return err
				}
				if err := rolledBack(cancel, tx); !errors.Is(err, sql.ErrTxDone) {
					return err
				}
				return nil
			})
		},
		"before a statement": func(ctx context.Context, cancel func()) error {
			return s.write(ctx, false, func(tx *writeTx) error { return rolledBack(cancel, tx) })
		},
		"in a read": func(ctx context.Context, cancel func()) error {
			return s.read(ctx, func(tx snapshot) error { return rolledBack(cancel, tx) })
		},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		if err := run(ctx, cancel); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: error %v", what, err)
		}
		cancel()
	}
	if after, err := revision(t.Context(), s.readers); err != nil || after != before {
		t.Errorf("the revision %d became %d (%v)", before, after, err)
	}
}

// TestLateWrite: a write whose time is over while it waits for those
// before it has failed because of the database, and the log and the
// metrics say so. A client that goes away meanwhile is no failure.
func TestLateWrite(t *testing.T) {
	log := &logLines{}
	opts := testOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	c := newClient(t, s)
	log.lines = nil // the word about the new key
	// The one writer is busy.
	before, err := s.db.beginWrite(t.Context())
	must(t, err)

	gone, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	if err := c.Create(gone, newHost("robot-main-1")); !errors.Is(err, context.Canceled) || inprocess.IsFailure(err) {
		t.Errorf("a write that was given up: %v", err)
	}
	// On a busy machine the time of the first ones may be over before they come
	// as far as the store.
	for limit := 20 * time.Millisecond; ; limit *= 4 {
		late, cancel := context.WithTimeout(t.Context(), limit)
		err := c.Create(late, newHost("robot-main-2"))
		cancel()
		if inprocess.IsFailure(err) {
			break
		}
		if limit > time.Second {
			t.Fatalf("a write whose time was over: %v", err)
		}
	}
	// The client has not waited for the store's own answer.
	for deadline := time.Now().Add(10 * time.Second); log.String() == "" && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	must(t, before.Rollback())
	closeTest(t, s) // ends what still runs
	if text := log.String(); strings.Count(text, "the database did not answer in time") != 1 || strings.Contains(text, "\n") {
		t.Errorf("the log has %s", text)
	}
	if got := gathered(t, s)["meshi_database_errors_total write"]; got != 1 {
		t.Errorf("the metrics count %v failed writes", got)
	}
}

// TestDryRunWaits: a write that keeps nothing waits for the one before it, so
// that a read after it shows what came of that one. Who has lost the answer to a
// write asks so what is there (the API's look for an account that it added).
func TestDryRunWaits(t *testing.T) {
	s := openTest(t, testOptions(t))
	c := newClient(t, s)
	secret := newSecret("robot-main", "x")
	must(t, c.Create(t.Context(), secret))
	for what, write := range map[string]func() error{
		"a deletion": func() error { return c.Delete(t.Context(), secret.DeepCopy(), client.DryRunAll) },
		"a creation": func() error { return c.Create(t.Context(), newSecret("robot-new", "x"), client.DryRunAll) },
	} {
		before, err := s.db.beginWrite(t.Context())
		must(t, err)
		_, err = before.next(t.Context()) // (it holds what every write takes)
		must(t, err)
		done := make(chan error, 1)
		go func() { done <- write() }()
		select {
		case err := <-done:
			t.Errorf("%s did not wait: %v", what, err)
			done <- nil
		case <-time.After(200 * time.Millisecond):
		}
		must(t, before.Rollback())
		must(t, <-done)
	}
}

// TestCancelledWrites: clients that give up in the middle of their writes
// are no failure of the database.
func TestCancelledWrites(t *testing.T) {
	log := &logLines{}
	opts := testOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	log.lines = nil // the word about the new key
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for n := range 100 {
				ctx, cancel := context.WithCancel(t.Context())
				time.AfterFunc(rand.N(3*time.Millisecond), cancel)
				name := fmt.Sprintf("host-%d-%d", i, n)
				k := s.kinds.find(v1alpha1.GroupVersion, "meshihosts")
				o, err := runtime.DefaultUnstructuredConverter.ToUnstructured(newHost(name))
				if err != nil {
					t.Error(err)
				}
				_, err = s.create(ctx, k, &unstructured.Unstructured{Object: o}, writeOptions{manager: "test"})
				if err != nil && s.status(accessWrite, err).Code != http.StatusServiceUnavailable {
					t.Errorf("a write that was given up: %v", err)
				}
				cancel()
			}
		})
	}
	wg.Wait()
	if log.String() != "" {
		t.Errorf("the log has %s", log)
	}
}

// TestDeleteAfterChange: an object that gets a finalizer between the read
// of a delete and its write is marked as deleted, and not gone: the delete
// starts again with the new state. (The contract test cannot have this
// case: an API server may delete such an object.)
func TestDeleteAfterChange(t *testing.T) {
	s := openTest(t, testOptions(t))
	c := newClient(t, s)
	hosts := s.kinds.find(v1alpha1.GroupVersion, "meshihosts")
	// Several times, because something else may wait for the writer too: the
	// compaction at the start.
	for range 10 {
		o := newHost("robot-main-1")
		must(t, c.Create(t.Context(), o))
		deleted := make(chan error, 1)
		waits := writerOf(s).Stats().WaitCount
		must(t, s.write(t.Context(), false, func(tx *writeTx) error {
			go func() { deleted <- c.Delete(t.Context(), o.DeepCopy()) }()
			// When it waits for the writer, it has read the host.
			for deadline := time.Now().Add(10 * time.Second); writerOf(s).Stats().WaitCount == waits; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					return errors.New("the delete does not come to its write")
				}
			}
			r, err := s.get(t.Context(), tx, hosts, o.Namespace, o.Name)
			if err != nil {
				return err
			}
			r.object.SetFinalizers([]string{"meshi.zhurko.de/test"})
			return tx.update(t.Context(), r, maxObjectSize)
		}))
		if err := <-deleted; err != nil {
			t.Errorf("the delete: %v", err)
		}
		must(t, c.Get(t.Context(), client.ObjectKeyFromObject(o), o))
		if o.DeletionTimestamp.IsZero() {
			t.Error("the host is not marked as deleted")
		}
		must(t, c.Patch(t.Context(), o, client.RawPatch(mergePatch, []byte(`{"metadata":{"finalizers":null}}`))))
	}
}

// hostWatch starts a watch of the hosts after a revision.
func hostWatch(t *testing.T, c client.WithWatch, rv string) watch.Interface {
	t.Helper()
	w, err := c.Watch(t.Context(), &v1alpha1.MeshiHostList{}, &client.ListOptions{Raw: listOptionsAt(rv)})
	must(t, err)
	t.Cleanup(w.Stop)
	return w
}

func nextEvent(t *testing.T, w watch.Interface) watch.Event {
	t.Helper()
	select {
	case e, ok := <-w.ResultChan():
		if !ok {
			t.Fatal("the watch ended")
		}
		return e
	case <-time.After(30 * time.Second):
		t.Fatal("no event within 30 seconds")
	}
	panic("not reached")
}

// TestResumeBeforeDeletion: a watcher gets an object that was created and
// deleted since its last read as added and then as deleted. When its watch
// ends between the two, the next one, from the revision of the first, has
// the deletion: else the watcher would keep the object.
func TestResumeBeforeDeletion(t *testing.T) {
	s := openTest(t, testOptions(t))
	c := newClient(t, s)
	hosts := s.kinds.find(v1alpha1.GroupVersion, "meshihosts")
	all, err := parseSelection(hosts, "", "")
	must(t, err)
	// events are what a watcher from rv gets with its first read.
	events := func(rv string) []event {
		t.Helper()
		since, err := parseRevision(rv)
		must(t, err)
		out, err := newFeed(s, hosts, "", all, since).next(t.Context())
		must(t, err)
		return out
	}
	before, short := newHost("before"), newHost("short")
	must(t, c.Create(t.Context(), before))
	must(t, c.Create(t.Context(), short))
	must(t, c.Delete(t.Context(), short))

	both := events(before.ResourceVersion)
	if len(both) != 2 || both[0].Type != watch.Added || both[1].Type != watch.Deleted {
		t.Fatalf("events %+v", both)
	}
	added := unstructured.Unstructured{Object: both[0].Object.(map[string]any)}
	if rest := events(added.GetResourceVersion()); len(rest) != 1 || rest[0].Type != watch.Deleted {
		t.Errorf("from the revision of %s on, the events are %+v", watch.Added, rest)
	}
}

// TestCompaction: a deletion is forgotten after its time. A watch that
// would miss it gets 410 Expired; one of another kind goes on.
func TestCompaction(t *testing.T) {
	s := openTest(t, testOptions(t))
	c := newClient(t, s)
	before, deleted := newHost("before"), newHost("deleted")
	must(t, c.Create(t.Context(), before))
	must(t, c.Create(t.Context(), deleted))
	open := hostWatch(t, c, deleted.ResourceVersion)
	must(t, c.Delete(t.Context(), deleted))
	if e := nextEvent(t, open); e.Type != watch.Deleted {
		t.Fatalf("event %+v", e)
	}

	const past, future = time.Minute, -time.Minute // how long ago
	must(t, s.compact(t.Context(), past, past))
	if e := nextEvent(t, hostWatch(t, c, before.ResourceVersion)); e.Type != watch.Added {
		t.Errorf("before its time, the event is %+v", e)
	}
	must(t, s.compact(t.Context(), future, past))
	var left int
	must(t, s.readers.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM tombstones`).Scan(&left))
	if left != 0 {
		t.Errorf("%d deletions are left", left)
	}
	e := nextEvent(t, hostWatch(t, c, before.ResourceVersion))
	if err := apierrors.FromObject(e.Object); e.Type != watch.Error || !apierrors.IsResourceExpired(err) {
		t.Errorf("event %s %v, want 410 Expired", e.Type, err)
	}

	// The open watch has seen everything, and a watch from now on needs
	// nothing of it. Nor does one of a kind without deletions.
	var list v1alpha1.MeshiHostList
	must(t, c.List(t.Context(), &list))
	fresh := hostWatch(t, c, list.ResourceVersion)
	accounts, err := c.Watch(t.Context(), &v1alpha1.MeshiAccountList{}, &client.ListOptions{Raw: listOptionsAt(before.ResourceVersion)})
	must(t, err)
	defer accounts.Stop()
	must(t, c.Create(t.Context(), newHost("after")))
	must(t, c.Create(t.Context(), newAccount("robot-main")))
	for what, w := range map[string]watch.Interface{"the open watch": open, "a new watch": fresh, "a watch of another kind": accounts} {
		if e := nextEvent(t, w); e.Type != watch.Added {
			t.Errorf("%s: event %+v", what, e)
		}
	}
}

// TestEventsExpire: an Event goes some time after its last write.
func TestEventsExpire(t *testing.T) {
	s := openTest(t, testOptions(t))
	c := newClient(t, s)
	for _, o := range []client.Object{newHost("robot-main-1"), newCoreEvent("robot-main-1.1")} {
		must(t, c.Create(t.Context(), o))
	}
	const past, future = time.Minute, -time.Minute // how long ago
	must(t, s.compact(t.Context(), past, past))
	e := newCoreEvent("robot-main-1.1")
	must(t, c.Get(t.Context(), client.ObjectKeyFromObject(e), e))
	must(t, s.compact(t.Context(), past, future))
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(e), e); !apierrors.IsNotFound(err) {
		t.Errorf("the event after its time: %v", err)
	}
	must(t, c.Get(t.Context(), client.ObjectKeyFromObject(newHost("robot-main-1")), newHost("")))
}

// TestSlowWatcher: a watcher that does not read holds nobody up, and when
// it reads again it has missed nothing: it ends with the state there is.
func TestSlowWatcher(t *testing.T) {
	// Much more than the writes take on a slow machine. One that waits for
	// the watcher would wait for ever, and fails then.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	s := openTest(t, testOptions(t))
	c := newClient(t, s)
	slow := hostWatch(t, c, "")
	const hosts, rounds = 30, 10
	for i := range hosts {
		o := newHost(fmt.Sprintf("host-%d", i))
		// More than the buffers on the way to the watcher hold.
		o.Annotations = map[string]string{"note": strings.Repeat("x", 20<<10)}
		must(t, c.Create(ctx, o))
		for n := range rounds {
			must(t, c.Patch(ctx, o, client.RawPatch(mergePatch, fmt.Appendf(nil, `{"spec":{"description":"%d"}}`, n))))
		}
		if i%3 == 0 {
			must(t, c.Delete(ctx, o))
		}
	}
	end := newHost("the-end")
	must(t, c.Create(ctx, end))

	seen := map[string]string{}
	var last int64
	for {
		e := nextEvent(t, slow)
		o, ok := e.Object.(*v1alpha1.MeshiHost)
		if !ok {
			t.Fatalf("event %+v", e)
		}
		rev, err := parseRevision(o.ResourceVersion)
		must(t, err)
		if rev < last {
			t.Errorf("%s %s has the revision %d after %d", e.Type, o.Name, rev, last)
		}
		last = rev
		_, has := seen[o.Name]
		switch {
		case o.Name == end.Name:
			for i := range hosts {
				name, want := fmt.Sprintf("host-%d", i), fmt.Sprint(rounds-1)
				if i%3 == 0 {
					want = ""
				}
				if seen[name] != want {
					t.Errorf("%s: the watcher has %q, want %q", name, seen[name], want)
				}
			}
			return
		case e.Type == watch.Deleted && has:
			delete(seen, o.Name)
		case e.Type == watch.Added && !has, e.Type == watch.Modified && has:
			seen[o.Name] = o.Spec.Description
		default:
			t.Errorf("%s %s, and the watcher has it: %v", e.Type, o.Name, has)
		}
	}
}

// TestUnknownErrors: what is no error of SQLite says nothing either.
func TestUnknownErrors(t *testing.T) {
	log := &logLines{}
	s := &Store{log: log.logger(), metrics: newStoreMetrics(false)}
	st := s.status(accessRead, fmt.Errorf("reading /secret/path: %w", context.Canceled))
	if st.Code != http.StatusServiceUnavailable || strings.Contains(st.Message, "path") {
		t.Errorf("a cancelled request: %+v", st)
	}
	known := apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, "x")
	if st := s.status(accessRead, fmt.Errorf("with a word around it: %w", known)); st.Message != known.Error() {
		t.Errorf("a known error: %+v", st)
	}
	if n := gathered(t, s)["meshi_database_errors_total read"]; log.String() != "" || n != 0 {
		t.Errorf("the metrics count %v errors, and the log has %s", n, log)
	}
	st = s.status(accessRead, fmt.Errorf("reading /secret/path: %w", context.DeadlineExceeded))
	if st.Code != http.StatusServiceUnavailable || strings.Contains(st.Message, "path") || !inprocess.IsFailure(&apierrors.StatusError{ErrStatus: st}) {
		t.Errorf("a request whose time was over: %+v", st)
	}
	wantText(t, log.String(), "the database did not answer in time", "/secret/path")
	if n := gathered(t, s)["meshi_database_errors_total read"]; n != 1 {
		t.Errorf("the metrics count %v errors, want 1", n)
	}
}
