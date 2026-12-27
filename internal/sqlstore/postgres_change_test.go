// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/testpostgres"
)

// changeOf is what a command says that begins now, on the machine of opts: it opens
// the database, looks, and ends. The check, which opens nothing, says the same. As
// a meshi may read its key file between the two, they may have to look again.
func changeOf(t *testing.T, opts Options) KeyChange {
	t.Helper()
	opts.AsItIs = true
	for looks := 1; ; looks++ {
		s, err := Open(t.Context(), opts)
		must(t, err)
		c, err := s.KeyChange(t.Context())
		must(t, err)
		must(t, s.Close())
		checked := *checkOf(t, opts).Server.Change
		c.Wait, c.keys, checked.keys = 0, nil, nil
		if reflect.DeepEqual(checked, *c) {
			return *c
		}
		if looks == 10 {
			t.Fatalf("the check says %+v, and a command %+v", checked, *c)
		}
	}
}

// TestKeyChange: a person learns at each moment of a change how far it is, on each
// of the machines.
func TestKeyChange(t *testing.T) {
	shorter(t, &lookInterval, 50*time.Millisecond)
	host, _ := os.Hostname()
	here := postgresOptions(t)
	one := openTest(t, here)
	there := machine(t, here)
	copyKeys(t, here, there)
	other := openTest(t, there)
	must(t, newClient(t, one).Create(t.Context(), newSecret("a", planted)))
	old, _ := keysOf(t, here)
	if got := changeOf(t, here); !reflect.DeepEqual(got, KeyChange{KeyFile: here.KeyFile, Seals: old, Left: []string{}}) {
		t.Errorf("before a change: %+v", got)
	}

	// Only this machine has the key. A command ends before a session of a meshi
	// here shows it, so the first look may find nobody who has it.
	added, err := one.AddKey(t.Context())
	must(t, err)
	eventually(t, "the meshi here shows the key", func() bool { return len(changeOf(t, here).With) == 1 })
	got := changeOf(t, here)
	if got.Next != added.New || !got.Here || got.Unfinished || len(got.Spare) != 0 || len(got.Without) != 1 || !got.Reads || !strings.Contains(got.Without[0], nameWord(host)) {
		t.Errorf("after the first step: %+v", got)
	}
	if got := changeOf(t, there); got.Next != added.New || got.Here || len(got.With) != 1 || len(got.Without) != 1 {
		t.Errorf("after the first step, on the other machine: %+v", got)
	}
	copyKeys(t, here, there)
	eventually(t, "the other meshi shows the key", func() bool { return len(changeOf(t, here).Without) == 0 })
	if got := changeOf(t, there); !got.Here || got.Reads || len(got.With) == 0 {
		t.Errorf("with the key everywhere: %+v", got)
	}

	// The second step breaks off after the switch.
	must(t, testpostgres.Run(databaseOf(here.Postgres), `UPDATE meta SET seal_key = next_key`))
	for _, opts := range []Options{here, there} {
		if got := changeOf(t, opts); !got.Unfinished || got.Seals != added.New || got.Next != "" || !slices.Equal(got.Left, []string{old}) || len(got.Spare) != 0 {
			t.Errorf("after a second step that was cut off: %+v", got)
		}
	}
	_, err = other.SwitchKey(t.Context())
	must(t, err)
	if got := changeOf(t, here); got.Unfinished || got.Seals != added.New || got.Next != "" || len(got.Left) != 0 || !slices.Equal(got.Spare, []string{old + " (line 2)"}) || got.Lacks {
		t.Errorf("after the change: %+v", got)
	}

	// Whoever lacks a key that is needed learns that, and nothing else.
	lacks := readText(t, there.KeyFile)
	putKeys(t, there, strings.SplitAfter(lacks, "\n")[0]+base64Key(t)+"\n")
	_, err = other.KeyChange(t.Context())
	wantText(t, fmt.Sprint(err), "which is not in the key file "+there.KeyFile)
	if got := checkOf(t, there).Server.Change; !got.Lacks || !slices.Equal(got.Spare, []string{keyIDs(t, there)[0] + " (line 2)"}) {
		t.Errorf("without a key that is needed: %+v", got)
	}
	putKeys(t, there, lacks)
}

// TestKeyChangeWait: after a restart of the server the second step waits, and that
// is known before.
func TestKeyChangeWait(t *testing.T) {
	opts := postgresOptions(t)
	s := openTest(t, opts)
	if c, err := s.KeyChange(t.Context()); err != nil || c.Wait != 0 {
		t.Errorf("in a new database: %+v %v", c, err)
	}
	must(t, testpostgres.Run(databaseOf(opts.Postgres), `UPDATE meta SET origin = 'another'`))
	must(t, newClient(t, s).Create(t.Context(), newHost("robot-main-1")))
	if c, err := s.KeyChange(t.Context()); err != nil || c.Wait <= 0 || c.Wait > returnTime {
		t.Errorf("on another server: %+v %v", c, err)
	}
	shorter(t, &returnTime, 0)
	if c, err := s.KeyChange(t.Context()); err != nil || c.Wait != 0 {
		t.Errorf("later: %+v %v", c, err)
	}
	sqlite := openTest(t, Options{File: filepath.Join(t.TempDir(), "meshi.db"), KeyFile: filepath.Join(t.TempDir(), "meshi.key"), CRDs: opts.CRDs})
	if _, err := sqlite.KeyChange(t.Context()); err == nil {
		t.Error("a database that one meshi has for itself has two steps")
	}
	if _, err := sqlite.UseKey(t.Context(), "0a1b2c3d"); err == nil {
		t.Error("a database that one meshi has for itself takes a key by its id")
	}
}

// TestKeyChangeAfterCrash: when the kernel ends a process of the server, all sessions
// end, and no history begins. A meshi that runs may not be back yet then, as after a
// restart, and the second step waits.
func TestKeyChangeAfterCrash(t *testing.T) {
	shorter(t, &returnTime, 10*time.Second)
	server := startServer(t)
	opts := server.options()
	s := openTest(t, opts)
	added, err := s.AddKey(t.Context())
	must(t, err)
	eventually(t, "the server runs for long enough", func() bool {
		c, err := s.KeyChange(t.Context())
		must(t, err)
		return c.Wait == 0
	})
	history := readHistory(t, opts).history
	crash(t, server.Superuser)
	var c *KeyChange
	eventually(t, "the meshi has a session again", func() bool {
		c, err = s.KeyChange(t.Context())
		return err == nil
	})
	if c.Wait <= 0 || c.Wait > returnTime || readHistory(t, opts).history != history {
		t.Errorf("after a crash: %+v", c)
	}
	_, err = s.SwitchKey(t.Context())
	wantText(t, fmt.Sprint(err), "the new key "+added.New+" cannot seal yet", "Try again in ")
}

// TestKeyChangeAmong: a meshi with many keys does not show all of them. Whether it
// has the new one is not known until it puts that in front.
func TestKeyChangeAmong(t *testing.T) {
	c := KeyChange{Next: "0a1b2c3d"}
	c.among([]replica{
		{where: "web1", keys: []string{"11111111", "0a1b2c3d"}, more: true},
		{where: "web2", keys: []string{"11111111", "22222222"}, more: true},
		{where: "web3", keys: []string{"11111111", "22222222"}},
	}, "web1")
	if !slices.Equal(c.With, []string{"web1"}) || !slices.Equal(c.Without, []string{"web2, which has more keys than the server shows: if this one is among them, it says so within 10s", "web3"}) {
		t.Errorf("%+v", c)
	}
}

// TestUseKey: a person adds the line, and names the key. Whatever else is in the
// file is not taken, not even when it is the only other one.
func TestUseKey(t *testing.T) {
	log := &logLines{}
	opts := postgresOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newSecret("a", planted)))
	old, _ := keysOf(t, opts)
	first, second := base64Key(t), base64Key(t)
	text := readText(t, opts.KeyFile) + first + "\n" + second + "\n"
	putKeys(t, opts, text)
	want := idOf(t, first)

	for named, says := range map[string]string{
		"":                          "that is no id of a key",
		first:                       "that is no id of a key",
		strings.ToUpper(want) + "0": "that is no id of a key",
		"0a1b2c3d":                  "has no key 0a1b2c3d: it has the key " + old + " and the key " + want,
		old:                         "the key " + old + " is the one that seals already",
		first[:8]:                   "that is no id of a key",
	} {
		_, err := s.UseKey(t.Context(), named)
		wantText(t, fmt.Sprint(err), says)
		if strings.Contains(fmt.Sprint(err), first) || strings.Contains(fmt.Sprint(err), first[:8]) {
			t.Error("the error repeats a key")
		}
		// A command asks before it says anything about the key.
		c, err := s.KeyChange(t.Context())
		must(t, err)
		if err = CheckKeyID(named); err == nil {
			err = c.Takes(named)
		}
		wantText(t, fmt.Sprint(err), says)
	}
	if _, next := keysOf(t, opts); next != "" {
		t.Errorf("the next key is %s", next)
	}
	_, err := s.SwitchKey(t.Context())
	wantText(t, fmt.Sprint(err), "there is no new key yet")
	if got := changeOf(t, opts); !slices.Equal(got.Spare, []string{want + " (line 3)", idOf(t, second) + " (line 4)"}) {
		t.Errorf("%+v", got)
	}

	for range 2 { // twice is the same
		added, err := s.UseKey(t.Context(), want)
		must(t, err)
		if _, next := keysOf(t, opts); added.New != want || next != want {
			t.Errorf("the next key is %s, want %s: %+v", next, want, added)
		}
	}
	// Whoever has named the wrong one names the other one.
	_, err = s.UseKey(t.Context(), idOf(t, second))
	must(t, err)
	if again, err := s.AddKey(t.Context()); err != nil || again.New != idOf(t, second) {
		t.Errorf("%+v %v", again, err)
	}
	if got := readText(t, opts.KeyFile); got != text {
		t.Error("the key file has changed")
	}
	shorter(t, &returnTime, 0)
	done, err := s.SwitchKey(t.Context())
	must(t, err)
	if done.New != idOf(t, second) || !slices.Equal(done.Unneeded, []string{old, want}) {
		t.Errorf("%+v", done)
	}
	if said := log.String(); strings.Contains(said, first) || strings.Contains(said, second) {
		t.Error("the log has a key")
	}
}

// TestAddKeyKeepsFile: the key file keeps its rights and stays where a link leads
// to, and what stands in it stays.
func TestAddKeyKeepsFile(t *testing.T) {
	opts := postgresOptions(t)
	s := openTest(t, opts)
	before := "# by hand\n" + readText(t, opts.KeyFile)
	real := filepath.Join(t.TempDir(), "real.key")
	must(t, os.WriteFile(real, []byte(before), 0o600))
	must(t, os.Chmod(real, 0o400))
	must(t, os.Remove(opts.KeyFile))
	must(t, os.Symlink(real, opts.KeyFile))
	added, err := s.AddKey(t.Context())
	must(t, err)
	if got, err := os.Readlink(opts.KeyFile); err != nil || got != real {
		t.Errorf("the link leads to %q %v", got, err)
	}
	st, err := os.Stat(real)
	must(t, err)
	if st.Mode().Perm() != 0o400 || !strings.HasPrefix(readText(t, real), before) || !slices.Contains(keyIDs(t, opts), added.New) {
		t.Errorf("the file has the rights %v, and the keys %v", st.Mode(), keyIDs(t, opts))
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(real), "*")); len(left) != 1 {
		t.Errorf("there are %q", left)
	}
}

// TestAddKeyNoWrite: where the file cannot be written, nothing changes, and the
// error says how a person goes on.
func TestAddKeyNoWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may write everywhere")
	}
	opts := postgresOptions(t)
	opts.KeyFile = filepath.Join(filepath.Dir(opts.KeyFile), "mounted", "meshi.key")
	dir := filepath.Dir(opts.KeyFile)
	must(t, os.Mkdir(dir, 0o700))
	s := openTest(t, opts)
	before := readText(t, opts.KeyFile)
	must(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, err := s.AddKey(t.Context())
	wantText(t, fmt.Sprint(err), "adding a new key to the key file "+opts.KeyFile, "permission denied", "openssl rand -base64 32", "'meshi database rotate-key --new-key=ID' begins the change with it")
	if _, next := keysOf(t, opts); next != "" || readText(t, opts.KeyFile) != before {
		t.Errorf("the next key is %q", next)
	}
	must(t, os.Chmod(dir, 0o700))
	putKeys(t, opts, before+base64Key(t)+"\n")
	must(t, os.Chmod(dir, 0o500))
	_, err = s.UseKey(t.Context(), keyIDs(t, opts)[1])
	must(t, err)
}

// TestAddKeyTwice: two people begin a change on two machines at once. One of them
// has begun it, and the other one hears where the new key is. There is one new key,
// also when both commands have ended before a meshi has read a file.
func TestAddKeyTwice(t *testing.T) {
	for round := range 5 {
		here := postgresOptions(t)
		closeTest(t, openTest(t, here))
		there := machine(t, here)
		copyKeys(t, here, there)
		one, two := openTest(t, here), openTest(t, there)
		type result struct {
			new string
			err error
		}
		results := make(chan result, 2)
		for _, s := range []*Store{one, two} {
			go func() {
				added, err := s.AddKey(t.Context())
				if err != nil {
					results <- result{err: err}
					return
				}
				results <- result{new: added.New}
			}()
		}
		a, b := <-results, <-results
		if a.err != nil {
			a, b = b, a
		}
		must(t, a.err)
		wantText(t, fmt.Sprint(b.err), "a change of the key has begun already", "has the new key "+a.new, "Copy the file from there")
		if _, next := keysOf(t, here); next != a.new {
			t.Errorf("round %d: the next key is %s, and %s was added", round, next, a.new)
		}
		if n := len(keyIDs(t, here)) + len(keyIDs(t, there)); n != 3 {
			t.Errorf("round %d: the files have %d keys together, want 3", round, n)
		}
		closeTest(t, one)
		closeTest(t, two)
	}
}

// TestAppendKeyMeanwhile: what somebody writes into the key file at the same moment
// does not get lost.
func TestAppendKeyMeanwhile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "meshi.key")
	must(t, os.WriteFile(file, []byte(base64Key(t)+"\n"), 0o600))
	lines, err := readKeyLines(file)
	must(t, err)
	now := readText(t, file) + base64Key(t) + "\n"
	must(t, os.WriteFile(file, []byte(now), 0o600))
	line, err := newKeyLine()
	must(t, err)
	wantText(t, fmt.Sprint(appendKey(file, lines, line)), "somebody changes the file at this moment: try again")
	if readText(t, file) != now {
		t.Error("the key file has changed")
	}
}
