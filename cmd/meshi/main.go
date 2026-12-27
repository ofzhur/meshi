// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Command meshi is CAPSHI, the Cluster API infrastructure provider
// "meshi": the controllers that keep the inventory of the ISP accounts'
// servers, the inventory API and the web UI, in one process.
//
//	meshi --leader-elect --tokens-dir /etc/meshi/tokens
//
// With --auth-config, and publicURL in that auth.yaml, it also serves
// sign-in sessions: identity providers, local users and role bindings,
// kept in --system-namespace (the pod's namespace):
//
//	meshi --leader-elect --auth-config /etc/meshi/auth/auth.yaml --allowed-hosts meshi.example.com
//
// It reads the cluster from the usual places (--kubeconfig, $KUBECONFIG,
// the pod's service account). With --database, or $MESHI_DATABASE, it
// looks at none of them: it keeps everything in a database of its own, in
// one file, and needs no Kubernetes. People then sign in with a password and
// the code of an app, unless --sign-in or --auth-config says otherwise, or
// the database is from before that:
//
//	meshi --database sqlite:/var/lib/meshi/meshi.db
//
// The database may be on a PostgreSQL server, too, for several meshis at once:
//
//	meshi --database postgres://meshi@db.example.com/meshi --database-password-file /etc/meshi/db-password --database-key-file /var/lib/meshi/meshi.key
//
// With a command in front of the flags, it does one thing on such a
// database, whether the server runs or not (internal/command):
//
//	meshi user initial-password --database sqlite:/var/lib/meshi/meshi.db
//
// Commands: meshi help, and docs/reference.md. Flags: meshi -h, and
// docs/design.md. The audit log goes to stderr, one JSON line per event
// (logger "audit").
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/go-logr/logr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/ofzhur/meshi/internal/command"
	"github.com/ofzhur/meshi/internal/manager"
	"github.com/ofzhur/meshi/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// authUsage is the help's paragraph on authentication.
const authUsage = `Authentication: in auth mode token (the default) the API takes the shared
tokens of --tokens-dir. With --database, people sign in with a password and
the code of an app (see Storage). --auth-config names auth.yaml; when it sets
publicURL, people also sign in with identity providers, local users or a
shared token, and role bindings give them their roles. The users, role
bindings, sessions and sign-in Secrets are kept in --system-namespace.
--allowed-hosts and --trusted-proxies apply in both auth modes;
--proxy-user-header only in auth mode none, behind a trusted proxy.
`

// databaseUsage is the help's paragraph on --database.
const databaseUsage = `Storage: meshi keeps everything in the Kubernetes cluster it runs in or that
--kubeconfig names. With --database sqlite:<file> it needs no Kubernetes and
keeps everything in that file. It then listens on 127.0.0.1 only, unless the
--...-bind-address flags say otherwise, and makes at the first start what is
missing: the database, its key file (--database-key-file), and the first
administrator, whose one-time password 'meshi user initial-password' prints.
--sign-in says how people sign in: two-factor, which is the default of a new
database, password, or token. With token meshi makes two shared tokens, in the
directory tokens beside the database. That is also the default of a database
from before --sign-in, and where meshi listens on an address in the network:
http does not keep a password from there. --tokens-dir, --auth-config and
--auth-mode none say how people sign in too. --kubeconfig and --leader-elect do
not go with a database.

With --database postgres://<role>@<host>/<database> it keeps everything there,
on a PostgreSQL server, and several meshis can work on it: one acts, and all
serve the API and the UI. Each needs the same key file, which the first start
makes and --database-key-file has to name. --database-password-file names the
file with the password, which is never written into --database. The first start
makes the tables in the empty database, and with --sign-in=token the shared
tokens there. The connection has TLS with a checked certificate, unless the URL
says otherwise with ?sslmode=.
`

// commandUsage is the help's paragraph on the commands.
const commandUsage = `Commands: for a meshi with --database there are commands that show and change
what kubectl does on Kubernetes, such as meshi user initial-password, or
meshi database backup. They work while meshi runs, and while it is stopped.
meshi help lists them.
`

// run is meshi's main, returning the exit code.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if command.Given(args) {
		return runCommand(args, stdin, stdout, stderr)
	}
	fs := flag.NewFlagSet("meshi", flag.ContinueOnError)
	fs.SetOutput(stderr)
	opts := manager.DefaultOptions()
	opts.AuditLog = stderr
	opts.BindFlags(fs)
	zapOpts := zap.Options{}
	zapOpts.BindFlags(fs)
	showVersion := fs.Bool("version", false, "print the version and exit")
	// --kubeconfig, which ctrl.GetConfig reads.
	config.RegisterFlags(fs)
	usage := func() {
		fmt.Fprintf(stderr, "Usage: meshi [flags]\n       meshi <command> [arguments] [flags]\n\nmeshi %s: CAPSHI, the Cluster API infrastructure provider meshi (controllers, inventory API and web UI).\n\n%s\n%s\n%s\nFlags:\n", version.Version, databaseUsage, authUsage, commandUsage)
		fs.SetOutput(stderr)
		fs.PrintDefaults()
	}
	// The package writes its error itself otherwise, with whatever it is about.
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			usage()
			return 0
		}
		if command.Repeatable(args, err.Error()) {
			fmt.Fprintln(stderr, err)
		} else {
			fmt.Fprintf(stderr, "meshi: there is a flag, or a value of one, that it does not take. %s\n", command.NotRepeated)
		}
		usage()
		return 2
	}
	if fs.NArg() > 0 {
		hint := ""
		if command.Known(fs.Arg(0)) {
			hint = ". The flags go after the command, as in: meshi token show admin --database sqlite:<file>"
		}
		if command.Repeatable(args, fs.Args()...) {
			fmt.Fprintf(stderr, "meshi: unexpected arguments: %v%s\n", fs.Args(), hint)
		} else {
			fmt.Fprintf(stderr, "meshi: there is an argument that it does not take. %s%s\n", command.NotRepeated, hint)
		}
		return 2
	}
	if *showVersion {
		fmt.Fprintln(stdout, version.Version)
		return 0
	}
	err := opts.CompleteFlags(fs, os.Getenv)
	if err == nil {
		_, err = opts.Complete()
	}
	if err != nil {
		fmt.Fprintf(stderr, "meshi: %v\n", err)
		return 2
	}

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&zapOpts), zap.WriteTo(stderr)))
	log := ctrl.Log.WithName("meshi")
	if opts.Database != "" {
		return runOnDatabase(ctrl.SetupSignalHandler(), opts, log, stderr)
	}
	cfg, err := ctrl.GetConfig()
	if err != nil {
		log.Error(err, "reading the cluster's configuration")
		return 1
	}
	ctx := ctrl.SetupSignalHandler()
	if err := manager.Run(ctx, cfg, opts); err != nil {
		log.Error(err, "meshi stopped")
		return 1
	}
	return 0
}

// runOnDatabase runs meshi until ctx ends with everything in --database,
// and returns the exit code. Why a database does not open is one line for
// the person who typed the command. The database is closed last, when
// nothing writes to it any more.
func runOnDatabase(ctx context.Context, opts manager.Options, log logr.Logger, stderr io.Writer) int {
	db, err := manager.OpenDatabase(ctx, opts)
	if err != nil && ctx.Err() != nil {
		log.Info("stopped before the database was open")
		return 0
	}
	if err != nil {
		fmt.Fprintf(stderr, "meshi: %s\n", strings.ReplaceAll(err.Error(), "\n", "; "))
		return 1
	}
	err = db.Run(ctx, opts)
	if err = errors.Join(err, db.Close()); err != nil {
		log.Error(err, "meshi stopped")
		return 1
	}
	return 0
}
