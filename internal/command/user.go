// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/controllers"
	"github.com/ofzhur/meshi/internal/auth/local"
)

func userList(ctx context.Context, e *Env, _ Call, a *Answer) error {
	users, err := e.Local.Users(ctx)
	if err != nil {
		return err
	}
	switch {
	case e.NoAuthConfig && e.SignIn == SignInAccounts:
		a.note("If meshi is started with --auth-config, name the file here too: the roles that it gives are missing here.")
	case e.NoAuthConfig:
		a.note("meshi is stopped, and nobody has named its auth.yaml (--auth-config). Without it, the roles that the file gives are missing here, and users count as inactive after %d days without a sign-in.",
			int(e.Local.Settings().InactiveAfter.Hours()/24))
	}
	if len(users) == 0 {
		a.note("There are no users.")
		return nil
	}
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 3, ' ', 0)
	_, _ = fmt.Fprintln(w, "NAME\tSTATE\tROLES\tSIGNS IN WITH\tLAST SIGN-IN")
	for _, u := range users {
		with, last := "a password", "never"
		if x := u.User.Spec.External; x != nil {
			with = x.Provider
		}
		if s := u.User.Status.LastSignIn; s != nil {
			last = when(s.Time.Time)
		}
		roles := controllers.AccessText(authz.Grants{Roles: u.Roles})
		if roles == "" {
			roles = "none"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", u.User.Name, u.State, roles, with, last)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	a.Output += b.String()
	return nil
}

func userInitialPassword(ctx context.Context, e *Env, _ Call, a *Answer) error {
	if e.SignIn == SignInTokens {
		return errors.New(tokensHere("there is no one-time password"))
	}
	p, err := e.Local.InitialPassword(ctx)
	if none := (*local.NoInitialPasswordError)(nil); errors.As(err, &none) {
		if !e.NoAuthConfig { // which may give somebody the right
			lost, lostErr := e.Local.LostAccess(ctx)
			if lostErr != nil {
				return lostErr
			}
			if lost != "" {
				a.note("%s.", lost)
			}
		}
		if none.Username == "" && e.SignIn == SignInUnknown {
			return fmt.Errorf("%w. If meshi is started with one, name it here too (--auth-config). If people sign in with the shared tokens: 'meshi token show admin'", err)
		}
		if none.Username == "" {
			return fmt.Errorf("%w. meshi user list shows who is there, and this makes a one-time password for one of them: %s", err, resetHint("NAME"))
		}
		return fmt.Errorf("%w. This makes a new one: %s", err, resetHint(none.Username))
	}
	if err != nil {
		return err
	}
	a.line("%s", p.Password)
	a.note("This is the one-time password of %s%s. Whoever signs in with it then chooses a password of their own.", p.Username, validUntil(p.ExpiresAt))
	return nil
}

func userResetPassword(ctx context.Context, e *Env, c Call, a *Answer) error {
	switch {
	case e.SignIn == SignInTokens:
		return errors.New(tokensHere("there is no password to reset"))
	case e.SignIn == SignInUnknown:
		return errors.New("the rules for passwords are in auth.yaml, and meshi is stopped: name the file with --auth-config")
	case !e.Local.Settings().Enabled:
		return errors.New("local users are off in auth.yaml (local.enabled), so there is no password to reset")
	}
	name := c.Args[0]
	if err := e.Local.CheckOperatorReset(ctx, name); err != nil {
		return err
	}
	if !c.Yes {
		second := ""
		if c.ResetMFA {
			second = ", the second factor has to be set up again"
		}
		return ask("the password of %s stops working%s, and every session of %s ends", name, second, name)
	}
	p, err := e.Local.OperatorReset(ctx, local.OperatorChange{Name: name, Reason: c.reason(), Actor: c.actor()}, c.ResetMFA)
	if err != nil {
		return err
	}
	a.line("%s", p.Password)
	a.note("This is the one-time password of %s%s. Whoever signs in with it then chooses a new one. The sessions of %s have ended.", name, validUntil(p.ExpiresAt), name)
	switch {
	case c.ResetMFA:
		a.note("The second factor and the recovery codes are gone.")
	case p.User.Status.MFA != nil && p.User.Status.MFA.TOTP:
		a.note("The second factor stays. If it is lost too, add --reset-mfa.")
	}
	if p.Reactivated {
		a.note("%s was inactive after a long time without a sign-in, and can sign in again.", name)
	}
	if e.NoAuthConfig {
		a.note("If meshi is started with --auth-config, name the file here too: its rules for passwords may be others.")
	}
	if p.User.Spec.Disabled {
		a.note("%s is disabled, and cannot sign in before: meshi user enable %s", name, name)
	}
	return nil
}

// resetHint is the command for a new password, with what a person has to
// fill in.
func resetHint(name string) string { return "meshi user reset-password " + name + " --reason WHY" }

// tokensHere is an error, what, of a command for people where the shared
// tokens are the way to sign in.
func tokensHere(what string) string {
	return "people sign in with the shared tokens here, so " + what + ": 'meshi token show admin' prints the token. For accounts with a password and a second factor, start meshi with --sign-in=two-factor where it listens on 127.0.0.1 only; where other machines reach it, put HTTPS in front of it, and say in an auth.yaml how people sign in (--auth-config)"
}

func validUntil(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return ", valid until " + when(t)
}

func userEnable(ctx context.Context, e *Env, c Call, a *Answer) error {
	if e.SignIn == SignInUnknown {
		return errors.New("auth.yaml says when a user is inactive (users.inactiveAfter), and meshi is stopped: name the file with --auth-config")
	}
	name := c.Args[0]
	was, now, err := e.Local.OperatorEnable(ctx, local.OperatorChange{Name: name, Reason: c.reason(), Actor: c.actor()})
	if len(was) > 0 {
		words := make([]string, len(was))
		for i, s := range was {
			words[i] = strings.ToLower(string(s))
		}
		a.line("%s was %s and can sign in again.", name, strings.Join(words, " and "))
	}
	if err != nil {
		return err
	}
	if len(was) == 0 {
		a.line("%s is neither disabled nor inactive: nothing has changed.", name)
	}
	switch now {
	case authv1alpha1.UserLocked:
		until := ""
		var u authv1alpha1.MeshiUser
		if err := e.Reader.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: name}, &u); err == nil && u.Status.LockedUntil != nil {
			until = " until " + when(u.Status.LockedUntil.Time)
		}
		a.note("%s is locked%s after failed sign-ins. A new one-time password ends that: %s", name, until, resetHint(name))
	case authv1alpha1.UserNoCredentials:
		a.note("%s has no password yet: %s", name, resetHint(name))
	}
	return nil
}
