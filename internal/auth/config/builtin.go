// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package config

import "errors"

// FirstAdministrator is the name of the first administrator in the settings
// that meshi has built in.
const FirstAdministrator = "admin"

// BuiltIn are the settings of a meshi in which people sign in with a password,
// and which has no auth.yaml: local users, and the first administrator that
// meshi makes. publicURL is http on this machine. secondFactor asks everybody
// for the code of an app. Without it, a password is longer: it is all that
// there is.
func BuiltIn(publicURL string, secondFactor bool) (*Config, error) {
	f := &AuthConfig{APIVersion: APIVersion, Kind: Kind, PublicURL: publicURL, Local: LocalConfig{
		Enabled:   true,
		Bootstrap: BootstrapConfig{Username: FirstAdministrator},
		MFA:       MFAPolicy{Required: boolPtr(secondFactor)},
	}}
	applyDefaults(f, nil)
	if !secondFactor {
		f.Local.Password.MinLength = FloorMinLengthNoMFA
	}
	if errs := validate(f); len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return &Config{File: *f, BelowFloor: belowFloor(f), BuiltIn: true}, nil
}
