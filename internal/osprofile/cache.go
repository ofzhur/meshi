// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package osprofile is meshi's OS profiles: the ones ump's storage
// publishes, read over HTTP and kept for a while (Cache), and the
// checking of profiles of your own (MeshiOSProfile) with ump's
// pkg/profile. The API and the profile controller share it.
//
// It sends nothing but GET requests to the storage, without
// credentials, and reads no file, no environment and no SSH agent: what
// a profile's key references mean here is KeyResolver's.
package osprofile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-logr/logr"
	"github.com/ofzhur/ump/pkg/profile"
)

const (
	// RefreshInterval is how long what was read from the storage is kept
	// before it is read again, at its next use.
	RefreshInterval = time.Hour
	// RetryInterval is how long after a failure the storage is not asked
	// again for the same thing.
	RetryInterval = time.Minute
	// fetchTimeout bounds one reading of the storage: the index, a
	// profile, or the five files of named entries together.
	fetchTimeout = time.Minute
	// requestTimeout bounds one request, as ump's own client does.
	requestTimeout = 30 * time.Second
	// maxFiles is how many published profiles the cache keeps the files
	// of. ump publishes some ten; an index may list tens of thousands.
	maxFiles = 64
)

var (
	// ErrNotFound: the catalogue does not list the profile, or the
	// storage does not have the file.
	ErrNotFound = errors.New("no such published profile")
	// ErrStorage: the storage could not be read.
	ErrStorage = errors.New("ump's storage could not be read")
	// ErrUnreadable: the storage has the profile, and this meshi's ump
	// cannot read it (a newer storage, or a file that is no profile).
	ErrUnreadable = errors.New("not a profile this meshi's ump can read")
	// ErrEntries: the storage answered, and this meshi's ump cannot read
	// one of its files of named entries (a newer storage, or a file that
	// is none).
	ErrEntries = errors.New("ump's storage has named entries that this meshi's ump cannot read; a newer meshi may")
)

// The storage's index says what it likes; of a family and of the
// architectures meshi keeps what fits into a profile's status.
const (
	maxWord  = 32
	maxArchs = 16
)

// Options configure a Cache.
type Options struct {
	// URL is the base URL of ump's storage; "" is profile.DefaultStorage.
	URL string
	// Log gets a line for every failed reading of the storage.
	Log logr.Logger
	// RefreshInterval and RetryInterval replace the constants of the
	// same names when set.
	RefreshInterval, RetryInterval time.Duration
	// Now is the clock; nil: time.Now.
	Now func() time.Time
}

// Cache reads the published profiles from ump's storage: the catalogue,
// the files of named entries and the profiles, each at its first use and
// again at its first use after RefreshInterval; New reads nothing, so no
// start waits for the storage. One caller reads a thing at a time and the
// others wait for it. A reading that fails keeps the last good copy and
// is not tried again for RetryInterval. Of the profiles it keeps the
// maxFiles asked for last. One Cache serves a process: the API of every
// replica and the controllers of the leader.
type Cache struct {
	storage profile.Storage
	log     logr.Logger
	refresh time.Duration
	retry   time.Duration
	now     func() time.Time

	catalogue kept[*profile.Catalogue]
	sets      kept[*profile.Sets]

	mu sync.Mutex
	// files are the profiles read, by name: the maxFiles asked for last.
	files map[string]*kept[text]
	// asked are the names in files, the one asked for last at the end.
	asked []string
}

// New makes a Cache; it reads nothing yet.
func New(o Options) *Cache {
	c := &Cache{
		// Nothing but the timeout is set, as in ump's own client: the
		// default transport honours HTTPS_PROXY.
		storage: profile.Storage{URL: strings.TrimRight(o.URL, "/"), Client: &http.Client{Timeout: requestTimeout}},
		log:     o.Log,
		refresh: o.RefreshInterval,
		retry:   o.RetryInterval,
		now:     o.Now,
		files:   map[string]*kept[text]{},
	}
	if c.storage.URL == "" {
		c.storage.URL = profile.DefaultStorage
	}
	if c.log.GetSink() == nil {
		c.log = logr.Discard()
	}
	if c.refresh <= 0 {
		c.refresh = RefreshInterval
	}
	if c.retry <= 0 {
		c.retry = RetryInterval
	}
	if c.now == nil {
		c.now = time.Now
	}
	return c
}

// URL is the base URL of the storage the cache reads.
func (c *Cache) URL() string { return c.storage.URL }

// RefreshInterval is how long what was read is kept.
func (c *Cache) RefreshInterval() time.Duration { return c.refresh }

// RetryInterval is how long after a failure the storage is not asked
// again.
func (c *Cache) RetryInterval() time.Duration { return c.retry }

// Snapshot is the catalogue as last read.
type Snapshot struct {
	// Catalogue is the storage's index, or ump's built-in list (Builtin
	// set) for a storage without one; nil when it was never read. It is
	// shared: do not change it.
	Catalogue *profile.Catalogue
	// FetchedAt is when Catalogue was read; zero when it never was.
	FetchedAt time.Time
	// Err is why the last reading failed, wrapped in ErrStorage;
	// Catalogue is then the last good copy, if there is one.
	Err error
}

// Lookup finds a profile of the snapshot's catalogue by name.
func (s Snapshot) Lookup(name string) (profile.Published, bool) {
	if s.Catalogue == nil {
		return profile.Published{}, false
	}
	return s.Catalogue.Lookup(name)
}

// Catalogue is the list of the profiles the storage publishes.
func (c *Cache) Catalogue(ctx context.Context) Snapshot {
	cat, at, err := c.catalogue.get(ctx, c, "the index of the published profiles", c.readCatalogue)
	return Snapshot{Catalogue: cat, FetchedAt: at, Err: err}
}

// readCatalogue reads the index, with the families and architectures cut
// to what meshi keeps of them.
func (c *Cache) readCatalogue(ctx context.Context) (*profile.Catalogue, error) {
	cat, err := c.storage.Catalogue(ctx)
	switch {
	case err != nil && len(err.Error()) > maxMessage:
		// it quotes the index, whose words may be of any length
		return nil, errors.New(cut(err.Error(), maxMessage))
	case err != nil:
		return nil, err
	}
	for i := range cat.Profiles {
		p := &cat.Profiles[i]
		p.Family = cut(p.Family, maxWord)
		p.Archs = slices.DeleteFunc(p.Archs, func(a string) bool { return len(a) > maxWord })
		p.Archs = p.Archs[:min(len(p.Archs), maxArchs)]
	}
	return cat, nil
}

// Sets are the storage's named entries (layouts, firewalls, networks,
// users, userdata). While a reading fails they are the last good copy; an
// error means that there is none: ErrStorage when the storage could not
// be read, ErrEntries when this meshi's ump cannot read what it has. They
// are shared: do not change them.
func (c *Cache) Sets(ctx context.Context) (*profile.Sets, error) {
	sets, _, err := c.sets.get(ctx, c, "the named entries", c.readSets)
	if sets != nil {
		return sets, nil
	}
	return nil, err
}

// readSets reads the files of named entries. ump's Storage.Sets does the
// same and gives one kind of error for a storage that does not answer and
// for a file it cannot read; people do different things about the two.
func (c *Cache) readSets(ctx context.Context) (*profile.Sets, error) {
	var sets profile.Sets
	for _, f := range []struct {
		name  string
		parse func([]byte) error
	}{
		{"layouts.yaml", func(b []byte) (err error) { sets.Layouts, err = profile.ParseLayouts(b); return err }},
		{"firewalls.yaml", func(b []byte) (err error) { sets.Firewalls, err = profile.ParseFirewalls(b); return err }},
		{"networks.yaml", func(b []byte) (err error) { sets.Networks, err = profile.ParseNetworks(b); return err }},
		{"users.yaml", func(b []byte) (err error) { sets.Users, err = profile.ParseUsers(b); return err }},
		{"userdata.yaml", func(b []byte) (err error) { sets.Userdata, err = profile.ParseUserdata(b); return err }},
	} {
		u, data, err := c.fetch(ctx, f.name)
		if err != nil {
			return nil, err
		}
		if len(data) > maxEntriesFile {
			return nil, fmt.Errorf("%w: %s: meshi takes a file of at most %d bytes, not %d", ErrEntries, u, maxEntriesFile, len(data))
		}
		if err := checkYAML(data); err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrEntries, u, err)
		}
		if err := f.parse(data); err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrEntries, u, plain(err))
		}
	}
	return &sets, nil
}

// File is a published profile as the storage has it.
type File struct {
	Name string
	// YAML is the file's text, its comments included.
	YAML string
	// Profile is the text parsed, the caller's own copy.
	Profile *profile.Profile
}

// text is a profile's file: its content, or why meshi cannot read it.
type text struct {
	content string
	problem error
}

// Profile is a published profile by name. A name the catalogue does not
// list is ErrNotFound, without a request; a profile this meshi's ump
// cannot read is ErrUnreadable, with the reason; a storage that cannot be
// read is ErrStorage, unless there is a copy from before.
func (c *Cache) Profile(ctx context.Context, name string) (*File, error) {
	snap := c.Catalogue(ctx)
	if snap.Catalogue == nil {
		return nil, snap.Err
	}
	if _, ok := snap.Lookup(name); !ok {
		return nil, fmt.Errorf("profile %s: %w: the catalogue of %s does not list it", name, ErrNotFound, c.URL())
	}
	t, at, err := c.file(name).get(ctx, c, "the profile "+name, func(ctx context.Context) (text, error) { return c.readText(ctx, name) })
	if at.IsZero() {
		return nil, err
	}
	if t.problem != nil {
		return nil, fmt.Errorf("profile %s: %w: %w", name, ErrUnreadable, t.problem)
	}
	// Parsed for every caller: ump's Validate writes into the profile.
	p, err := readProfile(t.content)
	if err != nil {
		return nil, fmt.Errorf("profile %s: %w: %w", name, ErrUnreadable, err)
	}
	if p.Name == "" {
		p.Name = name
	}
	return &File{Name: name, YAML: t.content, Profile: p}, nil
}

// file is the kept file of a profile. Where that makes more than
// maxFiles, the one nobody asked for the longest is dropped; who waits
// for that one still gets it.
func (c *Cache) file(name string) *kept[text] {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := c.files[name]
	if k == nil {
		k = &kept[text]{}
		c.files[name] = k
	} else {
		c.asked = slices.DeleteFunc(c.asked, func(n string) bool { return n == name })
	}
	c.asked = append(c.asked, name)
	if len(c.asked) > maxFiles {
		delete(c.files, c.asked[0])
		c.asked = slices.Delete(c.asked, 0, 1)
	}
	return k
}

// readText reads the file of a profile. Of one that meshi cannot read it
// keeps the reason alone: such a file may be as long as fetch allows.
func (c *Cache) readText(ctx context.Context, name string) (text, error) {
	_, data, err := c.fetch(ctx, name+".yaml")
	switch {
	case errors.Is(err, profile.ErrNotFound):
		return text{}, fmt.Errorf("%w: %w", ErrNotFound, err)
	case err != nil:
		return text{}, err
	case !utf8.Valid(data):
		return text{problem: errors.New("the file is not UTF-8 text")}, nil
	}
	content := string(data)
	if _, err := readProfile(content); err != nil {
		return text{problem: err}, nil
	}
	return text{content: content}, nil
}

// fetch reads a file below profiles/ as it is, and gives its URL with it.
// ump's Storage gives parsed profiles only, without the comments that
// explain them; this keeps its rules: the same client, at most
// profile.MaxFileSize, no credentials in the URL. Of the client's errors
// it keeps the beginning: they quote the storage, the address a redirect
// leads to for example, which may be of any length.
func (c *Cache) fetch(ctx context.Context, file string) (string, []byte, error) {
	if err := CheckURL(c.storage.URL); err != nil {
		return "", nil, err
	}
	u := c.storage.URL + "/profiles/" + file
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return u, nil, err
	}
	resp, err := c.storage.Client.Do(req)
	if err != nil {
		return u, nil, errors.New(cut(err.Error(), maxMessage))
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return u, nil, fmt.Errorf("%s: HTTP %d (%w)", u, resp.StatusCode, profile.ErrNotFound)
	default:
		return u, nil, fmt.Errorf("%s: HTTP %d", u, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, profile.MaxFileSize+1))
	switch {
	case err != nil:
		return u, nil, fmt.Errorf("%s: %s", u, cut(err.Error(), maxMessage))
	case len(data) > profile.MaxFileSize:
		return u, nil, fmt.Errorf("%s: %w", u, profile.ErrTooLarge)
	}
	return u, data, nil
}

// CheckURL checks the base URL of a storage: http or https with a host,
// and no user, password, query or fragment, since servers fetch from it
// without credentials. Its errors show no part of a URL that may hold
// credentials: one with an @ anywhere, as a /, ? or # in a password makes
// a host of the user and a port of the password's beginning, or one that
// is no URL. Of any other they show the scheme, the host and the path.
func CheckURL(raw string) error {
	if strings.Contains(raw, "@") {
		return errors.New("it holds an @: a user or a password is not allowed, as the servers fetch from the storage without credentials")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("not a URL")
	}
	shown := (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
	switch {
	case u.Scheme != "http" && u.Scheme != "https":
		return fmt.Errorf("%q is not an http or https URL", shown)
	case u.Hostname() == "":
		return fmt.Errorf("%q names no host", shown)
	case strings.ContainsAny(raw, "?#"):
		return fmt.Errorf("%q has a query or a fragment: give the base URL alone", shown)
	}
	return nil
}

// kept is one thing read from the storage, and when.
type kept[T any] struct {
	mu sync.Mutex
	// value is the last good copy, read at fetched (zero: there is none).
	value   T
	fetched time.Time
	// err is why the last reading, which ended at tried, failed.
	err   error
	tried time.Time
	// running is closed when the reading under way ends; nil: none is.
	running chan struct{}
}

// get is the value, read first when it is due, with the time it was read
// and the error of the last reading when that one failed. A caller whose
// ctx ends while it waits gets what there is, and the reading goes on for
// the others.
func (k *kept[T]) get(ctx context.Context, c *Cache, what string, fetch func(context.Context) (T, error)) (T, time.Time, error) {
	k.mu.Lock()
	if k.running == nil && k.due(c) {
		k.running = make(chan struct{})
		go k.read(c, what, fetch)
	}
	running := k.running
	k.mu.Unlock()
	if running != nil {
		select {
		case <-running:
		case <-ctx.Done():
			k.mu.Lock()
			defer k.mu.Unlock()
			return k.value, k.fetched, fmt.Errorf("%w: %s did not answer in time (%w)", ErrStorage, c.URL(), ctx.Err())
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.value, k.fetched, k.err
}

// due says whether the value is to be read: it never was, it is older
// than the refresh interval, or the last reading failed longer than the
// retry interval ago.
func (k *kept[T]) due(c *Cache) bool {
	switch {
	case k.tried.IsZero():
		return true
	case k.err != nil:
		return !c.now().Before(k.tried.Add(c.retry))
	}
	return !c.now().Before(k.tried.Add(c.refresh))
}

// read reads the value in a context of its own, so that a caller that
// goes away fails no other.
func (k *kept[T]) read(c *Cache, what string, fetch func(context.Context) (T, error)) {
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()
	v, err := fetch(ctx)
	k.mu.Lock()
	defer k.mu.Unlock()
	k.tried, k.err = c.now(), nil
	if err != nil {
		k.err = err
		if !errors.Is(err, ErrEntries) {
			k.err = fmt.Errorf("%w: %w", ErrStorage, err)
		}
		c.log.Error(err, "reading from ump's storage", "what", what, "storage", c.URL(), "keptFrom", k.fetched)
	} else {
		k.value, k.fetched = v, k.tried
	}
	close(k.running)
	k.running = nil
}
