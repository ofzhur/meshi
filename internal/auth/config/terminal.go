// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package config

// logTerminals says in the log what it means that a configuration turns
// terminals on, or off after old had them on: it changes who may change
// access, which nobody would look for under that name.
func (w *Watcher) logTerminals(old, cfg *Config) {
	t := cfg.File.Terminal
	switch {
	case cfg.TerminalsEnabled():
		w.log.Info("terminals on hosts are on (terminal.enabled): the role admin opens a shell on a server, with a second factor. "+
			"Whoever cannot prove their second factor again opens none, and cannot change any more who may sign in and what they may do; "+
			"auth.yaml, meshi's commands and, on Kubernetes, kubectl still can",
			"maxDuration", formatDuration(t.MaxDuration.Duration), "idleTimeout", formatDuration(t.IdleTimeout.Duration))
	case t.Enabled:
		w.log.Info("terminal.enabled does nothing without publicURL: only people who signed in open terminals")
	case old != nil && old.TerminalsEnabled():
		w.log.Info("terminals on hosts are off (terminal.enabled); the open ones end")
	}
}

// unaskedWarning is the WARNING line of a provider that may take people in
// without a question when meshi asks for their second factor again
// (AnswersUnasked).
func (c *Config) unaskedWarning() string {
	const longer = "WARNING: the maxAuthAge of an identity provider is longer than sessions.codeValidFor: when meshi asks its people for the second factor again, the provider may answer from a sign-in of maxAuthAge ago, without asking them"
	if c.TerminalsEnabled() {
		return longer + ". While terminals are on, meshi does not take that for a second factor: these people open no terminal, and cannot change who may sign in"
	}
	return longer
}
