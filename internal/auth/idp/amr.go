// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package idp

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
)

// CheckMFA sets id.MFA from the identity's amr and acr, and checks p's
// requireMFA and requireACR, each as a check; it returns the first that
// fails, with code mfa_required.
//
// amr shows MFA by authz.AMRShowsMFA (RFC 8176: mfa, or two factors of
// different types). An acr counts as MFA when requireACR names it: the
// administrator says which of the provider's levels ask for more than a
// password.
func CheckMFA(p *config.ResolvedProvider, id *Identity) *Error {
	amrMFA := authz.AMRShowsMFA(id.AMR)
	acrOK := id.ACR != "" && slices.Contains(p.RequireACR, id.ACR)
	id.MFA = amrMFA || acrOK

	var first *Error
	if p.RequireMFA {
		if amrMFA {
			id.Pass("amr", fmt.Sprintf("amr %s shows MFA", amrText(id.AMR)))
		} else {
			first = id.Fail(authz.SignInMFARequired, "amr", fmt.Sprintf("amr %s does not show MFA (mfa, or two factors of different kinds)", amrText(id.AMR)))
		}
	}
	if len(p.RequireACR) > 0 {
		switch {
		case acrOK:
			id.Pass("acr", fmt.Sprintf("acr %s in requireACR", Clip(Printable(id.ACR), 64)))
		case id.ACR == "":
			e := id.Fail(authz.SignInMFARequired, "acr", fmt.Sprintf("the provider sent no acr; requireACR is %s", List(p.RequireACR)))
			if first == nil {
				first = e
			}
		default:
			e := id.Fail(authz.SignInMFARequired, "acr", fmt.Sprintf("acr %s is not in requireACR %s", Clip(Printable(id.ACR), 64), List(p.RequireACR)))
			if first == nil {
				first = e
			}
		}
	}
	return first
}

// amrText writes amr for a check's detail.
func amrText(amr []string) string {
	if len(amr) == 0 {
		return "(none)"
	}
	vs := make([]string, 0, min(len(amr), listDetail))
	for _, v := range amr[:min(len(amr), listDetail)] {
		vs = append(vs, Clip(Printable(v), 32))
	}
	s := "[" + strings.Join(vs, ", ")
	if len(amr) > listDetail {
		s += fmt.Sprintf(" and %d more", len(amr)-listDetail)
	}
	return s + "]"
}
