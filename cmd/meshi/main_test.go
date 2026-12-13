// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ofzhur/meshi/internal/version"
)

func TestRunFlags(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     []string
		code     int
		stdout   string
		stderrIn string
	}{
		{"version", []string{"--version"}, 0, version.Version + "\n", ""},
		{"help", []string{"-h"}, 0, "", "-watch-namespaces"},
		{"help names the zap flags", []string{"-h"}, 0, "", "-zap-log-level"},
		{"help names kubeconfig", []string{"-h"}, 0, "", "-kubeconfig"},
		{"unknown flag", []string{"--no-such-flag"}, 2, "", "flag provided but not defined: -no-such-flag"},
		{"arguments", []string{"serve"}, 2, "", "unexpected arguments: [serve]"},
		{"bad option", []string{"--auth-mode=basic"}, 2, "", `--auth-mode "basic": use token or none`},
		{"bad interval", []string{"--default-sync-interval=10s"}, 2, "", "--default-sync-interval 10s is shorter than 1m0s"},
		{"help names the auth config", []string{"-h"}, 0, "", "-auth-config"},
		{"help names the allowed hosts", []string{"-h"}, 0, "", "-allowed-hosts"},
		{"help names the trusted proxies", []string{"-h"}, 0, "", "-trusted-proxies"},
		{"help names the proxy user header", []string{"-h"}, 0, "", "-proxy-user-header"},
		{"help names the system namespace", []string{"-h"}, 0, "", "-system-namespace"},
		{"help explains sign-in", []string{"-h"}, 0, "", "when it sets\npublicURL, people also sign in"},
		{"bad allowed host", []string{"--allowed-hosts=https://meshi.example.com"}, 2, "", "--allowed-hosts: allowed host"},
		{"bad trusted proxy", []string{"--trusted-proxies=10.0.0.0/40"}, 2, "", "--trusted-proxies: trusted proxy"},
		{"proxy user header in auth mode token", []string{"--proxy-user-header=X-Forwarded-User"}, 2, "", "needs --auth-mode none"},
		{"bad system namespace", []string{"--system-namespace=Meshi"}, 2, "", `--system-namespace: "Meshi" is not a namespace name`},
		{"no tokens without auth config", []string{"--tokens-dir="}, 2, "", "it may be empty only with --auth-config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tc.args, &stdout, &stderr)
			if code != tc.code {
				t.Errorf("exit code %d, want %d (stderr: %s)", code, tc.code, stderr.String())
			}
			if tc.stdout != "" && stdout.String() != tc.stdout {
				t.Errorf("stdout %q, want %q", stdout.String(), tc.stdout)
			}
			if tc.stderrIn != "" && !strings.Contains(stderr.String(), tc.stderrIn) {
				t.Errorf("stderr does not have %q:\n%s", tc.stderrIn, stderr.String())
			}
		})
	}
}
