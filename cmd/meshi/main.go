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
// the pod's service account). Flags: meshi -h, and docs/design.md. The
// audit log goes to stderr, one JSON line per event (logger "audit").
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/ofzhur/meshi/internal/manager"
	"github.com/ofzhur/meshi/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// authUsage is the help's paragraph on authentication.
const authUsage = `Authentication: in auth mode token (the default) the API takes the shared
tokens of --tokens-dir. --auth-config names auth.yaml; when it sets
publicURL, people also sign in with identity providers, local users or a
shared token, and role bindings give them their roles. The users, role
bindings, sessions and sign-in Secrets are kept in --system-namespace.
--allowed-hosts and --trusted-proxies apply in both auth modes;
--proxy-user-header only in auth mode none, behind a trusted proxy.
`

// run is meshi's main, returning the exit code.
func run(args []string, stdout, stderr io.Writer) int {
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
	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage: meshi [flags]\n\nmeshi %s: CAPSHI, the Cluster API infrastructure provider meshi (controllers, inventory API and web UI).\n\n%s\nFlags:\n", version.Version, authUsage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "meshi: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if *showVersion {
		fmt.Fprintln(stdout, version.Version)
		return 0
	}
	if _, err := opts.Complete(); err != nil {
		fmt.Fprintf(stderr, "meshi: %v\n", err)
		return 2
	}

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&zapOpts), zap.WriteTo(stderr)))
	log := ctrl.Log.WithName("meshi")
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
