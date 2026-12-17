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
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"time"

	"github.com/ofzhur/meshi/internal/version"
)

const (
	// socketSuffix comes after the database's name in that of the socket.
	socketSuffix = ".sock"
	// newSuffix is the directory that the socket is made in, and newName
	// its name there.
	newSuffix, newName = ".sock.d", "s"
	// MaxDatabaseName is the longest name of a database that a running
	// meshi can take commands for: a socket's name is short, in bytes.
	MaxDatabaseName = maxSocketName - len(newSuffix+"/"+newName)
)

const (
	// protocol is the version of the requests and answers.
	protocol = 1
	// maxRequest is the most bytes of a request, with its input in base64.
	maxRequest = 2 * maxInput
	// maxReply is the most bytes of an answer.
	maxReply = 64 << 20
	// transferTime is how long one side waits for the other to send, or to
	// take, what it has ready.
	transferTime = 10 * time.Second
	// commandTime is how long a command may wait for the others and for the
	// database. One that has begun to change something finishes.
	commandTime = time.Minute
	// answerTime is how long a command waits for a running meshi.
	answerTime = 5 * time.Minute
	// maxConnections is how many connections a running meshi serves at
	// once. Their commands run one after the other.
	maxConnections = 8
)

// request is what a command sends. Without a Call it only asks which meshi
// is there.
type request struct {
	Protocol int   `json:"protocol"`
	Call     *Call `json:"call,omitempty"`
}

// reply is the answer.
type reply struct {
	// Version is that of the running meshi, and Files are its own.
	Version string `json:"version"`
	Files
	// Unknown says that this meshi does not know the request, as one of
	// another version.
	Unknown bool `json:"unknown,omitempty"`
	Answer
}

// errNameTooLong says that no socket can be beside a database.
var errNameTooLong = fmt.Errorf("the database's name is longer than %d bytes, which is too long for a socket beside it", MaxDatabaseName)

// listen makes the socket beside database, whose lock the caller has: so
// what is there is what a killed meshi left. Nobody but this user and root
// can use it at any moment: it is made in a directory of this user's own,
// and moves from there once it has its rights.
func listen(database string) (*net.UnixListener, error) {
	if runtime.GOOS == "windows" {
		return nil, errors.New("there are no commands for a running meshi on Windows")
	}
	if len(database) > MaxDatabaseName {
		return nil, errNameTooLong
	}
	name, dir := database+socketSuffix, database+newSuffix
	if st, err := os.Lstat(name); err == nil && st.Mode().Type() != fs.ModeSocket {
		return nil, fmt.Errorf("the file %s is in the way, and is no socket: remove it", name)
	}
	made := filepath.Join(dir, newName)
	// Not with everything in it: whatever else is there is not meshi's.
	_ = os.Remove(made)
	_ = os.Remove(dir)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(dir) }()
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: made, Net: "unix"})
	if err != nil {
		return nil, err
	}
	l.SetUnlinkOnClose(false) // it would remove the first name
	err = os.Chmod(made, 0o600)
	if err == nil {
		err = os.Rename(made, name)
	}
	if err != nil {
		_ = os.Remove(made)
		return nil, errors.Join(err, l.Close())
	}
	return l, nil
}

// checkPeer refuses a process at the other end of c whose user is none of
// allowed, and returns that user. known is false where the system does not
// tell.
func checkPeer(c *net.UnixConn, allowed ...int) (uid int, known bool, err error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, false, err
	}
	var peerErr error
	if err := raw.Control(func(fd uintptr) { uid, known, peerErr = peerOf(int(fd)) }); err != nil {
		return 0, false, err
	}
	if peerErr != nil {
		return 0, false, fmt.Errorf("asking the system who is at the other end: %w", peerErr)
	}
	if known && !slices.Contains(allowed, uid) {
		return 0, false, fmt.Errorf("at the other end is %s", userText(uid))
	}
	return uid, known, nil
}

// send asks the meshi that has database open. owner is the user who must
// run it. ok is false when none listens there.
//
// When ctx ends, meshi hears of it and answers all the same: it may have
// begun a change, and may have a password that nobody else has seen.
func send(ctx context.Context, database string, owner int, req request) (_ *reply, ok bool, err error) {
	if len(database) > MaxDatabaseName || runtime.GOOS == "windows" {
		return nil, false, nil
	}
	name := database + socketSuffix
	conn, err := new(net.Dialer).DialContext(ctx, "unix", name)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOTSOCK) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, fmt.Errorf("asking the running meshi: %w", err)
	}
	c := conn.(*net.UnixConn)
	defer func() { _ = c.Close() }()
	if _, _, err := checkPeer(c, owner, 0); err != nil {
		return nil, true, fmt.Errorf("the socket %s is not that of meshi: %w", name, err)
	}
	if err := c.SetDeadline(time.Now().Add(answerTime)); err != nil {
		return nil, true, err
	}
	stop := context.AfterFunc(ctx, func() { _ = c.CloseWrite() })
	defer stop()
	req.Protocol = protocol
	var r reply
	err = json.NewEncoder(c).Encode(req)
	if err == nil {
		err = json.NewDecoder(io.LimitReader(c, maxReply)).Decode(&r)
	}
	switch {
	case err == nil:
		if r.Unknown {
			r.Error = otherVersion(r.Version)
		}
		return &r, true, nil
	case ctx.Err() != nil:
		return nil, true, errors.New("interrupted, and the running meshi did not say what it has done: look before you try again")
	case errors.Is(err, os.ErrDeadlineExceeded):
		return nil, true, fmt.Errorf("the running meshi has not answered within %v", answerTime)
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.EPIPE), errors.Is(err, syscall.ECONNRESET):
		return nil, true, errors.New("the running meshi has ended the connection without an answer: it may be stopping; its log may say why")
	}
	return nil, true, fmt.Errorf("asking the running meshi: %w", err)
}

// otherVersion is what to do when the running meshi, which is of the
// version running, does not know what this command asks.
func otherVersion(running string) string {
	which := "the running meshi is another version than this command, and does not know it"
	if running != "" && running != version.Version {
		which = fmt.Sprintf("the running meshi is %s, and does not know this command of %s", running, version.Version)
	}
	return which + ": use the program that runs, or start meshi again with this one"
}
