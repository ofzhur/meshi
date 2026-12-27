// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/ofzhur/meshi/internal/version"
)

// Exit codes.
const (
	exitDone   = 0
	exitFailed = 1
	exitUsage  = 2
)

// SettingsFile has the environment of meshi's service where a package has
// installed it (packaging/meshi.env), and with it the name of the database.
const SettingsFile = "/etc/meshi/meshi.env"

// Main is meshi as a person types it with a command.
type Main struct {
	In       io.Reader
	Out, Err io.Writer
	// Flags adds the flags that find the database to a command's. Once they
	// are parsed, the function it returns gives the site that they name:
	// nil when they name no database.
	Flags func(*flag.FlagSet) func() (*Site, error)

	// terminal says whether In is one, where a person can answer.
	terminal func() bool
}

// Given says whether the arguments of meshi begin with a command, or what
// is meant as one: a server has flags only.
func Given(args []string) bool {
	return len(args) > 0 && args[0] != "" && args[0][0] != '-'
}

// Known says whether word begins the name of a command.
func Known(word string) bool { return word == "help" || find(word) != nil || len(group(word)) > 0 }

// withPassword is a URL with a password in it, also when a space or a quote has
// made several arguments of it.
var withPassword = regexp.MustCompile(`(?s)://[^/@]*:.*@`)

// Repeatable says whether a message may repeat words from the arguments args.
// The URL of a database with its password may be among them, or a part of it,
// where somebody has forgotten the flag or written a space into it. And what a
// service says ends in the journal.
func Repeatable(args []string, words ...string) bool {
	return !withPassword.MatchString(strings.Join(args, " ")) && !slices.ContainsFunc(words, func(w string) bool {
		who, _, ok := strings.Cut(w, "@")
		return strings.Contains(w, "://") || ok && strings.Contains(who, ":")
	})
}

// NotRepeated is what a message says in place of words that are not
// Repeatable.
const NotRepeated = "It is not repeated here, as a password may be in it. The URL of a database goes into $MESHI_DATABASE, or without the password right behind --database=, " +
	"and a space in it is %20 (docs/install.md, \"The URL of the database\")"

// group are the commands whose first word is word.
func group(word string) []*Command {
	var out []*Command
	for _, c := range Commands {
		if strings.HasPrefix(c.Name, word+" ") {
			out = append(out, c)
		}
	}
	return out
}

// Run runs the command in args until it is done or ctx ends, and returns
// the exit code: 0 when it is done, also when there was nothing to change,
// 1 when it failed or changed nothing for want of a yes, 2 when it cannot
// be meant so.
func (m *Main) Run(ctx context.Context, args []string) int {
	word := args[0]
	if word == "help" {
		return m.help(args[1:])
	}
	cmd, rest := find(word), args[1:]
	if cmd == nil && len(rest) > 0 {
		if cmd = find(word + " " + rest[0]); cmd != nil {
			rest = rest[1:]
		}
	}
	if cmd == nil {
		return m.unknown(word, rest, Repeatable(args, args...))
	}
	fs := flag.NewFlagSet("meshi "+cmd.Name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	call := Call{Command: cmd.Name, User: caller(), SudoUser: os.Getenv("SUDO_USER")}
	site := m.bind(fs, cmd, &call)
	for {
		// Flags may stand before, between and after the arguments.
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				m.commandHelp(cmd, fs)
				return exitDone
			}
			if !Repeatable(args, err.Error()) {
				return m.fail(exitUsage, cmd, "there is a flag, or a value of one, that it does not take (its flags: meshi %s -h). %s", cmd.Name, NotRepeated)
			}
			return m.fail(exitUsage, cmd, "%v; its flags: meshi %s -h", err, cmd.Name)
		}
		if fs.NArg() == 0 {
			break
		}
		call.Args, rest = append(call.Args, fs.Arg(0)), fs.Args()[1:]
	}
	if err := cmd.validate(call.Args); err != nil && Repeatable(args, call.Args...) {
		return m.fail(exitUsage, cmd, "%v", err)
	} else if err != nil || slices.ContainsFunc(call.Args, func(a string) bool { return strings.Contains(a, "://") }) {
		return m.fail(exitUsage, cmd, "there is an argument that it does not take (how to use it: %s). %s", cmd.Usage(), NotRepeated)
	}
	if cmd.needs == needsNothing { // version
		return m.print(Answer{Output: version.Version + "\n"})
	}
	where, err := site()
	if err != nil {
		return m.fail(exitUsage, cmd, "%v", err)
	}
	if where == nil {
		return m.fail(exitUsage, cmd, "it is for a meshi with a database of its own, and neither --database nor $MESHI_DATABASE nor %s names one. On Kubernetes, do the same with:\n  %s", SettingsFile, cmd.onKubernetes(call.Args))
	}
	if err := cmd.checkReason(call); err != nil {
		return m.fail(exitUsage, cmd, "%v", err)
	}
	if cmd.input != "" {
		if m.isTerminal() {
			return m.fail(exitUsage, cmd, "the standard input is a terminal, which would show it. Give there %s", cmd.input)
		}
		if call.Input, err = m.read(ctx); err != nil {
			return m.fail(exitFailed, cmd, "reading the standard input: %v", err)
		}
	}
	return m.carryOut(ctx, cmd, where, call)
}

// bind makes the flags of cmd, those that set call among them.
func (m *Main) bind(fs *flag.FlagSet, cmd *Command, call *Call) func() (*Site, error) {
	if cmd.yes {
		fs.BoolVar(&call.Yes, "yes", false, "do it without asking back")
	}
	if cmd.resetMFA {
		fs.BoolVar(&call.ResetMFA, "reset-mfa", false, "also remove the second factor and the recovery codes")
	}
	if cmd.reason {
		usage := "why, for the audit log"
		if cmd.needsReason {
			usage += " (required)"
		}
		fs.StringVar(&call.Reason, "reason", "", usage)
	}
	if cmd.newKey {
		fs.StringVar(&call.NewKey, "new-key", "", "with a database on a PostgreSQL server: the `id` of a key whose line you have added to the key file yourself, to be the new one, where meshi cannot write that file")
	}
	if cmd.needs == needsNothing {
		return nil
	}
	return m.Flags(fs)
}

// carryOut runs cmd on where, and asks back when it has to.
func (m *Main) carryOut(ctx context.Context, cmd *Command, where *Site, call Call) (code int) {
	w, err := where.reach(ctx, cmd, call.Args)
	if err != nil {
		return m.fail(exitFailed, cmd, "%v", oneLine(err))
	}
	defer func() {
		if err := w.close(); err != nil && code == exitDone {
			code = m.fail(exitFailed, cmd, "closing the database: %v", oneLine(err))
		}
	}()
	a, err := w.do(ctx, call)
	for err == nil && a.Question != "" {
		_, _ = io.WriteString(m.Err, a.Notes)
		if !m.isTerminal() {
			return m.fail(exitFailed, cmd, "nothing has changed. With --yes, %s", a.Question)
		}
		if !m.confirm(ctx, a.Question, a.Word) {
			return m.fail(exitFailed, cmd, "nothing has changed")
		}
		call.Yes, call.Asked = true, a.Asks
		a, err = w.do(ctx, call)
	}
	if err != nil {
		return m.fail(exitFailed, cmd, "%v", oneLine(err))
	}
	code = m.print(a)
	if a.Error != "" {
		return m.fail(exitFailed, cmd, "%s", a.Error)
	}
	return code
}

func (m *Main) print(a Answer) int {
	_, err := io.WriteString(m.Out, a.Output)
	_, _ = io.WriteString(m.Err, a.Notes)
	if err != nil {
		_, _ = fmt.Fprintf(m.Err, "meshi: writing the output: %v\n", err)
		return exitFailed
	}
	return exitDone
}

// fail says in one line what went wrong with cmd, and returns code.
func (m *Main) fail(code int, cmd *Command, format string, args ...any) int {
	_, _ = fmt.Fprintf(m.Err, "meshi %s: %s\n", cmd.Name, fmt.Sprintf(format, args...))
	return code
}

func oneLine(err error) string { return strings.ReplaceAll(err.Error(), "\n", "; ") }

func (m *Main) isTerminal() bool {
	if m.terminal != nil {
		return m.terminal()
	}
	f, ok := m.In.(*os.File)
	return ok && isTerminal(f)
}

// confirm asks the person at the terminal, who has to type word where there
// is one.
func (m *Main) confirm(ctx context.Context, question, word string) bool {
	how := "Go on? [y/N]"
	if word != "" {
		how = fmt.Sprintf("Type %s to go on:", word)
	}
	_, _ = fmt.Fprintf(m.Err, "If you go on, %s.\n%s ", question, how)
	line, err := soon(ctx, func() (string, error) {
		line, err := bufio.NewReader(m.In).ReadString('\n')
		if errors.Is(err, io.EOF) {
			err = nil
		}
		return line, err
	})
	if err != nil || !strings.HasSuffix(line, "\n") {
		_, _ = fmt.Fprintln(m.Err)
	}
	typed := strings.ToLower(strings.TrimSpace(line))
	if word != "" {
		return err == nil && typed == word
	}
	return err == nil && (typed == "y" || typed == "yes")
}

// read reads the standard input: one byte more than a command takes, and a
// line break, so that the command can tell that it is too much.
func (m *Main) read(ctx context.Context) ([]byte, error) {
	return soon(ctx, func() ([]byte, error) { return io.ReadAll(io.LimitReader(m.In, maxInput+3)) })
}

// soon is what f returns, unless ctx ends before: a read of the standard
// input cannot be interrupted.
func soon[T any](ctx context.Context, f func() (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}
	done := make(chan result, 1)
	go func() {
		v, err := f()
		done <- result{v, err}
	}()
	select {
	case r := <-done:
		return r.v, r.err
	case <-ctx.Done():
		var none T
		return none, errors.New("interrupted, and nothing has changed")
	}
}

// unknown answers words that are no command, and repeats them if it may.
func (m *Main) unknown(word string, rest []string, repeat bool) int {
	cmds := group(word)
	if !repeat {
		_, _ = fmt.Fprintf(m.Err, "meshi: there is an argument that is no command (meshi help lists them). %s\n", NotRepeated)
		return exitUsage
	}
	if len(cmds) == 0 {
		_, _ = fmt.Fprintf(m.Err, "meshi: unexpected arguments: %v. meshi has no command %s: meshi help lists them\n", append([]string{word}, rest...), word)
		return exitUsage
	}
	if len(rest) > 0 {
		switch rest[0] {
		case "-h", "-help", "--help", "help":
			m.list(m.Out, cmds)
			return exitDone
		}
		_, _ = fmt.Fprintf(m.Err, "meshi: unexpected arguments: %v. meshi %s has these commands:\n", append([]string{word}, rest...), word)
	} else {
		_, _ = fmt.Fprintf(m.Err, "meshi %s has these commands:\n", word)
	}
	m.list(m.Err, cmds)
	return exitUsage
}

// help is meshi help, with or without a command.
func (m *Main) help(args []string) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(m.Out, "Usage: meshi <command> [arguments] [flags]\n\n", about, "\n")
		m.list(m.Out, Commands)
		_, _ = fmt.Fprint(m.Out, "\nmeshi help <command> says more about one. Without a command, meshi is the\nserver, and meshi -h lists its flags.\n")
		return exitDone
	}
	name := strings.Join(args, " ")
	cmd := find(name)
	if cmd == nil {
		if cmds := group(name); len(cmds) > 0 {
			m.list(m.Out, cmds)
			return exitDone
		}
		return m.unknown(args[0], args[1:], Repeatable(args, args...))
	}
	fs := flag.NewFlagSet("meshi "+cmd.Name, flag.ContinueOnError)
	m.bind(fs, cmd, &Call{})
	m.commandHelp(cmd, fs)
	return exitDone
}

// about is the help's paragraph on the commands.
const about = `The commands are for a meshi with a database of its own, which --database or
$MESHI_DATABASE names, and work whether it runs or not. Without both they
take the database of meshi's service, from ` + SettingsFile + `.
Run them as the user who runs meshi, or as root while it runs; for a database
on a PostgreSQL server, root can run them at any time. Where meshi runs on
Kubernetes, kubectl does the same.
`

func (m *Main) list(w io.Writer, cmds []*Command) {
	for _, c := range cmds {
		_, _ = fmt.Fprintf(w, "  %s\n        %s\n", c.Usage(), c.Summary)
	}
}

func (m *Main) commandHelp(cmd *Command, fs *flag.FlagSet) {
	_, _ = fmt.Fprintf(m.Out, "Usage: %s", cmd.Usage())
	if cmd.needs != needsNothing {
		_, _ = fmt.Fprint(m.Out, " [flags]")
	}
	_, _ = fmt.Fprintf(m.Out, "\n\n%s.\n", strings.ToUpper(cmd.Summary[:1])+cmd.Summary[1:])
	if cmd.Details != "" {
		_, _ = fmt.Fprintln(m.Out, cmd.Details)
	}
	if cmd.Kubernetes != "" {
		_, _ = fmt.Fprintf(m.Out, "\nOn Kubernetes:\n  %s\n", cmd.Kubernetes)
	}
	if cmd.needs == needsNothing {
		return
	}
	_, _ = fmt.Fprint(m.Out, "\nFlags:\n")
	fs.SetOutput(m.Out)
	fs.PrintDefaults()
}
