// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/internal/testpostgres"
)

// checkOf is a check of the database of opts, whose shared tokens are in the
// Secret "tokens".
func checkOf(t *testing.T, opts Options) *Report {
	t.Helper()
	r, err := CheckPostgres(t.Context(), ServerCheck{Postgres: *opts.Postgres, KeyFile: opts.KeyFile, Tokens: types.NamespacedName{Namespace: testNamespace, Name: "tokens"}, Log: opts.Log})
	must(t, err)
	checkNotPlanted(t, "the report", strings.Join(slices.Concat(r.Problems, r.Server.Notes), "\n"))
	return r
}

func wantProblems(t *testing.T, r *Report, want ...string) {
	t.Helper()
	if len(r.Problems) != len(want) {
		t.Errorf("the problems are %q, want %q", r.Problems, want)
		return
	}
	for i, one := range want {
		wantText(t, r.Problems[i], one)
	}
}

// TestCheckPostgres: it finds nothing in a good database, says what the server
// is, and changes nothing, beside a meshi that runs.
func TestCheckPostgres(t *testing.T) {
	log := &logLines{}
	opts := postgresOptions(t)
	opts.Log = log.logger()
	if _, err := CheckPostgres(t.Context(), ServerCheck{Postgres: *opts.Postgres, KeyFile: opts.KeyFile}); !errors.Is(err, ErrNoTables) {
		t.Errorf("an empty database: %v", err)
	}
	s := openTest(t, opts)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), newSecret("tokens", planted)))
	must(t, c.Create(t.Context(), newHost("robot-main-1")))
	seals, _ := keysOf(t, opts)
	dump := func() string {
		t.Helper()
		text, err := testpostgres.Dump(databaseOf(opts.Postgres))
		must(t, err)
		return text
	}
	eventually(t, "the session shows the key", func() bool {
		return strings.Contains(query(t, databaseOf(opts.Postgres), `SELECT string_agg(application_name, ' ') FROM pg_stat_activity WHERE datname = current_database()`), seals)
	})
	before := dump()
	r := checkOf(t, opts)
	wantProblems(t, r)
	if now := dump(); now != before {
		t.Errorf("the check has changed the database from\n%s\nto\n%s", before, now)
	}
	got := *r.Server
	if len(got.Notes) != 0 || got.Moved || !got.LostAt.IsZero() || got.Standby || got.Fsync == "" || got.Version == "" || got.SealKey != seals ||
		got.Ahead.Abs() > 5*time.Second || time.Since(got.TokensWritten).Abs() > time.Minute || !strings.HasPrefix(got.Way, "no TLS") {
		t.Errorf("the server is %+v", got)
	}
	if len(got.Meshis) != 1 {
		t.Errorf("%q are connected, want one", got.Meshis)
	}
	if connected, err := ConnectedMeshis(t.Context(), *opts.Postgres, opts.Log); err != nil || !slices.Equal(connected, got.Meshis) {
		t.Errorf("%q are connected, %v", connected, err)
	}
	if r.File != opts.Postgres.String() || r.Size == 0 || r.Kinds["secrets"] != 1 || len(r.Keys) != 1 || r.Keys[0] != (KeyUse{ID: seals, InFile: true, Secrets: 1}) {
		t.Errorf("the report is %+v", r)
	}
	closeTest(t, s)
	if r := checkOf(t, opts); len(r.Server.Meshis) != 0 {
		t.Errorf("%q are connected, want nobody", r.Server.Meshis)
	}
}

// TestCheckPostgresKeys: a key that is missing here, or on a machine where
// meshi runs, and a Secret that somebody has changed.
func TestCheckPostgresKeys(t *testing.T) {
	opts := postgresOptions(t)
	s := openTest(t, opts)
	c := newClient(t, s)
	seals, _ := keysOf(t, opts)
	elsewhereHere := machine(t, opts)
	// The key is needed although nothing is sealed yet.
	wantProblems(t, checkOf(t, elsewhereHere), "the database has secrets under the key "+seals+", and the key file "+elsewhereHere.KeyFile+" does not exist: "+adviceKeyFile)
	noFile(t, elsewhereHere.KeyFile)
	must(t, c.Create(t.Context(), newSecret("a", planted)))
	must(t, c.Create(t.Context(), newSecret("b", planted)))
	putKeys(t, elsewhereHere, base64Key(t)+"\n")
	r := checkOf(t, elsewhereHere)
	wantProblems(t, r, "the database has secrets under the key "+seals+", which is not in the key file "+elsewhereHere.KeyFile+": "+adviceKeyLine)
	if len(r.Keys) != 2 || r.Keys[1] != (KeyUse{ID: seals, Secrets: 2}) {
		t.Errorf("the keys are %+v", r.Keys)
	}
	must(t, os.WriteFile(elsewhereHere.KeyFile, []byte(planted), 0o600))
	wantProblems(t, checkOf(t, elsewhereHere), "the database's key file: "+elsewhereHere.KeyFile+", line 1: not a key in base64")

	_, err := elsewhere(t, opts).ExecContext(t.Context(), `SELECT set_config('application_name', 'meshi aaaaa.1 11111111 web9 v1', false)`)
	must(t, err)
	r = checkOf(t, opts)
	wantProblems(t, r, "not every meshi has the key "+seals+", with which the database seals. Copy the key file "+opts.KeyFile+" to: web9")
	if len(r.Server.Meshis) != 2 {
		t.Errorf("%q are connected, want two", r.Server.Meshis)
	}
	closeTest(t, s)

	changeUnopened(t, opts, `UPDATE objects SET sealed = (SELECT sealed FROM objects WHERE name = 'b') WHERE name = 'a'`)
	r = checkOf(t, opts)
	if len(r.Problems) != 2 {
		t.Fatalf("the problems are %q", r.Problems)
	}
	wantText(t, r.Problems[0], "1 secrets do not open with their key, as somebody has changed them in the database: "+testNamespace+"/a")
}

// TestCheckPostgresServer: what an administrator of the server should hear of.
func TestCheckPostgresServer(t *testing.T) {
	opts := postgresOptions(t)
	closeTest(t, openTest(t, opts))
	server, err := testpostgres.Server()
	must(t, err)
	server.Database = opts.Postgres.Database
	owner := databaseOf(opts.Postgres)

	must(t, testpostgres.Run(server, `ALTER ROLE `+owner.User+` CREATEDB REPLICATION`, `GRANT pg_read_all_data TO `+owner.User, `GRANT UPDATE ON objects TO PUBLIC`,
		`ALTER DATABASE `+owner.Database+` SET synchronous_commit = off`))
	r := checkOf(t, opts)
	wantProblems(t, r)
	notes := strings.Join(r.Server.Notes, "\n")
	wantText(t, notes, "synchronous_commit is off", "the role "+owner.User+" has more rights on the server than meshi needs", "CREATEDB", "REPLICATION", "pg_read_all_data", "every role (PUBLIC)")
	if len(r.Server.Notes) != 3 {
		t.Errorf("the notes are\n%s", notes)
	}
	// The superuser of this server is none of meshi's.
	admin := opts
	admin.Postgres = onServer(server)
	wantText(t, strings.Join(checkOf(t, admin).Server.Notes, "\n"), "it is a superuser", "others than the role "+server.User+" can write in meshi's tables", owner.User)

	must(t, testpostgres.Run(server, `ALTER DATABASE `+owner.Database+` SET synchronous_commit = on`))
	changeUnopened(t, opts, `UPDATE meta SET object_version = object_version - 1`)
	wantText(t, strings.Join(checkOf(t, opts).Server.Notes, "\n"), "it is that of an older meshi")
	changeUnopened(t, opts, `UPDATE meta SET object_version = object_version + 2`)
	wantProblems(t, checkOf(t, opts), "a newer meshi has written it")
	changeUnopened(t, opts, `UPDATE meta SET object_version = object_version - 1`)
	changeUnopened(t, opts, `ALTER TABLE owners DROP CONSTRAINT owners_pkey`)
	wantProblems(t, checkOf(t, opts), "a backup is being put back, or that was broken off")
}

// TestCheckPostgresOthers: whoever can write in the tables is named, in
// whatever way he got there, and that everybody may connect.
func TestCheckPostgresOthers(t *testing.T) {
	var made []string
	t.Cleanup(func() { // after that of the database, which has rights of theirs
		if len(made) > 0 {
			server, err := testpostgres.Server()
			must(t, err)
			must(t, testpostgres.Run(server, `DROP ROLE IF EXISTS `+strings.Join(made, ", ")))
		}
	})
	opts := postgresOptions(t)
	closeTest(t, openTest(t, opts))
	server, err := testpostgres.Server()
	must(t, err)
	server.Database = opts.Postgres.Database
	owner := opts.Postgres.User
	role := func(what string) string { return owner + "_" + what }
	for _, what := range []string{"reader", "member", "given", "column", "trigger", "group"} {
		made = append(made, role(what))
		must(t, testpostgres.Run(server, `CREATE ROLE `+role(what)))
	}
	for _, step := range []struct {
		do   string
		want string
	}{
		{`GRANT SELECT ON ALL TABLES IN SCHEMA public TO ` + role("reader"), ""},
		{`GRANT ` + owner + ` TO ` + role("member"), "member"},
		{`GRANT pg_write_all_data TO ` + role("given"), "given, member"},
		{`GRANT UPDATE (data) ON objects TO ` + role("column"), "column, given, member"},
		{`REVOKE pg_write_all_data FROM ` + role("given") + `; GRANT TRIGGER ON meta TO ` + role("trigger"), "column, member, trigger"},
		{`GRANT DELETE ON owners TO ` + role("group") + `; GRANT ` + role("group") + ` TO ` + role("reader"), "column, group, member, reader, trigger"},
	} {
		must(t, testpostgres.Run(server, step.do))
		r := checkOf(t, opts)
		wantProblems(t, r)
		var names []string
		for name := range strings.SplitSeq(step.want, ", ") {
			names = append(names, role(name))
		}
		want := []string{"others than the role " + owner + " can write in meshi's tables, and so are its administrators: " + strings.Join(names, ", ")}
		if step.want == "" {
			want = nil
		}
		if !slices.Equal(r.Server.Notes, want) {
			t.Errorf("after %s the notes are\n%s\nwant\n%s", step.do, strings.Join(r.Server.Notes, "\n"), want)
		}
	}
	must(t, testpostgres.Run(server, `GRANT CONNECT ON DATABASE `+opts.Postgres.Database+` TO PUBLIC`))
	wantText(t, strings.Join(checkOf(t, opts).Server.Notes, "\n"), "every role that the server lets in may connect to this database",
		"REVOKE CONNECT, TEMPORARY ON DATABASE "+opts.Postgres.Database+" FROM PUBLIC;")
}

// TestCheckPostgresEmpty: a database that is empty, and that no meshi could
// make its tables in: to start the service would not help.
func TestCheckPostgresEmpty(t *testing.T) {
	opts := postgresOptions(t)
	server, err := testpostgres.Server()
	must(t, err)
	name := opts.Postgres.Database
	must(t, testpostgres.Run(server, `DROP DATABASE `+name, `CREATE DATABASE `+name+` OWNER `+opts.Postgres.User+` TEMPLATE template0 ENCODING 'LATIN1' LC_COLLATE 'C' LC_CTYPE 'C'`))
	r := checkOf(t, opts)
	wantProblems(t, r, "the encoding of the database is LATIN1, and meshi needs UTF8")
	wantText(t, strings.Join(r.Server.Notes, "\n"), "it is empty: a meshi that starts makes the tables, once the problems are gone")
}

// TestIdentifier: a name that a person copies into SQL is that name, also when
// SQL has the word for something else.
func TestIdentifier(t *testing.T) {
	for name, want := range map[string]string{
		"meshi": `meshi`, "meshi_restored": `meshi_restored`, "meshi2": `meshi2`, "order": `"order"`, "user": `"user"`, "fleet": `"fleet"`, "Meshi": `"Meshi"`,
		"meshi-test": `"meshi-test"`, "meshi test": `"meshi test"`, `a"b`: `"a""b"`, "2meshi": `"2meshi"`, "meshiü": `"meshiü"`,
	} {
		if got := Identifier(name); got != want {
			t.Errorf("%s is %s, want %s", name, got, want)
		}
	}
}

// TestCheckPostgresMoved: after a standby has taken over, or a backup was put
// back, the check knows that, before and after a meshi has written.
func TestCheckPostgresMoved(t *testing.T) {
	old := startServer(t)
	opts := old.options()
	s := openTest(t, opts)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), newSecret("tokens", planted)))
	must(t, testpostgres.Run(old.Superuser, `ALTER SYSTEM SET synchronous_standby_names = 'nobody'`, `SELECT pg_reload_conf()`))
	eventually(t, "the server waits for a standby", func() bool {
		return query(t, old.Superuser, `SELECT current_setting('synchronous_standby_names')`) == "nobody"
	})
	wantProblems(t, checkOf(t, opts), "every write waits for a standby (synchronous_standby_names), and none is connected")
	must(t, testpostgres.Run(old.Superuser, `ALTER SYSTEM RESET synchronous_standby_names`, `SELECT pg_reload_conf()`))

	standby := old.standby()
	old.follows(standby)
	eventually(t, "the server has a follower", func() bool { return checkOf(t, opts).Server.Followers == 1 })
	wantProblems(t, checkOf(t, opts.on(standby)), "this server is a standby, and takes no writes")
	closeTest(t, s)
	if _, err := lossNow(t, opts.on(standby), ""); err == nil || !strings.Contains(err.Error(), "this server is a standby, and takes no writes: name the one that does") {
		t.Errorf("a lost key on a standby: %v", err)
	}
	last := query(t, databaseOf(opts.Postgres), `SELECT max(written)::text FROM commits`)
	// With both in the URL the check finds the one that takes writes. When that is
	// gone, and the other one is a standby still, the URL is right as it is.
	both, second := *opts.Postgres, opts.on(standby).Postgres
	both.Others = []PostgresServer{{Host: second.Host, Port: second.Port}}
	withBoth := opts
	withBoth.Postgres = &both
	wantProblems(t, checkOf(t, withBoth))
	must(t, old.Stop(true))
	wantProblems(t, checkOf(t, withBoth), "this server is a standby, and meshi finds no server in the URL that takes writes: make one of them the primary")
	standby.takesOver()
	wantProblems(t, checkOf(t, withBoth))
	now := opts.on(standby)
	r := checkOf(t, now)
	wantProblems(t, r)
	if !r.Server.Moved || !r.Server.LostAt.IsZero() || r.Server.TokensWritten.IsZero() || strconv.FormatInt(r.Server.LastWrite.Unix(), 10) != last {
		t.Errorf("the server is %+v", *r.Server)
	}
	s = openTest(t, now)
	c = newClient(t, s)
	must(t, c.Create(t.Context(), newHost("robot-main-1")))
	r = checkOf(t, now)
	if r.Server.Moved || r.Server.LostAt.IsZero() || !r.Server.TokensWritten.Before(r.Server.LostAt) || strconv.FormatInt(r.Server.LastWrite.Unix(), 10) != last {
		t.Errorf("after a write the server is %+v", *r.Server)
	}
	time.Sleep(1100 * time.Millisecond) // the rows count whole seconds
	var tokens corev1.Secret
	must(t, c.Get(t.Context(), client.ObjectKeyFromObject(newSecret("tokens", "")), &tokens))
	tokens.Data["password"] = []byte("another")
	must(t, c.Update(t.Context(), &tokens))
	if r := checkOf(t, now); !r.Server.TokensWritten.After(r.Server.LostAt) {
		t.Errorf("with new tokens the server is %+v", *r.Server)
	}

	// The database keeps the times of its writes for an hour. Then nobody knows
	// this one. A restart of the server begins a history, too, and loses nothing.
	must(t, testpostgres.Run(databaseOf(now.Postgres), `DELETE FROM commits WHERE rev < (SELECT history_began FROM meta)`))
	if r := checkOf(t, now); r.Server.LostAt.IsZero() || !r.Server.LastWrite.IsZero() {
		t.Errorf("without the old times the server is %+v", *r.Server)
	}
	closeTest(t, s)
	must(t, standby.Stop(false))
	must(t, standby.Start())
	must(t, newClient(t, openTest(t, now)).Create(t.Context(), newHost("robot-main-2")))
	if r := checkOf(t, now); r.Server.LostAt.IsZero() || !r.Server.LastWrite.IsZero() {
		t.Errorf("after a restart the server is %+v", *r.Server)
	}
}
