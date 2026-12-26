// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

// Server takes the commands for a running meshi.
type Server struct {
	// Env is what they work on.
	Env *Env
	// Version is this meshi's.
	Version string
	// SignIn is a check that passes once people can sign in as auth.yaml
	// says, or it is clear that they cannot. The socket is there before
	// that, and the commands about users wait for it. nil is a meshi without
	// such a sign-in.
	SignIn healthz.Checker
	// Log gets a line for each command, with its name and who ran it, and
	// never with its arguments or its output.
	Log logr.Logger

	// allowed are the users whose processes may ask; nil is this
	// process's user and root.
	allowed []int
	// turn lets one command run at a time.
	turn chan struct{}
	// settled is set once the socket takes commands, or none will.
	settled atomic.Bool
}

var (
	_ manager.Runnable               = (*Server)(nil)
	_ manager.LeaderElectionRunnable = (*Server)(nil)
)

// NeedLeaderElection is false: the commands are for the process that has
// the database open.
func (s *Server) NeedLeaderElection() bool { return false }

// Settled is a check that passes once the socket takes commands, or once
// it is clear that there will be none.
func (s *Server) Settled(*http.Request) error {
	if !s.settled.Load() {
		return errors.New("the socket for the commands is not there yet")
	}
	return nil
}

// Start takes commands until ctx ends, and returns when the last one is
// finished. Without a socket meshi runs all the same: the log says why,
// and that commands need a stopped meshi then.
func (s *Server) Start(ctx context.Context) error {
	l, err := listen(s.Env.Database)
	if err != nil {
		defer s.settled.Store(true)
		s.Log.Info("WARNING: meshi's commands work only while meshi is stopped, as there is no socket for them: "+err.Error(), "database", s.Env.Database)
		return nil
	}
	s.Log.Info("meshi's commands work while meshi runs", "socket", s.Env.Database+socketSuffix)
	if s.allowed == nil {
		s.allowed = []int{os.Geteuid(), 0}
	}
	s.turn = make(chan struct{}, 1)
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer stop()
	s.settled.Store(true)
	s.accept(ctx, l)
	// The lock of the database is still held, so it is this process's.
	_ = os.Remove(s.Env.Database + socketSuffix)
	return nil
}

func (s *Server) accept(ctx context.Context, l *net.UnixListener) {
	var running sync.WaitGroup
	defer running.Wait()
	free := make(chan struct{}, maxConnections)
	for {
		free <- struct{}{}
		c, err := l.AcceptUnix()
		if ctx.Err() != nil {
			if err == nil {
				_ = c.Close()
			}
			return
		}
		if err != nil {
			// Such as too many open files.
			<-free
			s.Log.Error(err, "taking a command")
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}
		running.Go(func() {
			defer func() { <-free }()
			defer func() { _ = c.Close() }()
			s.serve(ctx, c)
		})
	}
}

// serve answers the one request of a connection.
func (s *Server) serve(ctx context.Context, c *net.UnixConn) {
	uid, known, err := checkPeer(c, s.allowed...)
	if err != nil {
		s.Log.Info("WARNING: refused a command: "+err.Error(), "socket", s.Env.Database+socketSuffix)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, commandTime)
	defer cancel()
	_ = c.SetReadDeadline(time.Now().Add(transferTime))
	// Who sends nothing must not hold up the end of meshi. This comes after the
	// line above, which would take it back where meshi stops already.
	stop := context.AfterFunc(ctx, func() { _ = c.SetReadDeadline(time.Unix(1, 0)) })
	defer stop()
	r := reply{Version: s.Version, Files: s.Env.Files}
	req, err := read(c)
	if err != nil {
		r.Error, r.Unknown = err.Error(), errors.Is(err, errOtherVersion)
	} else if req.Call != nil {
		// The audit log names who the system says it is, not who the other
		// side does.
		if known {
			req.Call.User = userName(uid)
		}
		// The other side closes when its user presses Ctrl-C.
		_ = c.SetReadDeadline(time.Time{})
		go func() {
			_, _ = io.Copy(io.Discard, c)
			cancel()
		}()
		r.Answer = s.run(ctx, *req.Call)
	}
	_ = c.SetWriteDeadline(time.Now().Add(transferTime))
	_ = json.NewEncoder(c).Encode(r)
}

// read reads a request. A flag that this meshi does not know is refused:
// it may have been there to keep something from happening.
func read(c io.Reader) (*request, error) {
	limited := &io.LimitedReader{R: c, N: maxRequest}
	d := json.NewDecoder(limited)
	d.DisallowUnknownFields()
	var req request
	err := d.Decode(&req)
	switch {
	case limited.N <= 0:
		return nil, fmt.Errorf("the command is larger than %d bytes", maxRequest)
	case errors.Is(err, os.ErrDeadlineExceeded):
		return nil, errors.New("the command did not arrive in time")
	case err != nil || req.Protocol != protocol || req.Call != nil && served(req.Call.Command) == nil:
		return nil, errOtherVersion
	}
	return &req, nil
}

// errOtherVersion answers a request that this meshi does not know.
var errOtherVersion = errors.New(otherVersion(""))

// served returns the command of that name, if a running meshi carries it
// out.
func served(name string) *Command {
	if cmd := find(name); cmd != nil && (cmd.needs == needsTokens || cmd.needs == needsObjects) {
		return cmd
	}
	return nil
}

// waitForSignIn returns once SignIn passes, or ctx ends.
func (s *Server) waitForSignIn(ctx context.Context) error {
	for s.SignIn != nil && s.SignIn(nil) != nil {
		if err := pause(ctx); err != nil {
			return err
		}
	}
	return nil
}

// run runs a command, one that is served, once the others before it have
// finished.
func (s *Server) run(ctx context.Context, call Call) (a Answer) {
	if cmd := served(call.Command); cmd.signIn {
		if err := s.waitForSignIn(ctx); errors.Is(err, context.Canceled) {
			return Answer{Error: errInterrupted}
		} else if err != nil {
			return Answer{Error: "meshi is still starting, and nobody can sign in yet: try again. If that does not help, its log says why"}
		}
	}
	select {
	case s.turn <- struct{}{}:
		defer func() { <-s.turn }()
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.Canceled) {
			return Answer{Error: errInterrupted}
		}
		return Answer{Error: "other commands were running all the time: try again"}
	}
	// A command must not end the meshi that it asks.
	defer func() {
		if p := recover(); p != nil {
			s.Log.Error(fmt.Errorf("%v", p), "a command failed in a way that meshi did not expect", "command", call.Command, "stack", string(debug.Stack()))
			a = Answer{Error: "meshi failed in a way that it did not expect; its log has the details"}
		}
	}()
	a = served(call.Command).do(ctx, s.Env, call)
	result := "done"
	switch {
	case a.Question != "":
		result = "asked back"
	case a.Error != "":
		result = "failed"
	}
	who := []any{"user", call.User}
	if by := call.actor().SudoUser; by != "" {
		who = append(who, "sudoUser", by)
	}
	s.Log.Info("ran a command", append(who, "command", call.Command, "result", result)...)
	return a
}
