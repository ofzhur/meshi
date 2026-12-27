// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspecttest

import (
	"bytes"
	"io"
	"slices"

	"golang.org/x/crypto/ssh"
)

// Shell is how a Server treats who asks for a terminal and a shell in it
// (SetShell). Its zero value is a server with Echo.
type Shell struct {
	// Run is the shell: it reads what is typed, writes what is shown and gives
	// back its exit status. nil: Echo.
	Run func(*ShellSession) uint32
	// Restricted has the server let the login in and give it no terminal, as for a
	// key with "restrict" in authorized_keys.
	Restricted bool
	// Deaf has it answer no request but those of the session: no sign of life.
	Deaf bool
	// Before runs when somebody asks for a terminal, before the answer.
	Before func(ssh.Channel)
	// Login runs beside each login, from its beginning on.
	Login func(ssh.ServerPreAuthConn)
}

// ShellSession is a terminal that somebody opened on a Server.
type ShellSession struct {
	ssh.Channel
	// Conn is its connection.
	Conn ssh.Conn
	// Seen says what the server knows of it.
	Seen ShellSeen
	// Sizes gets the sizes that the terminal was changed to: columns and rows.
	Sizes chan [2]int
}

// ShellSeen is what a Server saw of a terminal: who, from which address, and what
// was asked for.
type ShellSeen struct {
	User, From string
	// Term is what the programs learn of the terminal, Cols and Rows its size.
	Term       string
	Cols, Rows int
}

// SetShell makes the server give terminals; nil: none, and then it refuses
// whatever asks for one. New connections see it.
func (s *Server) SetShell(shell *Shell) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shell = shell
	s.cfg = s.config()
}

// Shells returns the shells that the server started, in their order.
func (s *Server) Shells() []ShellSeen {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.shells)
}

// Requests returns the types of the requests in the sessions of the server until
// their shells started, but for commands, in their order.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// Echo is a shell with the prompt "$ " that shows what is typed, and ends at a
// line "exit".
func Echo(s *ShellSession) uint32 {
	_, _ = io.WriteString(s, "$ ")
	var line []byte
	b := make([]byte, 1024)
	for {
		n, err := s.Read(b)
		if err != nil {
			return 1
		}
		_, _ = s.Write(b[:n])
		line = append(line, b[:n]...)
		if i := bytes.LastIndexAny(line, "\r\n"); i >= 0 {
			if bytes.Contains(line[:i], []byte("exit")) {
				return 0
			}
			line = line[i+1:]
			_, _ = io.WriteString(s, "\r\n$ ")
		}
	}
}

// terminal answers the requests for a terminal and a shell. It says whether req
// was one, and runs the shell to its end.
func (s *Server) terminal(ch ssh.Channel, req *ssh.Request, reqs <-chan *ssh.Request, conn ssh.Conn, seen *ShellSeen) (was, ended bool) {
	s.mu.Lock()
	shell := s.shell
	if req.Type != "exec" {
		s.requests = append(s.requests, req.Type)
	}
	s.mu.Unlock()
	if shell == nil {
		return false, false
	}
	switch req.Type {
	case "pty-req":
		if shell.Before != nil {
			shell.Before(ch)
		}
		var pty struct {
			Term                      string
			Cols, Rows, Width, Height uint32
			Modes                     string
		}
		ok := !shell.Restricted && ssh.Unmarshal(req.Payload, &pty) == nil
		*seen = ShellSeen{User: conn.User(), From: conn.RemoteAddr().String(), Term: pty.Term, Cols: int(pty.Cols), Rows: int(pty.Rows)}
		_ = req.Reply(ok, nil)
		return true, false
	case "shell":
	default:
		return false, false
	}
	s.mu.Lock()
	s.shells = append(s.shells, *seen)
	s.mu.Unlock()
	_ = req.Reply(true, nil)
	session := &ShellSession{Channel: ch, Conn: conn, Seen: *seen, Sizes: make(chan [2]int, 16)}
	go func() {
		for req := range reqs {
			var size struct{ Cols, Rows, Width, Height uint32 }
			if req.Type == "window-change" && ssh.Unmarshal(req.Payload, &size) == nil {
				select {
				case session.Sizes <- [2]int{int(size.Cols), int(size.Rows)}:
				default:
				}
			}
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
	}()
	run := shell.Run
	if run == nil {
		run = Echo
	}
	status := run(session)
	_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
	return true, true
}

// answersNothing says whether the server is Deaf.
func (s *Server) answersNothing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shell != nil && s.shell.Deaf
}
