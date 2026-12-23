// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"net"
	"time"

	"github.com/ofzhur/meshi/internal/auth/local/password"
)

// Testing are settings for programs that run meshi's manager in their own
// process: tests of other packages, as internal/authtest runs several
// replicas against one envtest, and hack/devserver, whose fake servers are
// behind its Dial. meshi's flags never set them, and cmd/meshi leaves them
// at their zero values.
type Testing struct {
	// SkipNameValidation lets several managers run in one process:
	// controller-runtime allows each controller name once per process.
	SkipNameValidation bool
	// AuthConfigInterval is how often auth.yaml is read again; zero is
	// every 10 seconds.
	AuthConfigInterval time.Duration
	// PasswordHash are the parameters of local users' password hashes;
	// the zero value is the default (Argon2id, m=19456 KiB, t=2, p=1).
	PasswordHash password.Options
	// Dial opens the connections to the servers: the host controller's
	// logins, and the API's reading of a host key. nil is a net.Dialer.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// WithTesting returns o with the settings of t.
func (o Options) WithTesting(t Testing) Options {
	o.skipNameValidation = t.SkipNameValidation
	o.authConfigInterval = t.AuthConfigInterval
	o.passwordHash = t.PasswordHash
	o.dial = t.Dial
	return o
}
