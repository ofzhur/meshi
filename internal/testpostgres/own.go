// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package testpostgres

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/util/rand"
)

// Own is a server that a test has for itself: it may stop it, start it again
// and give it a standby. It has the programs of the server that Variable names,
// and runs beside it: on this machine, or in its container.
type Own struct {
	// Superuser is its superuser, in the database postgres.
	Superuser Database

	place place
	// home is where its directory dir is made.
	home, dir string
}

// ErrNoPlace says that a test can have no server of its own, for the programs
// of the server of Variable can be started neither here nor in a container of
// this machine. (Elsewhere than on Linux, containers are in a machine of their
// own, and nobody here reaches a port that they do not publish.)
var ErrNoPlace = errors.New("the programs of the server of " + Variable + " are neither on this machine nor in a container of it")

// place is where the programs of the server are.
type place struct {
	programs string
	// container is where they run, or "" for this machine, and host the address
	// of a server there.
	container, host string
}

// findPlace looks for the place of the server.
func findPlace(server Database) (p place, err error) {
	db, err := Open(server)
	if err != nil {
		return place{}, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	var address string
	if err := db.QueryRow(`SELECT (SELECT setting FROM pg_config WHERE name = 'BINDIR'), coalesce(host(inet_server_addr()), '')`).Scan(&p.programs, &address); err != nil {
		return place{}, err
	}
	if _, err := os.Stat(filepath.Join(p.programs, "initdb")); err == nil {
		p.host = "127.0.0.1"
		return p, nil
	}
	if runtime.GOOS != "linux" {
		return place{}, ErrNoPlace
	}
	docker := func(args ...string) []string {
		out, _ := exec.Command("docker", args...).Output() // without docker there is no container
		return strings.Fields(string(out))
	}
	for _, id := range docker("ps", "--quiet") {
		for _, a := range docker("inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}", id) {
			if a == address {
				p.container, p.host = id, address
				return p, nil
			}
		}
	}
	return place{}, ErrNoPlace
}

// run runs a script of the shell where the server is, as somebody who may run
// it. $1, $2 and so on are args, and PATH begins with the server's programs.
func (p place) run(script string, args ...string) (string, error) {
	args = append([]string{"-euc", `export PATH="` + p.programs + `:$PATH" LC_ALL=C; ` + script, "bash"}, args...)
	cmd := exec.Command("bash", args...)
	if p.container != "" {
		cmd = exec.Command("docker", append([]string{"exec", "--user", "postgres", p.container, "bash"}, args...)...)
	}
	var out, says bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &says
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s: %w\n%s%s", script, err, &out, &says)
	}
	return strings.TrimSpace(out.String()), nil
}

// StartOwn makes a server and starts it. Its files are in dir, or in the
// container. The test calls Remove at its end.
func StartOwn(dir string) (*Own, error) {
	server, err := Server()
	if err != nil {
		return nil, err
	}
	p, err := findPlace(server)
	if err != nil {
		return nil, err
	}
	if p.container != "" {
		dir = "/tmp"
	}
	o := &Own{place: p, home: dir, Superuser: Database{Host: p.host, User: "postgres", Password: rand.String(20), Database: "postgres"}}
	if err := o.makeDirectory(); err != nil {
		return nil, err
	}
	if _, err := p.run(`cd "$1"; echo "$2" > password; initdb --pgdata=data --username=postgres --pwfile=password --auth=scram-sha-256 --encoding=UTF8 --no-locale > initdb.log
		echo "host all all all scram-sha-256" >> data/pg_hba.conf
		printf "unix_socket_directories = ''\nshared_buffers = 16MB\n" >> data/postgresql.conf`, o.dir, o.Superuser.Password); err != nil {
		return nil, errors.Join(err, o.Remove())
	}
	if err := o.firstStart(); err != nil {
		return nil, errors.Join(err, o.Remove())
	}
	return o, nil
}

func (o *Own) makeDirectory() (err error) {
	o.dir, err = o.place.run(`mktemp -d "$1/postgres-XXXXXXXX"`, o.home)
	return err
}

// firstStart starts the server on a free port.
func (o *Own) firstStart() (err error) {
	for range 5 { // somebody else may take the port meanwhile
		o.Superuser.Port = uint16(rand.IntnRange(20000, 32000)) // below those that the system gives to clients
		if o.place.container == "" {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				return err
			}
			o.Superuser.Port = uint16(l.Addr().(*net.TCPAddr).Port)
			if err := l.Close(); err != nil {
				return err
			}
		}
		if err = o.Start(); err == nil {
			return nil
		}
	}
	return err
}

// Start starts the server, and returns when it lets clients in.
func (o *Own) Start() error {
	listen := o.place.host
	if o.place.container != "" {
		listen = "*"
	}
	_, err := o.place.run(`cd "$1"; pg_ctl start --pgdata=data --log=server.log --wait --timeout=60 --options="-c listen_addresses='$2' -c port=$3" >&2 || { tail -20 server.log >&2; exit 1; }`,
		o.dir, listen, strconv.Itoa(int(o.Superuser.Port)))
	return err
}

// Stop ends the server: all of a sudden, as when its machine loses power, or in
// good order.
func (o *Own) Stop(suddenly bool) error {
	mode := "fast"
	if suddenly {
		mode = "immediate"
	}
	_, err := o.place.run(`cd "$1"; pg_ctl stop --pgdata=data --mode="$2" --wait --timeout=60 >&2`, o.dir, mode)
	return err
}

// Standby makes a standby of the server and starts it. It gets the writes a
// little later, and no write waits for it.
func (o *Own) Standby() (*Own, error) {
	s := &Own{place: o.place, home: o.home, Superuser: o.Superuser}
	if err := s.makeDirectory(); err != nil {
		return nil, err
	}
	if _, err := s.place.run(`cd "$1"; export PGPASSWORD="$2"; pg_basebackup --pgdata=data --write-recovery-conf --checkpoint=fast --host=127.0.0.1 --port="$3" --username=postgres`,
		s.dir, o.Superuser.Password, strconv.Itoa(int(o.Superuser.Port))); err != nil {
		return nil, errors.Join(err, s.Remove())
	}
	if err := s.firstStart(); err != nil {
		return nil, errors.Join(err, s.Remove())
	}
	return s, nil
}

// Promote lets a standby take over.
func (o *Own) Promote() error {
	_, err := o.place.run(`cd "$1"; pg_ctl promote --pgdata=data --wait --timeout=60 >&2`, o.dir)
	return err
}

// Run runs a script of the shell where the server is, with the programs of
// PostgreSQL. They find the server and the role of db in their environment.
func (o *Own) Run(db Database, script string) (string, error) {
	return o.place.run(`cd "$1"; export PGHOST=127.0.0.1 PGPORT="$2" PGUSER="$3" PGPASSWORD="$4" PGDATABASE="$5"; `+script,
		o.dir, strconv.Itoa(int(o.Superuser.Port)), db.User, db.Password, db.Database)
}

// Create makes a database there, which ends with the server.
func (o *Own) Create() (Database, error) {
	name := "meshi_test_" + rand.String(10)
	db := Database{Host: o.Superuser.Host, Port: o.Superuser.Port, User: name, Password: rand.String(20), Database: name}
	return db, Run(o.Superuser, `CREATE ROLE `+name+` LOGIN PASSWORD '`+db.Password+`'`, `CREATE DATABASE `+name+` OWNER `+name,
		`REVOKE CONNECT, TEMPORARY ON DATABASE `+name+` FROM PUBLIC`)
}

// On is db on another server that has it too, a standby say.
func (db Database) On(o *Own) Database {
	db.Host, db.Port = o.Superuser.Host, o.Superuser.Port
	return db
}

// Remove ends the server and deletes it.
func (o *Own) Remove() error {
	_, err := o.place.run(`cd "$1"; if [ -f data/postmaster.pid ]; then pg_ctl stop --pgdata=data --mode=immediate --wait >&2 || true; fi; cd /; rm -rf "$1"`, o.dir)
	return err
}
