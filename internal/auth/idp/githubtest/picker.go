// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package githubtest

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// pickerPage is the page in place of GitHub's sign-in and authorization: a
// button per account, no JavaScript. The form posts to the authorization endpoint,
// which redirects back to the client.
var pickerPage = template.Must(template.New("picker").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
<style>
body { font-family: system-ui, sans-serif; max-width: 34rem; margin: 3rem auto; padding: 0 1rem; color: #1f2328; }
ul { list-style: none; padding: 0; }
li { margin: 0.5rem 0; display: flex; gap: 0.75rem; align-items: baseline; }
button { font: inherit; padding: 0.4rem 1rem; min-width: 6rem; cursor: pointer; }
.detail { color: #59636e; }
.note { color: #59636e; font-size: 0.9rem; }
</style>
</head>
<body>
<main>
<h1>{{.Title}}</h1>
<p>The OAuth App {{.Client}} asks for access to your account{{if .Scope}} with the scopes {{.Scope}}{{end}}. Pick the account to sign in as.</p>
<form method="post" action="{{.Action}}">
<input type="hidden" name="request" value="{{.Request}}">
<ul>
{{- range .People}}
<li><button type="submit" name="user" value="{{.Name}}">{{.Name}}</button><span class="detail">{{.Detail}}</span></li>
{{- end}}
</ul>
<p><button type="submit" name="cancel" value="1">Cancel</button></p>
</form>
<p class="note">A fake GitHub for development and tests. Nobody's password is asked for.</p>
</main>
</body>
</html>
`))

// messagePage is a page with one sentence: an error the provider shows
// instead of redirecting, or the end of a sign-out.
var messagePage = template.Must(template.New("message").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>{{.Title}}</title>
</head>
<body>
<main>
<h1>{{.Title}}</h1>
<p>{{.Message}}</p>
</main>
</body>
</html>
`))

// pickerPerson is a button of the picker page.
type pickerPerson struct {
	Name   string
	Detail string
}

// pickerData fills pickerPage.
type pickerData struct {
	Title   string
	Client  string
	Scope   string
	Action  string
	Request string
	People  []pickerPerson
}

// pageHeaders are the headers of the fake's HTML pages. The policy sets
// no form-action: browsers apply it to the redirect after the form, which
// goes to the client.
func pageHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
}

// renderPicker writes the picker page.
func renderPicker(w http.ResponseWriter, d pickerData) {
	var b bytes.Buffer
	if err := pickerPage.Execute(&b, d); err != nil {
		http.Error(w, "rendering the picker page failed", http.StatusInternalServerError)
		return
	}
	pageHeaders(w)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b.Bytes())
}

// renderMessage writes a page with one sentence.
func renderMessage(w http.ResponseWriter, status int, title, message string) {
	var b bytes.Buffer
	if err := messagePage.Execute(&b, struct{ Title, Message string }{title, message}); err != nil {
		http.Error(w, message, status)
		return
	}
	pageHeaders(w)
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}

// requestField finds the picker request's ID in the page.
var requestField = regexp.MustCompile(`name="request" value="([A-Za-z0-9_-]+)"`)

// pick does what a person does in a browser: it opens authURL with client
// (which must not follow redirects), presses the button of name on the
// picker page, and returns where the provider redirects to. When the
// provider redirects at once (an automatic approval or an error), it
// returns that.
func pick(ctx context.Context, client *http.Client, authURL, name string) (*url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, authURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("opening the authorization endpoint: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("reading the picker page: %w", err)
	}
	if loc, ok := redirected(resp); ok {
		return loc, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the authorization endpoint answered %s: %s", resp.Status, pageText(body))
	}
	m := requestField.FindSubmatch(body)
	if m == nil {
		return nil, fmt.Errorf("the authorization endpoint's page has no picker form")
	}
	form := url.Values{"request": {string(m[1])}, "user": {name}}
	action := *resp.Request.URL
	action.RawQuery = ""
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, action.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err = client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("submitting the picker form: %w", err)
	}
	body, _ = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	if loc, ok := redirected(resp); ok {
		return loc, nil
	}
	return nil, fmt.Errorf("the picker form answered %s: %s", resp.Status, pageText(body))
}

// redirected returns the Location of a redirect.
func redirected(resp *http.Response) (*url.URL, bool) {
	switch resp.StatusCode {
	case http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect:
		loc, err := resp.Location()
		return loc, err == nil
	}
	return nil, false
}

// pageMessage finds the sentence of a message page.
var pageMessage = regexp.MustCompile(`(?s)<p>(.*?)</p>`)

// pageText is the sentence of an error page, or the start of another
// answer, for an error message.
func pageText(body []byte) string {
	if m := pageMessage.FindSubmatch(body); m != nil {
		return html.UnescapeString(string(m[1]))
	}
	s := strings.TrimSpace(string(body))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// noRedirects is a copy of c that returns redirects instead of following
// them.
func noRedirects(c *http.Client) *http.Client {
	cc := *c
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cc
}
