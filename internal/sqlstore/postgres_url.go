// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// The values of sslmode that meshi takes. "allow" and "prefer" are not among
// them: with these a client goes on without TLS when the server says that it
// has none, and anybody on the way can say that.
const (
	tlsOff       = "disable"
	tlsUnchecked = "require"
	tlsChain     = "verify-ca"
	tlsFull      = "verify-full"
)

// systemRoots is the value of sslrootcert for the certificates that the system
// trusts, which is the default here.
const systemRoots = "system"

// The parameters that the URL may have.
const (
	parameterMode     = "sslmode"
	parameterRootCert = "sslrootcert"
	parameterCert     = "sslcert"
	parameterKey      = "sslkey"
)

const takenParameters = parameterMode + ", " + parameterRootCert + ", " + parameterCert + " and " + parameterKey

// knownParameters are other ones that a PostgreSQL client knows. A message
// names only these: a name that nobody knows may be a part of a password.
var knownParameters = []string{
	"application_name", "channel_binding", "client_encoding", "connect_timeout", "dbname", "fallback_application_name", "gssdelegation", "gssencmode", "gsslib",
	"host", "hostaddr", "keepalives", "keepalives_count", "keepalives_idle", "keepalives_interval", "krbsrvname", "load_balance_hosts", "max_protocol_version",
	"min_protocol_version", "options", "passfile", "password", "port", "replication", "require_auth", "requirepeer", "requiressl", "service", "servicefile",
	"ssl_max_protocol_version", "ssl_min_protocol_version", "sslcertmode", "sslcompression", "sslcrl", "sslcrldir", "sslnegotiation", "sslpassword", "sslsni",
	"target_session_attrs", "tcp_user_timeout", "timezone", "user",
}

const (
	defaultPostgresPort = 5432
	// defaultPostgresUser is the role of a URL that names none. Another client
	// would take the name of whoever runs it.
	defaultPostgresUser = "meshi"
	exampleURL          = "postgres://meshi@db.example.com/meshi"
	exampleSocket       = "postgres://meshi@%2Frun%2Fpostgresql/meshi"
)

// PostgresURL says whether text wants to be the URL of a database on a
// PostgreSQL server.
func PostgresURL(text string) bool {
	_, ok := cutScheme(text)
	return ok
}

func cutScheme(text string) (rest string, ok bool) {
	for _, scheme := range []string{"postgres://", "postgresql://"} {
		if len(text) >= len(scheme) && strings.EqualFold(text[:len(scheme)], scheme) {
			return text[len(scheme):], true
		}
	}
	return "", false
}

// ParsePostgres reads the URL of a database on a PostgreSQL server:
//
//	postgres://[user[:password]@]host[:port][,host[:port]...]/database[?sslmode=...&sslrootcert=...&sslcert=...&sslkey=...]
//
// Its errors go on after a word for where the URL is from, "it has ...". They
// have nothing of the URL, whatever is wrong with it: each piece may be a part
// of a password with a character that means something else in a URL. That is
// why no other parser sees it first: the errors of those quote it.
func ParsePostgres(text string) (*Postgres, error) {
	rest, ok := cutScheme(text)
	if !ok {
		return nil, errors.New("is no URL of a PostgreSQL server: write it as " + exampleURL)
	}
	if strings.ContainsFunc(rest, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return nil, errors.New("has a space, a line break or a control character in it: write them with a %, as %20 for a space")
	}
	if strings.Contains(rest, "#") {
		return nil, errors.New("has a # in it, with which a URL ends: write it as %23")
	}
	authority, path, query := rest, "", ""
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		authority, path = rest[:i], rest[i:]
	}
	path, query, hasQuery := strings.Cut(path, "?")
	if strings.Contains(path+query, "@") || strings.Count(authority, "@") > 1 {
		return nil, errors.New("has an @ where none may be: in the name of the role, in the password and in a file name write @ as %40, / as %2F, ? as %3F and : as %3A")
	}
	p := &Postgres{User: defaultPostgresUser}
	servers := authority
	if who, where, ok := strings.Cut(authority, "@"); ok {
		if err := p.readUser(who); err != nil {
			return nil, err
		}
		servers = where
	}
	if err := p.readServers(servers); err != nil {
		return nil, err
	}
	name, err := unescape(strings.TrimPrefix(path, "/"))
	switch {
	case err != nil:
		return nil, err
	case strings.Contains(strings.TrimPrefix(path, "/"), "/"):
		return nil, errors.New("has more than the name of the database after the host: write a / in the name as %2F")
	case name == "":
		return nil, errors.New("names no database: write its name after the host, as in " + exampleURL)
	}
	p.Database = name
	if hasQuery {
		if err := p.readParameters(query); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (p *Postgres) readUser(text string) (err error) {
	user, password, hasPassword := strings.Cut(text, ":")
	if p.User, err = unescape(user); err != nil {
		return err
	}
	if p.Password, err = unescape(password); err != nil {
		return err
	}
	switch {
	case p.User == "":
		return errors.New("names no role before the @: write its name there, as in " + exampleURL)
	case hasPassword && p.Password == "":
		return errors.New("has a colon before the @ and no password after it: leave the colon out, or write the password")
	}
	return nil
}

func (p *Postgres) readServers(text string) error {
	if text == "" {
		return errors.New("names no server: write its name after the //, as in " + exampleURL + ", or the directory of its socket, as in " + exampleSocket)
	}
	for i, one := range strings.Split(text, ",") {
		s, err := parseServer(one)
		if err != nil {
			return err
		}
		if i == 0 {
			p.Host, p.Port = s.Host, s.Port
			continue
		}
		p.Others = append(p.Others, s)
	}
	return nil
}

// parseServer reads a host with or without a port.
func parseServer(text string) (s PostgresServer, err error) {
	host, port, hasPort := strings.Cut(text, ":")
	bracketed := strings.HasPrefix(text, "[")
	if bracketed {
		end := strings.Index(text, "]")
		if end < 0 || end+1 < len(text) && text[end+1] != ':' {
			return s, errors.New("has a [ and no ] before the port or the end of the host")
		}
		host = text[1:end]
		port, hasPort = strings.CutPrefix(text[end+1:], ":")
	} else if strings.Contains(port, ":") {
		return s, errors.New("has more than one colon in a host: write an IPv6 address in brackets, as in postgres://meshi@[2001:db8::5]:5432/meshi, and a colon in the password as %3A")
	}
	if s.Host, err = unescape(host); err != nil {
		return s, err
	}
	s.Port = defaultPostgresPort
	if hasPort {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return s, errors.New("has a port that is no number between 1 and 65535 (write a colon in the password as %3A)")
		}
		s.Port = uint16(n)
	}
	address, notAnAddress := netip.ParseAddr(s.Host)
	switch {
	case s.Host == "":
		return s, errors.New("has a place for a server with no name in it: look at the commas and at what is before the colon")
	case strings.HasPrefix(s.Host, "/"):
		// The driver takes a list with commas.
		if bracketed || strings.Contains(s.Host, ",") {
			return s, errors.New("names the directory of a socket with a comma or in brackets, which meshi cannot use")
		}
	case bracketed && (notAnAddress != nil || !address.Is6()):
		return s, errors.New("has something in brackets that is no IPv6 address")
	case notAnAddress != nil && !hostName(s.Host):
		return s, errors.New("has a host that is neither a name nor an address")
	}
	return s, nil
}

// hostName says whether s may be the name of a host. An underscore is in none
// that DNS has by its rules, but in those of containers.
func hostName(s string) bool {
	return !strings.HasPrefix(s, "-") && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("-._", r)
	})
}

func (p *Postgres) readParameters(query string) error {
	into := map[string]*string{parameterMode: &p.TLS, parameterRootCert: &p.RootCert, parameterCert: &p.Cert, parameterKey: &p.Key}
	for one := range strings.SplitSeq(query, "&") {
		name, text, _ := strings.Cut(one, "=")
		value := into[name]
		switch {
		case value != nil:
		case name == "host":
			return errors.New("has the parameter host, which meshi does not take: write the host before the name of the database, and the directory of a socket as in " + exampleSocket)
		case name == "password", name == "passfile":
			return fmt.Errorf("has the parameter %s, which meshi does not take: put the password into a file, and name that with --database-password-file", name)
		case slices.Contains(knownParameters, name):
			return fmt.Errorf("has the parameter %s, which meshi does not take: it takes %s", name, takenParameters)
		default:
			return errors.New("has a parameter after the ? that meshi does not know: it takes " + takenParameters + " (write a ? in the password as %3F)")
		}
		if *value != "" {
			return fmt.Errorf("has the parameter %s twice", name)
		}
		var err error
		if *value, err = unescape(text); err != nil {
			return err
		}
		switch {
		case *value == "":
			return fmt.Errorf("has the parameter %s without a value", name)
		case name == parameterMode, name == parameterRootCert && *value == systemRoots:
		case !filepath.IsAbs(*value):
			return fmt.Errorf("has a file in %s that does not begin at the root: write its whole path, as /etc/meshi/%s.pem", name, name)
		}
	}
	return p.checkTLS()
}

// checkTLS refuses what no server could be asked for, or what would be another
// thing than it seems.
func (p *Postgres) checkTLS() error {
	files := p.RootCert != "" || p.Cert != "" || p.Key != ""
	switch p.TLS {
	case "", tlsChain, tlsFull:
	case "allow", "prefer":
		return errors.New("has sslmode=" + p.TLS + ", with which a connection may go on without TLS: leave sslmode out, or write sslmode=verify-full, or sslmode=disable when nobody else can reach the way to the server")
	case tlsOff, tlsUnchecked:
		if p.TLS == tlsOff && files || p.RootCert != "" {
			return errors.New("has sslmode=" + p.TLS + " beside a certificate that it does not use: write sslmode=verify-full")
		}
	default:
		return errors.New("has a value in sslmode that meshi does not take: it takes verify-full, verify-ca, require and disable")
	}
	switch {
	case (p.Cert == "") != (p.Key == ""):
		return errors.New("has only one of sslcert and sslkey: the certificate of the role and its key go together")
	case p.TLS == tlsChain && (p.RootCert == "" || p.RootCert == systemRoots):
		return errors.New("has sslmode=verify-ca without a CA of your own: anybody can have a certificate from one of those that the system trusts, so the name has to be checked too. " +
			"Write sslmode=verify-full, or name the file with your own CA in sslrootcert")
	}
	return nil
}

// unescape reads text with its %XX.
func unescape(text string) (string, error) {
	out, err := url.PathUnescape(text)
	if err != nil { // which quotes it
		return "", errors.New("has a % that is not followed by two hexadecimal digits: write a % as %25")
	}
	if strings.ContainsFunc(out, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return "", errors.New("has a control character in it, written with a %")
	}
	return out, nil
}

// escape is text for any place in a URL. Between the quotes of a shell it is
// safe as well.
func escape(text string) string { return strings.ReplaceAll(url.QueryEscape(text), "+", "%20") }

// PostgresServer is where a server listens.
type PostgresServer struct {
	// Host is a name, an address, or the directory of a Unix socket.
	Host string
	Port uint16
}

// local says that nobody between meshi and the server can listen or answer in
// its place, for there is no network between them.
func (s PostgresServer) local() bool {
	ip, err := netip.ParseAddr(s.Host)
	return s.socket() || err == nil && ip.Unmap().IsLoopback() || strings.EqualFold(s.Host, "localhost")
}

func (s PostgresServer) socket() bool { return strings.HasPrefix(s.Host, "/") }

func (s PostgresServer) String() string {
	host := escape(s.Host)
	if _, err := netip.ParseAddr(s.Host); err == nil {
		host = strings.ReplaceAll(s.Host, "%", "%25")
	}
	return net.JoinHostPort(host, strconv.Itoa(int(s.Port)))
}

// servers are all of them, in their order.
func (p Postgres) servers() []PostgresServer {
	return append([]PostgresServer{{Host: p.Host, Port: p.Port}}, p.Others...)
}

func (p Postgres) local() bool {
	return !slices.ContainsFunc(p.servers(), func(s PostgresServer) bool { return !s.local() })
}

// tls is TLS with its default: a checked certificate, unless no network is
// between.
func (p Postgres) tls() string {
	switch {
	case p.TLS != "":
		return p.TLS
	case p.RootCert == "" && p.Cert == "" && p.local():
		return tlsOff
	}
	return tlsFull
}

// Unprotected says what is missing on the way to the server when somebody has
// written so into the URL, or "". It is for a warning.
func (p Postgres) Unprotected() string {
	switch {
	case p.local():
		return ""
	case p.TLS == tlsOff:
		return "sslmode=disable: whoever is on the way to the server can read and change everything, the credentials of the people who sign in among it"
	case p.TLS == tlsUnchecked:
		return "sslmode=require: the certificate of the server is not checked, so whoever is on the way to it can take its place, and read and change everything"
	}
	return ""
}

// URL is the URL of the database as meshi takes it, with every word about TLS
// that was given, and without the password.
func (p Postgres) URL() string {
	return p.withParameters([][2]string{{parameterMode, p.TLS}, {parameterRootCert, p.RootCert}, {parameterCert, p.Cert}, {parameterKey, p.Key}})
}

func (p Postgres) withParameters(all [][2]string) string {
	var out []string
	for _, one := range all {
		if one[1] != "" {
			out = append(out, one[0]+"="+strings.ReplaceAll(escape(one[1]), "%2F", "/"))
		}
	}
	if len(out) == 0 {
		return p.String()
	}
	return p.String() + "?" + strings.Join(out, "&")
}

// ClientURL is the URL of the database for PostgreSQL's own programs, which a
// person runs, with the name of another database if that is not "". It has no
// password; they ask for it. Without a word about TLS, those programs would go
// on without it when they are told to. And of several servers they would take the
// first one that answers, which may be a standby.
func (p Postgres) ClientURL(database string) string {
	if database != "" {
		p.Database = database
	}
	mode, root, server := p.tls(), p.RootCert, ""
	if mode == tlsOff && p.TLS == "" {
		mode = ""
	}
	if mode == tlsFull && root == "" {
		root = systemRoots
	}
	if len(p.Others) > 0 {
		server = "read-write"
	}
	return p.withParameters([][2]string{{"target_session_attrs", server}, {parameterMode, mode}, {parameterRootCert, root}, {parameterCert, p.Cert}, {parameterKey, p.Key}})
}
