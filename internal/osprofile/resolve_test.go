// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package osprofile

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ofzhur/ump/pkg/profile"
	"golang.org/x/crypto/ssh"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

// newKeyLine makes a public key line whose base64 holds a slash, as a path
// does.
func newKeyLine(t *testing.T) string {
	t.Helper()
	for {
		public, _, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		key, err := ssh.NewPublicKey(public)
		if err != nil {
			t.Fatal(err)
		}
		if line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))); strings.Contains(line, "/") {
			return line + " ops@example.com"
		}
	}
}

func inline(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "inline.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestKeyResolver(t *testing.T) {
	keyLine := newKeyLine(t)
	// a file that exists is not read either
	file := filepath.Join(t.TempDir(), "id_ed25519.pub")
	if err := os.WriteFile(file, []byte(keyLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keys := KeyResolver("ssh-ed25519 account")
	for ref, want := range map[string][]string{
		keyLine: {keyLine},
		"ump":   {"ssh-ed25519 account"},
		"local": nil,
	} {
		if got, err := keys(ref); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %q, %v", ref, got, err)
		}
	}
	for ref, want := range map[string]string{
		"agent":          "meshi has no SSH agent",
		file:             "meshi reads no files",
		"~/.ssh/ops.pub": "meshi reads no files",
		"keys/ops":       "meshi reads no files",
		"ops.pub":        "meshi reads no files",
		"ops":            "meshi has no named keys",
	} {
		got, err := keys(ref)
		if err == nil || !strings.Contains(err.Error(), want) || got != nil {
			t.Errorf("%s: %q, %v, want %q", ref, got, err, want)
		}
	}
}

func TestStandIn(t *testing.T) {
	line := StandIn()
	if !profile.IsKeyLine(line) || !strings.HasSuffix(line, " meshi:check") || strings.Contains(line, "\n") {
		t.Errorf("the stand-in is no key line: %q", line)
	}
	if line != StandIn() {
		t.Error("a second stand-in")
	}
}

func TestResolve(t *testing.T) {
	ctx := context.Background()
	keyLine := newKeyLine(t)
	st := osprofiletest.New()
	c, _ := newCache(t, st)

	p, err := Parse("web", inline(t))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := Resolve(ctx, c, p, keyLine)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Admin() != "ops" || len(spec.Users) != 1 || !slices.Equal(spec.Users[0].Keys, []string{keyLine}) {
		t.Errorf("spec %+v", spec)
	}
	if n := st.Requests("/profiles/layouts.yaml"); n != 0 {
		t.Errorf("a profile without named entries asked for the sets %d times", n)
	}

	// every published profile, whose user has the keys ump and local
	for _, name := range []string{"ubuntu-24.04", "archlinux", "freebsd-15.1", "talos-1.15"} {
		f, err := c.Profile(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		spec, err := Resolve(ctx, c, f.Profile, StandIn())
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if name == "talos-1.15" { // (which has no users)
			if len(spec.Users) != 0 || spec.Admin() != "" {
				t.Errorf("%s: users %+v", name, spec.Users)
			}
			continue
		}
		if spec.Admin() != "ump" || !slices.Equal(spec.Users[0].Keys, []string{StandIn()}) {
			t.Errorf("%s: users %+v", name, spec.Users)
		}
	}
	if n := st.Requests("/profiles/layouts.yaml"); n != 1 {
		t.Errorf("the sets were read %d times, want 1", n)
	}

	// the storage's entries cannot be read
	broken := osprofiletest.New()
	broken.Remove("/profiles/userdata.yaml")
	c, _ = newCache(t, broken)
	if p, err = Parse("named", "os: debian-13\ndisks: lvm-linear\nusers: [ump]\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(ctx, c, p, StandIn()); !errors.Is(err, ErrStorage) || !strings.Contains(err.Error(), "userdata.yaml") {
		t.Errorf("without the sets: %v", err)
	}
}

// TestResolveParallel: the named entries are shared, so nothing may write
// into them (run with -race).
func TestResolveParallel(t *testing.T) {
	ctx := context.Background()
	c, _ := newCache(t, osprofiletest.New())
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, name := range []string{"ubuntu-24.04", "freebsd-15.1"} {
				f, err := c.Profile(ctx, name)
				if err == nil {
					_, err = Resolve(ctx, c, f.Profile, StandIn())
				}
				if err != nil {
					t.Errorf("%s: %v", name, err)
				}
			}
		}()
	}
	wg.Wait()
}

func TestSummarize(t *testing.T) {
	ctx := context.Background()
	st := osprofiletest.New()
	st.Set(osprofiletest.Index, `{"profiles":[
		{"name":"a","os":"debian-13","family":"image","archs":["arm64"]},
		{"name":"b","os":"debian-13","family":"image","archs":["amd64","arm64"]},
		{"name":"c","os":"archlinux","family":"image","archs":["riscv64"]}]}`)
	c, _ := newCache(t, st)
	p, err := Parse("web", inline(t))
	if err != nil {
		t.Fatal(err)
	}
	s := Summarize(ctx, c, p)
	if s.OS != "debian-13" || s.Family != "image" || !slices.Equal(s.Archs, []string{"amd64", "arm64"}) || s.Description != "Debian 13 for the web servers" {
		t.Errorf("summary %+v", s)
	}

	// an OS the catalogue does not list, a long description of two lines
	p.OS, p.Description = "nixos-25.11", strings.Repeat("ä", 300)+"\nmore"
	s = Summarize(ctx, c, p)
	if s.Family != "nixos" || s.Archs != nil || len([]rune(s.Description)) != 256 || strings.Contains(s.Description, "more") {
		t.Errorf("summary %+v", s)
	}

	// no catalogue
	st.Fail(http.StatusInternalServerError)
	c, _ = newCache(t, st)
	p.OS = "debian-13"
	if s = Summarize(ctx, c, p); s.Archs != nil || s.Family != "image" {
		t.Errorf("without a catalogue: %+v", s)
	}
}

func TestCheckName(t *testing.T) {
	for _, ok := range []string{"web", "ubuntu-24.04", "db.1"} {
		if err := CheckName(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Web", "a_b", "-web", "users", "layouts", "firewalls", "networks", "userdata", strings.Repeat("a", 254)} {
		if err := CheckName(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

func TestParse(t *testing.T) {
	const named = "os: debian-13\ndisks: lvm-linear\nusers: [ump]\n"
	for _, yaml := range []string{named, "name: web\n" + named, inline(t)} {
		p, err := Parse("web", yaml)
		if err != nil || p.Name != "web" {
			t.Errorf("%q: %+v, %v", yaml, p, err)
		}
	}
	if _, err := Parse("web", named+strings.Repeat("#", v1alpha1.MaxOSProfileYAML-len(named))); err != nil {
		t.Errorf("the largest profile: %v", err)
	}
	for name, tc := range map[string]struct{ yaml, want string }{
		"too large":         {named + strings.Repeat("#", v1alpha1.MaxOSProfileYAML), "at most 65536 bytes"},
		"empty":             {"", "the profile is empty"},
		"comments only":     {"# nothing\n", "the profile is empty"},
		"no YAML":           {"os: [", "line 1"},
		"unknown field":     {named + "snapshots: daily\n", "line 4: this meshi's ump does not know the field snapshots"},
		"unknown in a user": {"os: debian-13\ndisks: lvm-linear\nusers:\n  - name: ops\n    uid: 5\n", "this meshi's ump does not know the field uid"},
		"another name":      {"name: db\n" + named, `name: "db" is not the profile's name, web`},
		"no OS":             {"disks: lvm-linear\nusers: [ump]\n", "os"},
		"no users":          {"os: debian-13\ndisks: lvm-linear\n", "no users"},
		"agent":             {"os: debian-13\ndisks: lvm-linear\nusers:\n  - {name: ops, sudo: true, keys: [agent]}\n", `user ops: key "agent": meshi has no SSH agent`},
		"a file":            {"os: debian-13\ndisks: lvm-linear\nusers:\n  - {name: ops, sudo: true, keys: [~/.ssh/id_ed25519.pub]}\n", "meshi reads no files"},
		"a named key":       {"os: debian-13\ndisks: lvm-linear\nusers:\n  - {name: ops, sudo: true, keys: [laptop]}\n", "meshi has no named keys"},
		"local alone":       {strings.Replace(inline(t), "keys: [ump]", "keys: [local]", 1), "gave no key"},
		"userdata type":     {strings.Replace(inline(t), "- name: web\n", "- name: web\n    type: talos\n", 1), `this meshi's ump does not know the type "talos"`},
	} {
		_, err := Parse("web", tc.yaml)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
			continue
		}
		if strings.Contains(err.Error(), "\n") || strings.Contains(err.Error(), "ump config") {
			t.Errorf("%s: %q", name, err)
		}
	}
}

func TestCheck(t *testing.T) {
	ctx := context.Background()
	st := osprofiletest.New()
	c, ck := newCache(t, st)
	const named = "description: web\nos: ubuntu-24.04\ndisks: lvm-linear\nusers: [ump]\n"
	for name, tc := range map[string]struct {
		name, yaml string
		status     metav1.ConditionStatus
		message    string
		os         string
	}{
		"inline":       {"web", inline(t), metav1.ConditionTrue, "ump takes the profile", "debian-13"},
		"named":        {"web", named, metav1.ConditionTrue, "ump takes the profile", "ubuntu-24.04"},
		"bad layout":   {"web", strings.Replace(named, "lvm-linear", "raid7", 1), metav1.ConditionFalse, `layout "raid7" is not in layouts.yaml (known: lvm-linear, zfs)`, "ubuntu-24.04"},
		"unknown user": {"web", strings.Replace(named, "[ump]", "[ump, ops]", 1), metav1.ConditionFalse, `user "ops" is not in users.yaml`, "ubuntu-24.04"},
		"name differs": {"web", "name: db\n" + named, metav1.ConditionFalse, "leave the name out", "ubuntu-24.04"},
		"object name":  {"users", named, metav1.ConditionFalse, "cannot name a profile", "ubuntu-24.04"},
		"no YAML":      {"web", "os: [", metav1.ConditionFalse, "line 1", ""},
	} {
		v := Check(ctx, c, tc.name, tc.yaml)
		reason := map[metav1.ConditionStatus]string{metav1.ConditionTrue: ReasonValid, metav1.ConditionFalse: ReasonInvalid}[tc.status]
		if v.Status != tc.status || v.Reason != reason || !strings.Contains(v.Message, tc.message) || v.Summary.OS != tc.os {
			t.Errorf("%s: %+v", name, v)
		}
		if strings.Contains(v.Message, "ump config") {
			t.Errorf("%s: the message names a command meshi has not: %s", name, v.Message)
		}
	}
	long := Check(ctx, c, "web", strings.Replace(named, "lvm-linear", strings.Repeat("x", 2000), 1))
	if n := len([]rune(long.Message)); n != 1024 {
		t.Errorf("a long message has %d characters, want 1024", n)
	}

	// the storage cannot be read: unknown for a profile that names
	// entries, and valid for one that does not
	down := osprofiletest.New()
	down.Fail(http.StatusInternalServerError)
	c, ck = newCache(t, down)
	if v := Check(ctx, c, "web", named); v.Status != metav1.ConditionUnknown || v.Reason != ReasonStorageUnavailable || !strings.Contains(v.Message, "HTTP 500") || v.Summary.OS != "ubuntu-24.04" {
		t.Errorf("storage down: %+v", v)
	}
	if v := Check(ctx, c, "web", inline(t)); v.Status != metav1.ConditionTrue {
		t.Errorf("inline with the storage down: %+v", v)
	}
	down.Fail(0)
	ck.forward(RetryInterval)
	if v := Check(ctx, c, "web", named); v.Status != metav1.ConditionTrue {
		t.Errorf("storage back: %+v", v)
	}
}

// TestNewerStorage: a storage that publishes what this meshi's ump does
// not know (a family, a need, a field, a type of userdata) still lists, and
// each entry says what is wrong with it. An older Talos than the offered one
// is a profile as any other.
func TestNewerStorage(t *testing.T) {
	ctx := context.Background()
	st := osprofiletest.New()
	st.Set(osprofiletest.Index, `{"schema":2,"profiles":[
		{"name":"plan9-5","os":"plan9-5","family":"plan9","archs":["amd64"],"description":"Plan 9","api":true},
		{"name":"talos-1.11","os":"talos-1.11","family":"talos","archs":["amd64"],"description":"Talos","needs":["machine-config"]},
		{"name":"talos-9","os":"talos-9","family":"talos","archs":["amd64"],"needs":["machine-config","join-token"]},
		{"name":"field","os":"debian-13","family":"image","archs":["amd64"]},
		{"name":"type","os":"debian-12","family":"image","archs":["amd64"]},
		{"name":"family","os":"nixos-26.05","family":"image"},
		{"name":"ubuntu-24.04","os":"ubuntu-24.04","family":"image","archs":["amd64","arm64"]}],
		"sets":["layouts.yaml"],"signatures":{}}`)
	st.Set("/profiles/plan9-5.yaml", "# Plan 9\nos: plan9-5\ndisks: lvm-linear\nusers: [ump]\n")
	const image = "disks:\n  parts:\n    - {type: image, target: [first], size: all}\n"
	st.Set("/profiles/talos-1.11.yaml", "# Talos\nos: talos-1.11\n"+image)
	st.Set("/profiles/talos-9.yaml", "# Talos 9\nos: talos-9\n"+image)
	st.Set("/profiles/field.yaml", "# a field of a newer ump\nos: debian-13\nmachineconfig: {}\ndisks: lvm-linear\nusers: [ump]\n")
	st.Set("/profiles/type.yaml", "# a type of a newer ump\nos: debian-12\ndisks: lvm-linear\nusers: [ump]\nuserdata:\n  - {name: boot, type: talos, script: x}\n")
	st.Set("/profiles/family.yaml", "os: nixos-26.05\ndisks: lvm-linear\nusers: [ump]\n")
	c, _ := newCache(t, st)

	s := c.Catalogue(ctx)
	if s.Err != nil {
		t.Fatal(s.Err)
	}
	entries := map[string]Entry{}
	var order []string
	for _, e := range Entries(s.Catalogue) {
		entries[e.Name] = e
		order = append(order, e.Name)
	}
	if !slices.Equal(order, []string{"ubuntu-24.04", "plan9-5", "talos-1.11", "talos-9", "field", "type", "family"}) {
		t.Errorf("order %q", order)
	}
	if e := entries["plan9-5"]; e.Offered || e.Family != "plan9" || e.Description != "Plan 9" || !strings.Contains(e.Problem, "this meshi's ump does not know the family plan9 of plan9-5") {
		t.Errorf("an unknown family %+v", e)
	}
	if e := entries["talos-1.11"]; e.Offered || e.Family != "talos" || e.Description != "Talos" || e.Problem != "" {
		t.Errorf("talos %+v", e)
	}
	const newNeed = "this meshi's ump does not know what talos-9 needs (join-token); a newer meshi may"
	if e := entries["talos-9"]; e.Problem != newNeed {
		t.Errorf("an unknown need %+v", e)
	}
	if e := entries["family"]; !strings.Contains(e.Problem, "takes it for nixos") {
		t.Errorf("another family than ump's: %+v", e)
	}
	if e := entries["ubuntu-24.04"]; !e.Offered || e.Problem != "" {
		t.Errorf("ubuntu %+v", e)
	}

	for name, want := range map[string]struct{ problem, yaml string }{
		"plan9-5":      {"this meshi's ump does not know the family plan9 of plan9-5", "# Plan 9\n"},
		"talos-1.11":   {"", "# Talos\n"},
		"talos-9":      {newNeed, "# Talos 9\n"},
		"field":        {"line 3: this meshi's ump does not know the field machineconfig", ""},
		"type":         {`this meshi's ump does not know the type "talos" (it knows bash, nix)`, "# a type of a newer ump\n"},
		"ubuntu-24.04": {"", "# Copyright"},
	} {
		v, err := c.View(ctx, name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !strings.Contains(v.Problem, want.problem) || (want.problem == "") != (v.Problem == "") || !strings.HasPrefix(v.YAML, want.yaml) || (want.yaml == "") != (v.YAML == "") {
			t.Errorf("%s: %+v", name, v)
		}
	}

	// a profile of one's own with such an OS is not valid either
	for os, want := range map[string]struct{ family, rest, message string }{
		"plan9-5":    {"plan9", "disks: lvm-linear\nusers: [ump]\n", "does not know the family plan9"},
		"talos-9":    {"talos", image, newNeed},
		"talos-1.11": {"talos", image + "users: [ump]\n", "users: Talos has no users and no SSH"},
	} {
		v := Check(ctx, c, "mine", "os: "+os+"\n"+want.rest)
		if v.Status != metav1.ConditionFalse || v.Summary.Family != want.family || !strings.Contains(v.Message, want.message) {
			t.Errorf("a profile of one's own for %s: %+v", os, v)
		}
	}
	if v := Check(ctx, c, "mine", "os: talos-1.11\n"+image); v.Status != metav1.ConditionTrue {
		t.Errorf("a Talos profile of one's own: %+v", v)
	}
}

func TestViewErrors(t *testing.T) {
	ctx := context.Background()
	st := osprofiletest.New()
	c, _ := newCache(t, st)
	if _, err := c.View(ctx, "debian-13"); !errors.Is(err, ErrNotFound) {
		t.Errorf("not listed: %v", err)
	}
	// the profile can be read and the named entries cannot: no problem
	// of the profile's
	st.Remove("/profiles/users.yaml")
	if v, err := c.View(ctx, "ubuntu-24.04"); err != nil || v.Problem != "" || v.YAML == "" {
		t.Errorf("without the named entries: %+v, %v", v, err)
	}
}

func TestEntries(t *testing.T) {
	if got := Entries(nil); got != nil {
		t.Errorf("entries of no catalogue %+v", got)
	}
	var offered, others []string
	for _, e := range Entries(profile.Builtin()) {
		if e.Problem != "" {
			t.Errorf("%s: ump does not know what it was built with: %s", e.Name, e.Problem)
		}
		if e.Offered {
			offered = append(offered, e.Name)
		} else {
			others = append(others, e.Name)
		}
	}
	// ump publishes every profile meshi offers
	if !slices.Equal(offered, Offered) {
		t.Errorf("offered %q, want %q", offered, Offered)
	}
	if !slices.Equal(others, []string{"ubuntu-22.04", "cachyos", "freebsd-15.1", "freebsd-14.5", "talos-1.14"}) {
		t.Errorf("others %q", others)
	}
	if want := []string{"ubuntu-26.04", "ubuntu-24.04", "debian-13", "debian-12", "nixos-25.11", "archlinux", "talos-1.15"}; !slices.Equal(Offered, want) {
		t.Errorf("Offered %q, want %q", Offered, want)
	}
	e := Entries(&profile.Catalogue{Profiles: []profile.Published{{Name: "mine", OS: "freebsd-15.1"}}})
	if len(e) != 1 || e[0].Family != "freebsd" || e[0].Offered || e[0].Problem != "" {
		t.Errorf("an entry without a family %+v", e)
	}
}
