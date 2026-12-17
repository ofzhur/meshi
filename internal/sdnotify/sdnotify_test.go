// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sdnotify

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestSend: each word is one message on the socket, whether that is a file
// or a name that begins with @, as systemd uses in some versions.
func TestSend(t *testing.T) {
	dir, err := os.MkdirTemp("", "n") // a short name, as a socket needs
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockets := []string{filepath.Join(dir, "notify")}
	if runtime.GOOS == "linux" {
		sockets = append(sockets, fmt.Sprintf("@meshi-test-%d", os.Getpid()))
	}
	for _, socket := range sockets {
		l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: socket, Net: "unixgram"})
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("NOTIFY_SOCKET", socket)
		for _, state := range []string{Ready, Stopping} {
			if err := Send(state); err != nil {
				t.Fatal(err)
			}
			b := make([]byte, 100)
			_ = l.SetReadDeadline(time.Now().Add(10 * time.Second))
			n, err := l.Read(b)
			if err != nil || string(b[:n]) != state {
				t.Errorf("%s got %q (%v), want %q", socket, b[:n], err, state)
			}
		}
		if err := l.Close(); err != nil {
			t.Error(err)
		}
	}
}

// TestNobodyWaits: without the variable nothing happens, and a socket that
// nobody listens on is an error that names both.
func TestNobodyWaits(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")
	if err := Send(Ready); err != nil {
		t.Error(err)
	}
	gone := filepath.Join(t.TempDir(), "gone")
	t.Setenv("NOTIFY_SOCKET", gone)
	if err := Send(Ready); err == nil || !strings.Contains(err.Error(), Ready) || !strings.Contains(err.Error(), gone) {
		t.Errorf("a socket that is not there: %v", err)
	}
}
