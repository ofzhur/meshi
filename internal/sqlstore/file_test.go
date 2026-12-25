// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// openFile opens the file of a database, and closes it after the test.
func openFile(t *testing.T, file string) *File {
	t.Helper()
	f, err := OpenFile(file, true)
	must(t, err)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// contents are the names of the hosts and the passwords of the Secrets in
// the database of opts.
func contents(t *testing.T, opts Options) string {
	t.Helper()
	s := openTest(t, opts)
	defer closeTest(t, s)
	c := newClient(t, s)
	var hosts v1alpha1.MeshiHostList
	must(t, c.List(t.Context(), &hosts))
	var secrets corev1.SecretList
	must(t, c.List(t.Context(), &secrets))
	var out []string
	for _, h := range hosts.Items {
		out = append(out, h.Name)
	}
	for _, o := range secrets.Items {
		out = append(out, o.Name+"="+string(o.Data["password"]))
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// fill makes a database with a host and a Secret of that name.
func fill(t *testing.T, opts Options, name string) {
	t.Helper()
	s := openTest(t, opts)
	defer closeTest(t, s)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), newHost(name)))
	must(t, c.Create(t.Context(), newSecret(name, planted+name)))
}

func holds(names ...string) string {
	var out []string
	for _, n := range names {
		out = append(out, n, n+"="+planted+n)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// filesIn are the names of the files in the directory of file that begin
// with its name.
func filesIn(t *testing.T, file string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(file))
	must(t, err)
	var out []string
	for _, e := range entries {
		if rest, ok := strings.CutPrefix(e.Name(), filepath.Base(file)); ok {
			out = append(out, rest)
		}
	}
	return out
}

// TestBackupWhileWriting makes backups beside a process that writes all
// the time. Each is the database of one moment, everything in it that was
// acknowledged before the backup began, and it opens with the key.
func TestBackupWhileWriting(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a process")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "meshi.db")
	writer := startChild(t, file)
	var last int
	for range 5 {
		_, err := fmt.Sscanf(writer.line(t), "created %d\n", &last)
		must(t, err)
	}
	f := openFile(t, file)
	if !f.InUse() {
		t.Fatal("the database is not in use")
	}
	read := make(chan struct{})
	go func() { // or the writer stops when the pipe is full
		defer close(read)
		_, _ = io.Copy(io.Discard, writer.out)
	}()
	for round := range 5 {
		target := filepath.Join(dir, "backup"+strconv.Itoa(round)+".db")
		done, err := f.Backup(t.Context(), target, file+".key")
		must(t, err)
		if st, err := os.Stat(target); err != nil || st.Size() != done.Size || st.Mode().Perm() != 0o600 {
			t.Errorf("the backup: %v, %v, said to have %d bytes", st, err, done.Size)
		}
		report, err := f.Check(t.Context(), file+".key")
		must(t, errors.Join(err, report.Err()))

		opts := Options{File: target, KeyFile: file + ".key", CRDs: meshiCRDs(t)}
		s := openTest(t, opts)
		var hosts v1alpha1.MeshiHostList
		must(t, newClient(t, s).List(t.Context(), &hosts))
		for n := range last + 1 {
			if !slices.ContainsFunc(hosts.Items, func(h v1alpha1.MeshiHost) bool { return h.Name == "host-"+strconv.Itoa(n) }) {
				t.Errorf("round %d: host-%d is missing in the backup", round, n)
			}
		}
		last = len(hosts.Items) - 1 // the next one has those too
		closeTest(t, s)
	}
	if !openFile(t, file).InUse() {
		t.Error("the writer has not survived the backups")
	}
	must(t, writer.cmd.Process.Kill())
	<-read
}

// TestBackup: in one file, for this user only, without what was deleted,
// never over another file, and with nothing left of one that failed.
func TestBackup(t *testing.T) {
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	f := openFile(t, opts.File)
	target := filepath.Join(t.TempDir(), "a backup?50%.db")
	_, err := f.Backup(t.Context(), target, opts.KeyFile)
	must(t, err)
	checkNotPlanted(t, "the backup", rawFiles(t, target))
	if got := filesIn(t, target); len(got) != 1 {
		t.Errorf("beside the backup are %q", got)
	}
	must(t, f.Close())
	if got := filesIn(t, opts.File); !slices.Equal(got, []string{"", ".lock"}) {
		t.Errorf("beside the database are %q", got)
	}
	if got := contents(t, Options{File: target, KeyFile: opts.KeyFile, CRDs: opts.CRDs}); got != holds("robot-main-1") {
		t.Errorf("the backup holds %s", got)
	}

	before := readText(t, target)
	_, err = f.Backup(t.Context(), target, opts.KeyFile)
	wantText(t, fmt.Sprint(err), "there is a file", "already")
	if readText(t, target) != before {
		t.Error("a backup has changed an older one")
	}
	dir := t.TempDir()
	_, err = f.Backup(t.Context(), filepath.Join(dir, "missing", "meshi.db"), opts.KeyFile)
	wantText(t, fmt.Sprint(err), "the directory", "of the backup does not exist")
	_, err = f.Backup(t.Context(), dir, opts.KeyFile)
	wantText(t, fmt.Sprint(err), dir+" is a directory: name a file in it")
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = f.Backup(gone, filepath.Join(dir, "meshi.db"), opts.KeyFile); !errors.Is(err, context.Canceled) {
		t.Errorf("a backup that was called off: %v", err)
	}
	if left := filesIn(t, filepath.Join(dir, "meshi")); len(left) != 0 {
		t.Errorf("left are %q", left)
	}
	_, err = OpenFile(filepath.Join(dir, "meshi.db"), false)
	wantText(t, fmt.Sprint(err), "there is no database", "meshi.db")
}

// TestBackupInterrupted: a backup that ends in the middle of writing, as
// after Ctrl-C or on a full disk, leaves nothing of it, whose size would
// be that of the whole database.
func TestBackupInterrupted(t *testing.T) {
	opts := fileOptions(t)
	s := openTest(t, opts)
	defer closeTest(t, s)
	large(t, s, 64)
	f := openFile(t, opts.File)
	target := filepath.Join(t.TempDir(), "backup.db")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			// The copy has another name until it is whole.
			found, _ := filepath.Glob(target + ".*")
			if slices.ContainsFunc(found, func(name string) bool { st, err := os.Stat(name); return err == nil && st.Size() > 0 }) {
				cancel()
			}
		}
	}()
	if _, err := f.Backup(ctx, target, opts.KeyFile); !errors.Is(err, context.Canceled) {
		t.Errorf("a backup that was interrupted: %v", err)
	}
	if left := filesIn(t, target); len(left) != 0 {
		t.Errorf("left are %q", left)
	}
}

// large adds n MiB to the database of s, so that reading it takes a while.
func large(t *testing.T, s *Store, n int) {
	t.Helper()
	_, err := sqliteOf(s).writer.ExecContext(t.Context(), `CREATE TABLE filler AS
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?) SELECT zeroblob(1048576) AS bytes FROM n`, n)
	must(t, err)
}

// restorable says why the backup in file would not open with keyFile.
func restorable(t *testing.T, file, keyFile string) error {
	t.Helper()
	r, err := (&File{name: file}).Check(t.Context(), keyFile)
	must(t, err)
	return r.Err()
}

// TestBackupWhileRotating: a backup belongs to the key file that is there
// when it ends. One that a rotation has overtaken is made again, and when
// that does not help it says which key it needs.
func TestBackupWhileRotating(t *testing.T) {
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	s := openTest(t, opts)
	defer closeTest(t, s)
	f := openFile(t, opts.File)
	dir := t.TempDir()
	first := (*s.keys.Load())[0].id
	type result struct {
		done *BackedUp
		err  error
	}
	start := func(name string) (file string, made chan result) {
		file, made = filepath.Join(dir, name), make(chan result, 1)
		go func() {
			done, err := f.Backup(t.Context(), file, opts.KeyFile)
			made <- result{done, err}
		}()
		return file, made
	}

	// The new key is in the file, and the Secrets have the old one.
	second, err := s.addKey(t.Context())
	must(t, err)
	file, made := start("waits.db")
	select {
	case r := <-made:
		t.Fatalf("a backup in the middle of a rotation does not wait: %+v %v", r.done, r.err)
	case <-time.After(5 * rotationLook):
	}
	_, err = s.Reseal(t.Context())
	must(t, err)
	_, err = s.dropKeys(t.Context())
	must(t, err)
	r := <-made
	must(t, r.err)
	if need := r.done.Keys; !slices.Equal(need.Used, []string{second}) || !need.settled() {
		t.Errorf("after the rotation from %s to %s the backup needs %+v", first, second, need)
	}
	must(t, restorable(t, file, opts.KeyFile))
	if got := filesIn(t, filepath.Join(dir, "waits.db")); len(got) != 1 {
		t.Errorf("beside the backup are %q", got)
	}

	// The old key is gone already when the copy is there, as after a whole
	// rotation while it was written.
	last := second
	wasLook := rotationLook
	rotationLook = 500 * time.Millisecond
	defer func() { rotationLook = wasLook }()
	third, err := s.addKey(t.Context())
	must(t, err)
	lines, err := readKeyLines(opts.KeyFile)
	must(t, err)
	must(t, os.WriteFile(opts.KeyFile, []byte(keyLines{lines[slices.IndexFunc(lines, func(l keyLine) bool { return l.key != nil })]}.String()), 0o600))
	file, made = start("overtaken.db")
	time.Sleep(rotationLook / 5)
	_, err = s.Reseal(t.Context())
	must(t, err)
	r = <-made
	must(t, r.err)
	if need := r.done.Keys; !slices.Equal(need.Used, []string{third}) || !need.settled() {
		t.Errorf("after a rotation from %s to %s that has overtaken it the backup needs %+v", last, third, need)
	}
	must(t, restorable(t, file, opts.KeyFile))
	rotationLook = wasLook

	// A rotation that does not end.
	was := rotationWait
	rotationWait = 3 * rotationLook
	defer func() { rotationWait = was }()
	last = third
	_, err = s.addKey(t.Context())
	must(t, err)
	file, made = start("interrupted.db")
	r = <-made
	must(t, r.err)
	if need := r.done.Keys; !slices.Equal(need.Behind, []string{last}) || len(need.Lost) != 0 || need.Unread != nil {
		t.Errorf("after a rotation that was interrupted the backup needs %+v", need)
	}
	must(t, restorable(t, file, opts.KeyFile))
	// And key files that lack the key.
	must(t, os.WriteFile(opts.KeyFile, []byte(base64Key(t)+"\n"), 0o600))
	_, made = start("other.db")
	r = <-made
	must(t, r.err)
	if need := r.done.Keys; !slices.Equal(need.Lost, []string{last}) || need.Unread != nil {
		t.Errorf("with another key file the backup needs %+v", need)
	}
	must(t, os.Remove(opts.KeyFile))
	_, made = start("none.db")
	r = <-made
	must(t, r.err)
	if need := r.done.Keys; !slices.Equal(need.Lost, []string{last}) || !errors.Is(need.Unread, fs.ErrNotExist) {
		t.Errorf("without a key file the backup needs %+v", need)
	}
}

// TestCheckWhileRotating: a rotation beside a check is no problem of the
// database's.
func TestCheckWhileRotating(t *testing.T) {
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	s := openTest(t, opts)
	defer closeTest(t, s)
	large(t, s, 32)
	f := openFile(t, opts.File)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	var rotations atomic.Int32
	go func() {
		for ctx.Err() == nil {
			sqliteOf(s).logWaits.Store(true) // or each rotation would wait a moment for the check to end
			if _, err := s.RotateKey(t.Context()); err != nil {
				done <- err
				return
			}
			rotations.Add(1)
		}
		done <- nil
	}()
	for end := time.Now().Add(5 * time.Second); rotations.Load() < 8 && time.Now().Before(end) && !t.Failed(); {
		r, err := f.Check(t.Context(), opts.KeyFile)
		if err == nil {
			err = r.Err()
		}
		if err != nil {
			t.Error(err)
			break
		}
		for _, k := range r.Keys {
			if !k.InFile {
				t.Errorf("the keys are %+v", r.Keys)
			}
		}
	}
	cancel()
	must(t, <-done)
}

// TestFileInUse: beside a running meshi nothing is made and nobody's
// rights change, whatever lies in the place of its lock file.
func TestFileInUse(t *testing.T) {
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	s := openTest(t, opts)
	defer closeTest(t, s)
	theirs := filepath.Join(t.TempDir(), "theirs")
	must(t, os.WriteFile(theirs, []byte("a letter"), 0o644))
	must(t, os.Remove(opts.File+lockSuffix))
	for _, link := range []bool{false, true} {
		if link {
			if err := os.Symlink(theirs, opts.File+lockSuffix); err != nil {
				t.Skip(err) // Windows may not allow it
			}
		}
		before := filesIn(t, opts.File)
		f, err := FileInUse(opts.File)
		must(t, err)
		r, err := f.Check(t.Context(), opts.KeyFile)
		must(t, errors.Join(err, r.Err()))
		_, err = f.Backup(t.Context(), filepath.Join(t.TempDir(), "backup.db"), opts.KeyFile)
		must(t, errors.Join(err, f.Close()))
		if got := filesIn(t, opts.File); !slices.Equal(got, before) {
			t.Errorf("beside the database are %q, and were %q", got, before)
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	// Nor does who wants the lock follow the link.
	_, err := OpenFile(opts.File, false)
	wantText(t, fmt.Sprint(err), opts.File+lockSuffix+", is a symbolic link: remove it")
	if st, err := os.Stat(theirs); err != nil || st.Mode().Perm() != 0o644 || readText(t, theirs) != "a letter" {
		t.Errorf("the other file is %v (%v)", st, err)
	}
}

// TestCheck: what a person needs to know about a good database and about
// each way in which one can be bad.
func TestCheck(t *testing.T) {
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	fill(t, opts, "robot-main-2")
	check := func() (*Report, error) {
		t.Helper()
		f, err := OpenFile(opts.File, false)
		must(t, err)
		defer func() { must(t, f.Close()) }()
		return f.Check(t.Context(), opts.KeyFile)
	}
	good, err := check()
	must(t, errors.Join(err, good.Err()))
	if good.Tables != len(migrations) || good.Objects != objectVersion || good.Size == 0 || len(good.Keys) != 1 || good.Keys[0].Secrets != 2 || !good.Keys[0].InFile {
		t.Errorf("%+v", good)
	}
	if n := slices.Collect(maps.Values(good.Kinds)); len(n) != 2 || n[0] != 2 || n[1] != 2 {
		t.Errorf("it has counted %v", good.Kinds)
	}

	key := readText(t, opts.KeyFile)
	bad := func(want ...string) {
		t.Helper()
		r, err := check()
		must(t, err)
		wantText(t, fmt.Sprint(r.Err()), want...)
		checkNotPlanted(t, "the report", fmt.Sprintf("%+v", r))
		if strings.Contains(fmt.Sprintf("%+v", r), strings.Split(key, "\n")[1]) {
			t.Error("the report has the key")
		}
	}
	must(t, os.Remove(opts.KeyFile))
	bad("the key file", "is missing", good.Keys[0].ID)
	must(t, os.WriteFile(opts.KeyFile, []byte(base64Key(t)), 0o600))
	bad("2 secrets are sealed with the key " + good.Keys[0].ID + ", which is not in the key file")
	must(t, os.WriteFile(opts.KeyFile, []byte(key), 0o600))
	changeClosed(t, opts.File, `UPDATE objects SET sealed = (SELECT sealed FROM objects WHERE name = 'robot-main-1' AND sealed IS NOT NULL) WHERE sealed IS NOT NULL`)
	bad("1 secrets do not open with their key", "meshi/robot-main-2")
	changeClosed(t, opts.File, `UPDATE meta SET object_version = 99`)
	bad("a newer meshi wrote it")
	changeClosed(t, opts.File, `UPDATE meta SET object_version = ?`, objectVersion)

	// Pages of nonsense in the middle.
	raw := []byte(readText(t, opts.File))
	for i := 8192; i < len(raw); i++ {
		raw[i] = 0xa5
	}
	must(t, os.WriteFile(opts.File, raw, 0o600))
	if r, err := check(); err == nil {
		wantText(t, fmt.Sprint(r.Err()), "the file is damaged")
	} else {
		wantText(t, err.Error(), "damaged")
	}
	must(t, os.WriteFile(opts.File, []byte("no database at all, but a text"), 0o600))
	_, err = check()
	wantText(t, fmt.Sprint(err), "not a database")
}

// TestRestore puts a backup back: the old database stays beside it, whole,
// and the backup as it was.
func TestRestore(t *testing.T) {
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	f := openFile(t, opts.File)
	backup := filepath.Join(t.TempDir(), "backup.db")
	_, err := f.Backup(t.Context(), backup, opts.KeyFile)
	must(t, err)
	raw := readText(t, backup)
	must(t, f.Close())
	fill(t, opts, "robot-main-2")

	f = openFile(t, opts.File)
	done, err := f.Restore(t.Context(), backup, opts.KeyFile, time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	must(t, err)
	must(t, f.Close())
	if readText(t, backup) != raw || len(filesIn(t, backup)) != 1 {
		t.Error("the restore has changed the backup, or left something beside it")
	}
	if got := filesIn(t, opts.File); !slices.Equal(got, []string{"", ".before-20261217T100000Z", ".lock"}) {
		t.Errorf("beside the database are %q", got)
	}
	if got := contents(t, opts); got != holds("robot-main-1") {
		t.Errorf("the database holds %s", got)
	}
	if got := contents(t, Options{File: done.Old, KeyFile: opts.KeyFile, CRDs: opts.CRDs}); got != holds("robot-main-1", "robot-main-2") {
		t.Errorf("the old database holds %s", got)
	}

	// The old one can be put back the same way, and a backup into a
	// directory that has the key only.
	f = openFile(t, opts.File)
	_, err = f.Restore(t.Context(), done.Old, opts.KeyFile, time.Now())
	must(t, err)
	must(t, f.Close())
	if got := contents(t, opts); got != holds("robot-main-1", "robot-main-2") {
		t.Errorf("after the old one was put back the database holds %s", got)
	}
	elsewhere := fileOptions(t)
	must(t, os.WriteFile(elsewhere.KeyFile, []byte(readText(t, opts.KeyFile)), 0o600))
	f = openFile(t, elsewhere.File)
	done, err = f.Restore(t.Context(), backup, elsewhere.KeyFile, time.Now())
	must(t, err)
	must(t, f.Close())
	if done.Old != "" {
		t.Errorf("there was no database, and it was kept as %s", done.Old)
	}
	if got := contents(t, elsewhere); got != holds("robot-main-1") {
		t.Errorf("elsewhere the database holds %s", got)
	}
}

// TestRestoreForgetsWhoWaited: the hosts of a database that was put back do not say
// any more when meshi last found their servers in the rescue system: these may be
// in use since the backup. Everything else about them is as it was, and so are the
// backup and the other hosts.
func TestRestoreForgetsWhoWaited(t *testing.T) {
	opts := fileOptions(t)
	at := metav1.NewTime(time.Date(2026, 12, 24, 3, 10, 0, 0, time.UTC))
	waits := &v1alpha1.HostWaiting{
		State: v1alpha1.WaitingReady, Since: at, Message: "ready in the rescue system \u2013 \"as it says\"", HostKey: "ssh-ed25519 AAAA", ReadyAt: &at, ReadyFrom: &at,
		OwnKeys: []string{"SHA256:own"}, Returns: []metav1.Time{at},
	}
	func() {
		s := openTest(t, opts)
		defer closeTest(t, s)
		c := newClient(t, s)
		for _, name := range []string{"it-waits", "it-never-did"} {
			h := newHost(name)
			must(t, c.Create(t.Context(), h))
			if h.Status.Phase = v1alpha1.HostAvailable; name == "it-waits" {
				h.Status.Waiting = waits
			}
			must(t, c.Status().Update(t.Context(), h))
		}
	}()
	statuses := func(opts Options) map[string]v1alpha1.MeshiHostStatus {
		s := openTest(t, opts)
		defer closeTest(t, s)
		var hosts v1alpha1.MeshiHostList
		must(t, newClient(t, s).List(t.Context(), &hosts))
		out := map[string]v1alpha1.MeshiHostStatus{}
		for _, h := range hosts.Items {
			out[h.Name] = h.Status
		}
		return out
	}
	want := statuses(opts)
	f := openFile(t, opts.File)
	backup := filepath.Join(t.TempDir(), "backup.db")
	_, err := f.Backup(t.Context(), backup, opts.KeyFile)
	must(t, err)
	done, err := f.Restore(t.Context(), backup, opts.KeyFile, time.Now())
	must(t, err)
	must(t, f.Close())
	if done.Unseen != 1 {
		t.Errorf("%d hosts, want 1", done.Unseen)
	}
	if got := filesIn(t, opts.File); len(got) != 3 {
		t.Errorf("beside the database are %q", got)
	}
	if got := statuses(Options{File: done.Old, KeyFile: opts.KeyFile, CRDs: opts.CRDs}); !equality.Semantic.DeepEqual(got, want) {
		t.Errorf("the old database has %+v, want %+v", got, want)
	}
	want["it-waits"].Waiting.ReadyAt = nil
	got := statuses(opts)
	if !equality.Semantic.DeepEqual(got, want) {
		t.Errorf("the database has %+v, want %+v", got, want)
	}
	if w := got["it-waits"].Waiting; !w.MadeReady() {
		t.Error("nobody would know that meshi made that rescue system ready")
	}
}

// TestRestoreCopy restores the files of a meshi that was killed, as a
// plain copy of its directory has them: with the newest changes in the
// write-ahead log.
func TestRestoreCopy(t *testing.T) {
	opts := fileOptions(t)
	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newHost("robot-main-1")))
	dir := t.TempDir()
	copied := filepath.Join(dir, "copy.db")
	for _, suffix := range []string{"", "-wal"} {
		copyFiles(t, opts.File, copied, suffix)
	}
	f := openFile(t, opts.File)
	if _, err := f.Restore(t.Context(), copied, opts.KeyFile, time.Now()); !errors.Is(err, ErrInUse) {
		t.Errorf("into a database that is open: %v", err)
	}
	other := fileOptions(t)
	f = openFile(t, other.File)
	_, err := f.Restore(t.Context(), opts.File, opts.KeyFile, time.Now())
	wantText(t, fmt.Sprint(err), "a meshi has", "open", "meshi database backup")
	closeTest(t, s)

	_, err = f.Restore(t.Context(), copied, opts.KeyFile, time.Now())
	must(t, err)
	must(t, f.Close())
	other.KeyFile = opts.KeyFile
	if got := contents(t, other); got != "robot-main-1" {
		t.Errorf("the database holds %s", got)
	}
	if got := filesIn(t, copied); !slices.Equal(got, []string{"", "-wal"}) {
		t.Errorf("beside the copy are %q", got)
	}
}

// TestRestoreRefused: a backup that would not open leaves the database as
// it is, with nothing beside it.
func TestRestoreRefused(t *testing.T) {
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	other := fileOptions(t)
	fill(t, other, "robot-main-2")
	newer := filepath.Join(t.TempDir(), "newer.db")
	copyFiles(t, opts.File, newer, "")
	changeClosed(t, newer, `UPDATE meta SET object_version = 99`)
	text := filepath.Join(t.TempDir(), "notes.db")
	must(t, os.WriteFile(text, []byte("not a database, but a text of some length"), 0o600))
	foreign := filepath.Join(t.TempDir(), "foreign.db")
	must(t, foreignDatabase(t, foreign).Close())

	f := openFile(t, opts.File)
	before := readText(t, opts.File)
	for from, want := range map[string]string{
		other.File: "which is not in the key file", newer: "a newer meshi wrote it", text: "not a database", foreign: "not one of meshi's",
		opts.File: "is the database itself", filepath.Join(t.TempDir(), "gone.db"): "no such file", t.TempDir(): "is a directory",
	} {
		if _, err := f.Restore(t.Context(), from, opts.KeyFile, time.Now()); err == nil {
			t.Errorf("%s was restored", from)
		} else {
			wantText(t, err.Error(), want)
		}
	}
	if got := filesIn(t, opts.File); !slices.Equal(got, []string{"", ".lock"}) || readText(t, opts.File) != before {
		t.Errorf("the database has changed, or beside it are %q", got)
	}

	// Another program's database does not go, whatever the backup is.
	wrong := openFile(t, foreign)
	_, err := wrong.Restore(t.Context(), opts.File, opts.KeyFile, time.Now())
	wantText(t, fmt.Sprint(err), "not one of meshi's")
}

// TestRestoreDamaged restores over a database that does not open any more,
// and keeps what is left of it.
func TestRestoreDamaged(t *testing.T) {
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	f := openFile(t, opts.File)
	backup := filepath.Join(t.TempDir(), "backup.db")
	_, err := f.Backup(t.Context(), backup, opts.KeyFile)
	must(t, err)
	must(t, f.Close())
	rest := "what is left of it after the disk had failed"
	must(t, os.WriteFile(opts.File, []byte(rest), 0o600))
	must(t, os.WriteFile(opts.File+"-wal", []byte(rest), 0o600))

	f = openFile(t, opts.File)
	done, err := f.Restore(t.Context(), backup, opts.KeyFile, time.Now())
	must(t, err)
	must(t, f.Close())
	if readText(t, done.Old) != rest || readText(t, done.Old+"-wal") != rest {
		t.Error("the damaged database was not kept")
	}
	if got := contents(t, opts); got != holds("robot-main-1") {
		t.Errorf("the database holds %s", got)
	}
}

// TestRestoreLog: changes that lie there without their database are kept.
// Somebody has moved the database of a killed meshi away, and these are
// its newest ones.
func TestRestoreLog(t *testing.T) {
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	backup := filepath.Join(t.TempDir(), "backup.db")
	copyFiles(t, opts.File, backup, "")
	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newHost("robot-main-2")))
	moved := filepath.Join(t.TempDir(), "moved.db")
	for _, suffix := range []string{"", "-wal"} {
		copyFiles(t, opts.File, moved, suffix)
	}
	closeTest(t, s)
	must(t, os.Remove(opts.File))
	must(t, os.Rename(moved+"-wal", opts.File+"-wal"))

	f := openFile(t, opts.File)
	done, err := f.Restore(t.Context(), backup, opts.KeyFile, time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	must(t, err)
	must(t, f.Close())
	kept := f.Name() + ".before-20261217T100000Z-wal"
	if done.Old != "" || !slices.Equal(done.OldLogs, []string{kept}) || !slices.Equal(done.Kept(), done.OldLogs) {
		t.Errorf("%+v", done)
	}
	if got := contents(t, opts); got != holds("robot-main-1") {
		t.Errorf("the database holds %s", got)
	}
	must(t, os.Rename(kept, moved+"-wal"))
	if got := contents(t, Options{File: moved, KeyFile: opts.KeyFile, CRDs: opts.CRDs}); got != "robot-main-1 "+"robot-main-1="+planted+"robot-main-1 robot-main-2" {
		t.Errorf("with what was kept, the moved database holds %s", got)
	}
}

// TestRestoreBesideReader refuses while another program reads the
// database: its write-ahead log cannot be closed then.
func TestRestoreBesideReader(t *testing.T) {
	was := busyTimeout
	busyTimeout = 50 * time.Millisecond
	defer func() { busyTimeout = was }()
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	backup := filepath.Join(t.TempDir(), "backup.db")
	copyFiles(t, opts.File, backup, "")
	end := readElsewhere(t, opts)
	f := openFile(t, opts.File)
	_, err := f.Restore(t.Context(), backup, opts.KeyFile, time.Now())
	wantText(t, fmt.Sprint(err), "another program has it open")
	end()
	if got := filesIn(t, opts.File); slices.ContainsFunc(got, func(n string) bool { return strings.HasPrefix(n, ".before") || strings.HasPrefix(n, ".rest") }) {
		t.Errorf("beside the database are %q", got)
	}
	_, err = f.Restore(t.Context(), backup, opts.KeyFile, time.Now())
	must(t, err)
}

// TestRestoreKilled looks at the files after each step of a restore, as a
// killed one leaves them: the database opens, and the restore can be
// asked for again.
func TestRestoreKilled(t *testing.T) {
	for step, name := range []string{"after the copy", "after the second name"} {
		t.Run(name, func(t *testing.T) {
			opts := fileOptions(t)
			fill(t, opts, "robot-main-1")
			f := openFile(t, opts.File)
			backup := filepath.Join(t.TempDir(), "backup.db")
			_, err := f.Backup(t.Context(), backup, opts.KeyFile)
			must(t, err)
			must(t, f.Close())
			fill(t, opts, "robot-main-2")

			f = openFile(t, opts.File)
			_, err = f.copyOf(t.Context(), backup, opts.KeyFile)
			must(t, err)
			if step > 0 {
				_, err = f.keep(t.Context(), false, time.Now().Add(-time.Hour))
				must(t, err)
			}
			must(t, f.Close())
			if got := contents(t, opts); got != holds("robot-main-1", "robot-main-2") {
				t.Errorf("the database holds %s", got)
			}

			f = openFile(t, opts.File)
			done, err := f.Restore(t.Context(), backup, opts.KeyFile, time.Now())
			must(t, err)
			must(t, f.Close())
			if got := contents(t, opts); got != holds("robot-main-1") {
				t.Errorf("after the second attempt the database holds %s", got)
			}
			want := []string{"", strings.TrimPrefix(done.Old, f.Name()), ".lock"}
			if got := filesIn(t, opts.File); !slices.Equal(got, want) {
				t.Errorf("beside the database are %q, want %q", got, want)
			}
		})
	}
}

// TestRotateKey: everything is sealed with a new key, the old one is gone
// from the file, and the running store goes on with its reads and writes.
func TestRotateKey(t *testing.T) {
	opts := testOptions(t)
	s := openTest(t, opts)
	c := newClient(t, s)
	for n := range 20 {
		must(t, c.Create(t.Context(), newSecret("s"+strconv.Itoa(n), planted+strconv.Itoa(n))))
	}
	old, sealed := readText(t, opts.KeyFile), sealedData(t, s)
	comment := strings.SplitAfter(old, "\n")[0]

	// Reads and writes at the same time.
	ctx, cancel := context.WithCancel(t.Context())
	failed := make(chan error, 8)
	for i := range cap(failed) {
		go func() {
			var err error
			for n := i; err == nil && ctx.Err() == nil; n++ {
				o := newSecret("s"+strconv.Itoa(n%20), "")
				if err = c.Get(ctx, client.ObjectKeyFromObject(o), o); err == nil && i%4 == 0 {
					o.Labels = map[string]string{"n": strconv.Itoa(n)}
					err = client.IgnoreNotFound(c.Update(ctx, o))
					if err != nil && strings.Contains(err.Error(), "the object has been modified") {
						err = nil
					}
				}
			}
			if ctx.Err() != nil {
				err = nil
			}
			failed <- err
		}()
	}
	var last *Rotation
	for range 3 {
		done, err := s.RotateKey(t.Context())
		must(t, err)
		// A write that comes between the new key and the sealing has sealed
		// its Secret with the new key itself.
		if len(done.Removed) != 1 || done.Resealed == 0 || done.Resealed > 20 || done.KeyFile != opts.KeyFile {
			t.Errorf("%+v", done)
		}
		if last != nil && done.Removed[0] != last.New {
			t.Errorf("%s went, want %s", done.Removed[0], last.New)
		}
		last = done
	}
	cancel()
	for range cap(failed) {
		must(t, <-failed)
	}

	now := readText(t, opts.KeyFile)
	if strings.Contains(now, strings.Split(old, "\n")[1]) || !strings.HasPrefix(now, comment) || strings.Count(now, "\n") != 2 {
		t.Error("the key file still has the old key, or has lost its comment")
	}
	for _, b := range sealedData(t, s) {
		if key := b[:keyIDSize]; key != last.New {
			t.Errorf("a secret is still sealed with %s", key)
		}
	}
	if !onPostgres() {
		raw := rawFiles(t, opts.File)
		for _, b := range sealed {
			if strings.Contains(raw, b[keyIDSize:]) {
				t.Fatal("the files still have what the old key sealed")
			}
		}
	}
	closeTest(t, s)
	if st, err := os.Stat(opts.KeyFile); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("the key file: %v %v", st, err)
	}
	if got := contents(t, opts); strings.Count(got, planted) != 20 {
		t.Errorf("the database holds %d secrets", strings.Count(got, planted))
	}
	must(t, os.WriteFile(opts.KeyFile, []byte(old), 0o600))
	wantText(t, refused(t, opts), "sealed with the key "+last.New)
}

// TestRotateKeyKilled opens the database after each step of a rotation, as
// a killed one leaves it.
func TestRotateKeyKilled(t *testing.T) {
	for step, name := range []string{"after the new key", "after the sealing"} {
		t.Run(name, func(t *testing.T) {
			opts := testOptions(t)
			fill(t, opts, "robot-main-1")
			s := openTest(t, opts)
			_, err := s.addKey(t.Context())
			must(t, err)
			if step > 0 {
				_, err = s.Reseal(t.Context())
				must(t, err)
			}
			closeTest(t, s)
			if got := contents(t, opts); got != holds("robot-main-1") {
				t.Errorf("the database holds %s", got)
			}
			// What a process that was killed while it wrote the key file
			// has left.
			left := opts.KeyFile + ".rotating"
			must(t, os.WriteFile(left, []byte(readText(t, opts.KeyFile)), 0o600))
			s = openTest(t, opts)
			done, err := s.RotateKey(t.Context())
			must(t, err)
			if len(done.Removed) != 2 {
				t.Errorf("the next rotation removed %v", done.Removed)
			}
			if _, err := os.Stat(left); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the old keys are still in %s (%v)", left, err)
			}
			closeTest(t, s)
			if got := contents(t, opts); got != holds("robot-main-1") {
				t.Errorf("after the next rotation the database holds %s", got)
			}
		})
	}
}

// TestRotateKeyFails: without its key file the store changes nothing, and
// a Secret that cannot be sealed again costs no key.
func TestRotateKeyFails(t *testing.T) {
	opts := testOptions(t)
	s := openTest(t, opts)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), newSecret("a", planted)))
	must(t, c.Create(t.Context(), newSecret("b", planted)))
	key := readText(t, opts.KeyFile)
	must(t, os.WriteFile(opts.KeyFile, []byte(base64Key(t)+"\n"), 0o600))
	_, err := s.RotateKey(t.Context())
	wantText(t, fmt.Sprint(err), "adding a new key", "which is not in the key file")
	must(t, os.Remove(opts.KeyFile))
	_, err = s.RotateKey(t.Context())
	wantText(t, fmt.Sprint(err), "adding a new key", "no such file")
	must(t, os.WriteFile(opts.KeyFile, []byte(key), 0o600))

	changeDatabase(t, s, `UPDATE objects SET sealed = (SELECT sealed FROM objects WHERE name = 'a') WHERE name = 'b'`)
	_, err = s.RotateKey(t.Context())
	wantText(t, fmt.Sprint(err), "meshi/b in the database cannot be read", "the old keys stay in the key file")
	checkNotPlanted(t, "the error", fmt.Sprint(err))
	closeTest(t, s)
	s = openTest(t, opts)
	got := newSecret("a", "")
	must(t, newClient(t, s).Get(t.Context(), client.ObjectKeyFromObject(got), got))
	if string(got.Data["password"]) != planted {
		t.Error("the other secret is gone")
	}
}

// TestReaderLeavesLog: a read-only connection beside a meshi that ends
// before it does not touch the files that the next one uses.
func TestReaderLeavesLog(t *testing.T) {
	opts := fileOptions(t)
	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newHost("robot-main-1")))
	f := openFile(t, opts.File)
	db, err := f.reader(t.Context())
	must(t, err)
	tx, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	must(t, err)
	_, err = readVersions(t.Context(), tx)
	must(t, err)
	closeTest(t, s)
	next := openTest(t, opts)
	must(t, newClient(t, next).Create(t.Context(), newHost("robot-main-2")))
	must(t, tx.Rollback())
	must(t, db.Close())
	if !hasContent(opts.File + "-wal") {
		t.Error("the reader has removed the write-ahead log of the next one")
	}
	closeTest(t, next)
	if got := contents(t, opts); got != "robot-main-1 robot-main-2" {
		t.Errorf("the database holds %s", got)
	}
}
