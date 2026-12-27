// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package leader

import "time"

// instant is a moment on the two clocks of a machine. The monotonic one cannot
// be set, but on many systems it stands still while the machine is suspended.
// The wall clock goes on meanwhile, but somebody may set it back.
type instant struct {
	monotonic time.Duration
	wall      time.Time
}

// started is where the monotonic clock of instant begins.
var started = time.Now()

func now() instant {
	t := time.Now()
	return instant{monotonic: t.Sub(started), wall: t.Round(0)} // Round takes the monotonic time out
}

// since is the time from before to i, by the clock that says more. Who ends too
// early only starts again.
func (i instant) since(before instant) time.Duration {
	return max(i.monotonic-before.monotonic, i.wall.Sub(before.wall))
}
