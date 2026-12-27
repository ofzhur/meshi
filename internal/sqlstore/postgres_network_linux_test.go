// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"encoding/binary"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/util/rand"

	"github.com/ofzhur/meshi/internal/testpostgres"
)

// TestPostgresCutOff: the network of a process breaks in the middle of a
// write, without a word to either end, and comes back later. No proxy can
// show this, for its kernel would answer the keepalives of both. So the process
// runs in a network namespace, on a cable to the bridge that the container of
// the server is on, and the cable is pulled out.
func TestPostgresCutOff(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	for i, inside := range insides {
		t.Run(inside.work, func(t *testing.T) {
			opts := postgresOptions(t)
			t.Parallel()
			far, cut, mend := onCable(t, opts, i)
			log := standsStill(t, opts, far, inside.work, func(*otherMeshi) {
				cut()
				if inside.work == "stop reading" {
					return // the server would send for a quarter of an hour
				}
				// The server finds out by itself, before anybody waits.
				start := time.Now()
				eventually(t, "the server ends the write", func() bool { return writesOf(t, opts) == 0 })
				took := time.Since(start).Round(100 * time.Millisecond)
				t.Logf("the server ended the write after %s", took)
				if took > 30*time.Second {
					t.Errorf("it took the server %s, and the other writes wait meanwhile", took)
				}
			}, func(*otherMeshi) { mend() })
			if inside.work == "stop reading" {
				wantText(t, log, inside.endedBy)
			}
		})
	}
}

// TestPostgresDeadMachine: a machine with a meshi loses its power, or its
// network for good, while another meshi goes on to write. A restore renames the
// database, which waits for every session, so the server has to find out before
// long: also where it has just sent an announcement that nobody takes.
func TestPostgresDeadMachine(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	opts := postgresOptions(t)
	t.Parallel()
	far, cut, _ := onCable(t, opts, len(insides))
	s := openTest(t, opts)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), newHost("begin")))
	dead := startMeshi(t, opts, far, "dead", "write and watch")
	dead.wait(1, "hosts: ADDED begin")
	server, err := testpostgres.Server()
	must(t, err)
	sessions := func() string { // the connections of this process come from another address
		return query(t, server, `SELECT count(*) FROM pg_stat_activity WHERE datname = '`+opts.Postgres.Database+`' AND client_addr <> inet_client_addr()`)
	}
	if sessions() == "0" {
		t.Fatal("the server shows no session of the other machine")
	}
	cut()
	start := time.Now()
	for n := 0; sessions() != "0"; n++ {
		if time.Since(start) > 2*time.Minute {
			t.Fatalf("after two minutes the server still has %s sessions of a machine that is gone", sessions())
		}
		must(t, c.Create(t.Context(), newHost("host-"+strconv.Itoa(n))))
		time.Sleep(time.Second)
	}
	t.Logf("the server ended the sessions of the other machine after %s", time.Since(start).Round(100*time.Millisecond))
}

// writesOf is how many sessions are in a write in the database.
func writesOf(t *testing.T, opts Options) (n int) {
	t.Helper()
	server, err := testpostgres.Server()
	must(t, err)
	db, err := testpostgres.Open(server)
	must(t, err)
	defer func() { must(t, db.Close()) }()
	must(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM pg_stat_activity WHERE datname = $1 AND backend_xid IS NOT NULL`, opts.Postgres.Database).Scan(&n))
	return n
}

// onCable is a place in a network namespace. cut pulls its cable out of the
// bridge of the server, and mend puts it in again. n is another one for each
// place that is there at the same time.
func onCable(t *testing.T, opts Options, n int) (where place, cut, mend func()) {
	t.Helper()
	// It needs a server in a container of this machine, and root. CI has both:
	// there the test must not go missing without a word.
	unable := func(format string, args ...any) {
		t.Helper()
		if os.Getenv("CI") != "" {
			t.Fatalf(format, args...)
		}
		t.Skipf(format, args...)
	}
	root := func(args ...string) {
		t.Helper()
		if out, err := asRoot(args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	server := serverAddress(t, opts)
	bridge, network := bridgeOf(t, server.Addr())
	if bridge == "" {
		unable("the server at %s is in no container on a bridge of this machine", server)
	}
	id := rand.String(8)
	namespace, cable, end := "meshi-"+id, "meshi"+id, "far"+id
	if out, err := asRoot("ip", "netns", "add", namespace).CombinedOutput(); err != nil {
		unable("making a network namespace: %v\n%s", err, out)
	}
	t.Cleanup(func() { root("ip", "netns", "delete", namespace) }) // and with it the cable
	root("ip", "link", "add", cable, "type", "veth", "peer", "name", end, "netns", namespace)
	root("ip", "link", "set", cable, "master", bridge, "up")
	root("ip", "-n", namespace, "address", "add", highAddress(network, n).String(), "dev", end)
	root("ip", "-n", namespace, "link", "set", end, "up")

	where = place{
		server: server,
		command: func(env []string, args ...string) *exec.Cmd {
			inside := []string{"ip", "netns", "exec", namespace,
				"setpriv", "--reuid", strconv.Itoa(os.Getuid()), "--regid", strconv.Itoa(os.Getgid()), "--clear-groups", "env"}
			return asRoot(slices.Concat(inside, env, args)...)
		},
		kill: func(*os.Process) error { // that is sudo, which ends with the others
			pids, err := asRoot("ip", "netns", "pids", namespace).Output()
			if err != nil || len(pids) == 0 {
				return err
			}
			return asRoot(append([]string{"kill", "-9"}, strings.Fields(string(pids))...)...).Run()
		},
	}
	return where, func() { root("ip", "link", "set", cable, "nomaster") }, func() { root("ip", "link", "set", cable, "master", bridge) }
}

// asRoot is a command that runs as root, or fails without a question.
func asRoot(args ...string) *exec.Cmd {
	if os.Getuid() != 0 {
		args = append([]string{"sudo", "-n"}, args...)
	}
	return exec.Command(args[0], args[1:]...)
}

// serverAddress is where the server itself is, behind the port that a
// container publishes. It is no address for a server on a Unix socket.
func serverAddress(t *testing.T, opts Options) netip.AddrPort {
	t.Helper()
	db, err := testpostgres.Open(databaseOf(opts.Postgres))
	must(t, err)
	defer func() { must(t, db.Close()) }()
	var host string
	var port uint16
	must(t, db.QueryRowContext(t.Context(), `SELECT coalesce(host(inet_server_addr()), ''), coalesce(inet_server_port(), 0)`).Scan(&host, &port))
	server, _ := netip.ParseAddr(host)
	return netip.AddrPortFrom(server, port)
}

// bridgeOf is the bridge of this machine whose network has the server, and
// that network with the address of this machine. name is empty when there is
// none.
func bridgeOf(t *testing.T, server netip.Addr) (name string, network netip.Prefix) {
	t.Helper()
	interfaces, err := net.Interfaces()
	must(t, err)
	for _, i := range interfaces {
		if _, err := os.Stat("/sys/class/net/" + i.Name + "/bridge"); err != nil {
			continue
		}
		addresses, err := i.Addrs()
		must(t, err)
		for _, a := range addresses {
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() && p.Contains(server) {
				return i.Name, p
			}
		}
	}
	return "", netip.Prefix{}
}

// highAddress is an address at the end of network, where Docker has no
// container for a long time.
func highAddress(network netip.Prefix, n int) netip.Prefix {
	a := network.Masked().Addr().As4()
	broadcast := binary.BigEndian.Uint32(a[:]) | (1<<(32-network.Bits()) - 1)
	binary.BigEndian.PutUint32(a[:], broadcast-2-uint32(n))
	return netip.PrefixFrom(netip.AddrFrom4(a), network.Bits())
}
