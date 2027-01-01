// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package audit

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ofzhur/meshi/internal/auth/authz"
)

// TestEventEncoding: the JSON line's field names are those of the docs.
func TestEventEncoding(t *testing.T) {
	p := &authz.Principal{Name: "user:alice", Kind: authz.KindUser, Method: authz.MethodOIDC, Provider: "corp", SessionID: "s-01jf3k9w2q8x7ah4m6bdt5r0zc"}
	e := Event{
		Time:      time.Date(2026, 12, 12, 9, 14, 3, 0, time.UTC),
		Event:     LoginSuccess,
		Outcome:   Success,
		Actor:     ActorOf(p),
		Source:    NewSource("203.0.113.7"),
		RequestID: "r-1",
		Target:    &Target{Kind: "MeshiUser", Namespace: "meshi-system", Name: "alice"},
		Reason:    "ok",
		Details:   map[string]string{"method": "oidc"},
	}
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"time":"2026-12-12T09:14:03Z","event":"auth.login.success","outcome":"success",` +
		`"actor":{"name":"user:alice","kind":"User","method":"oidc","provider":"corp","session":"s-01jf3k9w2q8x7ah4m6bdt5r0zc"},` +
		`"source":{"address":"203.0.113.7"},"requestID":"r-1",` +
		`"target":{"kind":"MeshiUser","namespace":"meshi-system","name":"alice"},"reason":"ok","details":{"method":"oidc"}}`
	if string(b) != want {
		t.Errorf("encoded\n%s\nwant\n%s", b, want)
	}

	// Empty optional fields are left out.
	b, _ = json.Marshal(Event{Time: e.Time, Event: KeyringRotated, Outcome: Success, Actor: SystemActor("keyring")})
	if got := string(b); got != `{"time":"2026-12-12T09:14:03Z","event":"keyring.rotated","outcome":"success","actor":{"name":"meshi:keyring","kind":"System"},"source":{}}` {
		t.Errorf("encoded %s", got)
	}
}

func TestActorOfNil(t *testing.T) {
	if a := ActorOf(nil); a != (Actor{Name: "anonymous", Kind: "Anonymous"}) {
		t.Errorf("ActorOf(nil) = %+v", a)
	}
}

func TestOSActor(t *testing.T) {
	if a := OSActor("jane", ""); a != (Actor{Name: "os:jane", Kind: "OSUser"}) {
		t.Errorf("OSActor(jane) = %+v", a)
	}
	b, err := json.Marshal(OSActor("meshi", "jane"))
	if err != nil || string(b) != `{"name":"os:meshi","kind":"OSUser","sudoUser":"jane"}` {
		t.Errorf("with sudo: %s (%v)", b, err)
	}
	if a := OSActor(strings.Repeat("x", 1000), strings.Repeat("y", 1000)); len(a.Name) > 140 || len(a.SudoUser) > 140 {
		t.Errorf("long names have %d and %d bytes", len(a.Name), len(a.SudoUser))
	}
}

func TestEventNames(t *testing.T) {
	seen := map[string]bool{}
	for _, name := range Events {
		if seen[name] {
			t.Errorf("%s is listed twice", name)
		}
		seen[name] = true
		group, _, ok := strings.Cut(name, ".")
		if !ok || !slices.Contains([]string{"account", "audit", "auth", "session", "user", "binding", "keyring", "bootstrap", "access", "api", "operation", "disks", "giveback", "secret", "host", "shell", "database"}, group) {
			t.Errorf("%q is not a known group's event", name)
		}
	}
	if len(Events) != 69 {
		t.Errorf("%d events, want the 69 of the docs", len(Events))
	}
}

func TestTruncate(t *testing.T) {
	for _, tc := range []struct {
		s    string
		n    int
		want string
	}{
		{"", 3, ""},
		{"abc", 3, "abc"},
		{"abcd", 3, "abc"},
		{"日本語", 4, "日"},
		{"日本語", 6, "日本"},
		{strings.Repeat("a", 255) + "ü", 256, strings.Repeat("a", 255)}, // ü does not fit
	} {
		got := Truncate(tc.s, tc.n)
		if got != tc.want || !utf8.ValidString(got) {
			t.Errorf("Truncate(%q, %d) = %q, want %q", tc.s, tc.n, got, tc.want)
		}
	}
}

func TestRecorders(t *testing.T) {
	ctx := context.Background()
	var r Recorder = NopRecorder{}
	r.Record(ctx, Event{Event: AuditStarted})

	var got []string
	r = RecorderFunc(func(_ context.Context, e Event) { got = append(got, e.Event) })
	r.Record(ctx, Event{Event: AuditStarted})
	if !slices.Equal(got, []string{AuditStarted}) {
		t.Errorf("RecorderFunc got %v", got)
	}

	var m MemoryRecorder
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.Record(ctx, Event{Event: LoginFailure})
		}()
	}
	wg.Wait()
	m.Record(ctx, Event{Event: Lockout})
	if len(m.Events()) != 11 || len(m.Named(LoginFailure)) != 10 || len(m.Named(Lockout)) != 1 {
		t.Errorf("MemoryRecorder holds %d events", len(m.Events()))
	}
	m.Reset()
	if len(m.Events()) != 0 {
		t.Error("Reset kept events")
	}
}
