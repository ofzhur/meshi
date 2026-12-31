// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/sqlstore"
)

// Postgres is a database on a PostgreSQL server. Every command opens it by
// itself, beside the meshis that run: there is neither a socket nor a lock.
// They hear of what it writes as they hear of each other's writes.
type Postgres struct {
	// At is the database.
	At sqlstore.Postgres
	// Open opens it as it is, with its tables and its key file there.
	Open func(ctx context.Context) (env *Env, close func() error, err error)
	// Tokens are the shared tokens, when they are in the database.
	Tokens *token.Secret
	// Line is one of meshi's commands for another database on the server, with
	// the flags that it needs.
	Line func(database, words string) string
	// Check and Connected are sqlstore.CheckPostgres and
	// sqlstore.ConnectedMeshis for the database.
	Check     func(ctx context.Context) (*sqlstore.Report, error)
	Connected func(ctx context.Context) ([]string, error)
	// Lost and Forget are sqlstore.LostOnServer and sqlstore.ForgetKeyOnServer
	// for it.
	Lost   func(ctx context.Context, newKey string, kinds ...string) (*sqlstore.Lost, error)
	Forget func(ctx context.Context, lost *sqlstore.Lost, amendments ...sqlstore.Amendment) (*sqlstore.Forgotten, error)
}

// onServer finds the way for cmd to a database on a server.
func (s *Site) onServer(ctx context.Context, cmd *Command, args []string) (*way, error) {
	args, err := cmd.absolute(args)
	if err != nil {
		return nil, err
	}
	if err := s.becomeOwner(cmd, args); err != nil {
		return nil, err
	}
	env := &Env{Files: s.Files, Database: s.Database, Postgres: s.Postgres, Audit: s.Audit, Now: s.Now}
	w := &way{close: func() error { return nil }}
	if cmd.needs == needsObjects || cmd.needs == needsTokens && s.Files.TokensDir == "" && s.Postgres.Tokens != nil {
		open, closeStore, err := s.openServer(ctx, cmd, args)
		if err != nil {
			return nil, err
		}
		env, w.close = open, closeStore
	}
	w.do = func(ctx context.Context, c Call) (Answer, error) {
		c.Args = args
		return cmd.do(ctx, env, c), nil
	}
	return w, nil
}

// absolute are args with the whole names of the files among them. Somebody else
// than who typed them may not enter the directory that they are typed in, such as
// the home of root (becomeOwner).
func (c *Command) absolute(args []string) ([]string, error) {
	args = slices.Clone(args)
	for i, name := range c.Args {
		if name != fileArg {
			continue
		}
		var err error
		if args[i], err = filepath.Abs(args[i]); err != nil {
			return nil, err
		}
	}
	return args, nil
}

// openServer opens the database on the server for cmd. It waits a little for
// what the first start of a meshi may be about to make (Site.Expected).
func (s *Site) openServer(ctx context.Context, cmd *Command, args []string) (*Env, func() error, error) {
	wait := s.wait
	if wait == 0 {
		wait = waitTime
	}
	late := func(end time.Time) bool { return !s.Expected || time.Now().After(end) }
	for end := time.Now().Add(wait); ; {
		env, closeStore, err := s.Postgres.Open(ctx)
		if errors.Is(err, sqlstore.ErrNoTables) && !late(end) {
			if err := pause(ctx); err != nil {
				return nil, nil, err
			}
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		// The tokens come right after the tables.
		for cmd.file != nil && env.SignIn == SignInTokens && env.Tokens != nil && !late(end) {
			if has, err := env.Tokens.Has(ctx, authz.Role(args[0])); has || err != nil {
				break
			}
			if err := pause(ctx); err != nil {
				return nil, nil, errors.Join(err, closeStore())
			}
		}
		return env, closeStore, nil
	}
}

// becomeOwner has root go on as the user whom the key file belongs to, who is
// the one that runs meshi, before anything of meshi's is opened: what a command
// writes, that user needs, and what the files there lead to, that user decides.
// Every other user is refused.
func (s *Site) becomeOwner(cmd *Command, args []string) error {
	owner, mine := ownerOf(s.Files.KeyFile)
	me := os.Geteuid()
	switch {
	case !mine && me == 0:
		if err := become(owner); err != nil {
			return fmt.Errorf("the key file %s belongs to %s, and root cannot go on as that user here: %w. Run this command as that user, such as with sudo -u %s", s.Files.KeyFile, userText(owner), err, sudoName(owner))
		}
	case !mine:
		advice := "run this command with sudo"
		if s.Settings == "" {
			advice += ", and name the database there with --database, as sudo does not pass $MESHI_DATABASE on"
		}
		return fmt.Errorf("the key file %s belongs to %s, who runs meshi: %s", s.Files.KeyFile, userText(owner), advice)
	case me == 0:
		if why := inOtherHands(s.Files.KeyFile, 0); why != nil {
			return fmt.Errorf("root does not use the key file %s: %w", s.Files.KeyFile, why)
		}
		return s.safeToken(cmd, args)
	}
	return nil
}

// errPostgresTools ends the commands that meshi leaves to PostgreSQL's own
// programs.
var errPostgresTools = errors.New("nothing has changed: a database on a PostgreSQL server is copied and put back with PostgreSQL's own programs, as above")

func postgresBackup(e *Env, c Call, a *Answer) error {
	p := e.Postgres
	a.line("This writes a backup, also while meshi runs. pg_dump must not be older than the server:")
	p.dump(a, c.Args[0])
	a.line("The key of the secrets is not in it: it is in %s on every machine with a meshi. Keep a copy of that file, in another place than the backup: without it, nobody can read the secrets again.", e.KeyFile)
	a.line("Which key a backup needs, and whether all is well: %s", p.line("database check"))
	return errPostgresTools
}

func postgresRestore(ctx context.Context, e *Env, c Call, a *Answer) error {
	p := e.Postgres
	name := p.At.Database
	before, restored := name+"_before", name+"_restored"
	connected, connectedErr := p.Connected(ctx)
	a.line("The backup goes into a new database, which then takes the name of the present one. So nothing is lost when something goes wrong:")
	switch {
	case connectedErr != nil:
		a.line("1. Stop every meshi on the database. Which ones are connected cannot be asked now: %v", oneLine(connectedErr))
	case len(connected) == 0:
		a.line("1. Stop every meshi on the database. None is connected now.")
	default:
		slices.Sort(connected)
		a.line("1. Stop every meshi on the database. Connected now: %s", strings.Join(slices.Compact(connected), "; "))
	}
	a.line("2. As an administrator of the server, in psql. The first line fails while a meshi is connected:")
	a.line("     ALTER DATABASE %s RENAME TO %s;", sqlstore.Identifier(name), sqlstore.Identifier(before))
	a.line("     CREATE DATABASE %s OWNER %s ENCODING 'UTF8' TEMPLATE template0;", sqlstore.Identifier(restored), sqlstore.Identifier(p.At.User))
	a.line("     REVOKE CONNECT, TEMPORARY ON DATABASE %s FROM PUBLIC;", sqlstore.Identifier(restored))
	a.line("   When the first line fails although every meshi is stopped, end what a machine that lost its power or its network has left there, and type them again:")
	a.line("     SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '%s';", strings.ReplaceAll(name, "'", "''"))
	a.line("3. Put the backup there, all of it or nothing. pg_restore must not be older than the pg_dump that has written it:")
	a.line("     pg_restore --exit-on-error --single-transaction --no-owner --dbname=%s %s", shellQuoted(p.At.ClientURL(restored)), shellQuoted(c.Args[0]))
	p.systemRoots(a)
	a.line("4. Look at it, and at its key:")
	a.line("     %s", p.Line(restored, "database check"))
	a.line("5. When that finds no problem, as the administrator again:")
	a.line("     ALTER DATABASE %s RENAME TO %s;", sqlstore.Identifier(restored), sqlstore.Identifier(name))
	a.line("6. Start meshi. Remove %s when you are sure that you do not need it.", sqlstore.Identifier(before))
	return errPostgresTools
}

// line is one of meshi's commands for this database, with the flags that it needs.
func (p *Postgres) line(words string) string { return p.Line(p.At.Database, words) }

// dump is the line that writes a backup to the file target.
func (p *Postgres) dump(a *Answer, target string) {
	a.line("  pg_dump --format=custom --file=%s %s", shellQuoted(target), shellQuoted(p.At.ClientURL("")))
	p.systemRoots(a)
}

// systemRoots is a line for those whose programs do not know the word in
// ClientURL.
func (p *Postgres) systemRoots(a *Answer) {
	if strings.Contains(p.At.ClientURL(""), "sslrootcert=system") {
		a.line("     (Before version 16 the programs want a file in the place of the word system, such as /etc/ssl/certs/ca-certificates.crt.)")
	}
}

// postgresCheck is databaseCheck for a database on a server.
func postgresCheck(ctx context.Context, e *Env, a *Answer) error {
	r, err := e.Postgres.Check(ctx)
	if err != nil {
		return err
	}
	s := r.Server
	a.line("Database:  %s (%s)", r.File, bytesText(r.Size))
	kind := "the primary, with no standby connected"
	switch {
	case s.Standby:
		kind = "a standby"
	case s.Followers > 0:
		kind = "the primary, with " + counted(s.Followers, "standby or backup connection")
	}
	a.line("Server:    PostgreSQL %s, %s", s.Version, kind)
	a.line("Way there: %s", s.Way)
	standbys := "no standby is waited for"
	if s.SynchronousStandbyNames != "" {
		standbys = "synchronous_standby_names " + s.SynchronousStandbyNames
	}
	a.line("Durable:   fsync %s, synchronous_commit %s, %s", s.Fsync, s.SynchronousCommit, standbys)
	a.line("Clock:     %s", clockText(s.Ahead))
	a.line("Version:   %d of the tables and %d of the objects; this meshi knows %d and %d", r.Tables, r.Objects, r.KnownTables, r.KnownObjects)
	if r.Kinds != nil {
		a.line("Contents:  %s", contents(r.Kinds))
	}
	switch {
	case len(s.Meshis) > 0:
		slices.Sort(s.Meshis)
		a.line("Meshis:    %s", strings.Join(slices.Compact(s.Meshis), "; "))
	case s.SealKey != "": // else the check has ended before it asked
		a.line("Meshis:    none is connected")
	}
	a.line("Key file:  %s", r.KeyFile)
	for _, k := range r.Keys {
		where := ""
		if !k.InFile {
			where = ", and is not in the key file"
		}
		a.line("Key:       %s encrypts %s%s", k.ID, counted(k.Secrets, "secret"), where)
	}
	if s.SealKey != "" {
		needed := []string{s.SealKey}
		for _, k := range r.Keys {
			if k.Secrets > 0 && k.ID != s.SealKey {
				needed = append(needed, k.ID)
			}
		}
		a.line("Backups:   they need the key %s, which is not in them: keep a copy of the key file in another place", strings.Join(needed, " and the key "))
	}
	for _, text := range slices.Concat(changeNotes(s.Change), s.Notes, afterLoss(s)) {
		a.line("Note:      %s", text)
	}
	for _, p := range r.Problems {
		a.line("Problem:   %s", p)
	}
	if n := len(r.Problems); n > 0 {
		return fmt.Errorf("the database %s has %s", r.File, counted(n, "problem"))
	}
	a.line("It is in order.")
	return nil
}

// afterLoss are the notes for a database that is older than it was: put back
// from a backup, or on a standby that lacked the last changes.
func afterLoss(s *sqlstore.ServerReport) []string {
	var what, rotate string
	switch {
	case s.Moved:
		what = "it is on another server than when a meshi last wrote, or was put back from a backup"
	case !s.LostAt.IsZero():
		what = "it may have lost its last changes on " + when(s.LostAt) + ", when another server took over or a backup was put back"
	default:
		return nil
	}
	if !s.LastWrite.IsZero() {
		what += ". The last change that is there from before is of " + s.LastWrite.Local().Format("2006-01-02 15:04:05 MST") + ", by the clock of the server: what was changed after it is missing"
	}
	if !s.TokensWritten.IsZero() && (s.Moved || s.TokensWritten.Before(s.LostAt)) {
		rotate = " A shared token whose replacement is lost works again: 'meshi token rotate admin' and 'meshi token rotate viewer' end both."
	}
	return []string{what + ". How people sign in, users, their roles, passwords and sessions are as old as what is there: look whether somebody has access again who should not. To end every session: 'meshi keyring rotate'." + rotate}
}

// clockText says how the clock of the server differs from this machine's.
func clockText(ahead time.Duration) string {
	switch {
	case ahead.Abs() < 2*time.Second:
		return "as that of this machine"
	case ahead > 0:
		return ahead.String() + " ahead of that of this machine"
	}
	return ahead.Abs().String() + " behind that of this machine"
}

// shellQuoted is s as one word of a shell.
func shellQuoted(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
