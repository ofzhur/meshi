// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command_test

import (
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/ofzhur/meshi/internal/manager"
	"github.com/ofzhur/meshi/internal/testenv"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

// serverSite is a site whose database is on a PostgreSQL server.
type serverSite struct {
	*site
	at   testpostgres.Database
	keys string
}

// newServerSite skips the test in a run without a server.
func newServerSite(t *testing.T) *serverSite {
	t.Helper()
	if store, err := testenv.Selected(); err != nil || store != testenv.Postgres {
		t.Skip("this test needs a PostgreSQL server")
	}
	at, drop, err := testpostgres.Create()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := drop(); err != nil {
			t.Error(err)
		}
	})
	// One program has one database, whose metrics are those of a file or a server.
	was := metrics.Registry
	t.Cleanup(func() { metrics.Registry = was })
	metrics.Registry = prometheus.NewRegistry()
	s := &serverSite{site: &site{t: t, dir: t.TempDir(), signIn: manager.SignInToken}, at: at}
	if err := os.WriteFile(s.file("auth.yaml"), []byte(authYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.file("password"), []byte(at.Password+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.keepsKeys(s.file("meshi.key"))
	s.store(func(client.Client) {}) // makes the tables and the key file
	return s
}

// keepsKeys has the site use that key file.
func (s *serverSite) keepsKeys(file string) {
	u := url.URL{Scheme: "postgres", User: url.User(s.at.User), Host: net.JoinHostPort(s.at.Host, strconv.Itoa(int(s.at.Port))), Path: "/" + s.at.Database, RawQuery: "sslmode=disable"}
	s.keys = file
	s.server = []string{"--database=" + u.String(), "--database-password-file=" + s.file("password"), "--database-key-file=" + file}
}

// elsewhere is the site as another machine has it, with a key file of its own that
// is not there yet.
func (s *serverSite) elsewhere() *serverSite {
	there := &serverSite{site: &site{t: s.t, dir: s.dir, signIn: s.signIn}, at: s.at}
	there.keepsKeys(filepath.Join(s.t.TempDir(), "meshi.key"))
	return there
}

func (s *serverSite) sql(text string) {
	s.t.Helper()
	if err := testpostgres.Run(s.at, text); err != nil {
		s.t.Fatal(err)
	}
}

// meta is a column of the row that says which key seals.
func (s *serverSite) meta(column string) (value string) {
	s.t.Helper()
	db, err := testpostgres.Open(s.at)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.QueryRowContext(s.t.Context(), `SELECT `+column+`::text FROM meta`).Scan(&value); err != nil {
		s.t.Fatal(err)
	}
	return value
}

func (s *serverSite) read(file string) string {
	s.t.Helper()
	text, err := os.ReadFile(file)
	if err != nil {
		s.t.Fatal(err)
	}
	return string(text)
}

func (s *serverSite) write(file, text string) {
	s.t.Helper()
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

// answers are what a person types, one after the other, and before each of them
// something else happens, if it is not nil.
type answers struct {
	words  []string
	before []func()
}

func (a *answers) Read(p []byte) (int, error) {
	if len(a.words) == 0 {
		return 0, io.EOF
	}
	if before := a.before[0]; before != nil {
		before()
	}
	n := copy(p, a.words[0]+"\n")
	a.words, a.before = a.words[1:], a.before[1:]
	return n, nil
}

// types is want at a terminal, where a person types the words.
func (s *serverSite) types(a *answers, code int, out, errs string, args ...string) string {
	s.t.Helper()
	s.terminal, s.typed = true, a
	defer func() { s.terminal, s.typed = false, nil }()
	if a.before == nil {
		a.before = make([]func(), len(a.words))
	}
	got := s.want(code, out, errs, "", args...)
	if len(a.words) > 0 {
		s.t.Errorf("meshi %s has not asked for %q", strings.Join(args, " "), a.words)
	}
	return got
}

// noKeys checks that no command has said a key, or a secret.
func (s *serverSite) noKeys(files ...string) {
	s.t.Helper()
	secret := []string{lostValue, s.at.Password}
	for _, text := range files {
		for line := range strings.Lines(text) {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				secret = append(secret, line)
			}
		}
	}
	for _, one := range secret {
		if strings.Contains(s.said.String()+s.printed.String(), one) {
			s.t.Error("a secret or a key is in what the commands say, or in the audit log")
		}
	}
}

const (
	oneID     = `[0-9a-f]{8}`
	firstRun  = `This is the first of two runs\. The key ` + oneID + ` seals every secret, and nothing of an older change is left to do\.\n`
	secondRun = `This is the second of two runs\. The first one has added the new key ` + oneID + `, which nothing uses yet\.\n`
	// comesNow follows a first run, with a %s for who is connected.
	comesNow = `This was the first of two runs\. Before the second one:\n1\. Copy that file to every other machine [^\n]*\n%s` +
		`   A meshi that does not run now needs the key too, before it starts again\.\n` +
		`2\. A meshi reads the file again by itself, within 10s\. Who still lacks the key: meshi database check --database "postgres://[^\n]+" --database-password-file \S+ --database-key-file \S+[^\n]*\n` +
		`3\. Run this once more, on a machine that has the file\. Only that second run has the new key seal: meshi database rotate-key --database [^\n]*\n`
)

// TestPostgresRotateKey: a new key takes two runs, and who types the command learns
// each time which one this is, what is done and what comes next: on either machine,
// with and without a question, and after a run that was cut off.
func TestPostgresRotateKey(t *testing.T) {
	s := newServerSite(t)
	s.fleet()
	old, before := s.meta("seal_key"), s.read(s.keys)
	there := s.elsewhere()
	there.write(there.keys, before)

	// Whoever says no, or cannot be asked, changes nothing.
	const adds = `a new key is added to the key file \S+/meshi\.key, below what is there\. Nothing uses it before the second run`
	s.types(&answers{words: []string{"n"}}, 1, "", `^`+firstRun+`If you go on, `+adds+`\.\nGo on\? \[y/N\] meshi database rotate-key: nothing has changed\n$`, "database", "rotate-key")
	s.want(1, "", `^`+firstRun+`meshi database rotate-key: nothing has changed\. With --yes, `+adds+`\n$`, "", "database", "rotate-key")
	if s.read(s.keys) != before || s.meta("next_key") != "" {
		t.Error("a run without a yes has changed something")
	}

	out := s.types(&answers{words: []string{"y"}}, 0, `The new key `+oneID+` is in the key file \S+/meshi\.key\. Nothing uses it yet\.\n`+strings.Replace(comesNow, "%s", `   No meshi is connected now\.\n`, 1),
		firstRun+`.*`+` && `+`"event":"database\.key\.added","outcome":"success",`+byWhom+`,"source":\{\},"target":\{"kind":"Database","name":"postgres://[^"]+"\},"reason":"meshi database rotate-key","details":\{"keyID":"`+oneID+`","sealKeyID":"`+old+`"\}\}\n$`,
		"database", "rotate-key")
	added := regexp.MustCompile(oneID).FindString(out)
	if s.meta("next_key") != added || s.meta("seal_key") != old || !strings.HasPrefix(s.read(s.keys), before) {
		t.Errorf("the next key is %s, want %s", s.meta("next_key"), added)
	}
	s.want(0, `.*Note:      the key `+added+` comes next: the second run of 'meshi database rotate-key' has it seal, once every meshi has it\n.*`, `^$`, "", "database", "check")
	there.want(0, `.*Note:      the key `+added+` comes next: [^\n]*\. The key file here lacks it\n.*`, `^$`, "", "database", "check")

	// A meshi runs on the other machine, whose file is the old one: --yes does not
	// go past that.
	there.store(func(client.Client) {
		s.want(1, "", `^meshi database rotate-key: this is the second of two runs, and the new key `+added+` cannot seal yet: not every meshi that is connected to the database has it\. `+
			`Copy the key file \S+/meshi\.key, or its line with the new key, to these machines: \S+ [^\n]*\. A meshi reads the file again within 10s\. Then run this command again\.`, "", "database", "rotate-key", "--yes")
		s.want(0, `.*comes next: [^\n]*\. Connected, and without it: \S+ [^\n]*\n.*`, `^$`, "", "database", "check")
		there.write(there.keys, s.read(s.keys))
		for end := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
			if _, out, _ := s.run("", "database", "check"); strings.Contains(out, "Every meshi that is connected has it") {
				break
			}
			if time.Now().After(end) {
				t.Fatal("the meshi does not read the key file again")
			}
		}
		seals := `the new key ` + added + ` seals from now on, for every meshi on the database at once, and all secrets are encrypted with it again`
		there.types(&answers{words: []string{"n"}}, 1, "", `^`+secondRun+`Connected now, and with the new key: \S+ [^\n]*\nIs a meshi missing there, as it does not run now\? [^\n]*\n`+
			`Backups until now need the key `+old+`: keep a copy of the key file with them\.\nIf you go on, `+seals+`\.\nGo on\? \[y/N\] meshi database rotate-key: nothing has changed\n$`, "database", "rotate-key")
	})
	if s.meta("seal_key") != old {
		t.Error("a refused run has changed the key")
	}
	secrets := s.count()
	s.want(0, `This was the second of two runs, and the change of the key is done: the key `+added+` seals now, for every meshi on the database\.\n`+strconv.Itoa(secrets)+` secrets have been encrypted with it again\.\n`+
		`Nothing in the database needs the old key `+old+` any more: its line can go out of the key file of every machine\. Before that, keep a copy with the backups until now, which need it\.\n`+
		`A meshi that did not run just now needs the new key before it starts: copy the key file to its machine\.\n`+
		`Make a new backup of the database now, and keep a copy of the key file in another place\.\n`,
		`^\{[^\n]*"event":"database\.key\.rotated","outcome":"success",`+byWhom+`,[^\n]*"details":\{"keyID":"`+added+`","secrets":"`+strconv.Itoa(secrets)+`","unneeded":"`+old+`"\}\}\n$`, "", "database", "rotate-key", "--yes")
	if s.meta("seal_key") != added || s.meta("next_key") != "" {
		t.Errorf("the database seals with %s, and the next key is %q", s.meta("seal_key"), s.meta("next_key"))
	}
	s.want(0, `.*Note:      nothing in the database needs this key in the key file here: `+old+` \(line 2\)\. An old one goes with the backups that need it, and can leave the file then\. [^\n]*\n.*`, `^$`, "", "database", "check")

	// The next change breaks off in its second run. The old keys are named before a
	// new one is added.
	s.types(&answers{words: []string{"yes"}}, 0, `The new key .*`, `^`+firstRun+`The key file \S+ has a key that nothing in the database needs: `+old+` \(line 2\)\. [^\n]* answer no, and name that one with --new-key=ID\.\nIf you go on, `, "database", "rotate-key")
	third := s.meta("next_key")
	s.sql(`UPDATE meta SET seal_key = next_key`)
	s.want(0, `.*Note:      a change of the key is not finished: the key `+third+` seals, and there are still secrets under the key `+added+`\. 'meshi database rotate-key' goes on\n.*`, `^$`, "", "database", "check")
	s.want(1, "", `^meshi database rotate-key: the last change of the key is not finished: the key `+third+` seals, [^\n]*Run this command without --new-key first`, "", "database", "rotate-key", "--new-key="+old)
	there.want(1, "", `under the key `+third+`, which is not in the key file \S+: add the line of that key, `, "", "database", "rotate-key")
	// A file without the key that seals: another one in it may be the only copy.
	there.want(1, `.*Note:      nothing in the database needs this key in the key file here: `+old+` \(line 2\)\. Keep its line, for no other file may have it\. [^\n]*'meshi database forget-key --new-key=ID'\n.*`, `.*`, "", "database", "check")
	there.write(there.keys, s.read(s.keys))
	there.want(0, `The second run of the last change was cut off, and this one goes on there: the key `+third+` seals\.\nThe change of the key is done: the key `+third+` seals now, .* the old keys `+old+`, `+added+` any more: their lines can go .*`,
		`"event":"database\.key\.rotated"`, "", "database", "rotate-key")

	s.noKeys(s.read(s.keys))
	there.noKeys(s.read(s.keys))
}

// count is the number of Secrets.
func (s *serverSite) count() (n int) {
	s.t.Helper()
	db, err := testpostgres.Open(s.at)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.QueryRowContext(s.t.Context(), `SELECT count(*) FROM objects WHERE sealed IS NOT NULL`).Scan(&n); err != nil {
		s.t.Fatal(err)
	}
	return n
}

// TestPostgresRotateKeyMeanwhile: a yes to the first run does nothing else, when
// somebody has done that one while the question stood there.
func TestPostgresRotateKeyMeanwhile(t *testing.T) {
	s := newServerSite(t)
	there := s.elsewhere()
	there.write(there.keys, s.read(s.keys))
	old := s.meta("seal_key")
	meanwhile := func() {
		there.want(0, `The new key .*`, `database\.key\.added`, "", "database", "rotate-key", "--yes")
		s.write(s.keys, there.read(there.keys))
	}
	s.types(&answers{words: []string{"y", "n"}, before: []func(){meanwhile, nil}}, 1, "", `^`+firstRun+`.*Go on\? \[y/N\] Nothing has changed by that answer: somebody else has gone on with the change of the key\. So read this once more\.\n`+secondRun+`.*Go on\? \[y/N\] meshi database rotate-key: nothing has changed\n$`, "database", "rotate-key")
	if s.meta("seal_key") != old || len(regexp.MustCompile(`(?m)^[^#\n]+$`).FindAllString(s.read(s.keys), -1)) != 2 {
		t.Errorf("the database seals with %s", s.meta("seal_key"))
	}
	// And the other way round: somebody has done the second one.
	other := func() {
		there.want(0, `This was the second of two runs.*`, `database\.key\.rotated`, "", "database", "rotate-key", "--yes")
	}
	s.types(&answers{words: []string{"y", "n"}, before: []func(){other, nil}}, 1, "", `^`+secondRun+`.*Go on\? \[y/N\] Nothing has changed by that answer: [^\n]*\n`+firstRun+`.*Go on\? \[y/N\] meshi database rotate-key: nothing has changed\n$`, "database", "rotate-key")
	if s.meta("next_key") != "" {
		t.Errorf("the next key is %s", s.meta("next_key"))
	}
	s.noKeys(s.read(s.keys))
}

// TestPostgresRotateKeyByHand: where a tool writes the key file, a person adds the
// line and names the key. No key is taken that was not named, and none is repeated.
func TestPostgresRotateKeyByHand(t *testing.T) {
	s := newServerSite(t)
	old := s.meta("seal_key")
	one, two := strings.Repeat("A", 43)+"=", strings.Repeat("B", 42)+"A="
	s.write(s.keys, s.read(s.keys)+one+"\n"+two+"\n")
	ids := regexp.MustCompile(`needs this key in the key file here: (\w+) \(line 3\), (\w+) \(line 4\)\.`).FindStringSubmatch(s.want(0, `.*`, `^$`, "", "database", "check"))
	if ids == nil {
		t.Fatal("the check does not name the keys")
	}
	// It is refused before anybody is asked, or told what --yes would do: so the key
	// itself is not repeated there.
	refused := func(why, wrong string) {
		t.Helper()
		s.want(1, "", `^meshi database rotate-key: `+why+`[^\n]*\n$`, "", "database", "rotate-key", "--yes", "--new-key="+wrong)
		s.want(1, "", `^meshi database rotate-key: `+why+`[^\n]*\n$`, "", "database", "rotate-key", "--new-key="+wrong)
		s.types(&answers{}, 1, "", `^meshi database rotate-key: `+why+`[^\n]*\n$`, "database", "rotate-key", "--new-key="+wrong)
	}
	for _, wrong := range []string{one, two, "x", old + "0"} {
		refused(`that is no id of a key, `, wrong)
		s.want(1, "", `^meshi database forget-key: that is no id of a key, `, "", "database", "forget-key", "--new-key="+wrong)
	}
	s.want(2, "", `there is an argument that it does not take|it needs no arguments`, "", "database", "rotate-key", "--yes", one)
	refused(`the key `+old+` is the one that seals already`, old)
	refused(`the key file \S+ has no key 0a1b2c3d: it has the key `, "0a1b2c3d")
	if s.meta("next_key") != "" {
		t.Errorf("the next key is %s", s.meta("next_key"))
	}

	before := s.read(s.keys)
	s.types(&answers{words: []string{"y"}}, 0, `The key `+ids[1]+`, which the key file \S+ has, is the next one\. Nothing uses it yet\.\nThis was the first of two runs\. .*1\. The key file of every machine with a meshi on the database needs the line of that key, below the lines that are there\.\n.*`,
		`^`+firstRun+`The key file \S+ has these keys that nothing in the database needs: `+ids[1]+` \(line 3\), `+ids[2]+` \(line 4\)\.\n`+
			`If you go on, the key `+ids[1]+` in the key file \S+ is the next one, and seals from the second run on\. Be sure that it is the line that was just added at the end, and not an old key, which others may have\.\n && "event":"database\.key\.added"`,
		"database", "rotate-key", "--new-key="+ids[1])
	// Once more it is no second run, also with --yes.
	s.want(0, `The key `+ids[1]+` is the next one already\.\nThis was the first of two runs\. .*`, `^$`, "", "database", "rotate-key", "--yes", "--new-key="+ids[1])
	if s.meta("next_key") != ids[1] || s.meta("seal_key") != old || s.read(s.keys) != before {
		t.Errorf("the next key is %s, and %s seals", s.meta("next_key"), s.meta("seal_key"))
	}
	// Another one takes its place, once somebody says so.
	s.types(&answers{words: []string{"y"}}, 0, `The key `+ids[2]+`, [^\n]*\nIt takes the place of the key `+ids[1]+`, with which a change had begun\.\n.*`, `A change has begun with the key `+ids[1]+`, which encrypts nothing yet: the key `+ids[2]+` takes its place\.\n`, "database", "rotate-key", "--new-key="+ids[2])
	s.want(0, `This was the second of two runs, .* the key `+ids[2]+` seals now, .*`, `"keyID":"`+ids[2]+`"`, "", "database", "rotate-key", "--yes")
	if s.meta("seal_key") != ids[2] {
		t.Errorf("the key %s seals", s.meta("seal_key"))
	}
	s.noKeys(s.read(s.keys))
}

// TestNewKeyInFile: a database in a file knows no --new-key.
func TestNewKeyInFile(t *testing.T) {
	s := newSite(t)
	id := s.keyID()
	for _, name := range []string{"rotate-key", "forget-key"} {
		s.want(1, "", `^meshi database `+name+`: --new-key is for a database on a PostgreSQL server; here, meshi makes the new key itself: leave it out\n$`, "", "database", name, "--yes", "--new-key="+id)
	}
	if s.keyID() != id {
		t.Error("the key has changed")
	}
}

// TestPostgresForgetKey: the list has the names of what is lost, as with a database
// in a file, and the way to a backup. Nothing goes before a person has typed the
// word. Then the new key file has to go to the other machines.
func TestPostgresForgetKey(t *testing.T) {
	s := newServerSite(t)
	s.fleet()
	id, key := s.meta("seal_key"), s.read(s.keys)
	there := s.elsewhere()

	s.want(1, "", `^meshi database forget-key: the key is not lost: the key file \S+/meshi\.key has every key that the database needs, the key `+id+`\.`, "", "database", "forget-key", "--yes")
	there.want(1, "", `and the key file \S+/meshi\.key does not exist: copy the key file of another meshi on this database there, or put it back from its backup\. `+
		`Only when no machine and no backup has a copy of the key: see 'meshi help database forget-key'`, "", "user", "list")
	s.store(func(client.Client) {
		there.want(1, "", `^meshi database forget-key: the key is not lost: the database needs the key `+id+`, and a meshi that is connected to it has that: \S+ `, "", "database", "forget-key", "--yes")
	})
	if err := os.Remove(s.keys); err != nil {
		t.Fatal(err)
	}

	const secrets = 13 // those of the file, and the shared tokens
	others := strings.Replace(lostOthers, `  the secret meshi/`, `  the shared tokens for the API and the UI: where people sign in with them, the next start of meshi makes new ones\n  the secret meshi/`, 1)
	list := `^The database postgres://\S+ needs the key ` + id + `, and there is no key file \S+/meshi\.key\.\n` +
		`First look for a copy of the file that has it: on every other machine that has or had a meshi on this database, also on one that is switched off, [^\n]*\n` +
		`Without the key, nobody can read these any more:\n` + lostList + others +
		`In the rescue system, [^\n]*: default/robot-main-1002 \(db-1\)\.\n` +
		`With an operation under way, [^\n]*: default/cloud-a-1003\.\n` +
		`No copy of the database is kept beside it\. Make a backup now, in another window, before you go on:\n` +
		`  pg_dump --format=custom --file='meshi-before-forget-key\.dump' 'postgres://[^\n]+'\n` +
		`If the lost key turns up after all, that brings everything back, together with it: [^\n]*\n`
	goes := `what is listed above is deleted \(13 secrets\), and has to be entered anew\. Everything else stays: 4 accounts, 4 hosts, 3 users\. Only your own backup has the database until now`
	s.want(1, "", list+`meshi database forget-key: nothing has changed\. With --yes, `+goes+`\n$`, "", "database", "forget-key")
	for _, no := range []string{"y", "yes", "forget it", ""} {
		s.types(&answers{words: []string{no}}, 1, "", list+`If you go on, `+goes+`\.\nType forget to go on: meshi database forget-key: nothing has changed\n$`, "database", "forget-key")
	}
	if _, err := os.Stat(s.keys); err == nil || s.count() != secrets || s.meta("seal_key") != id {
		t.Errorf("without the word there are %d secrets, and the key file %v", s.count(), err)
	}

	// While the question stands there, somebody has found the key, and used it: the
	// list is another one, and has to be read again.
	meanwhile := func() {
		s.write(s.keys, key)
		s.store(func(c client.Client) { create(t, c, secretOf("default", "of-this-moment", nil, "value")) })
		if err := os.Remove(s.keys); err != nil {
			t.Fatal(err)
		}
	}
	s.types(&answers{words: []string{"forget", "no"}, before: []func(){meanwhile, nil}}, 1, "", list+`.*Type forget to go on: Nothing has changed by that answer: something else is lost now than what was listed\. So read this once more\.\n.* secret default/of-this-moment.*\(14 secrets\).*Type forget to go on: meshi database forget-key: nothing has changed\n$`, "database", "forget-key")
	if s.count() != secrets+1 {
		t.Errorf("there are %d secrets", s.count())
	}

	out := s.types(&answers{words: []string{"forget"}}, 0, `14 secrets have been deleted, which nobody could open without the key `+id+`\. Everything else is as it was: 4 accounts, 4 hosts, 3 users\.\n`+
		`The key `+oneID+` in the file \S+/meshi\.key is the new one\. Copy that file to every other machine with a meshi on the database now, before its meshi starts: without it, or with an older file, a meshi does not start\. Keep an older key file that is there under another name: it may have the lost key\.\n`+
		`(?:The file belongs to root, [^\n]*\n)?`+
		`Keep a copy of the key file, in another place than the backups of the database\. If the lost key turns up, put your backup from before back, and add the line of that key to the key file, below what is there\.\n`+
		`Then start meshi on every machine, and enter these anew:\n`+
		`.*Users: 'meshi user reset-password NAME --reason WHY' for an administrator, who resets the others in the UI\.\n.*`+
		`Shared tokens: the old ones are gone\. [^\n]*'meshi token show admin'\. [^\n]*\n`,
		`"event":"database\.key\.forgotten","outcome":"success",`+byWhom+`,"source":\{\},"target":\{"kind":"Database","name":"postgres://[^"]+"\},"reason":"meshi database forget-key","details":\{"keyID":"`+id+`","newKeyID":"`+oneID+`","secrets":"14"\}\}\n$`,
		"database", "forget-key")
	made := s.meta("seal_key")
	if made == id || !strings.Contains(out, "The key "+made+" in the file") || s.count() != 0 {
		t.Errorf("the key %s seals, and there are %d secrets", made, s.count())
	}

	// Once more, here and on the other machine.
	s.want(0, `Nothing is left to do here: the key file \S+/meshi\.key has the key that this command has made in place of the lost key `+id+`, and the database seals with it\.\nEvery machine [^\n]*\n`, `^$`, "", "database", "forget-key", "--yes")
	for _, args := range [][]string{{"database", "forget-key"}, {"database", "forget-key", "--yes"}} {
		there.want(1, "", `^meshi database forget-key: the database needs the key `+made+`, and nothing is encrypted with it yet\. So it is a new one, most likely from another machine, [^\n]*Copy the key file from there to \S+\. Only when no machine has it: [^\n]*\n$`, "", args...)
	}
	there.write(there.keys, key)
	there.want(1, "", `^meshi database forget-key: the key file \S+ is not the one of this database: it has the key `+id+`, and the database needs the key `+made+`\. .*add the line of that key to this one, from another machine [^\n]*Keep the lines that are there: a key that was given up as lost may be among them`, "", "database", "forget-key", "--yes")
	// Only when a person has made another key and names it.
	there.write(there.keys, strings.Repeat("A", 43)+"=\n")
	_, _, errs := there.run("", "database", "forget-key")
	named := regexp.MustCompile(`it has the key (\w+)|$`).FindStringSubmatch(errs)[1]
	there.want(1, "", `Nothing is encrypted with the key, so nothing is lost without it\. When somebody has just run this command on another machine, it is the new key from there: copy the key file from that machine, and all is well\.\n`+
		`The key `+named+` in the key file \S+ seals from then on\.\nmeshi database forget-key: nothing has changed\. With --yes, the database takes another key in the place of that one\. No secret goes\.`, "", "database", "forget-key", "--new-key="+named)
	there.write(there.keys, s.read(s.keys))
	there.want(0, `.*alice +NoCredentials .*bob +NoCredentials .*`, `^$`, "", "user", "list")

	// The next start makes shared tokens.
	s.store(func(c client.Client) {
		var all corev1.SecretList
		if err := c.List(t.Context(), &all); err != nil || !slices.ContainsFunc(all.Items, func(o corev1.Secret) bool { return o.Name == "meshi-api-tokens" }) {
			t.Errorf("there are %d secrets, and no tokens (%v)", len(all.Items), err)
		}
	})
	s.noKeys(key, s.read(s.keys))
	there.noKeys(key, s.read(s.keys))
}
