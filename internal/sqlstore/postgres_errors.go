// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5/pgconn"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/ofzhur/meshi/internal/inprocess"
)

// Codes of PostgreSQL's errors (SQLSTATE).
const (
	deadlockDetected   = "40P01"
	serializationFails = "40001"
	readOnly           = "25006"
	undefinedColumn    = "42703"
	noPrivilege        = "42501"
	noDatabase         = "3D000"
	dataCorrupted      = "XX001"
	indexCorrupted     = "XX002"
	tooManyConnections = "53300"
	diskFull           = "53100"
	lockNotAvailable   = "55P03"
	queryCanceled      = "57014"
	cannotConnectNow   = "57P03"
	limitExceeded      = "54000"
)

// sqlState is the code of err, or "" when it does not come from the server.
func sqlState(err error) string {
	var e *pgconn.PgError
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// class is the first two characters of a code.
func class(code string) string { return code[:min(2, len(code))] }

// fatal says that the server has closed the connection with err. Its
// Severity is in the language of the server.
func fatal(err *pgconn.PgError) bool {
	return err.SeverityUnlocalized == "FATAL" || err.SeverityUnlocalized == "PANIC"
}

// broke says whether err is the end of a connection that worked before.
func broke(err error) bool {
	var connecting *pgconn.ConnectError
	if errors.As(err, &connecting) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var e *pgconn.PgError
	if errors.As(err, &e) {
		return fatal(e) || class(e.Code) == "08"
	}
	for _, known := range []error{driver.ErrBadConn, sql.ErrConnDone, pgconn.ErrConnClosed, io.EOF, io.ErrUnexpectedEOF, net.ErrClosed, syscall.EPIPE, syscall.ECONNRESET} {
		if errors.Is(err, known) {
			return true
		}
	}
	var network net.Error
	return errors.As(err, &network)
}

// mayRepeat is for a write that has failed. Nothing of it is stored when its
// connection broke before the COMMIT, as the server then rolls it back, and
// when the server says so of a COMMIT without an answer.
func (*postgresDialect) mayRepeat(err error) bool {
	var unknown *unknownEndError
	if errors.As(err, &unknown) {
		return false
	}
	var aborted *abortedError
	return errors.As(err, &aborted) || errors.Is(err, errReplaced) || broke(err) || sqlState(err) == deadlockDetected || sqlState(err) == serializationFails
}

// resumes is for a watch whose read has failed. It goes on with all that may
// pass: also when the server lets nobody in for a while, or when the time of
// the read was over.
func (d *postgresDialect) resumes(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || d.failure(err).ErrStatus.Code == http.StatusServiceUnavailable
}

// failure knows the codes of PostgreSQL.
func (*postgresDialect) failure(err error) *apierrors.StatusError {
	soon := func(message string) *apierrors.StatusError {
		return inprocess.Failure(http.StatusServiceUnavailable, message)
	}
	code := sqlState(err)
	var connecting *pgconn.ConnectError
	var aborted *abortedError
	var other *otherVersionError
	var missing *missingKeyError
	switch {
	case errors.As(err, &missing):
		return inprocess.Unreadable(http.StatusServiceUnavailable, "the key of a secret has not reached this meshi yet")
	case errors.Is(err, errUnfinished):
		return soon("a backup of the database is being put back")
	case errors.As(err, &other):
		return soon("a meshi of another version has taken over the database, and this one ends")
	case code == diskFull:
		return soon("the disk of the database is full")
	case code == lockNotAvailable:
		return soon("the write before this one does not end")
	case code == tooManyConnections:
		return soon("the server of the database has too many connections")
	case code == readOnly, errors.Is(err, pgconn.ErrReadOnlyConnection):
		return soon("the server of the database takes no writes")
	case class(code) == "28", code == noDatabase:
		return soon("the server of the database does not let meshi in")
	case errors.As(err, &connecting), errors.As(err, &aborted), broke(err), code == cannotConnectNow:
		return soon("the server of the database cannot be reached")
	case code == queryCanceled, code == deadlockDetected, code == serializationFails:
		return soon("the database did not end the request")
	case class(code) == "53", class(code) == "58", // resources, and the system below the server
		code == limitExceeded: // the queue of its notifications, when some other program does not read them
		return soon("the server of the database is out of order")
	case code == dataCorrupted, code == indexCorrupted:
		return inprocess.Failure(http.StatusInternalServerError, "the database is damaged")
	}
	return inprocess.Failure(http.StatusInternalServerError, "the database failed")
}

func (*postgresDialect) advise(err error) error {
	if text := postgresAdvice(err); text != "" && !strings.Contains(err.Error(), text) {
		return fmt.Errorf("%w: %s", err, text)
	}
	return err
}

const adviceSchema = "the role of meshi needs a database that it owns, or a schema that it may make tables in, and meshi's tables there have to be its own"

func postgresAdvice(err error) string {
	switch code := sqlState(err); {
	case errors.Is(err, errForeignSchema):
		return "name a database that is empty, or that of a meshi"
	case code == noPrivilege:
		return adviceSchema
	case code == noDatabase:
		return "make it first; meshi makes only the tables in it"
	case class(code) == "28":
		return "look at the role, its password, and what the server's pg_hba.conf says about it"
	}
	return ""
}
