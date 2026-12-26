// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"time"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inprocess"
)

// withdrawal is a write that takes a request off a host, or puts another one in its
// place. A database that lost its last changes, as a standby without them took its
// place, may have lost the record that the operation had begun: its server is off
// then, or an installer is at work there, and the host says that the request waits.
// Only the request tells the host controller to look at the server (lost.go in
// internal/controller), which comes after 90 seconds at the earliest. So it does not
// go before that. Once the host has a record of its own of the operation, that is
// enough, and nothing keeps the request.
type withdrawal struct{ request *v1alpha1.OperationRequest }

// withdraws is ctx for such a write, for which the caller says what it takes away.
func withdraws(ctx context.Context) (context.Context, *withdrawal) {
	w := &withdrawal{}
	return inprocess.UnlessLost(ctx, func(lostAt time.Time) bool { return w.request != nil && w.request.MayHaveBegun(lostAt) }), w
}

// from notes the request of h, as it is before the write, where h has no record of its
// operation.
func (w *withdrawal) from(h *v1alpha1.MeshiHost) {
	w.request = operationRequest(h)
	if last := h.Status.LastOperation; w.request != nil && last != nil && last.ID == w.request.ID {
		w.request = nil
	}
}

// refusal answers a write that the store refused for it (inprocess.IsLost).
func (w *withdrawal) refusal(host string) error {
	return errConflict("%s: the database lost its last changes, and the %s may have begun before that: meshi finds out how the server is, so wait for that, and try again if there is still a reason to",
		host, w.request.Action)
}
