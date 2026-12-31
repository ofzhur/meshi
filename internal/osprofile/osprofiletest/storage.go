// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package osprofiletest fakes ump's storage, as far as meshi reads it:
// the files below profiles/ (the index, the files of named entries and
// four profiles: ubuntu-24.04, archlinux for amd64 alone, freebsd-15.1 and
// talos-1.15), shortened from those ump publishes, what the installer below
// install/ can do (capabilities.json), and what there is of Talos below os/
// (manifest.json, without an image). Tests serve it with httptest, the dev
// server with an http.Server. Its methods are safe for concurrent use: a
// test changes a file, makes the storage fail and counts the requests while
// it serves.
package osprofiletest

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
	"sync"
)

//go:embed storage
var files embed.FS

// Index is the path of the catalogue.
const Index = "/profiles/index.json"

// Storage is the fake; serve it as an http.Handler.
type Storage struct {
	mu       sync.Mutex
	files    map[string][]byte
	failing  int
	requests map[string]int
	total    int
}

// New is a storage with the files of this package.
func New() *Storage {
	s := &Storage{files: map[string][]byte{}, requests: map[string]int{}}
	err := fs.WalkDir(files, "storage", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := files.ReadFile(p)
		s.files[strings.TrimPrefix(p, "storage")] = data
		return err
	})
	if err != nil {
		panic("the files of the fake storage: " + err.Error())
	}
	return s
}

// Set puts a file at a path such as /profiles/users.yaml.
func (s *Storage) Set(path, content string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[path] = []byte(content)
}

// Remove takes a file away: requests for it get a 404.
func (s *Storage) Remove(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.files, path)
}

// File is the content of a file; "" for one that is not there.
func (s *Storage) File(path string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.files[path])
}

// Fail makes every request answer with an HTTP status; 0 ends it.
func (s *Storage) Fail(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failing = status
}

// Requests is how many requests came for a path.
func (s *Storage) Requests(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests[path]
}

// Total is how many requests came.
func (s *Storage) Total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.total
}

func (s *Storage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests[r.URL.Path]++
	s.total++
	data, ok := s.files[r.URL.Path]
	failing := s.failing
	s.mu.Unlock()
	switch {
	case failing != 0:
		http.Error(w, http.StatusText(failing), failing)
	case r.Method != http.MethodGet && r.Method != http.MethodHead:
		http.Error(w, "the storage is read only", http.StatusMethodNotAllowed)
	case !ok:
		http.NotFound(w, r)
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(data)
	}
}
