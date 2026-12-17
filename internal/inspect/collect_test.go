// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"errors"
	"io"
	"net"
	"reflect"
	"strings"
	"testing"

	"github.com/ofzhur/ump/pkg/install"
	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// The client of ump's library, with which meshi logs in to a rescue
// system, is a Session.
var _ Session = (*install.Client)(nil)

// session answers every command the same.
type session struct {
	output, stderr string
	status         int
	err            error
	commands       []string
	stdin          string
}

func (s *session) Run(_ context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	s.commands = append(s.commands, command)
	in, err := io.ReadAll(stdin)
	if err != nil {
		return 0, err
	}
	s.stdin = string(in)
	_, _ = io.WriteString(stdout, s.output)
	_, _ = io.WriteString(stderr, s.stderr)
	return s.status, s.err
}

// TestCollect: a session somebody else logged in gives what a login of
// its own does, but the host key, and takes further commands afterwards.
func TestCollect(t *testing.T) {
	ctx := context.Background()
	srv := startServer(t, inspecttest.AcquireAMDRyzenNVMe)
	want, err := Run(ctx, Target{Address: srv.Host, Port: srv.Port, Signer: srv.ClientSigner, Mode: ModeAcquire})
	if err != nil {
		t.Fatal(err)
	}
	c, err := install.Dial(ctx, install.Target{
		Address: srv.Addr, User: "root", Signers: []ssh.Signer{srv.ClientSigner},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if ssh.FingerprintSHA256(key) != srv.HostKeyFingerprint() {
				return errors.New("another host key")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for range 2 {
		got, err := Collect(ctx, c, ModeAcquire)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Hardware, want.Hardware) || got.Readings != want.Readings || got.HostKey != "" {
			t.Errorf("collected %+v, want %+v", got, want)
		}
	}
	if cmds := srv.Commands(); len(cmds) != 3 || cmds[2] != AcquireCommand {
		t.Errorf("commands %q", cmds)
	}
	if stdins := srv.Stdins(); len(stdins) != 3 || stdins[2] != Script {
		t.Error("the script did not arrive on standard input")
	}
}

// TestCollectFailures: what Collect says of a script that did not end
// well, whose output reads or not, and of one that ran out of time.
func TestCollectFailures(t *testing.T) {
	timeout, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		s    session
		want string // "" for a result
	}{
		{"the output reads all the same", context.Background(), session{output: inspecttest.AcquireAMDRyzenNVMe, status: 1}, ""},
		{"exit status", context.Background(), session{status: 127, stderr: "sh: not found\n"}, "running the acquisition script: it ended with exit status 127: sh: not found"},
		{"the connection ended", context.Background(), session{err: io.ErrUnexpectedEOF}, "running the acquisition script: unexpected EOF"},
		{"an answer that is none", context.Background(), session{output: "hello\n"}, "the inspection's output is incomplete"},
		{"too slow", timeout, session{err: context.DeadlineExceeded}, "the acquisition script did not finish in time (an acquisition may take 3m0s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Collect(tc.ctx, &tc.s, ModeAcquire)
			if len(tc.s.commands) != 1 || tc.s.commands[0] != AcquireCommand || tc.s.stdin != Script {
				t.Errorf("commands %q", tc.s.commands)
			}
			switch {
			case tc.want == "":
				if err != nil || res == nil || len(res.Hardware.Disks) != 2 {
					t.Errorf("%+v, %v", res, err)
				}
			case err == nil || !strings.Contains(err.Error(), tc.want):
				t.Errorf("error %v, want %q", err, tc.want)
			}
		})
	}
}

// TestRunDial: a target's connection is opened with its Dial, to the
// address an error names.
func TestRunDial(t *testing.T) {
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	var asked []string
	target := Target{
		Address: "192.0.2.11", Port: 2222, Signer: srv.ClientSigner,
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			asked = append(asked, network+" "+addr)
			var d net.Dialer
			return d.DialContext(ctx, network, srv.Addr)
		},
	}
	if _, err := Run(context.Background(), target); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "tcp 192.0.2.11:2222" {
		t.Errorf("dialed %q", asked)
	}
	target.Dial = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no route to host") }
	if _, err := Run(context.Background(), target); err == nil || err.Error() != "inspecting 192.0.2.11:2222: connecting: no route to host" {
		t.Errorf("a dial that fails: %v", err)
	}
}
