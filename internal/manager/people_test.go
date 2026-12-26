// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ofzhur/meshi/internal/apiserver"
)

// TestPeopleSetupInOwnNamespace: the chart refuses people while new ISP accounts
// go to the namespace that meshi runs in, so whoever reads its value hears that
// too.
func TestPeopleSetupInOwnNamespace(t *testing.T) {
	old := namespaceFile
	t.Cleanup(func() { namespaceFile = old })
	for _, c := range []struct {
		pod  string // "": not in a pod
		args []string
		want bool
	}{
		{"default", nil, true},
		{"meshi-system", nil, false},
		{"meshi-system", []string{"--default-namespace=meshi-system"}, true},
		{"infra", []string{"--watch-namespaces=infra,team-a"}, true},
		{"", nil, false},
	} {
		namespaceFile = filepath.Join(t.TempDir(), "namespace")
		if c.pod != "" {
			if err := os.WriteFile(namespaceFile, []byte(c.pod+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		opts, err := completed(t, "", append([]string{"--tokens-dir=/etc/meshi/tokens"}, c.args...)...)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := opts.peopleSetup(), (apiserver.PeopleSetup{How: apiserver.PeopleByChart, OwnNamespace: c.want}); got != want {
			t.Errorf("in %q with %v: %+v, want %+v", c.pod, c.args, got, want)
		}
	}
}

// TestPeopleSetup: what meshi tells whoever is there with the shared admin
// token fits how it runs. The flag that it names is taken, beside the others
// that are there, and people sign in then.
func TestPeopleSetup(t *testing.T) {
	by := func(how string) apiserver.PeopleSetup { return apiserver.PeopleSetup{How: how} }
	for _, c := range []struct {
		name      string
		container bool
		args      []string
		// noted is what the database notes.
		noted string
		want  apiserver.PeopleSetup
	}{
		{name: "a database from before", args: []string{aDatabase}, want: by(apiserver.PeopleByFlag)},
		{name: "one that notes the tokens", args: []string{aDatabase}, noted: SignInToken, want: by(apiserver.PeopleByFlag)},
		{name: "another port", args: []string{aDatabase, "--api-bind-address=[::1]:9000"}, want: by(apiserver.PeopleByFlag)},
		{name: "a tokens directory", args: []string{aDatabase, "--tokens-dir=/t"}, want: by(apiserver.PeopleByFlag)},
		{name: "--sign-in=token", args: []string{aDatabase, "--sign-in=token"}, want: apiserver.PeopleSetup{How: apiserver.PeopleByFlag, Replaces: "--sign-in=token"}},
		{name: "a container", container: true, args: []string{aDatabase, "--api-bind-address=:8080"}, want: apiserver.PeopleSetup{How: apiserver.PeopleByFlag, Container: true}},
		{name: "all addresses", args: []string{aDatabase, "--api-bind-address=:8080"}, want: by(apiserver.PeopleOverHTTPS)},
		{name: "an address in the network", args: []string{aDatabase, "--api-bind-address=192.0.2.7:8080"}, want: by(apiserver.PeopleOverHTTPS)},
		{name: "a name in the network", args: []string{aDatabase, "--allowed-hosts=meshi.example.com"}, want: by(apiserver.PeopleOverHTTPS)},
		{name: "a container with a name in the network", container: true, args: []string{aDatabase, "--api-bind-address=:8080", "--allowed-hosts=meshi.example.com"}, want: by(apiserver.PeopleOverHTTPS)},
		{name: "another loopback address", args: []string{aDatabase, "--api-bind-address=127.0.0.2:8080"}, want: by(apiserver.PeopleOverHTTPS)},
		{name: "an auth.yaml", args: []string{aDatabase, "--auth-config=/a/auth.yaml"}, want: by(apiserver.PeopleInFile)},
		{name: "people", args: []string{aDatabase}, noted: SignInTwoFactor},
		{name: "people without a second factor", args: []string{aDatabase, "--sign-in=password"}},
		{name: "nobody signs in", args: []string{aDatabase, "--auth-mode=none"}},
		{name: "on Kubernetes", args: []string{"--tokens-dir=/etc/meshi/tokens"}, want: by(apiserver.PeopleByChart)},
		{name: "on Kubernetes with an auth.yaml", args: []string{"--tokens-dir=/etc/meshi/tokens", "--auth-config=/etc/meshi/auth/auth.yaml", "--system-namespace=meshi-system"}, want: by(apiserver.PeopleInFile)},
		{name: "on Kubernetes behind a proxy", args: []string{"--auth-mode=none"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			settled := func(args []string) Options {
				t.Helper()
				opts, err := completed(t, "", args...)
				if c.container {
					opts, err = inContainer(t, args...)
				}
				if err != nil {
					t.Fatalf("%v: %v", args, err)
				}
				if opts.Database != "" {
					s, err := opts.decideSignIn(c.noted)
					if err != nil {
						t.Fatal(err)
					}
					opts.builtIn = s.settings
				}
				return opts
			}
			got := settled(c.args).peopleSetup()
			if got != c.want {
				t.Fatalf("%+v, want %+v", got, c.want)
			}
			if got.How != apiserver.PeopleByFlag {
				return
			}
			args := slices.DeleteFunc(slices.Clone(c.args), func(a string) bool { return a == got.Replaces })
			with := settled(append(args, "--sign-in=two-factor"))
			if with.builtIn == nil || !with.builtIn.MFARequired() || with.place().network {
				t.Errorf("with the flag: %+v at %+v", with.builtIn, with.place())
			}
		})
	}
}
