// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
)

// authority is a CA of a test, in a file.
type authority struct {
	file string
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newAuthority(t *testing.T) *authority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	a := &authority{file: filepath.Join(t.TempDir(), "ca.pem"), key: key, cert: &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "a CA of a test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}}
	der, err := x509.CreateCertificate(rand.Reader, a.cert, a.cert, key.Public(), key)
	must(t, err)
	must(t, os.WriteFile(a.file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	return a
}

// issue is a certificate for a name or an address, until end. One for "" has
// its only name where nobody looks for it any more.
func (a *authority) issue(t *testing.T, name string, end time.Time) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	c := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-2 * time.Hour), NotAfter: end}
	if ip := net.ParseIP(name); ip != nil {
		c.IPAddresses = []net.IP{ip}
	} else if name == "" {
		c.Subject.CommonName = "127.0.0.1"
	} else {
		c.DNSNames = []string{name}
	}
	der, err := x509.CreateCertificate(rand.Reader, c, a.cert, key.Public(), a.key)
	must(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// pretender answers at the address of a server, and notes what it gets. It has
// the certificate cert, or no TLS when that is nil, and asks for the password
// with ask.
type pretender struct {
	port uint16
	// plain and secret are what every client has sent without and with TLS.
	plain, secret chan string
}

// The messages with which a server asks for a password.
const (
	asksClearText = "R\x00\x00\x00\x08\x00\x00\x00\x03"
	asksMD5       = "R\x00\x00\x00\x0c\x00\x00\x00\x05salt"
	asksNothing   = "R\x00\x00\x00\x08\x00\x00\x00\x00"
)

func pretend(t *testing.T, cert *tls.Certificate, ask string) *pretender {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	p := &pretender{port: uint16(ln.Addr().(*net.TCPAddr).Port), plain: make(chan string, 100), secret: make(chan string, 100)}
	serve := func(conn net.Conn) {
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		message := func(from io.Reader) string {
			size := make([]byte, 4)
			if _, err := io.ReadFull(from, size); err != nil {
				return ""
			}
			rest := make([]byte, binary.BigEndian.Uint32(size)-4)
			_, _ = io.ReadFull(from, rest)
			return string(rest)
		}
		into := p.plain
		first := message(conn)
		if first == "\x04\xd2\x16\x2f" { // may the connection have TLS?
			if cert == nil {
				_, _ = io.WriteString(conn, "N")
				rest, _ := io.ReadAll(conn)
				p.plain <- string(rest)
				return
			}
			_, _ = io.WriteString(conn, "S")
			secured := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{*cert}})
			if err := secured.Handshake(); err != nil {
				p.secret <- ""
				return
			}
			conn, into = secured, p.secret
			_ = message(conn)
		}
		_, _ = io.WriteString(conn, ask)
		one := make([]byte, 1)
		n, _ := conn.Read(one)
		_ = conn.SetDeadline(time.Now().Add(100 * time.Millisecond)) // the rest is on its way
		rest, _ := io.ReadAll(conn)
		into <- string(one[:n]) + string(rest)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	return p
}

// got is everything that was sent beyond the first questions.
func (p *pretender) got(t *testing.T) (plain, secret string) {
	t.Helper()
	time.Sleep(200 * time.Millisecond)
	for {
		select {
		case s := <-p.plain:
			plain += s
		case s := <-p.secret:
			secret += s
		default:
			return plain, secret
		}
	}
}

// TestPostgresTLS: a server that has no TLS, or a certificate that does not
// check out, gets neither the password nor a word more. There is no second try
// without. Only with a certificate that says who the server is it may ask for
// the password as such, for a role whose password is stored in the old way.
func TestPostgresTLS(t *testing.T) {
	ours, others := newAuthority(t), newAuthority(t)
	end := time.Now().Add(time.Hour)
	good, elsewhere := ours.issue(t, "127.0.0.1", end), ours.issue(t, "db.example.com", end)
	old, foreign := ours.issue(t, "127.0.0.1", time.Now().Add(-time.Hour)), others.issue(t, "127.0.0.1", end)
	nameless := ours.issue(t, "", end)
	for what, test := range map[string]struct {
		cert       *tls.Certificate
		parameters string
		ask        string
		want       string
		// gets is what the server gets to see of the password, with TLS.
		gets string
	}{
		"no TLS":                      {nil, "sslrootcert=" + ours.file, asksClearText, "the server has no TLS, and meshi does not go on without", ""},
		"no TLS, for any certificate": {nil, "sslmode=require", asksClearText, "the server has no TLS", ""},
		"another CA":                  {&foreign, "sslrootcert=" + ours.file, asksClearText, "sslrootcert", ""},
		"the system's CAs":            {&good, "sslmode=verify-full", asksClearText, "sslrootcert", ""},
		"another name":                {&elsewhere, "sslrootcert=" + ours.file, asksClearText, "certificate is for another name", ""},
		"no name but in the CN":       {&nameless, "sslrootcert=" + ours.file, asksClearText, "that in the CN does not count: make a new one with subjectAltName=IP:127.0.0.1", ""},
		"an old certificate":          {&old, "sslrootcert=" + ours.file, asksClearText, "expired", ""},
		"a good certificate":          {&good, "sslrootcert=" + ours.file, asksClearText, "", planted},
		"a good certificate and MD5":  {&good, "sslrootcert=" + ours.file, asksMD5, "", "md5"},
		"any name":                    {&elsewhere, "sslmode=verify-ca&sslrootcert=" + ours.file, asksClearText, "", planted},
		"any name of another CA":      {&foreign, "sslmode=verify-ca&sslrootcert=" + ours.file, asksClearText, "sslrootcert", ""},
		"any certificate":             {&foreign, "sslmode=require", asksClearText, "require_auth", ""},
		"any certificate and MD5":     {&foreign, "sslmode=require", asksMD5, "scram-sha-256", ""},
	} {
		t.Run(what, func(t *testing.T) {
			server := pretend(t, test.cert, test.ask)
			at, err := ParsePostgres("postgres://meshi@127.0.0.1/meshi?" + test.parameters)
			must(t, err)
			at.Port, at.Password = server.port, planted
			text := refused(t, Options{Postgres: at, KeyFile: filepath.Join(t.TempDir(), "meshi.key"), CRDs: meshiCRDs(t)})
			wantText(t, text, "opening the database postgres://meshi@127.0.0.1:", test.want)
			checkNotPlanted(t, "the error", text)
			if strings.Contains(text, "\n") {
				t.Errorf("the error has more than one line: %q", text)
			}
			plain, secret := server.got(t)
			if plain != "" {
				t.Errorf("without TLS he got %q", plain)
			}
			if test.gets == "" && secret != "" || !strings.Contains(secret, test.gets) {
				t.Errorf("with TLS he got %q, want %q", secret, test.gets)
			}
		})
	}
}

// TestPostgresUnasked: whoever has taken the address of the server lets
// everybody in, for he does not know the password. meshi goes on only where a
// certificate says who he is, and the check tells about it.
func TestPostgresUnasked(t *testing.T) {
	ours := newAuthority(t)
	good := ours.issue(t, "127.0.0.1", time.Now().Add(time.Hour))
	at := func(parameters string, cert *tls.Certificate) *Postgres {
		p, err := ParsePostgres("postgres://meshi@127.0.0.1/meshi?" + parameters)
		must(t, err)
		p.Port, p.Password = pretend(t, cert, asksNothing).port, planted
		return p
	}
	for parameters, cert := range map[string]*tls.Certificate{"sslmode=disable": nil, "sslmode=require": &good} {
		text := refused(t, Options{Postgres: at(parameters, cert), KeyFile: filepath.Join(t.TempDir(), "meshi.key"), CRDs: meshiCRDs(t)})
		wantText(t, text, "the server lets the role in without asking for the password, so nobody knows whether it is the right one", "pg_hba.conf")
		checkNotPlanted(t, "the error", text)
	}
	lets := func(p *Postgres) bool {
		d := newPostgresDialect(*p, &keyring{}, logr.Discard(), &hub{}, func(error) {})
		defer d.giveUp()
		var err error
		d.config, err = d.at.config()
		must(t, err)
		return d.lets(t.Context())
	}
	trusting := at("sslrootcert="+ours.file, &good)
	if !lets(trusting) {
		t.Error("the check does not see that nobody is asked for a password")
	}
	if trusting.Password = ""; lets(trusting) {
		t.Error("the check tells of a server that is meant to ask for nothing")
	}
	asking := *trusting
	asking.Port, asking.Password = pretend(t, &good, asksClearText).port, planted
	if lets(&asking) {
		t.Error("the check takes a server that asks for one that does not")
	}
}

// TestPostgresAdviceForNames: a certificate that has no name needs another
// one, and one with others another URL.
func TestPostgresAdviceForNames(t *testing.T) {
	for _, one := range []struct {
		cert       x509.Certificate
		host, want string
	}{
		{x509.Certificate{}, "db.example.com", "subjectAltName=DNS:db.example.com"},
		{x509.Certificate{}, "2001:db8::5", "subjectAltName=IP:2001:db8::5"},
		{x509.Certificate{DNSNames: []string{"db1.example.com"}}, "db.example.com", "write a name into the URL that is in it"},
		{x509.Certificate{IPAddresses: []net.IP{net.IPv4(192, 0, 2, 5)}}, "db.example.com", "write a name into the URL that is in it"},
	} {
		wantText(t, postgresAdvice(x509.HostnameError{Certificate: &one.cert, Host: one.host}), one.want)
	}
}

// TestPostgresCertificateFiles: a file that is missing or something else is
// named before anybody is asked.
func TestPostgresCertificateFiles(t *testing.T) {
	ours := newAuthority(t)
	dir := t.TempDir()
	empty, missing := filepath.Join(dir, "empty.pem"), filepath.Join(dir, "missing.pem")
	must(t, os.WriteFile(empty, []byte(planted), 0o600))
	for parameters, want := range map[string]string{
		"sslrootcert=" + missing: missing + ": no such file",
		"sslrootcert=" + empty:   "the file " + empty + " in sslrootcert has no certificate",
		"sslrootcert=" + ours.file + "&sslcert=" + missing + "&sslkey=" + empty:   missing,
		"sslrootcert=" + ours.file + "&sslcert=" + ours.file + "&sslkey=" + empty: "the certificate in sslcert and sslkey",
	} {
		at, err := ParsePostgres("postgres://meshi@db.example.com/meshi?" + parameters)
		must(t, err)
		at.Password = planted
		_, err = Open(t.Context(), Options{Postgres: at, KeyFile: filepath.Join(dir, "meshi.key"), CRDs: meshiCRDs(t)})
		if err == nil {
			t.Fatalf("%s opens", parameters)
		}
		wantText(t, err.Error(), want)
		checkNotPlanted(t, "the error", err.Error())
		if MayPass(err) {
			t.Errorf("%v may pass", err)
		}
	}
}
