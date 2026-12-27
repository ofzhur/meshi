// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"strconv"
	"time"
)

// Sources of the floors (section 6.1): PCI DSS v4.0.1, and NIST SP
// 800-63B-4 where it asks for more. A setting at its floor is not a claim
// that an installation meets either.
const (
	sourceMFA         = "PCI DSS 8.4.1, 8.4.2"
	sourceMinLength   = "PCI DSS 8.3.6"
	sourceMinLengthSF = "NIST SP 800-63B-4" // a password that is the only factor
	sourceComposition = "PCI DSS 8.3.6"
	sourceHistory     = "PCI DSS 8.3.7"
	sourceMaxAge      = "PCI DSS 8.3.9"
	sourceLockout     = "PCI DSS 8.3.4"
	sourceInactive    = "PCI DSS 8.2.6"
	sourceIdle        = "PCI DSS 8.2.8"
)

// Floors of section 6.1: a value weaker than its floor is accepted, with a
// WARNING line, a listing in /api/v1/info and the metric
// meshi_auth_config_below_floor.
const (
	FloorMinLength       = 12               // with MFA required
	FloorMinLengthNoMFA  = 15               // without MFA
	FloorHistory         = 4                // earlier passwords
	FloorMaxAgeNoMFA     = 90 * day         // without MFA
	FloorLockoutAttempts = 10               // at most
	FloorLockoutDuration = 30 * time.Minute // at least
	FloorInactiveAfter   = 90 * day         // at most
	FloorIdleTimeout     = 15 * time.Minute // at most
)

// belowFloor lists the settings weaker than their floor. The policies of
// local users count only with local.enabled, those of sessions and users
// only with publicURL, and that of terminals only while they are on: settings
// meshi does not use warn of nothing.
func belowFloor(f *AuthConfig) []BelowFloor {
	var out []BelowFloor
	add := func(setting, value, floor, source string) {
		out = append(out, BelowFloor{Setting: setting, Value: value, Floor: floor, Source: source})
	}
	if f.Local.Enabled {
		l := f.Local
		mfa := l.MFA.Required == nil || *l.MFA.Required
		if !mfa {
			add("mfa.required", "false", "true", sourceMFA)
		}
		min, source := int32(FloorMinLength), sourceMinLength
		if !mfa {
			min, source = FloorMinLengthNoMFA, sourceMinLengthSF
		}
		if l.Password.MinLength < min {
			add("password.minLength", itoa(l.Password.MinLength), itoa(min), source)
		}
		if l.Password.Composition != CompositionLettersAndDigits {
			add("password.composition", l.Password.Composition, CompositionLettersAndDigits, sourceComposition)
		}
		if l.Password.History < FloorHistory {
			add("password.history", itoa(l.Password.History), itoa(FloorHistory), sourceHistory)
		}
		if age := l.Password.MaxAge.Duration; !mfa && (age == 0 || age > FloorMaxAgeNoMFA) {
			add("password.maxAge", formatDuration(age), formatDuration(FloorMaxAgeNoMFA), sourceMaxAge)
		}
		if l.Lockout.Attempts > FloorLockoutAttempts {
			add("lockout.attempts", itoa(l.Lockout.Attempts), itoa(FloorLockoutAttempts), sourceLockout)
		}
		if d := l.Lockout.Duration.Duration; d < FloorLockoutDuration {
			add("lockout.duration", formatDuration(d), formatDuration(FloorLockoutDuration), sourceLockout)
		}
	}
	if f.PublicURL != "" {
		if d := f.Users.InactiveAfter.Duration; d == 0 || d > FloorInactiveAfter {
			add("users.inactiveAfter", formatDuration(d), formatDuration(FloorInactiveAfter), sourceInactive)
		}
		if d := f.Sessions.IdleTimeout.Duration; d > FloorIdleTimeout {
			add("sessions.idleTimeout", formatDuration(d), formatDuration(FloorIdleTimeout), sourceIdle)
		}
		// a terminal that waits longer for a key keeps its session as long
		if d := f.Terminal.IdleTimeout.Duration; f.Terminal.Enabled && d > FloorIdleTimeout {
			add("terminal.idleTimeout", formatDuration(d), formatDuration(FloorIdleTimeout), sourceIdle)
		}
	}
	return out
}

func itoa(v int32) string { return strconv.FormatInt(int64(v), 10) }

// String renders the setting as the WARNING line names it:
// "lockout.attempts=20, floor 10 (PCI DSS 8.3.4)".
func (b BelowFloor) String() string {
	return fmt.Sprintf("%s=%s, floor %s (%s)", b.Setting, b.Value, b.Floor, b.Source)
}
