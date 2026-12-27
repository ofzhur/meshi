// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/sqlstore"
)

// dumpBefore is the name of the backup that a person makes before a key is
// forgotten.
const dumpBefore = "meshi-before-forget-key.dump"

// postgresForgetKey is databaseForgetKey for a database on a server. There is no
// lock that says that no meshi runs, and no copy of the database is kept beside it.
// The database says who is connected, and a person makes a dump first.
func postgresForgetKey(ctx context.Context, e *Env, c Call, a *Answer) error {
	p := e.Postgres
	lost, err := p.Lost(ctx, c.NewKey, kindAccounts, kindHosts, kindUsers)
	if err != nil {
		return err
	}
	if len(lost.Forgotten) > 0 {
		a.line("Nothing is left to do here: the key file %s has the key that this command has made in place of the lost key %s, and the database seals with it.", lost.KeyFile, strings.Join(lost.Forgotten, " and the key "))
		a.line("Every machine with a meshi on the database needs a copy of that file before its meshi starts. What went with the lost key has to be entered anew: an account without its credentials says so in the UI, and 'meshi user list' has the users.")
		return nil
	}
	l, err := readLosses(lost)
	if err != nil {
		return fmt.Errorf("reading the database %s: %w", e.Database, err)
	}
	l.onServer = true
	if asks := l.asks(); !c.agreed(asks) {
		var before Answer
		c.meanwhile(&before, "something else is lost now than what was listed")
		l.introduce(&before, e.Database)
		if lost.New != "" {
			before.line("The key %s in the key file %s seals from then on.", lost.New, lost.KeyFile)
		}
		if len(lost.Secrets) > 0 {
			before.line("No copy of the database is kept beside it. Make a backup now, in another window, before you go on:")
			p.dump(&before, dumpBefore)
			before.line("If the lost key turns up after all, that brings everything back, together with it: 'meshi database restore' prints the steps. Without the key it is worth no more than the database now.")
		}
		q := question{before: before.Output, asks: asks, word: forgetWord,
			text: fmt.Sprintf("what is listed above is deleted (%s), and has to be entered anew. Everything else stays%s. Only your own backup has the database until now", counted(len(lost.Secrets), "secret"), l.stays())}
		if len(lost.Secrets) == 0 {
			q.text = "the database takes another key in the place of that one. No secret goes. But a key file with that key, on whatever machine, is worth nothing then"
		}
		return q
	}
	record := func(outcome string, more map[string]string) {
		more["keyID"] = strings.Join(lost.Keys, ",")
		e.Audit.Record(ctx, audit.Event{Event: audit.DatabaseKeyForgotten, Outcome: outcome, Actor: c.actor(), Target: e.database(), Reason: c.reason(), Details: more})
	}
	done, err := p.Forget(ctx, lost, l.amendments(e.Now())...)
	if err != nil && sqlstore.MayBeStored(err) {
		record(audit.Failure, map[string]string{"message": "the database did not say whether it is stored"})
	}
	if done == nil {
		return err
	}
	details := map[string]string{"secrets": fmt.Sprint(done.Secrets)}
	if done.New != "" {
		details["newKeyID"] = done.New
	}
	record(audit.Success, details)
	if done.Secrets > 0 {
		a.line("%s deleted, which nobody could open without the key %s. Everything else is as it was%s.", had(done.Secrets, "secret"), strings.Join(done.Keys, " and the key "), l.stays())
	} else {
		a.line("The database does not need the key %s any more. No secret has been deleted.", strings.Join(done.Keys, " and the key "))
	}
	switch {
	case done.New != "":
		a.line("The key %s in the file %s is the new one. Copy that file to every other machine with a meshi on the database now, before its meshi starts: without it, or with an older file, a meshi does not start. Keep an older key file that is there under another name: it may have the lost key.", done.New, done.KeyFile)
		if lost.NoKeyFile && os.Geteuid() == 0 {
			a.line("The file belongs to root, as its directory does: give it to the user who runs meshi (chown), or meshi cannot read it.")
		}
	default:
		a.line("The key file %s stays as it is: it has the key of the other secrets, and the key %s seals. Every other machine with a meshi on the database needs that key in its key file too, before its meshi starts.", done.KeyFile, done.Seals)
	}
	turnsUp := ""
	if done.Secrets > 0 {
		turnsUp = " If the lost key turns up, put your backup from before back, and add the line of that key to the key file, below what is there."
	}
	a.line("Keep a copy of the key file, in another place than the backups of the database.%s", turnsUp)
	l.finish(a)
	return err
}

// asks names what the question is about: exactly these keys, and these secrets.
func (l *losses) asks() string {
	names := slices.Clone(l.lost.Keys)
	for _, s := range l.lost.Secrets {
		names = append(names, string(s.GetUID()))
	}
	slices.Sort(names)
	return "forget " + strings.Join(names, " ")
}
