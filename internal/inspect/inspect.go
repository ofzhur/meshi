// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package inspect reads a server's hardware over SSH: it logs in with a
// key, checks the server's host key (trust on first use, then only that
// key), runs one POSIX shell script of read-only commands and parses its
// output. The parsers are pure functions of the script's sections.
package inspect

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// Timeout is how long an inspection may take, from dialing to the end of
// the script.
const Timeout = 60 * time.Second

// maxOutput is the most of the script's output that is read.
const maxOutput = 4 << 20

// Script is what an inspection runs, with sh, on the server: read-only
// commands, each section after a marker line, the output in the C
// locale. Commands that are missing leave their section empty.
const Script = `export LC_ALL=C
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
section() { echo; echo "==== meshi-inspect: $1 ===="; }
section uname
uname -m
section nproc
nproc 2>/dev/null || getconf _NPROCESSORS_ONLN 2>/dev/null
section lscpu
lscpu -J 2>/dev/null
section cpuinfo
cat /proc/cpuinfo 2>/dev/null
section meminfo
cat /proc/meminfo 2>/dev/null
section lsmem
lsmem -b --summary=only 2>/dev/null
section lsblk
lsblk -J -b -d -o NAME,SIZE,ROTA,TYPE,TRAN,MODEL,SERIAL 2>/dev/null
section net
for d in /sys/class/net/*; do
  [ -e "$d/device" ] || continue
  printf '%s %s %s\n' "${d##*/}" "$(cat "$d/address" 2>/dev/null)" "$(cat "$d/speed" 2>/dev/null)"
done
section end
`

// Command is the command the SSH session runs; the script comes on its
// standard input, so that the login shell need not be a POSIX one.
const Command = "sh -s"

// ErrHostKeyMismatch is the error (errors.Is) of an inspection refused
// because the server's host key is not the one recorded.
var ErrHostKeyMismatch = errors.New("the SSH host key differs from the recorded one")

// Target is a server to inspect.
type Target struct {
	// Address is the server's host name or IP address.
	Address string
	// Port is the SSH port; 22 when 0.
	Port int
	// User is the login name; root when empty.
	User string
	// Signer is the private key to log in with.
	Signer ssh.Signer
	// KnownHostKey is the SHA256 fingerprint of the server's host key
	// that an earlier inspection recorded ("SHA256:..."); a server that
	// answers with another key is refused. Empty: the key is trusted on
	// first use and returned in Result.HostKey.
	KnownHostKey string
}

// Result is what an inspection found.
type Result struct {
	// Hardware is the server's hardware (source ssh, CollectedAt unset).
	Hardware v1alpha1.HostHardware
	// HostKey is the SHA256 fingerprint of the server's host key.
	HostKey string
}

// Run inspects a server: it dials the target, checks its host key, runs
// Script and parses its output, within Timeout (or ctx's deadline when
// sooner).
func Run(ctx context.Context, t Target) (*Result, error) {
	if t.Signer == nil {
		return nil, errors.New("inspect: no private key to log in with")
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	port, user := t.Port, t.User
	if port == 0 {
		port = 22
	}
	if user == "" {
		user = "root"
	}
	addr := net.JoinHostPort(t.Address, strconv.Itoa(port))

	var seen string
	var mismatch error
	cfg := &ssh.ClientConfig{
		User: user,
		Auth: []ssh.AuthMethod{ssh.PublicKeys(t.Signer)},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			// a host certificate is pinned by its key: a renewed one
			// (another serial, another validity) is the same server
			if cert, ok := key.(*ssh.Certificate); ok {
				key = cert.Key
			}
			seen = ssh.FingerprintSHA256(key)
			if t.KnownHostKey != "" && seen != t.KnownHostKey {
				mismatch = fmt.Errorf("inspecting %s: %w: the server answers with %s, the first inspection recorded %s; refusing to log in (if the server was reinstalled, clear status.inspection.hostKey of its MeshiHost)",
					addr, ErrHostKeyMismatch, seen, t.KnownHostKey)
				return mismatch
			}
			return nil
		},
	}

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("inspecting %s: connecting: %w", addr, err)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		conn.Close()
		if mismatch != nil {
			return nil, mismatch
		}
		if timedOut(ctx, err) {
			return nil, fmt.Errorf("inspecting %s: no SSH handshake in time (an inspection may take %s)", addr, Timeout)
		}
		return nil, fmt.Errorf("inspecting %s: logging in as %s: %w", addr, user, err)
	}
	client := ssh.NewClient(c, chans, reqs)
	defer client.Close()

	session, err := client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("inspecting %s: opening a session: %w", addr, err)
	}
	defer session.Close()
	stdout := &limitedBuffer{max: maxOutput}
	stderr := &limitedBuffer{max: 4096}
	session.Stdin = strings.NewReader(Script)
	session.Stdout, session.Stderr = stdout, stderr
	runErr := session.Run(Command)
	if timedOut(ctx, runErr) {
		return nil, fmt.Errorf("inspecting %s: the inspection script did not finish in time (an inspection may take %s)", addr, Timeout)
	}

	hw, err := Parse(stdout.String())
	if err != nil {
		if runErr != nil {
			msg := strings.TrimSpace(stderr.String())
			if msg != "" {
				msg = ": " + msg
			}
			return nil, fmt.Errorf("inspecting %s: running the inspection script: %v%s", addr, runErr, msg)
		}
		return nil, fmt.Errorf("inspecting %s: %w", addr, err)
	}
	return &Result{Hardware: *hw, HostKey: seen}, nil
}

// timedOut says whether err is the end of the inspection's time: its
// context's, or the connection's deadline that is set to it.
func timedOut(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, os.ErrDeadlineExceeded)
}

// limitedBuffer keeps the first max bytes written to it.
type limitedBuffer struct {
	bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); room > 0 {
		if len(p) > room {
			b.Buffer.Write(p[:room])
		} else {
			b.Buffer.Write(p)
		}
	}
	return len(p), nil
}
