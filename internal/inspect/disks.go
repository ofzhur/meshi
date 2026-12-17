// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	"golang.org/x/crypto/ssh"
)

// lookGrace is how much longer than ump's script may take the look at the
// disks may go on: the script takes back what it mounted after its time
// ran out.
const lookGrace = 15 * time.Second

// How long the look at the disks may take, from its command to the end of
// its answer.
const (
	// LookTimeout is for a look in the system that runs.
	LookTimeout = disks.LimitRunning + lookGrace
	// RescueLookTimeout is for a look in the provider's rescue system.
	RescueLookTimeout = disks.LimitRescue + lookGrace
)

// LookCommand starts ump's script. disks.Command is written for sh, and the
// login shell of the user may be another one (tcsh, fish): it gets a word
// to pass on. disks.Command holds no single quote.
const LookCommand = "sh -c '" + disks.Command + "'"

// Look is what a look at a server's disks came to. A look that fails
// says why and is no error: the inspection or the acquisition it belongs
// to goes on without it.
type Look struct {
	// Survey is what it found; nil when it failed.
	Survey *disks.Survey
	// Reason is why it failed; "" when it did not. It is in meshi's words
	// and those of ump's parser, and holds nothing the server said.
	Reason string
}

func lookFailed(format string, args ...any) *Look {
	return &Look{Reason: fmt.Sprintf(format, args...)}
}

// LookAtDisks looks at what is on a server's disks, in a session somebody
// else logged in: ump's script runs there and writes nothing on the
// disks. o.Rescue is only for a rescue system that meshi started itself:
// the script then starts arrays and volume groups. It ends within
// LookTimeout, or RescueLookTimeout (or ctx's deadline when sooner).
// password is the account's, "" for none: an answer that holds it, in any
// letter case, is dropped.
func LookAtDisks(ctx context.Context, s Session, o disks.Options, password string) *Look {
	ctx, cancel := context.WithTimeout(ctx, o.Time()+lookGrace)
	defer cancel()
	marker := disks.NewMarker()
	out := &lookOutput{full: cancel}
	// what the script writes on its standard error is nothing to show
	_, err := s.Run(ctx, LookCommand, strings.NewReader(disks.Script(marker, o)), out, io.Discard)
	switch {
	case out.isOver():
		return lookFailed("the server's answer is longer than %d MiB", disks.MaxOutput>>20)
	case err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		return lookFailed("the look did not end within %s", inWords(o.Time()))
	case err != nil:
		// the error may quote the server
		return lookFailed("the server refused the look, or the connection to it ended")
	}
	answer := out.bytes()
	survey, err := disks.Parse(marker, answer)
	switch {
	case errors.Is(err, disks.ErrNotInMemory), errors.Is(err, disks.ErrNotLinux), errors.Is(err, disks.ErrInstallerRunning):
		return lookFailed("%v", err)
	case err != nil:
		return lookFailed("its answer could not be read: %s", strings.TrimPrefix(err.Error(), "disks: "))
	case password != "" && lookHolds(answer, survey, password):
		return lookFailed("%v", ErrPasswordInAnswer)
	case (survey.From == disks.FromRescue) != o.Rescue:
		// the survey says where the look ran, and meshi repeats it: a server
		// must not say that meshi started a rescue system there
		return lookFailed("the server answered another look than meshi asked for")
	case !survey.Root:
		return lookFailed("not root: the look needs root or sudo without a password")
	}
	if !o.Folders {
		dropFolders(survey)
	}
	return &Look{Survey: survey}
}

// dropFolders takes the folders out of a survey that ump's script measures
// only when asked to (disks.Options.Folders): a server that names them
// all the same says what nobody asked it.
func dropFolders(survey *disks.Survey) {
	for i := range survey.Things {
		t := &survey.Things[i]
		t.Folders = slices.DeleteFunc(t.Folders, func(f disks.Folder) bool { return !f.Data })
		if len(t.Folders) == 0 {
			t.Folders = nil
		}
	}
}

// inWords is a limit of a look for people.
func inWords(d time.Duration) string {
	if d > time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d minutes", d/time.Minute)
	}
	return fmt.Sprintf("%d seconds", d/time.Second)
}

// lookHolds says whether the script's answer, or what was read of it,
// holds the password as it is or in any letter case: the answer as it was
// written and with its escapes taken back, as the parser cuts and cleans
// the values.
func lookHolds(answer []byte, survey *disks.Survey, password string) bool {
	written := string(answer)
	for _, text := range []string{written, unescape(written, false), unescape(unescape(written, false), true), survey.Sentence()} {
		if holdsFolded(text, password) || holdsFolded(strings.ToValidUTF8(text, ""), password) {
			return true
		}
	}
	return holdsText(survey, password)
}

// unescape takes back the \ooo that the script writes for a blank, a line
// break and the like, or with hex the \xNN that blkid writes in a name.
func unescape(s string, hex bool) string {
	digits, base := 1, 8
	if hex {
		digits, base = 2, 16
	}
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && (!hex || s[i+1] == 'x') {
			if c, err := strconv.ParseUint(s[i+digits:i+4], base, 8); err == nil {
				out.WriteByte(byte(c))
				i += 3
				continue
			}
		}
		out.WriteByte(s[i])
	}
	return out.String()
}

// lookOutput keeps the answer of a look up to disks.MaxOutput. One byte
// more ends the look. A session that was given up may still write.
type lookOutput struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	over bool
	full func()
}

func (o *lookOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.over || o.buf.Len()+len(p) > disks.MaxOutput {
		o.over = true
		o.full()
		return len(p), nil
	}
	return o.buf.Write(p)
}

func (o *lookOutput) isOver() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.over
}

func (o *lookOutput) bytes() []byte {
	o.mu.Lock()
	defer o.mu.Unlock()
	return bytes.Clone(o.buf.Bytes())
}

// connection is a Session on the SSH connection of an inspection.
type connection struct {
	client *ssh.Client
}

// Run runs a command in a session of its own. When ctx ends it closes the
// connection, as nothing else ends a command that hangs.
func (c connection) Run(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	stop := context.AfterFunc(ctx, func() { c.client.Close() })
	defer stop()
	session, err := c.client.NewSession()
	if err != nil {
		return 0, fmt.Errorf("opening a session: %w", err)
	}
	defer session.Close()
	session.Stdin, session.Stdout, session.Stderr = stdin, stdout, stderr
	err = session.Run(command)
	var exit *ssh.ExitError
	switch {
	case ctx.Err() != nil:
		return 0, ctx.Err()
	case errors.As(err, &exit):
		return exit.ExitStatus(), nil
	}
	return 0, err
}
