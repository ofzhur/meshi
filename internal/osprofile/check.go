// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package osprofile

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ofzhur/ump/pkg/profile"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// The reasons of a MeshiOSProfile's condition Valid.
const (
	// ReasonValid: ump takes the profile.
	ReasonValid = "Valid"
	// ReasonInvalid: ump does not; the message is ump's.
	ReasonInvalid = "Invalid"
	// ReasonStorageUnavailable: the profile names entries of the
	// storage, and they cannot be read: the storage does not answer, or
	// has them in a form this meshi's ump does not know.
	ReasonStorageUnavailable = "StorageUnavailable"
)

// maxMessage is how many characters of a message a Verdict keeps.
const maxMessage = 1024

// CheckName checks the name of a profile of your own: a DNS-1123
// subdomain, as every object's, that ump takes as a profile name.
func CheckName(name string) error {
	if msgs := validation.IsDNS1123Subdomain(name); len(msgs) > 0 {
		return fmt.Errorf("%q is not a DNS-1123 subdomain: %s", name, strings.Join(msgs, "; "))
	}
	if !profile.IsProfileName(name) {
		return fmt.Errorf("%q cannot name a profile: it is the name of one of ump's files of named entries (layouts, firewalls, networks, users, userdata)", name)
	}
	return nil
}

// Parse reads the profile NAME of your own from its YAML and checks what
// can be checked without the storage: meshi's limits (readProfile), its
// fields, its own name (none, or NAME), ump's Validate, the key
// references of its inline users, and, when it names no entry of the
// storage, everything ump's Resolve checks.
func Parse(name, yaml string) (*profile.Profile, error) {
	p, err := readProfile(yaml)
	if err != nil {
		return nil, err
	}
	if err := check(name, p); err != nil {
		return nil, err
	}
	return p, nil
}

// check is Parse's, of a profile that was read.
func check(name string, p *profile.Profile) error {
	if p.Name != "" && p.Name != name {
		return fmt.Errorf("name: %q is not the profile's name, %s; leave the name out", cut(p.Name, maxQuoted), name)
	}
	p.Name = name
	if err := validate(p); err != nil {
		return err
	}
	keys := KeyResolver(StandIn())
	for _, u := range p.Users {
		if u.User == nil {
			continue
		}
		for i, ref := range u.User.Keys {
			if _, err := keys(ref); err != nil {
				return fmt.Errorf("profile %s: user %s: %w", name, u.User.Name, refusedKey(i+1, ref, err))
			}
		}
	}
	if !namesEntries(p) {
		if _, err := (&profile.Sets{}).Resolve(p, keys); err != nil {
			return plain(err)
		}
	}
	return nil
}

// refusedKey is the error for the key reference number n of a user, which
// KeyResolver refuses with err. It quotes the reference only as far as it
// is one: what is there instead may be the private key, put in by mistake,
// and an error ends in a condition that everyone with inventory.read sees.
func refusedKey(n int, ref string, err error) error {
	ref = strings.TrimSpace(ref)
	switch {
	case strings.Contains(ref, privateKey):
		return fmt.Errorf("key %d is a private key: take it out, replace that key pair, as everyone who reads the profile has read it, and write the line of the public key instead", n)
	case strings.ContainsAny(ref, "\r\n"):
		return fmt.Errorf("key %d has several lines: write each public key line as a key of its own", n)
	}
	return fmt.Errorf("key %q: %w", cut(ref, maxQuoted), err)
}

// Verdict is what meshi says of a profile of your own: the status,
// reason and message of its condition Valid, and its summary, as far as
// the YAML could be read.
type Verdict struct {
	Status  metav1.ConditionStatus
	Reason  string
	Message string
	Summary Summary
}

// Check says whether ump takes the profile NAME of your own, with the
// storage's named entries and a stand-in for the account's key. It is for
// display: the storage's entries may change after it, so nothing may rely
// on it without resolving the profile again.
func Check(ctx context.Context, c *Cache, name, yaml string) Verdict {
	p, err := readProfile(yaml)
	if nameErr := CheckName(name); nameErr != nil {
		err = nameErr
	}
	if err == nil {
		err = check(name, p)
	}
	if err == nil {
		_, err = Resolve(ctx, c, p, StandIn())
	}
	v := Verdict{Status: metav1.ConditionTrue, Reason: ReasonValid, Message: "ump takes the profile"}
	if p != nil {
		// what a profile that fails a check says of itself is shown too
		v.Summary = Summarize(ctx, c, p)
	}
	switch {
	case errors.Is(err, ErrStorage) || errors.Is(err, ErrEntries):
		v.Status, v.Reason, v.Message = metav1.ConditionUnknown, ReasonStorageUnavailable, cut(err.Error(), maxMessage)
	case err != nil:
		v.Status, v.Reason, v.Message = metav1.ConditionFalse, ReasonInvalid, cut(err.Error(), maxMessage)
	}
	return v
}

// View is a published profile for a person to read.
type View struct {
	Name string
	// YAML is the file as the storage has it, its comments included; ""
	// when this meshi's ump cannot read it.
	YAML string
	// Problem says why meshi, or the ump in it, cannot read or install
	// the profile, or the named entries it needs; "" when it can, and
	// while the storage does not give the entries.
	Problem string
}

// View is the published profile NAME to read. Its errors are Profile's,
// but for ErrUnreadable, which is the view's problem.
func (c *Cache) View(ctx context.Context, name string) (View, error) {
	v := View{Name: name}
	f, err := c.Profile(ctx, name)
	switch {
	case errors.Is(err, ErrUnreadable):
		v.Problem = err.Error()
		return v, nil
	case err != nil:
		return v, err
	}
	v.YAML = f.YAML
	if _, err := Resolve(ctx, c, f.Profile, StandIn()); err != nil && !errors.Is(err, ErrStorage) {
		v.Problem = err.Error()
	}
	return v, nil
}
