// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package fakehetzner

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// PutKey adds a public key (an authorized_keys line) to the account's key
// management under a name, as a person does in Robot's web interface. Robot
// takes a name more than once, but a key only once.
func (r *Robot) PutKey(name, line string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	k, err := newRobotKey(name, line)
	if err != nil {
		return fmt.Errorf("fake robot: the key %s: %w", name, err)
	}
	if r.keyByFingerprint(k.Fingerprint) != nil {
		return fmt.Errorf("fake robot: the key %s is there already", k.Fingerprint)
	}
	r.keys = append(r.keys, k)
	return nil
}

// RemoveKey removes the account's key with an MD5 fingerprint, as a person
// does; false when there is none.
func (r *Robot) RemoveKey(fingerprint string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	before := len(r.keys)
	r.keys = slices.DeleteFunc(r.keys, func(k robotKey) bool { return strings.EqualFold(k.Fingerprint, fingerprint) })
	return len(r.keys) < before
}

// PutKey adds a public key to the project under a name, as a person does in
// the Cloud Console. Hetzner Cloud takes a name and a key once each.
func (c *Cloud) PutKey(name, line string) error {
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return fmt.Errorf("fake cloud: the key %s: %w", name, err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.addKey(name, pub, line, nil) {
		return fmt.Errorf("fake cloud: the name %s or its key is there already", name)
	}
	return nil
}

// RemoveKey removes the project's key with an MD5 fingerprint, as a person
// does; false when there is none.
func (c *Cloud) RemoveKey(fingerprint string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	before := len(c.keys)
	c.keys = slices.DeleteFunc(c.keys, func(k cloudKey) bool { return strings.EqualFold(k.Fingerprint, fingerprint) })
	return len(c.keys) < before
}

// addKey adds a key to the project; false when its name or the key itself is
// there already. The caller holds the fake's mutex.
func (c *Cloud) addKey(name string, pub ssh.PublicKey, line string, labels map[string]string) bool {
	fp := ssh.FingerprintLegacyMD5(pub)
	if slices.ContainsFunc(c.keys, func(k cloudKey) bool { return k.Name == name || k.Fingerprint == fp }) {
		return false
	}
	c.keys = append(c.keys, cloudKey{
		ID: c.nextKey, Name: name, Fingerprint: fp, PublicKey: strings.TrimSpace(line),
		Labels: copyLabels(labels), Created: c.now().UTC().Format(time.RFC3339),
	})
	c.nextKey++
	return true
}
