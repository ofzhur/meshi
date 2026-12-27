// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/internal/testpostgres"
)

// lossOn is LostOnServer for opts. A session of a meshi that has ended a moment
// ago may still be there, and that is waited for.
func lossOn(t *testing.T, opts Options, newKey string, kinds ...string) (*Lost, error) {
	t.Helper()
	eventually(t, "nobody is connected any more", func() bool {
		return query(t, databaseOf(opts.Postgres), `SELECT count(*)::text FROM pg_stat_activity WHERE datname = current_database() AND application_name LIKE 'meshi %'`) == "0"
	})
	return lossNow(t, opts, newKey, kinds...)
}

// lossNow is lossOn at this moment, whoever is connected.
func lossNow(t *testing.T, opts Options, newKey string, kinds ...string) (*Lost, error) {
	t.Helper()
	return LostOnServer(t.Context(), ServerCheck{Postgres: *opts.Postgres, KeyFile: opts.KeyFile, Lease: testLease, Log: opts.Log}, newKey, kinds...)
}

var testLease = types.NamespacedName{Namespace: "meshi", Name: "lead"}

// leads has holder be the one that has led that long ago, for 90 s then.
func leads(t *testing.T, opts Options, holder string, ago time.Duration) {
	t.Helper()
	_, err := elsewhere(t, opts).ExecContext(t.Context(), `INSERT INTO objects (kind, namespace, name, uid, created, rev, written, data)
		VALUES ($1, $2, $3, 'lease', 0, 1, extract(epoch FROM clock_timestamp())::bigint - $4, $5)
		ON CONFLICT (kind, namespace, name) DO UPDATE SET written = excluded.written, data = excluded.data`, leases, testLease.Namespace, testLease.Name, int64(ago.Seconds()),
		`{"apiVersion":"coordination.k8s.io/v1","kind":"Lease","metadata":{"namespace":"meshi","name":"lead"},"spec":{"holderIdentity":"`+holder+`","leaseDurationSeconds":90,"renewTime":"2026-12-27T08:00:00.123456Z"}}`)
	must(t, err)
}

// sameKeys checks that the database seals with seals still, that as many Secrets
// as before are sealed with what they were, and that nothing was changed on the
// hosts.
func sameKeys(t *testing.T, opts Options, seals, sealed string) {
	t.Helper()
	if now, next := keysOf(t, opts); now != seals || next != "" || sealers(t, opts) != sealed {
		t.Errorf("the database seals with %s, the next key is %q, and the secrets are sealed with %s; want %s and %s", now, next, sealers(t, opts), seals, sealed)
	}
	if n := query(t, databaseOf(opts.Postgres), `SELECT count(*)::text FROM objects WHERE data LIKE '%marked%'`); n != "0" {
		t.Errorf("%s hosts are changed", n)
	}
}

// TestForgetKeyOnServer: the Secrets of a lost key go, everything else stays, and
// the database has a new key, whose file says what it is for. Every other machine
// needs that file: without it, or with the old one, it does not start, and does no
// harm.
func TestForgetKeyOnServer(t *testing.T) {
	opts := postgresOptions(t)
	key, id := lostKey(t, opts)
	wantText(t, refused(t, opts), "does not exist: copy the key file of another meshi on this database there, or put it back from its backup. "+
		"Only when no machine and no backup has a copy of the key: see 'meshi help database forget-key'")
	lost, err := lossOn(t, opts, "", kindHosts)
	must(t, err)
	if !lost.NoKeyFile || !slices.Equal(lost.Keys, []string{id}) || lost.Kinds[kindSecrets] != 2 || lost.Kinds[kindHosts] != 2 || lost.New != "" {
		t.Errorf("%+v", lost)
	}
	if len(lost.Secrets) != 2 || lost.Secrets[1].GetName() != "robot-main-2" || lost.Secrets[1].Object["data"] != nil || len(lost.Objects[kindHosts]) != 2 {
		t.Errorf("the lost secrets are %v, and the hosts %v", lost.Secrets, lost.Objects)
	}
	if left, err := filepath.Glob(filepath.Join(filepath.Dir(opts.KeyFile), "*")); err != nil || len(left) != 0 {
		t.Errorf("a look has left %q (%v)", left, err)
	}
	sameKeys(t, opts, id, id+":2")

	log := &logLines{}
	logged := opts
	logged.Log = log.logger()
	done, err := ForgetKeyOnServer(t.Context(), logged, lost, markHosts()...)
	must(t, err)
	if done.Secrets != 2 || !slices.Equal(done.Keys, []string{id}) || done.New == "" || done.New == id || done.Seals != done.New || done.KeyFile != opts.KeyFile {
		t.Errorf("%+v", done)
	}
	if st, err := os.Stat(opts.KeyFile); err != nil || st.Mode().Perm() != 0o600 || !slices.Equal(keyIDs(t, opts), []string{done.New}) {
		t.Errorf("the key file: %v %v", st, err)
	}
	wantText(t, readText(t, opts.KeyFile), "# The key "+done.New+" was made by 'meshi database forget-key' in place of the lost key "+id+".\n")
	if seals, next := keysOf(t, opts); seals != done.New || next != "" || sealers(t, opts) != "" {
		t.Errorf("the database seals with %s, the next key is %q, and there are %q", seals, next, sealers(t, opts))
	}

	// Nothing is left to do here. On another machine the new key is missing, and is
	// not lost: nothing is sealed with it yet.
	again, err := lossOn(t, opts, "")
	must(t, err)
	if len(again.Keys) != 0 || !slices.Equal(again.Forgotten, []string{id}) {
		t.Errorf("once more: %+v", again)
	}
	there := machine(t, opts)
	wantText(t, refused(t, there), "under the key "+done.New, "does not exist")
	noFile(t, there.KeyFile)
	_, err = lossOn(t, there, "")
	wantText(t, fmt.Sprint(err), "the database needs the key "+done.New+", and nothing is encrypted with it yet. So it is a new one, most likely from another machine",
		"Copy the key file from there to "+there.KeyFile, "'meshi database forget-key --new-key=ID' goes on with it")
	putKeys(t, there, key)
	wantText(t, refused(t, there), "under the key "+done.New, "which is not in the key file")
	_, err = lossOn(t, there, "")
	wantText(t, fmt.Sprint(err), "the key file "+there.KeyFile+" is not the one of this database: it has the key "+id+", and the database needs the key "+done.New,
		"or add the line of that key to this one, from another machine with a meshi on the database or from a backup. Keep the lines that are there")
	copyKeys(t, opts, there)
	if got := contents(t, there); got != "robot-main-1 robot-main-2" {
		t.Errorf("the database holds %s", got)
	}

	s := openTest(t, opts)
	c := newClient(t, s)
	h := newHost("robot-main-1")
	must(t, c.Get(t.Context(), client.ObjectKeyFromObject(h), h))
	if h.Labels["marked"] != "yes" || h.Status.Provider.ServerName != "marked too" {
		t.Errorf("the host is %+v", h)
	}
	must(t, c.Create(t.Context(), newSecret("robot-main-1", planted+"new")))
	closeTest(t, s)
	text, err := testpostgres.Dump(databaseOf(opts.Postgres))
	must(t, err)
	said := text + log.String() + fmt.Sprintf("%+v %+v", done, lost)
	checkNotPlanted(t, "the database and the log", said)
	for _, file := range []string{key, readText(t, opts.KeyFile)} {
		if raw := strings.TrimSpace(file[strings.LastIndex(strings.TrimSpace(file), "\n")+1:]); strings.Contains(said, raw) {
			t.Error("a key is in the database or in the log")
		}
	}
}

// TestForgetOneKeyOnServer: of two keys that the database needs one is lost. What
// the other one has sealed stays, and that one seals from then on.
func TestForgetOneKeyOnServer(t *testing.T) {
	for what, c := range map[string]struct {
		lost int // which line of the file
		left string
	}{
		"the older one":      {0, "robot-main-1 " + holds("robot-main-2")},
		"the one that seals": {1, holds("robot-main-1") + " robot-main-2"},
	} {
		t.Run(what, func(t *testing.T) {
			opts := postgresOptions(t)
			fill(t, opts, "robot-main-1")
			s := openTest(t, opts)
			added, err := s.AddKey(t.Context())
			must(t, err)
			closeTest(t, s)
			// A second step that was cut off.
			must(t, testpostgres.Run(databaseOf(opts.Postgres), `UPDATE meta SET seal_key = next_key`))
			fill(t, opts, "robot-main-2")
			ids := keyIDs(t, opts)
			lines, err := readKeyLines(opts.KeyFile)
			must(t, err)
			lines = slices.DeleteFunc(lines, func(l keyLine) bool { return l.key != nil && l.key.id == ids[c.lost] })
			must(t, os.WriteFile(opts.KeyFile, []byte(lines.String()), 0o600))
			wantText(t, refused(t, opts), "under the key "+ids[c.lost])
			want := ids[1-c.lost]

			lost, err := lossOn(t, opts, "")
			must(t, err)
			if lost.NoKeyFile || !slices.Equal(lost.Keys, []string{ids[c.lost]}) || len(lost.Secrets) != 1 || added.New != ids[1] {
				t.Errorf("%+v", lost)
			}
			done, err := ForgetKeyOnServer(t.Context(), opts, lost)
			must(t, err)
			if done.Secrets != 1 || done.New != "" || done.Seals != want || readText(t, opts.KeyFile) != lines.String() {
				t.Errorf("%+v", done)
			}
			if seals, next := keysOf(t, opts); seals != want || next != "" {
				t.Errorf("the database seals with %s, and the next key is %q", seals, next)
			}
			if got := contents(t, opts); got != c.left {
				t.Errorf("the database holds %s, want %s", got, c.left)
			}
		})
	}
}

// refusal is a state in which the key is not lost, or may not be.
type refusal struct {
	// make makes it, for the database of opts, whose key file had the text key.
	make   func(t *testing.T, opts Options, key string)
	newKey string
	want   []string
}

func refusals(id string) map[string]refusal {
	session := func(name string) func(t *testing.T, opts Options, _ string) {
		return func(t *testing.T, opts Options, _ string) {
			_, err := elsewhere(t, opts).ExecContext(t.Context(), `SELECT set_config('application_name', $1, false)`, name)
			must(t, err)
		}
	}
	// runs is a meshi on another machine, whose file then is as after has it.
	runs := func(after func(t *testing.T, there Options)) func(t *testing.T, opts Options, key string) {
		return func(t *testing.T, opts Options, key string) {
			there := machine(t, opts)
			putKeys(t, there, key)
			openTest(t, there)
			eventually(t, "it shows its key", func() bool {
				return query(t, databaseOf(opts.Postgres), `SELECT count(*)::text FROM pg_stat_activity WHERE datname = current_database() AND application_name LIKE 'meshi % `+id+` %'`) != "0"
			})
			after(t, there)
		}
	}
	host, _ := os.Hostname()
	host = nameWord(host)
	return map[string]refusal{
		"the key file is there": {make: func(t *testing.T, opts Options, key string) { putKeys(t, opts, key) },
			want: []string{"the key is not lost: the key file ", "has every key that the database needs, the key " + id, "If a meshi on another machine says so, copy the file there"}},
		"a copy is beside it": {make: func(t *testing.T, opts Options, key string) {
			must(t, os.WriteFile(opts.KeyFile+".bak", []byte(key), 0o600))
		}, want: []string{"the key is not lost: the database needs the key " + id + ", and the file ", ".bak has it"}},
		"the key file of another database": {make: func(t *testing.T, opts Options, _ string) { putKeys(t, opts, base64Key(t)+"\n") },
			want: []string{"is not the one of this database", "and the database needs the key " + id, "move that file away, as another database may need it"}},
		"one that another machine has made for another lost key": {make: func(t *testing.T, opts Options, _ string) {
			line, err := newKeyLine()
			must(t, err)
			must(t, makeInstead(opts.KeyFile, line, []string{"0a1b2c3d"}))
		}, want: []string{"is not the one of this database"}},
		"the key is behind another one in the key file": {make: func(t *testing.T, opts Options, key string) {
			putKeys(t, opts, "# mine\n"+base64Key(t)+strings.TrimSpace(key[strings.Index(key, "\n")+1:])+"\n")
		},
			want: []string{"the key is not lost: the key file ", "has the key " + id + " in its line 2, where meshi does not read it: give the key a line of its own, without #, quotes or another key in it, and start meshi"}},
		"the key is commented out": {make: func(t *testing.T, opts Options, key string) {
			putKeys(t, opts, base64Key(t)+"\n#"+strings.TrimSpace(key[strings.Index(key, "\n")+1:])+"\n")
		}, want: []string{"the key is not lost: the key file ", "has the key " + id + " in its line 2"}},
		"the key is in quotes beside it": {make: func(t *testing.T, opts Options, key string) {
			must(t, os.WriteFile(opts.KeyFile+".old", []byte(`key: "`+strings.TrimSpace(key[strings.Index(key, "\n")+1:])+`"`), 0o600))
		}, want: []string{"the key is not lost: the file ", ".old has the key " + id + " in its line 1", ", and run this command again"}},
		"a copy is where the key file leads to": {make: func(t *testing.T, opts Options, key string) {
			real := filepath.Join(filepath.Dir(opts.KeyFile), "..", "real")
			must(t, os.Mkdir(real, 0o700))
			must(t, os.WriteFile(filepath.Join(real, "now"), []byte(base64Key(t)), 0o600))
			must(t, os.WriteFile(filepath.Join(real, "now.1"), []byte(key), 0o600))
			must(t, os.Symlink(filepath.Join("..", "real", "now"), opts.KeyFile))
		}, want: []string{"the key is not lost: the database needs the key " + id + ", and the file ", "now.1 has it"}},
		"a copy is where the key file led to": {make: func(t *testing.T, opts Options, key string) {
			real := filepath.Join(t.TempDir(), "real")
			must(t, os.WriteFile(real+".1", []byte(key), 0o600))
			must(t, os.Symlink(real, opts.KeyFile))
		}, want: []string{"the key is not lost: the database needs the key " + id + ", and the file ", "real.1 has it: put it back as ", "real, or name it with --database-key-file"}},
		"a link beside it leads to a copy": {make: func(t *testing.T, opts Options, key string) {
			away := filepath.Join(t.TempDir(), "away")
			must(t, os.WriteFile(away, []byte(key), 0o600))
			must(t, os.Symlink(away, opts.KeyFile+".old"))
		}, want: []string{"the key is not lost: the database needs the key " + id + ", and the file ", "meshi.key.old has it"}},
		"a link beside it leads to a disk that is away": {make: func(t *testing.T, opts Options, _ string) {
			must(t, os.Symlink("/no/such/disk/meshi.key", opts.KeyFile+".old"))
		}, want: []string{"the database needs the key " + id + ", and the file ", "meshi.key.old is a symbolic link to /no/such/disk/meshi.key, which is not there. If it is on a disk that is not mounted now, mount that"}},
		"the key file is a link to a disk that is away": {make: func(t *testing.T, opts Options, _ string) {
			must(t, os.Symlink("/no/such/disk/meshi.key", opts.KeyFile))
		}, want: []string{"the key file ", "meshi.key is a symbolic link to /no/such/disk/meshi.key, which is not there. If it is on a disk that is not mounted now, mount that"}},
		"the meshi that leads is cut off": {make: func(t *testing.T, opts Options, _ string) {
			leads(t, opts, "web_5_0f8fad5b-d9cb-469f-a165-70867728950e", 20*time.Second)
		},
			want: []string{"the key may not be lost: the database needs the key " + id + ". The meshi on web_5 has led a moment ago, and it has not stopped in order since", "run this command again in 1m"}},
		"a damaged key file": {make: func(t *testing.T, opts Options, _ string) {
			must(t, os.WriteFile(opts.KeyFile, []byte("planted nonsense !"), 0o600))
		}, want: []string{"the database needs the key " + id + ", and the key file cannot be read"}},
		"no directory for the file": {make: func(t *testing.T, opts Options, _ string) { must(t, os.Remove(filepath.Dir(opts.KeyFile))) },
			want: []string{"the directory ", "does not exist", "If it is on a disk that is not mounted now, mount that"}},
		"a meshi runs with the key": {make: runs(func(*testing.T, Options) {}),
			want: []string{"the key is not lost: the database needs the key " + id + ", and a meshi that is connected to it has that: " + host, "Copy its key file to "}},
		"a meshi runs, and its key file is gone": {make: runs(func(t *testing.T, there Options) { must(t, os.Remove(there.KeyFile)) }),
			want: []string{"the key is not lost", host, "If that file is gone too, only the memory of that meshi has the key", "that meshi works until it stops"}},
		"a meshi runs that shows other keys": {make: session("meshi abcde.4 11111111,22222222 web7 v1"),
			want: []string{"the key may not be lost: the database needs the key " + id + ", and this meshi, which is connected to it, has needed that to start: web7", "stop that meshi"}},
		"a meshi runs that has more keys than it shows": {make: session("meshi abcde.4 11111111,22222222+1 web7 v1"), want: []string{"the key may not be lost", "web7"}},
		"a meshi starts": {make: session("meshi abcde.0 - web7 v1"),
			want: []string{"the key may not be lost", "a meshi starts at this moment that may have it: web7", "stop its service"}},
		"a key that the file does not have": {make: func(t *testing.T, opts Options, _ string) { putKeys(t, opts, base64Key(t)+"\n") }, newKey: "0a1b2c3d",
			want: []string{"has no key 0a1b2c3d: it has the key "}},
		"a key without a file": {make: func(*testing.T, Options, string) {}, newKey: "0a1b2c3d", want: []string{"there is no key file ", "that could have the key 0a1b2c3d"}},
	}
}

// TestForgetKeyOnServerRefused: a key that is not lost, or that may be somewhere,
// is not forgotten, and the error says where it is. Nothing changes. It is the same
// when that comes to be after somebody has read what is lost: the last look is in
// the transaction that deletes.
func TestForgetKeyOnServerRefused(t *testing.T) {
	shorter(t, &lookInterval, 50*time.Millisecond)
	for what := range refusals("") {
		t.Run(what, func(t *testing.T) {
			opts := postgresOptions(t)
			opts.KeyFile = filepath.Join(filepath.Dir(opts.KeyFile), "keys", "meshi.key")
			must(t, os.Mkdir(filepath.Dir(opts.KeyFile), 0o700))
			key, id := lostKey(t, opts)
			c := refusals(id)[what]
			lost, err := lossOn(t, opts, "")
			must(t, err)
			c.make(t, opts, key)
			before, _ := os.ReadFile(opts.KeyFile)

			_, err = lossNow(t, opts, c.newKey)
			wantText(t, fmt.Sprint(err), c.want...)
			checkNotPlanted(t, "the error", fmt.Sprint(err))
			if c.newKey == "" {
				_, err = ForgetKeyOnServer(t.Context(), opts, lost, markHosts()...)
				if err == nil || !strings.HasSuffix(err.Error(), ". Nothing has changed") {
					t.Errorf("after it was listed: %v", err)
				}
			}
			sameKeys(t, opts, id, id+":2")
			if after, _ := os.ReadFile(opts.KeyFile); string(after) != string(before) {
				t.Error("the key file has changed")
			}
		})
	}
}

// TestForgetKeyOnServerLed: a meshi that led, and that has not stopped in order, may
// be there still, with the key. After its Lease a person decides, and hears where it
// was.
func TestForgetKeyOnServerLed(t *testing.T) {
	opts := postgresOptions(t)
	lostKey(t, opts)
	leads(t, opts, "", 5*time.Second) // it has stopped in order
	lost, err := lossOn(t, opts, "")
	must(t, err)
	if lost.Led != "" {
		t.Errorf("it was %q", lost.Led)
	}
	leads(t, opts, "web5_0f8fad5b-d9cb-469f-a165-70867728950e", 2*time.Hour)
	if lost, err = lossOn(t, opts, ""); err != nil || lost.Led != "web5" || time.Since(lost.LedAt).Round(time.Hour) != 2*time.Hour {
		t.Fatalf("%+v %v", lost, err)
	}
	done, err := ForgetKeyOnServer(t.Context(), opts, lost, markHosts()...)
	must(t, err)
	if done.Secrets != 2 {
		t.Errorf("%+v", done)
	}
}

// TestForgetKeyOnServerUnread: a person hears of each file that may have the key, and
// that this command cannot look into.
func TestForgetKeyOnServerUnread(t *testing.T) {
	opts := postgresOptions(t)
	lostKey(t, opts)
	other := filepath.Join(filepath.Dir(opts.KeyFile), "ssh_key")
	must(t, os.WriteFile(opts.KeyFile+".damaged", []byte("planted nonsense !"), 0o600))
	must(t, os.WriteFile(other, []byte("planted nonsense !"), 0o600))
	must(t, os.Symlink("/no/such/disk/a", other+".link"))
	lost, err := lossOn(t, opts, "")
	must(t, err)
	if want := []string{opts.KeyFile + ".damaged, line 1: not a key in base64", other + ".link, a symbolic link to /no/such/disk/a, which is not there"}; len(lost.Unread) != len(want) ||
		!strings.HasPrefix(lost.Unread[0], want[0]) || lost.Unread[1] != want[1] {
		t.Errorf("unread are %q, want %q", lost.Unread, want)
	}
}

// TestHiddenKey: a key that a person sees in the file, and that meshi does not read as
// it stands there, is named with its line, at the start and by the check.
func TestHiddenKey(t *testing.T) {
	opts := postgresOptions(t)
	key, id := lostKey(t, opts)
	line := strings.TrimSpace(key[strings.Index(key, "\n")+1:])
	for what, text := range map[string]string{
		"before another key":  "\n" + line + base64Key(t),
		"behind another key":  "\n" + strings.TrimRight(base64Key(t), "=") + line + "\n",
		"without its =":       "\n" + strings.TrimRight(line, "=") + "\n" + base64Key(t),
		"in quotes":           base64Key(t) + "\n'" + line + "'\n",
		"commented out":       base64Key(t) + "\n# " + line,
		"with a word before":  "\nkey=" + line,
		"with a word behind":  "\n" + line + " # the new one",
		"in a damaged file":   "nonsense !\n#" + line + "\n",
		"twice, both damaged": "nonsense !\n" + line + line + "\n" + line + "x",
	} {
		t.Run(what, func(t *testing.T) {
			putKeys(t, opts, text)
			want := "the database's key file: " + opts.KeyFile + " has the key " + id + " in its line 2, where meshi does not read it: give the key a line of its own, without #, quotes or another key in it"
			r := checkOf(t, opts)
			wantProblems(t, r, want)
			said := refused(t, opts)
			if said != want {
				t.Errorf("a start says %q, want %q", said, want)
			}
			if strings.Contains(said+strings.Join(r.Problems, ""), line[:12]) {
				t.Error("the key is in a message")
			}
		})
	}
	// Whoever has the key does not hear of another line that looks like it.
	putKeys(t, opts, line+"\n#"+line+"\n")
	wantProblems(t, checkOf(t, opts))
	closeTest(t, openTest(t, opts))
}

// TestForgetKeyOnServerChanged: whoever says yes to one list deletes nothing that is
// not in it.
func TestForgetKeyOnServerChanged(t *testing.T) {
	opts := postgresOptions(t)
	key, id := lostKey(t, opts)
	lost, err := lossOn(t, opts, "")
	must(t, err)
	putKeys(t, opts, key)
	fill(t, opts, "robot-main-3")
	must(t, os.Remove(opts.KeyFile))
	if _, err := lossOn(t, opts, ""); err != nil {
		t.Error(err)
	}
	_, err = ForgetKeyOnServer(t.Context(), opts, lost, markHosts()...)
	wantText(t, fmt.Sprint(err), "something else is lost now than what was listed: run the command again")
	sameKeys(t, opts, id, id+":3")
	noFile(t, opts.KeyFile)
}

// TestForgetKeyOnServerCut: the connection breaks at one message after the other,
// before the server has it or before its answer comes. Either everything is as it was,
// or everything is done, and the next run goes on with the key file that the first one
// may have left, or says that nothing is left to do.
func TestForgetKeyOnServerCut(t *testing.T) {
	shorter(t, &askLimit, 300*time.Millisecond)
	shorter(t, &repeatPause, 10*time.Millisecond)
	var mu sync.Mutex
	ended := map[string]int{}
	begins, ends := forgetsCut(t, cut, -1, func(string) {})
	t.Logf("the write begins with message %d of %d", begins, ends)
	t.Run("at", func(t *testing.T) {
		for _, f := range []fault{cut, swallow} {
			// What opens the database is common to all commands: some of it will do.
			for n := 1; n <= ends; n++ {
				if n < begins-1 && n%15 != 0 {
					continue
				}
				t.Run(fmt.Sprintf("message %d, fault %d", n, f), func(t *testing.T) {
					t.Parallel()
					forgetsCut(t, f, n, func(how string) {
						mu.Lock()
						defer mu.Unlock()
						ended[how]++
					})
				})
			}
		}
	})
	t.Log(ended)
	for _, end := range []string{"as it was", "as it was, with a file", "done"} {
		if ended[end] == 0 {
			t.Errorf("no cut has ended with: %s", end)
		}
	}
}

// forgetsCut is ForgetKeyOnServer with a fault at its message number n, if there is
// one, and what comes after it. It tells ended how that has ended, and returns the
// number of the message that begins the write, and that of the last one.
func forgetsCut(t *testing.T, f fault, n int, ended func(how string)) (begins, messages int) {
	t.Helper()
	const none = "Nothing has changed"
	direct := postgresOptions(t)
	_, id := lostKey(t, direct)
	lost, err := lossOn(t, direct, "")
	must(t, err)
	opts, p := throughProxy(t, direct)
	opts.KeyFile = direct.KeyFile
	var mu sync.Mutex
	p.script(func(message string) fault {
		mu.Lock()
		defer mu.Unlock()
		if messages++; begins == 0 && strings.Contains(message, "FOR UPDATE") {
			begins = messages
		}
		if messages != n {
			return deliver
		}
		p.closed.Store(true)
		return f
	})
	done, err := ForgetKeyOnServer(t.Context(), opts, lost, markHosts()...)
	p.script(nil)
	left, _ := os.ReadFile(opts.KeyFile)
	seals, _ := keysOf(t, direct)
	if seals == id {
		sameKeys(t, direct, id, id+":2")
		if err == nil {
			t.Errorf("nothing is stored, and it says %+v", done)
		}
		if len(left) > 0 {
			ended("as it was, with a file")
			// A start names the key that is missing. The file is not that of another
			// database.
			wantText(t, refused(t, direct), "the database has secrets under the key "+id+", which is not in the key file")
		} else {
			ended("as it was")
			if !MayBeStored(err) {
				wantText(t, fmt.Sprint(err), none)
			}
		}
	} else {
		ended("done")
		if err != nil && (!MayBeStored(err) || strings.Contains(err.Error(), none)) || !slices.Equal(keyIDs(t, direct), []string{seals}) || sealers(t, direct) != "" {
			t.Errorf("it is stored, and it says %v", err)
		}
	}

	next, err := lossOn(t, direct, "")
	must(t, err)
	if seals == id {
		done, err := ForgetKeyOnServer(t.Context(), direct, next, markHosts()...)
		must(t, err)
		if len(left) > 0 && (next.New == "" || done.New != next.New || readText(t, opts.KeyFile) != string(left)) {
			t.Errorf("the next run does not take the key that is left there: %+v", done)
		}
		if done.Secrets != 2 || done.New == "" {
			t.Errorf("the next run: %+v", done)
		}
	} else if !slices.Equal(next.Forgotten, []string{id}) || len(next.Keys) != 0 {
		t.Errorf("the next run: %+v", next)
	}
	if got := contents(t, direct); got != "robot-main-1 robot-main-2" {
		t.Errorf("the database holds %s", got)
	}
	mu.Lock()
	defer mu.Unlock()
	return begins, messages
}

// TestForgetKeyOnServerTwice: two people do it on two machines at once. One of them
// has done it, and the other one makes no key file and hears where that is.
func TestForgetKeyOnServerTwice(t *testing.T) {
	here := postgresOptions(t)
	_, id := lostKey(t, here)
	there := machine(t, here)
	type result struct {
		opts Options
		done *Forgotten
		err  error
	}
	results := make(chan result, 2)
	for _, opts := range []Options{here, there} {
		lost, err := lossOn(t, opts, "")
		must(t, err)
		go func() {
			done, err := ForgetKeyOnServer(t.Context(), opts, lost, markHosts()...)
			results <- result{opts, done, err}
		}()
	}
	one, two := <-results, <-results
	if one.err != nil {
		one, two = two, one
	}
	must(t, one.err)
	wantText(t, fmt.Sprint(two.err), "the database does not need the key "+id+" any more, but the key "+one.done.New+": somebody has run this command on another machine meanwhile. "+
		"Copy the key file from there to "+two.opts.KeyFile+". Nothing has changed")
	noFile(t, two.opts.KeyFile)
	if seals, _ := keysOf(t, here); seals != one.done.New || !slices.Equal(keyIDs(t, one.opts), []string{seals}) {
		t.Errorf("the database seals with %s", seals)
	}
}

// TestForgetKeyOnServerByHand: where meshi cannot make the key file, a person does,
// and says which key in it is the new one. Nothing is guessed from the file.
func TestForgetKeyOnServerByHand(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may write everywhere")
	}
	opts := postgresOptions(t)
	opts.KeyFile = filepath.Join(filepath.Dir(opts.KeyFile), "mounted", "meshi.key")
	dir := filepath.Dir(opts.KeyFile)
	must(t, os.Mkdir(dir, 0o700))
	_, id := lostKey(t, opts)
	lost, err := lossOn(t, opts, "")
	must(t, err)
	must(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	const byHand = "'openssl rand -base64 32' makes one"
	_, err = lossOn(t, opts, "")
	wantText(t, fmt.Sprint(err), "the database needs a new key file "+opts.KeyFile+", and it cannot be made", byHand, "'meshi database forget-key --new-key=ID' goes on with it")
	_, err = ForgetKeyOnServer(t.Context(), opts, lost)
	wantText(t, fmt.Sprint(err), "it cannot be made", "Nothing has changed")
	sameKeys(t, opts, id, id+":2")

	must(t, os.Chmod(dir, 0o700))
	old, line := base64Key(t), base64Key(t)
	must(t, os.WriteFile(opts.KeyFile, []byte(old+"\n"+line+"\n"), 0o400))
	must(t, os.Chmod(dir, 0o500))
	_, err = lossOn(t, opts, "")
	wantText(t, fmt.Sprint(err), "is not the one of this database")
	_, err = lossOn(t, opts, line)
	wantText(t, fmt.Sprint(err), "that is no id of a key", "If it was the key itself, take another one")
	if strings.Contains(fmt.Sprint(err), line) {
		t.Error("the error repeats a key")
	}
	want := idOf(t, line)
	if lost, err = lossOn(t, opts, want); err != nil || lost.New != want {
		t.Fatalf("%+v %v", lost, err)
	}
	done, err := ForgetKeyOnServer(t.Context(), opts, lost)
	must(t, err)
	if seals, _ := keysOf(t, opts); done.New != want || seals != want || done.Secrets != 2 {
		t.Errorf("the database seals with %s: %+v", seals, done)
	}
	if got := contents(t, opts); got != "robot-main-1 robot-main-2" {
		t.Errorf("the database holds %s", got)
	}
}

// TestForgetKeyOnServerEarly: right after the server was started again, or another
// one has taken over, a meshi that runs may not be connected yet. So it waits, and
// then sees it.
func TestForgetKeyOnServerEarly(t *testing.T) {
	t.Run("another server", func(t *testing.T) {
		shorter(t, &returnTime, 2*time.Second)
		opts := postgresOptions(t)
		forgetsEarly(t, opts, func() {
			must(t, testpostgres.Run(databaseOf(opts.Postgres), `UPDATE meta SET origin = 'another'`))
		})
	})
	t.Run("a crash of the server", func(t *testing.T) {
		shorter(t, &returnTime, 10*time.Second)
		server := startServer(t)
		opts := server.options()
		forgetsEarly(t, opts, func() {
			db := elsewhere(t, opts)
			eventually(t, "the server runs for long enough", func() bool {
				left, err := early(t.Context(), db, time.Time{})
				must(t, err)
				return left == 0
			})
			crash(t, server.Superuser)
			eventually(t, "the server is back", func() bool { return testpostgres.Run(databaseOf(opts.Postgres), `SELECT 1`) == nil })
		})
	})
}

func forgetsEarly(t *testing.T, opts Options, ends func()) {
	t.Helper()
	key, id := lostKey(t, opts)
	lost, err := lossOn(t, opts, "")
	must(t, err)
	ends()
	there := machine(t, opts)
	putKeys(t, there, key)
	log := &logLines{}
	opts.Log = log.logger()
	ended := make(chan error, 1)
	go func() {
		_, err := ForgetKeyOnServer(t.Context(), opts, lost)
		ended <- err
	}()
	eventually(t, "it waits", func() bool {
		// The log of a command shows nothing below a warning, but what begins like one.
		return strings.Contains(log.String(), "WARNING: the server of the database was started again, or another one has taken over: waiting until every meshi that runs is connected again")
	})
	openTest(t, there)
	wantText(t, fmt.Sprint(<-ended), "the key is not lost", "a meshi that is connected to it has that")
	if seals, _ := keysOf(t, opts); seals != id || sealers(t, opts) != id+":2" {
		t.Errorf("the database seals with %s, and the secrets are sealed with %s", seals, sealers(t, opts))
	}
}

// TestForgetKeyOnServerFails: when an amendment fails, nothing has changed.
func TestForgetKeyOnServerFails(t *testing.T) {
	opts := postgresOptions(t)
	_, id := lostKey(t, opts)
	lost, err := lossOn(t, opts, "")
	must(t, err)
	_, err = ForgetKeyOnServer(t.Context(), opts, lost, append(markHosts(), Amendment{Kind: kindHosts, Change: func(*unstructured.Unstructured) error { return errors.New("planned") }})...)
	wantText(t, fmt.Sprint(err), "deleting the secrets that the lost key has encrypted", "planned", "Nothing has changed")
	sameKeys(t, opts, id, id+":2")
	noFile(t, opts.KeyFile)
}

// TestForgetKeyOnServerNothing: a key that has encrypted nothing yet was just made,
// and most likely another machine has it. So a person has to bring another one, and
// name it.
func TestForgetKeyOnServerNothing(t *testing.T) {
	opts := postgresOptions(t)
	closeTest(t, openTest(t, opts))
	id := keyIDs(t, opts)[0]
	must(t, os.Remove(opts.KeyFile))
	_, err := lossOn(t, opts, "")
	wantText(t, fmt.Sprint(err), "the database needs the key "+id+", and nothing is encrypted with it yet", "Only when no machine has it: make the file yourself")
	noFile(t, opts.KeyFile)
	putKeys(t, opts, base64Key(t)+"\n")
	want := keyIDs(t, opts)[0]
	lost, err := lossOn(t, opts, want)
	must(t, err)
	done, err := ForgetKeyOnServer(t.Context(), opts, lost)
	must(t, err)
	if len(lost.Secrets) != 0 || done.Secrets != 0 || done.New != want {
		t.Errorf("%+v %+v", lost, done)
	}
	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newSecret("a", planted)))
	var o corev1.Secret
	must(t, newClient(t, s).Get(t.Context(), client.ObjectKeyFromObject(newSecret("a", "")), &o))
}

// TestStartBesideForgetKey: a meshi that starts while the key is given up, and has it
// after all, is either seen, and then nothing is deleted, or it needs the new key.
func TestStartBesideForgetKey(t *testing.T) {
	opts := postgresOptions(t)
	key, id := lostKey(t, opts)
	lost, err := lossOn(t, opts, "")
	must(t, err)
	there := machine(t, opts)
	putKeys(t, there, key)

	// It has read which key it needs, and has not said yet which ones it has.
	db := elsewhere(t, opts)
	_, err = db.ExecContext(t.Context(), `SET application_name = 'meshi aaaaa.0 - web9 v0.1.0'`)
	must(t, err)
	tx, err := db.BeginTx(t.Context(), nil)
	must(t, err)
	_, err = tx.ExecContext(t.Context(), `SELECT pg_advisory_xact_lock_shared($1)`, int64(keysLock))
	must(t, err)
	ended := make(chan error, 1)
	go func() {
		_, err := ForgetKeyOnServer(context.WithoutCancel(t.Context()), opts, lost)
		ended <- err
	}()
	eventually(t, "it waits for the start", func() bool { return waitsForLock(t, opts) })
	must(t, tx.Rollback())
	wantText(t, fmt.Sprint(<-ended), "the key may not be lost", "a meshi starts at this moment that may have it: web9 (")
	sameKeys(t, opts, id, id+":2")
	noFile(t, opts.KeyFile)
	_, err = db.ExecContext(t.Context(), `RESET application_name`)
	must(t, err)

	// The key is given up already when it begins to read.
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
	eventually(t, "the start waits for it", func() bool { return waitsForLock(t, opts) })
	_, err = tx.ExecContext(t.Context(), `DELETE FROM objects WHERE sealed IS NOT NULL`)
	must(t, err)
	_, err = tx.ExecContext(t.Context(), `UPDATE meta SET seal_key = '0a1b2c3d'`)
	must(t, err)
	must(t, tx.Commit())
	wantText(t, fmt.Sprint(<-started), "under the key 0a1b2c3d, which is not in the key file")
}

// TestForgetKeyOnServerInterrupted: Ctrl-C while the last words are on their way
// leaves no doubt about what is stored. Before the write begins, it ends the command.
func TestForgetKeyOnServerInterrupted(t *testing.T) {
	direct := postgresOptions(t)
	_, id := lostKey(t, direct)
	lost, err := lossOn(t, direct, "")
	must(t, err)
	early, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ForgetKeyOnServer(early, direct, lost); !errors.Is(err, context.Canceled) {
		t.Errorf("interrupted before it began: %v", err)
	}
	sameKeys(t, direct, id, id+":2")

	opts, p := throughProxy(t, direct)
	opts.KeyFile = direct.KeyFile
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p.script(func(message string) fault {
		if commits(message) {
			cancel()
		}
		return deliver
	})
	done, err := ForgetKeyOnServer(ctx, opts, lost, markHosts()...)
	must(t, err)
	if seals, _ := keysOf(t, direct); ctx.Err() == nil || seals != done.New || sealers(t, direct) != "" {
		t.Errorf("the database seals with %s: %+v", seals, done)
	}
}
