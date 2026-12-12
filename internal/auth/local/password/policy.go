// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package password

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"

	"github.com/ofzhur/meshi/internal/auth/config"
)

// Rules a new password can break, the codes of Violation.Rule.
const (
	// RuleTooShort: fewer characters than the policy's minimum.
	RuleTooShort = "too_short"
	// RuleTooLong: more characters than the policy's maximum.
	RuleTooLong = "too_long"
	// RuleInvalid: not valid UTF-8.
	RuleInvalid = "invalid"
	// RuleLettersAndDigits: composition letters-and-digits, and no letter
	// or no digit.
	RuleLettersAndDigits = "letters_and_digits"
	// RuleCommon: on the list of common passwords.
	RuleCommon = "common"
	// RuleContext: contains the user name, a word of the display name or
	// of the email, or "meshi".
	RuleContext = "context"
	// RuleReused: one of the user's last passwords.
	RuleReused = "reused"
)

// contextWord is refused in every password, case ignored.
const contextWord = "meshi"

// Lengths of the words of a user's names that a password may not
// contain: the whole user name from minUserNameLength characters on; a
// part of it, of the display name or of the email's local part from
// minWordLength characters on.
const (
	minUserNameLength = 3
	minWordLength     = 4
)

// TemporaryLength is the length of a temporary password: after a reset
// and for the bootstrap user.
const TemporaryLength = 20

// Policy is the policy of new passwords (auth.yaml's
// local.password). It applies when a password is chosen, never at
// sign-in.
type Policy struct {
	// MinLength and MaxLength in characters (Unicode code points, after
	// NFKC).
	MinLength int
	MaxLength int
	// Composition is config.CompositionLettersAndDigits or
	// config.CompositionNone.
	Composition string
	// History is how many of the user's last passwords, the current one
	// included, a new one may not be; 0 checks none.
	History int
}

// PolicyFrom takes the policy of a loaded auth.yaml, whose defaults are
// filled in.
func PolicyFrom(c config.PasswordPolicy) Policy {
	return Policy{
		MinLength:   int(c.MinLength),
		MaxLength:   int(c.MaxLength),
		Composition: c.Composition,
		History:     int(c.History),
	}
}

// DefaultPolicy is the policy with auth.yaml's defaults.
func DefaultPolicy() Policy {
	return Policy{
		MinLength:   config.DefaultMinLength,
		MaxLength:   config.DefaultMaxLength,
		Composition: config.DefaultComposition,
		History:     config.DefaultHistory,
	}
}

// User is what the policy knows of the person whose password it checks.
type User struct {
	// Username is the MeshiUser's name.
	Username string
	// DisplayName and Email are the MeshiUser's; either may be empty.
	DisplayName string
	Email       string
}

// Violation is a rule a new password breaks. Message is for people and
// never holds the password: "shorter than 12 characters".
type Violation struct {
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

// Check returns the rules a new password breaks, all but the history,
// which needs the hashes (CheckHistory). The password is taken as
// Normalize takes it.
func (p Policy) Check(password string, u User) []Violation {
	var v []Violation
	if !utf8.ValidString(password) {
		return []Violation{{RuleInvalid, "not valid UTF-8"}}
	}
	pw := Normalize(password)
	switch n := utf8.RuneCountInString(pw); {
	case n < p.MinLength:
		v = append(v, Violation{RuleTooShort, fmt.Sprintf("shorter than %d characters", p.MinLength)})
	case p.MaxLength > 0 && n > p.MaxLength:
		v = append(v, Violation{RuleTooLong, fmt.Sprintf("longer than %d characters", p.MaxLength)})
	}
	if p.Composition == config.CompositionLettersAndDigits && !lettersAndDigits(pw) {
		v = append(v, Violation{RuleLettersAndDigits, "needs a letter and a digit"})
	}
	folded := fold(pw)
	if common(folded) {
		v = append(v, Violation{RuleCommon, "on the list of common passwords"})
	}
	return append(v, contextViolations(folded, u)...)
}

// CheckHistory says whether password is one of recent, the PHC strings
// of the user's last passwords that Recent returns. It costs one hash per
// string, so run it once Check finds nothing.
func (p Policy) CheckHistory(ctx context.Context, h *Hasher, password string, recent []string) (*Violation, error) {
	if p.History <= 0 || len(recent) == 0 {
		return nil, nil
	}
	if len(recent) > p.History {
		recent = recent[:p.History]
	}
	reused, err := h.MatchesAny(ctx, password, recent)
	if err != nil || !reused {
		return nil, err
	}
	msg := fmt.Sprintf("one of the last %d passwords", p.History)
	if p.History == 1 {
		msg = "the current password"
	}
	return &Violation{RuleReused, msg}, nil
}

// Validate is Check, then CheckHistory when Check found nothing.
func (p Policy) Validate(ctx context.Context, h *Hasher, password string, u User, recent []string) ([]Violation, error) {
	if v := p.Check(password, u); len(v) > 0 {
		return v, nil
	}
	r, err := p.CheckHistory(ctx, h, password, recent)
	if err != nil || r == nil {
		return nil, err
	}
	return []Violation{*r}, nil
}

// lettersAndDigits says whether s has a letter and a digit (PCI DSS
// 8.3.6: numeric and alphabetic characters), in any script.
func lettersAndDigits(s string) bool {
	var letter, digit bool
	for _, r := range s {
		letter = letter || unicode.IsLetter(r)
		digit = digit || unicode.IsDigit(r)
	}
	return letter && digit
}

// fold is s with case ignored: Unicode case folding. A cases.Caser keeps
// state, so each call makes its own.
func fold(s string) string { return cases.Fold().String(s) }

// contextViolations returns a violation for each of the user's words, and
// "meshi", that folded (a normalised, case-folded password) contains.
func contextViolations(folded string, u User) []Violation {
	var v []Violation
	if name := fold(Normalize(u.Username)); utf8.RuneCountInString(name) >= minUserNameLength && strings.Contains(folded, name) {
		v = append(v, Violation{RuleContext, "contains the user name"})
	} else if containsWord(folded, u.Username) {
		v = append(v, Violation{RuleContext, "contains a part of the user name"})
	}
	if containsWord(folded, u.DisplayName) {
		v = append(v, Violation{RuleContext, "contains a word of the display name"})
	}
	local, _, _ := strings.Cut(u.Email, "@")
	if containsWord(folded, local) {
		v = append(v, Violation{RuleContext, "contains a word of the email address"})
	}
	if strings.Contains(folded, contextWord) {
		v = append(v, Violation{RuleContext, `contains "meshi"`})
	}
	return v
}

// containsWord says whether folded contains a word of s of minWordLength
// characters or more; words are runs of letters and digits.
func containsWord(folded, s string) bool {
	words := strings.FieldsFunc(fold(Normalize(s)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, w := range words {
		if utf8.RuneCountInString(w) >= minWordLength && strings.Contains(folded, w) {
			return true
		}
	}
	return false
}

// Recent returns the PHC strings a new password is compared with: the
// current password's, then the history's, n in all.
func Recent(current string, history []string, n int) []string {
	var r []string
	if current != "" {
		r = append(r, current)
	}
	r = append(r, history...)
	if len(r) > n {
		r = r[:max(n, 0)]
	}
	return r
}

// NextHistory returns the history after the password changes: the
// current password's PHC string first, then the history, n-1 in all (the
// new password makes n).
func NextHistory(current string, history []string, n int) []string {
	return Recent(current, history, n-1)
}

// ParseHistory reads the history key of the credentials secret: PHC
// lines, newest first.
func ParseHistory(value []byte) []string {
	var h []string
	for line := range bytes.SplitSeq(value, []byte("\n")) {
		if s := strings.TrimSpace(string(line)); s != "" {
			h = append(h, s)
		}
	}
	return h
}

// FormatHistory writes the history key.
func FormatHistory(history []string) []byte {
	if len(history) == 0 {
		return nil
	}
	return []byte(strings.Join(history, "\n") + "\n")
}

// temporaryAlphabet holds letters and digits that do not look alike:
// no 0, 1, I, O, l or o.
const temporaryAlphabet = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// Generate makes a random password of n characters (at least 2) of
// letters and digits, with at least one of each: a temporary password,
// shown once. 20 characters of this alphabet carry 116 bits.
func Generate(n int) string {
	n = max(n, 2)
	for {
		b := make([]byte, n)
		for i := range b {
			b[i] = temporaryAlphabet[uniform(len(temporaryAlphabet))]
		}
		if lettersAndDigits(string(b)) {
			return string(b)
		}
	}
}

// uniform returns a random number in [0, n), n from 1 to 256, without
// modulo bias.
func uniform(n int) int {
	limit := 256 - 256%n
	var b [1]byte
	for {
		_, _ = rand.Read(b[:])
		if int(b[0]) < limit {
			return int(b[0]) % n
		}
	}
}
