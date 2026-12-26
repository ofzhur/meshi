// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspecttest

import "strings"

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
