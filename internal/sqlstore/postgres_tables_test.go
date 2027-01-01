// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/testpostgres"
	"github.com/ofzhur/meshi/internal/version"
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
	d := newPostgresDialect(*opts.Postgres, &keyring{file: opts.KeyFile, log: log, shared: true}, log, &hub{}, func(error) {})
	_, err := d.open(t.Context())
	t.Cleanup(func() { must(t, d.close()) })
	must(t, err)
	return d
}

func postgresVersions(t *testing.T, d *postgresDialect) versions {
	t.Helper()
	v, _, err := d.versions(t.Context(), postgresPool{d.readers})
	must(t, err)
	return v
}

// catchUpPostgres brings a database up to date as a meshi does whose tables
// steps make, and whose version of the objects is objects.
func catchUpPostgres(t *testing.T, d *postgresDialect, steps []postgresMigration, objects int) error {
	t.Helper()
	d.steps, d.objects = steps, objects
	return d.update(t.Context())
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
			must(t, testpostgres.Run(databaseOf(opts.Postgres), test.change...))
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
		must(t, testpostgres.Run(databaseOf(opts.Postgres), `CREATE SCHEMA mine`, `ALTER ROLE `+opts.Postgres.User+` SET search_path = mine`))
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
			must(t, catchUpPostgres(t, d, steps[:from], 1))
		}
		must(t, catchUpPostgres(t, d, steps, 2))
		must(t, catchUpPostgres(t, d, steps, 2)) // again, with nothing to do
		want := versions{len(steps), 2}
		if got := postgresVersions(t, d); got != want {
			t.Errorf("from version %d: %+v", from, got)
		}
		if _, err := d.readers.ExecContext(t.Context(), `SELECT a, b FROM objects`); err != nil {
			t.Errorf("from version %d: %v", from, err)
		}
		for _, older := range []struct{ tables, objects int }{{len(steps) - 1, 2}, {len(steps), 1}} {
			err := catchUpPostgres(t, d, steps[:older.tables], older.objects)
			if err == nil {
				t.Fatalf("%+v opens a newer database", older)
			}
			wantText(t, err.Error(), "a newer meshi (dev) has taken it over", "update this one")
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
	if err := catchUpPostgres(t, d, later(broken), 1); err == nil || err.Error() != "updating the tables to version 2: broken" {
		t.Errorf("error %v", err)
	}
	if got := postgresVersions(t, d); got != (versions{}) {
		t.Errorf("after a first start that failed: %+v", got)
	}
	must(t, catchUpPostgres(t, d, postgresMigrations, 1))
	before := schemaOf(t, opts)
	if err := catchUpPostgres(t, d, later(addPostgresColumn("a"), broken), 2); err == nil || err.Error() != "updating the tables to version 3: broken" {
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
// no write is lost. Once the update is done, the older meshi stores nothing
// more.
func TestPostgresUpdateBeside(t *testing.T) {
	shorter(t, &updateLock, 100*time.Millisecond)
	shorter(t, &updatePause, time.Second)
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
				if err := c.Create(t.Context(), newHost(fmt.Sprintf("host-%d-%d", i, written[i]))); isOver(err) {
					return
				} else if err != nil {
					t.Errorf("a write beside the update: %v", err)
					return
				}
				written[i]++
				if err := c.List(t.Context(), &v1alpha1.MeshiHostList{}); isOver(err) {
					return
				} else if err != nil {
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
	if err := catchUpPostgres(t, d, later(addPostgresColumn("a")), objectVersion); err != nil {
		t.Errorf("the update: %v", err)
	}
	close(ended)
	beside.Wait()
	wantText(t, log.String(), "updating the tables of the database did not succeed yet; trying again")
	if got := postgresVersions(t, d); got.tables != len(postgresMigrations)+1 {
		t.Errorf("after the update: %+v", got)
	}
	var hosts int
	must(t, elsewhere(t, opts).QueryRowContext(t.Context(), `SELECT count(*) FROM objects`).Scan(&hosts))
	if want := written[0] + written[1] + written[2]; hosts != want || want < 10 {
		t.Errorf("%d hosts, and %d were written", hosts, want)
	}
}

// isOver says that a store has refused a request because its database is of
// another version now.
func isOver(err error) bool {
	return err != nil && strings.Contains(err.Error(), "a meshi of another version has taken over the database")
}

// TestPostgresUpdateGivesUp: a read that does not end keeps the update from
// starting, and the error says that it waited.
func TestPostgresUpdateGivesUp(t *testing.T) {
	shorter(t, &updateLock, 50*time.Millisecond)
	shorter(t, &updatePause, 50*time.Millisecond)
	shorter(t, &updateLimit, 500*time.Millisecond)
	opts := postgresOptions(t)
	d := openDialect(t, opts, logr.Discard())
	must(t, catchUpPostgres(t, d, postgresMigrations, 1))
	read, err := d.beginRead(t.Context())
	must(t, err)
	err = catchUpPostgres(t, d, later(addPostgresColumn("a")), 1)
	if sqlState(err) != lockNotAvailable {
		t.Errorf("error %v", err)
	}
	must(t, read.Rollback())
	must(t, catchUpPostgres(t, d, later(addPostgresColumn("a")), 1))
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
	must(t, catchUpPostgres(t, first, postgresMigrations, 1))
	var updates sync.WaitGroup
	for range 5 {
		d := openDialect(t, opts, logr.Discard())
		updates.Go(func() {
			if err := catchUpPostgres(t, d, later(addPostgresColumn("a"), addPostgresColumn("b")), 2); err != nil {
				t.Error(err)
			}
		})
	}
	updates.Wait()
	if got := postgresVersions(t, first); got != (versions{len(postgresMigrations) + 2, 2}) {
		t.Errorf("after the updates: %+v", got)
	}
}

// alterMeta is a migration that changes the table with which every
// transaction begins, and its row.
func alterMeta(ctx context.Context, tx *postgresTx) error {
	_, err := tx.send(ctx, `ALTER TABLE meta ADD COLUMN more TEXT; UPDATE meta SET more = 'x'`)
	return err
}

// openRelease opens a store as another release of meshi does, whose tables
// steps make, and whose version of the objects is objects.
func openRelease(t *testing.T, opts Options, name string, steps []postgresMigration, objects int) *Store {
	t.Helper()
	defer func(name string, steps []postgresMigration, objects int) {
		version.Version, postgresMigrations, objectVersion = name, steps, objects
	}(version.Version, postgresMigrations, objectVersion)
	version.Version, postgresMigrations, objectVersion = name, steps, objects
	return openTest(t, opts)
}

// settledRelease is openRelease that waits until the store has done all that it
// does by itself, but for the next look: its first compaction, and its first look.
func settledRelease(t *testing.T, opts Options, name string, steps []postgresMigration, objects int) *Store {
	t.Helper()
	s := settled(t, opts, func() *Store { return openRelease(t, opts, name, steps, objects) })
	hasLooked(t, s)
	return s
}

// hasLooked waits for the first look of s. The next one is a lookInterval later.
func hasLooked(t *testing.T, s *Store) {
	t.Helper()
	eventually(t, "it listens", func() bool { return gathered(t, s)["meshi_database_listening"] == 1 })
}

// over waits until s has to end, and returns why.
func over(t *testing.T, s *Store) string {
	t.Helper()
	select {
	case <-s.Over().Done():
	case <-time.After(time.Minute):
		t.Fatal("the store goes on")
	}
	return context.Cause(s.Over()).Error()
}

// TestPostgresNewerMeshi: a newer meshi takes over the database of one that
// runs. That one finds out with its next write, or with its next look if it has
// none, stores nothing, and has to end. Its watches stay until then, so nobody
// reads everything again in vain. Started again, it refuses the database.
func TestPostgresNewerMeshi(t *testing.T) {
	const newer = "a newer meshi (v0.2.0) has taken over the database: update this one"
	for what, test := range map[string]struct {
		steps   []postgresMigration
		objects int
		write   bool
	}{
		"other tables, and a write":  {later(alterMeta, addPostgresColumn("a")), objectVersion, true},
		"other tables, and a look":   {later(alterMeta, addPostgresColumn("a")), objectVersion, false},
		"other objects, and a write": {postgresMigrations, objectVersion + 1, true},
		"other objects, and a look":  {postgresMigrations, objectVersion + 1, false},
	} {
		t.Run(what, func(t *testing.T) {
			shorter(t, &lookInterval, 20*time.Millisecond)
			if test.write {
				shorter(t, &lookInterval, time.Hour)
			}
			log := &logLines{}
			opts := postgresOptions(t)
			opts.Log = log.logger()
			older := openSettled(t, opts, opts)
			hasLooked(t, older)
			f := follow(t, older)
			must(t, f.c.Create(t.Context(), newHost("robot-main-1")))
			wantEvents(t, f.hosts, "ADDED robot-main-1")
			lists := f.cache.lists.Load()
			other := openRelease(t, opts, "v0.2.0", test.steps, test.objects)
			before := newestRevision(t, opts)
			if test.write {
				err := f.c.Create(t.Context(), newHost("robot-main-2"))
				checkFailure(t, err, opts, log, http.StatusServiceUnavailable, "a meshi of another version has taken over the database", newer)
				if inprocess.IsUnknown(err) {
					t.Errorf("the end of the write is known: %v", err)
				}
			}
			if why := over(t, older); why != newer {
				t.Errorf("it ends for %q", why)
			}
			_, watching := f.c.Watch(t.Context(), &v1alpha1.MeshiHostList{})
			for what, err := range map[string]error{
				"a write":     f.c.Delete(t.Context(), newHost("robot-main-1")),
				"a list":      f.c.List(t.Context(), &v1alpha1.MeshiHostList{}),
				"a get":       f.c.Get(t.Context(), client.ObjectKeyFromObject(newHost("robot-main-1")), newHost("")),
				"a new watch": watching,
			} {
				if !isOver(err) {
					t.Errorf("%s: %v", what, err)
				}
			}
			if older.Ping(t.Context()) == nil {
				t.Error("it is ready")
			}
			if n := f.cache.lists.Load(); n != lists {
				t.Errorf("the cache has read everything again %d times", n-lists)
			}
			select {
			case e := <-f.hosts.ResultChan():
				t.Errorf("the watch has %s", eventText(e))
			default:
			}
			if after := newestRevision(t, opts); after != before {
				t.Errorf("the older meshi has written: %d became %d", before, after)
			}
			wantText(t, refused(t, opts), "a newer meshi (v0.2.0) has taken it over", "this meshi, dev,", "update this one")
			must(t, newClient(t, other).Create(t.Context(), newHost("robot-main-2")))
			if other.Over().Err() != nil {
				t.Error("the newer meshi has to end too")
			}
		})
	}
}

// TestPostgresReleasesTogether: two releases start at once, several times each,
// on an empty database. The newer one has it at the end, and no older one goes
// on.
func TestPostgresReleasesTogether(t *testing.T) {
	shorter(t, &lookInterval, 20*time.Millisecond)
	opts := postgresOptions(t)
	releases := []struct {
		name    string
		steps   []postgresMigration
		objects int
	}{{"v0.1.0", postgresMigrations, objectVersion}, {"v0.2.0", later(alterMeta, addPostgresColumn("a")), objectVersion + 1}}
	var starts sync.WaitGroup
	for i := range 8 {
		d := newPostgresDialect(*opts.Postgres, &keyring{file: opts.KeyFile, shared: true}, logr.Discard(), &hub{}, func(error) {})
		r := releases[i%2]
		d.release, d.steps, d.objects = r.name, r.steps, r.objects
		starts.Go(func() {
			_, err := d.open(t.Context())
			if err == nil {
				err = d.update(t.Context())
			}
			if err != nil && (r.name != "v0.1.0" || !strings.Contains(err.Error(), "a newer meshi (v0.2.0) has taken it over")) {
				t.Errorf("%s: %v", r.name, err)
			}
			if err := d.close(); err != nil {
				t.Error(err)
			}
		})
	}
	starts.Wait()
	d := openDialect(t, opts, logr.Discard())
	if got := postgresVersions(t, d); got != (versions{len(postgresMigrations) + 2, objectVersion + 1}) {
		t.Errorf("the database is %+v", got)
	}
}

// TestPostgresTwoReleases: two releases with the same tables and objects work
// side by side.
func TestPostgresTwoReleases(t *testing.T) {
	shorter(t, &lookInterval, time.Millisecond)
	opts := postgresOptions(t)
	older := openTest(t, opts)
	other := openRelease(t, opts, "v0.2.0", postgresMigrations, objectVersion)
	w := hostWatch(t, newClient(t, older), "")
	for i := range 20 {
		s := []*Store{older, other}[i%2]
		must(t, newClient(t, s).Create(t.Context(), newHost(fmt.Sprintf("host-%d", i))))
		wantEvents(t, w, fmt.Sprintf("ADDED host-%d", i))
	}
	if older.Over().Err() != nil || other.Over().Err() != nil {
		t.Error("one of them has to end")
	}
}

// TestPostgresOlderDatabase: the backup of an older meshi is put back while a
// newer one runs. That one writes nothing which the older one would not
// understand, and ends too: at its next start it updates the database, and says
// so in the log.
func TestPostgresOlderDatabase(t *testing.T) {
	shorter(t, &lookInterval, time.Hour)
	opts, log := postgresOptions(t), &logLines{}
	opts.Log = log.logger()
	const updated = "brought the tables of the database up to date; every older meshi on it ends now, and needs this version too"
	closeTest(t, openTest(t, opts))
	if strings.Contains(log.String(), updated) {
		t.Errorf("a first start says that it has updated something:\n%s", log)
	}
	s := settledRelease(t, opts, "v0.2.0", postgresMigrations, objectVersion+1)
	changeUnopened(t, opts, fmt.Sprintf(`UPDATE meta SET object_version = %d, written_by = 'v0.1.0'`, objectVersion))
	if err := newClient(t, s).Create(t.Context(), newHost("robot-main-1")); !isOver(err) {
		t.Errorf("error %v", err)
	}
	wantText(t, over(t, s), "the database is that of an older meshi (v0.1.0) now", "start this one again")
	closeTest(t, s)
	before := strings.Count(log.String(), updated)
	must(t, newClient(t, openRelease(t, opts, "v0.2.0", postgresMigrations, objectVersion+1)).Create(t.Context(), newHost("robot-main-1")))
	if n := strings.Count(log.String(), updated); n != before+1 {
		t.Errorf("the log tells of the update %d times, want once", n-before)
	}
	wantText(t, log.String(), fmt.Sprintf("v0.1.0 (tables %d, objects %d)", len(postgresMigrations), objectVersion), fmt.Sprintf("v0.2.0 (tables %d, objects %d)", len(postgresMigrations), objectVersion+1))
}

// TestPostgresUpdateDeadlock: an update that alters meta comes beside two
// processes that write, one that lists, and all of them listen and look without
// a pause. None waits for another that waits for it. The older ones end, and
// what they were told is stored is there.
func TestPostgresUpdateDeadlock(t *testing.T) {
	shorter(t, &lookInterval, time.Millisecond)
	// (here longer: a server with a slow disk takes more than a second for a
	// COMMIT, and who waits for one that waits for it does so for ever)
	shorter(t, &updateLock, 10*time.Second)
	for range 8 {
		opts := postgresOptions(t)
		log := &logLines{}
		opts.Log = log.logger()
		stores := []*Store{openTest(t, opts), openTest(t, opts), openTest(t, opts)}
		var beside sync.WaitGroup
		var written atomic.Int32
		for i, s := range stores {
			c := newClient(t, s)
			for j := range 2 {
				beside.Go(func() {
					for n := 0; ; n++ {
						var err error
						if i < 2 {
							err = c.Create(t.Context(), newHost(fmt.Sprintf("host-%d-%d-%d", i, j, n)))
						} else {
							err = c.List(t.Context(), &v1alpha1.MeshiHostList{})
						}
						if isOver(err) {
							return
						} else if err != nil {
							t.Errorf("beside the update: %v", err)
							return
						}
						if i < 2 {
							written.Add(1)
						}
					}
				})
			}
		}
		eventually(t, "they write", func() bool { return written.Load() >= 10 })
		if err := catchUpPostgres(t, openDialect(t, opts, log.logger()), later(alterMeta, addPostgresColumn("a")), objectVersion); err != nil {
			t.Fatalf("the update: %v", err)
		}
		done := newestRevision(t, opts)
		beside.Wait()
		for _, s := range stores {
			over(t, s)
		}
		if after := newestRevision(t, opts); after != done {
			t.Errorf("after the update the revision %d became %d", done, after)
		}
		var hosts int
		must(t, elsewhere(t, opts).QueryRowContext(t.Context(), `SELECT count(*) FROM objects`).Scan(&hosts))
		if hosts != int(written.Load()) {
			t.Errorf("%d hosts, and %d were written", hosts, written.Load())
		}
		if text := log.String(); strings.Contains(text, deadlockDetected) || strings.Contains(text, lockNotAvailable) {
			t.Errorf("they waited for each other:\n%s", text)
		}
		for _, s := range stores {
			closeTest(t, s) // or the rounds together need more connections than the server has
		}
	}
}

// waitsForTables says how many sessions wait for a lock on a table of the
// database.
func waitsForTables(t *testing.T, opts Options) string {
	t.Helper()
	return query(t, databaseOf(opts.Postgres), `SELECT count(DISTINCT pid)::text FROM pg_locks WHERE NOT granted AND locktype = 'relation'
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`)
}

// TestPostgresUpdateRewrites: while a list, a watch and a write of an older
// meshi wait for an update, that writes a table anew. The server shows such a
// table without a row to whoever has begun to look before. None of them does
// anything with that: they find the newer meshi.
func TestPostgresUpdateRewrites(t *testing.T) {
	for what, change := range map[string]string{
		"another type for a column":          `ALTER TABLE objects ALTER COLUMN created TYPE NUMERIC`,
		"a column with a value for each row": `ALTER TABLE objects ADD COLUMN more UUID DEFAULT gen_random_uuid()`,
		"the row of meta":                    `ALTER TABLE meta ADD COLUMN more UUID DEFAULT gen_random_uuid()`,
	} {
		t.Run(what, func(t *testing.T) {
			shorter(t, &lookInterval, time.Hour)
			opts := postgresOptions(t)
			older := openSettled(t, opts, opts)
			hasLooked(t, older)
			c := newClient(t, older)
			must(t, c.Create(t.Context(), newHost("robot-main-1")))
			w := hostWatch(t, c, "")
			wantEvents(t, w, "ADDED robot-main-1")
			lists, writes := make(chan error, 1), make(chan error, 1)
			var hosts v1alpha1.MeshiHostList
			step := func(ctx context.Context, tx *postgresTx) error {
				go func() { lists <- c.List(t.Context(), &hosts) }()
				go func() { writes <- c.Create(t.Context(), newHost("robot-main-2")) }()
				postgresOf(older).changes.wakeAll()
				eventually(t, "a list, a watch and a write wait", func() bool { return waitsForTables(t, opts) == "3" })
				_, err := tx.send(ctx, change)
				return err
			}
			must(t, catchUpPostgres(t, openDialect(t, opts, logr.Discard()), later(step), objectVersion))
			if err := <-lists; !isOver(err) {
				t.Errorf("the list has %d hosts and the resourceVersion %s, error %v", len(hosts.Items), hosts.ResourceVersion, err)
			}
			if err := <-writes; !isOver(err) {
				t.Errorf("the write: %v", err)
			}
			over(t, older)
			select {
			case e := <-w.ResultChan():
				t.Errorf("the watch has %s", eventText(e))
			default:
			}
		})
	}
}

// TestPostgresUpdateAddsTable: a later version has a table more, and updates a
// database that lacks it. While it does that it has all others locked.
func TestPostgresUpdateAddsTable(t *testing.T) {
	opts := postgresOptions(t)
	closeTest(t, openTest(t, opts))
	first := postgresTables
	defer func() { postgresTables = first }()
	postgresTables = append(first[:len(first):len(first)], "extras")
	locked := ""
	d := openDialect(t, opts, logr.Discard())
	must(t, catchUpPostgres(t, d, later(func(ctx context.Context, tx *postgresTx) error {
		if err := tx.QueryRowContext(ctx, `SELECT string_agg(relation::regclass::text, ' ' ORDER BY relation) FROM pg_locks
			WHERE pid = pg_backend_pid() AND mode = 'AccessExclusiveLock' AND relation = ANY (SELECT to_regclass(name) FROM unnest(string_to_array('`+strings.Join(postgresTables, ",")+`', ',')) AS name)`).Scan(&locked); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `CREATE TABLE extras (id INTEGER PRIMARY KEY)`)
		return err
	}), objectVersion))
	if locked != strings.Join(first, " ") {
		t.Errorf("the update has locked %q", locked)
	}
	d = openDialect(t, opts, logr.Discard()) // whose check knows them all
	must(t, catchUpPostgres(t, d, later(func(context.Context, *postgresTx) error { return nil }, addPostgresColumn("a")), objectVersion))

	// The tables of an older meshi in another schema are still a meshi's.
	must(t, testpostgres.Run(databaseOf(opts.Postgres), `CREATE SCHEMA mine`, `ALTER ROLE `+opts.Postgres.User+` SET search_path = mine`,
		`DROP TABLE public.extras`))
	wantText(t, refused(t, opts), "the schema public has the tables of another meshi")
}

// TestPostgresUpdateUnfinished: an update waits until a backup that is being put
// back is there as a whole. It would miss the rows that are yet to come.
func TestPostgresUpdateUnfinished(t *testing.T) {
	shorter(t, &updatePause, time.Millisecond)
	shorter(t, &updateLimit, 100*time.Millisecond)
	opts := postgresOptions(t)
	closeTest(t, openTest(t, opts))
	owner := databaseOf(opts.Postgres)
	must(t, testpostgres.Run(owner, `ALTER TABLE objects DROP CONSTRAINT objects_pkey`))
	before := schemaOf(t, opts)
	log := &logLines{}
	d := openDialect(t, opts, log.logger())
	if err := catchUpPostgres(t, d, later(addPostgresColumn("a")), objectVersion); !errors.Is(err, errUnfinished) {
		t.Errorf("error %v", err)
	}
	if after := schemaOf(t, opts); after != before {
		t.Errorf("the update made\n%s\nof\n%s", after, before)
	}
	updateLimit = time.Minute
	tried := len(log.String())
	updated := make(chan error, 1)
	go func() { updated <- d.update(t.Context()) }()
	eventually(t, "it tries again", func() bool { return strings.Contains(log.String()[tried:], "trying again") })
	must(t, testpostgres.Run(owner, `ALTER TABLE objects ADD PRIMARY KEY (kind, namespace, name)`))
	must(t, <-updated)
	if got := postgresVersions(t, d); got.tables != len(postgresMigrations)+1 {
		t.Errorf("after the update: %+v", got)
	}
}

// TestPostgresOtherColumns: a column of meta that this meshi reads is not there.
// That is a database of another version, a newer or an older one, and this
// process has to end as with one that it can read.
func TestPostgresOtherColumns(t *testing.T) {
	shorter(t, &lookInterval, time.Hour)
	const older = "the database is that of an older meshi (v0.1.0) now"
	for what, test := range map[string]struct {
		change, want string
		ask          func(s *Store) error
	}{
		"a newer one, and a write": {`UPDATE meta SET schema_version = schema_version + 1, written_by = 'v0.3.0'`, "a newer meshi (v0.3.0) has taken over the database",
			func(s *Store) error { return newClient(t, s).Create(t.Context(), newHost("robot-main-1")) }},
		"an older one, and a write": {`UPDATE meta SET schema_version = schema_version - 1, written_by = 'v0.1.0'`, older,
			func(s *Store) error { return newClient(t, s).Create(t.Context(), newHost("robot-main-1")) }},
		"an older one, and a list": {`UPDATE meta SET schema_version = schema_version - 1, written_by = 'v0.1.0'`, older,
			func(s *Store) error { return newClient(t, s).List(t.Context(), &v1alpha1.MeshiHostList{}) }},
		"an older one, and a look": {`UPDATE meta SET schema_version = schema_version - 1, written_by = 'v0.1.0'`, older, nil},
	} {
		t.Run(what, func(t *testing.T) {
			if test.ask == nil {
				shorter(t, &lookInterval, 20*time.Millisecond)
			}
			opts := postgresOptions(t)
			s := settledRelease(t, opts, "v0.2.0", later(addPostgresColumn("a")), objectVersion)
			must(t, testpostgres.Run(databaseOf(opts.Postgres), `BEGIN; ALTER TABLE meta DROP COLUMN ended; `+test.change+`; COMMIT`))
			if test.ask != nil {
				if err := test.ask(s); !isOver(err) {
					t.Errorf("error %v", err)
				}
			}
			wantText(t, over(t, s), test.want)
		})
	}
	t.Run("the same version", func(t *testing.T) { // so somebody has changed the tables by hand
		log := &logLines{}
		opts := postgresOptions(t)
		opts.Log = log.logger()
		s := openTest(t, opts)
		must(t, testpostgres.Run(databaseOf(opts.Postgres), `ALTER TABLE meta DROP COLUMN ended`))
		checkFailure(t, newClient(t, s).List(t.Context(), &v1alpha1.MeshiHostList{}), opts, log, http.StatusInternalServerError, "the database failed", "SQLSTATE "+undefinedColumn)
		if s.Over().Err() != nil {
			t.Errorf("it ends for %v", context.Cause(s.Over()))
		}
	})
}

// TestPostgresUpdateCut: the connection breaks at every message of an update,
// one after the other, or after what the message has done. The update begins
// again, and is done once.
func TestPostgresUpdateCut(t *testing.T) {
	shorter(t, &updatePause, time.Millisecond)
	direct := postgresOptions(t)
	closeTest(t, openTest(t, direct))
	steps := later()
	for _, f := range []fault{cut, swallow} {
		places := 0
		for hit := true; hit; places++ {
			opts, p := throughProxy(t, direct)
			d := openDialect(t, opts, logr.Discard())
			n := 0
			hit = false
			p.script(func(string) fault {
				n++
				if n != places+1 {
					return deliver
				}
				hit = true
				return f
			})
			// A second step on the same column would fail.
			steps = append(steps, addPostgresColumn(fmt.Sprintf("a%d", len(steps))))
			err := catchUpPostgres(t, d, steps, objectVersion)
			p.script(nil)
			if broke(err) {
				// Before the update begins, a break is an error like any other.
				err = d.update(t.Context())
			}
			if err != nil {
				t.Errorf("fault %d at message %d: %v", f, places, err)
			}
			if got := postgresVersions(t, d); got != (versions{len(steps), objectVersion}) {
				t.Errorf("fault %d at message %d: %+v", f, places, got)
			}
			must(t, d.close()) // a server has only so many connections
		}
		if places < 8 {
			t.Errorf("an update has %d messages: this test tests nothing", places)
		}
	}
}

// TestPostgresUpdateNotOwner: a role that may read and write the tables, but
// not alter them, can work with a database that is up to date. An update says
// what it lacks, and changes nothing.
func TestPostgresUpdateNotOwner(t *testing.T) {
	opts := postgresOptions(t)
	closeTest(t, openTest(t, opts))
	server, err := testpostgres.Server()
	must(t, err)
	server.Database = opts.Postgres.Database
	for _, table := range postgresTables {
		must(t, testpostgres.Run(server, `ALTER TABLE `+table+` OWNER TO `+server.User, `GRANT ALL ON `+table+` TO `+opts.Postgres.User))
	}
	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newHost("robot-main-1")))
	closeTest(t, s)
	before := schemaOf(t, opts)
	d := openDialect(t, opts, logr.Discard())
	err = d.advise(catchUpPostgres(t, d, later(addPostgresColumn("a")), objectVersion))
	wantText(t, fmt.Sprint(err), "updating the tables to version 2", "must be owner of table objects", adviceSchema)
	if after := schemaOf(t, opts); after != before {
		t.Errorf("the update that failed made\n%s\nof\n%s", after, before)
	}
}

// TestPostgresUpdateOtherProgram: another program has the tables in use for
// longer than an update waits. meshi does not end it, and names it.
func TestPostgresUpdateOtherProgram(t *testing.T) {
	shorter(t, &updateLock, 50*time.Millisecond)
	shorter(t, &updatePause, 50*time.Millisecond)
	shorter(t, &updateLimit, 300*time.Millisecond)
	opts := postgresOptions(t)
	closeTest(t, openTest(t, opts))
	server, err := testpostgres.Server()
	must(t, err)
	server.Database = opts.Postgres.Database
	backup, err := testpostgres.Open(server)
	must(t, err)
	defer func() { must(t, backup.Close()) }()
	tx, err := backup.BeginTx(t.Context(), nil)
	must(t, err)
	_, err = tx.ExecContext(t.Context(), `SET application_name = 'pg_dump'; SELECT 1 FROM owners`)
	must(t, err)
	d := openDialect(t, opts, logr.Discard())
	err = catchUpPostgres(t, d, later(addPostgresColumn("a")), objectVersion)
	wantText(t, fmt.Sprint(err), "these sessions use its tables", "(pg_dump, role "+server.User+")", "lock timeout")
	must(t, tx.Commit())
	must(t, d.update(t.Context()))
}

// TestPostgresUpdateNames: the sessions that an update names are those that have
// kept it from its locks. Others, which had waited for the update, have theirs
// since it gave up.
func TestPostgresUpdateNames(t *testing.T) {
	opts := postgresOptions(t)
	closeTest(t, openTest(t, opts))
	d := openDialect(t, opts, logr.Discard())
	read, err := d.beginRead(t.Context())
	must(t, err)
	defer func() { must(t, read.Rollback()) }()
	for waited, want := range map[time.Duration]int{0: 1, time.Hour: 0} {
		shorter(t, &updateLock, waited)
		if sessions := d.endAbandoned(t.Context(), usesTables()); len(sessions) != want {
			t.Errorf("after %s an update names %q", waited, sessions)
		}
	}
}

// TestUpdateTimes: while an update waits for its locks, every meshi waits
// behind it that asks whether it is ready. None may give that up, or the
// balancer in front finds no meshi at all, for as long as the update tries.
func TestUpdateTimes(t *testing.T) {
	if updateLock > pingTimeout*3/4 || updatePause < updateLock || updateLimit < 10*(updateLock+updatePause) {
		t.Errorf("an update waits for %s, with a pause of %s, for %s, and whoever asks whether meshi is ready gives up after %s", updateLock, updatePause, updateLimit, pingTimeout)
	}
}

// TestPostgresUpdateFrozen: a meshi is frozen while the server sends it an
// answer to a read. No setting of the server ends that, and it would keep every
// update from starting. The update ends it.
func TestPostgresUpdateFrozen(t *testing.T) {
	if testing.Short() {
		t.Skip("waits until a session counts as abandoned")
	}
	opts := postgresOptions(t)
	closeTest(t, openTest(t, opts))
	t.Parallel()
	log := &logLines{}
	frozen, d := openDialect(t, opts, logr.Discard()), openDialect(t, opts, log.logger())
	read, err := frozen.beginRead(t.Context())
	must(t, err)
	must(t, read.(postgresRead).raw(largeAnswer))
	must(t, catchUpPostgres(t, d, later(addPostgresColumn("a")), objectVersion))
	wantText(t, log.String(), "these sessions use its tables", "("+frozen.session.String()+", role "+opts.Postgres.User+")", "whose client did not go on: ended")
	if err := read.Rollback(); err == nil {
		t.Log("the frozen read ended by itself")
	}
}
