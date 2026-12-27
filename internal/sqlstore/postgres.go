// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"crypto/x509"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"slices"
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
	// Others are further servers that may have the database, one after the other
	// when a standby takes over. meshi uses the first one that takes writes.
	Others []PostgresServer
	User   string
	// Password is in nothing that is printed or logged: see String.
	Password string `json:"-"`
	// PasswordFile has the password in the place of Password. It is read for
	// each new connection, so a new password needs no restart.
	PasswordFile string
	Database     string
	// TLS is the value of sslmode, or "" for the default (tls). RootCert, Cert
	// and Key are those of sslrootcert, sslcert and sslkey.
	TLS, RootCert, Cert, Key string
}

// applicationName is the first word of the name that the server shows for
// meshi's sessions (sessionName).
const applicationName = "meshi"

// String names the database, without the password, for errors and logs.
func (p Postgres) String() string {
	var servers []string
	for _, s := range p.servers() {
		servers = append(servers, s.String())
	}
	return "postgres://" + escape(p.User) + "@" + strings.Join(servers, ",") + "/" + escape(p.Database)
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
// (abandonedSettings), and for every session within a minute and a half
// (sessionSettings).
var keepAlive = net.KeepAliveConfig{Enable: true, Idle: 5 * time.Second, Interval: 2 * time.Second, Count: 3}

// neutral has every setting that the driver would otherwise take from a PG*
// variable or from a file in the home directory. config replaces what
// matters of it. None of it is a secret, for the driver quotes it in its
// errors.
//
// require_auth: the driver would hand the password over in clear text to
// whoever answers at the address and asks for it so. With SCRAM the other end
// gets nothing that it could sign in with. MD5 is not among them: PostgreSQL has
// had SCRAM since version 10, and is giving MD5 up. "none" is a server that asks
// for no password. What else is right depends on the password and on the
// certificate (authentication).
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
	// The driver has the certificates of each server from here. Of two settings
	// with one name it takes the later one.
	secured, err := p.secured()
	if err != nil {
		return nil, err
	}
	c, err := pgx.ParseConfig(settings + secured)
	if err != nil {
		// Without the settings, which are no words of the person who reads it.
		if cause := errors.Unwrap(err); cause != nil {
			err = cause
		}
		return nil, &settingsError{fmt.Errorf("the certificate in %s and %s: %w", parameterCert, parameterKey, err)}
	}
	if p.TLS == "" && p.tls() == tlsOff {
		// The name of this machine is all that says that TLS is not needed.
		c.LookupFunc = onlyLocal(c.LookupFunc)
	}
	c.RequireAuth = p.authentication()
	c.User, c.Password, c.Database = p.User, p.Password, p.Database
	c.ConnectTimeout = connectTimeout
	c.RuntimeParams = map[string]string{"client_encoding": "UTF8"} // and the name, see prepare
	c.OnPgError = func(_ *pgconn.PgConn, err *pgconn.PgError) bool { return !fatal(err) }
	return c, nil
}

// checked says that a certificate tells who the server is.
func (p Postgres) checked() bool {
	mode := p.tls()
	return (mode == tlsFull || mode == tlsChain) && !slices.ContainsFunc(p.servers(), PostgresServer.socket)
}

func (p Postgres) hasPassword() bool { return p.Password != "" || p.PasswordFile != "" }

// authentication is how the server may ask who meshi is (neutral). Where a
// certificate says who the server is, in every way. Otherwise SCRAM alone does:
// with it both ends show that they know the password. So a server that lets
// meshi in without a question, although meshi has a password, is refused: it may
// be anybody's who has taken the address, even on this machine.
func (p Postgres) authentication() string {
	switch {
	case p.checked():
		return "scram-sha-256,none,password,md5"
	case p.hasPassword():
		return "scram-sha-256"
	}
	return "scram-sha-256,none"
}

// settingsError says that the settings of the connection are wrong, whatever the
// server says.
type settingsError struct{ error }

func (e *settingsError) Unwrap() error { return e.error }

// secured are the settings with the servers, and how each connection to them is
// protected.
func (p Postgres) secured() (string, error) {
	var hosts, ports []string
	for _, s := range p.servers() {
		hosts, ports = append(hosts, s.Host), append(ports, strconv.Itoa(int(s.Port)))
	}
	root := p.RootCert
	switch {
	case root == systemRoots:
		root = "" // which the driver takes for the same here, with any mode
	case root != "":
		text, err := os.ReadFile(root)
		if err != nil {
			return "", &settingsError{fmt.Errorf("the certificates in %s: %w", parameterRootCert, err)}
		}
		if !x509.NewCertPool().AppendCertsFromPEM(text) {
			return "", &settingsError{fmt.Errorf("the file %s in %s has no certificate: it needs those of the CA, in PEM", root, parameterRootCert)}
		}
	}
	for name, file := range map[string]string{parameterCert: p.Cert, parameterKey: p.Key} {
		if file == "" {
			continue
		}
		if _, err := os.ReadFile(file); err != nil {
			return "", &settingsError{fmt.Errorf("the file in %s: %w", name, err)}
		}
	}
	var out strings.Builder
	for _, s := range [][2]string{{"host", strings.Join(hosts, ",")}, {"port", strings.Join(ports, ",")}, {parameterMode, p.tls()},
		{parameterRootCert, root}, {parameterCert, p.Cert}, {parameterKey, p.Key}} {
		out.WriteString(" " + s[0] + "='" + pgQuoted(s[1]) + "'")
	}
	return out.String(), nil
}

// onlyLocal finds with find only those addresses of a name that are this
// machine's.
func onlyLocal(find pgconn.LookupFunc) pgconn.LookupFunc {
	return func(ctx context.Context, host string) ([]string, error) {
		all, err := find(ctx, host)
		own := slices.DeleteFunc(all, func(address string) bool {
			ip, err := netip.ParseAddr(address)
			return err != nil || !ip.Unmap().IsLoopback()
		})
		if err == nil && len(own) == 0 {
			err = fmt.Errorf("%s is no address of this machine here; name the server in another way", host)
		}
		return own, err
	}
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

// sessionSettings let the server end a session within a minute and a half when
// the machine of its meshi, or the way to it, is gone. By itself a server takes hours for
// that: until then nobody could rename the database, as a restore does, and the
// switch to another key would wait for a machine that is dead (SwitchKey). The
// last one is for a session that the server has sent something, as the
// announcement of a write: no keepalive runs then. For a socket they mean
// nothing.
const sessionSettings = `SET tcp_keepalives_idle = 30; SET tcp_keepalives_interval = 10; SET tcp_keepalives_count = 3; SET tcp_user_timeout = 60000; `

// prepare gives a connection that is about to be made a dialer, and the
// password as it is now. Once it is made, it says to which server.
func (d *postgresDialect) prepare(c *pgx.ConnConfig, use connectionUse) (err error) {
	if c.Password, err = d.password.read(); err != nil {
		return err
	}
	d.key.check()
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
		results, err := conn.Exec(ctx, sessionSettings+`SELECT `+serverStart+` || ' ' || `+serverOrigin).ReadAll()
		if err != nil {
			return unnamedServer(err)
		}
		if err := scanRow(results, &mine.server); err != nil {
			return err
		}
		conn.CustomData()[dialerKey] = mine
		return d.servers.arrived(number, use, mine.server)
	}
	return nil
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
	db := sql.OpenDB(connector{d: d, Connector: stdlib.GetConnector(*d.config,
		stdlib.OptionBeforeConnect(func(_ context.Context, c *pgx.ConnConfig) error { return d.prepare(c, use) }),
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
	)})
	db.SetMaxOpenConns(size)
	db.SetMaxIdleConns(size)
	db.SetConnMaxIdleTime(connectionIdle)
	db.SetConnMaxLifetime(connectionLifetime)
	return db
}

// connector makes the connections of a pool, with errors that say what to do.
type connector struct {
	driver.Connector
	d *postgresDialect
}

func (c connector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, c.d.unconnected(err)
	}
	return conn, nil
}

// connect is a connection beside the pools.
func (d *postgresDialect) connect(ctx context.Context, use connectionUse) (*pgx.Conn, error) {
	c := d.config.Copy()
	if err := d.prepare(c, use); err != nil {
		return nil, err
	}
	conn, err := pgx.ConnectConfig(ctx, c)
	if err != nil {
		return nil, d.unconnected(err)
	}
	return conn, nil
}
