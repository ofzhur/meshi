// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package osprofile

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-logr/logr/funcr"
	"github.com/ofzhur/ump/pkg/profile"
	"golang.org/x/crypto/ssh"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

// allocated is how many bytes f allocates, freed ones included: what a
// short text must not multiply.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// cheap is what reading a hostile profile may allocate; without the
// limits each of them allocates gigabytes, or hundreds of megabytes.
const cheap = 64 << 20

// aliasProfile is a profile of at most the size allowed that ump reads as
// millions of keys.
func aliasProfile() string {
	var b strings.Builder
	b.WriteString("os: debian-13\ndisks: lvm-linear\nusers:\n  - &u\n    name: ops\n    keys: [&k ump")
	for b.Len() < 40_000 {
		b.WriteString(",*k")
	}
	b.WriteString("]\n")
	for b.Len() < v1alpha1.MaxOSProfileYAML-10 {
		b.WriteString("  - *u\n")
	}
	return b.String()
}

// layoutProfile is a profile with a layout of one part per target.
func layoutProfile(targets ...string) string {
	var b strings.Builder
	b.WriteString("os: debian-13\nusers: [ump]\ndisks:\n  parts:\n")
	for _, t := range targets {
		fmt.Fprintf(&b, "    - {type: slice, target: ['%s'], size: 1G, filesystem: none}\n", t)
	}
	b.WriteString("    - {type: slice, target: [first], size: rest, filesystem: ext4, mountpoint: /}\n")
	return b.String()
}

// repeatedKeys is how often the hostile texts have a key: few enough that
// a check that lets them pass fails the test and not the machine.
const repeatedKeys = 1500

// hostile are profiles that are short and cost ump a lot, with meshi's
// answer.
func hostile() map[string]struct{ yaml, want string } {
	return map[string]struct{ yaml, want string }{
		"aliases":                   {aliasProfile(), "line 6: meshi takes no YAML aliases (*k); write the entry out"},
		"an alias that is harmless": {"os: debian-13\ndisks: lvm-linear\nusers:\n  - {name: a, sudo: true, keys: &k [ump]}\n  - {name: b, keys: *k}\n", "line 5: meshi takes no YAML aliases (*k)"},
		"a repeated key":            {strings.Repeat("a:\n", repeatedKeys), `line 2: the key "a" is repeated: line 1 has it already`},
		"on one line":               {"{" + strings.Repeat("a,", repeatedKeys) + "}", `line 1: the key "a" is repeated`},
		"in the disk layout":        {"os: debian-13\nusers: [ump]\ndisks:\n" + strings.Repeat("  parts:\n", repeatedKeys), `line 5: the key "parts" is repeated: line 4 has it already`},
		"in a user":                 {"os: debian-13\ndisks: lvm-linear\nusers:\n  - sudo: true\n" + strings.Repeat("    name: ops\n", repeatedKeys), `line 6: the key "name" is repeated: line 5 has it already`},
		"in what ump ignores":       {"os: debian-13\ndisks: lvm-linear\nusers: [ump]\nprovision:\n  a: 1\n  b: 2\n  a: 3\n", `line 7: the key "a" is repeated: line 5 has it already`},
		"a long key":                {strings.Repeat("\""+strings.Repeat("a", 900)+"\": 1\n", 2), `line 2: the key "` + strings.Repeat("a", 37) + `..." is repeated`},
		"many repetitions":          {layoutProfile(strings.Repeat("a{1000}", 290)), `part 1 of the disk layout: the target "a{1000}a{1000}a{1000}a{1000}a{1000}a{..." repeats too much for a name of a disk`},
		"a long repetition":         {layoutProfile("sd.*", "("+strings.Repeat("a", 900)+"){1000}"), "part 2 of the disk layout: the target "},
		"a repetition per part":     {layoutProfile(slices.Repeat([]string{"a{1000}"}, 12)...), "part 11 of the disk layout: the target "},
		"a long target":             {layoutProfile(strings.Repeat("a", 2049)), "the targets of all parts may have 2048 bytes together"},
		"many targets":              {layoutProfile(slices.Repeat([]string{`\pL\pN`}, 500)...), "the targets of all parts may have 2048 bytes together"},
	}
}

func TestHostileProfiles(t *testing.T) {
	ctx := context.Background()
	c, _ := newCache(t, osprofiletest.New())
	for name, tc := range hostile() {
		if len(tc.yaml) > v1alpha1.MaxOSProfileYAML {
			t.Fatalf("%s: %d bytes: the size alone refuses it", name, len(tc.yaml))
		}
		var err error
		if n := allocated(func() { _, err = Parse("web", tc.yaml) }); n > cheap {
			t.Errorf("%s: Parse allocated %d MiB", name, n>>20)
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
		// the controller's way: what was stored without the API
		var v Verdict
		if n := allocated(func() { v = Check(ctx, c, "web", tc.yaml) }); n > cheap {
			t.Errorf("%s: Check allocated %d MiB", name, n>>20)
		}
		if v.Status != metav1.ConditionFalse || v.Reason != ReasonInvalid || !strings.Contains(v.Message, tc.want) {
			t.Errorf("%s: %+v", name, v)
		}
	}
	// a text over the limit is not read at all, whatever is in it
	large := aliasProfile() + strings.Repeat("  - *u\n", 100_000)
	if n := allocated(func() { Check(ctx, c, "web", large) }); n > 4<<20 {
		t.Errorf("a profile over the limit: allocated %d MiB", n>>20)
	}
}

// TestOneDocument: a text that goes on behind the profile is refused, whatever is
// there, and nothing of that is in the message: a machine configuration of Talos
// holds the secrets of its cluster. Marks of YAML that begin or end the one
// document are taken, and so is every profile that ump publishes.
func TestOneDocument(t *testing.T) {
	ctx := context.Background()
	st := osprofiletest.New()
	c, _ := newCache(t, st)
	const (
		planted = "PLANTED-token-of-a-cluster"
		one     = "os: debian-13\ndisks: lvm-linear\nusers: [ump]\n"
		refused = "a profile is one YAML document, and this text goes on behind it"
	)
	for name, text := range map[string]string{
		"a machine configuration":     one + "---\nmachine:\n  token: " + planted + "\n",
		"one that is cut":             one + "---\nmachine:\n  token: \"" + planted + "\n",
		"one that begins with a tab":  one + "---\n\tmachine: {token: " + planted + "}\n",
		"behind the end":              one + "...\nmachine:\n  token: " + planted + "\n",
		"no YAML at all":              one + "---\n{" + planted + "\n",
		"the same profile again":      one + "---\n" + one,
		"a third document":            one + "---\n---\n" + planted + "\n",
		"a mark that nothing follows": one + "---\n",
		"only a comment follows":      one + "---\n# " + planted + "\n",
	} {
		_, err := Parse("web", text)
		v := Check(ctx, c, "web", text)
		want := refused
		if name == "one that begins with a tab" { // the parser reads as far as there before it gives the first one
			want = "line 5: found character that cannot start any token"
		}
		if err == nil || err.Error() != want || v.Status != metav1.ConditionFalse || v.Reason != ReasonInvalid || v.Message != want {
			t.Errorf("%s: %v; %+v", name, err, v)
		}
		if strings.Contains(fmt.Sprintf("%v %+v", err, v), planted) {
			t.Errorf("%s: the message holds what is behind the profile", name)
		}
	}
	for name, text := range map[string]string{
		"a mark before it":      "---\n" + one,
		"a comment and a mark":  "# web\n---\n" + one,
		"its end":               one + "...\n",
		"both, and a comment":   "---\n" + one + "...\n# the end\n",
		"a mark in a comment":   one + "# ---\n",
		"a mark in a block":     one + "userdata:\n  - name: web\n    script: |\n      cat <<END\n      ---\n      ...\n      END\n",
		"a mark behind a value": strings.Replace(one, "debian-13", "debian-13 # ---", 1),
	} {
		if p, err := Parse("web", text); err != nil || p.OS != "debian-13" {
			t.Errorf("%s: %v", name, err)
		}
	}
	list := c.Catalogue(ctx)
	if list.Err != nil || len(list.Catalogue.Profiles) == 0 {
		t.Fatalf("the list: %+v", list)
	}
	for _, p := range list.Catalogue.Profiles {
		if _, err := readProfile(st.File("/profiles/" + p.Name + ".yaml")); err != nil {
			t.Errorf("%s: %v", p.Name, err)
		}
	}
}

// TestLayoutTargets: the limits leave alone what people write.
func TestLayoutTargets(t *testing.T) {
	var disks []string
	for i := range 12 {
		disks = append(disks, fmt.Sprintf("/dev/nvme%dn1", i))
	}
	part := "'" + strings.Join(disks, "', '") + "'"
	for name, yaml := range map[string]string{
		"expressions":          layoutProfile("first", ".*", "nvme.*", "sd[a-d]$", "/dev/sd[a-z]{1,2}", "nvme[0-9]+n1", "(sda|sdb|sdc)"),
		"twelve disks by name": layoutProfile(slices.Repeat([]string{strings.Trim(part, "'")}, 8)...),
	} {
		if _, err := Parse("web", yaml); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// what is no expression is ump's to say
	if _, err := Parse("web", layoutProfile("sd[")); err == nil || !strings.Contains(err.Error(), `target "sd["`) {
		t.Errorf("no expression: %v", err)
	}
}

// TestHostileStorage: a storage that means harm, or was changed by
// someone on the way, costs meshi no more than one that does not answer.
func TestHostileStorage(t *testing.T) {
	ctx := context.Background()
	st := osprofiletest.New()
	var users strings.Builder
	users.WriteString("os: ubuntu-24.04\ndisks: lvm-linear\nusers:\n  - &u {name: ops, keys: [&k ump")
	users.WriteString(strings.Repeat(",*k", 150_000))
	users.WriteString("]}\n")
	users.WriteString(strings.Repeat("  - *u\n", 60_000))
	if users.Len() > profile.MaxFileSize {
		t.Fatal("the size alone refuses it")
	}
	st.Set("/profiles/ubuntu-24.04.yaml", users.String())
	st.Set("/profiles/archlinux.yaml", "os: archlinux\ndisks: lvm-linear\nusers:\n  - &u {name: ops, keys: [ump]}\n  - *u\n")
	st.Set("/profiles/layouts.yaml", "layouts:\n  lvm-linear:\n    parts:\n      - {type: slice, target: ['"+strings.Repeat("a{1000}", 290)+"'], size: 1G, filesystem: none}\n"+
		"      - {type: slice, target: [first], size: rest, filesystem: ext4, mountpoint: /}\n"+
		"  good:\n    parts:\n      - {type: slice, target: [first], size: rest, filesystem: ext4, mountpoint: /}\n")
	c, _ := newCache(t, st)

	for name, want := range map[string]string{
		"ubuntu-24.04": "the profile must be at most 65536 bytes",
		"archlinux":    "line 5: meshi takes no YAML aliases (*u)",
	} {
		var v View
		var err error
		n := allocated(func() { v, err = c.View(ctx, name) })
		if err != nil || v.YAML != "" || !strings.Contains(v.Problem, want) {
			t.Errorf("%s: %+v, %v", name, v, err)
		}
		if n > cheap {
			t.Errorf("%s: View allocated %d MiB", name, n>>20)
		}
	}
	// the list works all the same
	if s := c.Catalogue(ctx); s.Err != nil || len(s.Catalogue.Profiles) != 4 {
		t.Errorf("the list: %+v", s)
	}

	// only a profile that names the layout is refused
	const named = "os: debian-13\ndisks: lvm-linear\nusers: [ump]\n"
	var v Verdict
	if n := allocated(func() { v = Check(ctx, c, "web", named) }); n > cheap {
		t.Errorf("a named layout: Check allocated %d MiB", n>>20)
	}
	if v.Status != metav1.ConditionFalse || !strings.Contains(v.Message, "profile web: layout lvm-linear: part 1 of the disk layout: the target ") {
		t.Errorf("a named layout: %+v", v)
	}
	if v = Check(ctx, c, "web", strings.Replace(named, "lvm-linear", "good", 1)); v.Status != metav1.ConditionTrue {
		t.Errorf("another layout of the same file: %+v", v)
	}
}

// TestHostileEntries: aliases and repeated keys are refused in the files
// of named entries too, before ump works on them.
func TestHostileEntries(t *testing.T) {
	// a rule whose keys ump reads again for each alias of it
	var rules strings.Builder
	rules.WriteString("firewalls:\n  web:\n    allow:\n      - &a {proto: icmp, <<: {")
	for i := range 2000 {
		fmt.Fprintf(&rules, "k%d,", i)
	}
	rules.WriteString("}}\n")
	rules.WriteString(strings.Repeat("      - *a\n", 1000))
	type file struct{ name, content, want string }
	files := []file{{"firewalls.yaml", rules.String(), "line 5: meshi takes no YAML aliases (*a); write the entry out"}}
	for _, kind := range []string{"layouts", "firewalls", "networks", "users", "userdata"} {
		files = append(files, file{kind + ".yaml", kind + ":\n" + strings.Repeat("  a:\n", repeatedKeys), `line 3: the key "a" is repeated: line 2 has it already`})
	}
	for _, f := range files {
		if len(f.content) > maxEntriesFile {
			t.Fatalf("%s: %d bytes: the size alone refuses it", f.name, len(f.content))
		}
		st := osprofiletest.New()
		st.Set("/profiles/"+f.name, f.content)
		c, _ := newCache(t, st)
		var err error
		if n := allocated(func() { _, err = c.Sets(context.Background()) }); n > cheap {
			t.Errorf("%s: Sets allocated %d MiB", f.name, n>>20)
		}
		if !errors.Is(err, ErrEntries) || errors.Is(err, ErrStorage) || !strings.HasSuffix(err.Error(), "/profiles/"+f.name+": "+f.want) {
			t.Errorf("%s: %v, want %q", f.name, err, f.want)
		}
	}
}

// TestLongStorageError: the error of a request quotes the storage, which
// may say as much as it likes.
func TestLongStorageError(t *testing.T) {
	ctx := context.Background()
	st := osprofiletest.New()
	var mu sync.Mutex
	var logged []string
	c := New(Options{
		URL: serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == osprofiletest.Index {
				st.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Location", "http://[::1/"+strings.Repeat("x", 500_000))
			w.WriteHeader(http.StatusFound)
		})),
		Log: funcr.New(func(prefix, args string) {
			mu.Lock()
			defer mu.Unlock()
			logged = append(logged, args)
		}, funcr.Options{}),
	})
	_, setsErr := c.Sets(ctx)
	_, profileErr := c.Profile(ctx, "archlinux")
	for what, err := range map[string]error{"the named entries": setsErr, "a profile": profileErr} {
		if !errors.Is(err, ErrStorage) || !strings.Contains(err.Error(), "Location") {
			t.Errorf("%s: %.2000v", what, err)
		} else if n := len(err.Error()); n > 1100 {
			t.Errorf("%s: an error of %d bytes", what, n)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(logged) != 2 {
		t.Errorf("%d lines in the log, want 2", len(logged))
	}
	for _, l := range logged {
		if len(l) > 1500 {
			t.Errorf("a line of %d bytes in the log", len(l))
		}
	}
}

// TestLongIndex: what the index says of a system goes into the status of
// each profile with that system, so its length is meshi's to bound.
func TestLongIndex(t *testing.T) {
	ctx := context.Background()
	st := osprofiletest.New()
	var archs []string
	for i := range 100 {
		archs = append(archs, fmt.Sprintf(`"arch%d"`, i))
	}
	st.Set(osprofiletest.Index, `{"profiles":[
		{"name":"a","os":"debian-13","family":"`+strings.Repeat("ä", 900_000/2)+`","archs":["`+strings.Repeat("a", 100_000)+`",`+strings.Join(archs, ",")+`]},
		{"name":"b","os":"debian-13","archs":["amd64"]}]}`)
	c, _ := newCache(t, st)
	v := Check(ctx, c, "web", inline(t))
	if n := len([]rune(v.Summary.Family)); n != 32 {
		t.Errorf("a family of %d characters", n)
	}
	if len(v.Summary.Archs) != 16 || slices.ContainsFunc(v.Summary.Archs, func(a string) bool { return len(a) > 32 }) {
		t.Errorf("architectures %q", v.Summary.Archs)
	}
	// a family this ump does not know is refused, not taken for another
	if v.Status != metav1.ConditionFalse || !strings.Contains(v.Message, "this meshi's ump does not know the family ää") || len([]rune(v.Message)) > 200 {
		t.Errorf("verdict %+v", v)
	}

	p, err := Parse("web", strings.Replace(inline(t), "os: debian-13", "os: "+strings.Repeat("x", 5000), 1))
	if err != nil {
		t.Fatal(err)
	}
	if s := Summarize(ctx, c, p); len(s.OS) != 256 {
		t.Errorf("an OS of %d characters", len(s.OS))
	}

	// an index that is none, with much to say about it
	st.Set(osprofiletest.Index, `{"profiles":[{"name":"a","os":"debian-13","archs":["`+strings.Repeat("A", 100_000)+`"]}]}`)
	c, _ = newCache(t, st)
	if s := c.Catalogue(ctx); !errors.Is(s.Err, ErrStorage) || len(s.Err.Error()) > 1100 {
		t.Errorf("a long error of %d bytes", len(s.Err.Error()))
	}
}

// newPrivateKey is the file of a new private key, and a line from its
// middle.
func newPrivateKey(t *testing.T) (file, body string) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(key, "ops@example.com")
	if err != nil {
		t.Fatal(err)
	}
	data := pem.EncodeToMemory(block)
	lines := bytes.Split(data, []byte("\n"))
	return string(data), string(lines[2])
}

// TestPrivateKeyInProfile: a private key pasted where the public one
// belongs is in no message, and the message says what it is.
func TestPrivateKeyInProfile(t *testing.T) {
	ctx := context.Background()
	c, _ := newCache(t, osprofiletest.New())
	file, body := newPrivateKey(t)
	block := func(indent string) string {
		return indent + strings.ReplaceAll(strings.TrimSpace(file), "\n", "\n"+indent)
	}
	user := "os: debian-13\ndisks: lvm-linear\nusers:\n  - name: ops\n    sudo: true\n"
	for name, tc := range map[string]struct{ yaml, want string }{
		"a block":        {user + "    keys:\n      - ump\n      - |\n" + block("        ") + "\n", "user ops: key 2 is a private key: take it out"},
		"folded":         {user + "    keys:\n      - >-\n" + block("        ") + "\n", "user ops: key 1 is a private key: take it out"},
		"on one line":    {user + "    keys: [\"" + strings.ReplaceAll(file, "\n", `\n`) + "\"]\n", "user ops: key 1 is a private key: take it out"},
		"line by line":   {user + "    keys:\n" + block("      - ") + "\n", "user ops: key 1 is a private key: take it out"},
		"without a head": {user + "    keys:\n      - |\n        " + body + "\n        " + body + "\n", "user ops: key 1 has several lines"},
		"as the name":    {strings.Replace(user, "name: ops", "name: |\n"+block("      "), 1) + "    keys: [ump]\n", "the profile holds a private key where ump expects something else"},
		"as the shell":   {user + "    keys: [ump]\n    shell: |\n" + block("      ") + "\n", "the profile holds a private key where ump expects something else"},
		"as a key twice": {user + strings.Repeat("? |\n"+block("  ")+"\n: 1\n", 2), "the profile holds a private key where ump expects something else"},
		"as a rule":      {user + "    keys: [ump]\nfirewall:\n  allow:\n    - |\n" + block("      ") + "\n", "the profile holds a private key where ump expects something else"},
	} {
		_, err := Parse("web", tc.yaml)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
			continue
		}
		v := Check(ctx, c, "web", tc.yaml)
		if v.Reason != ReasonInvalid || v.Message != err.Error() {
			t.Errorf("%s: %+v", name, v)
		}
		for _, l := range strings.Fields(file) {
			if len(l) > 10 && (strings.Contains(err.Error(), l) || strings.Contains(v.Message, l)) {
				t.Errorf("%s: the message holds the key: %v", name, err)
			}
		}
	}
	// what is no key is quoted, not whole
	_, err := Parse("web", user+"    keys: ["+strings.Repeat("x", 100)+"]\n")
	if err == nil || !strings.Contains(err.Error(), `key "`+strings.Repeat("x", 37)+`...": meshi has no named keys`) {
		t.Errorf("a long reference: %v", err)
	}
}

// TestLongMessage: ump names every problem of a text, and meshi shows the
// beginning.
func TestLongMessage(t *testing.T) {
	_, err := Parse("web", "os: debian-13\ndisks:\n  parts:\n"+strings.Repeat("    - a\n", 8000))
	if err == nil || len([]rune(err.Error())) != 1024 || strings.Contains(err.Error(), "\n") {
		t.Errorf("%v", err)
	}
}
