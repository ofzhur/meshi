// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

// schemaOf is what a database has: its tables and their columns, and the
// rows of meta.
func schemaOf(t *testing.T, opts Options) string {
	t.Helper()
	db := elsewhere(t, opts)
	var out strings.Builder
	for _, query := range []string{
		`SELECT table_schema || '.' || table_name || '.' || column_name || ' ' || data_type || ' ' || coalesce(collation_name, '') || ' ' || is_nullable
			FROM information_schema.columns WHERE table_schema NOT IN ('pg_catalog', 'information_schema') ORDER BY 1`,
		`SELECT id || ' ' || schema_version || ' ' || object_version || ' ' || rev FROM meta`,
	} {
		rows, err := db.QueryContext(t.Context(), query)
		must(t, err)
		for rows.Next() {
			var line string
			must(t, rows.Scan(&line))
			fmt.Fprintln(&out, line)
		}
		must(t, rows.Err())
	}
	return out.String()
}

// openDialect opens a database without the rest of a store, and does not
// make its tables.
func openDialect(t *testing.T, opts Options, log logr.Logger) *postgresDialect {
	t.Helper()
	d := newPostgresDialect(*opts.Postgres, log, func(string) {})
	_, _, err := d.open(t.Context())
	t.Cleanup(func() { must(t, d.close()) })
	must(t, err)
	return d
}

func postgresVersions(t *testing.T, d *postgresDialect) versions {
	t.Helper()
	v, err := d.versions(t.Context(), postgresPool{d.readers})
	must(t, err)
	return v
}

// addPostgresColumn is a migration of a later version.
func addPostgresColumn(name string) postgresMigration {
	return func(ctx context.Context, tx *postgresTx) error {
		_, err := tx.ExecContext(ctx, `ALTER TABLE objects ADD COLUMN `+name+` TEXT`)
		return err
	}
}

// later are the migrations with others after them.
func later(steps ...postgresMigration) []postgresMigration {
	return append(postgresMigrations[:len(postgresMigrations):len(postgresMigrations)], steps...)
}

// TestPostgresFirstStarts: of many first starts at once, one makes the
// tables, and all of them open.
func TestPostgresFirstStarts(t *testing.T) {
	opts := postgresOptions(t)
	var stores sync.WaitGroup
	for i := range 6 {
		stores.Go(func() {
			mine := opts
			mine.KeyFile = filepath.Join(t.TempDir(), "meshi.key")
			s, err := Open(t.Context(), mine)
			if err != nil {
				t.Errorf("start %d: %v", i, err)
				return
			}
			if err := newClient(t, s).Create(t.Context(), newHost(fmt.Sprintf("host-%d", i))); err != nil {
				t.Errorf("start %d: %v", i, err)
			}
			closeTest(t, s)
		})
	}
	stores.Wait()
	var list v1alpha1.MeshiHostList
	must(t, newClient(t, openTest(t, opts)).List(t.Context(), &list))
	if len(list.Items) != 6 {
		t.Errorf("%d hosts, want 6", len(list.Items))
	}
}

// TestPostgresForeign: a database that is not meshi's, or that of another
// meshi, is refused, and nothing is changed in it.
func TestPostgresForeign(t *testing.T) {
	meshis := func(schema string) (out []string) {
		out = append(out, `CREATE SCHEMA IF NOT EXISTS `+schema)
		for _, table := range postgresTables {
			out = append(out, `CREATE TABLE `+schema+`.`+table+` (id INTEGER)`)
		}
		return out
	}
	for what, test := range map[string]struct {
		change []string
		want   []string // of the error, or nothing if the database opens
	}{
		"another program":              {[]string{`CREATE TABLE songs (id INTEGER)`}, []string{"public", "another program", "name a database that is empty"}},
		"a table with partitions":      {[]string{`CREATE TABLE songs (id INTEGER) PARTITION BY RANGE (id)`}, []string{"another program"}},
		"another meta":                 {[]string{`CREATE TABLE meta (name TEXT)`}, []string{"the table meta in the schema public is another program's"}},
		"another meshi":                {meshis("other"), []string{"the schema other has the tables of another meshi", "a database is for one"}},
		"no schema":                    {[]string{`DROP SCHEMA public`}, []string{"it has no schema that meshi may use", "a database that it owns"}},
		"another program beside meshi": {[]string{`CREATE SCHEMA music`, `CREATE TABLE music.songs (id INTEGER)`}, nil},
		"a view and a function":        {[]string{`CREATE VIEW now AS SELECT now()`, `CREATE FUNCTION one() RETURNS int LANGUAGE sql AS 'SELECT 1'`}, nil},
	} {
		t.Run(what, func(t *testing.T) {
			opts := postgresOptions(t)
			must(t, testpostgres.Run(testpostgres.Database(*opts.Postgres), test.change...))
			tables := func() (n int) {
				t.Helper()
				must(t, elsewhere(t, opts).QueryRowContext(t.Context(), `SELECT COUNT(*) FROM pg_class WHERE relnamespace::regnamespace::text NOT LIKE 'pg\_%'
					AND relnamespace <> 'information_schema'::regnamespace`).Scan(&n))
				return n
			}
			before := tables()
			if test.want == nil {
				openTest(t, opts)
				return
			}
			wantText(t, refused(t, opts), append(test.want, "opening the database "+opts.Postgres.String())...)
			if after := tables(); after != before {
				t.Errorf("the refused database had %d tables, and has %d", before, after)
			}
		})
	}
	t.Run("no right", func(t *testing.T) {
		opts := postgresOptions(t)
		server, err := testpostgres.Server()
		must(t, err)
		server.Database = opts.Postgres.Database
		must(t, testpostgres.Run(server, `ALTER SCHEMA public OWNER TO `+server.User))
		wantText(t, refused(t, opts), "permission denied", adviceSchema)
	})
	t.Run("the search path", func(t *testing.T) {
		opts := postgresOptions(t)
		must(t, testpostgres.Run(testpostgres.Database(*opts.Postgres), `CREATE SCHEMA mine`, `ALTER ROLE `+opts.Postgres.User+` SET search_path = mine`))
		must(t, newClient(t, openTest(t, opts)).Create(t.Context(), newHost("robot-main-1")))
		wantText(t, schemaOf(t, opts), "mine.objects.name")
	})
}

// TestPostgresEncoding: what the objects hold does not go into every
// encoding.
func TestPostgresEncoding(t *testing.T) {
	opts := postgresOptions(t)
	server, err := testpostgres.Server()
	must(t, err)
	name := opts.Postgres.Database
	must(t, testpostgres.Run(server, `DROP DATABASE `+name, `CREATE DATABASE `+name+` OWNER `+opts.Postgres.User+` TEMPLATE template0 ENCODING 'SQL_ASCII' LOCALE 'C'`))
	wantText(t, refused(t, opts), "its encoding is SQL_ASCII, and meshi needs UTF8")
}

// TestPostgresUpdate goes from every earlier version to the last, and
// refuses to go back.
func TestPostgresUpdate(t *testing.T) {
	steps := later(addPostgresColumn("a"), addPostgresColumn("b"))
	for from := range len(steps) + 1 {
		d := openDialect(t, postgresOptions(t), logr.Discard())
		if from > 0 {
			must(t, d.catchUp(t.Context(), steps[:from], 1))
		}
		must(t, d.catchUp(t.Context(), steps, 2))
		must(t, d.catchUp(t.Context(), steps, 2)) // again, with nothing to do
		want := versions{len(steps), 2}
		if got := postgresVersions(t, d); got != want {
			t.Errorf("from version %d: %+v", from, got)
		}
		if _, err := d.readers.ExecContext(t.Context(), `SELECT a, b FROM objects`); err != nil {
			t.Errorf("from version %d: %v", from, err)
		}
		for _, older := range []struct{ tables, objects int }{{len(steps) - 1, 2}, {len(steps), 1}} {
			err := d.catchUp(t.Context(), steps[:older.tables], older.objects)
			if err == nil {
				t.Fatalf("%+v opens a newer database", older)
			}
			wantText(t, err.Error(), "a newer meshi wrote it", "Start that version or a later one")
		}
		if got := postgresVersions(t, d); got != want {
			t.Errorf("after the older ones: %+v", got)
		}
	}
}

// TestPostgresUpdateFails: an update that fails in its last step leaves
// nothing of the ones before, and is not tried again.
func TestPostgresUpdateFails(t *testing.T) {
	opts := postgresOptions(t)
	d := openDialect(t, opts, logr.Discard())
	tries := 0
	broken := func(context.Context, *postgresTx) error { tries++; return errors.New("broken") }
	// A first start that fails leaves an empty schema.
	if err := d.catchUp(t.Context(), later(broken), 1); err == nil || err.Error() != "updating the tables to version 2: broken" {
		t.Errorf("error %v", err)
	}
	if got := postgresVersions(t, d); got != (versions{}) {
		t.Errorf("after a first start that failed: %+v", got)
	}
	must(t, d.catchUp(t.Context(), postgresMigrations, 1))
	before := schemaOf(t, opts)
	if err := d.catchUp(t.Context(), later(addPostgresColumn("a"), broken), 2); err == nil || err.Error() != "updating the tables to version 3: broken" {
		t.Errorf("error %v", err)
	}
	if after := schemaOf(t, opts); after != before {
		t.Errorf("after the update that failed the database is\n%s\nand it was\n%s", after, before)
	}
	if tries != 2 {
		t.Errorf("%d tries, want 1 for each update", tries)
	}
}

// TestPostgresUpdateBeside: an update waits for the reads and writes that
// run, and those that come later for the update. Nobody waits for ever, and
// no write is lost.
func TestPostgresUpdateBeside(t *testing.T) {
	shorter(t, &updateLock, 100*time.Millisecond)
	log := &logLines{}
	opts := postgresOptions(t)
	s := openTest(t, opts)
	c := newClient(t, s)
	d := openDialect(t, opts, log.logger())

	read, err := d.beginRead(t.Context()) // a backup, say
	must(t, err)
	ended := make(chan struct{})
	var beside sync.WaitGroup
	var written [3]int
	for i := range written {
		beside.Go(func() {
			for {
				select {
				case <-ended:
					return
				default:
				}
				if err := c.Create(t.Context(), newHost(fmt.Sprintf("host-%d-%d", i, written[i]))); err != nil {
					t.Errorf("a write beside the update: %v", err)
					return
				}
				written[i]++
				if err := c.List(t.Context(), &v1alpha1.MeshiHostList{}); err != nil {
					t.Errorf("a list beside the update: %v", err)
					return
				}
			}
		})
	}
	time.AfterFunc(1500*time.Millisecond, func() {
		if err := read.Rollback(); err != nil {
			t.Error(err)
		}
	})
	if err := d.catchUp(t.Context(), later(addPostgresColumn("a")), objectVersion); err != nil {
		t.Errorf("the update: %v", err)
	}
	close(ended)
	beside.Wait()
	wantText(t, log.String(), "updating the tables of the database did not succeed yet; trying again")
	if got := postgresVersions(t, d); got.tables != len(postgresMigrations)+1 {
		t.Errorf("after the update: %+v", got)
	}
	var list v1alpha1.MeshiHostList
	must(t, c.List(t.Context(), &list))
	if want := written[0] + written[1] + written[2]; len(list.Items) != want || want < 10 {
		t.Errorf("%d hosts, and %d were written", len(list.Items), want)
	}
}

// TestPostgresUpdateGivesUp: a read that does not end keeps the update from
// starting, and the error says that it waited.
func TestPostgresUpdateGivesUp(t *testing.T) {
	shorter(t, &updateLock, 50*time.Millisecond)
	shorter(t, &updateLimit, 500*time.Millisecond)
	opts := postgresOptions(t)
	d := openDialect(t, opts, logr.Discard())
	must(t, d.catchUp(t.Context(), postgresMigrations, 1))
	read, err := d.beginRead(t.Context())
	must(t, err)
	err = d.catchUp(t.Context(), later(addPostgresColumn("a")), 1)
	if sqlState(err) != lockNotAvailable {
		t.Errorf("error %v", err)
	}
	must(t, read.Rollback())
	must(t, d.catchUp(t.Context(), later(addPostgresColumn("a")), 1))
}

// TestPostgresTablesLocked: a start waits for an update that another process
// runs, and says so when that does not end.
func TestPostgresTablesLocked(t *testing.T) {
	shorter(t, &updateLimit, 300*time.Millisecond)
	opts := postgresOptions(t)
	closeTest(t, openTest(t, opts))
	update, err := elsewhere(t, opts).BeginTx(t.Context(), nil)
	must(t, err)
	_, err = update.ExecContext(t.Context(), `LOCK TABLE meta IN ACCESS EXCLUSIVE MODE`)
	must(t, err)
	wantText(t, refused(t, opts), "its tables cannot be read, perhaps because another meshi is updating them")
	updateLimit = time.Minute
	time.AfterFunc(300*time.Millisecond, func() {
		if err := update.Commit(); err != nil {
			t.Error(err)
		}
	})
	openTest(t, opts)
}

// TestPostgresUpdateTogether: of several processes that update at once, one
// does it.
func TestPostgresUpdateTogether(t *testing.T) {
	opts := postgresOptions(t)
	first := openDialect(t, opts, logr.Discard())
	must(t, first.catchUp(t.Context(), postgresMigrations, 1))
	var updates sync.WaitGroup
	for range 5 {
		d := openDialect(t, opts, logr.Discard())
		updates.Go(func() {
			if err := d.catchUp(t.Context(), later(addPostgresColumn("a"), addPostgresColumn("b")), 2); err != nil {
				t.Error(err)
			}
		})
	}
	updates.Wait()
	if got := postgresVersions(t, first); got != (versions{len(postgresMigrations) + 2, 2}) {
		t.Errorf("after the updates: %+v", got)
	}
}
