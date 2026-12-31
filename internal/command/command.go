// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package command has meshi's commands: what a person does with kubectl
// where meshi runs on Kubernetes, for a meshi with a database of its own
// (docs/install.md, "Without Kubernetes").
//
// A database is open in one process only, and the watches, the caches and
// the key of a running meshi live in its memory. So a running meshi carries
// the commands out itself (Server): it listens on a Unix socket beside the
// database, and the command sends its arguments there and prints the
// answer. While meshi is stopped, the command's own process takes the lock
// of the database, opens it and does the same (Site.Run). Each command is
// one function on an Env, which does not know who calls it.
//
// A database on a PostgreSQL server is open in several processes anyway, so
// there the command's own process always opens it (Postgres).
//
// Whoever can run a command can read every secret that meshi has, as
// whoever can read the database and its key file can. Those are the user
// who runs meshi, and root.
package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/sqlstore"
)

// Files are the files of a meshi beside its database.
type Files struct {
	// KeyFile holds the keys of the database.
	KeyFile string `json:"keyFile"`
	// TokensDir holds the files of the shared tokens; empty without them.
	TokensDir string `json:"tokensDir,omitempty"`
	// DefaultTokensDir says that TokensDir is only where the tokens are when
	// meshi is started without --tokens-dir: meshi is stopped, and nobody
	// named a directory. A running meshi knows its own.
	DefaultTokensDir bool `json:"-"`
	// AuthConfig is auth.yaml; empty without one.
	AuthConfig string `json:"authConfig,omitempty"`
}

// Env is what the commands work on. Which fields are set depends on what a
// command needs (need).
type Env struct {
	Files
	// Database is the absolute path of the database, or the name of one on a
	// server.
	Database string
	// Postgres is there for a database on a server.
	Postgres *Postgres
	// Tokens are the shared tokens, when they are in the database.
	Tokens *token.Secret
	// Audit gets the changes.
	Audit audit.Recorder
	// Now is the clock.
	Now func() time.Time

	// File is the database's file, for the commands that use no object.
	// Options are what such a command opens it with; the name of the key file
	// is not in them.
	File    *sqlstore.File
	Options sqlstore.Options

	// Store is the open database. Reader and Client reach the objects in
	// it: Reader reads past every cache, and the writes of Client are in
	// the caches of this process when they return.
	Store  *sqlstore.Store
	Reader client.Reader
	Client client.Client
	// Namespace is meshi's own (--system-namespace).
	Namespace string
	// Local, Keyring and Sessions are the users, the session keys and the
	// sessions in that namespace.
	Local    *local.Service
	Keyring  *keyring.Keyring
	Sessions *session.Store
	// NoAuthConfig says that meshi may have an auth.yaml that this process
	// does not know of: meshi is stopped, and nobody named the file.
	NoAuthConfig bool
	// SignIn is how people sign in, for what the commands say.
	SignIn SignIn
}

// notAsked says why a command does not know what meshi is started with.
func (e *Env) notAsked() string {
	if e.Postgres != nil {
		return "this command does not ask the meshis that run"
	}
	return "meshi is stopped"
}

// SignIn is how people sign in to a meshi.
type SignIn string

const (
	// SignInUnknown: meshi is stopped, and nobody has said what it is started
	// with.
	SignInUnknown SignIn = ""
	// SignInAccounts: with accounts of their own, and the settings that meshi
	// has built in (--sign-in=two-factor or password). NoAuthConfig says that
	// an auth.yaml may have others all the same.
	SignInAccounts SignIn = "accounts"
	// SignInFile: as auth.yaml says.
	SignInFile SignIn = "auth.yaml"
	// SignInTokens: with the shared tokens.
	SignInTokens SignIn = "tokens"
	// SignInNobody: not at all (--auth-mode none).
	SignInNobody SignIn = "nobody"
)

// Call is one use of a command.
type Call struct {
	// Command is its name, as "token show".
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	// Yes goes on where the command would ask.
	Yes bool `json:"yes,omitempty"`
	// ResetMFA and Reason are flags of the commands that have them.
	ResetMFA bool   `json:"resetMFA,omitempty"`
	Reason   string `json:"reason,omitempty"`
	NewKey   string `json:"newKey,omitempty"`
	// Asked is the Asks of the Answer whose question a person has answered with
	// yes. It is empty when nobody was asked.
	Asked string `json:"asked,omitempty"`
	// Input is what the command has read from its standard input.
	Input []byte `json:"input,omitempty"`
	// User is the operating system's name of who runs it, for the audit
	// log. A running meshi asks the system and puts that name here, where
	// the system tells it.
	User string `json:"user"`
	// SudoUser is who has become User with sudo, as the command's
	// environment says.
	SudoUser string `json:"sudoUser,omitempty"`
}

// actor is who runs it. What cannot be checked stays apart from the name.
func (c Call) actor() audit.Actor {
	by := c.SudoUser
	if by == c.User || !isUserName(by) {
		by = ""
	}
	return audit.OSActor(c.User, by)
}

// reason is what the audit log says why.
func (c Call) reason() string {
	if c.Reason != "" {
		return c.Reason
	}
	return "meshi " + c.Command
}

// Answer is what comes of a Call.
type Answer struct {
	// Output goes to the standard output, and Notes to the standard error:
	// there, they do not get into a file or a pipe with a secret.
	Output string `json:"output,omitempty"`
	Notes  string `json:"notes,omitempty"`
	// Question says what cannot be undone. Nothing has changed, and the
	// same Call with Yes does it. Word is what a person types at a terminal
	// to go on; empty is a y. Asks names what the question is about, where that
	// may be something else by the time of the answer: then the Call gets another
	// question.
	Question string `json:"question,omitempty"`
	Word     string `json:"word,omitempty"`
	Asks     string `json:"asks,omitempty"`
	// Error says what went wrong, in one line.
	Error string `json:"error,omitempty"`
}

// line adds a line to the output.
func (a *Answer) line(format string, args ...any) { a.Output += fmt.Sprintf(format, args...) + "\n" }

// note adds a line to the notes.
func (a *Answer) note(format string, args ...any) { a.Notes += fmt.Sprintf(format, args...) + "\n" }

// question is the error of a command that needs Call.Yes.
type question struct {
	// text is the Answer's Question, word its Word, and asks its Asks.
	text, word, asks string
	// before is what a person has to read first, in lines of its own.
	before string
}

func (q question) Error() string { return q.text }

func ask(format string, args ...any) error { return question{text: fmt.Sprintf(format, args...)} }

// agreed says that c may do what a question with these Asks is about.
func (c Call) agreed(asks string) bool { return c.Yes && (c.Asked == "" || c.Asked == asks) }

// meanwhile tells a person who has said yes to another question why there is one more.
func (c Call) meanwhile(before *Answer, why string) {
	if c.Asked != "" {
		before.line("Nothing has changed by that answer: %s. So read this once more.", why)
	}
}

// need is what a command works on, which decides where it runs.
type need int

const (
	// needsNothing: not even a database.
	needsNothing need = iota
	// needsTokens: the token files. A running meshi knows where its own
	// are.
	needsTokens
	// needsObjects: the open database.
	needsObjects
	// needsFile: the database's file, for reading. It runs in the process
	// of the command, also beside a running meshi.
	needsFile
	// needsStopped: the database's file, for itself.
	needsStopped
)

// Command is one of meshi's commands.
type Command struct {
	// Name are the words that call it.
	Name string
	// Args are the names of its arguments, all of them required.
	Args []string
	// Summary says in a line what it does, and Details what else a person
	// has to know before.
	Summary, Details string
	// Kubernetes says how the same is done where meshi runs there, with
	// roleWord where the role goes.
	Kubernetes string

	// The flags it has beside those that find the database.
	yes, resetMFA, reason, newKey bool
	// needsReason says that it does nothing without a reason.
	needsReason bool
	// input says that it reads its standard input, and what from there.
	input string
	needs need
	// stopped says of a command with needsStopped why a meshi with these
	// files may not run meanwhile.
	stopped func(files Files) string
	// makesDatabase and makesKey say that it makes the database, and its key
	// file, when there is none.
	makesDatabase, makesKey bool
	// file is the one that it shows and the first start of meshi makes;
	// empty when meshi has none.
	file func(files Files, args []string) string
	// signIn says that it needs the sign-in as auth.yaml sets it, which a
	// meshi has some moments after its start (Server.SignIn).
	signIn bool
	// check looks at the arguments, in the order of Args.
	check func(args []string) error
	run   func(ctx context.Context, e *Env, c Call, a *Answer) error
}

// Usage is the command as a person types it.
func (c *Command) Usage() string {
	words := append([]string{"meshi", c.Name}, c.Args...)
	if c.needsReason {
		words = append(words, "--reason WHY")
	}
	return strings.Join(words, " ")
}

// roleArg is in Command.Args for the role of a shared token, and roleWord
// in Command.Kubernetes.
const roleArg, roleWord = "admin|viewer", "ROLE"

// fileArg is in Command.Args for the name of a file.
const fileArg = "FILE"

// onKubernetes is Kubernetes for a call with args, which are valid: with
// the role that was typed, as a person copies the line. The line of one
// role does the wrong thing for the other.
func (c *Command) onKubernetes(args []string) string {
	if i := slices.Index(c.Args, roleArg); i >= 0 {
		return strings.ReplaceAll(c.Kubernetes, roleWord, args[i])
	}
	return c.Kubernetes
}

// validate checks a call's arguments.
func (c *Command) validate(args []string) error {
	if len(args) != len(c.Args) {
		return fmt.Errorf("it needs %s: %s", counted(len(c.Args), "argument"), c.Usage())
	}
	if c.check == nil {
		return nil
	}
	return c.check(args)
}

// checkReason refuses a call without a reason when the command needs one.
func (c *Command) checkReason(call Call) error {
	if c.needsReason && strings.TrimSpace(call.Reason) == "" {
		return errors.New(`say why with --reason, for the audit log, such as --reason "lost phone, ticket 123"`)
	}
	return nil
}

// errInterrupted answers a command that ended before it changed anything.
const errInterrupted = "interrupted before it changed anything"

// do runs the command.
func (c *Command) do(ctx context.Context, e *Env, call Call) Answer {
	var a Answer
	err := c.validate(call.Args)
	if err == nil {
		err = c.checkReason(call)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = c.run(ctx, e, call, &a)
	}
	var q question
	var api *authz.AuthError
	switch {
	case err == nil:
		return a
	case errors.As(err, &q):
		return Answer{Notes: q.before, Question: q.text, Word: q.word, Asks: q.asks}
	case errors.Is(err, context.Canceled):
		a.Error = errInterrupted
	case errors.Is(err, context.DeadlineExceeded):
		a.Error = "it took too long, and has changed nothing"
	case errors.As(err, &api):
		a.Error = api.Message
	default:
		a.Error = strings.ReplaceAll(strings.TrimSpace(err.Error()), "\n", "; ")
	}
	return a
}

// Commands are all of them, in the order of the help.
var Commands = []*Command{
	{
		Name: "version", Summary: "print the version, as meshi --version",
	},
	{
		Name: "token show", Args: []string{roleArg}, needs: needsTokens, check: checkRole, run: tokenShow, file: tokenFile,
		Summary:    "print the shared token of a role",
		Details:    "Where people sign in with accounts of their own, there is none until somebody makes one for a script: meshi token rotate admin.",
		Kubernetes: `kubectl -n meshi-system get secret meshi-api-tokens -o jsonpath='{.data.ROLE}' | base64 -d`,
	},
	{
		Name: "token rotate", Args: []string{roleArg}, needs: needsTokens, check: checkRole, run: tokenRotate, yes: true,
		Summary: "make a new shared token for a role; the old one ends within seconds",
		Details: "The sessions that were made with the old token end with it. A role that had no token, and was off, is on then.",
		Kubernetes: `kubectl -n meshi-system patch secret meshi-api-tokens --type merge -p ` +
			`"{\"stringData\": {\"ROLE\": \"$(openssl rand -hex 32)\"}}"`,
	},
	{
		Name: "user list", needs: needsObjects, run: userList, signIn: true,
		Summary:    "list the users with their states and roles",
		Kubernetes: `kubectl -n meshi-system get meshiusers`,
	},
	{
		Name: "user initial-password", needs: needsObjects, run: userInitialPassword, signIn: true,
		Summary:    "print the first administrator's one-time password while it is valid",
		Details:    "Once it was used or has run out, meshi user reset-password makes a new one.",
		Kubernetes: `kubectl -n meshi-system get secret meshi-auth-bootstrap -o jsonpath='{.data.password}' | base64 -d`,
	},
	{
		Name: "user reset-password", Args: []string{"NAME"}, needs: needsObjects, run: userResetPassword, signIn: true,
		yes: true, resetMFA: true, reason: true, needsReason: true,
		Summary: "give a local user a new one-time password and print it",
		Details: "The user's sessions end, and a lockout too, and a user who was inactive can sign in again. " +
			"Check that the person who asks is the user: meshi cannot.",
		Kubernetes: `kubectl -n meshi-system annotate meshiuser NAME ` +
			`auth.meshi.zhurko.de/credential-reset='{"id":"<a new one>","reason":"<why>"}'` + "\n  " +
			`kubectl -n meshi-system get secret meshi-auth-resets-$(kubectl -n meshi-system get meshiuser NAME -o jsonpath='{.metadata.uid}') ` +
			`-o jsonpath='{.data.password}' | base64 -d`,
	},
	{
		Name: "user enable", Args: []string{"NAME"}, needs: needsObjects, run: userEnable, signIn: true, reason: true,
		Summary:    "let a disabled or inactive user sign in again",
		Kubernetes: `kubectl -n meshi-system patch meshiuser NAME --type merge -p '{"spec":{"disabled":false}}'`,
	},
	{
		Name: "secret set", Args: []string{"NAME", "KEY"}, needs: needsObjects, check: checkSecret, run: secretSet, yes: true,
		input:   "the value, as in: meshi secret set NAME KEY < file",
		Summary: "write a value from the standard input into a Secret for auth.yaml's clientSecretRef",
		Details: "The Secret is in meshi's own namespace, and is made when it does not exist. " +
			"One line break at the end does not count. meshi uses a new value within 5 minutes.",
		Kubernetes: `kubectl -n meshi-system create secret generic NAME --from-file=KEY=<file> --dry-run=client -o yaml | kubectl apply -f -`,
	},
	{
		Name: "host forget-key", Args: []string{"NAMESPACE/NAME"}, needs: needsObjects, check: checkHost, run: hostForgetKey, yes: true,
		Summary: "forget the SSH host key that meshi has recorded for a server",
		Details: "For a server that was installed again outside meshi: the next login records the key that it finds. " +
			"When nobody has installed it again, find out first who answers there.",
		Kubernetes: `kubectl -n NAMESPACE patch meshihost NAME --subresource=status --type=json ` +
			`-p '[{"op": "remove", "path": "/status/inspection/hostKey"}]'`,
	},
	{
		Name: "keyring rotate", needs: needsObjects, run: keyringRotate, yes: true,
		Summary:    "make new session keys; every session ends",
		Details:    "For when the keys may be in other hands. meshi changes them by itself from time to time, and then no session ends.",
		Kubernetes: `kubectl -n meshi-system delete secret meshi-auth-keyring && kubectl -n meshi-system delete meshisessions --all`,
	},
	{
		Name: "database backup", Args: []string{fileArg}, needs: needsFile, run: databaseBackup,
		Summary:    "write a copy of the database to a new file, also while meshi runs",
		Details:    "The key of the secrets in it is not in the copy: keep the key file too, in another place. With a database on a PostgreSQL server, it prints the line for pg_dump instead.",
		Kubernetes: noDatabase,
	},
	{
		Name: "database restore", Args: []string{fileArg}, needs: needsStopped, run: databaseRestore, yes: true, makesDatabase: true,
		stopped:    func(Files) string { return "this puts another database in its place" },
		Summary:    "put a backup in the place of the database, while meshi is stopped",
		Details:    "It checks the backup and its key first, and keeps the database until now beside it. With a database on a PostgreSQL server, it prints the steps with pg_restore instead.",
		Kubernetes: noDatabase,
	},
	{
		Name: "database rotate-key", needs: needsObjects, run: databaseRotateKey, yes: true, newKey: true,
		Summary: "encrypt the secrets with a new key, and remove the old one",
		Details: "Backups from before need the old key: keep a copy of the key file with them first. " +
			"With a database on a PostgreSQL server it takes two runs, as each machine has a copy of the key file. The first one adds a new key to the file here, which you then copy to the others. " +
			"The second one, on any machine, has the new key seal, and refuses that while a meshi is connected that lacks it. The old key stays in the files until you take it out. " +
			"The command says each time which run it is, and what comes next; after one that was cut off, it goes on.",
		Kubernetes: noDatabase,
	},
	{
		Name: "database forget-key", needs: needsStopped, run: databaseForgetKey, yes: true, newKey: true, makesKey: true, stopped: usesKey,
		Summary: "delete what only a lost key can open, and take a new key, while meshi is stopped",
		Details: "For a key file that is gone, with every copy of it: meshi does not start then. Accounts, hosts, notes, prices, history and users stay. " +
			"What the key has encrypted goes, and has to be entered anew: ISP credentials, SSH keys and passwords, the passwords and second factors of users, client secrets. " +
			"The command lists it by name first, and refuses when the key file has the key, or belongs to another database. " +
			"A copy of the database until now is kept beside it. For a backup without its key, put a copy of the backup in the place of the database yourself. " +
			"With a database on a PostgreSQL server, every machine with a meshi has a copy of the key file: look there first, also on one that is switched off. " +
			"The command refuses while a meshi is connected, says which one has the key, and prints the line for a dump, as it keeps no copy. The new key file goes to every machine before its meshi starts.",
		Kubernetes: noDatabase,
	},
	{
		Name: "database check", needs: needsFile, run: databaseCheck,
		Summary:    "look at the whole database, its version, its keys and its size",
		Kubernetes: noDatabase,
	},
}

// noDatabase is Command.Kubernetes of the commands for the database.
const noDatabase = "nothing: Kubernetes keeps what meshi has, and its backup has meshi's objects and Secrets"

// find returns the command of that name.
func find(name string) *Command {
	for _, c := range Commands {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// counted is n and the word for that many.
func counted(n int, one string) string {
	switch n {
	case 0:
		return "no " + one + "s"
	case 1:
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// when is a time for people.
func when(t time.Time) string { return t.Local().Format("2006-01-02 15:04 MST") }
