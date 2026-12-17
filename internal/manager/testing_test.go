// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/auth/local/password"
)

// TestWithTesting: the test settings reach the fields New reads, and
// the flags' options are left as they were.
func TestWithTesting(t *testing.T) {
	hash := password.Options{Argon2: &password.Argon2Params{Memory: 8, Time: 1, Threads: 1}}
	base := DefaultOptions()
	base.SystemNamespace = "meshi-system"
	dial := func(context.Context, string, string) (net.Conn, error) { return nil, nil }
	o := base.WithTesting(Testing{SkipNameValidation: true, AuthConfigInterval: 100 * time.Millisecond, PasswordHash: hash, Dial: dial})
	if o.dial == nil || !o.skipNameValidation || o.authConfigInterval != 100*time.Millisecond || !reflect.DeepEqual(o.passwordHash, hash) {
		t.Errorf("WithTesting: skip %v, interval %s, hash %+v, dial %v", o.skipNameValidation, o.authConfigInterval, o.passwordHash, o.dial != nil)
	}
	o.skipNameValidation, o.authConfigInterval, o.passwordHash, o.dial = false, 0, password.Options{}, nil
	if !reflect.DeepEqual(o, base) {
		t.Errorf("WithTesting changed other options:\n got %+v\nwant %+v", o, base)
	}
	if base.skipNameValidation || base.authConfigInterval != 0 {
		t.Error("WithTesting changed the options it was called on")
	}
	if z := DefaultOptions().WithTesting(Testing{}); !reflect.DeepEqual(z, DefaultOptions()) {
		t.Errorf("zero settings: %+v", z)
	}
}
