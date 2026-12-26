// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspecttest

import (
	"encoding/base64"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// AgeCommand is the command that asks a system how old it is
// (inspect.AgeCommand, which this package cannot import).
const AgeCommand = "sh -s -- age"

// Age is what a system answers when meshi asks it how old it is.
type Age struct {
	// Made is when it was made: its files of the first start are from then.
	Made time.Time
	// MachineID is when its /etc/machine-id was made; zero: as it was.
	MachineID time.Time
	// Started is when it was started last; zero: as it was made.
	Started time.Time
	// ClockOff is how far its clock is ahead of the caller's.
	ClockOff time.Duration
	// Used are the signs of somebody who used it: login (at the console), history (of a
	// shell, written now), script. History is when one was written last that is there
	// besides; zero: there is none.
	Used    []string
	History time.Time
	// Log is what its log has of the logins over SSH; nil: only the one that asks.
	// LogFrom is when the log begins; zero: as the system was made. NoLog has it lack
	// the very login that asks, as one that knows of no login.
	Log     *SSHLog
	LogFrom time.Time
	NoLog   bool
	// Journals is when the place of the logs on its disks was made, and Journal when its
	// own folder in there was; zero: it does not say.
	Journals, Journal time.Time
	// Ports are the TCP ports that it has open, besides the one of SSH, and SSHPorts
	// the others that its SSH service listens on as well.
	Ports, SSHPorts []int
	// Ump says that ump installed it, and User that who asks is not root.
	Ump, User bool
	// Keys are its SSH host keys, where they are to be others than those that the
	// server shows.
	Keys []ssh.PublicKey
	// Silent has it answer nothing.
	Silent bool
}

// SSHLog is what the log of a system has of the logins over SSH. It is safe for
// concurrent use, and empty as it is.
type SSHLog struct {
	mu sync.Mutex
	// logins are when each came, and from which address and port.
	logins []string
	// asks is the last one of meshi's, and own how many it had.
	asks string
	own  int
}

// Login adds one of somebody else's, from an address and a port ("198.51.100.7 50122").
func (l *SSHLog) Login(at time.Time, from string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.logins = append(l.logins, fmt.Sprintf("%d.%06d %s", at.Unix(), len(l.logins), from))
}

// Meshi adds one of meshi's own: what asks next came with it.
func (l *SSHLog) Meshi(at time.Time) {
	l.mu.Lock()
	l.own++
	asks := fmt.Sprintf("192.0.2.250 %d", 40000+l.own)
	l.asks = asks
	l.mu.Unlock()
	l.Login(at, asks)
}

func (l *SSHLog) says() (logins []string, asks string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.logins), l.asks
}

// UsedForLong is a system that was made and used long before now: a Server answers
// so without a SetAge.
func UsedForLong(now time.Time) Age {
	return Age{Made: now.Add(-400 * 24 * time.Hour), Started: now.Add(-20 * 24 * time.Hour), Used: []string{"login", "history"}, Ports: []int{443}}
}

// RescueSystem is the rescue system of Hetzner Cloud (seen in December 2026) that a
// server started at that time. Its machine-id is of the day when the provider built the
// image, and so is the shell history that comes with it, which has examples. The host
// keys are made at each start, 3 seconds after its log begins, and its SSH service
// listens on port 222 as well.
func RescueSystem(started time.Time) Age {
	built := started.Add(-100 * 24 * time.Hour)
	return Age{Made: started.Add(5 * time.Second), MachineID: built, History: built, Started: started, LogFrom: started.Add(2 * time.Second), SSHPorts: []int{222}}
}

// Installed is a system that Hetzner's installer (installimage) put on the disks from the
// rescue system, as it does for a server that is ordered with a system at Hetzner Robot
// (seen in December 2026): the host keys and the machine-id are of that time, and its
// first start, with which its log begins, is some seconds or minutes later.
func Installed(made, started time.Time) Age {
	return Age{Made: made, Started: started, LogFrom: started.Add(5 * time.Second), Journals: made.Add(-3 * time.Second), Journal: started.Add(5 * time.Second)}
}

// Answer is what the question of inspect prints on it at now. keys are the host keys
// that the server shows.
func (a Age) Answer(now time.Time, keys ...ssh.PublicKey) string {
	if a.Silent {
		return ""
	}
	if a.Keys != nil {
		keys = a.Keys
	}
	started := a.Started
	if started.IsZero() {
		started = a.Made
	}
	now = now.Add(a.ClockOff)
	made := a.Made.Add(a.ClockOff).Unix()
	var b strings.Builder
	say := func(key string, value any) { fmt.Fprintf(&b, "%s=%v\n", key, value) }
	uid := 0
	if a.User {
		uid = 1000
	}
	say("uid", uid)
	if a.Ump {
		say("ump", "yes")
	}
	for _, key := range keys {
		say("key", made)
		say("key", made)
		say("pub", base64.StdEncoding.EncodeToString(key.Marshal()))
	}
	machine := a.MachineID
	if machine.IsZero() {
		machine = a.Made
	}
	say("machine", machine.Add(a.ClockOff).Unix())
	say("uptime", int64(now.Sub(started.Add(a.ClockOff)).Seconds()))
	for _, sign := range a.Used {
		if sign == "history" {
			say("history", now.Unix())
			continue
		}
		say("used", sign)
	}
	if !a.History.IsZero() {
		say("history", a.History.Add(a.ClockOff).Unix())
	}
	log, from := a.Log, a.LogFrom
	if log == nil {
		log = &SSHLog{}
		log.Meshi(now)
	}
	if from.IsZero() {
		from = a.Made
	}
	say("log", from.Add(a.ClockOff).Unix())
	if !a.Journals.IsZero() {
		say("journals", a.Journals.Add(a.ClockOff).Unix())
	}
	if !a.Journal.IsZero() {
		say("journal", a.Journal.Add(a.ClockOff).Unix())
	}
	logins, asks := log.says()
	if a.NoLog {
		logins = nil
	}
	for _, login := range logins {
		say("login", login)
	}
	say("asks", asks)
	for _, port := range append([]int{22}, a.SSHPorts...) {
		say("sshd", fmt.Sprintf("%04X", port))
	}
	for _, port := range a.Ports {
		say("port", fmt.Sprintf("%04X", port))
	}
	say("now", now.Unix())
	say("end", "yes")
	return b.String()
}

// SetAge changes what the server answers when it is asked how old its system is. A
// server starts with one that somebody has used for long.
func (s *Server) SetAge(a Age) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.age = &a
}

// Ages is how often the server was asked how old its system is. The questions are
// not among Commands and Stdins.
func (s *Server) Ages() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ages
}

// answerAge answers the question how old the system is.
func (s *Server) answerAge(ch ssh.Channel) {
	now := time.Now()
	s.mu.Lock()
	s.ages++
	age := UsedForLong(now)
	if s.age != nil {
		age = *s.age
	}
	if age.Log == nil {
		age.Log = &s.log
	}
	key := s.hostSigner.PublicKey()
	s.mu.Unlock()
	_, _ = io.WriteString(ch, age.Answer(now, key))
	_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
}
