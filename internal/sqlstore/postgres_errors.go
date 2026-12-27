// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"crypto/tls"
	"crypto/x509"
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
	undefinedFunction  = "42883"
	notSupported       = "0A000"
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
	var password *passwordError
	var settings *settingsError
	if errors.As(err, &connecting) || errors.As(err, &password) || errors.As(err, &settings) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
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
	if !errors.As(err, &network) {
		return false
	}
	// A number of the system by itself is such an error too, and is that of a
	// file: those of a connection come with what was done there.
	_, file := network.(syscall.Errno)
	return !file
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
	var password *passwordError
	switch {
	case errors.As(err, &password):
		return soon("the password for the database cannot be read")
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
	var unnamed *unnamedServerError
	var unknownCA x509.UnknownAuthorityError
	var otherName x509.HostnameError
	var certificate *tls.CertificateVerificationError
	switch code := sqlState(err); {
	case errors.As(err, &unnamed): // which has it already
	case errors.Is(err, errForeignSchema):
		return "name a database that is empty, or that of a meshi"
	case code == noPrivilege:
		return adviceSchema
	case code == noDatabase:
		return "make it first; meshi makes only the tables in it"
	case class(code) == "28":
		return "look at the role, its password, and what the server's pg_hba.conf says about it"
	case errors.As(err, &otherName) && len(otherName.Certificate.DNSNames)+len(otherName.Certificate.IPAddresses) == 0:
		kind := "DNS:"
		if net.ParseIP(otherName.Host) != nil {
			kind = "IP:"
		}
		return "the server's certificate has no name in the subjectAltName, and that in the CN does not count: make a new one with subjectAltName=" + kind + otherName.Host
	case errors.As(err, &otherName):
		return "the server's certificate is for another name: write a name into the URL that is in it"
	case errors.As(err, &unknownCA), errors.As(err, &certificate):
		return "this machine does not trust the server's certificate: name the file with the certificates of its CA in the URL (?sslrootcert=/path), or renew the certificate when it has expired"
	case strings.Contains(err.Error(), "server refused TLS connection"): // the driver has no type for it
		return "the server has no TLS, and meshi does not go on without: turn it on there (ssl = on). Only when nobody else can reach the way to the server, write ?sslmode=disable at the end of the URL"
	case strings.Contains(err.Error(), unasked):
		return "the server lets the role in without asking for the password, so nobody knows whether it is the right one: look at the line for the role in its pg_hba.conf (trust, peer). When that is meant so, leave the password out, or check the certificate of the server (sslmode=verify-full)"
	case strings.Contains(err.Error(), "require_auth check failed"):
		return "the server asks for the password in a way that anybody could read on the way or use again: have the role's password stored for scram-sha-256 there, or use TLS with a checked certificate (sslmode=verify-full)"
	}
	return ""
}

// unasked is in the driver's error for a server that lets meshi in without a
// question, where it had to ask (Postgres.authentication).
const unasked = "server did not complete authentication"

// unnamedServerError says that the server does not tell which one it is
// (serverOrigin), which some providers do not allow.
type unnamedServerError struct{ err error }

func (e *unnamedServerError) Error() string {
	return "the server does not say which one it is: " + e.err.Error() + ". meshi needs the functions pg_control_system() and pg_walfile_name() for that, as it could not tell otherwise when a standby has taken over or a backup was put back. " +
		"This server cannot be used unless its administrator lets the role call them"
}

func (e *unnamedServerError) Unwrap() error { return e.err }

// unnamedServer is err of the question which server it is.
func unnamedServer(err error) error {
	if code := sqlState(err); code == noPrivilege || code == undefinedFunction || code == notSupported {
		return &unnamedServerError{err}
	}
	return err
}

// unconnectedError is the error of a connection that could not be made, in one
// line, with what to do about it.
type unconnectedError struct {
	err    error
	advice string
}

func (e *unconnectedError) Error() string {
	// The driver writes a line for each address that it has tried.
	text := strings.ReplaceAll(strings.ReplaceAll(e.err.Error(), ":\n\t", ": "), "\n\t", "; ")
	if e.advice != "" {
		text += ": " + e.advice
	}
	return text
}

func (e *unconnectedError) Unwrap() error { return e.err }

// unconnected is err of a connection that could not be made.
func (d *postgresDialect) unconnected(err error) error {
	out := &unconnectedError{err: err, advice: postgresAdvice(err)}
	if file := d.password.file.name; file != "" && class(sqlState(err)) == "28" {
		out.advice += ". The password is that in the file " + file
	}
	return out
}

// MayPass says of an error of Open for a database on a server that Open may
// succeed soon, although nobody starts meshi in another way: the server does
// not answer yet, or lets nobody in, or somebody is about to make the database
// or to change the password. Everything else that is wrong stays so.
func MayPass(err error) bool {
	var unnamed *unnamedServerError
	var connecting *pgconn.ConnectError
	code := sqlState(err)
	switch {
	case errors.As(err, &unnamed):
		return false
	case errors.As(err, &connecting), errors.Is(err, errUnfinished), errors.Is(err, errReplaced), errors.Is(err, context.DeadlineExceeded), broke(err):
		return true
	}
	switch class(code) {
	case "28", "53", "57", "58":
		return true
	}
	return code == noDatabase || code == readOnly || code == lockNotAvailable || code == deadlockDetected || code == serializationFails
}
