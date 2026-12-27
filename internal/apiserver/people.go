// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"net/http"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
)

// PeopleSetup says to whoever is here with the shared admin token, which has no
// name and no second factor, how people get accounts of their own on this
// meshi. It names what to change and never how things are: whoever holds the
// token may not read the settings of the sign-in.
type PeopleSetup struct {
	// How is one of the People constants.
	How string `json:"how"`
	// Container says with PeopleByFlag that meshi runs in a container of its
	// image, so the flag goes to the container's command.
	Container bool `json:"container,omitempty"`
	// Replaces is the flag whose place the one of PeopleByFlag takes; empty
	// when it is a further one.
	Replaces string `json:"replaces,omitempty"`
	// OwnNamespace says with PeopleByChart that new ISP accounts go to meshi's
	// own namespace. The chart refuses people there: it holds their users,
	// sessions and Secrets.
	OwnNamespace bool `json:"ownNamespace,omitempty"`
}

// The values of PeopleSetup.How.
const (
	// PeopleHere: people have accounts here. The token is for scripts.
	PeopleHere = "accounts"
	// PeopleByFlag: --sign-in=two-factor.
	PeopleByFlag = "flag"
	// PeopleOverHTTPS: over http people sign in at 127.0.0.1 and a port that
	// stays the same only, and this meshi is not there, or the request is not.
	// It takes HTTPS and an auth.yaml.
	PeopleOverHTTPS = "https"
	// PeopleInFile: in the auth.yaml that --auth-config names, which does not
	// say it, or which meshi could not use.
	PeopleInFile = "file"
	// PeopleByChart: the Helm chart's api.auth.signIn. It lets people sign in at
	// an https:// address that the chart knows, or through a port-forward. meshi
	// does not see whether the request came over https, so the page says what
	// more its own address takes.
	PeopleByChart = "chart"
)

// peopleSetup is what a request of p gets: nil for everybody but the shared
// admin token, and when there is nothing to say.
func (s *Server) peopleSetup(r *http.Request, p *authz.Principal, site *siteConfig) *PeopleSetup {
	if p == nil || p.Kind != authz.KindToken || p.TokenRole != authz.RoleAdmin {
		return nil
	}
	out := s.opts.People
	switch c := site.config; {
	case site.publicURL != "" && len(s.opts.AuthRoutes) > 0 && (c.File.Local.Enabled || len(c.Providers) > 0):
		out = PeopleSetup{How: PeopleHere}
	case out.How == "":
		return nil
	case out.How == PeopleByFlag && config.LoopbackNames("http://"+r.Host) == nil:
		// The flag lets people sign in at the names of meshi's own machine
		// only. Whoever is here at another one would find no way in.
		out = PeopleSetup{How: PeopleOverHTTPS}
	}
	return &out
}
