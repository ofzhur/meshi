// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

// SameISP says whether a host of another account may have a server of acct's ISP: its
// account's type is the same, or nobody knows it.
func SameISP(h *MeshiHost, acct *MeshiAccount) bool {
	t := h.Status.Provider.Type
	return t == "" || t == acct.Spec.Type
}

// SameServer says whether other is the server of h, a host of acct, once more: another
// account, in any namespace, lists the same server of the same ISP.
func SameServer(h *MeshiHost, acct *MeshiAccount, other *MeshiHost) bool {
	if other.Namespace == h.Namespace && other.Spec.AccountRef.Name == h.Spec.AccountRef.Name {
		return false
	}
	return other.Spec.ServerID == h.Spec.ServerID && SameISP(other, acct)
}
