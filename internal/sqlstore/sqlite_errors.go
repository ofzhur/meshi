// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"syscall"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/ofzhur/meshi/internal/inprocess"
)

// advise adds to err, for which the database did not open, what the person
// who started meshi can do about it, unless it says that already. The
// errors that are made here say it themselves; this is for those of the
// system and of SQLite.
func advise(err error) error {
	if text := adviceFor(err); text != "" && !strings.Contains(err.Error(), text) {
		return fmt.Errorf("%w: %s", err, text)
	}
	return err
}

// What to do about the causes that have more than one error.
const (
	adviceRights  = "the user who runs meshi needs the right to read and write this file, and to make files in its directory"
	adviceForeign = "name the database of a meshi, or a file that does not exist yet"
	adviceFull    = "make room on the disk"
)

func adviceFor(err error) string {
	switch {
	case errors.Is(err, fs.ErrPermission):
		return adviceRights
	case errors.Is(err, errForeign):
		return adviceForeign
	case errors.Is(err, syscall.ENOSPC):
		return adviceFull
	}
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return ""
	}
	return adviceForCode(e.Code())
}

// isBusy says whether err is SQLite's for a database that another program
// has open.
func isBusy(err error) bool {
	var e *sqlite.Error
	return errors.As(err, &e) && (e.Code()&0xff == sqlite3.SQLITE_BUSY || e.Code()&0xff == sqlite3.SQLITE_LOCKED)
}

// adviceForCode is adviceFor for a result code of SQLite.
func adviceForCode(code int) string {
	switch code & 0xff { // the rest of the code is the detail
	case sqlite3.SQLITE_NOTADB:
		return adviceForeign
	case sqlite3.SQLITE_CORRUPT:
		return "the file is damaged; put the database and its key file back from a backup"
	case sqlite3.SQLITE_FULL:
		return adviceFull
	case sqlite3.SQLITE_IOERR:
		// SQLite also says this when there is no room for its log's index.
		return "the disk may be full or failing: make room on it, or look at the system's log"
	case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
		return "another program has it open, such as a shell of SQLite; end that one"
	case sqlite3.SQLITE_CANTOPEN, sqlite3.SQLITE_READONLY, sqlite3.SQLITE_PERM:
		return adviceRights
	}
	return ""
}

// mayRepeat is never true: there is no connection that could break.
func (*sqliteDialect) mayRepeat(error) bool { return false }

// failure knows the result codes of SQLite.
func (*sqliteDialect) failure(err error) *apierrors.StatusError {
	var e *sqlite.Error
	if errors.As(err, &e) {
		switch e.Code() & 0xff { // the rest of the code is the detail
		case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
			return inprocess.Failure(http.StatusServiceUnavailable, "another program has locked the database")
		case sqlite3.SQLITE_FULL:
			return inprocess.Failure(http.StatusServiceUnavailable, "the disk of the database is full")
		case sqlite3.SQLITE_IOERR, sqlite3.SQLITE_CANTOPEN, sqlite3.SQLITE_READONLY, sqlite3.SQLITE_NOMEM:
			return inprocess.Failure(http.StatusServiceUnavailable, "the file of the database cannot be read or written")
		case sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB:
			return inprocess.Failure(http.StatusInternalServerError, "the file of the database is damaged")
		}
	}
	return inprocess.Failure(http.StatusInternalServerError, "the database failed")
}
