// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// KeyChange is how far a change of the key is, for a database on a server. A
// person does it in two runs, with days between them perhaps, on another machine,
// or somebody else does the second one. So each run looks here first.
//
// It names keys by their ids.
type KeyChange struct {
	// KeyFile is the key file of this machine, and Spare are the keys in it that
	// nothing in the database needs, each with the number of its line: old ones, or
	// one that a person has added by hand and UseKey does not know of. Lacks says
	// that KeyFile lacks one that the database needs.
	KeyFile string
	Spare   []string
	Lacks   bool
	// Seals is the key that seals. Next is the one that AddKey or UseKey has
	// added and that seals nothing yet, or "", and Here says that KeyFile has it.
	Seals, Next string
	Here        bool
	// Unfinished says that SwitchKey has begun, and Left are the older keys that
	// Secrets are still sealed with. The next SwitchKey goes on.
	Unfinished bool
	Left       []string
	// With are the other processes of meshi that are connected to the database
	// and have Next, and Without those that lack it, for a message; both are empty
	// without a Next. Reads says that one of these is on this machine, and so reads
	// KeyFile again in a moment.
	With, Without []string
	Reads         bool
	// Wait is how long SwitchKey refuses to begin yet (returnTime).
	Wait time.Duration

	// keys are those in KeyFile.
	keys Keys
}

// CheckKeyID is the error for what is no id of a key. It does not repeat it: that
// may be the key itself.
func CheckKeyID(id string) error {
	if !isKeyID(id) {
		return errNoKeyID
	}
	return nil
}

// Takes is the error for a key that UseKey would not take, as KeyFile lacks it, or
// as it seals already.
func (c *KeyChange) Takes(id string) error {
	switch {
	case id == c.Seals:
		return fmt.Errorf("the key %s is the one that seals already", id)
	case !c.keys.has(id):
		return fmt.Errorf("the key file %s has no key %s: it has the key %s", c.KeyFile, id, strings.Join(c.keys.ids(), andKey))
	}
	return nil
}

// KeyRead is how long a process of meshi may take to read its key file again.
func KeyRead() time.Duration { return 2 * lookInterval }

// KeyChange says how far a change of the key is. Like every command it needs a key
// file with each key that the database needs.
func (s *Store) KeyChange(ctx context.Context) (*KeyChange, error) {
	d, ok := s.db.(*postgresDialect)
	if !ok {
		return nil, errors.New("the key of a database that one meshi has for itself changes in one step")
	}
	ctx, cancel := s.limited(ctx, accessRead)
	defer cancel()
	var c *KeyChange
	err := s.read(ctx, func(tx snapshot) (err error) {
		c, err = d.keyChange(ctx, tx)
		return err
	})
	return c, err
}

func (d *postgresDialect) keyChange(ctx context.Context, tx querier) (*KeyChange, error) {
	c := &KeyChange{KeyFile: d.keys.file}
	var begun int64
	if err := tx.QueryRowContext(ctx, `SELECT seal_key, next_key, history_at FROM meta WHERE id = 1`).Scan(&c.Seals, &c.Next, &begun); err != nil {
		return nil, err
	}
	needed, err := neededIn(ctx, tx, c.Seals)
	if err != nil {
		return nil, err
	}
	lines, err := readKeyLines(d.keys.file)
	if err != nil {
		return nil, err
	}
	if err := lacksKey(d.keys.file, lines.keys(), needed); err != nil {
		return nil, err
	}
	c.follow(needed, lines)
	if c.Wait, err = early(ctx, tx, time.UnixMicro(begun)); err != nil {
		return nil, err
	}
	all, err := d.replicas(ctx, tx)
	if err != nil {
		return nil, err
	}
	c.among(all, d.session.host)
	return c, nil
}

// among fills in who of all has Next. host is the name of this machine.
func (c *KeyChange) among(all []replica, host string) {
	if c.Next == "" {
		return
	}
	for _, r := range all {
		who, has := r.String(), slices.Contains(r.keys, c.Next)
		if !has && r.more {
			who += ", which has more keys than the server shows: if this one is among them, it says so within " + KeyRead().String()
		}
		switch {
		case has && !slices.Contains(c.With, who):
			c.With = append(c.With, who)
		case !has && !slices.Contains(c.Without, who):
			c.Without = append(c.Without, who)
		}
		c.Reads = c.Reads || !has && r.host == host && r.silent < silentAfter
	}
}

// follow fills in what Seals and Next mean, with the keys that the database needs,
// the one that seals first, and the lines of the key file.
func (c *KeyChange) follow(needed []string, lines keyLines) {
	c.keys = lines.keys()
	c.Left = needed[1:]
	if c.Unfinished = c.Next == c.Seals || c.Next == "" && len(c.Left) > 0; c.Unfinished { // as switchKey has it
		c.Next = ""
	}
	c.Here = c.Next != "" && c.keys.has(c.Next)
	c.Lacks = slices.ContainsFunc(needed, func(id string) bool { return !c.keys.has(id) })
	for i, l := range lines {
		if l.key != nil && l.key.id != c.Next && !slices.Contains(needed, l.key.id) {
			c.Spare = append(c.Spare, fmt.Sprintf("%s (line %d)", l.key.id, i+1))
		}
	}
}
