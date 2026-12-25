// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/sqlstore"
	"github.com/ofzhur/meshi/internal/version"
)

// shortDir is a directory whose name leaves room for that of a socket,
// which t.TempDir does not for a test with a long name.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "m")
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// lines is a log.
type lines struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *lines) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.text.WriteString(prefix + " " + args + "\n")
	}, funcr.Options{})
}

func (l *lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// withCommand has a command for the length of the test.
func withCommand(t *testing.T, name string, run func(ctx context.Context, e *Env, c Call, a *Answer) error) {
	t.Helper()
	before := Commands
	Commands = append(before[:len(before):len(before)], &Command{Name: name, needs: needsObjects, run: run})
	t.Cleanup(func() { Commands = before })
}

// serve runs a Server beside the database in dir, and returns the
// database's name and what stops the Server.
func serve(t *testing.T, s *Server) (database string, stop func()) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("there is no socket")
	}
	database = filepath.Join(shortDir(t), "meshi.db")
	if s.Env == nil {
		s.Env = &Env{Files: Files{KeyFile: database + ".key"}}
	}
	s.Env.Database = database
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Start(ctx) }()
	stop = sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(20 * time.Second):
			t.Error("the server did not end")
		}
	})
	t.Cleanup(stop)
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Lstat(database + socketSuffix); err == nil {
			return database, stop
		}
		if time.Now().After(end) {
			t.Fatal("there is no socket")
		}
	}
}

// call sends a command and returns the answer.
func call(t *testing.T, ctx context.Context, database string, c Call) (*reply, error) {
	t.Helper()
	r, ok, err := send(ctx, database, os.Geteuid(), request{Call: &c})
	if err == nil && !ok {
		t.Fatal("nobody listens")
	}
	return r, err
}

// TestSocketRights: the socket is this user's only, and so is the place
// where it gets that right. What a killed meshi left is no obstacle, and
// other people's files are not removed.
func TestSocketRights(t *testing.T) {
	log := &lines{}
	database, stop := serve(t, &Server{Version: "v1", Log: log.logger()})
	socket := database + socketSuffix
	if st, err := os.Lstat(socket); err != nil || st.Mode() != fs.ModeSocket|0o600 {
		t.Errorf("the socket is %v (%v)", st, err)
	}
	if _, err := os.Lstat(database + newSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the directory that it was made in is still there (%v)", err)
	}
	r, ok, err := send(t.Context(), database, os.Geteuid(), request{})
	if err != nil || !ok || r.Version != "v1" || r.KeyFile != database+".key" {
		t.Errorf("the meshi that listens is %+v %v %v", r, ok, err)
	}
	stop()
	if _, err := os.Lstat(socket); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the socket is still there (%v)", err)
	}
	if _, ok, err := send(t.Context(), database, os.Geteuid(), request{}); ok || err != nil {
		t.Errorf("with no socket: %v %v", ok, err)
	}

	// As after a kill: the socket, and the directory with a half-made one.
	old, err := listen(database)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := send(t.Context(), database, os.Geteuid(), request{}); ok || err != nil {
		t.Errorf("with a socket that nobody listens on: %v %v", ok, err)
	}
	if err := os.Mkdir(database+newSuffix, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(database+newSuffix, newName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := listen(database)
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}

	for _, theirs := range []string{socket, filepath.Join(database+newSuffix, "letter")} {
		if err := os.MkdirAll(filepath.Dir(theirs), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(theirs, []byte("a letter"), 0o600); err != nil {
			t.Fatal(err)
		}
		if l, err := listen(database); err == nil {
			_ = l.Close()
			t.Errorf("a socket in the place of %s", theirs)
		}
		if b, err := os.ReadFile(theirs); err != nil || string(b) != "a letter" {
			t.Errorf("%s has %q (%v)", theirs, b, err)
		}
		if err := os.Remove(theirs); err != nil {
			t.Fatal(err)
		}
	}
}

// TestNoSocket: a name that is too long for a socket, or a file in its
// place, does not keep meshi from running, and the log says what it means.
func TestNoSocket(t *testing.T) {
	dir := shortDir(t)
	long := filepath.Join(dir, strings.Repeat("x", MaxDatabaseName-len(dir)))
	blocked := filepath.Join(dir, "meshi.db")
	if err := os.WriteFile(blocked+socketSuffix, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for database, want := range map[string]string{long: "too long for a socket", blocked: "is no socket"} {
		if runtime.GOOS == "windows" {
			want = "Windows"
		}
		log := &lines{}
		s := &Server{Env: &Env{Database: database}, Log: log.logger()}
		if err := s.Start(t.Context()); err != nil {
			t.Error(err)
		}
		if text := log.String(); !strings.Contains(text, "WARNING: meshi's commands work only while meshi is stopped") || !strings.Contains(text, want) {
			t.Errorf("the log of %s says %q", database, text)
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	if _, ok, err := send(t.Context(), long, os.Geteuid(), request{}); ok || err != nil {
		t.Errorf("asking at a name that is too long: %v %v", ok, err)
	}
	// One byte less, and there is room.
	l, err := listen(long[:len(long)-1])
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
}

// TestSocketPeers: each side refuses another user's process at the other
// end, where the system says whose it is.
func TestSocketPeers(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the system does not say")
	}
	ran := false
	withCommand(t, "test run", func(context.Context, *Env, Call, *Answer) error { ran = true; return nil })
	log := &lines{}
	other := os.Geteuid() + 1
	database, _ := serve(t, &Server{Log: log.logger(), allowed: []int{other}})
	if r, err := call(t, t.Context(), database, Call{Command: "test run"}); err == nil || ran {
		t.Errorf("another user's command has the answer %+v, and ran: %v", r, ran)
	}
	if text := log.String(); !strings.Contains(text, "WARNING: refused a command: at the other end is the user ") {
		t.Errorf("the log says %q", text)
	}

	if os.Geteuid() == 0 {
		return // who may be at the other end in any case
	}
	database, _ = serve(t, &Server{Log: logr.Discard()})
	if _, _, err := send(t.Context(), database, other, request{Call: &Call{Command: "test run", Input: []byte("placeholder")}}); err == nil || !strings.Contains(err.Error(), "is not that of meshi") || ran {
		t.Errorf("a meshi of another user: %v", err)
	}
}

// TestSocketUser: who ran a command is who the system says is at the other
// end. Who became that user with sudo is only what the other side says, and
// stays apart.
func TestSocketUser(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the system does not say")
	}
	var got audit.Actor
	withCommand(t, "test run", func(_ context.Context, _ *Env, c Call, _ *Answer) error { got = c.actor(); return nil })
	log := &lines{}
	database, _ := serve(t, &Server{Log: log.logger()})
	me := userName(os.Geteuid())
	for by, want := range map[string]string{
		"": "", "jane": "jane", `EXAMPLE\jane`: `EXAMPLE\jane`, me: "", "jane) (checked": "", "jane\nroot": "", strings.Repeat("x", 200): "",
	} {
		if _, err := call(t, t.Context(), database, Call{Command: "test run", User: "nobody-else", SudoUser: by}); err != nil {
			t.Fatal(err)
		}
		if got.Name != "os:"+me || got.Kind != audit.KindOSUser || got.SudoUser != want {
			t.Errorf("with $SUDO_USER %q the actor is %+v", by, got)
		}
	}
	if text := log.String(); strings.Contains(text, "nobody-else") || strings.Contains(text, "checked") || !strings.Contains(text, `"user"="`+me+`" "sudoUser"="jane" "command"="test run"`) {
		t.Errorf("the log has %s", text)
	}
}

// TestNotMine: whom a database does not belong to learns which command
// works. The settings of meshi's service name the database for every user,
// and --database and the variable do not go through sudo.
func TestNotMine(t *testing.T) {
	const owner, jane = 4711000, 4712000 // who have no name
	for _, c := range []struct {
		settings string
		me       int
		want     string
	}{
		{"", jane, "run this command as that user, such as with sudo -u '#4711000', and name the database there with --database, as sudo does not pass $MESHI_DATABASE on"},
		{"", 0, "run this command as that user, such as with sudo -u '#4711000', and name the database there with --database, as sudo does not pass $MESHI_DATABASE on"},
		{"/etc/meshi/meshi.env", jane, "run this command with sudo, or as that user, with sudo -u '#4711000', while meshi is stopped"},
		{"/etc/meshi/meshi.env", 0, "and no meshi takes commands there: start it, or run this command as that user, with sudo -u '#4711000'. If it runs, its log says at its start why it has no socket"},
	} {
		s := Site{Database: "/srv/meshi.db", Settings: c.settings}
		if got := s.notMine(owner, c.me).Error(); !strings.HasPrefix(got, "the database /srv/meshi.db belongs to the user with the number 4711000") || !strings.HasSuffix(got, c.want) {
			t.Errorf("settings %q, user %d: %s", c.settings, c.me, got)
		}
	}
}

// TestInOtherHands: root opens no database that another user can put
// something else in the place of, uses no such token, and makes no such key
// file.
// packaging/test/files.sh has the cases that matter, with files of root's
// and links to them.
func TestInOtherHands(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("there is no other user than root")
	}
	const roots = "/etc/hosts" // in a directory of root's
	check, show := find("database check"), find("token show")
	if err := (&Site{Database: roots}).safeForRoot(check, nil); err != nil {
		t.Errorf("a file of root's in a directory of root's: %v", err)
	}
	dir := shortDir(t)
	mine := " belongs to the user " + userName(os.Geteuid()) + ", who can put another file in its place"
	for _, name := range []string{"meshi.db", "data/meshi.db"} { // neither is there
		database := filepath.Join(dir, name)
		err := (&Site{Database: database}).safeForRoot(check, nil)
		if err == nil || !strings.HasPrefix(err.Error(), "root does not open the database "+database+" while meshi is stopped: /") || !strings.Contains(err.Error(), mine) {
			t.Errorf("%s in a directory of this user's: %v", name, err)
		}
	}
	// The tokens can be elsewhere, which matters to who uses them only.
	s := &Site{Database: roots, Files: Files{TokensDir: dir}}
	err := s.safeForRoot(show, []string{"viewer"})
	if err == nil || !strings.HasPrefix(err.Error(), "root does not use the token in "+filepath.Join(dir, "viewer")+" while meshi is stopped: /") || !strings.Contains(err.Error(), mine) {
		t.Errorf("tokens in a directory of this user's: %v", err)
	}
	if err := s.safeForRoot(check, nil); err != nil {
		t.Errorf("a command that uses no token: %v", err)
	}
	// And so can the key file, which matters to who makes one only.
	s = &Site{Database: roots, Files: Files{KeyFile: filepath.Join(dir, "meshi.db.key")}}
	err = s.safeForRoot(find("database forget-key"), nil)
	if err == nil || !strings.HasPrefix(err.Error(), "root does not make the key file "+s.Files.KeyFile+": /") || !strings.Contains(err.Error(), mine) {
		t.Errorf("a key file in a directory of this user's: %v", err)
	}
	if err := s.safeForRoot(check, nil); err != nil {
		t.Errorf("a command that makes no key file: %v", err)
	}
}

// TestSharedDirectories: in a directory that others may write in, they can
// put something else in the place of a file, also when it belongs to the
// right user. In a sticky one that is so for what is missing and for what
// goes into it, but not for a directory that is there.
func TestSharedDirectories(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directories have no such modes")
	}
	dir := shortDir(t)
	shared, inner := filepath.Join(dir, "shared"), filepath.Join(dir, "shared", "inner")
	link, linked := filepath.Join(dir, "link"), filepath.Join(dir, "linked")
	if err := errors.Join(os.Mkdir(shared, 0o700), os.Mkdir(inner, 0o700), os.Symlink(inner+"/", link),
		os.WriteFile(filepath.Join(shared, "meshi.db"), nil, 0o600), os.Symlink("shared/inner/../meshi.db", linked)); err != nil {
		t.Fatal(err)
	}
	const no, direct, all = 0, 1, 2 // which of the files are refused: none, those right in shared, all that lead through it
	for mode, want := range map[fs.FileMode]int{
		0o700: no, 0o750: no, 0o755: no, 0o770: all, 0o702: all, 0o777: all, 0o770 | fs.ModeSticky: direct, 0o777 | fs.ModeSticky: direct,
	} {
		if err := os.Chmod(shared, mode); err != nil {
			t.Fatal(err)
		}
		for file, from := range map[string]int{
			filepath.Join(shared, "meshi.db"): direct, linked: direct, filepath.Join(shared, "missing", "meshi.db"): direct,
			filepath.Join(inner, "meshi.db"): all, filepath.Join(link, "meshi.db"): all,
		} {
			err := inOtherHands(file, os.Geteuid())
			if refused := want >= from; refused != (err != nil) {
				t.Errorf("%s with the mode %v: %v", file, mode, err)
			} else if text := fmt.Sprintf("%s has the mode %#o, so other users can put another file in its place", shared, mode.Perm()); refused && !strings.HasPrefix(err.Error(), text) {
				t.Errorf("%s with the mode %v: %v, want %s", file, mode, err, text)
			}
		}
	}
}

// TestSignInFirst: the socket takes commands before meshi has read its
// auth.yaml and made the first administrator. A command about users waits
// for that, others do not, and one that has waited too long says so.
func TestSignInFirst(t *testing.T) {
	var ready atomic.Bool
	ran := func(_ context.Context, _ *Env, _ Call, a *Answer) error {
		a.line("ready: %v", ready.Load())
		return nil
	}
	withCommand(t, "test run", ran)
	withCommand(t, "test user", ran)
	find("test user").signIn = true
	s := &Server{Log: logr.Discard(), SignIn: func(*http.Request) error {
		if !ready.Load() {
			return errors.New("not yet")
		}
		return nil
	}}
	database, _ := serve(t, s)
	if r, err := call(t, t.Context(), database, Call{Command: "test run"}); err != nil || r.Output != "ready: false\n" {
		t.Errorf("a command that needs no sign-in: %+v %v", r, err)
	}
	short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if a := s.run(short, Call{Command: "test user"}); !strings.HasPrefix(a.Error, "meshi is still starting, and nobody can sign in yet: try again") || a.Output != "" {
		t.Errorf("a command whose time ends: %+v", a)
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if a := s.run(gone, Call{Command: "test user"}); a.Error != errInterrupted {
		t.Errorf("a command that is interrupted: %+v", a)
	}
	time.AfterFunc(200*time.Millisecond, func() { ready.Store(true) })
	if r, err := call(t, t.Context(), database, Call{Command: "test user"}); err != nil || r.Output != "ready: true\n" {
		t.Errorf("a command that needs the sign-in: %+v %v", r, err)
	}
}

// TestOtherVersion: a command that the running meshi does not know says
// which two versions do not go together.
func TestOtherVersion(t *testing.T) {
	database, _ := serve(t, &Server{Version: "v0.1.0-test", Log: logr.Discard()})
	for _, c := range []struct{ running, want string }{
		{"v0.1.0-test", "the running meshi is v0.1.0-test, and does not know this command of " + version.Version + ": use the program that runs, or start meshi again"},
		{version.Version, "the running meshi is another version than this command, and does not know it: "},
	} {
		if c.running == version.Version { // two builds of one version
			database, _ = serve(t, &Server{Version: version.Version, Log: logr.Discard()})
		}
		r, err := call(t, t.Context(), database, Call{Command: "test gone"})
		if err != nil || !r.Unknown || !strings.HasPrefix(r.Error, c.want) {
			t.Errorf("the answer is %+v %v, want %s", r, err, c.want)
		}
	}
}

// TestKeyOfBackup: while a rotation is under way, the key of a backup is
// in the key file, and will not stay there.
func TestKeyOfBackup(t *testing.T) {
	var a Answer
	err := keyOfBackup("/data/meshi.db.key", &sqlstore.KeyNeed{Used: []string{"0123abcd"}, Behind: []string{"0123abcd"}}, &a)
	if err != nil || !strings.Contains(a.Output, "needs the key 0123abcd. It is in /data/meshi.db.key, and leaves that file soon") || strings.Contains(a.Output, "belongs to the backup") {
		t.Errorf("a backup during a rotation says %q (%v)", a.Output, err)
	}
	a = Answer{}
	if err := keyOfBackup("/data/meshi.db.key", &sqlstore.KeyNeed{}, &a); err != nil || a.Output != "There are no secrets in it, so it needs no key.\n" {
		t.Errorf("a backup without secrets says %q (%v)", a.Output, err)
	}
}

// TestSocketLimits: a request that is too large, that does not come, or
// that this meshi does not understand is refused, and the next one works.
func TestSocketLimits(t *testing.T) {
	withCommand(t, "test run", func(_ context.Context, _ *Env, _ Call, a *Answer) error { a.line("done"); return nil })
	database, stop := serve(t, &Server{Log: logr.Discard()})
	raw := func(text string) reply {
		t.Helper()
		c, err := net.Dial("unix", database+socketSuffix)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		go func() { _, _ = io.WriteString(c, text) }() // which ends with the connection
		var r reply
		if err := json.NewDecoder(c).Decode(&r); err != nil {
			t.Fatalf("no answer to %.40q: %v", text, err)
		}
		return r
	}
	for text, want := range map[string]string{
		`{"protocol":1,"call":{"command":"test run","user":"jane","input":"` + strings.Repeat("A", maxRequest) + `"}}`: "larger than",
		"hello": "another version",
		`{"protocol":2,"call":{"command":"test run","user":"jane"}}`:               "another version",
		`{"protocol":1,"call":{"command":"test run","user":"jane","dryRun":true}}`: "another version",
		`{"protocol":1,"call":{"command":"test gone","user":"jane"}}`:              "another version",
		`{"protocol":1,"call":{"command":"database restore","user":"jane"}}`:       "another version",
	} {
		if r := raw(text); !strings.Contains(r.Error, want) || r.Output != "" || r.Unknown != (want == "another version") {
			t.Errorf("%.60q has the answer %+v, want %q", text, r, want)
		}
	}
	if r := raw(`{"protocol":1,"call":{"command":"test run","user":"jane"}}`); r.Error != "" || r.Output != "done\n" {
		t.Errorf("the answer is %+v", r)
	}
	if testing.Short() {
		return
	}
	// More connections than there is room for, none of which says anything:
	// the next command waits until they have had their time. A stop waits
	// for none of them.
	silent := func(n int) {
		t.Helper()
		for range n {
			c, err := net.Dial("unix", database+socketSuffix)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}
	silent(maxConnections)
	begin := time.Now()
	if r, err := call(t, t.Context(), database, Call{Command: "test run"}); err != nil || r.Output != "done\n" {
		t.Errorf("the answer is %+v %v", r, err)
	}
	if took := time.Since(begin); took > 2*transferTime {
		t.Errorf("that took %v", took)
	}
	silent(3)
	begin = time.Now()
	if stop(); time.Since(begin) > transferTime/2 {
		t.Errorf("the stop took %v", time.Since(begin))
	}
}

// TestSocketStopping: a connection that is taken as meshi stops, and says
// nothing, does not hold up the end either.
func TestSocketStopping(t *testing.T) {
	database := filepath.Join(shortDir(t), "meshi.db")
	l, err := listen(database)
	if err != nil {
		t.Skip("there is no socket: ", err)
	}
	defer func() { _ = l.Close() }()
	s := &Server{Log: logr.Discard(), Env: &Env{Database: database}, allowed: []int{os.Geteuid()}}
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	for i := range 5000 {
		silent, err := net.Dial("unix", database+socketSuffix)
		if err != nil {
			t.Fatal(err)
		}
		c, err := l.AcceptUnix()
		if err != nil {
			t.Fatal(err)
		}
		begin := time.Now()
		s.serve(stopped, c)
		took := time.Since(begin)
		_, _ = c.Close(), silent.Close()
		if took > transferTime/2 {
			t.Fatalf("connection %d took %v", i, took)
		}
	}
}

// TestSocketInterrupted: a command hears of Ctrl-C on the other side. One
// that has changed nothing yet ends, and one that has begun finishes, and
// its answer still arrives. So it does when meshi stops.
func TestSocketInterrupted(t *testing.T) {
	started, goOn := make(chan struct{}, 1), make(chan struct{})
	withCommand(t, "test wait", func(ctx context.Context, _ *Env, c Call, a *Answer) error {
		started <- struct{}{}
		if !c.Yes {
			<-ctx.Done()
			return ctx.Err()
		}
		<-goOn
		a.line("placeholder-password")
		return nil
	})
	database, stop := serve(t, &Server{Log: logr.Discard()})
	type result struct {
		r   *reply
		err error
	}
	begin := func(ctx context.Context, c Call) chan result {
		done := make(chan result, 1)
		go func() {
			r, _, err := send(ctx, database, os.Geteuid(), request{Call: &c})
			done <- result{r, err}
		}()
		<-started
		return done
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := begin(ctx, Call{Command: "test wait"})
	cancel()
	if got := <-done; got.err != nil || got.r.Error != "interrupted before it changed anything" {
		t.Errorf("before a change: %+v %v", got.r, got.err)
	}
	ctx, cancel = context.WithCancel(t.Context())
	done = begin(ctx, Call{Command: "test wait", Yes: true})
	cancel()
	goOn <- struct{}{}
	if got := <-done; got.err != nil || got.r.Output != "placeholder-password\n" {
		t.Errorf("after a change has begun: %+v %v", got.r, got.err)
	}
	done = begin(t.Context(), Call{Command: "test wait", Yes: true})
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	select {
	case <-stopped:
		t.Error("the server ended before its command")
	case <-time.After(100 * time.Millisecond):
	}
	close(goOn)
	if got := <-done; got.err != nil || got.r.Output != "placeholder-password\n" {
		t.Errorf("while meshi stops: %+v %v", got.r, got.err)
	}
	<-stopped
}

// TestSocketPanic: a command that fails in an unexpected way does not take
// meshi with it. Its log has the cause, and neither it nor any other line
// has what the command read or said.
func TestSocketPanic(t *testing.T) {
	withCommand(t, "test run", func(_ context.Context, _ *Env, c Call, a *Answer) error {
		a.line("%s", c.Input)
		if len(c.Args) == 0 && c.Reason == "fail" {
			panic("nothing in the map")
		}
		return nil
	})
	log := &lines{}
	database, _ := serve(t, &Server{Log: log.logger()})
	const secret = "planted-value-4711"
	r, err := call(t, t.Context(), database, Call{Command: "test run", Reason: "fail", Input: []byte(secret)})
	if err != nil || !strings.Contains(r.Error, "its log has the details") || r.Output != "" {
		t.Errorf("the answer is %+v %v", r, err)
	}
	if r, err := call(t, t.Context(), database, Call{Command: "test run", Input: []byte(secret)}); err != nil || r.Output != secret+"\n" {
		t.Errorf("the next answer is %+v %v", r, err)
	}
	text := log.String()
	if !strings.Contains(text, "nothing in the map") || !strings.Contains(text, `"user"="`+userName(os.Geteuid())+`" "command"="test run" "result"="done"`) {
		t.Errorf("the log has %s", text)
	}
	if strings.Contains(text, secret) || bytes.Contains([]byte(text), []byte("cGxhbnRlZC12YWx1ZS00NzEx")) {
		t.Errorf("the log has the value: %s", text)
	}
}
