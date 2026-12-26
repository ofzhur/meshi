// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/token"
)

func checkRole(args []string) error {
	if !slices.Contains(token.Roles, authz.Role(args[0])) {
		return fmt.Errorf("%q has no shared token: name the role %s or %s", args[0], authz.RoleAdmin, authz.RoleViewer)
	}
	return nil
}

func (e *Env) tokens() (token.Files, error) {
	if e.TokensDir == "" {
		return token.Files{}, errors.New("this meshi has no shared tokens: --tokens-dir is empty, or --auth-mode is none")
	}
	return token.Files{Dir: e.TokensDir}, nil
}

// tokenFile is the file with the token of the role in args.
func tokenFile(files Files, args []string) string {
	if files.TokensDir == "" {
		return ""
	}
	return token.Files{Dir: files.TokensDir}.Where(authz.Role(args[0]))
}

func tokenShow(_ context.Context, e *Env, c Call, a *Answer) error {
	files, err := e.tokens()
	if err != nil {
		return err
	}
	role := authz.Role(c.Args[0])
	text, err := files.Show(role)
	if errors.Is(err, token.ErrNoToken) {
		err = e.noToken(err, role)
	}
	if err != nil && e.DefaultTokensDir {
		return fmt.Errorf("%w. If meshi is started with --tokens-dir, name that directory here too", err)
	}
	if err != nil {
		return err
	}
	a.line("%s", text)
	return nil
}

// noToken says to err, that role has no token, why that is so and which ways
// there are.
func (e *Env) noToken(err error, role authz.Role) error {
	const ways = "For a person, 'meshi user initial-password' prints the first administrator's one-time password. For a script, 'meshi token rotate %s' makes a token"
	switch e.SignIn {
	case SignInAccounts:
		return fmt.Errorf("%w. People sign in with accounts of their own here, so meshi has made none. "+ways, err, role)
	case SignInUnknown:
		return fmt.Errorf("%w. meshi makes none where people sign in with accounts of their own, as they do with a new database. "+ways, err, role)
	}
	return fmt.Errorf("%w. 'meshi token rotate %s' makes one", err, role)
}

func tokenRotate(ctx context.Context, e *Env, c Call, a *Answer) error {
	files, err := e.tokens()
	if err != nil {
		return err
	}
	role := authz.Role(c.Args[0])
	switch {
	case c.Yes:
	case files.Has(role):
		return ask("the %s token until now stops working, wherever it is in use, and the sessions that were made with it end", role)
	case e.DefaultTokensDir:
		// The old token may be in other hands, and this would not end it.
		return ask("a new %s token goes into the directory %s, where the role has none. If meshi is started with --tokens-dir, its tokens are elsewhere and go on working: name that directory here too", role, e.TokensDir)
	}
	had, err := files.Replace(role)
	outcome := audit.Success
	if err != nil {
		outcome = audit.Failure
	}
	e.Audit.Record(ctx, audit.Event{
		Event: audit.TokenRotated, Outcome: outcome, Actor: c.actor(),
		Target: &audit.Target{Kind: "Token", Name: string(role)}, Reason: c.reason(),
	})
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			err = fmt.Errorf("%w: the user who runs meshi needs the right to make files there", err)
		}
		return fmt.Errorf("writing a new token for %s: %w", role, err)
	}
	a.line("The role %s has a new token, in the file %s.", role, files.Where(role))
	if had {
		a.line("The one until now ends within %d seconds, and the sessions that were made with it.", int(token.DefaultCheckInterval.Seconds()))
	} else if !e.DefaultTokensDir {
		a.line("The role had none, and was off. It is on within %d seconds.", int(token.DefaultCheckInterval.Seconds()))
	}
	if e.DefaultTokensDir {
		a.note("meshi is stopped, and this is the directory that it uses without --tokens-dir. If it is started with that flag, its tokens are elsewhere, and the old one goes on working.")
	}
	a.line("To see it: meshi token show %s", role)
	if e.SignIn == SignInAccounts {
		a.note("Whoever has it can do what the role %s can, over the API and on the sign-in page, without a password and a second factor. To end it, empty the file.", role)
	}
	return nil
}
