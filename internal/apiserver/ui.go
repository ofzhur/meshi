// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// Cache policies of the UI's files.
const (
	// cacheImmutable is for the build's hashed assets.
	cacheImmutable = "public, max-age=31536000, immutable"
	// cacheRevalidate is for index.html and the build's other files.
	cacheRevalidate = "no-cache"
)

// placeholderPage is served when the binary holds no UI build.
const placeholderPage = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>meshi</title>
<style>body{font-family:system-ui,sans-serif;max-width:40rem;margin:4rem auto;padding:0 1rem;line-height:1.5;color:#222}code{background:#f2f2f2;padding:0 .25rem}</style>
</head>
<body>
<h1>meshi</h1>
<p>The web UI was not built into this binary. The inventory API is served under <code>/api/v1</code>;
its description is <a href="/api/v1/openapi.yaml">/api/v1/openapi.yaml</a>.</p>
<p>To include the UI, build it (<code>make ui-build</code>) before building meshi, or start meshi with <code>--ui-dir</code>.</p>
</body>
</html>
`

// uiHandler serves the UI's build: a file of it when there is one, else
// index.html for the SPA's own routes.
func (s *Server) uiHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if s.opts.UI == nil {
			servePlaceholder(w, r)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			name = "index.html"
		}
		if fs.ValidPath(name) && isFile(s.opts.UI, name) {
			if strings.HasPrefix(name, "assets/") {
				w.Header().Set("Cache-Control", cacheImmutable)
			} else {
				w.Header().Set("Cache-Control", cacheRevalidate)
			}
			if name == "index.html" {
				// ServeFileFS redirects .../index.html; serve it as the root.
				serveIndex(w, r, s.opts.UI)
				return
			}
			http.ServeFileFS(w, r, s.opts.UI, name)
			return
		}
		// A missing asset is a 404, never the page: a cached page in place
		// of a script would break the UI until the cache expires.
		// Nor is it the answer to /readyz/ or /readyz/database: a monitor
		// would take it for a meshi that is ready.
		if strings.HasPrefix(name, "assets/") || isHealthPath("/"+name) {
			w.Header().Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", cacheRevalidate)
		serveIndex(w, r, s.opts.UI)
	})
}

// isFile says whether name is a regular file of fsys.
func isFile(fsys fs.FS, name string) bool {
	fi, err := fs.Stat(fsys, name)
	return err == nil && fi.Mode().IsRegular()
}

// serveIndex serves the build's index.html, or the placeholder when the
// build has none.
func serveIndex(w http.ResponseWriter, r *http.Request, fsys fs.FS) {
	b, err := fs.ReadFile(fsys, "index.html")
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			http.Error(w, "reading index.html of the UI: "+err.Error(), http.StatusInternalServerError)
			return
		}
		servePlaceholder(w, r)
		return
	}
	w.Header().Set("Cache-Control", cacheRevalidate)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(b)
}

func servePlaceholder(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", cacheRevalidate)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(placeholderPage))
}
