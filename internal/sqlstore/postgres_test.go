// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"crypto/tls"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

// elsewhere is a connection to the database of opts as another program has
// one.
func elsewhere(t *testing.T, opts Options) *sql.DB {
	t.Helper()
	db, err := testpostgres.Open(databaseOf(opts.Postgres))
	must(t, err)
	t.Cleanup(func() { must(t, db.Close()) })
	return db
}

// misledPostgres sets every variable that a PostgreSQL client knows, and
// puts the files that it reads into the home directory. Whoever follows one
// of them does not get to the database.
func misledPostgres(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	for name, text := range map[string]string{
		".pgpass":                    "*:*:*:*:" + planted + "\n",
		".pg_service.conf":           "[elsewhere]\nhost=elsewhere.invalid\npassword=" + planted + "\n",
		".postgresql/postgresql.crt": "no certificate",
		".postgresql/postgresql.key": "no key",
		".postgresql/root.crt":       "no certificate",
	} {
		file := filepath.Join(home, name)
		must(t, os.MkdirAll(filepath.Dir(file), 0o700))
		must(t, os.WriteFile(file, []byte(text), 0o600))
	}
	for _, v := range []string{"HOME", "USERPROFILE", "APPDATA"} {
		t.Setenv(v, home)
	}
	for name, value := range map[string]string{
		"PGHOST": "elsewhere.invalid", "PGHOSTADDR": "192.0.2.1", "PGPORT": "1", "PGDATABASE": "elsewhere", "PGUSER": "somebody",
		"PGPASSWORD": planted, "PGPASSFILE": filepath.Join(home, ".pgpass"),
		"PGSERVICE": "elsewhere", "PGSERVICEFILE": filepath.Join(home, ".pg_service.conf"), "PGSYSCONFDIR": home,
		"PGOPTIONS": "-c search_path=elsewhere", "PGAPPNAME": "elsewhere", "PGCONNECT_TIMEOUT": "1000", "PGTZ": "Asia/Tokyo",
		"PGCLIENTENCODING": "LATIN1", "PGDATESTYLE": "German", "PGTARGETSESSIONATTRS": "standby", "PGLOADBALANCEHOSTS": "random",
		"PGSSLMODE": "verify-full", "PGREQUIRESSL": "1", "PGSSLNEGOTIATION": "direct", "PGSSLCERT": filepath.Join(home, ".postgresql/postgresql.crt"),
		"PGSSLKEY": filepath.Join(home, ".postgresql/postgresql.key"), "PGSSLROOTCERT": filepath.Join(home, ".postgresql/root.crt"),
		"PGSSLCERTMODE": "require", "PGSSLSNI": "0", "PGSSLPASSWORD": planted, "PGREQUIREAUTH": "none", "PGCHANNELBINDING": "require",
		"PGGSSENCMODE": "require", "PGKRBSRVNAME": "elsewhere", "PGMINPROTOCOLVERSION": "3.2", "PGMAXPROTOCOLVERSION": "3.2",
	} {
		t.Setenv(name, value)
	}
}

// tlsOf says how c is checked: the certificate and its name, only the
// certificate, or nothing.
func tlsOf(c *tls.Config) string {
	switch {
	case c == nil:
		return "none"
	case !c.InsecureSkipVerify:
		return "checked for " + c.ServerName
	case c.VerifyPeerCertificate != nil || c.VerifyConnection != nil:
		return "checked for any name"
	}
	return "unchecked"
}

// configFields are what the driver is told, by the names of its fields,
// without functions.
func configFields(c *pgx.ConnConfig) map[string]string {
	out := map[string]string{"TLSConfig": tlsOf(c.TLSConfig), "passes on fatal errors": fmt.Sprint(c.OnPgError(nil, &pgconn.PgError{SeverityUnlocalized: "FATAL"}))}
	for _, v := range []reflect.Value{reflect.ValueOf(c.Config), reflect.ValueOf(*c)} {
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() && f.Type.Kind() != reflect.Func && !f.Anonymous && f.Name != "TLSConfig" {
				out[f.Name] = fmt.Sprintf("%v", v.Field(i))
			}
		}
	}
	return out
}

// TestPostgresEnvironment: the environment and the files of the home
// directory change nothing of what the driver is told. So a password that
// is wrong or missing stays so.
func TestPostgresEnvironment(t *testing.T) {
	for _, name := range os.Environ() {
		if name, _, _ := strings.Cut(name, "="); strings.HasPrefix(name, "PG") {
			t.Setenv(name, "") // so that it comes back after the test
			must(t, os.Unsetenv(name))
		}
	}
	at := Postgres{Host: "db.example.com", Port: 5433, User: "meshi", Database: "fleet"}
	quiet, err := at.config()
	must(t, err)
	want := configFields(quiet)
	misledPostgres(t)
	misled, err := at.config()
	must(t, err)
	if got := configFields(misled); !maps.Equal(got, want) {
		t.Errorf("the driver is told\n%v\nand without the variables\n%v", got, want)
	}
	for field, value := range map[string]string{
		"Host": "db.example.com", "Port": "5433", "User": "meshi", "Password": "", "Database": "fleet", "TLSConfig": "checked for db.example.com", "Fallbacks": "[]",
		"RuntimeParams": "map[client_encoding:UTF8]", "ConnectTimeout": connectTimeout.String(),
		"RequireAuth": "scram-sha-256,none,password,md5",
	} {
		if got, ok := want[field]; !ok || got != value {
			t.Errorf("%s is %q, want %q", field, got, value)
		}
	}
	left, err := filepath.Glob(filepath.Join(os.TempDir(), "meshi-service-*"))
	must(t, err)
	if len(left) > 0 {
		t.Errorf("%v are left", left)
	}
}

// TestPostgresMisled opens a database with all of that around it.
func TestPostgresMisled(t *testing.T) {
	log := &logLines{}
	opts := postgresOptions(t)
	opts.Log = log.logger()
	misledPostgres(t)
	s := openTest(t, opts)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), newHost("robot-main-1")))
	must(t, c.List(t.Context(), &v1alpha1.MeshiHostList{}))
	checkNotPlanted(t, "the log", log.String())
}

// TestPostgresPassword: the password works with every character, and is in
// no error, no line of the log and no metric, however the database fails.
func TestPostgresPassword(t *testing.T) {
	log := &logLines{}
	opts := postgresOptions(t)
	opts.Log = log.logger()
	server, err := testpostgres.Server()
	must(t, err)
	password := planted + ` '\%40@:/?#"ü`
	opts.Postgres.Password = password
	must(t, testpostgres.Run(server, `ALTER ROLE `+opts.Postgres.User+` PASSWORD '`+strings.ReplaceAll(password, `'`, `''`)+`'`))
	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newHost("robot-main-1")))

	// other is the database with something else about it.
	other := func(change func(p *Postgres)) Options {
		out := opts
		at := *opts.Postgres
		change(&at)
		out.Postgres = &at
		return out
	}
	for what, wrong := range map[string]struct {
		opts Options
		want string
	}{
		"the password":    {other(func(p *Postgres) { p.Password = planted }), "pg_hba.conf"},
		"the role":        {other(func(p *Postgres) { p.User = "nobody" }), "pg_hba.conf"},
		"the database":    {other(func(p *Postgres) { p.Database = "nothing" }), "make it first"},
		"the port":        {other(func(p *Postgres) { p.Port = 1 }), "refused"},
		"the host":        {other(func(p *Postgres) { p.Host = "elsewhere.invalid" }), "elsewhere.invalid"},
		"the Unix socket": {other(func(p *Postgres) { p.Host = t.TempDir() }), ".s.PGSQL."},
		// Everybody may connect to it, and make no tables in it.
		"another's database": {other(func(p *Postgres) { p.Database = "template1" }), adviceSchema},
	} {
		text := refused(t, wrong.opts)
		wantText(t, text, "opening the database postgres://", wrong.want)
		if strings.Contains(text, planted) {
			t.Errorf("the error about %s has the password: %s", what, text)
		}
	}
	must(t, testpostgres.Run(server, `ALTER ROLE `+opts.Postgres.User+` PASSWORD 'another'`))
	endSessions(t, opts)
	err = newClient(t, s).Create(t.Context(), newHost("robot-main-2"))
	if !apierrors.IsServiceUnavailable(err) {
		t.Errorf("error %v", err)
	}
	everything := []string{log.String(), fmt.Sprint(err), s.db.name(), strings.Join(slices.Collect(maps.Keys(gathered(t, s))), "\n")}
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		everything = append(everything, fmt.Sprintf(format, *opts.Postgres), fmt.Sprintf(format, opts.Postgres), fmt.Sprintf(format, opts))
	}
	logged, err := json.Marshal(opts.Postgres) // as a logger does with a structure
	must(t, err)
	for _, text := range append(everything, string(logged)) {
		if strings.Contains(text, planted) {
			t.Errorf("%q has the password", text)
		}
	}
}

// TestPostgresPasswordAsked: whoever answers at the address of the server gets
// neither the password nor something to guess it from, whatever he asks for.
func TestPostgresPasswordAsked(t *testing.T) {
	for what, asks := range map[string]string{
		"clear text": asksClearText,
		"MD5":        asksMD5,
	} {
		t.Run(what, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			must(t, err)
			said := make(chan string, 1)
			go func() {
				conn, err := ln.Accept()
				if err != nil {
					said <- err.Error()
					return
				}
				defer func() { _ = conn.Close() }()
				size := make([]byte, 4)
				_, _ = io.ReadFull(conn, size)
				_, _ = io.CopyN(io.Discard, conn, int64(binary.BigEndian.Uint32(size))-4) // who wants to connect
				_, _ = io.WriteString(conn, asks)
				rest, _ := io.ReadAll(conn)
				said <- string(rest)
			}()
			at := Postgres{Host: "127.0.0.1", Port: uint16(ln.Addr().(*net.TCPAddr).Port), User: "meshi", Password: planted, Database: "fleet"}
			text := refused(t, Options{Postgres: &at, KeyFile: filepath.Join(t.TempDir(), "meshi.key"), CRDs: meshiCRDs(t)})
			must(t, ln.Close())
			wantText(t, text, "require_auth")
			if rest := <-said; rest != "" {
				t.Errorf("he got %q", rest)
			}
		})
	}
}

// TestPostgresNoSecret: a credential is in the tables encrypted only, and
// once it is deleted not even so. (The server's own files keep it for a
// while.)
func TestPostgresNoSecret(t *testing.T) {
	opts := postgresOptions(t)
	s := openTest(t, opts)
	c := newClient(t, s)
	tables := func() string {
		t.Helper()
		text, err := testpostgres.Dump(databaseOf(opts.Postgres))
		must(t, err)
		checkNotPlanted(t, "the tables", text)
		return text
	}
	secret := newSecret("robot-main-credentials", planted)
	must(t, c.Create(t.Context(), secret))
	id := sealedData(t, s)[0][:keyIDSize] // which is in meta too
	if text := tables(); strings.Count(text, id) != 2 || !strings.Contains(text, secret.Name) {
		t.Fatal("this test does not find the sealed data that is there")
	}
	must(t, c.Delete(t.Context(), secret))
	if text := tables(); strings.Count(text, id) != 1 || !strings.Contains(text, secret.Name) {
		t.Errorf("after the delete the tables have\n%s", text)
	}
}

// TestPostgresOrder: lists have the order of the names' bytes, as on SQLite
// and from an API server, whatever the order of the database is. In that of
// a language, a dash and a dot count little.
func TestPostgresOrder(t *testing.T) {
	opts := postgresOptions(t)
	s := openTest(t, opts)
	c := newClient(t, s)
	names := []string{"a-c", "ab", "a.b", "a-b", "a", "b", "a1", "ab-1", "a.b.c", "aba"}
	for _, name := range names {
		must(t, c.Create(t.Context(), newHost(name)))
	}
	slices.Sort(names)
	var got []string
	list := v1alpha1.MeshiHostList{}
	for next := ""; ; next = list.Continue {
		must(t, c.List(t.Context(), &list, client.Limit(3), client.Continue(next)))
		for _, o := range list.Items {
			got = append(got, o.Name)
		}
		if list.Continue == "" {
			break
		}
	}
	if !slices.Equal(got, names) {
		t.Errorf("the lists have %v, want %v", got, names)
	}
	// Whatever the server that runs this test has: every text that is in an
	// index sorts by its bytes.
	rows, err := elsewhere(t, opts).QueryContext(t.Context(), `
		SELECT c.relname || '.' || a.attname FROM pg_index i JOIN pg_class c ON c.oid = i.indrelid JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = ANY (i.indkey)
		WHERE c.relnamespace = 'public'::regnamespace AND a.attcollation <> 0 AND a.attcollation <> '"C"'::regcollation`)
	must(t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var column string
		must(t, rows.Scan(&column))
		t.Errorf("%s has the order of the database", column)
	}
	must(t, rows.Err())
}

// TestOddNames: a client may ask for names that no object can have, and gets
// the answer that there is none.
func TestOddNames(t *testing.T) {
	log := &logLines{}
	opts := testOptions(t)
	opts.Log = log.logger()
	c := newClient(t, openTest(t, opts))
	must(t, c.Create(t.Context(), newHost("robot-main-1")))
	for _, name := range []string{"robot-main-1\x00", "\x00", "robot\xff", "\xf0\x9f", "robot-main-$1", "robot-main-?", "ü"} {
		if err := c.Get(t.Context(), client.ObjectKey{Namespace: testNamespace, Name: name}, newHost("")); !apierrors.IsNotFound(err) {
			t.Errorf("%q: %v", name, err)
		}
		if err := c.Delete(t.Context(), newHost(name)); !apierrors.IsNotFound(err) {
			t.Errorf("deleting %q: %v", name, err)
		}
		if err := c.List(t.Context(), &v1alpha1.MeshiHostList{}, client.InNamespace(name)); err != nil {
			t.Errorf("a list in %q: %v", name, err)
		}
	}
	if strings.Contains(log.String(), "failed") {
		t.Errorf("the log has %s", log)
	}
}

func TestNumbered(t *testing.T) {
	for query, want := range map[string]string{
		`SELECT 1`: `SELECT 1`,
		`SELECT a FROM b WHERE c = ? AND d > ? LIMIT ?`: `SELECT a FROM b WHERE c = $1 AND d > $2 LIMIT $3`,
	} {
		for range 2 { // the second one comes from the map
			if got := numbered(query); got != want {
				t.Errorf("%s became %s", query, got)
			}
		}
	}
}

// settings are what the server has set for the session that db is on.
func settings(t *testing.T, db querier) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, name := range []string{"transaction_isolation", "transaction_read_only", "synchronous_commit", "lock_timeout", "statement_timeout",
		"idle_in_transaction_session_timeout", "transaction_timeout"} {
		var value sql.NullString
		must(t, db.QueryRowContext(t.Context(), `SELECT current_setting(?, true)`, name).Scan(&value))
		out[name] = value.String
	}
	return out
}

// TestPostgresSettings: each transaction has its times and its isolation, a
// write cannot be lost by a server that answers before it has written, and
// nothing of that stays on the connection, which another one may get.
func TestPostgresSettings(t *testing.T) {
	opts := postgresOptions(t)
	must(t, testpostgres.Run(databaseOf(opts.Postgres), `ALTER ROLE `+opts.Postgres.User+` SET synchronous_commit = off`))
	server, err := testpostgres.Server()
	must(t, err)
	must(t, testpostgres.Run(server, `ALTER DATABASE `+opts.Postgres.Database+` RESET synchronous_commit`))
	s := openTest(t, opts)
	d := postgresOf(s)
	check := func(what string, got map[string]string, want map[string]string) {
		t.Helper()
		for name, value := range want {
			if name == "transaction_timeout" && got[name] == "" { // before PostgreSQL 17
				continue
			}
			if got[name] != value {
				t.Errorf("in %s, %s is %q, want %q", what, name, got[name], value)
			}
		}
	}
	idle := map[string]string{"transaction_isolation": "read committed", "transaction_read_only": "off", "synchronous_commit": "off", "lock_timeout": "0",
		"statement_timeout": "0", "idle_in_transaction_session_timeout": "0", "transaction_timeout": "0"}
	read, err := d.beginRead(t.Context())
	must(t, err)
	check("a read", settings(t, read), map[string]string{"transaction_isolation": "repeatable read", "transaction_read_only": "on",
		"statement_timeout": "30s", "idle_in_transaction_session_timeout": "10s"})
	must(t, read.Rollback())
	write, err := d.beginWrite(t.Context())
	must(t, err)
	check("a write", settings(t, write), map[string]string{"transaction_isolation": "read committed", "transaction_read_only": "off", "synchronous_commit": "local",
		"lock_timeout": "15s", "statement_timeout": "0", "idle_in_transaction_session_timeout": "10s", "transaction_timeout": "0"})
	must(t, write.commit(t.Context(), nil))
	check("the session for the writes", settings(t, postgresPool{d.writer}), idle)
	must(t, s.compact(t.Context(), 0, 0)) // it ends like every other write
	check("the session for the writes after another one", settings(t, postgresPool{d.writer}), idle)

	limited, cancel := s.limited(t.Context(), accessWrite)
	defer cancel()
	write, err = d.beginWrite(limited)
	must(t, err)
	got := settings(t, write)
	if got["statement_timeout"] == "0" || got["transaction_timeout"] == "0" {
		t.Errorf("a write for a request has the times %v", got)
	}
	must(t, write.Rollback())
	check("the session for the writes after a rollback", settings(t, postgresPool{d.writer}), idle)
}

// TestPostgresClosed: after Close the server has no session of the store.
func TestPostgresClosed(t *testing.T) {
	opts := postgresOptions(t)
	s := openTest(t, opts)
	c := newClient(t, s)
	hostWatch(t, c, "")
	must(t, c.Create(t.Context(), newHost("robot-main-1")))
	server, err := testpostgres.Server()
	must(t, err)
	server.Database = "postgres"
	db, err := testpostgres.Open(server)
	must(t, err)
	defer func() { must(t, db.Close()) }()
	sessions := func() (n int) {
		t.Helper()
		must(t, db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM pg_stat_activity WHERE datname = $1`, opts.Postgres.Database).Scan(&n))
		return n
	}
	if n := sessions(); n < 2 || n > 1+1+postgresReaders { // one listens
		t.Errorf("the open store has %d sessions", n)
	}
	closeTest(t, s)
	eventually(t, "the server has no session of the closed store", func() bool { return sessions() == 0 })
}
