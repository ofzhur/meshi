// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// argsVariable has the flags of meshi's service (packaging/meshi.service).
const argsVariable = "MESHI_ARGS"

// CompleteCommandFlags is CompleteFlags for one of meshi's commands. When
// neither the flag nor the variable names a database, it is the one of
// meshi's service, whose environment settingsFile has: with it come those
// flags of the service that the command takes too and was not given.
func (o *Options) CompleteCommandFlags(fs *flag.FlagSet, getenv func(string) string, settingsFile string) error {
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if given["database"] || getenv(DatabaseVariable) != "" {
		return o.CompleteFlags(fs, getenv)
	}
	settings, err := readSettings(settingsFile)
	if err != nil {
		return err
	}
	if settings == nil {
		return o.CompleteFlags(fs, getenv)
	}
	for name, value := range serviceFlags(settings[argsVariable]) {
		if !given[name] {
			if err := fs.Set(name, value); err != nil {
				return fmt.Errorf("%s: --%s: %w", settingsFile, name, err)
			}
		}
	}
	err = o.CompleteFlags(fs, func(name string) string {
		if name == DatabaseVariable {
			return fromRoot(databasePrefix, settings[name])
		}
		return ""
	})
	if err != nil {
		return fmt.Errorf("with the settings in %s: %w", settingsFile, err)
	}
	if o.Database != "" {
		o.settingsFile = settingsFile
	}
	return nil
}

// serviceFlags are those flags in the value of argsVariable that meshi's
// commands take too.
func serviceFlags(args string) map[string]string {
	words, flags := splitWords(args), map[string]string{}
	for i, word := range words {
		name, ok := strings.CutPrefix(word, "-")
		if !ok {
			continue
		}
		name, value, ok := strings.Cut(strings.TrimPrefix(name, "-"), "=")
		if !ok && i+1 < len(words) {
			value = words[i+1]
		}
		if !slices.ContainsFunc(commandFlags, func(f commandFlag) bool { return f.name == name }) {
			continue
		}
		switch name {
		case "system-namespace":
		case "database":
			value = fromRoot(databasePrefix, value)
		default:
			value = fromRoot("", value)
		}
		flags[name] = value
	}
	return flags
}

// fromRoot makes the file in value, which begins with prefix, absolute: a
// service looks for its files from /.
func fromRoot(prefix, value string) string {
	file, ok := strings.CutPrefix(value, prefix)
	if !ok || file == "" || filepath.IsAbs(file) {
		return value
	}
	return prefix + "/" + file
}

// readSettings reads the variables in file, which is one that systemd
// takes as an EnvironmentFile; nil when there is none. No error has a value
// of it.
func readSettings(file string) (map[string]string, error) {
	b, err := os.ReadFile(file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case errors.Is(err, fs.ErrPermission):
		return nil, fmt.Errorf("no database is named, and only root and the user who runs meshi may read %s, which names that of meshi's service: run this command with sudo, or name a database with --database", file)
	case err != nil:
		return nil, fmt.Errorf("no database is named, and the settings of meshi's service cannot be read: %w", err)
	}
	return parseSettings(string(b)), nil
}

// parseSettings reads text as systemd does (systemd.exec(5),
// EnvironmentFile): lines NAME=value, comments after # or ;, and values
// that may go on in the next line after a \. Nothing is evaluated, $ has no
// meaning. Of two lines for one name the later counts.
func parseSettings(text string) map[string]string {
	out := map[string]string{}
	for {
		text = strings.TrimLeft(text, " \t\r\n")
		if text == "" {
			return out
		}
		end := strings.IndexAny(text, "\r\n")
		if end < 0 {
			end = len(text)
		}
		name, _, ok := strings.Cut(text[:end], "=")
		if !ok || strings.ContainsRune("#;", rune(text[0])) {
			text = text[end:]
			continue
		}
		out[strings.TrimSpace(name)], text = settingsValue(text[len(name)+1:])
	}
}

// settingsValue reads the value that text begins with, and returns what
// comes after it. Quotes count where the value begins, and right after
// others; elsewhere they are part of it.
func settingsValue(text string) (value, rest string) {
	var b strings.Builder
	trim := 0 // the length of b without the white space at the end
	begins, quote := true, byte(0)
	for i := 0; i < len(text); i++ {
		c := text[i]
		escaped := c == '\\' && quote != '\'' && i+1 < len(text)
		if escaped {
			i++
			c = text[i]
		}
		switch {
		case escaped:
			begins = false
			if c == '\n' {
				continue
			}
			if quote == '"' && !strings.ContainsRune("\"\\`$", rune(c)) {
				b.WriteByte('\\')
			}
		case quote != 0 && c == quote:
			quote, begins = 0, true
			continue
		case quote != 0:
		case c == '\n' || c == '\r':
			return b.String()[:trim], text[i:]
		case begins && (c == '"' || c == '\''):
			quote = c
			continue
		case c == ' ' || c == '\t':
			if !begins {
				b.WriteByte(c)
			}
			continue
		default:
			begins = false
		}
		b.WriteByte(c)
		trim = b.Len()
	}
	return b.String()[:trim], ""
}

// splitWords splits args as systemd does with $MESHI_ARGS in a command
// line: at white space that is not in quotes, which are no part of the
// words.
func splitWords(args string) []string {
	var words []string
	var word strings.Builder
	in, quote := false, byte(0)
	for i := 0; i < len(args); i++ {
		c := args[i]
		switch {
		case c == '\\' && i+1 < len(args):
			i++
			c = args[i]
		case quote != 0 && c == quote:
			quote = 0
			continue
		case quote != 0:
		case c == '"' || c == '\'':
			in, quote = true, c
			continue
		case strings.ContainsRune(" \t\r\n", rune(c)):
			if in {
				words = append(words, word.String())
				word.Reset()
			}
			in = false
			continue
		}
		in = true
		word.WriteByte(c)
	}
	if in {
		words = append(words, word.String())
	}
	return words
}
