// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestParsePostgres(t *testing.T) {
	ca := filepath.Join(t.TempDir(), "ca 1.pem")
	if !filepath.IsAbs("/etc") {
		t.Skip("the paths of this test are those of Unix")
	}
	for text, want := range map[string]Postgres{
		"postgres://meshi@db.example.com/meshi":                        {Host: "db.example.com", Port: 5432, User: "meshi", Database: "meshi"},
		"postgresql://db.example.com/fleet":                            {Host: "db.example.com", Port: 5432, User: "meshi", Database: "fleet"},
		"POSTGRES://fleet@db.example.com:6432/meshi":                   {Host: "db.example.com", Port: 6432, User: "fleet", Database: "meshi"},
		"postgres://meshi@192.0.2.5/meshi":                             {Host: "192.0.2.5", Port: 5432, User: "meshi", Database: "meshi"},
		"postgres://meshi@[2001:db8::5]/meshi":                         {Host: "2001:db8::5", Port: 5432, User: "meshi", Database: "meshi"},
		"postgres://meshi@[2001:db8::5]:6432/meshi":                    {Host: "2001:db8::5", Port: 6432, User: "meshi", Database: "meshi"},
		"postgres://meshi@%2Frun%2Fpostgresql/meshi":                   {Host: "/run/postgresql", Port: 5432, User: "meshi", Database: "meshi"},
		"postgres://meshi@%2Frun%2Fpostgresql:6432/meshi":              {Host: "/run/postgresql", Port: 6432, User: "meshi", Database: "meshi"},
		"postgres://meshi@my_db/meshi?sslmode=disable":                 {Host: "my_db", Port: 5432, User: "meshi", Database: "meshi", TLS: "disable"},
		"postgres://me%40shi:p%40ss%3A%2F%3F%25:x+y@db/my%20db%2F1%3F": {Host: "db", Port: 5432, User: "me@shi", Password: "p@ss:/?%:x+y", Database: "my db/1?"},
		"postgres://meshi@db1.example.com,db2.example.com:6432,[2001:db8::5]/meshi?sslmode=verify-ca&sslrootcert=" + url.QueryEscape(ca): {Host: "db1.example.com", Port: 5432,
			Others: []PostgresServer{{"db2.example.com", 6432}, {"2001:db8::5", 5432}}, User: "meshi", Database: "meshi", TLS: "verify-ca", RootCert: strings.ReplaceAll(ca, " ", "+")},
		"postgres://meshi@db.example.com/meshi?sslcert=/etc/meshi/db.crt&sslkey=/etc/meshi/db%40.key&sslrootcert=system": {Host: "db.example.com", Port: 5432, User: "meshi", Database: "meshi",
			RootCert: "system", Cert: "/etc/meshi/db.crt", Key: "/etc/meshi/db@.key"},
	} {
		got, err := ParsePostgres(text)
		if err != nil {
			t.Errorf("%s: %v", text, err)
			continue
		}
		if !reflect.DeepEqual(*got, want) {
			t.Errorf("%s is\n%s with %#v, want\n%s with %#v", text, got, struct{ v any }{got.Others}, want, struct{ v any }{want.Others})
		}
		// What the messages show is the same database, without the password.
		again, err := ParsePostgres(got.String())
		if err != nil || again.String() != got.String() || again.Password != "" || again.User != got.User || again.Database != got.Database || again.Host != got.Host {
			t.Errorf("%s is shown as %s, which is %v, %v", text, got, again, err)
		}
		// The one parameter in it that meshi does not take is for psql alone.
		printed, err := ParsePostgres(strings.NewReplacer("?target_session_attrs=read-write&", "?", "?target_session_attrs=read-write", "").Replace(got.ClientURL("")))
		if err != nil || printed.tls() != got.tls() || printed.Cert != got.Cert || printed.Key != got.Key || printed.Password != "" {
			t.Errorf("%s is printed as %s: %v", text, got.ClientURL(""), err)
		}
	}
}

// TestParsePostgresRefuses: a URL that is wrong is refused with what to write,
// and nothing of it is repeated, for any piece may be one of the password.
func TestParsePostgresRefuses(t *testing.T) {
	const p = planted
	for text, want := range map[string]string{
		"":                    "is no URL",
		"db.example.com/" + p: "is no URL",
		"mysql://meshi:" + p + "@db.example.com/meshi":     "is no URL",
		"postgres:/meshi:" + p + "@db.example.com/meshi":   "is no URL",
		"postgres:meshi:" + p + "@db.example.com/meshi":    "is no URL",
		"host=db.example.com password=" + p:                "is no URL",
		" postgres://meshi:" + p + "@db.example.com/meshi": "is no URL",

		// A password with a character that it has to write in another way.
		"postgres://meshi:x@" + p + "@db.example.com/meshi":  "%40",
		"postgres://meshi:x/" + p + "@db.example.com/meshi":  "%2F",
		"postgres://meshi:x?" + p + "@db.example.com/meshi":  "%3F",
		"postgres://meshi:x#" + p + "@db.example.com/meshi":  "%23",
		"postgres://meshi:x%" + p + "@db.example.com/meshi":  "%25",
		"postgres://meshi:x " + p + "@db.example.com/meshi":  "%20",
		"postgres://meshi:" + p + "%zz@db.example.com/meshi": "%25",
		"postgres://meshi:" + p + "\n@db.example.com/meshi":  "line break",
		"postgres://meshi:" + p + "%0a@db.example.com/meshi": "control character",
		"postgres://meshi:" + p + "@db.example.com/meshi\n":  "line break",

		// The password in another place.
		"postgres://meshi:" + p:                                              "neither a name nor an address|no number|names no database",
		"postgres://meshi:" + p + "/meshi":                                   "no number",
		"postgres://:" + p + "@db.example.com/meshi":                         "names no role",
		"postgres://meshi@db.example.com:" + p + "/meshi":                    "no number",
		"postgres://meshi@db.example.com:5432:" + p + "/x":                   "more than one colon",
		"postgres://meshi@[" + p + "]/meshi":                                 "no IPv6 address",
		"postgres://meshi@[2001:db8::5" + p + "/meshi":                       "no ]",
		"postgres://meshi@db.example.com$" + p + "/meshi":                    "neither a name nor an address",
		"postgres://meshi@-" + p + "/meshi":                                  "neither a name nor an address",
		"postgres://meshi@db.example.com/meshi/" + p:                         "more than the name",
		"postgres://meshi@db.example.com/meshi?" + p:                         "does not know",
		"postgres://meshi@db.example.com/meshi?" + p + "=1":                  "does not know",
		"postgres://meshi@db.example.com/meshi?password=" + p:                "--database-password-file",
		"postgres://meshi@db.example.com/meshi?passfile=" + p:                "--database-password-file",
		"postgres://meshi@db.example.com/meshi?sslpassword=" + p:             "the parameter sslpassword, which",
		"postgres://meshi@db.example.com/meshi?sslmode=" + p:                 "has a value in sslmode",
		"postgres://meshi@db.example.com/meshi?sslrootcert=" + p:             "begin at the root",
		"postgres://meshi@db.example.com/meshi?sslmode=%" + p:                "%25",
		"postgres://meshi@db.example.com/meshi?sslmode=require&sslmode=" + p: "sslmode twice",

		"postgres://":                                     "names no server",
		"postgres:///meshi":                               "%2Frun%2Fpostgresql",
		"postgres://meshi@/meshi":                         "names no server",
		"postgres://@db.example.com/meshi":                "names no role",
		"postgres://meshi:@db.example.com/meshi":          "no password after it",
		"postgres://meshi@db.example.com":                 "names no database",
		"postgres://meshi@db.example.com/":                "names no database",
		"postgres://meshi@db.example.com?sslmode=require": "names no database",
		"postgres://meshi@db.example.com:0/meshi":         "between 1 and 65535",
		"postgres://meshi@db.example.com:65536/meshi":     "between 1 and 65535",
		"postgres://meshi@db.example.com:/meshi":          "between 1 and 65535",
		"postgres://meshi@db1.example.com,/meshi":         "no name in it",
		"postgres://meshi@:5432/meshi":                    "no name in it",
		"postgres://meshi@2001:db8::5/meshi":              "in brackets",
		"postgres://meshi@[192.0.2.5]/meshi":              "no IPv6 address",
		"postgres://meshi@db/meshi?host=/run/postgresql":  "%2Frun%2Fpostgresql",

		"postgres://meshi@db/meshi?target_session_attrs=any":             "the parameter target_session_attrs, which",
		"postgres://meshi@db/meshi?connect_timeout=1":                    "the parameter connect_timeout, which",
		"postgres://meshi@db/meshi?sslmode=":                             "without a value",
		"postgres://meshi@db/meshi?sslmode=allow":                        "sslmode=allow, with which a connection may go on without TLS",
		"postgres://meshi@db/meshi?sslmode=prefer":                       "sslmode=prefer, with which a connection may go on without TLS",
		"postgres://meshi@db/meshi?sslmode=verify_full":                  "it takes verify-full",
		"postgres://meshi@db/meshi?sslmode=require&sslrootcert=/ca.pem":  "write sslmode=verify-full",
		"postgres://meshi@db/meshi?sslmode=disable&sslrootcert=/ca.pem":  "write sslmode=verify-full",
		"postgres://meshi@db/meshi?sslmode=disable&sslcert=/a&sslkey=/b": "write sslmode=verify-full",
		"postgres://meshi@db/meshi?sslmode=verify-ca&sslrootcert=system": "without a CA of your own",
		"postgres://meshi@db/meshi?sslmode=verify-ca":                    "without a CA of your own",
		"postgres://meshi@127.0.0.1/meshi?sslmode=verify-ca":             "Write sslmode=verify-full",
		"postgres://meshi@db/meshi?sslcert=/etc/meshi/db.crt":            "go together",
		"postgres://meshi@db/meshi?sslkey=/etc/meshi/db.key":             "go together",
		"postgres://meshi@db/meshi?sslrootcert=ca.pem":                   "whole path",
		"postgres://meshi@db/meshi?":                                     "does not know",
	} {
		got, err := ParsePostgres(text)
		if err == nil {
			t.Errorf("%q is %s", text, got)
			continue
		}
		if !slices.ContainsFunc(strings.Split(want, "|"), func(one string) bool { return strings.Contains(err.Error(), one) }) {
			t.Errorf("%q: %v\nwant %q", text, err, want)
		}
		if strings.Contains(err.Error(), planted) || strings.Contains(fmt.Sprintf("%#v", err), planted) {
			t.Errorf("%q: the error repeats it: %v", text, err)
		}
	}
}

// TestPostgresURL: only what begins like the URL of a PostgreSQL server is one.
func TestPostgresURL(t *testing.T) {
	for text, want := range map[string]bool{
		"postgres://": true, "postgresql://db/meshi": true, "Postgres://db/meshi": true,
		"": false, "postgres:db": false, "sqlite:postgres://db": false, "postgre://db": false, "/postgres://": false,
	} {
		if PostgresURL(text) != want {
			t.Errorf("%q: %v", text, !want)
		}
	}
}

// TestPostgresProtection: without a word about it, only a way that leaves the
// machine needs a certificate, and nothing else than that word takes it away.
func TestPostgresProtection(t *testing.T) {
	const checked = "scram-sha-256,none,password,md5"
	const plain = "scram-sha-256,none"
	const asked = "scram-sha-256" // so a server that asks for nothing is refused
	ca := newAuthority(t).file
	for text, want := range map[string]struct{ tls, auth, warning string }{
		"postgres://db.example.com/meshi":                                      {"checked for db.example.com", checked, ""},
		"postgres://192.0.2.5/meshi":                                           {"checked for 192.0.2.5", checked, ""},
		"postgres://db.example.com/meshi?sslmode=verify-full":                  {"checked for db.example.com", checked, ""},
		"postgres://db.example.com/meshi?sslrootcert=system":                   {"checked for db.example.com", checked, ""},
		"postgres://db.example.com/meshi?sslmode=verify-ca&sslrootcert=" + ca:  {"checked for any name", checked, ""},
		"postgres://meshi:x@db.example.com/meshi":                              {"checked for db.example.com", checked, ""},
		"postgres://meshi:x@db.example.com/meshi?sslmode=require":              {"unchecked", asked, "sslmode=require"},
		"postgres://meshi:x@db.example.com/meshi?sslmode=disable":              {"none", asked, "sslmode=disable"},
		"postgres://meshi:x@127.0.0.1/meshi":                                   {"none", asked, ""},
		"postgres://meshi:x@%2Frun%2Fpostgresql/meshi":                         {"none", asked, ""},
		"postgres://meshi:x@%2Frun%2Fpostgresql,db2.example.com/meshi":         {"none, checked for db2.example.com", asked, ""},
		"postgres://db.example.com/meshi?sslmode=require":                      {"unchecked", plain, "sslmode=require"},
		"postgres://db.example.com/meshi?sslmode=disable":                      {"none", plain, "sslmode=disable"},
		"postgres://db1.example.com,db2.example.com/meshi":                     {"checked for db1.example.com, checked for db2.example.com", checked, ""},
		"postgres://127.0.0.1,db2.example.com/meshi":                           {"checked for 127.0.0.1, checked for db2.example.com", checked, ""},
		"postgres://%2Frun%2Fpostgresql,db2.example.com/meshi":                 {"none, checked for db2.example.com", plain, ""},
		"postgres://%2Frun%2Fpostgresql,db2.example.com/meshi?sslmode=disable": {"none, none", plain, "sslmode=disable"},
		"postgres://127.0.0.1/meshi":                                           {"none", plain, ""},
		"postgres://127.1.2.3,[::1],localhost,%2Frun/meshi":                    {"none, none, none, none", plain, ""},
		"postgres://127.0.0.1/meshi?sslmode=disable":                           {"none", plain, ""},
		"postgres://127.0.0.1/meshi?sslmode=verify-full":                       {"checked for 127.0.0.1", checked, ""},
		"postgres://localhost/meshi?sslrootcert=system":                        {"checked for localhost", checked, ""},
		"postgres://localhost.example.com/meshi":                               {"checked for localhost.example.com", checked, ""},
	} {
		p, err := ParsePostgres(text)
		must(t, err)
		c, err := p.config()
		if err != nil {
			t.Errorf("%s: %v", text, err)
			continue
		}
		got := []string{tlsOf(c.TLSConfig)}
		for _, f := range c.Fallbacks {
			got = append(got, tlsOf(f.TLSConfig))
		}
		if strings.Join(got, ", ") != want.tls || c.RequireAuth != want.auth {
			t.Errorf("%s: %s with %s, want %s with %s", text, got, c.RequireAuth, want.tls, want.auth)
		}
		if warning := p.Unprotected(); !strings.HasPrefix(warning, want.warning) || (warning == "") != (want.warning == "") {
			t.Errorf("%s warns %q", text, warning)
		}
	}
}

// TestPostgresLocalhost: the name of this machine needs no TLS, so it leads to
// this machine only, whatever a name server says.
func TestPostgresLocalhost(t *testing.T) {
	find := func(addresses ...string) pgconn.LookupFunc {
		return func(context.Context, string) ([]string, error) { return addresses, nil }
	}
	for want, addresses := range map[string][]string{
		"127.0.0.1 ::1": {"127.0.0.1", "192.0.2.5", "::1"},
		"127.0.0.1":     {"2001:db8::5", "127.0.0.1", "localhost"},
	} {
		if got, err := onlyLocal(find(addresses...))(t.Context(), "localhost"); err != nil || strings.Join(got, " ") != want {
			t.Errorf("%v is %v, %v", addresses, got, err)
		}
	}
	if got, err := onlyLocal(find("192.0.2.5"))(t.Context(), "localhost"); err == nil {
		t.Errorf("it is at %v", got)
	}
	p := Postgres{Host: "localhost", Port: 5432, User: "meshi", Database: "meshi"}
	c, err := p.config()
	must(t, err)
	got, err := c.LookupFunc(t.Context(), "localhost")
	if err != nil || slices.ContainsFunc(got, func(a string) bool { return !net.ParseIP(a).IsLoopback() }) {
		t.Errorf("it is at %v, %v", got, err)
	}
}

// TestClientURL: the lines that a person copies have the same protection as
// meshi itself, and no password.
func TestClientURL(t *testing.T) {
	for text, want := range map[string]string{
		"postgres://meshi:x@db.example.com/meshi":                              "postgres://meshi@db.example.com:5432/other?sslmode=verify-full&sslrootcert=system",
		"postgres://meshi@db.example.com/meshi?sslrootcert=/etc/ca%20&1.pem":   "",
		"postgres://meshi@db.example.com/meshi?sslrootcert=/etc/ca%20%261.pem": "postgres://meshi@db.example.com:5432/other?sslmode=verify-full&sslrootcert=/etc/ca%20%261.pem",
		"postgres://meshi@db.example.com/meshi?sslmode=disable":                "postgres://meshi@db.example.com:5432/other?sslmode=disable",
		"postgres://meshi@db.example.com/meshi?sslmode=require":                "postgres://meshi@db.example.com:5432/other?sslmode=require",
		"postgres://meshi@%2Frun%2Fpostgresql/meshi":                           "postgres://meshi@%2Frun%2Fpostgresql:5432/other",
		"postgres://o%27neill@127.0.0.1/meshi":                                 "postgres://o%27neill@127.0.0.1:5432/other",
		// Of several servers a restore needs the one that takes writes.
		"postgres://meshi@db1.example.com,db2.example.com:6432/meshi": "postgres://meshi@db1.example.com:5432,db2.example.com:6432/other?target_session_attrs=read-write&sslmode=verify-full&sslrootcert=system",
		"postgres://meshi@127.0.0.1,127.0.0.2/meshi":                  "postgres://meshi@127.0.0.1:5432,127.0.0.2:5432/other?target_session_attrs=read-write",
	} {
		p, err := ParsePostgres(text)
		if want == "" {
			if err == nil {
				t.Errorf("%s is %s", text, p)
			}
			continue
		}
		must(t, err)
		again, err := ParsePostgres(p.URL())
		must(t, err)
		if p.Password = ""; !reflect.DeepEqual(again, p) {
			t.Errorf("%s is %#v again, want %#v", p.URL(), *again, *p)
		}
		if got := p.ClientURL("other"); got != want {
			t.Errorf("%s is printed as\n%s, want\n%s", text, got, want)
		}
		if p.Database != "meshi" {
			t.Errorf("the name has changed to %s", p.Database)
		}
	}
}
