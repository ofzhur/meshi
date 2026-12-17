// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspecttest

import (
	_ "embed" // the recordings
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/ofzhur/ump/pkg/disks"
	"golang.org/x/crypto/ssh"
)

// disksMarker is the marker of the recorded looks; DisksAnswer gives them
// that of the look they answer.
const disksMarker = "0123456789abcdef0123456789abcdef"

// LookCommand is the command that starts the script of a look
// (inspect.LookCommand, which this package cannot import).
const LookCommand = "sh -c '" + disks.Command + "'"

// Recorded answers of ump's script that looks at the disks (pkg/disks).
// The ones made by hand say what a server like that answers, with sizes as
// servers have them.
var (
	// DisksData (by hand): a server that ran for 214 days: Debian 13 on
	// two mirrored 512 GB NVMe SSDs, and on a 4 TB HDD the volume group
	// "data" with 5 volumes, one of them encrypted and locked.
	//
	//go:embed recordings/disks-data.txt
	DisksData string
	// DisksOldSystem (by hand): Debian 12 on one NVMe SSD and nothing
	// beside it.
	//
	//go:embed recordings/disks-old-system.txt
	DisksOldSystem string
	// DisksEmpty (by hand): two 4 TB HDDs that look empty, from a rescue
	// system.
	//
	//go:embed recordings/disks-empty-rescue.txt
	DisksEmpty string
	// DisksDebian13 (ump's): a Debian 13 that runs, with data on its root,
	// a volume group, btrfs and a volume of the provider.
	//
	//go:embed recordings/disks-debian-13.txt
	DisksDebian13 string
	// DisksDebian13Rescue (ump's): the same server from a rescue system.
	//
	//go:embed recordings/disks-debian-13-rescue.txt
	DisksDebian13Rescue string
	// DisksMixedRescue (ump's): 16 disks with about everything a disk can
	// hold, from a rescue system.
	//
	//go:embed recordings/disks-mixed-rescue.txt
	DisksMixedRescue string
	// DisksNoRoot (ump's): DisksDebian13's server for a user without root
	// and without sudo.
	//
	//go:embed recordings/disks-no-root.txt
	DisksNoRoot string
)

// scriptMarker finds the marker in ump's script.
var scriptMarker = regexp.MustCompile(`(?m)^m=([0-9a-f]+)`)

// DisksAnswer is a recorded look as a server answers it to script, ump's
// script of this look: with its marker.
func DisksAnswer(recording, script string) string {
	m := scriptMarker.FindStringSubmatch(script)
	if m == nil {
		return "no marker in the script\n"
	}
	return strings.ReplaceAll(recording, disksMarker, m[1])
}

// SurveyOf is what ump reads from a recorded look.
func SurveyOf(recording string) (*disks.Survey, error) {
	s, err := disks.Parse(disksMarker, []byte(recording))
	if err != nil {
		return nil, fmt.Errorf("reading the recorded look: %w", err)
	}
	return s, nil
}

// Look is how a Server treats a look at its disks (SetLook).
type Look int

const (
	// LookAnswers: the look ends as it should.
	LookAnswers Look = iota
	// LookHangs: the answer comes but for its last line, and nothing after
	// it.
	LookHangs
	// LookCut: the connection ends in the middle of the answer.
	LookCut
	// LookRefused: the server takes one session on a connection, so it
	// opens none for the look.
	LookRefused
)

// SetDisks changes what the server answers when meshi looks at its disks:
// a recorded look, whose marker becomes the look's own (DisksAnswer). A
// server starts with DisksOldSystem.
func (s *Server) SetDisks(recording string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.disks = recording
}

// SetLook changes how the server treats the looks at its disks.
func (s *Server) SetLook(how Look) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.look = how
}

func (s *Server) refusesLook() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.look == LookRefused
}

// Looks returns the scripts of the looks at the server's disks, which are
// not among Commands and Stdins.
func (s *Server) Looks() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.looks...)
}

// answerLook answers a look at the disks. reqs are the session's further
// requests, which end when the client goes; hangUp ends the connection.
func (s *Server) answerLook(ch ssh.Channel, reqs <-chan *ssh.Request, script string, hangUp func()) {
	s.mu.Lock()
	s.looks = append(s.looks, script)
	answer, how, stderr := DisksAnswer(s.disks, script), s.look, s.stderr
	s.mu.Unlock()
	if stderr != "" {
		_, _ = io.WriteString(ch.Stderr(), stderr)
	}
	switch how {
	case LookHangs:
		last := strings.LastIndexByte(strings.TrimSuffix(answer, "\n"), '\n')
		_, _ = io.WriteString(ch, answer[:last+1])
		for range reqs {
		}
	case LookCut:
		_, _ = io.WriteString(ch, answer[:len(answer)/2])
		hangUp()
	default:
		_, _ = io.WriteString(ch, answer)
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
	}
}
