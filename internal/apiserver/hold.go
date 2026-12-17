// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"fmt"
	"time"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// checkHostOnlyAction refuses an action that changes only the host
// (v1alpha1.ActionInfo.HostOnly: hold and release) when the host cannot
// take it now. It reads no account: whether that is paused, or gone, does
// not matter. An archived host is refused before.
func (s *Server) checkHostOnlyAction(h *v1alpha1.MeshiHost, action string) error {
	now := s.now()
	if busy := underWay(h); busy != "" {
		return errConflict("an operation is under way on %s: cancel it or wait for it (%s)", v1alpha1.Title(h), busy)
	}
	switch action {
	case v1alpha1.ActionHold:
		if why := v1alpha1.HoldProblem(h, now); why != "" {
			return errConflict("%s", why)
		}
	case v1alpha1.ActionRelease:
		if !v1alpha1.IsHeld(h) {
			return errConflict("%s is not held%s", v1alpha1.Title(h), releasedText(h, now))
		}
	}
	return nil
}

// underWay names the operation that is requested of a host, waits, runs
// or cleans up, and who asked for it: "hold, asked for by bob"; "" for
// none.
func underWay(h *v1alpha1.MeshiHost) string {
	if v1alpha1.StepsActive(h) {
		op := h.Status.LastOperation
		return op.Action + ", asked for by " + v1alpha1.PersonText(op.RequestedBy)
	}
	v, ok := h.Annotations[v1alpha1.AnnotationOperation]
	if !ok {
		return ""
	}
	req, err := v1alpha1.ParseOperationRequest(v)
	if err != nil {
		return "a request that cannot be read"
	}
	return req.Action + ", asked for by " + v1alpha1.PersonText(req.RequestedBy)
}

// releasedText says who released a host last and when, from its history:
// of two people who release it at once, the second reads who was first.
// "" when the history knows no release.
func releasedText(h *v1alpha1.MeshiHost, now time.Time) string {
	for i := len(h.Status.History) - 1; i >= 0; i-- {
		e := &h.Status.History[i]
		if e.Type == v1alpha1.HistoryOperation && e.Action == v1alpha1.ActionRelease && e.State == string(v1alpha1.OperationSucceeded) {
			return fmt.Sprintf(": %s released it on %s", v1alpha1.PersonText(e.By), v1alpha1.DayText(e.Time.Time, now))
		}
	}
	return ""
}
