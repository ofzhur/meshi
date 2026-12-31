// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package osprofile

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/profile"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

// clock is a clock a test sets forward.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock {
	return &clock{t: time.Date(2026, 3, 14, 9, 26, 53, 0, time.UTC)}
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) forward(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// serve serves a handler until the test ends and returns its URL.
func serve(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// newCache is a cache on the fake storage, with a clock.
func newCache(t *testing.T, st *osprofiletest.Storage) (*Cache, *clock) {
	t.Helper()
	ck := newClock()
	return New(Options{URL: serve(t, st), Now: ck.now}), ck
}

func names(c *profile.Catalogue) []string {
	if c == nil {
		return nil
	}
	return c.Names()
}

func TestDefaultStorage(t *testing.T) {
	c := New(Options{})
	if c.URL() != profile.DefaultStorage || c.RefreshInterval() != RefreshInterval || c.RetryInterval() != RetryInterval {
		t.Errorf("defaults %s, %s, %s", c.URL(), c.RefreshInterval(), c.RetryInterval())
	}
	if got := New(Options{URL: "https://example.com/dl/"}).URL(); got != "https://example.com/dl" {
		t.Errorf("a trailing slash stayed: %s", got)
	}
}

func TestCatalogue(t *testing.T) {
	ctx := context.Background()
	st := osprofiletest.New()
	c, ck := newCache(t, st)
	if st.Total() != 0 {
		t.Fatal("a new cache asked the storage")
	}

	first := ck.now()
	s := c.Catalogue(ctx)
	if s.Err != nil || s.Catalogue.Builtin || !s.FetchedAt.Equal(first) {
		t.Fatalf("snapshot %+v", s)
	}
	if got := names(s.Catalogue); !slices.Equal(got, []string{"freebsd-15.1", "archlinux", "ubuntu-24.04", "talos-1.15"}) {
		t.Errorf("profiles %q", got)
	}

	// kept for the refresh interval, then read again
	ck.forward(RefreshInterval - time.Second)
	c.Catalogue(ctx)
	if n := st.Requests(osprofiletest.Index); n != 1 {
		t.Errorf("%d requests within the interval, want 1", n)
	}
	st.Set(osprofiletest.Index, `{"profiles":[{"name":"mine","os":"debian-13"}]}`)
	ck.forward(time.Second)
	s = c.Catalogue(ctx)
	if n := st.Requests(osprofiletest.Index); n != 2 {
		t.Errorf("%d requests after the interval, want 2", n)
	}
	if got := names(s.Catalogue); s.Err != nil || !slices.Equal(got, []string{"mine"}) {
		t.Errorf("after the interval: %q, %v", got, s.Err)
	}

	// a failure keeps the last good copy and its time, and is not tried
	// again within the retry interval
	good := s.FetchedAt
	st.Fail(http.StatusBadGateway)
	ck.forward(RefreshInterval)
	s = c.Catalogue(ctx)
	if !errors.Is(s.Err, ErrStorage) || !strings.Contains(s.Err.Error(), "HTTP 502") || !slices.Equal(names(s.Catalogue), []string{"mine"}) || !s.FetchedAt.Equal(good) {
		t.Errorf("after a failure: %+v", s)
	}
	ck.forward(RetryInterval - time.Second)
	if s = c.Catalogue(ctx); s.Err == nil {
		t.Error("the failure was forgotten")
	}
	if n := st.Requests(osprofiletest.Index); n != 3 {
		t.Errorf("%d requests, want 3: none within the retry interval", n)
	}
	st.Fail(0)
	ck.forward(time.Second)
	if s = c.Catalogue(ctx); s.Err != nil || !s.FetchedAt.Equal(ck.now()) {
		t.Errorf("after the storage came back: %+v", s)
	}
}

func TestCatalogueWithoutIndex(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden} {
		st := osprofiletest.New()
		st.Fail(status)
		c, _ := newCache(t, st)
		s := c.Catalogue(context.Background())
		if s.Err != nil || s.Catalogue == nil || !s.Catalogue.Builtin || s.FetchedAt.IsZero() {
			t.Fatalf("HTTP %d: %+v", status, s)
		}
		if !slices.Equal(names(s.Catalogue), profile.Builtin().Names()) {
			t.Errorf("HTTP %d: profiles %q", status, names(s.Catalogue))
		}
	}
}

func TestCatalogueNeverRead(t *testing.T) {
	srv := httptest.NewServer(osprofiletest.New())
	srv.Close() // nothing answers there
	for name, c := range map[string]*Cache{
		"unreachable": New(Options{URL: srv.URL}),
		"no index": New(Options{URL: serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("<html>not here</html>"))
		}))}),
		"too large": New(Options{URL: serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"profiles":[]}` + strings.Repeat(" ", profile.MaxFileSize)))
		}))}),
	} {
		s := c.Catalogue(context.Background())
		if !errors.Is(s.Err, ErrStorage) || s.Catalogue != nil || !s.FetchedAt.IsZero() {
			t.Errorf("%s: %+v", name, s)
		}
		if name == "too large" && !errors.Is(s.Err, profile.ErrTooLarge) {
			t.Errorf("too large: %v", s.Err)
		}
		if _, err := c.Profile(context.Background(), "ubuntu-24.04"); !errors.Is(err, ErrStorage) || errors.Is(err, ErrNotFound) {
			t.Errorf("%s: a profile without a catalogue: %v", name, err)
		}
	}
}

// TestOneFetch: callers at the same time share one reading, and one that
// gives up waiting fails no other.
func TestOneFetch(t *testing.T) {
	st := osprofiletest.New()
	asked, answer := make(chan struct{}, 10), make(chan struct{})
	c := New(Options{URL: serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		<-answer
		st.ServeHTTP(w, r)
	}))})
	gone, cancel := context.WithCancel(context.Background())
	first := make(chan Snapshot)
	go func() { first <- c.Catalogue(gone) }()
	<-asked
	var wg sync.WaitGroup
	others := make([]Snapshot, 8)
	for i := range others {
		wg.Add(1)
		go func() { defer wg.Done(); others[i] = c.Catalogue(context.Background()) }()
	}
	cancel()
	if s := <-first; !errors.Is(s.Err, ErrStorage) || !errors.Is(s.Err, context.Canceled) {
		t.Errorf("the caller that left: %+v", s)
	}
	close(answer)
	wg.Wait()
	for i, s := range others {
		if s.Err != nil || s.Catalogue == nil {
			t.Errorf("caller %d: %+v", i, s)
		}
	}
	if n := st.Requests(osprofiletest.Index); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

func TestSets(t *testing.T) {
	ctx := context.Background()
	st := osprofiletest.New()
	c, ck := newCache(t, st)
	s, err := c.Sets(ctx)
	if err != nil || s.Users["ump"] == nil || s.Layouts["zfs"] == nil || s.Firewalls["web"] == nil {
		t.Fatalf("sets %+v, %v", s, err)
	}
	// the last good copy serves while the storage fails
	st.Fail(http.StatusInternalServerError)
	ck.forward(RefreshInterval)
	if s, err = c.Sets(ctx); err != nil || s.Users["ump"] == nil {
		t.Errorf("with the storage down: %+v, %v", s, err)
	}

	// a file of a newer storage: the message says what is unknown, and
	// does not say that the storage could not be read
	newer := osprofiletest.New()
	newer.Set("/profiles/users.yaml", "users:\n  ump:\n    sudo: true\n    quota: 5\n")
	c, _ = newCache(t, newer)
	_, err = c.Sets(ctx)
	if !errors.Is(err, ErrEntries) || errors.Is(err, ErrStorage) || !strings.Contains(err.Error(), "/profiles/users.yaml: line 4: this meshi's ump does not know the field quota") {
		t.Errorf("a field ump does not know: %v", err)
	}
	if strings.Contains(err.Error(), " yaml:") || strings.Contains(err.Error(), "\n") || strings.Contains(err.Error(), "profile.User") {
		t.Errorf("the message has the parser's words: %q", err)
	}
	// also what ump words itself, inside an entry
	newer = osprofiletest.New()
	newer.Set("/profiles/firewalls.yaml", "firewalls:\n  default:\n    allow: [quic]\n")
	c, _ = newCache(t, newer)
	if _, err = c.Sets(ctx); !errors.Is(err, ErrEntries) || !strings.Contains(err.Error(), `"quic" is not icmp`) {
		t.Errorf("a rule ump does not know: %v", err)
	}

	// and a file larger than meshi reads
	newer = osprofiletest.New()
	newer.Set("/profiles/networks.yaml", strings.Repeat("#", 256<<10+1))
	c, _ = newCache(t, newer)
	if _, err = c.Sets(ctx); !errors.Is(err, ErrEntries) || !strings.Contains(err.Error(), "networks.yaml: meshi takes a file of at most 262144 bytes, not 262145") {
		t.Errorf("a file that is too large: %v", err)
	}

	// a good copy serves while a newer file cannot be read, as well
	st = osprofiletest.New()
	c, ck = newCache(t, st)
	if _, err = c.Sets(ctx); err != nil {
		t.Fatal(err)
	}
	st.Set("/profiles/users.yaml", "users: 5\n")
	ck.forward(RefreshInterval)
	if s, err = c.Sets(ctx); err != nil || s.Users["ump"] == nil {
		t.Errorf("with an unreadable file: %+v, %v", s, err)
	}

	// a missing file and one over 1 MiB are the storage's failures
	for _, content := range []string{"", strings.Repeat("#", profile.MaxFileSize+1)} {
		st = osprofiletest.New()
		st.Set("/profiles/networks.yaml", content)
		if content == "" {
			st.Remove("/profiles/networks.yaml")
		}
		c, _ = newCache(t, st)
		if _, err = c.Sets(ctx); !errors.Is(err, ErrStorage) || errors.Is(err, ErrEntries) || !strings.Contains(err.Error(), "networks.yaml") {
			t.Errorf("networks.yaml of %d bytes: %v", len(content), err)
		}
	}
}

func TestProfile(t *testing.T) {
	ctx := context.Background()
	st := osprofiletest.New()
	c, ck := newCache(t, st)
	f, err := c.Profile(ctx, "ubuntu-24.04")
	if err != nil {
		t.Fatal(err)
	}
	if f.YAML != st.File("/profiles/ubuntu-24.04.yaml") || !strings.Contains(f.YAML, "# the CPU vulnerability mitigations") {
		t.Errorf("the text is not the storage's:\n%s", f.YAML)
	}
	if f.Profile.OS != "ubuntu-24.04" || f.Profile.Name != "ubuntu-24.04" {
		t.Errorf("profile %+v", f.Profile)
	}
	// each caller has a profile of its own, from one request
	g, err := c.Profile(ctx, "ubuntu-24.04")
	if err != nil || g.Profile == f.Profile {
		t.Errorf("the same profile twice, %v", err)
	}
	if n := st.Requests("/profiles/ubuntu-24.04.yaml"); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}

	// a name the catalogue does not list is not asked for
	for _, name := range []string{"debian-13", "users", "../os/x", ""} {
		before := st.Total()
		if _, err := c.Profile(ctx, name); !errors.Is(err, ErrNotFound) {
			t.Errorf("%q: %v", name, err)
		}
		if st.Total() != before {
			t.Errorf("%q: the storage was asked", name)
		}
	}

	// listed, and not there
	st.Remove("/profiles/archlinux.yaml")
	if _, err := c.Profile(ctx, "archlinux"); !errors.Is(err, ErrNotFound) || !errors.Is(err, ErrStorage) {
		t.Errorf("a missing file: %v", err)
	}
	// another failure, then the last good copy
	st.Fail(http.StatusServiceUnavailable)
	if _, err := c.Profile(ctx, "freebsd-15.1"); !errors.Is(err, ErrStorage) || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "HTTP 503") {
		t.Errorf("a failing storage: %v", err)
	}
	ck.forward(RefreshInterval)
	if f, err = c.Profile(ctx, "ubuntu-24.04"); err != nil || f.YAML == "" {
		t.Errorf("the last good copy: %v", err)
	}
}

func TestProfileNotReadable(t *testing.T) {
	ctx := context.Background()
	st := osprofiletest.New()
	st.Set(osprofiletest.Index, `{"profiles":[{"name":"field","os":"debian-13"},{"name":"binary","os":"debian-13"},{"name":"large","os":"debian-13"},{"name":"unnamed","os":"debian-13"}]}`)
	st.Set("/profiles/field.yaml", "os: debian-13\nsnapshots: daily\n")
	st.Set("/profiles/binary.yaml", "os: \xff\xfe\n")
	st.Set("/profiles/large.yaml", strings.Repeat("#", profile.MaxFileSize+1))
	st.Set("/profiles/unnamed.yaml", "os: debian-13\ndisks: lvm-linear\nusers: [ump]\n")
	c, _ := newCache(t, st)
	for name, want := range map[string]string{
		"field":  "line 2: this meshi's ump does not know the field snapshots",
		"binary": "the file is not UTF-8 text",
	} {
		if _, err := c.Profile(ctx, name); !errors.Is(err, ErrUnreadable) || errors.Is(err, ErrStorage) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := c.Profile(ctx, "large"); !errors.Is(err, profile.ErrTooLarge) || !errors.Is(err, ErrStorage) {
		t.Errorf("a file over 1 MiB: %v", err)
	}
	if f, err := c.Profile(ctx, "unnamed"); err != nil || f.Profile.Name != "unnamed" {
		t.Errorf("a profile without a name of its own: %+v, %v", f, err)
	}
}

// TestKeptFiles: the cache keeps no text it refused, and no more than
// maxFiles of the others, those asked for last.
func TestKeptFiles(t *testing.T) {
	ctx := context.Background()
	st := osprofiletest.New()
	ok := st.File("/profiles/ubuntu-24.04.yaml")
	refused := map[string]string{
		"long":     ok + strings.Repeat("#", v1alpha1.MaxOSProfileYAML),
		"alias":    ok + "x: &x 1\ny: *x\n",
		"repeated": ok + ok,
		"field":    ok + "snapshots: daily\n",
		"binary":   ok + "\xff\n",
	}
	var entries []string
	list := func(name, content string) {
		st.Set("/profiles/"+name+".yaml", content)
		entries = append(entries, `{"name":"`+name+`","os":"ubuntu-24.04"}`)
	}
	for name, content := range refused {
		list(name, content)
	}
	for i := range maxFiles {
		list(fmt.Sprintf("p%d", i), ok)
	}
	st.Set(osprofiletest.Index, `{"profiles":[`+strings.Join(entries, ",")+`]}`)
	c, _ := newCache(t, st)
	requests := func(name string) int { return st.Requests("/profiles/" + name + ".yaml") }

	for name := range refused {
		for range 2 {
			if _, err := c.Profile(ctx, name); !errors.Is(err, ErrUnreadable) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if n := requests(name); n != 1 {
			t.Errorf("%s: %d requests, want 1: the answer is kept", name, n)
		}
		if v := c.files[name].value; v.content != "" || v.problem == nil {
			t.Errorf("%s: kept %d bytes, problem %v", name, len(v.content), v.problem)
		}
	}

	for i := range maxFiles {
		// p0 is asked for all the time
		for _, name := range []string{fmt.Sprintf("p%d", i), "p0"} {
			if _, err := c.Profile(ctx, name); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
	}
	if len(c.files) != maxFiles || len(c.asked) != maxFiles {
		t.Errorf("%d files and %d names, want %d", len(c.files), len(c.asked), maxFiles)
	}
	for name := range refused {
		if c.files[name] != nil {
			t.Errorf("%s is kept, and was asked for before all the others", name)
		}
	}
	// one more: p1 is the one nobody asked for the longest
	if _, err := c.Profile(ctx, "long"); !errors.Is(err, ErrUnreadable) || requests("long") != 2 {
		t.Errorf("a dropped file: %v, %d requests, want 2", err, requests("long"))
	}
	for _, tc := range []struct {
		name string
		want int
	}{{"p0", 1}, {"p2", 1}, {"p1", 2}} {
		if _, err := c.Profile(ctx, tc.name); err != nil || requests(tc.name) != tc.want {
			t.Errorf("%s: %v, %d requests, want %d", tc.name, err, requests(tc.name), tc.want)
		}
	}
}

func TestCheckURL(t *testing.T) {
	for _, ok := range []string{"https://ump.example.com", "http://192.0.2.10:8080/dl", "https://example.com/dl/", "http://[2001:db8::1]/dl"} {
		if err := CheckURL(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	const secret = "s3cret-pw"
	for raw, want := range map[string]string{
		"ftp://example.com/dl":                       "is not an http or https URL",
		"example.com/dl":                             "is not an http or https URL",
		"https:///dl":                                "names no host",
		"https://:443/dl":                            "names no host",
		"https://example.com/dl?x=" + secret:         "has a query or a fragment",
		"https://example.com/dl?":                    "has a query or a fragment",
		"https://example.com/dl#" + secret:           "has a query or a fragment",
		"https://example.com:" + secret + "/dl":      "not a URL",
		"https://mirror:" + secret + "@example.com/": "holds an @",
		"https://" + secret + "@example.com/":        "holds an @",
		"https://u:" + secret + "@exa mple.com/":     "holds an @",
		"https://u:" + secret + "@example.com:x/":    "holds an @",
		// a password with what ends a host in a URL: the user is the host
		// then, and the password's beginning its port
		"https://mirror:" + secret + "/x@example.com/dl":  "holds an @",
		"https://mirror:" + secret + "#x@example.com/dl":  "holds an @",
		"https://mirror:" + secret + "?x@example.com/dl":  "holds an @",
		"https://mirror:12345/" + secret + "@example.com": "holds an @",
		"https://mirror:12345#" + secret + "@example.com": "holds an @",
	} {
		err := CheckURL(raw)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", raw, err, want)
			continue
		}
		if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "mirror") || strings.Contains(err.Error(), "12345") {
			t.Errorf("%s: the message shows the credentials: %v", raw, err)
		}
	}
}
