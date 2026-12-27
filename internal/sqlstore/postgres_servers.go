// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5/pgconn"
)

// When another server takes the place of one, the connections to the old one
// may live on, for it is frozen, or cut off from the others only. Then a
// process would write on one server and read on the other. So each connection
// knows its server, and the newest one says where the address of the database
// leads now. Those to another server are given up at their next use.
//
// This does not find two servers that both take writes for good, and nobody
// but who runs them can prevent that: a standby must not take over before the
// old server is known to have ended. As long as all connections of a process
// lead to the old one, nothing tells it. That ends with the first new one,
// which is after connectionLifetime at the latest.

// connectionUse is what a connection is for.
type connectionUse int

const (
	usedToRead connectionUse = iota
	usedToWrite
	usedToListen
	// usedToAsk is for the question about the end of a write.
	usedToAsk
)

// errReplaced says that a connection is not to the server that the newest one
// is to. The driver's error in it has the pools make another one.
var errReplaced = fmt.Errorf("the connection is to a server of the database that another one has replaced: %w", driver.ErrBadConn)

// servers says which servers the connections of this process are to.
type servers struct {
	mu sync.Mutex
	// begun counts the connections. newest is the number of the one that has
	// told current: a connection that took longer to make says less.
	begun, newest int64
	current       string
	// last has the server of the last connection to write and to listen on.
	last map[connectionUse]string
}

// begins is the number of a connection that is about to be made.
func (s *servers) begins() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.begun++
	return s.begun
}

// arrived notes the server of a new connection, and refuses one that is older
// than what is known.
func (s *servers) arrived(number int64, use connectionUse, server string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if number < s.newest && server != s.current {
		return errReplaced
	}
	s.newest, s.current = max(number, s.newest), server
	if s.last == nil {
		s.last = map[connectionUse]string{}
	}
	s.last[use] = server
	return nil
}

// closed notes that there is no connection for use any more.
func (s *servers) closed(use connectionUse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.last, use)
}

// check refuses a connection to another server than the current one.
func (s *servers) check(conn *pgconn.PgConn) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if dialerOf(conn).server != s.current {
		return errReplaced
	}
	return nil
}

// left says whether the last connection for use was to another server than the
// current one.
func (s *servers) left(use connectionUse) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	server, known := s.last[use]
	return known && server != s.current
}

var errApart = errors.New("the connections to the database are to different servers")

// together fails while the process would not write, read and listen on the same
// server. The reads are on the current one, as those that are not are refused.
func (d *postgresDialect) together() error {
	if d.servers.left(usedToWrite) || d.servers.left(usedToListen) {
		return errApart
	}
	return nil
}
