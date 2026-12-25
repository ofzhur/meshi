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
	"maps"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

// Postgres is a database on a PostgreSQL server, and who meshi is there.
// Nothing of it is ever taken from the environment.
type Postgres struct {
	// Host is a name, an address, or the directory of a Unix socket.
	Host string
	Port uint16
	User string
	// Password is in nothing that is printed or logged: see String.
	Password string `json:"-"`
	Database string
}

// applicationName is the first word of the name that the server shows for
// meshi's sessions (sessionName).
const applicationName = "meshi"

// String names the database, without the password, for errors and logs.
func (p Postgres) String() string {
	u := url.URL{Scheme: "postgres", User: url.User(p.User), Host: net.JoinHostPort(p.Host, strconv.Itoa(int(p.Port))), Path: "/" + p.Database}
	return u.String()
}

// GoString is String: %#v would print the password.
func (p Postgres) GoString() string { return p.String() }

// Connections and times.
const (
	// postgresReaders is how many reads run at the same time. There is one
	// writer: a second one would only wait for the same lock.
	postgresReaders = 4
	// connectTimeout is for each address of the server.
	connectTimeout = 5 * time.Second
	// connectionIdle is how long a connection of the pools stays unused.
	connectionIdle = 5 * time.Minute
	// idleTimeout ends a transaction whose meshi says nothing any more: it
	// is frozen, or cut off.
	idleTimeout = 10 * time.Second
)

// How long things may take (variables for the tests).
var (
	// connectionLifetime is how old a connection becomes. Then another one
	// follows it, so that a new password is followed too.
	connectionLifetime = 30 * time.Minute
	// readLimit and writeLimit are for a whole request.
	readLimit  = 30 * time.Second
	writeLimit = 20 * time.Second
	// lockTimeout is how long a write waits for the one before it.
	lockTimeout = 15 * time.Second
	// commitLimit is how long a COMMIT may take before the server is asked on
	// another connection what has become of it, and askLimit how long a request
	// waits for that answer.
	commitLimit = 20 * time.Second
	askLimit    = 10 * time.Second
	// updateLock is how long an update of the tables waits for the reads and
	// writes that are running. Those that come later wait for it, in every
	// process, also the one with which it says whether it is ready (pingTimeout).
	// So it gives up before that, lets them go on for updatePause, and tries
	// again until updateLimit is over.
	updateLock  = 1500 * time.Millisecond
	updatePause = 3 * time.Second
	updateLimit = time.Minute
)

// keepAlive finds out within 11 s that the other end is gone, while nothing is
// on its way there. The server does the same for a transaction
// (abandonedSettings).
var keepAlive = net.KeepAliveConfig{Enable: true, Idle: 5 * time.Second, Interval: 2 * time.Second, Count: 3}

// neutral has every setting that the driver would otherwise take from a PG*
// variable or from a file in the home directory. config replaces what
// matters of it. None of it is a secret, for the driver quotes it in its
// errors.
//
// require_auth: the driver would hand the password over in clear text to
// whoever answers at the address and asks for it so. With SCRAM the other end
// gets nothing that it could sign in with. "none" is a server that asks for no
// password. MD5 is not among them: PostgreSQL has had SCRAM since version 10,
// and is giving MD5 up.
const neutral = `host=localhost port=5432 user=meshi dbname=meshi passfile='' application_name=meshi connect_timeout=0 ` +
	`sslmode=disable sslkey='' sslcert='' sslcertmode=allow sslsni='' sslrootcert='' sslpassword='' sslnegotiation='' ` +
	`target_session_attrs=read-write timezone='' options='' min_protocol_version='' max_protocol_version='' channel_binding='' require_auth='scram-sha-256,none'`

// config is the driver's configuration for the database.
func (p Postgres) config() (*pgx.ConnConfig, error) {
	settings := neutral
	if os.Getenv("PGSERVICE") != "" {
		// The one variable that no setting can take the effect from: with it
		// the driver wants a file that has the service.
		file, remove, err := emptyService()
		if err != nil {
			return nil, fmt.Errorf("PGSERVICE is set, which meshi has no use for; unset it: %w", err)
		}
		defer remove()
		settings += ` service=meshi servicefile='` + pgQuoted(file) + `'`
	}
	c, err := pgx.ParseConfig(settings)
	if err != nil {
		return nil, err
	}
	c.Host, c.Port, c.User, c.Password, c.Database = p.Host, p.Port, p.User, p.Password, p.Database
	c.TLSConfig, c.Fallbacks = nil, nil
	c.ConnectTimeout = connectTimeout
	c.RuntimeParams = map[string]string{"client_encoding": "UTF8"} // and the name, see prepare
	c.OnPgError = func(_ *pgconn.PgConn, err *pgconn.PgError) bool { return !fatal(err) }
	return c, nil
}

// emptyService makes a service file for the driver in which the service
// meshi sets nothing.
func emptyService() (name string, remove func(), err error) {
	f, err := os.CreateTemp("", "meshi-service-")
	if err != nil {
		return "", nil, err
	}
	_, err = f.WriteString("[meshi]\n")
	if err = errors.Join(err, f.Close()); err != nil {
		return "", nil, errors.Join(err, os.Remove(f.Name()))
	}
	return f.Name(), func() { _ = os.Remove(f.Name()) }, nil
}

// pgQuoted is s for a value between quotes in the driver's settings.
func pgQuoted(s string) string { return strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) }

// dialer opens the connections of the driver: one for the statements, and
// another one each time that the driver asks the server to cancel what runs
// on the first.
type dialer struct {
	net.Dialer
	// committing says that a COMMIT runs. It must not be cancelled: a server
	// that waits for a standby then keeps the transaction without the
	// standby, which nobody has decided.
	committing atomic.Bool
	// warning is what the server has warned of last (sendCommit).
	warning string
	// server is the one that the connection is to (servers), and name the one
	// that the server has for its session (postgresDialect.introduce).
	server, name string
}

var errNoCancel = errors.New("a COMMIT is not cancelled")

func (d *dialer) dial(ctx context.Context, network, address string) (net.Conn, error) {
	if d.committing.Load() {
		return nil, errNoCancel
	}
	return d.DialContext(ctx, network, address)
}

// dialerKey is where a connection has its dialer (pgconn.PgConn.CustomData).
const dialerKey = "meshi dialer"

func dialerOf(conn *pgconn.PgConn) *dialer { return conn.CustomData()[dialerKey].(*dialer) }

// prepare gives a connection that is about to be made a dialer. Once it is
// made, it says to which server.
func (d *postgresDialect) prepare(c *pgx.ConnConfig, use connectionUse) {
	number := d.servers.begins()
	mine := &dialer{Dialer: net.Dialer{Timeout: connectTimeout, KeepAliveConfig: keepAlive}, name: d.session.String()}
	c.RuntimeParams = maps.Clone(c.RuntimeParams) // the map is that of all connections
	c.RuntimeParams["application_name"] = mine.name
	c.DialFunc = mine.dial
	c.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) {
		if n.SeverityUnlocalized == "WARNING" {
			mine.warning = n.Message
		}
	}
	c.AfterConnect = func(ctx context.Context, conn *pgconn.PgConn) error {
		ctx, cancel := context.WithTimeout(ctx, connectTimeout)
		defer cancel()
		results, err := conn.Exec(ctx, `SELECT `+serverStart+` || ' ' || `+serverOrigin).ReadAll()
		if err != nil {
			return err
		}
		if err := scanRow(results, &mine.server); err != nil {
			return err
		}
		conn.CustomData()[dialerKey] = mine
		return d.servers.arrived(number, use, mine.server)
	}
}

// pool are at most size connections, each of which begins when it is
// needed. One that was idle for longer than a second is asked whether it still
// works, before it is used again, and replaced when it does not say so.
//
// The driver would do that itself, and wait for as long as the request may
// take. When a firewall between has forgotten the connections, they never say
// anything, and the kernel does not end them either: it asks nothing
// (keepAlive) while it still tries to hand over the question.
//
// One to a server that another one has replaced is made again too.
func (d *postgresDialect) pool(size int, use connectionUse) *sql.DB {
	db := sql.OpenDB(stdlib.GetConnector(*d.config,
		stdlib.OptionBeforeConnect(func(_ context.Context, c *pgx.ConnConfig) error {
			d.prepare(c, use)
			return nil
		}),
		stdlib.OptionShouldPing(func(ctx context.Context, p stdlib.ShouldPingParams) bool {
			if p.IdleDuration > time.Second {
				ctx, cancel := context.WithTimeout(ctx, pingTimeout)
				defer cancel()
				_ = p.Conn.PgConn().Ping(ctx) // without an answer, that closes it
			}
			return false
		}),
		stdlib.OptionResetSession(func(ctx context.Context, conn *pgx.Conn) error {
			if conn.IsClosed() {
				return driver.ErrBadConn
			}
			if err := d.servers.check(conn.PgConn()); err != nil {
				return err
			}
			if d.introduce(ctx, conn.PgConn()) != nil {
				return driver.ErrBadConn
			}
			return nil
		}),
	))
	db.SetMaxOpenConns(size)
	db.SetMaxIdleConns(size)
	db.SetConnMaxIdleTime(connectionIdle)
	db.SetConnMaxLifetime(connectionLifetime)
	return db
}

// connect is a connection beside the pools.
func (d *postgresDialect) connect(ctx context.Context, use connectionUse) (*pgx.Conn, error) {
	c := d.config.Copy()
	d.prepare(c, use)
	return pgx.ConnectConfig(ctx, c)
}
