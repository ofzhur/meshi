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

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/inprocess"
)

func checkRole(args []string) error {
	if !slices.Contains(token.Roles, authz.Role(args[0])) {
		return fmt.Errorf("%q has no shared token: name the role %s or %s", args[0], authz.RoleAdmin, authz.RoleViewer)
	}
	return nil
}

// sharedTokens are the shared tokens, in files or in the database.
type sharedTokens interface {
	// where names the place of role's token, after an "in".
	where(role authz.Role) string
	// has says whether role has one. The error says that they are there, and
	// that nobody can read them.
	has(ctx context.Context, role authz.Role) (bool, error)
	show(ctx context.Context, role authz.Role) (string, error)
	replace(ctx context.Context, role authz.Role) (had bool, err error)
	// end says how somebody takes a token away again.
	end(role authz.Role) string
}

func (e *Env) tokens() (sharedTokens, error) {
	switch {
	case e.TokensDir != "":
		return fileTokens{token.Files{Dir: e.TokensDir}}, nil
	case e.Tokens != nil:
		return secretTokens{*e.Tokens, e.Client}, nil
	}
	return nil, errors.New("this meshi has no shared tokens: --tokens-dir is empty, or --auth-mode is none")
}

type fileTokens struct{ token.Files }

func (f fileTokens) where(role authz.Role) string { return "the file " + f.Where(role) }

func (f fileTokens) has(_ context.Context, role authz.Role) (bool, error) { return f.Has(role), nil }

func (f fileTokens) show(_ context.Context, role authz.Role) (string, error) { return f.Show(role) }

func (f fileTokens) replace(_ context.Context, role authz.Role) (bool, error) { return f.Replace(role) }

func (fileTokens) end(authz.Role) string { return "empty the file" }

type secretTokens struct {
	token.Secret
	client client.Client
}

func (secretTokens) where(authz.Role) string { return "the database, for every meshi on it" }

func (s secretTokens) has(ctx context.Context, role authz.Role) (bool, error) {
	return s.Has(ctx, role)
}

func (s secretTokens) show(ctx context.Context, role authz.Role) (string, error) {
	return s.Show(ctx, role)
}

func (s secretTokens) replace(ctx context.Context, role authz.Role) (bool, error) {
	return s.Replace(context.WithoutCancel(ctx), s.client, role)
}

func (secretTokens) end(role authz.Role) string {
	return fmt.Sprintf("run 'meshi token rotate %s' again, and tell nobody the new one", role)
}

// tokenFile is the file with the token of the role in args.
func tokenFile(files Files, args []string) string {
	if files.TokensDir == "" {
		return ""
	}
	return token.Files{Dir: files.TokensDir}.Where(authz.Role(args[0]))
}

func tokenShow(ctx context.Context, e *Env, c Call, a *Answer) error {
	tokens, err := e.tokens()
	if err != nil {
		return err
	}
	role := authz.Role(c.Args[0])
	text, err := tokens.show(ctx, role)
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
	tokens, err := e.tokens()
	if err != nil {
		return err
	}
	role := authz.Role(c.Args[0])
	has, unreadable := tokens.has(ctx, role)
	if unreadable != nil && !inprocess.IsUnreadable(unreadable) {
		return unreadable
	}
	switch {
	case c.Yes:
	case unreadable != nil:
		return ask("the shared tokens of both roles stop working, and only %s gets a new one: nobody can read them any more (%v)", role, unreadable)
	case has:
		return ask("the %s token until now stops working, wherever it is in use, and the sessions that were made with it end", role)
	case e.DefaultTokensDir:
		// The old token may be in other hands, and this would not end it.
		return ask("a new %s token goes into the directory %s, where the role has none. If meshi is started with --tokens-dir, its tokens are elsewhere and go on working: name that directory here too", role, e.TokensDir)
	}
	had, err := tokens.replace(ctx, role)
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
	a.line("The role %s has a new token, in %s.", role, tokens.where(role))
	if had {
		a.line("The one until now ends within %d seconds, and the sessions that were made with it.", int(token.DefaultCheckInterval.Seconds()))
	} else if !e.DefaultTokensDir {
		a.line("The role had none, and was off. It is on within %d seconds.", int(token.DefaultCheckInterval.Seconds()))
	}
	if e.DefaultTokensDir {
		a.note("meshi is stopped, and this is the directory that it uses without --tokens-dir. If it is started with that flag, its tokens are elsewhere, and the old one goes on working.")
	}
	a.line("To see it: meshi token show %s", role)
	if unreadable != nil {
		for _, other := range token.Roles {
			if other != role {
				a.note("Nobody could read the tokens until now, so that of the role %s is gone too: 'meshi token rotate %s' makes a new one.", other, other)
			}
		}
	}
	if e.SignIn == SignInAccounts {
		a.note("Whoever has it can do what the role %s can, over the API and on the sign-in page, without a password and a second factor. To end it, %s.", role, tokens.end(role))
	}
	return nil
}
