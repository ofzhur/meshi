// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// losses are what Options.Lost of one or of several processes has heard.
type losses struct {
	mu  sync.Mutex
	at  []time.Time
	why []string
	// last is that of the last one.
	last time.Time
}

func (l *losses) add(at, last time.Time, why string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.at, l.why, l.last = append(l.at, at), append(l.why, why), last
}

func (l *losses) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.at)
}

// want checks that n losses were told, the last one with the moment that the
// database of opts has now, and with why.
func (l *losses) want(t *testing.T, opts Options, n int, why string) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.at) != n {
		t.Fatalf("%d losses were told, want %d: %q at %s", len(l.at), n, l.why, l.at)
	}
	if n == 0 {
		return
	}
	if lost := readHistory(t, opts).lost; l.at[n-1].UnixMicro() != lost || !strings.Contains(l.why[n-1], why) {
		t.Errorf("the loss was told with %d (%s), want %d (%s)", l.at[n-1].UnixMicro(), l.why[n-1], lost, why)
	}
	if last := query(t, databaseOf(opts.Postgres), `SELECT max(written) FROM commits WHERE rev < (SELECT history_began FROM meta)`); strconv.FormatInt(l.last.Unix(), 10) != last {
		t.Errorf("the last write that is there was told with %d, want %s", l.last.Unix(), last)
	}
}

// beginsHistory says whether message stores a new history.
func beginsHistory(message string) bool {
	return strings.Contains(message, "UPDATE meta SET history = ")
}

// TestPostgresLossToldOnce: the process that has begun a new history after a loss
// tells it once, also when it got no answer to that. When the server did not get
// the history either, the process begins another one, and tells that one.
func TestPostgresLossToldOnce(t *testing.T) {
	shorter(t, &lookInterval, 20*time.Millisecond)
	shorter(t, &lookAlone, 20*time.Millisecond)
	shorter(t, &repeatPause, 10*time.Millisecond)
	for what, first := range map[string]fault{
		"with an answer":            deliver,
		"stored, without an answer": swallow,
		"not stored":                cut,
	} {
		t.Run(what, func(t *testing.T) {
			direct := postgresOptions(t)
			opts, p := throughProxy(t, direct)
			var told losses
			opts.Lost = told.add
			s := openSettled(t, opts, direct)
			tries := 0
			p.script(func(message string) fault { // one at a time
				if beginsHistory(message) {
					if tries++; tries == 1 {
						return first
					}
				}
				return deliver
			})
			changeDatabase(t, s, `UPDATE meta SET origin = 'elsewhere'`)
			eventually(t, "the loss is told", func() bool { return told.count() > 0 })
			must(t, newClient(t, s).Create(t.Context(), newHost("after")))
			time.Sleep(5 * lookInterval) // for one more look at least
			told.want(t, direct, 1, "another server has taken over, or the database is a copy, or was put back from a backup")
			want := 1
			if first == cut {
				want = 2
			}
			p.script(nil)
			if tries != want {
				t.Errorf("%d new histories were sent, want %d", tries, want)
			}
		})
	}
}

// TestPostgresLossToldLate: another process has begun one more history before the
// first one hears that its own was stored. The loss is still that of the first.
func TestPostgresLossToldLate(t *testing.T) {
	shorter(t, &lookInterval, 20*time.Millisecond)
	shorter(t, &lookAlone, 20*time.Millisecond)
	shorter(t, &repeatPause, 10*time.Millisecond)
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	var told, other losses
	opts.Lost = told.add
	openSettled(t, opts, direct)
	db := elsewhere(t, direct)
	change := func(statement string) {
		t.Helper()
		_, err := db.ExecContext(t.Context(), statement)
		must(t, err)
	}
	away := false
	p.script(func(message string) fault {
		if away {
			return cut
		}
		if beginsHistory(message) {
			away = true
			return swallow
		}
		return deliver
	})
	change(`UPDATE meta SET origin = 'elsewhere'`)
	var lost historyOf
	eventually(t, "a new history", func() bool { lost = readHistory(t, direct); return lost.lost != 0 })
	told.want(t, direct, 0, "")
	change(`UPDATE meta SET server_start = 1`)
	direct.Lost = other.add
	openTest(t, direct)
	eventually(t, "one more history", func() bool { return readHistory(t, direct).history != lost.history })
	told.want(t, direct, 0, "")
	p.script(nil)
	eventually(t, "the loss is told", func() bool { return told.count() > 0 })
	time.Sleep(5 * lookInterval)
	told.want(t, direct, 1, "another server has taken over")
	other.want(t, direct, 0, "")
}
