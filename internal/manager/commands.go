// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/config/crd"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/command"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/kubernetes"
	"github.com/ofzhur/meshi/internal/sqlstore"
	"github.com/ofzhur/meshi/internal/version"
)

// commandFlags are the flags of meshi that its commands take too, and what
// they mean there.
var commandFlags = []commandFlag{
	{"database", "the database of meshi: sqlite:<file>, or " + formPostgres + " for one on a PostgreSQL server (default: $" + DatabaseVariable + ", then that of meshi's service in " + command.SettingsFile + "). A running meshi is found with the file, and knows its own other files; with a PostgreSQL server, give the same flags as meshi has"},
	{"database-key-file", "the key file of the database (default: the database's file with .key after it; none with a PostgreSQL server)"},
	{"database-password-file", "file with the password for a database on a PostgreSQL server"},
	{"tokens-dir", "directory of the token files admin and viewer (default: " + tokensName + ", beside the database; with a PostgreSQL server the tokens are in the database)"},
	{"auth-config", "path of the auth.yaml that meshi is started with, if it is"},
	{"system-namespace", "meshi's own namespace (default: " + DatabaseSystemNamespace + ")"},
}

type commandFlag struct{ name, usage string }

// BindCommandFlags registers the flags on fs that meshi's commands share
// with the server.
func (o *Options) BindCommandFlags(fs *flag.FlagSet) {
	o.TokensDir = "" // a default that is for Kubernetes
	all := flag.NewFlagSet("", flag.ContinueOnError)
	o.BindFlags(all)
	for _, f := range commandFlags {
		fs.Var(all.Lookup(f.name).Value, f.name, f.usage)
	}
}

// CommandSite is the database of opts as meshi's commands need it: nil
// when opts name none. CompleteFlags comes before.
func CommandSite(opts Options) (*command.Site, error) {
	if opts.Database == "" {
		return nil, nil
	}
	opts, err := opts.Complete()
	if err != nil {
		return nil, err
	}
	rec := audit.NewRecorder(opts.auditLog(), audit.RecorderOptions{})
	crds, err := fs.Sub(crd.Bases, "bases")
	if err != nil {
		return nil, err
	}
	store := sqlstore.Options{CRDs: crds, Log: opts.logger().WithName("database")}
	if opts.onPostgres() {
		return postgresSite(opts, store, rec)
	}
	file, err := opts.databaseFile()
	if err != nil {
		return nil, err
	}
	files := opts.commandFiles(file)
	files.DefaultTokensDir = opts.defaultTokens && opts.settingsFile == ""
	return &command.Site{
		Database: file, Files: files, Settings: opts.settingsFile, Expected: opts.databaseFrom != "", Options: store, Audit: rec, Now: time.Now,
		Open: func(ctx context.Context, f *sqlstore.File, files command.Files) (*command.Env, func() error, error) {
			return openForCommand(ctx, f, files, opts, store, rec)
		},
	}, nil
}

// commandFiles are the files beside the database in file.
func (o Options) commandFiles(file string) command.Files {
	files := command.Files{KeyFile: absolute(o.databaseKeyFile(file))}
	if o.TokensDir != "" && o.AuthMode == apiserver.AuthModeToken {
		files.TokensDir = absolute(o.TokensDir)
	}
	if o.AuthConfig != "" {
		files.AuthConfig = absolute(o.AuthConfig)
	}
	return files
}

// authSettings are those in the auth.yaml that a command knows of, nil without
// one.
func (o Options) authSettings() (*config.Config, error) {
	if o.AuthConfig == "" {
		return nil, nil
	}
	settings, err := config.Load(o.AuthConfig)
	if err != nil {
		return nil, fmt.Errorf("reading --auth-config %s: %w", o.AuthConfig, err)
	}
	return settings, nil
}

// openForCommand opens the database of a meshi that does not run.
func openForCommand(ctx context.Context, f *sqlstore.File, files command.Files, opts Options, with sqlstore.Options, rec audit.Recorder) (*command.Env, func() error, error) {
	// Before the database: a newer meshi brings that up to date.
	settings, err := opts.authSettings()
	if err != nil {
		return nil, nil, err
	}
	// Each database that a meshi has opened has a key file: when there is
	// none of this name, the name is wrong.
	with.KeyFile, with.KeyFileMustExist = files.KeyFile, true
	with.First = opts.firstObjects() // of a file without tables
	store, err := f.Open(ctx, with)
	if err != nil {
		return nil, nil, err
	}
	env, err := opts.envOf(ctx, store, settings, rec)
	if err != nil {
		return nil, nil, errors.Join(err, store.Close())
	}
	env.Files, env.Database = files, f.Name()
	return env, store.Close, nil
}

// envOf is what a command works on that has opened store itself. settings are
// those in auth.yaml, nil without one.
func (o Options) envOf(ctx context.Context, store *sqlstore.Store, settings *config.Config, rec audit.Recorder) (*command.Env, error) {
	scheme, err := NewScheme()
	if err != nil {
		return nil, err
	}
	c, err := client.New(store.RESTConfig(filepath.Base(os.Args[0])), client.Options{Scheme: scheme})
	if err != nil {
		return nil, err
	}
	env, err := commandEnv(o, c, c, rec, o.logger())
	if err != nil {
		return nil, err
	}
	env.Store = store
	env.NoAuthConfig = settings == nil && o.settingsFile == ""
	env.SignIn = command.SignInFile
	if settings == nil {
		if env.SignIn, settings, err = o.signInForCommand(ctx, c); err != nil {
			return nil, err
		}
	}
	return env, env.Local.SetConfig(settings)
}

// postgresSite is CommandSite for a database on a server.
func postgresSite(opts Options, with sqlstore.Options, rec audit.Recorder) (*command.Site, error) {
	at, err := opts.postgres()
	if err != nil {
		return nil, err
	}
	files := opts.commandFiles("")
	with.Postgres, with.KeyFile, with.AsItIs, with.Lost = at, files.KeyFile, true, recordLosses(rec, at.String())
	site := &command.Site{Database: at.String(), Files: files, Settings: opts.settingsFile, Expected: opts.databaseFrom != "", Audit: rec, Now: time.Now}
	p := &command.Postgres{At: *at}
	check := sqlstore.ServerCheck{Postgres: *at, KeyFile: files.KeyFile, Lease: types.NamespacedName{Namespace: DatabaseSystemNamespace, Name: LeaderElectionID}, Log: with.Log}
	if opts.tokenSecret && opts.AuthMode == apiserver.AuthModeToken {
		p.Tokens = &token.Secret{Namespace: opts.SystemNamespace}
		check.Tokens = p.Tokens.Key()
	}
	p.Open = func(ctx context.Context) (*command.Env, func() error, error) {
		settings, err := opts.authSettings()
		if err != nil {
			return nil, nil, err
		}
		store, err := sqlstore.Open(ctx, with)
		if err != nil {
			return nil, nil, err
		}
		env, err := opts.envOf(ctx, store, settings, rec)
		if err != nil {
			return nil, nil, errors.Join(err, store.Close())
		}
		env.Files, env.Database, env.Postgres = files, at.String(), p
		if p.Tokens != nil {
			env.Tokens = &token.Secret{Reader: env.Reader, Namespace: p.Tokens.Namespace}
		}
		return env, store.Close, nil
	}
	p.Check = func(ctx context.Context) (*sqlstore.Report, error) { return sqlstore.CheckPostgres(ctx, check) }
	p.Connected = func(ctx context.Context) ([]string, error) { return sqlstore.ConnectedMeshis(ctx, *at, with.Log) }
	p.Lost = func(ctx context.Context, newKey string, kinds ...string) (*sqlstore.Lost, error) {
		return sqlstore.LostOnServer(ctx, check, newKey, kinds...)
	}
	p.Forget = func(ctx context.Context, lost *sqlstore.Lost, amendments ...sqlstore.Amendment) (*sqlstore.Forgotten, error) {
		return sqlstore.ForgetKeyOnServer(ctx, with, lost, amendments...)
	}
	p.Line = func(database, words string) string {
		if database == at.Database {
			return opts.commandLine(words)
		}
		if at.Password != "" {
			return fmt.Sprintf("meshi %s, with %s as the name of the database in the URL in $%s", words, database, DatabaseVariable)
		}
		o := opts
		other := *at
		other.Database = database
		o.Database = other.URL()
		return o.commandLine(words)
	}
	site.Postgres = p
	return site, nil
}

// signInForCommand is how people sign in to a meshi that does not run and has
// no auth.yaml that anybody has named, as its database notes. The settings are
// those that meshi has built in; their address and the second factor mean
// nothing to a command.
func (o Options) signInForCommand(ctx context.Context, c client.Reader) (command.SignIn, *config.Config, error) {
	noted, err := notedSignIn(ctx, c, o.SystemNamespace)
	switch {
	case err != nil:
		return "", nil, err
	case noted == SignInTwoFactor:
		settings, err := config.BuiltIn("http://"+databaseHost+DefaultAPIBindAddress, true)
		return command.SignInAccounts, settings, err
	case o.settingsFile == "":
		return command.SignInUnknown, nil, nil
	}
	return command.SignInTokens, nil, nil
}

// commandEnv is the part of an Env that works with objects. reader reads
// past every cache.
func commandEnv(opts Options, c client.Client, reader client.Reader, rec audit.Recorder, log logr.Logger) (*command.Env, error) {
	ns := opts.SystemNamespace
	ks, err := kubernetes.New(kubernetes.Options{Reader: reader, Writer: c, SystemNamespace: ns, Log: log.WithName("secrets")})
	if err != nil {
		return nil, err
	}
	store := secrets.NewRouter(map[secrets.Backend]secrets.Store{secrets.Kubernetes: ks})
	ring := keyring.New(keyring.Options{Store: store, Log: log.WithName("keyring"), Recorder: rec})
	users, err := local.New(local.Options{
		Namespace: ns, Client: c, APIReader: reader, Secrets: store, NameKey: ring, Recorder: rec, Log: log.WithName("local"), Hash: opts.passwordHash,
	})
	if err != nil {
		return nil, err
	}
	return &command.Env{
		Audit: rec, Now: time.Now, Reader: reader, Client: c, Namespace: ns, Local: users, Keyring: ring,
		Sessions: session.NewStore(session.Options{Namespace: ns, Client: c, APIReader: reader, Keys: ring, Recorder: rec, Log: log.WithName("sessions")}),
	}, nil
}

// commands takes meshi's commands while it runs. The commands share the
// sign-in's parts where there is one: its keys above all, which are in
// memory.
func (d *Database) commands(mgr ctrl.Manager, opts Options, stack *authStack, rec audit.Recorder, log logr.Logger) (*command.Server, error) {
	env, err := commandEnv(opts, mgr.GetClient(), mgr.GetAPIReader(), rec, log)
	if err != nil {
		return nil, err
	}
	srv := &command.Server{Env: env, Version: version.Version, Log: log}
	if stack != nil {
		env.Local, env.Keyring, env.Sessions = stack.local, stack.ring, stack.sessions
		srv.SignIn = stack.started
	}
	switch {
	case opts.AuthMode != apiserver.AuthModeToken:
		env.SignIn = command.SignInNobody
	case opts.AuthConfig != "":
		env.SignIn = command.SignInFile
	case opts.builtIn != nil:
		env.SignIn = command.SignInAccounts
	default:
		env.SignIn = command.SignInTokens
	}
	env.Files, env.Database, env.Store = opts.commandFiles(d.path), d.path, d.store
	env.KeyFile = d.keyFile
	return srv, nil
}
