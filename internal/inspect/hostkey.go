// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
)

// HostKeyTimeout is how long HostKey may take, from dialing to the key.
const HostKeyTimeout = 10 * time.Second

// ErrNoHostKey is the error (errors.Is) of a HostKey that got no key from
// the server.
var ErrNoHostKey = errors.New("the server showed no SSH host key")

// ErrNoAnswer is the error (errors.Is) of an ErrNoHostKey whose server did not
// answer on the port at all: not one that refuses the connection.
var ErrNoAnswer = fmt.Errorf("%w: it did not answer", ErrNoHostKey)

// noHostKeyError is ErrNoHostKey with its message; silent says that it is
// ErrNoAnswer.
type noHostKeyError struct {
	msg    string
	silent bool
}

func (e *noHostKeyError) Error() string { return e.msg }

func (e *noHostKeyError) Unwrap() error {
	if e.silent {
		return ErrNoAnswer
	}
	return ErrNoHostKey
}

func noHostKey(format string, args ...any) error {
	return &noHostKeyError{msg: fmt.Sprintf(format, args...)}
}

// errHostKeyRead ends HostKey's connection once the server showed its key.
var errHostKeyRead = errors.New("the host key is read")

// pinned is the key of a host key that meshi knows a server by: of a host
// certificate its key, so that a renewed one (another serial, another
// validity) is the same server.
func pinned(key ssh.PublicKey) ssh.PublicKey {
	if cert, ok := key.(*ssh.Certificate); ok {
		return cert.Key
	}
	return key
}

// HostKey reads the host key that a server shows on port (22 when 0): its
// SHA256 fingerprint, as Run records it, and its type (ssh-ed25519). It is
// for a person who confirms the key before a password goes to it, so it
// logs in to nothing: the connection ends when the server has shown the
// key, before SSH sends a user name, a key or a password. A server with
// several keys shows the one that a login is shown, as Run asks for them in
// the same order. dial opens the TCP connection; nil: a net.Dialer.
//
// It takes HostKeyTimeout at most. An error of the server's (ErrNoHostKey)
// says in meshi's own words, for the person, what happened on the port; it
// holds nothing the server or the network library said. When ctx ends, the
// error is ctx's.
func HostKey(ctx context.Context, address string, port int, dial func(ctx context.Context, network, addr string) (net.Conn, error)) (fingerprint, keyType string, err error) {
	key, err := hostKey(ctx, address, port, dial, HostKeyTimeout)
	if err != nil {
		return "", "", err
	}
	return ssh.FingerprintSHA256(key), key.Type(), nil
}

// hostKey is HostKey within a limit.
func hostKey(whole context.Context, address string, port int, dial func(ctx context.Context, network, addr string) (net.Conn, error), limit time.Duration) (ssh.PublicKey, error) {
	ctx, cancel := context.WithTimeout(whole, limit)
	defer cancel()
	if port == 0 {
		port = 22
	}
	if dial == nil {
		dial = new(net.Dialer).DialContext
	}
	silent := &noHostKeyError{msg: fmt.Sprintf("nothing answered on port %d within %s", port, inWords(limit)), silent: true}
	addr := net.JoinHostPort(address, strconv.Itoa(port))
	conn, err := dial(ctx, "tcp", addr)
	switch {
	case err == nil:
	case whole.Err() != nil:
		return nil, whole.Err()
	case errors.Is(err, syscall.ECONNREFUSED):
		return nil, noHostKey("the server refuses connections on port %d", port)
	default:
		return nil, silent
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	shown := make(chan ssh.PublicKey, 1)
	_, _, _, err = ssh.NewClientConn(conn, addr, &ssh.ClientConfig{
		// no HostKeyAlgorithms, as in run: another order of theirs could
		// show another of the server's keys than a login gets
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			shown <- pinned(key)
			return errHostKeyRead
		},
	})
	select {
	case key := <-shown:
		return key, nil
	default:
	}
	switch {
	case whole.Err() != nil:
		return nil, whole.Err()
	case timedOut(ctx, err):
		return nil, silent
	}
	return nil, noHostKey("what answers on port %d did not show an SSH host key", port)
}
