// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"net/http"

	"github.com/ofzhur/meshi/internal/auth/config"
)

// SignInSettings says what stands against a password or a session that is
// stolen, for each way to sign in (GET /api/v1/auth/settings). It is for
// whoever may read who has access, and for nobody else: it says where a second
// factor is missing.
type SignInSettings struct {
	// CodeValidForMinutes is sessions.codeValidFor: how long a proof of the
	// second factor holds.
	CodeValidForMinutes int `json:"codeValidForMinutes"`
	// UnaskedRefused says that whoever cannot prove their second factor again
	// cannot change who may sign in either (accessProof). Else an open session
	// of theirs is enough for that.
	UnaskedRefused bool `json:"unaskedRefused"`
	// Ways are the ways to sign in that are on: local users, the identity
	// providers in auth.yaml's order, and the shared tokens.
	Ways []SignInWay `json:"ways"`
	// Terminal are the settings of the terminals on hosts.
	Terminal TerminalSettings `json:"terminal"`
}

// TerminalSettings are terminal.enabled, maxDuration and idleTimeout of
// auth.yaml, the durations as "1h" and "15m".
type TerminalSettings struct {
	Enabled     bool   `json:"enabled"`
	MaxDuration string `json:"maxDuration"`
	IdleTimeout string `json:"idleTimeout"`
}

// The kinds of SignInWay.
const (
	WayLocal    = "local"
	WayProvider = "provider"
	WayToken    = "token"
)

// What stands beside the first factor of a SignInWay.
const (
	// SecondFactorRequired: nobody signs in without one.
	SecondFactorRequired = "required"
	// SecondFactorOptional: whoever has one uses it. With a provider, meshi
	// sees it when the provider tells, and takes a sign-in without one.
	SecondFactorOptional = "optional"
	// SecondFactorUnseen: the provider does not tell, so it is its matter.
	SecondFactorUnseen = "unseen"
	// SecondFactorNone: there is none.
	SecondFactorNone = "none"
)

// Where the second factor of local users is turned off.
const (
	// OffByFlag: --sign-in=password.
	OffByFlag = "flag"
	// OffInFile: local.mfa.required: false in auth.yaml, which the Helm chart
	// writes for api.auth.signIn: password too. meshi cannot tell who did.
	OffInFile = "file"
)

// SignInWay is one way to sign in.
type SignInWay struct {
	// Kind is local, provider or token.
	Kind string `json:"kind"`
	// Provider and DisplayName are a provider's ID and name.
	Provider    string `json:"provider,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
	// SecondFactor is required, optional, unseen or none.
	SecondFactor string `json:"secondFactor"`
	// TurnedOff says where the second factor of local users is off: flag or
	// file.
	TurnedOff string `json:"turnedOff,omitempty"`
	// MaxAuthAge is how old a sign-in at the provider may be, as "12h"; empty
	// for any age.
	MaxAuthAge string `json:"maxAuthAge,omitempty"`
	// AnswersUnasked says that maxAuthAge is longer than codeValidFor: when
	// meshi asks again, the provider may answer from an earlier sign-in.
	AnswersUnasked bool `json:"answersUnasked,omitempty"`
	// AskedAgain is how people prove their second factor again before they
	// change who may sign in: code or sign_in; empty when nobody here can.
	AskedAgain string `json:"askedAgain,omitempty"`
	// NotAsked is why people are not asked: all of them without AskedAgain,
	// else those of whom it is true.
	NotAsked string `json:"notAsked,omitempty"`
}

// handleSettings answers GET /api/v1/auth/settings.
func (s *Service) handleSettings(w http.ResponseWriter, r *http.Request) error {
	c := s.config()
	out := SignInSettings{
		CodeValidForMinutes: codeMinutes(c),
		UnaskedRefused:      s.terminals(),
		Ways:                []SignInWay{},
		Terminal: TerminalSettings{
			Enabled:     c.TerminalsEnabled(),
			MaxDuration: durationText(c.File.Terminal.MaxDuration.Duration),
			IdleTimeout: durationText(c.File.Terminal.IdleTimeout.Duration),
		},
	}
	if c.File.Local.Enabled {
		out.Ways = append(out.Ways, localWay(c))
	}
	for i := range c.Providers {
		out.Ways = append(out.Ways, s.providerWay(c, &c.Providers[i]))
	}
	if s.anyToken(r.Context()) {
		out.Ways = append(out.Ways, SignInWay{Kind: WayToken, SecondFactor: SecondFactorNone, NotAsked: FactorSharedToken})
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// localWay is the way of local users.
func localWay(c *config.Config) SignInWay {
	way := SignInWay{Kind: WayLocal, SecondFactor: SecondFactorRequired, AskedAgain: FactorByCode}
	if !c.MFARequired() {
		way.SecondFactor, way.NotAsked, way.TurnedOff = SecondFactorOptional, FactorNoApp, OffInFile
		if c.BuiltIn {
			way.TurnedOff = OffByFlag
		}
	}
	return way
}

// providerWay is the way of rp's people.
func (s *Service) providerWay(c *config.Config, rp *config.ResolvedProvider) SignInWay {
	way := SignInWay{Kind: WayProvider, Provider: rp.ID, DisplayName: rp.DisplayName, SecondFactor: SecondFactorOptional}
	if rp.MaxAuthAge > 0 {
		way.MaxAuthAge, way.AnswersUnasked = durationText(rp.MaxAuthAge), c.AnswersUnasked(rp)
	}
	way.AskedAgain, way.NotAsked = s.providerFactor(c, rp)
	switch {
	case way.NotAsked == FactorProvider:
		way.SecondFactor = SecondFactorUnseen
	case rp.RequireMFA || len(rp.RequireACR) > 0:
		way.SecondFactor = SecondFactorRequired
	case way.AskedAgain != "":
		way.NotAsked = FactorNotShown
	}
	return way
}
