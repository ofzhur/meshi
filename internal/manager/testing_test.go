// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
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
	o := base.WithTesting(Testing{SkipNameValidation: true, AuthConfigInterval: 100 * time.Millisecond, PasswordHash: hash})
	if !o.skipNameValidation || o.authConfigInterval != 100*time.Millisecond || !reflect.DeepEqual(o.passwordHash, hash) {
		t.Errorf("WithTesting: skip %v, interval %s, hash %+v", o.skipNameValidation, o.authConfigInterval, o.passwordHash)
	}
	o.skipNameValidation, o.authConfigInterval, o.passwordHash = false, 0, password.Options{}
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
