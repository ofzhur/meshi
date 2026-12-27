// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

// machine is opts as another machine has them: with a key file of its own, which
// is not there yet.
func machine(t *testing.T, opts Options) Options {
	t.Helper()
	opts.KeyFile = filepath.Join(t.TempDir(), "meshi.key")
	return opts
}

// copyKeys brings the key file of one machine to another.
func copyKeys(t *testing.T, from, to Options) {
	t.Helper()
	putKeys(t, to, readText(t, from.KeyFile))
}

// putKeys gives opts another key file, whole at one moment: a meshi that runs
// may read it at any time, and the log would have a half one.
func putKeys(t *testing.T, opts Options, text string) {
	t.Helper()
	must(t, os.WriteFile(opts.KeyFile+".new", []byte(text), 0o600))
	must(t, os.Rename(opts.KeyFile+".new", opts.KeyFile))
}

// keyIDs are the ids of the keys in the key file of opts.
func keyIDs(t *testing.T, opts Options) []string {
	t.Helper()
	lines, err := readKeyLines(opts.KeyFile)
	must(t, err)
	return lines.keys().ids()
}

// keysOf are seal_key and next_key.
func keysOf(t *testing.T, opts Options) (seals, next string) {
	t.Helper()
	must(t, elsewhere(t, opts).QueryRowContext(t.Context(), `SELECT seal_key, next_key FROM meta`).Scan(&seals, &next))
	return seals, next
}

// sealers are the ids of the keys that the Secrets are sealed with, each with
// the number of them.
func sealers(t *testing.T, opts Options) string {
	t.Helper()
	return query(t, databaseOf(opts.Postgres),
		`SELECT coalesce(string_agg(id || ':' || n, ' ' ORDER BY id), '') FROM (SELECT `+postgresKeyID+` AS id, count(*) AS n FROM objects WHERE sealed IS NOT NULL GROUP BY 1) s`)
}

func noFile(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Stat(name); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("there is a file %s (%v)", name, err)
	}
}

// TestPostgresFirstStarts: of many first starts at once, on machines of their
// own, one makes the tables and the key. The others say which key they need, and
// make none. With a copy of the file they open.
func TestPostgresFirstStarts(t *testing.T) {
	opts := postgresOptions(t)
	var starts sync.WaitGroup
	machines := make([]Options, 6)
	refusals := make([]string, len(machines))
	for i := range machines {
		machines[i] = machine(t, opts)
		starts.Go(func() {
			s, err := Open(t.Context(), machines[i])
			if err != nil {
				refusals[i] = err.Error()
				return
			}
			if err := newClient(t, s).Create(t.Context(), newSecret("first", planted)); err != nil {
				t.Errorf("start %d: %v", i, err)
			}
			closeTest(t, s)
		})
	}
	starts.Wait()
	first := slices.Index(refusals, "")
	if first < 0 {
		t.Fatalf("none has started: %q", refusals)
	}
	seals, next := keysOf(t, opts)
	if got := keyIDs(t, machines[first]); !slices.Equal(got, []string{seals}) || next != "" {
		t.Fatalf("the database seals with %s, the next key is %q, and the file has %v", seals, next, got)
	}
	for i, text := range refusals {
		if i == first {
			continue
		}
		wantText(t, text, "the database has secrets under the key "+seals, "the key file "+machines[i].KeyFile+" does not exist: "+adviceKeyFile)
		noFile(t, machines[i].KeyFile)
		copyKeys(t, machines[first], machines[i])
		s := openTest(t, machines[i])
		var got corev1.Secret
		must(t, newClient(t, s).Get(t.Context(), client.ObjectKeyFromObject(newSecret("first", "")), &got))
		if string(got.Data["password"]) != planted {
			t.Errorf("start %d reads another secret", i)
		}
	}
}

// TestPostgresFirstStartBreaks: when the first start does not hear whether its
// tables are stored, or they are not, it ends with one key all the same.
func TestPostgresFirstStartBreaks(t *testing.T) {
	shorter(t, &updatePause, 10*time.Millisecond)
	for what, f := range map[string]fault{"not stored": cut, "stored without an answer": swallow} {
		t.Run(what, func(t *testing.T) {
			direct := postgresOptions(t)
			opts, p := throughProxy(t, direct)
			var broken atomic.Bool
			p.script(func(message string) fault {
				if commits(message) && broken.CompareAndSwap(false, true) {
					return f
				}
				return deliver
			})
			s := openTest(t, opts)
			if !broken.Load() {
				t.Fatal("nothing broke: this test tests nothing")
			}
			seals, _ := keysOf(t, direct)
			if got := keyIDs(t, opts); !slices.Equal(got, []string{seals}) {
				t.Errorf("the database seals with %s, and the file has %v", seals, got)
			}
			must(t, newClient(t, s).Create(t.Context(), newSecret("x", planted)))
		})
	}
}

// TestPostgresKeyFile: a key file that is there before the tables is used, and
// stays as it is. A database that has a key needs just that one, also while
// nothing is sealed with it.
func TestPostgresKeyFile(t *testing.T) {
	log := &logLines{}
	opts := postgresOptions(t)
	opts.Log = log.logger()
	brought := "# from the configuration\n" + base64Key(t) + "\n" + base64Key(t) + "\n"
	must(t, os.WriteFile(opts.KeyFile, []byte(brought), 0o600))
	closeTest(t, openTest(t, opts))
	ids := keyIDs(t, opts)
	if seals, _ := keysOf(t, opts); seals != ids[0] {
		t.Errorf("the database seals with %s, want the first key of the file, %s", seals, ids[0])
	}
	if readText(t, opts.KeyFile) != brought || strings.Contains(log.String(), "made a new key") {
		t.Error("the key file is another one now")
	}

	none, other := machine(t, opts), machine(t, opts)
	wantText(t, refused(t, none), "under the key "+ids[0]+", and the key file "+none.KeyFile+" does not exist")
	noFile(t, none.KeyFile)
	must(t, os.WriteFile(other.KeyFile, []byte(base64Key(t)+"\n"), 0o600))
	wantText(t, refused(t, other), "under the key "+ids[0]+", which is not in the key file "+other.KeyFile+": add the line of that key", "keep the lines that are there")
	must(t, os.WriteFile(other.KeyFile, []byte("no key\n"), 0o600))
	wantText(t, refused(t, other), "the database's key file: "+other.KeyFile+", line 1: not a key in base64")
	unnamed := opts
	unnamed.KeyFile = ""
	wantText(t, refused(t, unnamed), "needs a key file", ids[0])

	// The order in the file says nothing any more.
	turned := strings.Split(brought, "\n")
	must(t, os.WriteFile(other.KeyFile, []byte(turned[2]+"\n"+turned[1]+"\n"), 0o600))
	must(t, newClient(t, openTest(t, other)).Create(t.Context(), newSecret("x", planted)))
	if got := sealers(t, opts); got != ids[0]+":1" {
		t.Errorf("the secrets are sealed with %s, want %s", got, ids[0])
	}
}

// TestPostgresNoKeyFile: without a key file nothing is made.
func TestPostgresNoKeyFile(t *testing.T) {
	opts := postgresOptions(t)
	opts.KeyFile = ""
	wantText(t, refused(t, opts), "the database needs a key file for its secrets")
	opts = machine(t, opts)
	right := opts.KeyFile
	opts.KeyFile = filepath.Join(filepath.Dir(right), "nowhere", "meshi.key")
	wantText(t, refused(t, opts), "does not exist: make it, or name a file in another one")
	if n := query(t, databaseOf(opts.Postgres), `SELECT count(*)::text FROM pg_tables WHERE schemaname = 'public'`); n != "0" {
		t.Errorf("the refused starts have made %s tables", n)
	}
	opts.KeyFile = right
	openTest(t, opts)
}

// readsAll reads all Secrets with c, one by one and as a list, until stop is
// closed, and returns the first error.
func readsAll(c client.Client, names []string, stop <-chan struct{}) error {
	for n := 0; ; n++ {
		select {
		case <-stop:
			if n == 0 {
				return errors.New("nothing was read: this test tests nothing")
			}
			return nil
		default:
		}
		for _, name := range names {
			got := newSecret(name, "")
			if err := c.Get(context.Background(), client.ObjectKeyFromObject(got), got); err != nil {
				return err
			}
			if !strings.HasPrefix(string(got.Data["password"]), planted) {
				return fmt.Errorf("the secret %s has other data", name)
			}
		}
		var list corev1.SecretList
		if err := c.List(context.Background(), &list, client.InNamespace(testNamespace)); err != nil {
			return err
		}
	}
}

// writesOn changes the Secret name with c until stop is closed.
func writesOn(c client.Client, name string, stop <-chan struct{}) error {
	for n := 0; ; n++ {
		select {
		case <-stop:
			return nil
		default:
		}
		o := newSecret(name, "")
		if err := c.Get(context.Background(), client.ObjectKeyFromObject(o), o); err != nil {
			return err
		}
		o.Data["password"] = fmt.Appendf(nil, "%s-%d", planted, n)
		if err := c.Update(context.Background(), o); err != nil && !strings.Contains(err.Error(), "the object has been modified") {
			return err
		}
	}
}

// TestPostgresRotation is a whole change of the key, with writers and readers on
// two machines beside it: every one of them can read and write every Secret all
// the time, and the new key seals only when both have it.
func TestPostgresRotation(t *testing.T) {
	shorter(t, &lookInterval, 50*time.Millisecond)
	log := &logLines{}
	here := postgresOptions(t)
	here.Log = log.logger()
	one := openTest(t, here)
	there := machine(t, here)
	copyKeys(t, here, there)
	other := openTest(t, there)
	c, d := newClient(t, one), newClient(t, other)
	var names []string
	for i := range 2*resealAtOnce + 20 {
		names = append(names, fmt.Sprintf("secret-%03d", i))
		must(t, c.Create(t.Context(), newSecret(names[i], planted)))
	}
	empty := newSecret("empty", "")
	empty.Data = nil
	must(t, c.Create(t.Context(), empty))
	revision := query(t, databaseOf(here.Postgres), `SELECT rev::text FROM objects WHERE name = 'secret-100'`)
	old, _ := keysOf(t, here)

	stop := make(chan struct{})
	failed := make(chan error, 5)
	go func() { failed <- readsAll(c, names, stop) }()
	go func() { failed <- readsAll(d, names, stop) }()
	go func() { failed <- writesOn(c, names[0], stop) }()
	go func() { failed <- writesOn(d, names[0], stop) }()
	go func() { failed <- writesOn(d, names[len(names)-1], stop) }()

	_, err := one.SwitchKey(t.Context())
	wantText(t, fmt.Sprint(err), "there is no new key yet", old)
	added, err := one.AddKey(t.Context())
	must(t, err)
	if got := keyIDs(t, here); !slices.Equal(got, []string{old, added.New}) || added.KeyFile != here.KeyFile {
		t.Errorf("after AddKey the file has %v: %+v", got, added)
	}
	if seals, next := keysOf(t, here); seals != old || next != added.New {
		t.Errorf("after AddKey the database seals with %s, and the next key is %q", seals, next)
	}
	// Once more: it is the same key.
	if again, err := one.AddKey(t.Context()); err != nil || again.New != added.New || len(keyIDs(t, here)) != 2 {
		t.Errorf("a second AddKey: %+v %v", again, err)
	}
	host, err := os.Hostname()
	must(t, err)
	// The other machine lacks the key, here and there.
	eventually(t, "this meshi shows its new key", func() bool { return strings.Contains(one.db.(*postgresDialect).session.String(), added.New) })
	_, err = one.SwitchKey(t.Context())
	wantText(t, fmt.Sprint(err), "the new key "+added.New+" cannot seal yet", nameWord(host), here.KeyFile)
	_, err = other.SwitchKey(t.Context())
	wantText(t, fmt.Sprint(err), "the key file "+there.KeyFile+" lacks the new key "+added.New)
	_, err = other.AddKey(t.Context())
	wantText(t, fmt.Sprint(err), "a change of the key has begun already", nameWord(host), added.New, "Copy the file from there")
	if got := sealers(t, here); !strings.HasPrefix(got, old+":") || strings.Contains(got, " ") {
		t.Errorf("before the change the secrets are sealed with %s", got)
	}

	copyKeys(t, here, there)
	var done *Rotation
	eventually(t, "the other machine has the key", func() bool {
		done, err = one.SwitchKey(t.Context())
		if err != nil && !strings.Contains(err.Error(), "cannot seal yet") {
			t.Fatal(err)
		}
		return err == nil
	})
	if done.New != added.New || !slices.Equal(done.Unneeded, []string{old}) || len(done.Removed) != 0 || done.KeyFile != here.KeyFile {
		t.Errorf("%+v", done)
	}
	// The writers may have sealed theirs with the new key themselves.
	if n := len(names); done.Resealed > n || done.Resealed < n-2 {
		t.Errorf("%d secrets were sealed again, of %d", done.Resealed, n)
	}
	close(stop)
	for range cap(failed) {
		if err := <-failed; err != nil {
			t.Error(err)
		}
	}
	if got, want := sealers(t, here), fmt.Sprintf("%s:%d", added.New, len(names)); got != want {
		t.Errorf("the secrets are sealed with %s, want %s", got, want)
	}
	if seals, next := keysOf(t, here); seals != added.New || next != "" {
		t.Errorf("the database seals with %s, and the next key is %q", seals, next)
	}
	if now := query(t, databaseOf(here.Postgres), `SELECT rev::text FROM objects WHERE name = 'secret-100'`); now != revision {
		t.Error("sealing again gave the object a new revision")
	}
	if got := keyIDs(t, here); !slices.Equal(got, []string{old, added.New}) {
		t.Errorf("SwitchKey has changed the key file: %v", got)
	}

	// The old one leaves the files, and both start without it.
	lines, err := readKeyLines(here.KeyFile)
	must(t, err)
	for _, opts := range []Options{here, there} {
		putKeys(t, opts, lines[len(lines)-1].text+"\n")
	}
	eventually(t, "the old key is gone from both names", func() bool {
		return !strings.Contains(one.db.(*postgresDialect).session.String()+other.db.(*postgresDialect).session.String(), old)
	})
	closeTest(t, one)
	closeTest(t, other)
	if text := log.String(); strings.Contains(text, "lacks a key") || strings.Contains(text, "cannot be used") {
		t.Errorf("the log says that a key was missing:\n%s", text)
	}
	stop = make(chan struct{})
	close(stop)
	for _, opts := range []Options{here, there} {
		c := newClient(t, openTest(t, opts))
		for _, name := range names {
			got := newSecret(name, "")
			must(t, c.Get(t.Context(), client.ObjectKeyFromObject(got), got))
			if !strings.HasPrefix(string(got.Data["password"]), planted) {
				t.Errorf("the secret %s has other data", name)
			}
		}
	}
}

// TestPostgresRotationCut: a change of the key that breaks off, with whichever of
// its COMMITs, leaves nothing that somebody could not read. No other change
// begins before it is finished, and the next SwitchKey does that, on any machine,
// and says which keys nothing needs any more.
func TestPostgresRotationCut(t *testing.T) {
	shorter(t, &askLimit, 500*time.Millisecond)
	shorter(t, &repeatPause, 10*time.Millisecond)
	for what, c := range map[string]struct {
		secrets int
		// end is the COMMIT that breaks, after that of the switch itself, and
		// done is how many Secrets have the new key then.
		end, done int
	}{
		"in the middle":       {secrets: 2*resealAtOnce + 50, end: 2, done: resealAtOnce},
		"in the last portion": {secrets: resealAtOnce + 10, end: 2, done: resealAtOnce},
		"without a Secret":    {end: 1},
	} {
		t.Run(what, func(t *testing.T) {
			direct := postgresOptions(t)
			opts, p := throughProxy(t, direct)
			s := openSettled(t, opts, direct)
			for i := range c.secrets {
				must(t, newClient(t, s).Create(t.Context(), newSecret(fmt.Sprintf("secret-%03d", i), planted)))
			}
			old, _ := keysOf(t, direct)
			added, err := s.AddKey(t.Context())
			must(t, err)

			var ends atomic.Int32
			p.script(func(message string) fault {
				if commits(message) && int(ends.Add(1)) == 1+c.end {
					p.closed.Store(true)
					return cut
				}
				return deliver
			})
			_, err = s.SwitchKey(t.Context())
			wantText(t, fmt.Sprint(err), "the database seals with the key "+added.New+" now", fmt.Sprintf("%d secrets are sealed with it again, but not all", c.done))
			if got, want := sealedCounts(t, direct, old, added.New), [2]int{c.secrets - c.done, c.done}; got != want {
				t.Errorf("sealed with the old and the new key are %v, want %v", got, want)
			}
			p.script(nil)
			p.away(false)
			eventually(t, "the database is back", func() bool { return s.Ping(t.Context()) == nil })

			// Another machine sees all of it, and a second change has to wait.
			there := machine(t, direct)
			copyKeys(t, opts, there)
			var list corev1.SecretList
			other := openTest(t, there)
			must(t, newClient(t, other).List(t.Context(), &list, client.InNamespace(testNamespace)))
			for _, o := range list.Items {
				if string(o.Data["password"]) != planted {
					t.Errorf("the secret %s has other data", o.Name)
				}
			}
			if len(list.Items) != c.secrets {
				t.Errorf("%d secrets, want %d", len(list.Items), c.secrets)
			}
			_, err = s.AddKey(t.Context())
			wantText(t, fmt.Sprint(err), "the last change of the key is not finished: the key "+added.New+" seals", "Do the second step of that change once more")
			if strings.Contains(fmt.Sprint(err), old) != (c.secrets > 0) {
				t.Errorf("the key %s has %d secrets: %v", old, c.secrets-c.done, err)
			}

			// It can go on anywhere.
			done, err := other.SwitchKey(t.Context())
			must(t, err)
			if done.New != added.New || done.Resealed != c.secrets-c.done || !slices.Equal(done.Unneeded, []string{old}) {
				t.Errorf("%+v", done)
			}
			if got, want := sealedCounts(t, direct, old, added.New), [2]int{0, c.secrets}; got != want {
				t.Errorf("sealed with the old and the new key are %v, want %v", got, want)
			}
			if seals, next := keysOf(t, direct); seals != added.New || next != "" {
				t.Errorf("the database seals with %s, and the next key is %q", seals, next)
			}
			if _, err := s.AddKey(t.Context()); err != nil {
				t.Errorf("the next change: %v", err)
			}
		})
	}
}

// TestPostgresRotationEndsLate: two people do the second step at once, and one of
// them has added the next key already when the other's comes to its end.
func TestPostgresRotationEndsLate(t *testing.T) {
	opts := postgresOptions(t)
	s := openTest(t, opts)
	old, _ := keysOf(t, opts)
	for range 2 {
		_, err := s.AddKey(t.Context())
		must(t, err)
		if seals, _ := keysOf(t, opts); seals == old {
			_, err = s.SwitchKey(t.Context())
			must(t, err)
		}
	}
	seals, next := keysOf(t, opts)
	var unneeded []string
	must(t, s.writeWhole(t.Context(), false, func(tx *writeTx) (err error) {
		unneeded, err = tx.endSwitch(t.Context())
		return err
	}))
	if !slices.Equal(unneeded, []string{old}) {
		t.Errorf("nothing needs the keys %v, it says; the old one is %s, and the next one %s", unneeded, old, next)
	}
	if s, n := keysOf(t, opts); s != seals || n != next || next == "" {
		t.Errorf("the database seals with %s, and the next key is %q; before that %s and %q", s, n, seals, next)
	}
}

// TestPostgresRotationTakenBack: when the database goes back to an older state
// beside a change of the key, nobody hears that the new key seals.
func TestPostgresRotationTakenBack(t *testing.T) {
	opts := postgresOptions(t)
	s := openTest(t, opts)
	c := newClient(t, s)
	const secrets = resealAtOnce + 1
	for i := range secrets {
		must(t, c.Create(t.Context(), newSecret(fmt.Sprintf("secret-%03d", i), planted)))
	}
	old, _ := keysOf(t, opts)
	added, err := s.AddKey(t.Context())
	must(t, err)
	// It goes back with the first portion.
	db := elsewhere(t, opts)
	for _, stmt := range []string{
		`CREATE FUNCTION back() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN UPDATE meta SET seal_key = '` + old + `', next_key = '` + added.New + `'; RETURN NULL; END $$`,
		`CREATE TRIGGER back AFTER UPDATE ON objects FOR EACH ROW EXECUTE FUNCTION back()`,
	} {
		_, err := db.ExecContext(t.Context(), stmt)
		must(t, err)
	}
	_, err = s.SwitchKey(t.Context())
	wantText(t, fmt.Sprint(err), "was changed to the key "+added.New+", and seals with the key "+old+" now", "try again")
	_, err = db.ExecContext(t.Context(), `DROP TRIGGER back ON objects`)
	must(t, err)
	done, err := s.SwitchKey(t.Context())
	must(t, err)
	if done.New != added.New || !slices.Equal(done.Unneeded, []string{old}) {
		t.Errorf("%+v", done)
	}
	if got, want := sealers(t, opts), fmt.Sprintf("%s:%d", added.New, secrets); got != want {
		t.Errorf("sealed with %s, want %s", got, want)
	}
}

// TestPostgresSwitchKeyAfterRestart: when the server was started again, or
// another one has taken over, a meshi that runs has no session for a moment.
// SwitchKey does not take that for nobody, and says when to try again.
func TestPostgresSwitchKeyAfterRestart(t *testing.T) {
	for what, failover := range map[string]bool{"the server starts again": false, "a standby takes over": true} {
		t.Run(what, func(t *testing.T) {
			shorter(t, &returnTime, returnTime) // as it is, and put back at the end
			server := startServer(t)
			direct := server.options()
			here, p := throughProxy(t, direct)
			s := openSettled(t, here, direct)
			must(t, newClient(t, s).Create(t.Context(), newSecret("a", planted)))
			there, q := throughProxy(t, machine(t, direct))
			copyKeys(t, here, there)
			other := openTest(t, there)
			old, _ := keysOf(t, direct)
			added, err := s.AddKey(t.Context())
			must(t, err)

			now := direct
			q.away(true) // it comes back a little later than this one
			if failover {
				standby := server.standby()
				server.follows(standby)
				must(t, server.Stop(true))
				standby.takesOver()
				now = direct.on(standby)
				p.lead(now)
				q.lead(now)
			} else {
				must(t, server.Stop(false))
				must(t, server.Start())
			}
			// Until it is there again, SwitchKey says that.
			eventually(t, "SwitchKey has an answer", func() bool {
				_, err = s.SwitchKey(t.Context())
				return !inprocess.IsFailure(s.db.failure(err)) || err == nil || strings.Contains(err.Error(), "cannot seal yet")
			})
			wantText(t, fmt.Sprint(err), "the new key "+added.New+" cannot seal yet", "may not be connected again yet. Try again in ")
			if seals, next := keysOf(t, now); seals != old || next != added.New {
				t.Fatalf("the database seals with %s, and the next key is %q", seals, next)
			}
			q.away(false)
			eventually(t, "the other machine is back", func() bool { return other.Ping(t.Context()) == nil })

			returnTime = 0
			_, err = s.SwitchKey(t.Context())
			wantText(t, fmt.Sprint(err), "not every meshi that is connected to the database has it")
			copyKeys(t, here, there)
			eventually(t, "the other machine has the key", func() bool {
				_, err = s.SwitchKey(t.Context())
				return err == nil
			})
			must(t, newClient(t, other).Get(t.Context(), client.ObjectKeyFromObject(newSecret("a", "")), newSecret("a", "")))
		})
	}
}

// sealedCounts are how many Secrets are sealed with each of two keys.
func sealedCounts(t *testing.T, opts Options, a, b string) (n [2]int) {
	t.Helper()
	must(t, elsewhere(t, opts).QueryRowContext(t.Context(), `SELECT count(CASE WHEN `+postgresKeyID+` = $1 THEN 1 END), count(CASE WHEN `+postgresKeyID+` = $2 THEN 1 END)
		FROM objects WHERE sealed IS NOT NULL`, a, b).Scan(&n[0], &n[1]))
	return n
}

// TestPostgresAddKeyCut: when AddKey breaks off after it has written the file,
// its key is one that nothing uses, and the next one adds another.
func TestPostgresAddKeyCut(t *testing.T) {
	shorter(t, &askLimit, 500*time.Millisecond)
	shorter(t, &repeatPause, 10*time.Millisecond)
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	s := openSettled(t, opts, direct)
	must(t, newClient(t, s).Create(t.Context(), newSecret("x", planted)))
	old, _ := keysOf(t, direct)
	p.script(func(message string) fault {
		if commits(message) {
			p.closed.Store(true)
			return cut
		}
		return deliver
	})
	_, err := s.AddKey(t.Context())
	wantText(t, fmt.Sprint(err), "adding a new key to the key file "+opts.KeyFile)
	left := keyIDs(t, opts)
	if _, next := keysOf(t, direct); next != "" || len(left) != 2 {
		t.Fatalf("the next key is %q, and the file has %v", next, left)
	}
	p.script(nil)
	p.away(false)
	eventually(t, "the database is back", func() bool { return s.Ping(t.Context()) == nil })

	added, err := s.AddKey(t.Context())
	must(t, err)
	if got := keyIDs(t, opts); !slices.Equal(got, append(left, added.New)) {
		t.Errorf("the file has %v", got)
	}
	done, err := s.SwitchKey(t.Context())
	must(t, err)
	if !slices.Equal(done.Unneeded, []string{old, left[1]}) || done.Resealed != 1 {
		t.Errorf("%+v", done)
	}
}

// TestPostgresKeyLost: a new key that is on no machine any more is replaced by
// another one, as long as nothing is sealed with it. And neither half goes on
// with a key file that lacks what the database needs.
func TestPostgresKeyLost(t *testing.T) {
	log := &logLines{}
	opts := postgresOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	before := readText(t, opts.KeyFile)
	first, err := s.AddKey(t.Context())
	must(t, err)
	must(t, os.WriteFile(opts.KeyFile, []byte(before), 0o600))
	second, err := s.AddKey(t.Context())
	must(t, err)
	if _, next := keysOf(t, opts); next != second.New || second.New == first.New {
		t.Errorf("the next key is %s, after %s and %s", next, first.New, second.New)
	}
	wantText(t, log.String(), "the change begins again")

	must(t, os.WriteFile(opts.KeyFile, []byte(base64Key(t)+"\n"), 0o600))
	seals, _ := keysOf(t, opts)
	_, err = s.AddKey(t.Context())
	wantText(t, fmt.Sprint(err), "sealed with the key "+seals+", which is not in the key file")
	_, err = s.SwitchKey(t.Context())
	wantText(t, fmt.Sprint(err), "sealed with the key "+seals+", which is not in the key file")
	must(t, os.Remove(opts.KeyFile))
	_, err = s.AddKey(t.Context())
	wantText(t, fmt.Sprint(err), "no such file")
	if now, next := keysOf(t, opts); now != seals || next != second.New {
		t.Errorf("the database seals with %s, and the next key is %s", now, next)
	}
	_, err = s.RotateKey(t.Context())
	wantText(t, fmt.Sprint(err), "changes in two steps")
}

// TestPostgresUnknownKey: a meshi that was cut off while the key changed cannot
// read what the new one has sealed. It says so once, answers 503 for that, and
// goes on when the file is there.
func TestPostgresUnknownKey(t *testing.T) {
	shorter(t, &lookInterval, 50*time.Millisecond)
	shorter(t, &lookAlone, 50*time.Millisecond)
	direct := postgresOptions(t)
	s := openTest(t, direct)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), newSecret("a", planted)))
	must(t, c.Create(t.Context(), newHost("robot-main-1")))

	log := &logLines{}
	through, p := throughProxy(t, machine(t, direct))
	through.Log = log.logger()
	copyKeys(t, direct, through)
	other := openSettled(t, through, direct)
	d := newClient(t, other)
	secrets, err := d.Watch(t.Context(), &corev1.SecretList{}, &client.ListOptions{Raw: listOptionsAt(newestText(t, direct))})
	must(t, err)
	defer secrets.Stop()
	p.away(true)
	eventually(t, "the sessions have ended", func() bool {
		return query(t, databaseOf(direct.Postgres), `SELECT count(*)::text FROM pg_stat_activity WHERE datname = current_database() AND application_name LIKE 'meshi `+other.db.(*postgresDialect).session.process+`.%'`) == "0"
	})
	added, err := s.AddKey(t.Context())
	must(t, err)
	_, err = s.SwitchKey(t.Context())
	must(t, err)
	must(t, c.Create(t.Context(), newSecret("b", planted+"-b")))
	p.away(false)
	robot := newHost("robot-main-1")
	eventually(t, "the database is back", func() bool { return d.Get(t.Context(), client.ObjectKeyFromObject(robot), robot) == nil })
	// Nobody should send people here, who would hear only 503 for what needs a
	// Secret.
	wantText(t, fmt.Sprint(other.Ping(t.Context())), "the key "+added.New+" is not in the key file "+through.KeyFile)
	wantText(t, log.String(), "the key file of this meshi lacks the key that seals the secrets in the database; meshi is not ready until it is there")

	wantAwaited := func(what string, err error) {
		t.Helper()
		if !inprocess.IsFailure(err) || !inprocess.IsUnreadable(err) || inprocess.IsUnknown(err) || !strings.Contains(fmt.Sprint(err), "the key of a secret has not reached this meshi yet") {
			t.Errorf("%s: %v", what, err)
		}
	}
	for range 20 {
		wantAwaited("reading", d.Get(t.Context(), client.ObjectKeyFromObject(newSecret("a", "")), newSecret("a", "")))
	}
	wantAwaited("a list", d.List(t.Context(), &corev1.SecretList{}))
	wantAwaited("writing", d.Create(t.Context(), newSecret("c", planted)))
	must(t, d.Get(t.Context(), client.ObjectKeyFromObject(newHost("robot-main-1")), newHost("robot-main-1")))
	must(t, d.Create(t.Context(), newHost("robot-main-2")))
	if text := log.String(); strings.Count(text, "the key file lacks a key") != 1 || !strings.Contains(text, added.New) || strings.Contains(text, "the database failed") {
		t.Errorf("the log:\n%s", text)
	}

	// The copy arrives in two halves.
	whole := readText(t, direct.KeyFile)
	must(t, os.WriteFile(through.KeyFile, []byte(whole[:len(whole)-10]), 0o600))
	wantAwaited("half a file", d.Get(t.Context(), client.ObjectKeyFromObject(newSecret("a", "")), newSecret("a", "")))
	time.Sleep(4 * lookInterval)
	copyKeys(t, direct, through)
	got := newSecret("b", "")
	must(t, d.Get(t.Context(), client.ObjectKeyFromObject(got), got)) // at once, without a look
	if string(got.Data["password"]) != planted+"-b" {
		t.Error("the secret has other data")
	}
	must(t, d.Create(t.Context(), newSecret("c", planted)))
	must(t, other.Ping(t.Context()))
	wantEvents(t, secrets, "ADDED b", "ADDED c")
	text := log.String()
	for _, line := range []string{"the key file lacks a key", "keep the lines that are there", "the key file of the database cannot be used", "the key file of the database can be used again", "the key file has the key of the database now"} {
		if strings.Count(text, line) != 1 {
			t.Errorf("the log says %d times %q", strings.Count(text, line), line)
		}
	}
	checkNotPlanted(t, "the log", text)
	if strings.Contains(text, whole[strings.Index(whole, "\n")+1:][:20]) {
		t.Error("the log has a part of a key")
	}
}

// TestPostgresKeyFileGone: who takes the key file away, or a needed key out of
// it, hears of it, and meshi goes on.
func TestPostgresKeyFileGone(t *testing.T) {
	shorter(t, &lookInterval, 20*time.Millisecond)
	log := &logLines{}
	opts := postgresOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), newSecret("a", planted)))
	right := readText(t, opts.KeyFile)
	must(t, os.Remove(opts.KeyFile))
	eventually(t, "the log has it", func() bool { return strings.Contains(log.String(), "the key file of the database cannot be used") })
	must(t, c.Get(t.Context(), client.ObjectKeyFromObject(newSecret("a", "")), newSecret("a", "")))
	putKeys(t, opts, base64Key(t)+"\n")
	eventually(t, "the log has the key", func() bool { return strings.Contains(log.String(), "it cannot start again") })
	must(t, c.Create(t.Context(), newSecret("b", planted)))
	putKeys(t, opts, right)
	eventually(t, "all is well again", func() bool { return strings.Contains(log.String(), "the key file has the key of the database now") })
	time.Sleep(5 * lookInterval)
	if text := log.String(); strings.Count(text, "cannot be used") != 1 || strings.Count(text, "cannot start again") != 1 {
		t.Errorf("the log:\n%s", text)
	}
}

// TestKeyFileInPlace: a key file that somebody has written over in its place is
// read again, also when it is as long as before.
func TestKeyFileInPlace(t *testing.T) {
	r := &keyring{file: filepath.Join(t.TempDir(), "database.key"), shared: true}
	var before string
	for i := range 3 {
		must(t, os.WriteFile(r.file, []byte(base64Key(t)+"\n"), 0o600))
		at := time.Now().Add(time.Duration(i) * time.Second)
		must(t, os.Chtimes(r.file, at, at))
		r.refresh(false)
		if now := strings.Join(r.ids(), " "); len(now) != keyIDSize || now == before {
			t.Fatalf("the keys are %q, and were %q", now, before)
		} else {
			before = now
		}
	}
	if n := len(*r.Load()); n != 3 {
		t.Errorf("meshi has %d keys, want all 3 that it has read", n)
	}
}

// TestPostgresStartBesideSwitch: a meshi that starts while the key changes is
// either seen, and then nothing changes without it, or it needs the new key.
func TestPostgresStartBesideSwitch(t *testing.T) {
	here := postgresOptions(t)
	s := openTest(t, here)
	added, err := s.AddKey(t.Context())
	must(t, err)
	there := machine(t, here)
	lines, err := readKeyLines(here.KeyFile)
	must(t, err)
	must(t, os.WriteFile(there.KeyFile, []byte(keyLines{lines[1]}.String()), 0o600)) // with the old key only

	// It has read which key it needs, and has not said yet which ones it has.
	db := elsewhere(t, here)
	_, err = db.ExecContext(t.Context(), `SET application_name = 'meshi aaaaa.0 - web9 v0.1.0'`)
	must(t, err)
	tx, err := db.BeginTx(t.Context(), nil)
	must(t, err)
	_, err = tx.ExecContext(t.Context(), `SELECT pg_advisory_xact_lock_shared($1)`, int64(keysLock))
	must(t, err)
	switched := make(chan error, 1)
	go func() {
		_, err := s.SwitchKey(context.WithoutCancel(t.Context()))
		switched <- err
	}()
	eventually(t, "the change waits for it", func() bool { return waitsForLock(t, here) })
	must(t, tx.Rollback())
	wantText(t, fmt.Sprint(<-switched), "cannot seal yet", "web9 (")
	_, err = db.ExecContext(t.Context(), `RESET application_name`)
	must(t, err)

	// The change is under way when it begins to read.
	tx, err = db.BeginTx(t.Context(), nil)
	must(t, err)
	_, err = tx.ExecContext(t.Context(), `SELECT pg_advisory_xact_lock($1)`, int64(keysLock))
	must(t, err)
	started := make(chan error, 1)
	go func() {
		s, err := Open(context.WithoutCancel(t.Context()), there)
		if err == nil {
			err = errors.Join(errors.New("it has started"), s.Close())
		}
		started <- err
	}()
	eventually(t, "the start waits for it", func() bool { return waitsForLock(t, here) })
	_, err = tx.ExecContext(t.Context(), `UPDATE meta SET seal_key = next_key`)
	must(t, err)
	must(t, tx.Commit())
	wantText(t, fmt.Sprint(<-started), "under the key "+added.New+", which is not in the key file")
}

// TestSessionName: the name of the sessions fits, begins with meshi, and says
// what SwitchKey asks for.
func TestSessionName(t *testing.T) {
	n := newSessionName("v0.1.0-rc.5")
	n.host = "web-1.example.com"
	if len(n.process) != 5 {
		t.Errorf("the process is %q", n.process)
	}
	want := func(keys string, changes int) {
		t.Helper()
		text := fmt.Sprintf("meshi %s.%d %s web-1.example.com v0.1.0-rc.5", n.process, changes, keys)
		if got := n.String(); got != text[:min(63, len(text))] {
			t.Errorf("%q, want %q", got, text)
		}
	}
	want("-", 0)
	n.set([]string{"aaaaaaaa"}, "aaaaaaaa", "")
	want("aaaaaaaa", 1)
	n.set([]string{"aaaaaaaa"}, "aaaaaaaa", "bbbbbbbb") // it is not there yet
	want("aaaaaaaa", 1)
	n.set([]string{"cccccccc", "dddddddd", "aaaaaaaa", "bbbbbbbb"}, "aaaaaaaa", "bbbbbbbb")
	want("aaaaaaaa,bbbbbbbb+2", 2)
	n.set([]string{"cccccccc"}, "aaaaaaaa", "")
	want("cccccccc", 3)
	n.host, n.release = nameWord("a host\n'; DROP"), nameWord(strings.Repeat("x", 100))
	if got := n.String(); len(got) != 63 || !strings.HasPrefix(got, "meshi "+n.process+".3 cccccccc a_host____DROP xxx") {
		t.Errorf("%q", got)
	}
	if got := nameWord(""); got != "unknown" {
		t.Errorf("no host is %q", got)
	}
}

// TestPostgresReplicas: each other process counts once, with the newest of its
// names.
func TestPostgresReplicas(t *testing.T) {
	opts := postgresOptions(t)
	d := openDialect(t, opts, opts.Log)
	for _, name := range []string{
		"meshi aaaaa.1 11111111 web1 v1", "meshi aaaaa.12 11111111,22222222+1 web1 v1", "meshi aaaaa.9 11111111 web1 v1",
		"meshi bbbbb.0 - web2 v1", "meshi", "psql", "meshi-like", "meshi " + d.session.process + ".5 33333333 here v1",
	} {
		_, err := elsewhere(t, opts).ExecContext(t.Context(), `SELECT set_config('application_name', $1, false)`, name)
		must(t, err)
	}
	// One that has a role of its own, of which the server shows less.
	server, err := testpostgres.Server()
	must(t, err)
	database := *opts.Postgres
	database.User, database.Password = server.User, server.Password
	_, err = elsewhere(t, Options{Postgres: &database}).ExecContext(t.Context(), `SELECT set_config('application_name', $1, false)`, "meshi ccccc.0 44444444 web3 v1")
	must(t, err)
	all, err := d.replicas(t.Context(), postgresPool{d.readers})
	must(t, err)
	var got []string
	for _, r := range all {
		where, _, _ := strings.Cut(r.where, " ")
		got = append(got, where+" "+strings.Join(r.keys, ","))
	}
	slices.Sort(got)
	if len(got) != 4 || !strings.HasPrefix(got[0], "(") || got[1] != "web1 11111111,22222222" || got[2] != "web2 -" || got[3] != "web3 44444444" {
		t.Errorf("%q", got)
	}
	all[0].silent = 3 * time.Minute
	wantText(t, machines(all[:1], func(replica) bool { return true }), "which the server has not heard of for 3m0s")
}

// TestPostgresManySwitches: many machines, each with a change of the key now and
// then, and with writers all the time, never seal with two keys, and end with one.
func TestPostgresManySwitches(t *testing.T) {
	shorter(t, &lookInterval, 20*time.Millisecond)
	first := postgresOptions(t)
	stores := []*Store{openTest(t, first)}
	machines := []Options{first}
	for range 2 {
		m := machine(t, first)
		copyKeys(t, first, m)
		machines, stores = append(machines, m), append(stores, openTest(t, m))
	}
	names := []string{"s0", "s1", "s2"}
	for _, name := range names {
		must(t, newClient(t, stores[0]).Create(t.Context(), newSecret(name, planted)))
	}
	stop := make(chan struct{})
	failed := make(chan error, 2*len(stores))
	for i, s := range stores {
		c := newClient(t, s)
		go func() { failed <- readsAll(c, names, stop) }()
		go func() { failed <- writesOn(c, names[i], stop) }()
	}
	var last string
	for round := range 6 {
		by := round % len(stores)
		added, err := stores[by].AddKey(t.Context())
		must(t, err)
		for i, m := range machines {
			if i != by {
				copyKeys(t, machines[by], m)
			}
		}
		by = (round + 1) % len(stores)
		eventually(t, "all machines have the key", func() bool {
			done, err := stores[by].SwitchKey(t.Context())
			if err == nil && done.New != added.New {
				t.Errorf("%s seals, want %s", done.New, added.New)
			}
			if err != nil && !strings.Contains(err.Error(), "cannot seal yet") {
				t.Fatal(err)
			}
			return err == nil
		})
		last = added.New
	}
	close(stop)
	for range cap(failed) {
		if err := <-failed; err != nil {
			t.Error(err)
		}
	}
	if got := sealers(t, first); got != fmt.Sprintf("%s:%d", last, len(names)) {
		t.Errorf("the secrets are sealed with %s, want %s", got, last)
	}
}

// farAway lets opts lead to a server that is as far away as there and back says.
func farAway(b *testing.B, opts Options, thereAndBack time.Duration) Options {
	b.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(b, err)
	b.Cleanup(func() { _ = ln.Close() })
	at := *opts.Postgres
	server := addressOf(at)
	type chunk struct {
		bytes []byte
		due   time.Time
	}
	relay := func(to, from net.Conn) {
		way := make(chan chunk, 1<<16)
		go func() {
			defer close(way)
			for {
				buf := make([]byte, 64<<10)
				n, err := from.Read(buf)
				if n > 0 {
					way <- chunk{buf[:n], time.Now().Add(thereAndBack / 2)}
				}
				if err != nil {
					return
				}
			}
		}()
		for c := range way {
			time.Sleep(time.Until(c.due))
			_, _ = to.Write(c.bytes)
		}
		_ = to.Close()
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s, err := net.Dial("tcp", server)
			if err != nil {
				_ = c.Close()
				continue
			}
			go relay(s, c)
			go relay(c, s)
		}
	}()
	at.Host, at.Port = "127.0.0.1", uint16(ln.Addr().(*net.TCPAddr).Port)
	opts.Postgres = &at
	return opts
}

// BenchmarkPostgresSwitchKey seals 1,000 Secrets with a new key, on a server
// that is some way off. "longest wait" is that of another meshi beside the
// server, which writes all the time.
func BenchmarkPostgresSwitchKey(b *testing.B) {
	for _, away := range []time.Duration{0, time.Millisecond, 20 * time.Millisecond} {
		b.Run(away.String(), func(b *testing.B) {
			if !onPostgres() {
				b.Skip("this is about PostgreSQL")
			}
			direct := testOptions(b)
			near := openTest(b, direct)
			c := newClient(b, near)
			for i := range 1000 {
				must(b, c.Create(b.Context(), newSecret(fmt.Sprintf("secret-%04d", i), strings.Repeat(planted, 20))))
			}
			opts := direct
			if away > 0 {
				opts = farAway(b, direct, away)
			}
			s := openTest(b, opts)
			var longest time.Duration
			stop, stopped := make(chan struct{}), make(chan error, 1)
			go func() {
				for n := 0; ; n++ {
					select {
					case <-stop:
						stopped <- nil
						return
					default:
					}
					began := time.Now()
					if err := c.Create(context.Background(), newHost(fmt.Sprintf("host-%d", n))); err != nil {
						stopped <- err
						return
					}
					longest = max(longest, time.Since(began))
				}
			}()
			var all time.Duration
			for b.Loop() {
				_, err := s.AddKey(b.Context())
				must(b, err)
				// The other meshi shows its new key with its next look.
				for refused := true; refused; {
					began := time.Now()
					done, err := s.SwitchKey(b.Context())
					if refused = err != nil && strings.Contains(err.Error(), "cannot seal yet"); refused {
						time.Sleep(50 * time.Millisecond)
						continue
					}
					must(b, err)
					all += time.Since(began)
					if done.Resealed != 1000 {
						b.Errorf("%d secrets", done.Resealed)
					}
				}
			}
			b.ReportMetric(float64(all.Milliseconds())/float64(b.N), "ms/change")
			b.ReportMetric(0, "ns/op") // most of that is waiting for the look
			close(stop)
			must(b, <-stopped)
			b.ReportMetric(float64(longest.Milliseconds()), "ms-longest-wait")
		})
	}
}
