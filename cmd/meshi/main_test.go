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
