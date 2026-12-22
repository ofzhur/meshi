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

// DisksEmptyRunning (by hand) is DisksEmpty as a system that runs from
// memory answers it, not a rescue system that meshi started: a server
// with nothing on its disks for the looks of inspect and acquire.
var DisksEmptyRunning = strings.Replace(DisksEmpty, "mode\trescue\n", "mode\trunning\n", 1)

// DisksDataMail (by hand) is DisksData after someone made a sixth volume,
// "mail", of 40 GB in the volume group "data", and filled it: what a look
// finds that a decision made from DisksData does not cover.
var DisksDataMail = strings.NewReplacer(
	disksMarker+" mounts\n", "dev\tdm-5\tdev=253:5\tsize=78125000\tslaves=sda\tvirtual=1\tdm=data-mail\tdmuuid=LVM-qym5BrzkiCQQor1NDYt524MmT7xjSSyXmA1lVolume4NewAbcdEfghIjklMn0pQr\trotational=1\n"+disksMarker+" mounts\n",
	disksMarker+" volumes\n", "sig\tdm-5\tstatus=0\ttype=ext4\tuuid=3e1d0a4f-1a2b-4c3d-8e4f-5a6b7c8d9e0f\tlabel=mail\n"+disksMarker+" volumes\n",
	"ran\tlvs\t0\n", "lv\tqym5Br-zkiC-QQor-1NDY-t524-MmT7-xjSSyX\tmA1lVo-lume-4New-Abcd-Efgh-Ijkl-Mn0pQr\t40000000000\tlinear\t\t\tmail\t\t/dev/sda(405315)\nran\tlvs\t0\n",
	disksMarker+" systems\n", "super\tdm-5\tblocks=9765625\tfree=0\tblock=4096\tmeta=156000000\twritten=Thu\\040Dec\\04017\\04009:30:00\\0402026\n"+disksMarker+" systems\n",
).Replace(DisksData)

// biosBoot is the type of the partition that GRUB lies in on a disk with a
// GPT where the server starts with BIOS.
const biosBoot = "21686148-6449-6e6f-744e-656564454649"

// DisksKeep (by hand) is DisksData as a server whose system can be replaced
// while its data stays: it starts with BIOS and has room for the boot
// loader on both SSDs. Its fstab and crypttab name the encrypted volume as
// well, whose passphrase somebody types, and 96 MB in /srv lie on the root.
var DisksKeep = strings.NewReplacer(
	"firmware\tuefi\n", "firmware\tbios\n",
	"dev\tmd0\t", "dev\tnvme0n1p3\tdev=259:6\tsize=2014\tparent=nvme0n1\tpart=3\tstart=34\n"+
		"dev\tnvme1n1p3\tdev=259:7\tsize=2014\tparent=nvme1n1\tpart=3\tstart=34\ndev\tmd0\t",
	"sig\tmd0\t", "sig\tnvme0n1p3\tstatus=2\tscheme=gpt\tparttype="+biosBoot+"\tpart=0b5a7f3e-51c4-4c0a-8d37-6a3f1c2e9b01\n"+
		"sig\tnvme1n1p3\tstatus=2\tscheme=gpt\tparttype="+biosBoot+"\tpart=0b5a7f3e-51c4-4c0a-8d37-6a3f1c2e9b02\nsig\tmd0\t",
	disksMarker+" samples\n", "fstab\t/dev/mapper/vault\t/srv/vault\text4\tdefaults,nofail\n"+
		"crypt\tvault\tUUID=efb08dc6-5317-46c8-94d6-0d086b61214f\t\t\n"+disksMarker+" samples\n",
	"folder\t/srv\t8\n", "folder\t/srv\t94208\n",
).Replace(DisksData)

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
