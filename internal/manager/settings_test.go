// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"flag"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ofzhur/meshi/internal/command"
)

// TestParseSettings: an EnvironmentFile means for a command what it means
// for systemd.
func TestParseSettings(t *testing.T) {
	for text, want := range map[string]map[string]string{
		"":                               {},
		"# A=1\n ; B=2\n\n  C=3  \nno\n": {"C": "3"},
		"A=1\r\nB=2\r\n":                 {"A": "1", "B": "2"},
		"A=1\nA=2":                       {"A": "2"},
		"A=\nB=":                         {"A": "", "B": ""},
		"A = 1":                          {"A": "1"},
		"A=a=b # c":                      {"A": "a=b # c"},
		"A=$HOME/$(id)`id`":              {"A": "$HOME/$(id)`id`"},
		`A="a b " ` + "\nB='c\\d'":       {"A": "a b ", "B": `c\d`},
		`A="a \"b\" \c \$d"`:             {"A": `a "b" \c $d`},
		`A=--x "a b" 'c'`:                {"A": `--x "a b" 'c'`},
		"A=--x=1 \\\n  --y=2\nB=3":       {"A": "--x=1   --y=2", "B": "3"},
		"A=\"a\\\nb\nc\"\nB=1":           {"A": "ab\nc", "B": "1"},
		`A="a" 'b'c"`:                    {"A": `abc"`},
		`A=a\ `:                          {"A": "a "},
		"# a comment \\\nA=1":            {"A": "1"},
		`A="open`:                        {"A": "open"},
	} {
		if got := parseSettings(text); !maps.Equal(got, want) {
			t.Errorf("%q is %q, want %q", text, got, want)
		}
	}
}

// TestSplitWords: the words of $MESHI_ARGS in the service's command line.
func TestSplitWords(t *testing.T) {
	for args, want := range map[string][]string{
		"":                     nil,
		"  ":                   nil,
		" --a  --b=c\t\nd ":    {"--a", "--b=c", "d"},
		`--a="b c" 'd "e"' ""`: {"--a=b c", `d "e"`, ""},
		`a\ b "c\"d" 'open e`:  {"a b", `c"d`, "open e"},
	} {
		if got := splitWords(args); !slices.Equal(got, want) {
			t.Errorf("%q is %q, want %q", args, got, want)
		}
	}
}

// TestCommandSettings: without --database and $MESHI_DATABASE a command
// works on the database of meshi's service, with those of its flags that
// the command knows. What the person gives counts before that.
func TestCommandSettings(t *testing.T) {
	settings := filepath.Join(t.TempDir(), "meshi.env")
	const service = "# MESHI_DATABASE=sqlite:/comment.db\nMESHI_DATABASE=sqlite:/srv/meshi/meshi.db\n"
	const args = "MESHI_ARGS=--api-bind-address :8080 --zap-log-level=debug --leader-elect=false" +
		" --tokens-dir \"/srv/my tokens\" -auth-config=etc/auth.yaml --database-key-file=/k/key --system-namespace=team-a\n"
	inService := command.Files{KeyFile: "/srv/meshi/meshi.db.key", TokensDir: "/srv/meshi/tokens"}
	for _, c := range []struct {
		name, settings, variable string
		args                     []string
		database                 string // of the site; empty: none
		files                    command.Files
		namespace                string // that a flag names
		fromSettings             bool
	}{
		{name: "the service", settings: service, database: "/srv/meshi/meshi.db", files: inService, fromSettings: true},
		{name: "its flags", settings: service + args, database: "/srv/meshi/meshi.db", namespace: "team-a", fromSettings: true,
			files: command.Files{KeyFile: "/k/key", TokensDir: "/srv/my tokens", AuthConfig: "/etc/auth.yaml"}},
		{name: "a flag against one of the service", settings: service + args, args: []string{"--tokens-dir=/t", "--system-namespace=b"}, database: "/srv/meshi/meshi.db", namespace: "b", fromSettings: true,
			files: command.Files{KeyFile: "/k/key", TokensDir: "/t", AuthConfig: "/etc/auth.yaml"}},
		{name: "the service's flag for the database", settings: service + "MESHI_ARGS=--database=sqlite:srv/other.db", database: "/srv/other.db", fromSettings: true,
			files: command.Files{KeyFile: "/srv/other.db.key", TokensDir: "/srv/tokens"}},
		{name: "no shared tokens", settings: service + "MESHI_ARGS=--sign-in=two-factor --tokens-dir=", database: "/srv/meshi/meshi.db", fromSettings: true,
			files: command.Files{KeyFile: "/srv/meshi/meshi.db.key"}},
		{name: "a relative name", settings: "MESHI_DATABASE=sqlite:m.db", database: "/m.db", files: command.Files{KeyFile: "/m.db.key", TokensDir: "/tokens"}, fromSettings: true},
		{name: "--database", settings: service + args, args: []string{"--database=sqlite:/a.db"}, database: "/a.db",
			files: command.Files{KeyFile: "/a.db.key", TokensDir: "/tokens", DefaultTokensDir: true}},
		{name: "$MESHI_DATABASE", settings: service + args, variable: "sqlite:/a.db", database: "/a.db",
			files: command.Files{KeyFile: "/a.db.key", TokensDir: "/tokens", DefaultTokensDir: true}},
		{name: "a service without a database", settings: "MESHI_ARGS=--kubeconfig=/k\n"},
		{name: "no file"},
	} {
		t.Run(c.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "nowhere")
			if c.settings != "" {
				file = settings
				if err := os.WriteFile(file, []byte(c.settings), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			opts, err := commandOptions(t, file, c.variable, c.args...)
			if err != nil {
				t.Fatal(err)
			}
			site, err := CommandSite(opts)
			if err != nil {
				t.Fatal(err)
			}
			if c.database == "" {
				if site != nil {
					t.Errorf("there is the database %s", site.Database)
				}
				return
			}
			if site == nil {
				t.Fatal("there is no database")
			}
			from := ""
			if c.fromSettings {
				from = file
			}
			if site.Database != c.database || site.Files != c.files || site.Settings != from || opts.SystemNamespace != c.namespace {
				t.Errorf("the database %s of %q, the namespace %s, the files\n%+v, want\n%+v", site.Database, site.Settings, opts.SystemNamespace, site.Files, c.files)
			}
		})
	}
}

// TestPackagedSettings: the settings that the package installs name the
// database in the directory of the service, and meshi takes the flags of
// the examples in them, each as soon as the # before it is gone.
func TestPackagedSettings(t *testing.T) {
	text, err := os.ReadFile(filepath.Join("..", "..", "packaging", "meshi.env"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{DatabaseVariable: "sqlite:/var/lib/meshi/meshi.db", argsVariable: ""}
	if got := parseSettings(string(text)); !maps.Equal(got, want) {
		t.Errorf("the settings are %q, want %q", got, want)
	}
	examples, server := 0, ""
	for line := range strings.Lines(string(text)) {
		settings := parseSettings(strings.TrimPrefix(line, "#"))
		if other := settings[DatabaseVariable]; other != "" && other != want[DatabaseVariable] {
			server = other
		}
		example := settings[argsVariable]
		if example == "" {
			continue
		}
		examples++
		database := want[DatabaseVariable]
		if strings.Contains(example, "--database-password-file=") {
			database = server
		}
		if _, err := completed(t, database, splitWords(example)...); err != nil {
			t.Errorf("%s: %v", example, err)
		}
		if got := parseSettings(strings.Replace(string(text), line, strings.TrimPrefix(line, "#"), 1))[argsVariable]; got != example {
			t.Errorf("without the # the flags are %q, want %q", got, example)
		}
	}
	if examples != 4 || server != examplePostgres {
		t.Errorf("there are %d examples, and that of a server is %q", examples, server)
	}
	unit, err := os.ReadFile(filepath.Join("..", "..", "packaging", "meshi.service"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"EnvironmentFile=" + command.SettingsFile, "ExecStart=/usr/bin/meshi $" + argsVariable, "Type=notify", "TimeoutStartSec=300", "StateDirectory=meshi"} {
		if !strings.Contains(string(unit), "\n"+line+"\n") {
			t.Errorf("the unit lacks %s", line)
		}
	}
}

// commandOptions are the options of a command.
func commandOptions(t *testing.T, settingsFile, variable string, args ...string) (Options, error) {
	t.Helper()
	opts, fs := DefaultOptions(), flag.NewFlagSet("meshi", flag.ContinueOnError)
	opts.BindCommandFlags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return opts, opts.CompleteCommandFlags(fs, func(string) string { return variable }, settingsFile)
}

// TestCommandSettingsRefused: what is wrong with the service's settings is
// one line that names the file, and repeats nothing that it has.
func TestCommandSettingsRefused(t *testing.T) {
	file := filepath.Join(t.TempDir(), "meshi.env")
	for text, want := range map[string]string{
		"MESHI_DATABASE=mysql://meshi:planted@db.example.com/meshi":            "with the settings in " + file + ": $MESHI_DATABASE must be sqlite:<file>",
		"MESHI_DATABASE=postgres://meshi:planted@db.example.com/meshi?a=b":     "with the settings in " + file + ": $MESHI_DATABASE has a parameter",
		"MESHI_ARGS=--database=postgres://meshi:planted@db.example.com/meshi":  "with the settings in " + file + ": --database has a password in it",
		"MESHI_DATABASE=sqlite:/a.db\nMESHI_ARGS='--database-key-file= --x=y'": "with the settings in " + file + ": --database-key-file is empty",
	} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := commandOptions(t, file, ""); err == nil || !strings.HasPrefix(err.Error(), want) || strings.Contains(err.Error(), "planted") {
			t.Errorf("%s: %v, want %s", text, err, want)
		}
	}
	if _, err := commandOptions(t, filepath.Dir(file), ""); err == nil || !strings.Contains(err.Error(), "the settings of meshi's service cannot be read") {
		t.Errorf("a directory: %v", err)
	}
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return // who may read everything
	}
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	_, err := commandOptions(t, file, "")
	if err == nil || !strings.Contains(err.Error(), "may read "+file) || !strings.Contains(err.Error(), "with sudo") || strings.Contains(err.Error(), "\n") {
		t.Errorf("without the right to read it: %v", err)
	}
	// Who names a database needs nothing of the service.
	if _, err := commandOptions(t, file, "", "--database=sqlite:/a.db"); err != nil {
		t.Errorf("with --database: %v", err)
	}
}
