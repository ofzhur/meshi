// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

// newPassword gives the role of opts another password.
func newPassword(t *testing.T, opts Options, password string) {
	t.Helper()
	server, err := testpostgres.Server()
	must(t, err)
	must(t, testpostgres.Run(server, `ALTER ROLE `+opts.Postgres.User+` PASSWORD '`+strings.ReplaceAll(password, `'`, `''`)+`'`))
}

// TestPostgresPasswordFile: the file is read for each new connection, so a new
// password in it is enough. Until it is there, the answer is 503, and the log
// names the file.
func TestPostgresPasswordFile(t *testing.T) {
	log := &logLines{}
	opts := postgresOptions(t)
	opts.Log = log.logger()
	file := filepath.Join(t.TempDir(), "db-password")
	put := func(text string) {
		t.Helper()
		must(t, os.WriteFile(file, []byte(text), 0o600))
	}
	at := *opts.Postgres
	at.Password, at.PasswordFile = planted+"-of-before", file // the file counts
	opts.Postgres = &at
	const spaces = "  " + planted + `-1 '"\%@ `
	newPassword(t, opts, spaces)
	put(spaces + "\r\n")
	s := openTest(t, opts)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), newHost("robot-main-1")))

	newPassword(t, opts, planted+"-2")
	must(t, c.Create(t.Context(), newHost("robot-main-2"))) // the connections that are there go on
	endSessions(t, opts)
	eventually(t, "a write is refused", func() bool {
		return apierrors.IsServiceUnavailable(c.Create(t.Context(), newHost("robot-main-3")))
	})
	wantText(t, log.String(), "The password is that in the file "+file)
	put(planted + "-2\n")
	must(t, c.Create(t.Context(), newHost("robot-main-4")))

	must(t, os.Remove(file))
	endSessions(t, opts)
	err := c.List(t.Context(), &v1alpha1.MeshiHostList{})
	if !apierrors.IsServiceUnavailable(err) || !strings.Contains(err.Error(), "the password for the database cannot be read") {
		t.Errorf("without the file: %v", err)
	}
	wantText(t, log.String(), "the password file "+file+": no such file")
	put(planted + "-2")
	must(t, c.List(t.Context(), &v1alpha1.MeshiHostList{}))
	checkNotPlanted(t, "the log", log.String())
}

// TestPostgresPasswordFileWrong: a file that has no password is named, before
// anybody is asked, and nothing of it is repeated.
func TestPostgresPasswordFileWrong(t *testing.T) {
	dir := t.TempDir()
	for what, test := range map[string]struct{ text, want string }{
		"empty":        {"", "it is empty"},
		"a line break": {"\n", "it is empty"},
		"two lines":    {planted + "\n" + planted + "\n", "more than one line"},
		"a comment":    {"# the password\n" + planted, "more than one line"},
		"NUL":          {planted + "\x00", "more than one line"},
		"large":        {strings.Repeat(planted, 1000), "no file with a password"},
	} {
		file := filepath.Join(dir, strings.ReplaceAll(what, " ", "-"))
		must(t, os.WriteFile(file, []byte(test.text), 0o600))
		text := refusedPassword(t, file)
		wantText(t, text, "the password file "+file+": ", test.want)
		checkNotPlanted(t, "the error", text)
	}
	wantText(t, refusedPassword(t, dir), "the password file "+dir+": it is no file")
	missing := filepath.Join(dir, "missing")
	wantText(t, refusedPassword(t, missing), "the password file "+missing+": no such file")
}

// refusedPassword is the error for a password file. Nobody listens at the
// address, and nobody is asked there.
func refusedPassword(t *testing.T, file string) string {
	t.Helper()
	at := &Postgres{Host: "127.0.0.1", Port: 1, User: "meshi", PasswordFile: file, Database: "meshi"}
	_, err := Open(t.Context(), Options{Postgres: at, KeyFile: filepath.Join(t.TempDir(), "meshi.key"), CRDs: meshiCRDs(t)})
	if err == nil || MayPass(err) {
		t.Fatalf("the error %v may pass", err)
	}
	return err.Error()
}

// TestPrivateFile: a password that others can read is warned of, once for each
// file that somebody puts there, and works all the same.
func TestPrivateFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("files have no such mode there")
	}
	log := &logLines{}
	f := &privateFile{log: log.logger(), name: filepath.Join(t.TempDir(), "db-password"), what: "the password file of the database", danger: "can sign in"}
	for i, mode := range []os.FileMode{0o600, 0o640, 0o604, 0o400} {
		must(t, errors.Join(os.WriteFile(f.name+".new", []byte(planted), 0o600), os.Chmod(f.name+".new", mode), os.Rename(f.name+".new", f.name)))
		for range 3 {
			if got, err := f.password(); err != nil || got != planted {
				t.Fatalf("%q, %v", got, err)
			}
		}
		if got, want := strings.Count(log.String(), "WARNING: other users have rights on the password file"), min(i, 2); got != want {
			t.Errorf("after the file with %v there are %d warnings, want %d", mode, got, want)
		}
	}
	checkNotPlanted(t, "the log", log.String())
}

// TestPostgresFirstTogether: of several first starts at once, with one key and
// different objects to begin with, one makes the tables, and its objects are
// there. Nobody ever sees the tables without them.
func TestPostgresFirstTogether(t *testing.T) {
	opts := postgresOptions(t)
	putKeys(t, opts, base64Key(t)+"\n")
	stores := make([]*Store, 5)
	words := make([]string, len(stores))
	var starts sync.WaitGroup
	for i := range stores {
		own := opts
		own.First = []*unstructured.Unstructured{firstNote(fmt.Sprint("start ", i))}
		starts.Go(func() {
			s, err := Open(t.Context(), own)
			if err != nil {
				t.Errorf("start %d: %v", i, err)
				return
			}
			stores[i] = s
			var got coordinationv1.Lease
			if err := newClient(t, s).Get(t.Context(), client.ObjectKey{Namespace: testNamespace, Name: "first"}, &got); err != nil {
				t.Errorf("start %d: %v", i, err)
			}
			words[i] = got.Annotations["word"]
		})
	}
	starts.Wait()
	made := -1
	for i, s := range stores {
		if s == nil {
			continue
		}
		if s.Made() {
			if made >= 0 {
				t.Errorf("the starts %d and %d have made the tables", made, i)
			}
			made = i
		}
		closeTest(t, s)
	}
	if made < 0 {
		t.Fatal("nobody has made the tables")
	}
	for i, word := range words {
		if word != fmt.Sprint("start ", made) {
			t.Errorf("start %d finds %q, and start %d has made the tables", i, word, made)
		}
	}
	if s := openTest(t, opts); s.Made() {
		t.Error("a later start has made them")
	}
}

// TestPostgresAsItIs: whoever works beside the meshis makes and changes no
// tables, and no key file, and does nothing by itself.
func TestPostgresAsItIs(t *testing.T) {
	opts := postgresOptions(t)
	beside := opts
	beside.AsItIs, beside.First = true, []*unstructured.Unstructured{firstNote("new")}
	_, err := Open(t.Context(), beside)
	if !errors.Is(err, ErrNoTables) || !strings.Contains(err.Error(), "start the service first") {
		t.Fatalf("an empty database: %v", err)
	}
	noFile(t, opts.KeyFile)
	if n := query(t, databaseOf(opts.Postgres), `SELECT count(*)::text FROM pg_tables WHERE schemaname = 'public'`); n != "0" {
		t.Fatalf("there are %s tables", n)
	}

	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newSecret("a", planted)))
	commits := query(t, databaseOf(opts.Postgres), `SELECT string_agg(id::text, ' ' ORDER BY id) FROM commits`)
	c := openTest(t, beside)
	got := newSecret("a", "")
	must(t, newClient(t, c).Get(t.Context(), client.ObjectKeyFromObject(got), got))
	if string(got.Data["password"]) != planted {
		t.Error("it reads another secret")
	}
	eventually(t, "the session shows the key", func() bool {
		must(t, c.Ping(t.Context()))
		all, err := postgresOf(s).replicas(t.Context(), postgresPool{postgresOf(s).readers})
		must(t, err)
		seals, _ := keysOf(t, opts)
		return len(all) == 1 && slices.Equal(all[0].keys, []string{seals})
	})
	if now := query(t, databaseOf(opts.Postgres), `SELECT string_agg(id::text, ' ' ORDER BY id) FROM commits`); now != commits {
		t.Error("it has written something")
	}
	if n := query(t, databaseOf(opts.Postgres), `SELECT count(*)::text FROM pg_stat_activity WHERE datname = current_database() AND query LIKE 'LISTEN%' AND application_name LIKE 'meshi `+postgresOf(c).session.process+`.%'`); n != "0" {
		t.Error("it listens")
	}
	must(t, newClient(t, c).Create(t.Context(), newSecret("b", planted)))
	closeTest(t, c)
	closeTest(t, s)

	writtenBy := func(release string, objects int) {
		t.Helper()
		changeUnopened(t, opts, fmt.Sprintf(`UPDATE meta SET object_version = %d, written_by = '%s'`, objects, release))
	}
	for _, c := range []struct {
		release string
		objects int
		want    string
	}{
		{"v0.0.1", objectVersion - 1, "it is that of an older meshi (v0.0.1): only a meshi that starts brings it up to date: start the service of this version first"},
		{"v9.9.9", objectVersion + 1, "a newer meshi (v9.9.9) has taken it over"},
	} {
		writtenBy(c.release, c.objects)
		before := query(t, databaseOf(opts.Postgres), `SELECT meta::text FROM meta`)
		text := refused(t, beside)
		wantText(t, text, "opening the database "+opts.Postgres.String(), c.want)
		if now := query(t, databaseOf(opts.Postgres), `SELECT meta::text FROM meta`); now != before {
			t.Errorf("meta was %s and is %s", before, now)
		}
	}
	must(t, os.Remove(opts.KeyFile))
	writtenBy("v0.0.1", objectVersion)
	wantText(t, refused(t, beside), "does not exist: "+adviceKeyFile)
	noFile(t, opts.KeyFile)
}

// TestMayPass: what somebody may be about to put right on the server is worth
// waiting for, and what is wrong with the settings is not.
func TestMayPass(t *testing.T) {
	opts := postgresOptions(t)
	other := func(change func(o *Options)) Options {
		out, at := opts, *opts.Postgres
		out.Postgres = &at
		change(&out)
		return out
	}
	closed, p := throughProxy(t, opts)
	p.away(true)
	wantPass := func(what string, o Options, want bool) {
		t.Helper()
		s, err := Open(t.Context(), o)
		if err == nil {
			closeTest(t, s)
			t.Errorf("%s: it opens", what)
			return
		}
		if MayPass(err) != want {
			t.Errorf("%s: MayPass is %v for %v", what, !want, err)
		}
		if strings.Contains(err.Error(), "\n") {
			t.Errorf("%s: %q has more than one line", what, err)
		}
	}
	wantPass("no answer", closed, true)
	wantPass("an unknown name", other(func(o *Options) { o.Postgres.Host = "db.invalid" }), true)
	wantPass("a wrong password", other(func(o *Options) { o.Postgres.Password = "wrong" }), true)
	wantPass("no database", other(func(o *Options) { o.Postgres.Database = "nothing" }), true)
	wantPass("no right to make tables", other(func(o *Options) { o.Postgres.Database = "template1" }), false)
	wantPass("a key file that is none", other(func(o *Options) {
		o.KeyFile = filepath.Join(t.TempDir(), "meshi.key")
		must(t, os.WriteFile(o.KeyFile, []byte("no key"), 0o600))
	}), false)
	wantPass("no directory for the key file", other(func(o *Options) { o.KeyFile = filepath.Join(t.TempDir(), "nothing", "meshi.key") }), false)
	if os.Getuid() != 0 { // who may do everything
		wantPass("a key file that it may not make", other(func(o *Options) {
			dir := filepath.Join(t.TempDir(), "closed")
			must(t, os.Mkdir(dir, 0o500))
			o.KeyFile = filepath.Join(dir, "meshi.key")
		}), false)
		wantPass("a key file that it may not read", other(func(o *Options) {
			o.KeyFile = filepath.Join(t.TempDir(), "meshi.key")
			must(t, os.WriteFile(o.KeyFile, []byte("a key"), 0))
		}), false)
	}
	closeTest(t, openTest(t, opts))
	wantPass("no key file", machine(t, opts), false)
	changeUnopened(t, opts, `UPDATE meta SET object_version = object_version + 1`)
	wantPass("a newer meshi", opts, false)
	changeUnopened(t, opts, `UPDATE meta SET object_version = object_version - 2`)
	changeUnopened(t, opts, `ALTER TABLE owners DROP CONSTRAINT owners_pkey`)
	shorter(t, &updateLimit, 3*time.Second)
	wantPass("a backup that is being put back", opts, true)
	changeUnopened(t, opts, `DROP TABLE meta`)
	wantPass("the tables of another program", opts, false)
}

// TestBrokeFile: what the system says about a file looks like a word about the
// network, and is none. So nobody waits for it to pass.
func TestBrokeFile(t *testing.T) {
	for _, number := range []syscall.Errno{syscall.EACCES, syscall.EROFS, syscall.ENOSPC} {
		for _, err := range []error{&fs.PathError{Op: "open", Path: "/k", Err: number}, &os.LinkError{Op: "link", Old: "/k.1", New: "/k", Err: number}} {
			if err = fmt.Errorf("making the database's key file: %w", err); broke(err) || MayPass(err) {
				t.Errorf("%v counts as a connection that broke", err)
			}
		}
	}
	err := fmt.Errorf("reading: %w", &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.EHOSTUNREACH)})
	if !broke(err) || !MayPass(err) {
		t.Errorf("%v does not count as a connection that broke", err)
	}
}

// TestPostgresUnnamed: a server that does not say which one it is cannot be
// used, and the message says why.
func TestPostgresUnnamed(t *testing.T) {
	opts := postgresOptions(t)
	server, err := testpostgres.Server()
	must(t, err)
	server.Database = opts.Postgres.Database
	must(t, testpostgres.Run(server, `REVOKE EXECUTE ON FUNCTION pg_control_system() FROM PUBLIC`))
	_, err = Open(t.Context(), opts)
	if err == nil || MayPass(err) {
		t.Fatalf("the error %v may pass", err)
	}
	wantText(t, err.Error(), "the server does not say which one it is", "pg_control_system()", "This server cannot be used unless its administrator lets the role call them")
	noFile(t, opts.KeyFile)
}
