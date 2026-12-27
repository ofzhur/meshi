// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/testpostgres"
)

// planted takes note of the keys in a file, and returns what is in it.
func (i *installation) planted(file string) string {
	i.t.Helper()
	text, err := os.ReadFile(file)
	if err != nil {
		i.t.Fatal(err)
	}
	for line := range strings.Lines(string(text)) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			i.secrets["the key "+line[:4]] = line
		}
	}
	return string(text)
}

// on runs a command on the machine with that key file. Everything that it says is
// looked through at the end.
func (i *installation) on(keys, words string, want int, says ...string) (text string) {
	i.t.Helper()
	code, out, errs := i.shell("meshi "+words+" "+strings.Join(i.flags(keys), " "), "")
	if code != want {
		i.t.Errorf("meshi %s: the code is %d, want %d", words, code, want)
	}
	out += errs
	i.said = append(i.said, textOf(out))
	wantLines(i.t, "meshi "+words, out, says...)
	return out
}

type textOf string

func (t textOf) String() string { return string(t) }

// answersAs waits until the meshi lets that token in.
func (p *served) answersAs(token string) {
	p.t.Helper()
	waitFor(p.t, "an answer", 30*time.Second, func() error {
		if code, body, err := get(p.api+"/api/v1/info", token); err != nil || code != http.StatusOK {
			return fmt.Errorf("%s: %d %s %v", p.api, code, body, err)
		}
		return nil
	})
}

// TestProgramNewKey: a person gives a database a new key while two meshis run, each
// with a key file of its own, and takes the old one out of the files afterwards.
func TestProgramNewKey(t *testing.T) {
	i := newInstallation(t)
	t.Parallel()
	here := i.serve(append(i.flags(i.keys), "--sign-in=token")...)
	here.ready()
	other := i.copyKeys()
	there := i.serve(append(i.flags(other), "--sign-in=token")...)
	there.ready()
	tok, _ := i.command("token show admin", "")
	token := strings.TrimSpace(tok)
	i.secrets["the admin token"] = token
	old := regexp.MustCompile(`they need the key (\w+)`).FindStringSubmatch(i.on(i.keys, "database check", 0))[1]

	i.on(i.keys, "database rotate-key", 1, `(?m)^This is the first of two runs\.`, `(?m)^meshi database rotate-key: nothing has changed\. With --yes, a new key is added to the key file `)
	first := i.on(i.keys, "database rotate-key --yes", 0, `(?m)^This was the first of two runs\. Before the second one:$`, `(?m)^   Connected now, with the new key: \S`, `(?m)^   Connected now, without it: \S`,
		`(?m)^   One of them is on this machine, and has not read the key yet: does it have another key file\?$`, `"event":"database\.key\.added"`)
	added := regexp.MustCompile(`The new key (\w+) is in`).FindStringSubmatch(first)[1]
	text := i.planted(i.keys)

	i.on(i.keys, "database rotate-key --yes", 1, `this is the second of two runs, and the new key `+added+` cannot seal yet: not every meshi that is connected to the database has it\. Copy the key file `)
	i.on(other, "database rotate-key --yes", 1, `a change of the key has begun: the new key `+added+` was added on another machine, and the key file \S+ lacks it\. Copy the file from there`)
	if err := os.WriteFile(other, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "both have the key", time.Minute, func() error {
		if out := i.on(i.keys, "database check", 0); !strings.Contains(out, "Every meshi that is connected has it") {
			return errors.New("it says\n" + out)
		}
		return nil
	})
	i.on(other, "database rotate-key --yes", 0, `(?m)^This was the second of two runs, and the change of the key is done: the key `+added+` seals now, `, `Nothing in the database needs the old key `+old+` any more`, `"event":"database\.key\.rotated"`)
	here.answersAs(token)
	there.answersAs(token)
	i.on(i.keys, "database check", 0, `(?m)^Key:       `+added+` encrypts \d+ secrets?$`, `(?m)^It is in order\.$`)

	// The old key leaves the files. Both work on, and start without it.
	lines := strings.SplitAfter(strings.TrimSuffix(text, "\n"), "\n")
	for _, file := range []string{i.keys, other} {
		if err := os.WriteFile(file, []byte(lines[len(lines)-1]+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	i.command("token rotate viewer --yes", "")
	here.stop()
	there.answersAs(token)
	there.stop()
	again := i.serve(append(i.flags(other), "--sign-in=token")...)
	again.ready()
	again.answersAs(token)
	again.stop()
}

// TestProgramLostKey: the key file is gone on both machines. A person deletes what
// nobody can open, and brings the new key file to the other machine.
func TestProgramLostKey(t *testing.T) {
	i := newInstallation(t)
	t.Parallel()
	args := func(keys string) []string { return append(i.flags(keys), "--sign-in=token") }
	here := i.serve(args(i.keys)...)
	here.ready()
	other := i.copyKeys()
	there := i.serve(args(other)...)
	there.ready()
	tok, _ := i.command("token show admin", "")
	i.secrets["the admin token"] = strings.TrimSpace(tok)
	const credential = "planted-client-secret-0123456789"
	i.secrets["a client secret"] = credential
	i.command("secret set meshi-idp-corp clientSecret", credential+"\n")
	old := i.planted(i.keys)
	id := regexp.MustCompile(`they need the key (\w+)`).FindStringSubmatch(i.on(i.keys, "database check", 0))[1]

	if err := errors.Join(os.Remove(i.keys), os.Remove(other)); err != nil {
		t.Fatal(err)
	}
	// Both have the key in their memory still, and work.
	i.on(i.keys, "database forget-key --yes", 1, `the key is not lost: the database needs the key `+id+`, and a meshi that is connected to it has that: \S.*\. Copy its key file to `, `only the memory of that meshi has the key, and nobody gets it out from there`)
	here.answersAs(strings.TrimSpace(tok))
	there.stop()
	// The leader is killed. It could as well be cut off, with the key.
	if err := here.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	here.end(time.Minute)
	waitFor(t, "the server has noticed", time.Minute, func() error {
		if _, out, errs := i.shell("meshi database forget-key --yes "+strings.Join(i.flags(i.keys), " "), ""); !strings.Contains(errs, " has led a moment ago, and it has not stopped in order since") {
			return errors.New("it says\n" + out + errs)
		}
		return nil
	})
	lease := func(sql string) {
		if err := testpostgres.Run(i.at, `UPDATE objects SET `+sql+` WHERE kind = 'leases.coordination.k8s.io'`); err != nil {
			t.Fatal(err)
		}
	}
	lease(`written = written - 100`)
	i.on(i.keys, "database forget-key", 1, `(?m)^The meshi on \S+ has led last, until 20\S+ \S+ \S+, and has not stopped in order since: look there first\.$`)
	lease(`data = jsonb_set(data::jsonb, '{spec,holderIdentity}', '""')::text`)
	gone := i.serve(args(i.keys)...)
	if code := gone.end(time.Minute); code != 1 {
		t.Errorf("without the key file meshi ends with the code %d", code)
	}
	wantLines(t, "a start without the key file", gone.log.String(), `(?m)^meshi: .*under the key `+id+`, and the key file \S+ does not exist: copy the key file of another meshi on this database there, .*see 'meshi help database forget-key'`)

	i.on(i.keys, "database forget-key", 1, `(?m)^  secret meshi/meshi-idp-corp, from 'meshi secret set': clientSecret$`, `(?m)^  the shared tokens for the API and the UI: `, `(?m)^  pg_dump --format=custom --file='meshi-before-forget-key\.dump' `, `nothing has changed\. With --yes, what is listed above is deleted`)
	i.on(i.keys, "database forget-key --yes", 0, `(?m)^\d secrets have been deleted, which nobody could open without the key `+id+`\.`, `(?m)^The key \w+ in the file \S+ is the new one\. Copy that file to every other machine`, `"event":"database\.key\.forgotten"`)
	i.planted(i.keys)
	i.on(i.keys, "database forget-key --yes", 0, `(?m)^Nothing is left to do here: `)

	here = i.serve(args(i.keys)...)
	wantLines(t, "the start with the new key", here.ready(), `sign in with the admin token`)
	tok, _ = i.command("token show admin", "")
	if token := strings.TrimSpace(tok); token == i.secrets["the admin token"] {
		t.Error("the old token is there still")
	} else {
		i.secrets["the new admin token"] = token
	}
	here.answersAs(i.secrets["the new admin token"])

	// The other machine: no file, the old one, and the new one.
	for _, text := range []string{"", old} {
		if text != "" {
			if err := os.WriteFile(other, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		late := i.serve(args(other)...)
		if code := late.end(time.Minute); code != 1 {
			t.Errorf("without the new key meshi ends with the code %d", code)
		}
		i.on(other, "database forget-key --yes", 1, `the key is not lost|is not the one of this database`)
		if now, _ := os.ReadFile(other); string(now) != text {
			t.Error("the key file of the other machine has changed")
		}
	}
	made, err := os.ReadFile(i.keys)
	if err := errors.Join(err, os.WriteFile(other, made, 0o600)); err != nil {
		t.Fatal(err)
	}
	there = i.serve(args(other)...)
	there.ready()
	there.answersAs(i.secrets["the new admin token"])
	here.answersAs(i.secrets["the new admin token"])
	there.stop()
	here.stop()
}
