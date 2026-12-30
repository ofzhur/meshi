// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package osprofile

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"regexp/syntax"
	"strings"

	"github.com/ofzhur/ump/pkg/profile"
	"gopkg.in/yaml.v3"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// ump reads the profiles of the person who runs it. meshi reads those of
// everyone who may write one in some namespace, and of whoever keeps the
// storage, in one process that serves all of them: a short text must not
// cost it its memory. What follows bounds how long the texts are, as the
// parser needs some 200 bytes for each of them, and the three things that
// make ump's work more than the text is long: the aliases of YAML, which
// ump reads anew for each entry, so that the parser's own limit on them
// never holds; the repeated keys of a mapping, as the parser words an
// error for every two of them that are equal; and the regular expressions
// of the disks, whose repetitions are written out when they are compiled.

const (
	// maxEntriesFile is how many bytes a file of named entries may have.
	// The ones ump publishes have at most 6000.
	maxEntriesFile = 256 << 10
	// maxTargets is how many bytes the targets of a layout may have
	// together. A list of a dozen disks by name for each part fits.
	maxTargets = 2048
	// maxTargetSize is how many steps the targets of a layout may compile
	// to together: nvme.* is 6, and a{1000} is 1000.
	maxTargetSize = 10000
)

// readProfile reads a profile from its YAML as profile.Parse does, within
// meshi's limits: at most v1alpha1.MaxOSProfileYAML bytes, what checkYAML
// takes, and one document. Every profile meshi reads goes through it. What it
// gives is not validated yet: validate does that.
func readProfile(text string) (*profile.Profile, error) {
	if len(text) > v1alpha1.MaxOSProfileYAML {
		return nil, fmt.Errorf("the profile must be at most %d bytes, not %d", v1alpha1.MaxOSProfileYAML, len(text))
	}
	if err := checkYAML([]byte(text)); err != nil {
		return nil, err
	}
	if err := oneDocument(text); err != nil {
		return nil, err
	}
	p, err := profile.Parse([]byte(text))
	switch {
	case errors.Is(err, io.EOF):
		return nil, errors.New("the profile is empty")
	case err != nil:
		return nil, plain(err)
	}
	return p, nil
}

// checkYAML refuses, before ump's parsers work on it, YAML with an alias
// or with a key that a mapping has twice. Both are refused in what ump
// ignores too. What is no YAML at all passes: that is ump's to say.
func checkYAML(data []byte) error {
	// A node holds its aliases and keys as they are written.
	var doc yaml.Node
	if yaml.Unmarshal(data, &doc) != nil {
		return nil
	}
	return checkNode(&doc)
}

// oneDocument refuses a text that goes on behind its first YAML document,
// whatever is there: checkYAML and ump read the first one only, and the rest,
// such as a machine configuration with the secrets of a cluster, would lie
// unread where everybody sees it who may read profiles. The error has nothing
// of it. A first document that is no YAML is ump's to refuse.
func oneDocument(text string) error {
	d := yaml.NewDecoder(strings.NewReader(text))
	var doc yaml.Node
	if d.Decode(&doc) != nil {
		return nil
	}
	if err := d.Decode(&doc); !errors.Is(err, io.EOF) {
		return errors.New("a profile is one YAML document, and this text goes on behind it")
	}
	return nil
}

// checkNode is checkYAML's, of a node and all below it: its error is
// about the first alias or repeated key of the text.
func checkNode(n *yaml.Node) error {
	if n.Kind == yaml.AliasNode {
		return fmt.Errorf("line %d: meshi takes no YAML aliases (*%s); write the entry out", n.Line, cut(n.Value, maxQuoted))
	}
	// Two keys are equal where the parser says so.
	type key struct {
		kind  yaml.Kind
		value string
	}
	var keys map[key]int // the line of each
	if n.Kind == yaml.MappingNode {
		keys = map[key]int{}
	}
	for i, c := range n.Content {
		if keys != nil && i%2 == 0 {
			k := key{c.Kind, c.Value}
			if first, ok := keys[k]; ok {
				return plain(fmt.Errorf("line %d: the key %q is repeated: line %d has it already", c.Line, cut(c.Value, maxQuoted), first))
			}
			keys[k] = c.Line
		}
		if err := checkNode(c); err != nil {
			return err
		}
	}
	return nil
}

// validate is ump's Validate of a profile, after what meshi does not
// install (checkInstalled) and meshi's limits on the targets of its
// layout, which ump compiles there.
func validate(p *profile.Profile) error {
	if err := checkInstalled(p.OS); err != nil {
		return err
	}
	if err := checkTargets(p.Disks.Layout); err != nil {
		return fmt.Errorf("profile %s: %w", p.Name, err)
	}
	if err := p.Validate(); err != nil {
		return plain(err)
	}
	return nil
}

// checkTargets checks that the regular expressions of a layout's targets
// may be compiled: maxTargets and maxTargetSize. An expression that is
// none is ump's to refuse. A nil layout, a named one's, has none.
func checkTargets(l *profile.Layout) error {
	if l == nil {
		return nil
	}
	length, size := 0, 0
	for i, p := range l.Parts {
		for _, t := range p.Target {
			if length += len(t); length > maxTargets {
				return fmt.Errorf("part %d of the disk layout: the targets of all parts may have %d bytes together", i+1, maxTargets)
			}
			re, err := syntax.Parse(t, syntax.Perl)
			if err != nil {
				continue
			}
			if size += compiledSize(re); size > maxTargetSize {
				return fmt.Errorf("part %d of the disk layout: the target %q repeats too much for a name of a disk", i+1, cut(t, maxQuoted))
			}
		}
	}
	return nil
}

// compiledSize is about how many steps a regular expression compiles to.
// The parser refuses repetitions of more than 1000 times, those inside
// each other multiplied, so it cannot overflow.
func compiledSize(re *syntax.Regexp) int {
	n := 1
	switch re.Op {
	case syntax.OpLiteral:
		n = len(re.Rune)
	case syntax.OpConcat, syntax.OpRepeat:
		n = 0
	}
	for _, sub := range re.Sub {
		n += compiledSize(sub)
	}
	if re.Op == syntax.OpRepeat {
		n *= max(re.Min, re.Max, 1)
	}
	return n
}

// maxQuoted is how many characters of what someone wrote an error quotes
// where meshi words it.
const maxQuoted = 40

var (
	// yamlError is how the YAML parser's errors start, after the name of
	// the file where there is one.
	yamlError = regexp.MustCompile(`(^| )yaml: (?:unmarshal errors:\n\s*)?`)
	// unknownField is ump's error for a field it does not know, with the
	// Go type that has no such field.
	unknownField = regexp.MustCompile(`field (\S+) not found in type \S+`)
	// unknownType is ump's error for a type of userdata it does not know.
	unknownType = regexp.MustCompile(`type ("[^"]*") is not (bash, nix)`)
)

// privateKey is what every private key's file says of itself.
const privateKey = "PRIVATE KEY"

// plain is an error of ump's about a profile or an entry as meshi shows
// it, in answers, conditions and logs: on one line of at most maxMessage
// characters, with what ump does not know called that, without the
// command of ump's CLI some end with (meshi reads the entries from the
// storage itself), and without the private key someone put in by mistake.
func plain(err error) error {
	// a file can have a problem on each of its lines
	lines := strings.Split(yamlError.ReplaceAllString(cut(err.Error(), 16*maxMessage), "$1"), "\n")
	for i, l := range lines {
		lines[i] = unknownField.ReplaceAllString(strings.TrimSpace(l), "this meshi's ump does not know the field $1")
	}
	m := strings.Join(lines, "; ")
	m = strings.Replace(m, "; ump config os update fetches the published ones", "", 1)
	m = unknownType.ReplaceAllString(m, "this meshi's ump does not know the type $1 (it knows $2)")
	if strings.Contains(m, privateKey) {
		return errors.New("the profile holds a private key where ump expects something else: take it out, and replace that key pair, as everyone who reads the profile has read it")
	}
	return errors.New(cut(m, maxMessage))
}
