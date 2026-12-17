// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"flag"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	uberzap "go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/ofzhur/meshi/internal/command"
	"github.com/ofzhur/meshi/internal/manager"
)

// settingsFile is where the commands look for the settings of meshi's
// service (a variable for the tests).
var settingsFile = command.SettingsFile

// runCommand runs one of meshi's commands, and returns the exit code. The
// first Ctrl-C lets it finish what it has begun, and the second ends it.
func runCommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop)
	opts := manager.DefaultOptions()
	opts.AuditLog = stderr
	opts.Logger = zap.New(zap.WriteTo(stderr), zap.RawZapOpts(uberzap.WrapCore(func(c zapcore.Core) zapcore.Core { return troubles{c} }))).WithName("meshi")
	m := command.Main{In: stdin, Out: stdout, Err: stderr, Flags: func(fs *flag.FlagSet) func() (*command.Site, error) {
		opts.BindCommandFlags(fs)
		return func() (*command.Site, error) {
			if err := opts.CompleteCommandFlags(fs, os.Getenv, settingsFile); err != nil {
				return nil, err
			}
			return manager.CommandSite(opts)
		}
	}}
	return m.Run(ctx, args)
}

// troubles is a log without the lines that say that all is well: the
// person who typed a command looks at its output.
type troubles struct{ zapcore.Core }

func (t troubles) With(f []zapcore.Field) zapcore.Core { return troubles{t.Core.With(f)} }

func (t troubles) Check(e zapcore.Entry, c *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if e.Level < zapcore.WarnLevel && !strings.HasPrefix(e.Message, "WARNING") {
		return c
	}
	return t.Core.Check(e, c)
}
