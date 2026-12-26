// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/disks"

	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// TestRunLooksAtDisks: after the hardware, on the same connection, meshi
// runs ump's script as ump says to, for the system that runs.
func TestRunLooksAtDisks(t *testing.T) {
	for name, mode := range map[string]Mode{"inspect": ModeInspect, "acquire": ModeAcquire} {
		srv := startServer(t, inspecttest.AcquireAMDRyzenNVMe)
		srv.SetDisks(inspecttest.DisksData)
		target := targetOf(srv)
		target.Mode = mode
		res, err := Run(t.Context(), target)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res.Hardware.Arch != "amd64" || res.Disks == nil || res.Disks.Reason != "" || res.Disks.Survey == nil {
			t.Fatalf("%s: %+v", name, res)
		}
		if s := res.Disks.Survey; s.Word() != disks.HasData || len(s.Disks) != 3 || s.From != disks.FromRunning {
			t.Errorf("%s: the look found %+v", name, s)
		}
		looks := srv.Looks()
		if len(looks) != 1 || len(srv.Commands()) != 1 || len(srv.Attempts()) != 1 {
			t.Fatalf("%s: %d looks, commands %q, logins %v", name, len(looks), srv.Commands(), srv.Attempts())
		}
		if first, _, _ := strings.Cut(looks[0], "\n"); !strings.Contains(first, "mode=running") || !strings.Contains(first, "limit=60") || !strings.Contains(first, "folders=0") {
			t.Errorf("%s: the script starts with %q", name, first)
		}
	}
}

// TestLookMarkers: each look has a marker of its own.
func TestLookMarkers(t *testing.T) {
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	for range 2 {
		if _, err := Run(t.Context(), targetOf(srv)); err != nil {
			t.Fatal(err)
		}
	}
	if looks := srv.Looks(); len(looks) != 2 || looks[0] == looks[1] {
		t.Error("two looks have the same marker")
	}
}

// padded is a recording with lines before it, as a login script writes
// them, so that the answer has size bytes.
func padded(recording string, size int) string {
	n := size - len(recording)
	return strings.Repeat("x", n-1) + "\n" + recording
}

// TestLookFails: a look that fails says why in meshi's own words, and the
// inspection goes on without it.
func TestLookFails(t *testing.T) {
	const planted = "planted-by-the-server"
	for name, tc := range map[string]struct {
		setup  func(*inspecttest.Server)
		reason string
	}{
		"not root":             {func(s *inspecttest.Server) { s.SetDisks(inspecttest.DisksNoRoot) }, "not root: the look needs root or sudo without a password"},
		"cut":                  {func(s *inspecttest.Server) { s.SetLook(inspecttest.LookCut) }, "the server refused the look, or the connection to it ended"},
		"no session":           {func(s *inspecttest.Server) { s.SetLook(inspecttest.LookRefused) }, "the server refused the look, or the connection to it ended"},
		"too long":             {func(s *inspecttest.Server) { s.SetDisks(padded(inspecttest.DisksData, disks.MaxOutput+1)) }, "the server's answer is longer than 1 MiB"},
		"no answer":            {func(s *inspecttest.Server) { s.SetDisks("") }, "its answer could not be read: "},
		"another one":          {func(s *inspecttest.Server) { s.SetDisks(planted + "\n" + planted) }, "its answer could not be read: "},
		"from a rescue system": {func(s *inspecttest.Server) { s.SetDisks(inspecttest.DisksEmpty) }, "the server answered another look than meshi asked for"},
		"broken": {func(s *inspecttest.Server) {
			s.SetDisks(strings.Replace(inspecttest.DisksData, "\nran\tpvs\t0\n", "\nran\tpvs\t0\n"+planted+"\t1\n", 1))
		}, "its answer could not be read: section volumes, line "},
	} {
		srv := startServer(t, inspecttest.AMDRyzenNVMe)
		srv.SetStderr(planted)
		tc.setup(srv)
		res, err := Run(t.Context(), targetOf(srv))
		if err != nil {
			t.Errorf("%s: the inspection failed: %v", name, err)
			continue
		}
		if len(res.Hardware.Disks) != 2 || res.Disks == nil || res.Disks.Survey != nil || !strings.HasPrefix(res.Disks.Reason, tc.reason) {
			t.Errorf("%s: %+v", name, res.Disks)
			continue
		}
		if strings.Contains(res.Disks.Reason, planted) || len(res.Disks.Reason) > 256 {
			t.Errorf("%s: the reason %q", name, res.Disks.Reason)
		}
	}
}

// TestLookAtTheLimit: an answer of exactly 1 MiB is read.
func TestLookAtTheLimit(t *testing.T) {
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	// the marker of the recording is as long as a look's own
	srv.SetDisks(padded(inspecttest.DisksData, disks.MaxOutput))
	res, err := Run(t.Context(), targetOf(srv))
	if err != nil || res.Disks.Survey == nil {
		t.Fatalf("%+v, %v", res, err)
	}
}

// TestLookHangs: a look that does not end is given up with the context,
// and the hardware stays.
func TestLookHangs(t *testing.T) {
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	srv.SetLook(inspecttest.LookHangs)
	ctx, late := lateContext(t)
	go func() {
		for len(srv.Looks()) == 0 && t.Context().Err() == nil {
			time.Sleep(time.Millisecond)
		}
		late()
	}()
	res, err := Run(ctx, targetOf(srv))
	if err != nil {
		t.Fatal(err)
	}
	if res.Disks.Reason != "the look did not end within 60 seconds" || len(res.Hardware.Disks) != 2 {
		t.Errorf("%+v", res.Disks)
	}
}

// lateContext is a context whose time is over once the function is called.
func lateContext(t *testing.T) (context.Context, func()) {
	c := &overdue{Context: t.Context(), done: make(chan struct{})}
	return c, func() { close(c.done) }
}

type overdue struct {
	context.Context
	done chan struct{}
}

func (c *overdue) Done() <-chan struct{} { return c.done }

func (c *overdue) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// answers is a Session that answers a look.
type answers func(ctx context.Context, script string, stdout, stderr io.Writer) (int, error)

func (a answers) Run(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if command != LookCommand {
		return 0, errors.New("another command")
	}
	script, err := io.ReadAll(stdin)
	if err != nil {
		return 0, err
	}
	return a(ctx, string(script), stdout, stderr)
}

// TestLookInRescue: the look in a rescue system says so to the script, has
// its own time, and passes on the script's refusals.
func TestLookInRescue(t *testing.T) {
	var asked string
	var left time.Duration
	s := answers(func(ctx context.Context, script string, stdout, _ io.Writer) (int, error) {
		asked, _, _ = strings.Cut(script, "\n")
		deadline, _ := ctx.Deadline()
		left = time.Until(deadline)
		_, err := io.WriteString(stdout, inspecttest.DisksAnswer(inspecttest.DisksEmpty, script))
		return 0, err
	})
	look := LookAtDisks(t.Context(), s, disks.Options{Rescue: true}, "")
	if look.Survey == nil || look.Survey.Word() != disks.Blank || look.Survey.From != disks.FromRescue {
		t.Errorf("%+v", look)
	}
	if !strings.Contains(asked, "mode=rescue") || !strings.Contains(asked, "limit=180") || left > RescueLookTimeout || left < disks.LimitRescue {
		t.Errorf("the script %q, with %s", asked, left)
	}

	running := answers(func(_ context.Context, script string, stdout, _ io.Writer) (int, error) {
		_, err := io.WriteString(stdout, inspecttest.DisksAnswer(inspecttest.DisksOldSystem, script))
		return 0, err
	})
	if look := LookAtDisks(t.Context(), running, disks.Options{Rescue: true}, ""); look.Survey != nil || look.Reason != "the server answered another look than meshi asked for" {
		t.Errorf("an answer from the running system: %+v", look)
	}

	marker := "0123456789abcdef0123456789abcdef"
	for refused, want := range map[string]string{
		"not-in-memory": NotInMemory, "not-linux": disks.ErrNotLinux.Error(), "installer-running": disks.ErrInstallerRunning.Error(),
	} {
		s := answers(func(_ context.Context, script string, stdout, _ io.Writer) (int, error) {
			_, err := io.WriteString(stdout, inspecttest.DisksAnswer(marker+" about\nrefused "+refused+"\n"+marker+" end ok\n", script))
			return 1, err
		})
		if look := LookAtDisks(t.Context(), s, disks.Options{Rescue: true}, ""); look.Survey != nil || look.Reason != want {
			t.Errorf("%s: %+v", refused, look)
		}
	}

	ctx, late := lateContext(t)
	hangs := answers(func(ctx context.Context, _ string, _, _ io.Writer) (int, error) {
		late()
		<-ctx.Done()
		return -1, ctx.Err()
	})
	if look := LookAtDisks(ctx, hangs, disks.Options{Rescue: true}, ""); look.Reason != "the look did not end within 3 minutes" {
		t.Errorf("%+v", look)
	}
}

// TestLookHoldsPassword: an answer that holds the password, as it is,
// escaped or in another case, is dropped whole.
func TestLookHoldsPassword(t *testing.T) {
	const password = "Correct Horse-Battery"
	for name, label := range map[string]string{
		"escaped":      `Correct\040Horse-Battery`,
		"blkid's":      `Correct\134x20Horse-Battery`,
		"another case": `correct\040horse-battery`,
		"inside":       `xx-CORRECT\040HORSE-BATTERY-yy`,
		"none":         "backup",
	} {
		srv := startServer(t, inspecttest.AMDRyzenNVMe)
		srv.SetPassword(password)
		srv.SetMethods(inspecttest.MethodPassword)
		srv.SetDisks(strings.Replace(inspecttest.DisksData, "label=backup", "label="+label, 1))
		target := targetOf(srv)
		target.Signer, target.Password, target.KnownHostKey = nil, password, srv.HostKeyFingerprint()
		res, err := Run(t.Context(), target)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		dropped := res.Disks.Survey == nil && res.Disks.Reason == ErrPasswordInAnswer.Error()
		if want := name != "none"; dropped != want {
			t.Errorf("%s: %+v", name, res.Disks)
		}
	}
}

// TestLookHoldsOneOfPasswords: a rescue system's disks may hold the
// account's password and the host's own; either has the answer dropped, and
// "" stands for none.
func TestLookHoldsOneOfPasswords(t *testing.T) {
	const account, host = "Correct Horse-Battery", "Staple-7Qx"
	for name, tc := range map[string]struct {
		label     string
		passwords []string
		dropped   bool
	}{
		"the first":        {`Correct\040Horse-Battery`, []string{account, host}, true},
		"the last":         {"staple-7qx", []string{account, host}, true},
		"after none":       {host, []string{"", host}, true},
		"neither":          {"backup", []string{account, host}, false},
		"none to look for": {host, []string{"", ""}, false},
		"none given":       {host, nil, false},
	} {
		s := answers(func(_ context.Context, script string, stdout, _ io.Writer) (int, error) {
			_, err := io.WriteString(stdout, inspecttest.DisksAnswer(strings.Replace(inspecttest.DisksData, "label=backup", "label="+tc.label, 1), script))
			return 0, err
		})
		look := LookAtDisks(t.Context(), s, disks.Options{}, tc.passwords...)
		if dropped := look.Survey == nil && look.Reason == ErrPasswordInAnswer.Error(); dropped != tc.dropped || !dropped && look.Survey == nil {
			t.Errorf("%s: %+v", name, look)
		}
	}
}

// TestLookCommand: the command starts the script, through sudo where the
// user is not root and sudo asks for no password, whatever shell the user
// logs in to. The script is a line here that says how it was started.
func TestLookCommand(t *testing.T) {
	if LookCommand != inspecttest.LookCommand {
		t.Errorf("the fake server waits for %q", inspecttest.LookCommand)
	}
	if strings.Contains(disks.Command, "'") {
		t.Fatalf("ump's command holds a quote that ends meshi's: %s", disks.Command)
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh here")
	}
	// the shells find these three, sh and nothing else
	dir := t.TempDir()
	for file, body := range map[string]string{
		"id": `echo "$ID"`, "sudo": `[ "$SUDO" = yes ] && [ "$1" = -n ] && shift && THROUGH=sudo exec "$@"`, "true": "exit 0",
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("#!"+sh+"\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(sh, filepath.Join(dir, "sh")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sh", "bash", "dash", "ksh", "zsh", "csh", "tcsh", "fish"} {
		shell, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		for _, tc := range []struct{ name, id, sudo, want string }{
			{"root", "0", "yes", "without sudo"},
			{"sudo without a password", "1000", "yes", "through sudo"},
			{"no sudo", "1000", "no", "without sudo"},
		} {
			cmd := exec.CommandContext(t.Context(), shell, "-c", LookCommand)
			cmd.Env = []string{"PATH=" + dir, "HOME=" + dir, "ID=" + tc.id, "SUDO=" + tc.sudo}
			cmd.Stdin = strings.NewReader(`if [ "$THROUGH" = sudo ]; then echo through sudo; else echo without sudo; fi` + "\n")
			out, err := cmd.CombinedOutput()
			if got := strings.TrimSpace(string(out)); err != nil || got != tc.want {
				t.Errorf("%s, %s: it ran %q (%v), want %q", name, tc.name, got, err, tc.want)
			}
		}
	}
}

func targetOf(srv *inspecttest.Server) Target {
	return Target{Address: srv.Host, Port: srv.Port, User: "root", Signer: srv.ClientSigner}
}

// TestLookDropsFolders: the folders that the script measures only when asked
// to (dir) are dropped. A known one stays, and so does a place where more of
// the system's own file system is mounted.
func TestLookDropsFolders(t *testing.T) {
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	srv.SetDisks(strings.Replace(inspecttest.DisksData, "folder\t/srv\t8\n", "folder\t/var/lib/mysql\t99999999\nfolder\t/shop\t99999998\ndir\t/home/alice/letters\t99999999\ndir\t/usr\t99999999\n", 1))
	res, err := Run(t.Context(), targetOf(srv))
	if err != nil || res.Disks.Survey == nil {
		t.Fatalf("%+v, %v", res, err)
	}
	var folders []string
	for _, x := range res.Disks.Survey.Things {
		for _, f := range x.Folders {
			folders = append(folders, f.Path)
		}
	}
	if strings.Join(folders, " ") != "/var/lib/mysql /shop" {
		t.Errorf("folders %q", folders)
	}
}
