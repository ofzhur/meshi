// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/apiserver"
	authconfig "github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// TestTerminalServers: they are no others of the fakes, and what the Playwright
// tests have of them is as it was.
func TestTerminalServers(t *testing.T) {
	seen := map[string]bool{}
	others, _ := fakehetzner.DefaultRobot()
	for _, s := range others {
		seen[s.Name], seen[s.IPv4] = true, true
	}
	for _, list := range [][]existingServer{existingServers(), takeoverServers(), rescueServers()} {
		for _, s := range list {
			seen[s.name], seen[s.ipv4], seen[fmt.Sprint(s.number)] = true, true, true
		}
	}
	documentation := netip.MustParsePrefix("192.0.2.0/24")
	var got []string
	for _, s := range terminalServers() {
		if seen[s.name] || seen[s.ipv4] || seen[fmt.Sprint(s.number)] {
			t.Errorf("%s has the name, the address or the number of another server", s.name)
		}
		seen[s.name], seen[s.ipv4], seen[fmt.Sprint(s.number)] = true, true, true
		if a, err := netip.ParseAddr(s.ipv4); err != nil || !documentation.Contains(a) {
			t.Errorf("%s: %s is no address of the documentation", s.name, s.ipv4)
		}
		got = append(got, fmt.Sprintf("%d %s", s.number, s.name))
	}
	const want = "2345731 shell-web-01, 2345732 shell-talos-01, 2345733 shell-node-01, 2345734 shell-strict-01, " +
		"2345741 shell-chromium, 2345742 shell-firefox, 2345743 shell-webkit"
	if s := strings.Join(got, ", "); s != want {
		t.Errorf("the servers are %s, and ui/e2e/env.ts has %s", s, want)
	}
}

// TestTerminalSetting: --terminals turns terminals on, which wait for a key as long
// as the sessions of --auth-idle-timeout, and meshi takes that.
func TestTerminalSetting(t *testing.T) {
	const publicURL = "http://127.0.0.1:18085"
	idps, err := startIDPs(publicURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeIDPs(idps) })
	for idle, want := range map[time.Duration]time.Duration{0: 15 * time.Minute, 4 * time.Minute: 4 * time.Minute, 45 * time.Second: time.Minute} {
		path, err := writeAuthYAML(t.TempDir(), publicURL, idps, true, idle)
		if err != nil {
			t.Fatal(err)
		}
		c, err := authconfig.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if tm := c.File.Terminal; !tm.Enabled || tm.IdleTimeout.Duration != want {
			t.Errorf("idle for %s: the terminals of auth.yaml are %+v", idle, tm)
		}
	}
}

// TestFakeShell types what the banner and the documents say into the shell.
func TestFakeShell(t *testing.T) {
	sshd, err := inspecttest.Start("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sshd.Close() })
	sshd.SetShell(&inspecttest.Shell{Run: fakeShell("shell-web-01", sshd.RotateHostKey)})
	before := sshd.HostKeyFingerprint()
	c, err := ssh.Dial("tcp", sshd.Addr, &ssh.ClientConfig{
		User: "root", Auth: []ssh.AuthMethod{ssh.PublicKeys(sshd.ClientSigner)}, HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	var shown syncBuffer
	s.Stdout = &shown
	in, err := s.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RequestPty("xterm-256color", 24, 80, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Shell(); err != nil {
		t.Fatal(err)
	}
	const prompt = "root@shell-web-01:~# "
	read := 0
	// says waits for a text after what came before it.
	says := func(want string) string {
		t.Helper()
		var out string
		waitFor(t, fmt.Sprintf("%q", want), 30*time.Second, func() error {
			all := shown.String()[read:]
			at := strings.Index(all, want)
			if at < 0 {
				return fmt.Errorf("the shell shows %q", all)
			}
			out = all[:at]
			read += at + len(want)
			return nil
		})
		return out
	}
	types := func(text string) {
		t.Helper()
		if _, err := io.WriteString(in, text); err != nil {
			t.Fatal(err)
		}
	}
	says(prompt)
	types("echo hällo\x7f\x7f\x7flp\r")
	says("\r\nhälp\r\n" + prompt)
	types("size\r")
	says("80 columns, 24 rows\r\n" + prompt)
	if err := s.WindowChange(50, 132); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the new size", 30*time.Second, func() error {
		types("size\r")
		if out := says(" rows\r\n" + prompt); !strings.Contains(out, "132 columns, 50") {
			return fmt.Errorf("%q", out)
		}
		return nil
	})
	types("nothing\r\x1b[A\x1b[A\x1b[Bxx\x03")
	says("nothing: command not found\r\n" + prompt)
	says("\r\x1b[K" + prompt + "size\r\x1b[K" + prompt + "nothingxx^C\r\n" + prompt)
	types("brackets on\r")
	says("\x1b[?2004h")
	types(pasteBegins + "echo one\necho two\n" + pasteEnds)
	if out := says("echo two\r\n"); strings.Contains(out, prompt+prompt) {
		t.Errorf("a paste ran at once: %q", out)
	}
	types("\r")
	says("one\r\ntwo\r\n" + prompt)
	types("keys\r")
	says("Ctrl+D ends it.\r\n")
	types("\x1b[A")
	says("1b 5b 41")
	types("\x04tries\r")
	says("\x1b]52;c;")
	says("the link leads nowhere.\r\n" + prompt)
	types("flood marks\r")
	says("c\u0302\u0300\u0300\x1b[1;38;5;3md\u0303\u0300\u0300")
	types("\x03")
	says("^C\r\n" + prompt)
	types("flood\r")
	says("meshi meshi")
	types("\x03")
	says("^C\r\n" + prompt)
	types("rekey\r")
	says("another host key from now on.\r\n" + prompt)
	if sshd.HostKeyFingerprint() == before {
		t.Error("the host key is the same")
	}
	types("exit\r")
	if err := s.Wait(); err != nil {
		t.Errorf("the shell ended with %v", err)
	}
}

// TestServeTerminals: in the dev server with --terminals alice opens a shell on
// shell-web-01, as the page does.
func TestServeTerminals(t *testing.T) {
	d := startDevserver(t, "--auth=all", "--terminals")
	if banner := d.stdout.String(); !strings.Contains(banner, "shell-web-01     has a shell") {
		t.Errorf("the banner says nothing of the terminals:\n%s", banner)
	}
	b := newBrowser(t, d.base)
	b.step("/api/v1/auth/login/password", map[string]string{"username": "alice", "password": alicePassword}, "mfa")
	out := b.step("/api/v1/auth/login/mfa", map[string]string{"code": totp.CodeAt(totpSeed("alice"), totp.StepAt(time.Now()))}, "done")
	var signedIn struct {
		Factor struct {
			Ticket string `json:"ticket"`
		} `json:"factor"`
	}
	if err := json.Unmarshal([]byte(out), &signedIn); err != nil || signedIn.Factor.Ticket == "" {
		t.Fatalf("the sign-in gives no proof of the second factor: %s (%v)", out, err)
	}
	detail := func(number int) (h apiserver.HostDetail) {
		t.Helper()
		code, _, out := b.do(http.MethodGet, hostPath(number), nil)
		if code != http.StatusOK || json.Unmarshal([]byte(out), &h) != nil || h.SSH == nil {
			t.Fatalf("host %d: %d %s", number, code, out)
		}
		return h
	}
	for _, srv := range terminalServers() {
		h := detail(srv.number)
		if known := h.SSH.HostKey != ""; known != srv.accountKey || h.SSH.TerminalProblem != "" || (h.Consumer != nil) != (srv.number == terminalNode) {
			t.Errorf("%s: %+v, claimed by %+v", srv.name, h.SSH, h.Consumer)
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(d.base, "http")+hostPath(terminalWeb)+"/terminal", &websocket.DialOptions{
		HTTPClient: b.c, HTTPHeader: http.Header{"Origin": {d.base}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.CloseNow() }()
	open, err := json.Marshal(map[string]any{
		"type": "open", "page": b.page, "ticket": signedIn.Factor.Ticket, "login": detail(terminalWeb).SSH.Login, "looked": true, "cols": 80, "rows": 24,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.Write(ctx, websocket.MessageText, open); err != nil {
		t.Fatal(err)
	}
	shown := ""
	says := func(want string) {
		t.Helper()
		for !strings.Contains(shown, want) {
			_, data, err := ws.Read(ctx)
			if err != nil {
				t.Fatalf("%v, after %q", err, shown)
			}
			shown += string(data)
		}
	}
	// What comes before the shell is there goes nowhere.
	says("root@shell-web-01:~# ")
	if err := ws.Write(ctx, websocket.MessageBinary, []byte("echo it works\r")); err != nil {
		t.Fatal(err)
	}
	says("\nit works\r\n")
}

// hostPath is the path of a host of terminalAccount in the API.
func hostPath(number int) string {
	return "/api/v1/hosts/" + namespace + "/" + v1alpha1.HostName(terminalAccount, fmt.Sprint(number))
}
