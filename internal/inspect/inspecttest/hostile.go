// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspecttest

import "golang.org/x/crypto/ssh"

// Hostile is what a Server does that no SSH server does, to hold whoever logs in to it
// (SetHostile). It goes on as usual once these return.
type Hostile struct {
	// Asked runs when somebody asks for a command, before the answer to that, and
	// Started once the command has its input, before what it says.
	Asked, Started func(command string, ch ssh.Channel, conn ssh.Conn)
}

// SetHostile makes the server do so in the sessions that come.
func (s *Server) SetHostile(h Hostile) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hostile = h
}

// Nonsense sends an end of a command (exit-status, exit-signal) that says nothing, and
// then requests that nobody knows: more than x/crypto holds for somebody who does not
// read them.
func Nonsense(ch ssh.Channel, end string) {
	_, _ = ch.SendRequest(end, false, nil)
	for range 200 {
		if _, err := ch.SendRequest("x@example.com", false, nil); err != nil {
			return
		}
	}
}
