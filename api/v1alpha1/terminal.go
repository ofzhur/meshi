// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"slices"
	"strings"
)

// AnnotationTerminalLogin on a MeshiHost is the login to its server that an
// administrator looked at before a terminal used it: "root 22 SHA256:...", the
// user, the port and the SHA256 fingerprint of the host key. While the host's
// login is that one, nobody is asked again whether the key is the server's. Only
// a terminal that logged in writes it.
const AnnotationTerminalLogin = Domain + "/terminal-login"

// HistoryTerminal: a person opened a terminal; By is who, Message the user it
// logged in as. When it ended is in the audit log.
const HistoryTerminal = "Terminal"

// MaxTerminalHistory is how many entries of status.history may be terminals, so
// that they do not push out what else happened to the server.
const MaxTerminalHistory = 20

// AppendTerminal adds a HistoryTerminal entry to a host's status.history, and
// drops the oldest ones beyond MaxTerminalHistory.
func AppendTerminal(h *MeshiHost, e HistoryEntry) {
	e.Type = HistoryTerminal
	more := 1 - MaxTerminalHistory
	for i := range h.Status.History {
		if h.Status.History[i].Type == HistoryTerminal {
			more++
		}
	}
	if more > 0 {
		h.Status.History = slices.DeleteFunc(slices.Clone(h.Status.History), func(e HistoryEntry) bool {
			if e.Type != HistoryTerminal || more <= 0 {
				return false
			}
			more--
			return true
		})
	}
	AppendHistory(h, e)
}

// RunsWithoutSSH says whether a host's server runs a system that takes no SSH,
// as far as meshi knows: it installed that system itself. A login of the host's
// own says that something else runs there by now, and a server that may be in a
// rescue system may run that, which has SSH.
func RunsWithoutSSH(h *MeshiHost) bool {
	in := LatestInstall(h)
	return in != nil && in.State == InstallSucceeded && h.Spec.Login == nil && !MayBeInRescue(h) && withoutSSH(in.System)
}

// withoutSSH says whether a system, as status.installs names it, has no SSH
// server. It is the one list of them.
func withoutSSH(system string) bool {
	name, _, _ := strings.Cut(system, " ")
	return name == "Talos"
}
