// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspecttest

import (
	"bufio"
	"io"
	"strings"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
)

// AcquireCloudRescue (by hand) is AcquireCloudVM as a system that runs from
// memory answers it: a server that its ISP handed over in the rescue system.
var AcquireCloudRescue = InMemory(AcquireCloudVM)

// AcquireCloudDisk (by hand) is AcquireCloudVM with the answer of a system
// that runs from its disk.
var AcquireCloudDisk = OnDisk(AcquireCloudVM)

// AcquireCloudUnsure (by hand) is AcquireCloudVM with the answer of a system
// that cannot tell what it runs from, as a rescue system where somebody mounted
// a disk.
var AcquireCloudUnsure = rootAnswer(AcquireCloudVM, "unsure")

// InMemory is a recording as a system that runs from memory answers it.
func InMemory(recording string) string { return rootAnswer(recording, "memory") }

// OnDisk is a recording as a system that runs from its disk answers it.
func OnDisk(recording string) string { return rootAnswer(recording, "disk") }

// rootAnswer is a recording from before the script's section root, with that
// section and its answer.
func rootAnswer(recording, answer string) string {
	const after = "==== meshi-inspect: net ====\n"
	return strings.Replace(recording, after, "==== meshi-inspect: root ====\n"+answer+"\n\n"+after, 1)
}

// rescueSystem is how ump's script names a rescue system that it takes for the
// server's own: it is the system that runs, and its root is on none of the disks.
const rescueSystem = "system\t-\tid=debian\tversion_id=13\tname=Debian\thost=rescue\n"

// LookInMemory has an installtest.Machine answer a look at the disks (LookCommand)
// in a rescue system as ump's script does there: one that takes that system for the
// server's own, as an inspection does, names it (rescueSystem), and the Machine
// leaves that out.
func LookInMemory(c *installtest.Command) {
	in := bufio.NewReader(c.Stdin)
	first, _ := in.ReadString('\n')
	c.Line, c.Stdin = disks.Command, io.MultiReader(strings.NewReader(first), in)
	if m := scriptMarker.FindStringSubmatch(first); m != nil && strings.Contains(first, "mode="+disks.FromRunning+";") {
		c.Stdout = namesRescue{c.Stdout, m[1] + " systems\n"}
	}
}

// namesRescue puts rescueSystem into an answer, which the Machine writes at once.
type namesRescue struct {
	io.Writer
	section string
}

func (w namesRescue) Write(answer []byte) (int, error) {
	_, err := io.WriteString(w.Writer, strings.Replace(string(answer), w.section, w.section+rescueSystem, 1))
	return len(answer), err
}
