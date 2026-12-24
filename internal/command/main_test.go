// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"bytes"
	"context"
	"flag"
	"io"
	"strings"
	"testing"
)

// TestAsk: at a terminal, a command that needs a yes asks for it, and only
// a yes lets it go on. Elsewhere it asks nothing, and nothing changes.
func TestAsk(t *testing.T) {
	const question = "If you go on, the old thing ends.\nGo on? [y/N] "
	var done int
	withCommand(t, "test change", func(_ context.Context, _ *Env, c Call, a *Answer) error {
		if !c.Yes {
			return ask("the old thing ends")
		}
		done++
		a.Output = "It has ended.\n"
		return nil
	})
	Commands[len(Commands)-1].yes = true
	database, _ := serve(t, &Server{Env: &Env{}, Version: "dev", Log: (&lines{}).logger()})
	never, end := io.Pipe()
	defer end.Close()
	interrupted, cancel := context.WithCancel(t.Context())
	defer cancel()
	for _, c := range []struct {
		name     string
		in       io.Reader
		terminal bool
		args     string
		does     bool
		says     string
	}{
		{"yes", strings.NewReader("y\n"), true, "", true, question},
		{"yes in full", strings.NewReader("Yes\n"), true, "", true, question},
		{"no", strings.NewReader("n\n"), true, "", false, question + "meshi test change: nothing has changed\n"},
		{"only Enter", strings.NewReader("\n"), true, "", false, question + "meshi test change: nothing has changed\n"},
		{"another word", strings.NewReader("yesterday\n"), true, "", false, question + "meshi test change: nothing has changed\n"},
		{"the end of the input", strings.NewReader(""), true, "", false, question + "\nmeshi test change: nothing has changed\n"},
		{"--yes", strings.NewReader(""), true, "--yes", true, ""},
		{"no terminal", strings.NewReader("y\n"), false, "", false, "meshi test change: nothing has changed. With --yes, the old thing ends\n"},
		{"Ctrl-C", never, true, "", false, question + "\nmeshi test change: nothing has changed\n"},
	} {
		ctx := t.Context()
		if c.name == "Ctrl-C" {
			ctx = interrupted
		}
		var out, errs toldBuffer
		errs.wrote = func(s string) {
			if c.name == "Ctrl-C" && strings.Contains(s, "Go on?") {
				cancel()
			}
		}
		m := Main{In: c.in, Out: &out, Err: &errs, terminal: func() bool { return c.terminal }, Flags: func(*flag.FlagSet) func() (*Site, error) {
			return func() (*Site, error) { return &Site{Database: database}, nil }
		}}
		before := done
		code := m.Run(ctx, strings.Fields("test change "+c.args))
		if does := done > before; does != c.does || (code == 0) != c.does || (out.String() == "It has ended.\n") != c.does || errs.String() != c.says {
			t.Errorf("%s: the command was done: %v, the code %d, and it said\n%s%s", c.name, does, code, out.String(), errs.String())
		}
	}
}

// TestAskWord: a command that wants a word at a terminal takes no y for it,
// and what is to be read first is said before it asks, or refuses to.
func TestAskWord(t *testing.T) {
	const before = "This is lost:\n  the old thing\n"
	const asks = before + "If you go on, it is deleted.\nType forget to go on: "
	const nothing = "meshi test change: nothing has changed\n"
	var done int
	withCommand(t, "test change", func(_ context.Context, _ *Env, c Call, a *Answer) error {
		if !c.Yes {
			return question{text: "it is deleted", word: "forget", before: before}
		}
		done++
		return nil
	})
	Commands[len(Commands)-1].yes = true
	database, _ := serve(t, &Server{Env: &Env{}, Version: "dev", Log: (&lines{}).logger()})
	for _, c := range []struct {
		name, in string
		terminal bool
		args     string
		does     bool
		says     string
	}{
		{"the word", "forget\n", true, "", true, asks},
		{"the word in other letters", " Forget \n", true, "", true, asks},
		{"y", "y\n", true, "", false, asks + nothing},
		{"yes", "yes\n", true, "", false, asks + nothing},
		{"only Enter", "\n", true, "", false, asks + nothing},
		{"more than the word", "forget it\n", true, "", false, asks + nothing},
		{"the end of the input", "", true, "", false, asks + "\n" + nothing},
		{"--yes", "", true, "--yes", true, ""},
		{"no terminal", "forget\n", false, "", false, before + "meshi test change: nothing has changed. With --yes, it is deleted\n"},
	} {
		var out, errs bytes.Buffer
		m := Main{In: strings.NewReader(c.in), Out: &out, Err: &errs, terminal: func() bool { return c.terminal }, Flags: func(*flag.FlagSet) func() (*Site, error) {
			return func() (*Site, error) { return &Site{Database: database}, nil }
		}}
		was := done
		code := m.Run(t.Context(), strings.Fields("test change "+c.args))
		if does := done > was; does != c.does || (code == 0) != c.does || out.Len() != 0 || errs.String() != c.says {
			t.Errorf("%s: the command was done: %v, the code %d, and it said\n%s%s", c.name, does, code, &out, &errs)
		}
	}
}

// toldBuffer is a buffer that tells what is written to it.
type toldBuffer struct {
	bytes.Buffer
	wrote func(string)
}

func (b *toldBuffer) Write(p []byte) (int, error) {
	if b.wrote != nil {
		defer b.wrote(string(p))
	}
	return b.Buffer.Write(p)
}
