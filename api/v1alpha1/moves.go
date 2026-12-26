// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"cmp"
	"slices"
	"time"
)

// This file holds what the queue of the moves is (docs/design.md, "The queue
// of the moves"): an acquire-rescue restarts a server into the ISP's rescue
// system, and an account's start one after the other. The host controller
// works the queue, and the API says where in it a host is.

// MaxMovesAtOnce is how many acquire-rescues of one account's hosts run at a
// time, those included that clean up, unless they only watch a server that did
// not shut down. MaxOwnMovesAtOnce is how many of them may be moves that meshi
// asked for by itself (IsOwnMove): back, or of new servers.
const (
	MaxMovesAtOnce    = 3
	MaxOwnMovesAtOnce = 1
)

// The requests of a Hetzner Robot account in an hour. (A Hetzner Cloud
// project has 3600, which the moves do not come near.)
const (
	// RobotRequestsAnHour is what Robot allows.
	RobotRequestsAnHour = 200
	// robotReserve is what the moves leave for power actions, installs and
	// whatever goes wrong.
	robotReserve = 40
	// RequestsAMove is what a move is taken to need: the keys, the server's power,
	// the rescue system's state, arming it, the shutdown, the start, and the reset
	// back or disarming it take up to 16, and a server that is slow to go down has
	// more looks at its power. The few that need more yet are what the reserve is
	// for as well.
	RequestsAMove = 20
	// slowMove is what a move takes whose server is slow to go down, or answers
	// nothing in the rescue system either, and the two requests of somebody who
	// switches that server on. Where the syncs leave less of an hour, no move
	// starts: meshi would shut the server down, and Robot would refuse its start.
	slowMove = 30
)

// MovesAnHour says how many acquire-rescues an account may start in an hour,
// so that its ISP does not refuse other requests, and how many requests its
// syncs take in that time: one for each server and one for the list, and one
// more where a sync keeps the account's key at the ISP. interval is how often
// it syncs. None may where the syncs leave less than a slow one takes (slowMove).
// Without a limit (Hetzner Cloud) both are 0, and syncRequests only there.
func MovesAnHour(a *MeshiAccount, interval time.Duration) (moves, syncRequests int) {
	if a.Spec.Type != ProviderHetznerRobot || interval <= 0 {
		return 0, 0
	}
	syncs := int((time.Hour + interval - 1) / interval)
	each := int(a.Status.Hosts) + 1
	if in := a.Spec.Inspection; in != nil && in.RegisterKey {
		each++
	}
	syncRequests = syncs * each
	if RobotRequestsAnHour-syncRequests < slowMove {
		return 0, syncRequests
	}
	return max(1, (RobotRequestsAnHour-robotReserve-syncRequests)/RequestsAMove), syncRequests
}

// MoveAsked is the acquire-rescue that is asked for on a host and has not
// started; nil without one.
func MoveAsked(h *MeshiHost) *OperationRequest {
	value := h.Annotations[AnnotationOperation]
	if value == "" {
		return nil
	}
	req, err := ParseOperationRequest(value)
	if err != nil || req.Action != ActionAcquireRescue {
		return nil
	}
	if op := h.Status.LastOperation; op != nil && op.ID == req.ID && op.State != OperationPending {
		return nil // it runs, or ended
	}
	return req
}

// Moving says whether an acquire-rescue is under way on a host, one that
// cleans up included.
func Moving(h *MeshiHost) bool {
	return StepsActive(h) && h.Status.LastOperation.Action == ActionAcquireRescue
}

// WaitsForMove says whether an acquire-rescue of a host waits for its turn:
// it is asked for, and the host has no other operation under way.
func WaitsForMove(h *MeshiHost) bool {
	return MoveAsked(h) != nil && !StepsActive(h) && h.Spec.Archive == nil && h.DeletionTimestamp.IsZero()
}

// MoveRank is where a move stands in the line of its account: those that people
// asked for before the moves back, and those before the moves of new servers.
type MoveRank int

const (
	MoveOfPerson MoveRank = iota
	MoveBack
	MoveOfNewServer
)

// RankOf is the rank of a move, by its request.
func RankOf(req *OperationRequest) MoveRank {
	switch {
	case !IsOwnMove(req.Action, req.RequestedBy):
		return MoveOfPerson
	case req.Reason == ReasonNewServer:
		return MoveOfNewServer
	}
	return MoveBack
}

// MovesInLine are the hosts of an account whose acquire-rescue waits for its
// turn, the next one first: by their rank (MoveRank), in the order in which they were
// asked for, and by name where that is the same. hosts may have those of other
// accounts.
func MovesInLine(hosts []MeshiHost, namespace, account string) []*MeshiHost {
	type move struct {
		host *MeshiHost
		at   time.Time
		rank MoveRank
	}
	var line []move
	for i := range hosts {
		h := &hosts[i]
		if h.Namespace == namespace && h.Spec.AccountRef.Name == account && WaitsForMove(h) {
			req := MoveAsked(h)
			line = append(line, move{host: h, at: req.RequestedAt, rank: RankOf(req)})
		}
	}
	slices.SortFunc(line, func(a, b move) int {
		if a.rank != b.rank {
			return cmp.Compare(a.rank, b.rank)
		}
		// a request that does not say when goes last
		if a.at.IsZero() != b.at.IsZero() {
			if a.at.IsZero() {
				return 1
			}
			return -1
		}
		return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.host.Name, b.host.Name))
	})
	out := make([]*MeshiHost, 0, len(line))
	for _, m := range line {
		out = append(out, m.host)
	}
	return out
}
