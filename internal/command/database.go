// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/sqlstore"
)

func (e *Env) database() *audit.Target { return &audit.Target{Kind: "Database", Name: e.Database} }

func databaseRotateKey(ctx context.Context, e *Env, c Call, a *Answer) error {
	if e.Postgres != nil {
		return postgresRotateKey(ctx, e, c, a)
	}
	if c.NewKey != "" {
		return errNewKeyHere
	}
	if !c.Yes {
		return ask("the old key goes out of the key file %s, and backups of the database until now open with the old key only. Keep a copy of that file with them first", e.KeyFile)
	}
	done, err := e.Store.RotateKey(ctx)
	if err != nil {
		// The new key may be in the file already.
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			e.Audit.Record(ctx, audit.Event{Event: audit.DatabaseKeyRotated, Outcome: audit.Failure, Actor: c.actor(), Target: e.database(), Reason: c.reason()})
		}
		return err
	}
	e.Audit.Record(ctx, audit.Event{
		Event: audit.DatabaseKeyRotated, Outcome: audit.Success, Actor: c.actor(), Target: e.database(), Reason: c.reason(),
		Details: map[string]string{"keyID": done.New, "removed": strings.Join(done.Removed, ","), "secrets": fmt.Sprint(done.Resealed)},
	})
	a.line("The database has the new key %s, in the file %s.", done.New, done.KeyFile)
	a.line("%s encrypted with it again.", had(done.Resealed, "secret"))
	if len(done.Removed) > 0 {
		a.line("No longer in the file, as nothing needs it: the old key %s.", strings.Join(done.Removed, ", "))
	}
	a.line("Make a new backup of the database and of the key file, and keep the two apart. Older backups of the database need the older key file.")
	return nil
}

// had is "1 secret has been" or "2 secrets have been".
func had(n int, one string) string {
	if n == 1 {
		return counted(n, one) + " has been"
	}
	return counted(n, one) + " have been"
}

func databaseBackup(ctx context.Context, e *Env, c Call, a *Answer) error {
	if e.Postgres != nil {
		return postgresBackup(e, c, a)
	}
	target, err := filepath.Abs(c.Args[0])
	if err != nil {
		return err
	}
	done, err := e.File.Backup(ctx, target, e.KeyFile)
	if err != nil {
		return err
	}
	a.line("Wrote the backup %s (%s).", target, bytesText(done.Size))
	err = keyOfBackup(e.KeyFile, &done.Keys, a)
	tokens := token.Files{Dir: e.TokensDir}
	switch {
	case e.DefaultTokensDir:
		a.line("The shared tokens, where there are any, are not in it: they are in %s, or in the directory that meshi's flag --tokens-dir names.", e.TokensDir)
	case e.TokensDir != "" && slices.ContainsFunc(token.Roles, tokens.Has):
		a.line("The shared tokens are not in it: they are in %s.", e.TokensDir)
	}
	if e.AuthConfig != "" {
		a.line("auth.yaml is not in it: it is %s.", e.AuthConfig)
	}
	return err
}

// keyOfBackup says where the key of a backup is. A backup whose key is not
// there is an error: it is written, and worth little.
func keyOfBackup(file string, need *sqlstore.KeyNeed, a *Answer) error {
	const lost = "the backup is written, but the key %s, which encrypts secrets in it, "
	used := strings.Join(need.Used, " and ")
	switch {
	case len(need.Used) == 0:
		a.line("There are no secrets in it, so it needs no key.")
	case need.Unread != nil:
		return fmt.Errorf(lost+"could not be looked up: %w. Put the key file back, or name the right one with --database-key-file: without the key, nobody can read them again", used, need.Unread)
	case len(need.Lost) > 0:
		return fmt.Errorf(lost+"is not in the key file %s: without it, nobody can read them again. Find the file that has it, or make another backup if somebody has just changed the key",
			strings.Join(need.Lost, " and "), file)
	case len(need.Behind) > 0:
		a.line("The secrets in it are encrypted, and the backup needs the key %s. It is in %s, and leaves that file soon: a rotate-key is under way, or was interrupted. Copy the file now, or make another backup after 'meshi database rotate-key'. Without the key, nobody can read them again.", used, file)
	default:
		a.line("The secrets in it are encrypted, and their key %s is not in it. It is in %s, and belongs to the backup: without it, nobody can read them again. Keep a copy of it, in another place than the backup.", used, file)
	}
	return nil
}

func databaseRestore(ctx context.Context, e *Env, c Call, a *Answer) error {
	if e.Postgres != nil {
		return postgresRestore(ctx, e, c, a)
	}
	from, err := filepath.Abs(c.Args[0])
	if err != nil {
		return err
	}
	if st, err := os.Stat(e.Database); err == nil && st.Size() > 0 && !c.Yes {
		have, err := e.File.CheckRestore(ctx, from, e.KeyFile)
		if err != nil {
			return err
		}
		return ask("the backup %s (%s) takes the place of the database %s, and what meshi has done since the backup is not in it. The database until now is kept beside it",
			from, contents(have.Kinds), e.Database)
	}
	done, err := e.File.Restore(ctx, from, e.KeyFile, e.Now())
	if err != nil {
		return err
	}
	e.Audit.Record(ctx, audit.Event{
		Event: audit.DatabaseRestored, Outcome: audit.Success, Actor: c.actor(), Target: e.database(), Reason: c.reason(),
		Details: map[string]string{"from": from, "kept": strings.Join(done.Kept(), ",")},
	})
	a.line("The database %s is now what is in the backup %s.", done.File, from)
	if done.Old != "" {
		a.line("The database until now is kept as %s. Remove it when you are sure that you do not need it.", done.Old)
	}
	for _, log := range done.OldLogs {
		a.line("There was no database, but changes that belong to one: they are kept as %s. If somebody has moved a database away from here, they are its newest changes.", log)
	}
	a.line("How people sign in, passwords, users and sessions are as they were at the backup too. To end every session: meshi keyring rotate")
	a.line("Operations that waited or ran at the time of the backup can run again when meshi starts, such as a reboot that went through since.")
	if done.Unseen > 0 {
		a.line("Servers that waited in the rescue system at the time of the backup may be in use since: meshi moves none of them back there by itself until it has found it there again.")
	}
	return nil
}

func databaseCheck(ctx context.Context, e *Env, _ Call, a *Answer) error {
	if e.Postgres != nil {
		return postgresCheck(ctx, e, a)
	}
	r, err := e.File.Check(ctx, e.KeyFile)
	if err != nil {
		return err
	}
	size := bytesText(r.Size)
	if r.LogSize > 0 {
		size += ", and " + bytesText(r.LogSize) + " of new changes beside it"
	}
	a.line("Database:  %s (%s)", r.File, size)
	a.line("Version:   %d of the tables and %d of the objects; this meshi knows %d and %d", r.Tables, r.Objects, r.KnownTables, r.KnownObjects)
	if r.Kinds != nil {
		a.line("Contents:  %s", contents(r.Kinds))
	}
	a.line("Key file:  %s", r.KeyFile)
	for _, k := range r.Keys {
		where := ""
		if !k.InFile {
			where = ", and is not in the key file"
		}
		a.line("Key:       %s encrypts %s%s", k.ID, counted(k.Secrets, "secret"), where)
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

// kindNames are the objects that a person knows, in the order in which
// contents has them.
var kindNames = []struct{ kind, one string }{
	{kindAccounts, "account"},
	{kindHosts, "host"},
	{"meshiosprofiles.infrastructure.cluster.x-k8s.io", "OS profile"},
	{kindUsers, "user"},
	{"meshirolebindings.auth.meshi.zhurko.de", "role binding"},
	{"meshisessions.auth.meshi.zhurko.de", "session"},
	{kindSecrets, "secret"},
}

// contents says how many objects there are of each kind that a person
// knows.
func contents(kinds map[string]int) string {
	rest := maps.Clone(kinds)
	delete(rest, kindLeases) // where meshi notes something about itself
	var parts []string
	for _, k := range kindNames {
		if n := rest[k.kind]; n > 0 {
			parts = append(parts, counted(n, k.one))
		}
		delete(rest, k.kind)
	}
	others := 0
	for _, n := range rest {
		others += n
	}
	if others > 0 {
		parts = append(parts, counted(others, "other object"))
	}
	if len(parts) == 0 {
		return "empty"
	}
	return strings.Join(parts, ", ")
}

// bytesText is a size for people.
func bytesText(n int64) string {
	const kib, mib, gib = 1 << 10, 1 << 20, 1 << 30
	switch {
	case n < mib:
		return fmt.Sprintf("%.0f KiB", float64(n)/kib)
	case n < gib:
		return fmt.Sprintf("%.1f MiB", float64(n)/mib)
	}
	return fmt.Sprintf("%.1f GiB", float64(n)/gib)
}
