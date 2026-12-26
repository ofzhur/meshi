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
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/config/crd"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/command"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/kubernetes"
	"github.com/ofzhur/meshi/internal/sqlstore"
	"github.com/ofzhur/meshi/internal/version"
)

// commandFlags are the flags of meshi that its commands take too, and what
// they mean there.
var commandFlags = []commandFlag{
	{"database", "the database of meshi: sqlite:<file> (default: $" + DatabaseVariable + ", then that of meshi's service in " + command.SettingsFile + "). A running meshi is found with it, and knows its own other files"},
	{"database-key-file", "the key file of the database (default: the database's file with .key after it)"},
	{"tokens-dir", "directory of the token files admin and viewer (default: " + tokensName + ", beside the database)"},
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
	file, err := opts.databaseFile()
	if err != nil {
		return nil, err
	}
	files := opts.commandFiles(file)
	files.DefaultTokensDir = opts.defaultTokens && opts.settingsFile == ""
	rec := audit.NewRecorder(opts.auditLog(), audit.RecorderOptions{})
	crds, err := fs.Sub(crd.Bases, "bases")
	if err != nil {
		return nil, err
	}
	store := sqlstore.Options{CRDs: crds, Log: opts.logger().WithName("database")}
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

// openForCommand opens the database of a meshi that does not run.
func openForCommand(ctx context.Context, f *sqlstore.File, files command.Files, opts Options, with sqlstore.Options, rec audit.Recorder) (*command.Env, func() error, error) {
	// Before the database: a newer meshi brings that up to date.
	var settings *config.Config
	if opts.AuthConfig != "" {
		var err error
		if settings, err = config.Load(opts.AuthConfig); err != nil {
			return nil, nil, fmt.Errorf("reading --auth-config %s: %w", opts.AuthConfig, err)
		}
	}
	// Each database that a meshi has opened has a key file: when there is
	// none of this name, the name is wrong.
	with.KeyFile, with.KeyFileMustExist = files.KeyFile, true
	with.First = opts.firstObjects() // of a file without tables
	store, err := f.Open(ctx, with)
	if err != nil {
		return nil, nil, err
	}
	env, err := func() (*command.Env, error) {
		scheme, err := NewScheme()
		if err != nil {
			return nil, err
		}
		c, err := client.New(store.RESTConfig(filepath.Base(os.Args[0])), client.Options{Scheme: scheme})
		if err != nil {
			return nil, err
		}
		env, err := commandEnv(opts, c, c, rec, opts.logger())
		if err != nil {
			return nil, err
		}
		env.Files, env.Database, env.Store = files, f.Name(), store
		env.NoAuthConfig = settings == nil && opts.settingsFile == ""
		env.SignIn = command.SignInFile
		if settings == nil {
			if env.SignIn, settings, err = opts.signInForCommand(ctx, c); err != nil {
				return nil, err
			}
		}
		return env, env.Local.SetConfig(settings)
	}()
	if err != nil {
		return nil, nil, errors.Join(err, store.Close())
	}
	return env, store.Close, nil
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
