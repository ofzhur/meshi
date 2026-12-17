// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package sdnotify tells systemd what a service of Type=notify is doing,
// as sd_notify(3) does.
package sdnotify

import (
	"fmt"
	"net"
	"os"
)

// What a service says.
const (
	Ready    = "READY=1"
	Stopping = "STOPPING=1"
)

// Send sends state to the socket that $NOTIFY_SOCKET names. Without the
// variable nobody waits for it, and it does nothing.
func Send(state string) error {
	socket := os.Getenv("NOTIFY_SOCKET")
	if socket == "" {
		return nil
	}
	// net knows the names that begin with @, which are no files.
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		return fmt.Errorf("telling systemd %s: %w", state, err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.Write([]byte(state)); err != nil {
		return fmt.Errorf("telling systemd %s: %w", state, err)
	}
	return nil
}
