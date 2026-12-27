// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/sqlstore"
)

// errNewKeyHere is for --new-key with a database in a file, whose key file meshi
// writes itself.
var errNewKeyHere = errors.New("--new-key is for a database on a PostgreSQL server; here, meshi makes the new key itself: leave it out")

// goneSoon follows the names of machines that may be gone.
const goneSoon = "The server notices within two minutes that a machine is gone"

// postgresRotateKey is databaseRotateKey for a database on a server. Each machine
// has a copy of the key file there, so it takes two runs: one adds the new key,
// then a person copies the file, and the next one has the key seal. Which of them
// this is, the database says, whoever did the one before. A yes counts for the run
// that was asked about, and for no other one that it has become meanwhile.
func postgresRotateKey(ctx context.Context, e *Env, c Call, a *Answer) error {
	if c.NewKey != "" {
		// Before anything repeats it: it may be the key itself.
		if err := sqlstore.CheckKeyID(c.NewKey); err != nil {
			return err
		}
	}
	state, err := e.Store.KeyChange(ctx)
	if err != nil {
		return err
	}
	switch {
	case state.Unfinished && c.NewKey != "":
		return fmt.Errorf("the last change of the key is not finished: the key %s seals, and not every secret is encrypted with it yet. Run this command without --new-key first: it goes on there", state.Seals)
	case state.Unfinished:
		a.line("The second run of the last change was cut off, and this one goes on there: the key %s seals.", state.Seals)
		return sealAnew(ctx, e, c, a, state)
	case c.NewKey != "" && c.NewKey == state.Next && state.Here:
		a.line("The key %s is the next one already.", state.Next)
		comesNext(e, a, state, c.NewKey)
		return nil
	case c.NewKey != "", state.Next == "", !state.Here && len(state.With) == 0:
		return addKey(ctx, e, c, a, state)
	case !state.Here:
		return fmt.Errorf("a change of the key has begun: the new key %s was added on another machine, and the key file %s lacks it. Copy the file from there, and run this command again. These meshis have the key: %s",
			state.Next, state.KeyFile, strings.Join(state.With, "; "))
	}
	return switchKey(ctx, e, c, a, state)
}

// addKey is the first run.
func addKey(ctx context.Context, e *Env, c Call, a *Answer, state *sqlstore.KeyChange) error {
	if c.NewKey != "" {
		if err := state.Takes(c.NewKey); err != nil {
			return err
		}
	}
	asks := "first " + state.Seals + " " + c.NewKey
	if !c.agreed(asks) {
		var before Answer
		c.meanwhile(&before, "somebody else has gone on with the change of the key")
		before.line("This is the first of two runs. The key %s seals every secret, and nothing of an older change is left to do.", state.Seals)
		switch {
		case state.Next != "" && c.NewKey != "":
			before.line("A change has begun with the key %s, which encrypts nothing yet: the key %s takes its place.", state.Next, c.NewKey)
		case state.Next != "":
			before.line("A change has begun with the key %s. But no meshi that is connected has it, nor has the key file here, and nothing is encrypted with it. So it begins again, with another key.", state.Next)
		}
		switch {
		case len(state.Spare) > 0 && c.NewKey == "":
			before.line("The key file %s has a key that nothing in the database needs: %s. It may be an old one, for backups from before. If somebody has just added a new one by hand, at the end of the file, answer no, and name that one with --new-key=ID.",
				state.KeyFile, strings.Join(state.Spare, ", "))
		case len(state.Spare) > 1:
			before.line("The key file %s has these keys that nothing in the database needs: %s.", state.KeyFile, strings.Join(state.Spare, ", "))
		}
		text := fmt.Sprintf("a new key is added to the key file %s, below what is there. Nothing uses it before the second run", state.KeyFile)
		if c.NewKey != "" {
			text = fmt.Sprintf("the key %s in the key file %s is the next one, and seals from the second run on. Be sure that it is the line that was just added at the end, and not an old key, which others may have", c.NewKey, state.KeyFile)
		}
		return question{before: before.Output, text: text, asks: asks}
	}
	var done *sqlstore.Rotation
	var err error
	if c.NewKey != "" {
		done, err = e.Store.UseKey(context.WithoutCancel(ctx), c.NewKey)
	} else {
		done, err = e.Store.AddKey(context.WithoutCancel(ctx))
	}
	if err != nil {
		return said(err)
	}
	e.Audit.Record(ctx, audit.Event{
		Event: audit.DatabaseKeyAdded, Outcome: audit.Success, Actor: c.actor(), Target: e.database(), Reason: c.reason(), Details: map[string]string{"keyID": done.New, "sealKeyID": state.Seals},
	})
	if c.NewKey != "" {
		a.line("The key %s, which the key file %s has, is the next one. Nothing uses it yet.", done.New, done.KeyFile)
	} else {
		a.line("The new key %s is in the key file %s. Nothing uses it yet.", done.New, done.KeyFile)
	}
	if state.Next != "" && state.Next != done.New {
		a.line("It takes the place of the key %s, with which a change had begun.", state.Next)
	}
	state, err = keyRead(ctx, e.Store)
	if err != nil {
		return fmt.Errorf("the key is added. But who has it cannot be asked: %v. 'meshi database check' says it", err)
	}
	comesNext(e, a, state, c.NewKey)
	return nil
}

// keyRead is the state once a meshi on this machine has read the key file again.
// It does that by itself, within seconds. While this command waits, its own
// session shows to others that the key is there.
func keyRead(ctx context.Context, s *sqlstore.Store) (*sqlstore.KeyChange, error) {
	for end := time.Now().Add(sqlstore.KeyRead() + time.Second); ; {
		state, err := s.KeyChange(ctx)
		if err != nil || !state.Reads || time.Now().After(end) || pause(ctx) != nil {
			return state, err
		}
	}
}

// comesNext says after a first run what a person does before the second one.
func comesNext(e *Env, a *Answer, state *sqlstore.KeyChange, byHand string) {
	a.line("This was the first of two runs. Before the second one:")
	if byHand != "" {
		a.line("1. The key file of every machine with a meshi on the database needs the line of that key, below the lines that are there.")
	} else {
		a.line("1. Copy that file to every other machine with a meshi on the database, or only its last line, below the lines that are there. A tool that writes the file has to get the line too, or it takes the key away again.")
	}
	if len(state.With) > 0 {
		a.line("   Connected now, with the new key: %s", strings.Join(state.With, "; "))
	}
	if len(state.Without) > 0 {
		a.line("   Connected now, without it: %s", strings.Join(state.Without, "; "))
	}
	if len(state.With)+len(state.Without) == 0 {
		a.line("   No meshi is connected now.")
	}
	if state.Reads {
		a.line("   One of them is on this machine, and has not read the key yet: does it have another key file?")
	}
	a.line("   A meshi that does not run now needs the key too, before it starts again.")
	a.line("2. A meshi reads the file again by itself, within %s. Who still lacks the key: %s", sqlstore.KeyRead(), e.Postgres.line("database check"))
	a.line("3. Run this once more, on a machine that has the file. Only that second run has the new key seal: %s", e.Postgres.line("database rotate-key"))
}

// switchKey is the second run.
func switchKey(ctx context.Context, e *Env, c Call, a *Answer, state *sqlstore.KeyChange) error {
	switch {
	case len(state.Without) > 0:
		has := ""
		if len(state.With) > 0 {
			has = " These have it: " + strings.Join(state.With, "; ") + "."
		}
		return fmt.Errorf("this is the second of two runs, and the new key %s cannot seal yet: not every meshi that is connected to the database has it. "+
			"Copy the key file %s, or its line with the new key, to these machines: %s.%s A meshi reads the file again within %s. Then run this command again. %s",
			state.Next, state.KeyFile, strings.Join(state.Without, "; "), has, sqlstore.KeyRead(), goneSoon)
	case state.Wait > 0:
		return fmt.Errorf("this is the second of two runs, and the new key %s cannot seal yet: the server of the database was started again, or another one has taken over, and a meshi that runs may not be connected again yet. Try again in %s",
			state.Next, state.Wait)
	}
	asks := "second " + state.Next
	if !c.agreed(asks) {
		var before Answer
		c.meanwhile(&before, "somebody else has gone on with the change of the key")
		before.line("This is the second of two runs. The first one has added the new key %s, which nothing uses yet.", state.Next)
		if len(state.With) > 0 {
			before.line("Connected now, and with the new key: %s", strings.Join(state.With, "; "))
			before.line("Is a meshi missing there, as it does not run now? Without the new key it cannot start again: copy the key file to its machine first.")
		} else {
			before.line("No meshi is connected now, so nobody but you knows which machines have one. Without the new key it cannot start again: copy the key file there first.")
		}
		before.line("Backups until now need the key %s: keep a copy of the key file with them.", state.Seals)
		return question{
			before: before.Output, asks: asks,
			text: fmt.Sprintf("the new key %s seals from now on, for every meshi on the database at once, and all secrets are encrypted with it again", state.Next),
		}
	}
	return sealAnew(ctx, e, c, a, state)
}

// sealAnew has the next key seal, and all Secrets sealed with it, or goes on with
// that.
func sealAnew(ctx context.Context, e *Env, c Call, a *Answer, before *sqlstore.KeyChange) error {
	ctx = context.WithoutCancel(ctx) // a portion takes seconds at most
	record := func(outcome string, details map[string]string) {
		e.Audit.Record(ctx, audit.Event{Event: audit.DatabaseKeyRotated, Outcome: outcome, Actor: c.actor(), Target: e.database(), Reason: c.reason(), Details: details})
	}
	done, err := e.Store.SwitchKey(ctx)
	if err != nil {
		if now, stateErr := e.Store.KeyChange(ctx); stateErr == nil && now.Unfinished {
			record(audit.Failure, map[string]string{"keyID": now.Seals})
		}
		return said(err)
	}
	details := map[string]string{"keyID": done.New, "secrets": fmt.Sprint(done.Resealed)}
	if len(done.Unneeded) > 0 {
		details["unneeded"] = strings.Join(done.Unneeded, ",")
	}
	record(audit.Success, details)
	if before.Unfinished {
		a.line("The change of the key is done: the key %s seals now, for every meshi on the database.", done.New)
	} else {
		a.line("This was the second of two runs, and the change of the key is done: the key %s seals now, for every meshi on the database.", done.New)
	}
	a.line("%s encrypted with it again.", had(done.Resealed, "secret"))
	if n := len(done.Unneeded); n > 0 {
		what, line := "the old key %s", "its line"
		if n > 1 {
			what, line = "the old keys %s", "their lines"
		}
		a.line("Nothing in the database needs "+what+" any more: %s can go out of the key file of every machine. Before that, keep a copy with the backups until now, which need it.", strings.Join(done.Unneeded, ", "), line)
	}
	a.line("A meshi that did not run just now needs the new key before it starts: copy the key file to its machine.")
	a.line("Make a new backup of the database now, and keep a copy of the key file in another place.")
	return nil
}

// said is err for a person. It does not wrap it: that a write was interrupted does
// not say here that nothing has changed.
func said(err error) error {
	if sqlstore.MayBeStored(err) {
		return fmt.Errorf("%v. Run the command again: it says how far the change is, and goes on", err)
	}
	return errors.New(err.Error())
}

// changeNotes are the notes of a check about a change of the key.
func changeNotes(c *sqlstore.KeyChange) []string {
	if c == nil {
		return nil
	}
	var out []string
	note := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	switch {
	case c.Unfinished && len(c.Left) > 0:
		note("a change of the key is not finished: the key %s seals, and there are still secrets under the key %s. 'meshi database rotate-key' goes on", c.Seals, strings.Join(c.Left, " and the key "))
	case c.Unfinished:
		note("a change of the key to %s is not finished. 'meshi database rotate-key' goes on", c.Seals)
	case c.Next != "":
		text := fmt.Sprintf("the key %s comes next: the second run of 'meshi database rotate-key' has it seal, once every meshi has it", c.Next)
		if !c.Here {
			text += ". The key file here lacks it"
		}
		switch {
		case len(c.Without) > 0:
			text += ". Connected, and without it: " + strings.Join(c.Without, "; ")
		case len(c.With) > 0:
			text += ". Every meshi that is connected has it"
		}
		out = append(out, text)
	}
	switch spare := strings.Join(c.Spare, ", "); {
	case spare == "":
	case c.Lacks:
		// After a backup was put back, say, or where forget-key ran on another machine.
		note("nothing in the database needs this key in the key file here: %s. Keep its line, for no other file may have it. If you have just added it by hand in the place of a lost key: 'meshi database forget-key --new-key=ID'", spare)
	default:
		note("nothing in the database needs this key in the key file here: %s. An old one goes with the backups that need it, and can leave the file then. A new one that was just added by hand, at the end of the file, comes next with 'meshi database rotate-key --new-key=ID'", spare)
	}
	return out
}
