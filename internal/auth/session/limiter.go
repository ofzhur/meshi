// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"time"

	"github.com/ofzhur/meshi/internal/auth/ratelimit"
)

// LiveReadsPerSecond is how many live reads of sessions and users a
// replica makes a second, at most, with bursts of as many: a forged
// cookie with a recent name costs one read, and no more than this many
// reach the API server. A check that needs a read past the limit is 503
// auth_unavailable.
const LiveReadsPerSecond = 20

// liveReads limits the live reads of one replica.
type liveReads struct {
	bucket *ratelimit.Bucket
}

func newLiveReads(now func() time.Time) *liveReads {
	return &liveReads{bucket: ratelimit.NewBucket(time.Second/LiveReadsPerSecond, LiveReadsPerSecond, 1, now)}
}

// allow takes one live read, and says whether there was one.
func (l *liveReads) allow() bool { return l.bucket.Allow("live").Allowed }

// MACWarningInterval is how often, at most, a replica logs the WARNING
// for session records that fail their MAC. Each such request is still
// recorded as session.mac_invalid; the line says how many it held back.
const MACWarningInterval = ratelimit.LogInterval
