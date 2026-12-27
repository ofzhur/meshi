// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-logr/logr"

	"github.com/ofzhur/meshi/config/crd"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/command"
	"github.com/ofzhur/meshi/internal/sqlstore"
)

// A database on a PostgreSQL server, for messages.
const (
	examplePostgres = "postgres://meshi@db.example.com/meshi"
	formPostgres    = "postgres://<role>@<host>/<database>"
)

// onPostgres says whether Database is, or wants to be, on a PostgreSQL server.
func (o Options) onPostgres() bool { return sqlstore.PostgresURL(o.Database) }

// postgres is the database that Database names on a server. No error repeats
// anything of it, as it may have a password in it.
func (o Options) postgres() (*sqlstore.Postgres, error) {
	at, err := sqlstore.ParsePostgres(o.Database)
	if err != nil {
		return nil, fmt.Errorf("%s %w", o.databaseName(), err)
	}
	if at.Password != "" && o.databaseFrom == "" {
		return nil, errors.New("--database has a password in it, and everybody on this machine can see the flags of a program: take it out, give the role another password, and write that into a file for --database-password-file")
	}
	if at.Password != "" && o.DatabasePasswordFile != "" {
		return nil, fmt.Errorf("%s has a password in it, and --database-password-file names a file with one: take the password out of the URL", o.databaseName())
	}
	at.PasswordFile = o.DatabasePasswordFile
	return at, nil
}

// validatePostgres checks the options of a database on a server.
func (o Options) validatePostgres() []error {
	var errs []error
	if o.onPostgres() { // else a test has opened it
		if _, err := o.postgres(); err != nil {
			errs = append(errs, err)
		}
		if o.DatabaseKeyFile == "" {
			errs = append(errs, errors.New("a database on a PostgreSQL server needs --database-key-file: name a file on this machine, such as /var/lib/meshi/meshi.key. "+
				"The first start of the first meshi makes it, and every other meshi on the database needs a copy. The key in it encrypts the credentials, and is never in the database"))
		}
	}
	if o.LeaderElect || o.LeaderElectionNamespace != "" {
		errs = append(errs, errors.New("--leader-elect and --leader-election-namespace do not go with this database: every meshi on it takes part in an election in any case, and the Lease is in the database. Leave them out"))
	}
	return errs
}

// databaseWait is how long a start waits for the server of the database, and
// databasePause how long between two attempts. (Variables for the tests.)
var (
	databaseWait  = time.Minute
	databasePause = time.Second
)

// openPostgres is OpenDatabase for a database on a server.
func openPostgres(ctx context.Context, opts Options) (*Database, error) {
	at, err := opts.postgres()
	if err != nil {
		return nil, err
	}
	crds, err := fs.Sub(crd.Bases, "bases")
	if err != nil {
		return nil, err
	}
	// Another start on this machine has the address too.
	if err := checkAddress(ctx, "the API and the UI (--api-bind-address)", opts.APIBindAddress); err != nil {
		return nil, err
	}
	log := opts.logger().WithName("database")
	keyFile := absolute(opts.DatabaseKeyFile)
	if missing := at.Unprotected(); missing != "" {
		log.Info("WARNING: the way to the database is not protected: its URL has "+missing+". Take that out of the URL, unless nobody else is on the way", "database", at.String())
	}
	_, noKeyFile := os.Stat(keyFile)
	store, err := openWaiting(ctx, sqlstore.Options{Postgres: at, KeyFile: keyFile, CRDs: crds, Log: log, First: opts.firstObjects(),
		Lost: recordLosses(audit.NewRecorder(opts.auditLog(), audit.RecorderOptions{}), at.String())}, log)
	if err != nil {
		return nil, err
	}
	details := []any{"database", at.String(), "keyFile", keyFile}
	if store.Made() {
		log.Info("made the tables in the empty database. Every other meshi on it needs a copy of the key file before it starts, and no backup of the database has the key", details...)
		if noKeyFile == nil {
			log.Info("WARNING: the database was empty, and the key file was there before. If a meshi has worked with this key already, this is not its database: "+
				"stop meshi, and look at the name in the URL. If somebody has brought the file for a new database, all is well", details...)
		}
	} else {
		log.Info("opened the database", details...)
	}
	db := &Database{store: store, log: log, keyFile: keyFile, tokenFiles: map[string]fs.FileInfo{}}
	dirs := directories(keyFile)
	if filepath.IsAbs(at.RootCert) { // and not the word for those of the system
		dirs = append(dirs, directories(at.RootCert)...)
	}
	if err := db.begin(ctx, opts, dirs); err != nil {
		return nil, err
	}
	return db, nil
}

// recordLosses is what notes in the audit log that database may have lost changes
// (sqlstore.Options.Lost). The lines before that one say what was changed. That may
// go back for days, when a standby had been cut off.
func recordLosses(rec audit.Recorder, database string) func(at, last time.Time, why string) {
	return func(at, last time.Time, why string) {
		details := map[string]string{"lostAt": at.UTC().Format(time.RFC3339), "message": why + ". Changes may be missing: all since the last one that is there"}
		if !last.IsZero() {
			details["lastChangeAt"] = last.UTC().Format(time.RFC3339)
		}
		rec.Record(context.Background(), audit.Event{
			Event: audit.DatabaseChangesLost, Outcome: audit.Failure, Actor: audit.SystemActor("database"), Target: &audit.Target{Kind: "Database", Name: database}, Details: details,
		})
	}
}

// openWaiting opens a database on a server, and waits for databaseWait while
// that does not answer or does not let meshi in: it may start at the same time,
// or somebody is about to make the database or to change the password. The log
// has each reason once.
func openWaiting(ctx context.Context, opts sqlstore.Options, log logr.Logger) (*sqlstore.Store, error) {
	said := ""
	for end := time.Now().Add(databaseWait); ; {
		store, err := sqlstore.Open(ctx, opts)
		if err == nil || ctx.Err() != nil || !sqlstore.MayPass(err) {
			return store, err
		}
		if time.Now().After(end) {
			return nil, fmt.Errorf("after %.0f seconds of waiting: %w", databaseWait.Seconds(), err)
		}
		if reason := withoutDigits(err.Error()); reason != said {
			said = reason
			log.Info(fmt.Sprintf("the database does not open yet; trying again, for %.0f seconds at most", databaseWait.Seconds()), "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(databasePause):
		}
	}
}

// withoutDigits is text without what differs between two attempts, such as
// this side's port.
func withoutDigits(text string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return -1
		}
		return r
	}, text)
}

// commandLine is one of meshi's commands for this database, to copy. Where the
// database is that of the service on this machine, the command finds its
// settings by itself.
func (o Options) commandLine(words string) string {
	line := "meshi " + words
	if !o.onPostgres() {
		return line
	}
	at, err := o.postgres()
	if err != nil || o.ofService(at) {
		return line
	}
	if at.Password == "" { // else it is in the variable, where the command finds it too
		line += " --database " + quoted(at.URL())
	}
	for _, f := range [][2]string{{"database-password-file", o.DatabasePasswordFile}, {"database-key-file", o.DatabaseKeyFile},
		{"tokens-dir", o.TokensDir}, {"auth-config", o.AuthConfig}} {
		if f[1] != "" {
			line += " --" + f[0] + " " + quoted(absolute(f[1]))
		}
	}
	if o.SystemNamespace != "" && o.SystemNamespace != DatabaseSystemNamespace {
		line += " --system-namespace " + o.SystemNamespace
	}
	return line
}

// ofService says whether the settings of meshi's service on this machine name
// the same database and key file.
func (o Options) ofService(at *sqlstore.Postgres) bool {
	settings, err := readSettings(serviceSettings)
	if err != nil || settings == nil {
		return false
	}
	flags := serviceFlags(settings[argsVariable])
	url, ok := flags["database"]
	if !ok {
		url = settings[DatabaseVariable]
	}
	other, err := sqlstore.ParsePostgres(url)
	return err == nil && other.String() == at.String() && absolute(flags["database-key-file"]) == absolute(o.DatabaseKeyFile)
}

// serviceSettings is where the settings of meshi's service are (a variable for
// the tests).
var serviceSettings = command.SettingsFile

// quoted is s for a shell, in quotes where it needs them.
func quoted(s string) string {
	if strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("-._/:@%,+=", r)
	}) {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`").Replace(s) + `"`
	}
	return s
}
