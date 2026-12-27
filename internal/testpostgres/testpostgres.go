// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package testpostgres makes databases for tests on a PostgreSQL server.
//
// MESHI_TEST_POSTGRES names the server and a superuser of it:
// postgres://user:password@host:port/database. Each test gets a database and
// a role of its own, with random names, so that several runs may share a
// server. Nothing else on the server is touched, except by three tests of
// internal/sqlstore: two set synchronous_standby_names for a while, and one
// lets the server crash, if MESHI_TEST_POSTGRES_ALONE allows it.
//
// A test that stops a server, or needs a standby that takes over, starts
// servers of its own (StartOwn).
//
// Only tests import this package. It does not import the driver, which only
// internal/sqlstore does: a test of anything else has no use for it.
package testpostgres

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/util/rand"
)

// Variable is the environment variable that names the server.
const Variable = "MESHI_TEST_POSTGRES"

// Database is a database and the role that owns it, which has no other
// rights.
type Database struct {
	Host     string
	Port     uint16
	User     string
	Password string
	Database string
}

// Server is the server, as its superuser sees it.
func Server() (Database, error) {
	text := os.Getenv(Variable)
	if text == "" {
		return Database{}, fmt.Errorf("%s is not set: the tests on PostgreSQL need the URL of a server, with a superuser (docs/development.md)", Variable)
	}
	u, err := url.Parse(text)
	if err != nil {
		return Database{}, fmt.Errorf("%s is no URL", Variable) // the error quotes the password
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || u.Scheme != "postgres" || u.Hostname() == "" || len(u.Path) < 2 {
		return Database{}, fmt.Errorf("%s is not of the form postgres://user:password@host:port/database", Variable)
	}
	password, _ := u.User.Password()
	return Database{Host: u.Hostname(), Port: uint16(port), User: u.User.Username(), Password: password, Database: u.Path[1:]}, nil
}

// Create makes a database. drop removes it, whoever still uses it.
func Create() (db Database, drop func() error, err error) {
	server, err := Server()
	if err != nil {
		return Database{}, nil, err
	}
	name := "meshi_test_" + rand.String(10)
	db = Database{Host: server.Host, Port: server.Port, User: name, Password: rand.String(20), Database: name}
	drop = func() error {
		return Run(server, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`, `DROP ROLE IF EXISTS `+name)
	}
	if err := Run(server,
		`CREATE ROLE `+name+` LOGIN PASSWORD '`+db.Password+`'`,
		`CREATE DATABASE `+name+` OWNER `+name+` TEMPLATE template0 ENCODING 'UTF8'`,
		// As docs/install.md says.
		`REVOKE CONNECT, TEMPORARY ON DATABASE `+name+` FROM PUBLIC`,
		// So that no database but its own waits for the standby that a test
		// makes the server wait for. A write that announces itself (NOTIFY)
		// still waits for one of that database, as the server ends them one
		// after the other: so such a test is short.
		`ALTER DATABASE `+name+` SET synchronous_commit = local`,
	); err != nil {
		return Database{}, nil, errors.Join(err, drop())
	}
	return db, drop, nil
}

// Run runs statements one after the other as the role of db, on one
// connection.
func Run(db Database, statements ...string) (err error) {
	pool, err := Open(db)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, pool.Close()) }()
	for _, stmt := range append([]string{`SET synchronous_commit = local`}, statements...) {
		if _, err := pool.Exec(stmt); err != nil {
			return fmt.Errorf("on the server of %s: %w", Variable, err)
		}
	}
	return nil
}

// Dump is everything that the tables of db hold, as text, for a test that
// searches it for what must not be there.
func Dump(db Database) (text string, err error) {
	pool, err := Open(db)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, pool.Close()) }()
	// Bytes as they are, and not as hexadecimal digits.
	if _, err := pool.Exec(`SET bytea_output = 'escape'`); err != nil {
		return "", err
	}
	tables, err := lines(pool, `SELECT quote_ident(relname) FROM pg_class WHERE relkind = 'r' AND relnamespace = 'public'::regnamespace ORDER BY 1`)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for _, table := range tables {
		rows, err := lines(pool, `SELECT t::text FROM `+table+` t`)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&out, "%s\n%s\n", table, strings.Join(rows, "\n"))
	}
	return out.String(), nil
}

// lines are the rows of a query that has one column.
func lines(pool *sql.DB, query string) (out []string, err error) {
	rows, err := pool.Query(query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return nil, err
		}
		out = append(out, line)
	}
	return out, rows.Err()
}

// Open is one connection to db.
func Open(db Database) (*sql.DB, error) {
	pool, err := sql.Open("pgx", (&url.URL{
		Scheme: "postgres", User: url.UserPassword(db.User, db.Password), Host: db.Host + ":" + strconv.Itoa(int(db.Port)),
		Path: "/" + db.Database, RawQuery: "sslmode=disable",
	}).String())
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(1)
	return pool, nil
}
