// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package playserver

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"

	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// TestAnswer: a server answers meshi's scripts, in the rescue system with what
// that one says, and leaves ump's own to what plays them. An erase is run with the
// same command as an inspection.
func TestAnswer(t *testing.T) {
	s := Server{Facts: inspecttest.AcquireCloudDisk, Rescue: inspecttest.AcquireCloudRescue}
	erase := "# ump-erase 1\nop='status'\n"
	for _, tc := range []struct {
		name, system, line, script string
		// handled and says are the answer; an empty line is the one that was asked.
		handled     bool
		says, line2 string
	}{
		{name: "its own system", system: installtest.SystemRunning, line: inspect.Command, script: "facts", handled: true, says: s.Facts},
		{name: "the rescue system", system: installtest.SystemRescue, line: inspect.AcquireCommand, script: "facts", handled: true, says: s.Rescue},
		{name: "who uses the disks", system: installtest.SystemRunning, line: inspect.DiskUseCommand, handled: true, says: inspecttest.DiskUseAnswer()},
		{name: "the age", system: installtest.SystemRunning, line: inspect.AgeCommand, script: "age", handled: true},
		{name: "a look at the disks", system: installtest.SystemRunning, line: inspect.LookCommand, line2: disks.Command},
		{name: "an erase", system: installtest.SystemRescue, line: inspect.Command, script: erase},
		{name: "something else", system: installtest.SystemRescue, line: "reboot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := &bytes.Buffer{}
			c := &installtest.Command{System: tc.system, Line: tc.line, Stdin: strings.NewReader(tc.script), Stdout: out}
			status, handled := s.Answer(c)
			if status != 0 || handled != tc.handled || out.String() != tc.says {
				t.Errorf("status %d, handled %t, %d bytes", status, handled, out.Len())
			}
			if want := tc.line2; want != "" && c.Line != want || want == "" && c.Line != tc.line {
				t.Errorf("the command is %q now", c.Line)
			}
			if rest, err := io.ReadAll(c.Stdin); !handled && (err != nil || string(rest) != tc.script) {
				t.Errorf("what was not answered has %q left of its script, %v", rest, err)
			}
		})
	}
}
