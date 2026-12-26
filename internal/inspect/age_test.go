// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

func newHostKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// ageBox is a system that the question's script looks at: a folder with its /etc,
// /root, /home, /var and /proc, and tools of its own in front of the PATH.
type ageBox struct {
	t   *testing.T
	dir string
	key ssh.PublicKey
}

func newAgeBox(t *testing.T, made time.Time) *ageBox {
	t.Helper()
	b := &ageBox{t: t, dir: t.TempDir(), key: newHostKey(t)}
	b.tool("timeout", `shift; exec "$@"`)
	b.tool("journalctl", `only=
while [ $# -gt 0 ]; do
  if [ "$1" = -t ]; then only="$only $2"; shift; fi
  shift
done
awk -v only="$only " '{ ident = $3; sub(/\[.*/, "", ident) } only == " " || index(only, " " ident " ")' "`+b.dir+`/journal"`)
	b.log(made, "kernel", "Linux version 6.8.0-31-generic")
	b.log(made.Add(20*time.Second), "systemd-logind[600]", "New seat seat0.")
	b.log(made.Add(time.Minute), "sshd[640]", "Server listening on 0.0.0.0 port 22.")
	b.log(made.Add(2*time.Minute), "sshd[640]", "Failed password for root from 198.51.100.7 port 50122 ssh2")
	b.accepts("sshd[812]", ownPort)
	b.tool("id", "echo 0")
	b.tool("who", "")
	b.tool("last", `echo "reboot   system boot  6.1.0-28-amd64 Thu Dec 24 08:00   still running"
echo
echo "wtmp begins Thu Dec 24 08:00:01 2026"`)
	real := `exec /usr/bin/stat "$@"`
	if _, err := exec.Command("stat", "-c", "%Y", b.dir).Output(); err != nil {
		real = `exec /usr/bin/stat -f %m "$3"` // (macOS)
	}
	// (nobody can set when a folder was made)
	b.tool("stat", `if [ "$2" = %W ]; then exec cat "`+b.dir+`/born/${3##*/}"; fi
`+real)
	b.born("var/log/journal", made.Add(-100*24*time.Hour))
	b.born("var/log/journal/"+ownLog, made.Add(3*time.Second))
	b.file("etc/ssh/sshd_config", "PermitRootLogin yes\n", made)
	b.file("etc/ssh/ssh_host_ed25519_key", "private\n", made)
	b.file("etc/ssh/ssh_host_ed25519_key.pub", string(ssh.MarshalAuthorizedKey(b.key)), made)
	b.file("etc/machine-id", ownLog+"\n", made)
	b.file("proc/uptime", "3671.52 14000.11\n", made)
	b.listens("tcp", "00000000:0016 7001", "0100007F:1538 7003")
	b.listens("tcp6", noAddress+":0016 7002", "00000000000000000000000001000000:1F90 7004")
	// the processes above the question, up from the one that starts it here
	b.process(os.Getpid(), "sshd-session", 812)
	b.process(812, "sshd-session", 640)
	b.process(640, "sshd", 1, "/dev/null", "socket:[6001]", "socket:[7001]", "socket:[7002]")
	b.process(1, "systemd", 0, "/dev/null", "socket:[7003]", "socket:[7004]", "socket:[7100]")
	b.file("root/.bashrc", "# ~/.bashrc\n", made)
	b.file("home/debian/.profile", "# ~/.profile\n", made)
	b.file("var/lib/cloud/instance/user-data.txt", "", made)
	return b
}

// ownLog is the box's machine-id, and the name of its own folder in the place of the logs.
const ownLog = "0123456789abcdef0123456789abcdef"

// born has the system have a folder that was made then.
func (b *ageBox) born(name string, at time.Time) {
	b.t.Helper()
	if err := os.MkdirAll(filepath.Join(b.dir, name), 0o755); err != nil {
		b.t.Fatal(err)
	}
	b.file("born/"+filepath.Base(name), fmt.Sprintf("%d\n", at.Unix()), at)
}

// noAddress is an IPv6 socket's address that is any, as /proc says it.
const noAddress = "00000000000000000000000000000000"

// listens has the system's table of TCP connections, tcp or tcp6, have a socket that
// listens for each of these: its address and port, and its inode. It has a connection
// of the port of SSH too.
func (b *ageBox) listens(table string, sockets ...string) {
	b.t.Helper()
	text := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	for i, s := range sockets {
		at, inode, _ := strings.Cut(s, " ")
		text += fmt.Sprintf("%4d: %s 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 %s 1 0000000000000000 100 0 0 10 0\n", i, at, inode)
	}
	text += fmt.Sprintf("%4d: 0B0200C0:0016 010200C0:C001 01 00000000:00000000 02:000AEB2F 00000000     0        0 6001 2 0000000000000000 20 4 30 10 -1\n", len(sockets))
	b.file("proc/net/"+table, text, time.Now())
}

// process has the system run a process, which its parent started, with these files open.
func (b *ageBox) process(pid int, name string, parent int, open ...string) {
	b.t.Helper()
	dir := fmt.Sprintf("proc/%d", pid)
	b.remove(dir)
	b.file(dir+"/status", fmt.Sprintf("Name:\t%s\nUmask:\t0022\nState:\tS (sleeping)\nPid:\t%d\nPPid:\t%d\n", name, pid, parent), time.Now())
	if err := os.Mkdir(filepath.Join(b.dir, dir, "fd"), 0o755); err != nil {
		b.t.Fatal(err)
	}
	for i, target := range open {
		if err := os.Symlink(target, filepath.Join(b.dir, dir, "fd", strconv.Itoa(i))); err != nil {
			b.t.Fatal(err)
		}
	}
}

// ownPort is the port that the login of the question comes from.
const ownPort = 40001

// log adds a line to the system's log.
func (b *ageBox) log(at time.Time, ident, text string) {
	b.t.Helper()
	path := filepath.Join(b.dir, "journal")
	was, _ := os.ReadFile(path)
	line := fmt.Sprintf("%d.%06d node-1 %s: %s\n", at.Unix(), 123456, ident, text)
	if err := os.WriteFile(path, append(was, line...), 0o600); err != nil {
		b.t.Fatal(err)
	}
}

// logsFrom has the log begin at at, with no login.
func (b *ageBox) logsFrom(at time.Time) {
	b.t.Helper()
	b.remove("journal")
	b.log(at, "kernel", "Linux version 6.8.0-31-generic")
}

// installed has the system be one that an installer made an hour before now: its first
// start is 3 minutes after its host keys.
func (b *ageBox) installed(now time.Time) {
	b.t.Helper()
	started := now.Add(-time.Hour + 3*time.Minute)
	b.logsFrom(started)
	b.born("var/log/journal", now.Add(-time.Hour-3*time.Second))
	b.born("var/log/journal/"+ownLog, started.Add(2*time.Second))
	b.accepts("sshd[812]", ownPort)
}

// accepts adds a login over SSH, from that port of meshi's address.
func (b *ageBox) accepts(ident string, port int) {
	b.t.Helper()
	b.log(time.Now(), ident, fmt.Sprintf("Accepted publickey for root from 192.0.2.250 port %d ssh2: ED25519 SHA256:0123456789abcdef", port))
	b.log(time.Now(), ident, "pam_unix(sshd:session): session opened for user root(uid=0) by root(uid=0)")
}

func (b *ageBox) tool(name, body string) {
	b.t.Helper()
	path := filepath.Join(b.dir, "bin", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		b.t.Fatal(err)
	}
}

func (b *ageBox) file(name, text string, made time.Time) {
	b.t.Helper()
	path := filepath.Join(b.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		b.t.Fatal(err)
	}
	b.since(name, made)
}

func (b *ageBox) since(name string, made time.Time) {
	b.t.Helper()
	if err := os.Chtimes(filepath.Join(b.dir, name), made, made); err != nil {
		b.t.Fatal(err)
	}
}

func (b *ageBox) remove(name string) {
	b.t.Helper()
	if err := os.RemoveAll(filepath.Join(b.dir, name)); err != nil {
		b.t.Fatal(err)
	}
}

// ask runs the script, as a login does, with this shell.
func (b *ageBox) ask(shell string) string {
	b.t.Helper()
	script := strings.NewReplacer(
		"PATH=/usr/local/sbin", "PATH="+filepath.Join(b.dir, "bin")+":/usr/local/sbin",
		"etc=/etc\n", "etc="+b.dir+"/etc\n", "root=/root\n", "root="+b.dir+"/root\n", "home=/home\n", "home="+b.dir+"/home\n",
		"var=/var\n", "var="+b.dir+"/var\n", "proc=/proc\n", "proc="+b.dir+"/proc\n",
	).Replace(ageScript)
	if strings.Count(script, b.dir) != 6 {
		b.t.Fatalf("the script does not look at the places of the test:\n%s", script)
	}
	args := strings.Fields(strings.TrimPrefix(AgeCommand, "sh "))
	cmd := exec.CommandContext(b.t.Context(), shell, args...)
	cmd.Env = append(os.Environ(), fmt.Sprintf("SSH_CONNECTION=192.0.2.250 %d 203.0.113.10 22", ownPort))
	cmd.Stdin = strings.NewReader(script)
	var said strings.Builder
	cmd.Stderr = &said
	out, err := cmd.Output()
	if err != nil || said.String() != "" {
		b.t.Fatalf("%s: %v, %q", shell, err, said.String())
	}
	return string(out)
}

// TestFolderBorn: stat of a Linux system says when a folder was made, whatever its time of
// change says; the boxes of the other tests have one of their own.
func TestFolderBorn(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux has the stat of the question")
	}
	dir := t.TempDir()
	if err := os.Chtimes(dir, time.Unix(1, 0), time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), "stat", "-c", "%W", dir).Output()
	at, bad := seconds(strings.TrimSpace(string(out)))
	if err != nil || bad != nil {
		t.Fatalf("%q: %v, %v", out, err, bad)
	}
	if at == 0 {
		t.Skip("this file system does not know it")
	}
	if off := time.Since(time.Unix(at, 0)); off < -time.Second || off > time.Minute {
		t.Errorf("made %s ago", off)
	}
}

// TestAgeScript: the question finds the age of a system and the signs that somebody
// used it, whichever shell sh is there.
func TestAgeScript(t *testing.T) {
	for name, tc := range map[string]struct {
		change  func(b *ageBox, now time.Time)
		problem string
		used    string
		others  bool
		made    time.Duration
	}{
		"fresh": {made: time.Hour},
		"somebody works there, and who knows nothing": {change: func(b *ageBox, _ time.Time) {
			b.tool("last", "exit 127")
			b.accepts("sshd-session[901]", 50122)
		}, others: true, made: time.Hour},
		"a tool was there before": {change: func(b *ageBox, now time.Time) {
			b.logsFrom(now.Add(-2 * time.Hour))
			b.accepts("sshd[800]", 50122)
			b.accepts("sshd[812]", ownPort)
		}, others: true, made: time.Hour},
		"a login that the log says in words of its own": {change: func(b *ageBox, now time.Time) {
			b.log(now, "sshd[901]", "Accepted publickey for root out of nowhere")
		}, others: true, made: time.Hour},
		"sshd of OpenSSH 9.8": {change: func(b *ageBox, now time.Time) {
			b.logsFrom(now.Add(-2 * time.Hour))
			b.accepts("sshd-session[812]", ownPort)
		}, made: time.Hour},
		"a login at the console, in the log": {change: func(b *ageBox, now time.Time) {
			b.log(now, "login[700]", "pam_unix(login:session): session opened for user root(uid=0) by root(uid=0)")
		}, used: UsedLogin, made: time.Hour},
		"a who that lists meshi's own login": {change: func(b *ageBox, _ time.Time) {
			b.tool("who", `echo "root     sshd         2026-12-24 09:00 (192.0.2.250)"`)
		}, made: time.Hour},
		"a who that lists sshd's terminal": {change: func(b *ageBox, _ time.Time) {
			b.tool("who", `echo "root     sshd pts/0   2026-12-24 09:00 (192.0.2.250)"`)
		}, used: UsedLogin, made: time.Hour},
		"no journal":               {change: func(b *ageBox, _ time.Time) { b.tool("journalctl", "exit 1") }, problem: ageNoLog},
		"a journal with no logins": {change: func(b *ageBox, now time.Time) { b.logsFrom(now.Add(-2 * time.Hour)) }, problem: ageNoLog},
		"a log without meshi there": {change: func(b *ageBox, now time.Time) {
			b.logsFrom(now.Add(-2 * time.Hour))
			b.accepts("sshd[812]", 50122)
		}, problem: ageNoLog},
		"a log that begins later": {change: func(b *ageBox, now time.Time) {
			b.logsFrom(now.Add(-time.Minute))
			b.accepts("sshd[812]", ownPort)
		}, problem: ageNoLog},
		// Hetzner's installer (installimage), which Hetzner Robot installs an ordered
		// system with, makes both in the rescue system, before the first start.
		"keys and machine-id from the rescue system that installed it": {change: func(b *ageBox, now time.Time) { b.installed(now) }, made: time.Hour},
		"that, and somebody logged in after its first start": {change: func(b *ageBox, now time.Time) {
			b.installed(now)
			b.accepts("sshd[901]", 50122)
		}, others: true, made: time.Hour},
		"that, and the log of its first start is gone": {change: func(b *ageBox, now time.Time) {
			b.installed(now)
			b.logsFrom(now.Add(-time.Hour + 20*time.Minute))
			b.accepts("sshd[812]", ownPort)
		}, problem: ageNoLog},
		"that, and it keeps its log in memory": {change: func(b *ageBox, now time.Time) {
			b.installed(now)
			b.remove("var/log/journal")
		}, problem: ageNoLog},
		"that, and somebody had it keep its log on the disks since": {change: func(b *ageBox, now time.Time) {
			b.installed(now)
			b.born("var/log/journal", now.Add(-time.Hour+time.Minute))
		}, problem: ageNoLog},
		"that, and its log is elsewhere": {change: func(b *ageBox, now time.Time) {
			b.installed(now)
			b.remove("var/log/journal")
			b.born("srv/journal/"+ownLog, now.Add(-time.Hour+3*time.Minute))
			if err := os.Symlink(filepath.Join(b.dir, "srv/journal"), filepath.Join(b.dir, "var/log/journal")); err != nil {
				b.t.Fatal(err)
			}
		}, problem: ageNoLog},
		"that, and its log is on the disks only since minutes after the start": {change: func(b *ageBox, now time.Time) {
			b.installed(now)
			b.born("var/log/journal/"+ownLog, now.Add(-time.Hour+6*time.Minute))
		}, problem: ageNoLog},
		"that, on a file system that knows no birth": {change: func(b *ageBox, now time.Time) {
			b.installed(now)
			b.born("var/log/journal", time.Unix(0, 0))
		}, problem: ageNoLog},
		"that, long before its first start": {change: func(b *ageBox, now time.Time) {
			b.installed(now)
			b.since("etc/ssh/ssh_host_ed25519_key", now.Add(-2*time.Hour))
		}, problem: ageNoLog},
		"a DSA key, which nobody reads any more": {change: func(b *ageBox, now time.Time) {
			b.file("etc/ssh/ssh_host_dsa_key.pub", "ssh-dss "+base64.StdEncoding.EncodeToString(ssh.Marshal(struct{ Type, P string }{"ssh-dss", "0123"}))+" root@node-1\n", now.Add(-time.Hour))
		}, made: time.Hour},
		"a host key from before": {change: func(b *ageBox, now time.Time) {
			b.since("etc/ssh/ssh_host_ed25519_key", now.Add(-50*time.Hour))
		}, problem: ageNoLog},
		"a host key and a log from before": {change: func(b *ageBox, now time.Time) {
			b.since("etc/ssh/ssh_host_ed25519_key", now.Add(-50*time.Hour))
			b.logsFrom(now.Add(-51 * time.Hour))
			b.accepts("sshd[812]", ownPort)
		}, made: 50 * time.Hour},
		"the public half from before": {change: func(b *ageBox, now time.Time) {
			b.since("etc/ssh/ssh_host_ed25519_key.pub", now.Add(-50*time.Hour))
			b.logsFrom(now.Add(-51 * time.Hour))
			b.accepts("sshd[812]", ownPort)
		}, made: 50 * time.Hour},
		"new host keys on an old system": {change: func(b *ageBox, now time.Time) {
			b.since("etc/machine-id", now.Add(-300*24*time.Hour))
		}, made: 300 * 24 * time.Hour},
		"a machine-id from the future": {change: func(b *ageBox, now time.Time) {
			b.since("etc/machine-id", now.Add(time.Hour))
		}, problem: ageFuture},
		"no machine-id":                 {change: func(b *ageBox, _ time.Time) { b.remove("etc/machine-id") }, problem: ageNoMachine},
		"a machine-id that is a folder": {change: func(b *ageBox, now time.Time) { b.remove("etc/machine-id"); b.file("etc/machine-id/x", "", now) }, problem: ageNoMachine},
		"no host keys":                  {change: func(b *ageBox, _ time.Time) { b.remove("etc/ssh") }, problem: ageNoKeys},
		"a host key that is a link": {change: func(b *ageBox, now time.Time) {
			b.file("keys/rsa", "private\n", now)
			if err := os.Symlink(filepath.Join(b.dir, "keys/rsa"), filepath.Join(b.dir, "etc/ssh/ssh_host_rsa_key")); err != nil {
				b.t.Fatal(err)
			}
		}, problem: ageOddKeys},
		"a host key that cannot be read": {change: func(b *ageBox, now time.Time) {
			b.file("etc/ssh/ssh_host_rsa_key.pub", "ssh-rsa nokey root@node-1\n", now.Add(-time.Hour))
		}, problem: ageOddKeys},
		"ump installed it":       {change: func(b *ageBox, now time.Time) { b.file("etc/ump/install", "{}\n", now) }, problem: ageUmp},
		"not root":               {change: func(b *ageBox, _ time.Time) { b.tool("id", "echo 1000") }, problem: ageNotRoot},
		"somebody at a terminal": {change: func(b *ageBox, _ time.Time) { b.tool("who", `echo "root  pts/0  2026-12-24 09:00 (192.0.2.1)"`) }, used: UsedLogin, made: time.Hour},
		"somebody was there": {change: func(b *ageBox, _ time.Time) {
			b.tool("last", `echo "root     pts/0        192.0.2.1        Thu Dec 24 08:10 - 08:11  (00:01)"
echo "reboot   system boot  6.1.0-28-amd64 Thu Dec 24 08:00   still running"`)
		}, used: UsedLogin, made: time.Hour},
		"no last": {change: func(b *ageBox, _ time.Time) { b.tool("last", "exit 127") }, made: time.Hour},
		"a history of root's": {change: func(b *ageBox, now time.Time) {
			b.file("root/.bash_history", "apt update\n", now)
		}, used: usedHistory, made: time.Hour},
		"a history of a user's": {change: func(b *ageBox, now time.Time) {
			b.file("home/debian/.zsh_history", "ls\n", now)
		}, used: usedHistory, made: time.Hour},
		// (in the rescue system it may say nothing: TestAgeScriptInRescue)
		"a history that came with a copy of another server's disks": {change: func(b *ageBox, now time.Time) {
			b.file("root/.bash_history", "apt update\n", now.Add(-100*24*time.Hour))
		}, used: usedHistory, made: time.Hour},
		"an empty history": {change: func(b *ageBox, now time.Time) { b.file("root/.bash_history", "", now) }, made: time.Hour},
		"user data": {change: func(b *ageBox, now time.Time) {
			b.file("var/lib/cloud/instance/user-data.txt", "#cloud-config\npackages: [nginx]\n", now)
		}, used: usedScript, made: time.Hour},
		"a web server": {change: func(b *ageBox, now time.Time) {
			b.listens("tcp", "00000000:0016 7001", "00000000:0050 7005")
		}, used: usedService + "80", made: time.Hour},
		"a web server on IPv6": {change: func(b *ageBox, now time.Time) {
			b.listens("tcp6", noAddress+":0016 7002", noAddress+":01BB 7005")
		}, used: usedService + "443", made: time.Hour},
		"rpcbind, and services on localhost": {change: func(b *ageBox, now time.Time) {
			b.listens("tcp", "00000000:006F 7005", "3500007F:0035 7006")
			b.listens("tcp6", "0000000000000000FFFF00000100007F:0050 7007", noAddress+":14EB 7008")
		}, made: time.Hour},
		// (in the rescue system it says nothing: TestAgeScriptInRescue)
		"an SSH service with a second port": {change: func(b *ageBox, _ time.Time) {
			b.listens("tcp", "00000000:0016 7001", "00000000:00DE 6001")
		}, used: usedService + "222", made: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			for _, shell := range []string{"sh", "dash", "bash", "ksh"} {
				if _, err := exec.LookPath(shell); err != nil {
					continue
				}
				now := time.Now().Truncate(time.Second)
				b := newAgeBox(t, now.Add(-time.Hour))
				if tc.change != nil {
					tc.change(b, now)
				}
				out := b.ask(shell)
				a := parseAge(out, 22, false)
				if a.Problem != tc.problem || a.Used != tc.used || a.Answered != (tc.problem != ageNotRoot) {
					t.Fatalf("%s: %+v, want the problem %q, used %q; it answered\n%s", shell, a, tc.problem, tc.used, out)
				}
				if tc.problem != "" {
					continue
				}
				if off := a.Made - tc.made; off < 0 || off > time.Minute {
					t.Errorf("%s: made %s ago, want %s", shell, a.Made, tc.made)
				}
				if others, _ := a.Others(""); others != tc.others {
					t.Errorf("%s: somebody else logged in: %t, want %t; it answered\n%s", shell, others, tc.others, out)
				}
				if a.Uptime != 3671*time.Second || a.Clock.Sub(now).Abs() > time.Minute || !slices.Contains(a.HostKeys, ssh.FingerprintSHA256(b.key)) {
					t.Errorf("%s: %+v, want the host key %s", shell, a, ssh.FingerprintSHA256(b.key))
				}
			}
		})
	}
}

// TestAgeScriptInRescue: the answer of Hetzner Cloud's rescue system, as seen on a server
// on 2026-12-26 (Debian 13, Linux 7.1.6). It is started for this server, and nobody has
// used it. Its SSH service listens on port 222 as well as on port 22, which is no foreign
// service; only sockets that this very service holds count so. It comes with a shell
// history that has examples, from the day when it was built: only one that was written
// since the start is somebody's.
func TestAgeScriptInRescue(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(b *ageBox)
		used   string
		others bool
	}{
		"as it is":           {},
		"with OpenSSH 9.7":   {change: func(b *ageBox) { b.process(os.Getpid(), "sshd", 640) }},
		"somebody logged in": {change: func(b *ageBox) { b.accepts("sshd-session[901]", 50122) }, others: true},
		"somebody at a terminal": {change: func(b *ageBox) {
			b.tool("who", `echo "root     sshd         2026-12-26 02:22 (192.0.2.250)"; echo "root     sshd pts/0   2026-12-26 02:25 (192.0.2.1)"`)
		}, used: UsedLogin},
		"another service at port 222": {change: func(b *ageBox) {
			b.process(901, "dropbear", 1, "socket:[7010]")
			b.listens("tcp", "00000000:0016 7001", "00000000:00DE 7010")
		}, used: usedService + "222"},
		"another service at that port of IPv6": {change: func(b *ageBox) {
			b.process(901, "dropbear", 1, "socket:[7010]")
			b.listens("tcp6", noAddress+":0016 7002", noAddress+":00DE 7010")
		}, used: usedService + "222"},
		"a port that somebody's login forwards": {change: func(b *ageBox) {
			b.process(901, "sshd", 640, "socket:[7010]")
			b.listens("tcp", "00000000:0016 7001", "00000000:00DE 7011", "00000000:1F90 7010")
		}, used: usedService + "8080"},
		"a port that systemd holds": {change: func(b *ageBox) {
			b.listens("tcp", "00000000:0016 7001", "00000000:00DE 7011", "00000000:2382 7100")
		}, used: usedService + "9090"},
		"a service above the question that is not SSH's": {change: func(b *ageBox) {
			b.process(640, "dropbear", 1, "socket:[7001]", "socket:[7011]")
		}, used: usedService + "222"},
		"somebody worked there": {change: func(b *ageBox) {
			b.file("root/.bash_history", "# We have prepared a list of useful example commands\nfdisk -l\n", time.Now())
		}, used: usedHistory},
		"somebody worked there with another shell": {change: func(b *ageBox) {
			b.file("root/.zsh_history", "fdisk -l\n", time.Now().Add(-50*time.Second))
		}, used: usedHistory},
		"a history that is a link": {change: func(b *ageBox) {
			b.remove("root/.bash_history")
			b.file("history", "fdisk -l\n", time.Now().Add(-100*24*time.Hour))
			if err := os.Symlink(filepath.Join(b.dir, "history"), filepath.Join(b.dir, "root/.bash_history")); err != nil {
				b.t.Fatal(err)
			}
		}, used: usedHistory},
		"nobody can tell who holds the port": {change: func(b *ageBox) { b.remove("proc/640/fd") }, used: usedService + "222"},
		"nobody can tell who let it in":      {change: func(b *ageBox) { b.remove("proc/812") }, used: usedService + "222"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, shell := range []string{"sh", "dash", "bash", "ksh"} {
				if _, err := exec.LookPath(shell); err != nil {
					continue
				}
				now := time.Now().Truncate(time.Second)
				b := newAgeBox(t, now.Add(-time.Minute))
				b.since("etc/machine-id", now.Add(-100*24*time.Hour))
				b.file("root/.bash_history", "# We have prepared a list of useful example commands\n", now.Add(-100*24*time.Hour))
				b.remove("var/lib/cloud")
				b.file("proc/uptime", "68.40 130.11\n", now)
				b.remove("journal")
				b.log(now.Add(-time.Minute-3*time.Second), "kernel", "Linux version 7.1.6")
				b.log(now.Add(-time.Minute), "sshd[640]", "Server listening on 0.0.0.0 port 222.")
				b.log(now.Add(-time.Minute), "sshd[640]", "Server listening on 0.0.0.0 port 22.")
				b.accepts("sshd-session[812]", ownPort)
				b.tool("who", `echo "root     sshd         2026-12-26 02:22 (192.0.2.250)"`)
				b.tool("last", "exit 127")
				b.listens("tcp", "00000000:0016 7001", "00000000:00DE 7011", "3500007F:0035 7003", "3600007F:0035 7003")
				b.listens("tcp6", noAddress+":0016 7002", noAddress+":00DE 7012")
				b.process(640, "sshd", 1, "/dev/null", "socket:[6002]", "socket:[7011]", "socket:[7012]", "socket:[7001]", "socket:[7002]")
				if tc.change != nil {
					tc.change(b)
				}
				out := b.ask(shell)
				a := parseAge(out, 22, true)
				if !a.Answered || a.Used != tc.used || !a.Tells() {
					t.Fatalf("%s: %+v, want used %q; it answered\n%s", shell, a, tc.used, out)
				}
				if others, _ := a.Others(""); others != tc.others {
					t.Errorf("%s: somebody else logged in: %t; it answered\n%s", shell, others, out)
				}
				if tc.change != nil {
					continue
				}
				if a.Problem != "" || a.Made < 100*24*time.Hour || a.Uptime != 68*time.Second {
					t.Errorf("%s: %+v", shell, a)
				}
				if a := parseAge(out, 22, false); a.Used != usedHistory {
					t.Errorf("%s: the same from a system on the disks: %+v", shell, a)
				}
			}
		})
	}
}

// TestParseAge: an answer that is not whole, or not as expected, proves no age.
func TestParseAge(t *testing.T) {
	now, key := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC), newHostKey(t)
	fresh := inspecttest.Age{Made: now.Add(-time.Hour)}.Answer(now, key)
	without := func(line string) string {
		return strings.Join(slices.DeleteFunc(strings.SplitAfter(fresh, "\n"), func(l string) bool { return strings.HasPrefix(l, line) }), "")
	}
	for name, tc := range map[string]struct{ out, problem string }{
		"whole":                      {fresh, ""},
		"nothing":                    {"", ageNoAnswer},
		"cut off":                    {strings.TrimSuffix(fresh, "end=yes\n"), ageNoAnswer},
		"no clock":                   {without("now="), ageNoAnswer},
		"two clocks":                 {fresh + "now=1\n", ageNoAnswer},
		"no uptime":                  {without("uptime="), ageNoAnswer},
		"a clock before 1970":        {strings.Replace(fresh, "now=", "now=-", 1), ageNoAnswer},
		"no uid":                     {without("uid="), ageNotRoot},
		"two uids":                   {"uid=0\n" + fresh, ageNotRoot},
		"no host key":                {without("key="), ageNoKeys},
		"no public host key":         {without("pub="), ageNoKeys},
		"no machine-id":              {without("machine="), ageNoMachine},
		"a file without a time":      {fresh + "key=\n", ageOddKeys},
		"a file that is a link":      {fresh + "key=other\n", ageOddKeys},
		"a key that is none":         {fresh + "pub=AAAA\n", ageOddKeys},
		"a file from the future":     {fresh + fmt.Sprintf("key=%d\n", now.Unix()+1), ageFuture},
		"a message of the day first": {"Welcome\n" + fresh, ""},
		"no log":                     {without("log="), ageNoLog},
		"no login in the log":        {without("login="), ageNoLog},
		"nobody who asks":            {without("asks="), ageNoLog},
		"two who ask":                {fresh + "asks=192.0.2.250 40001\n", ageNoLog},
		"a log from after the keys":  {inspecttest.Age{Made: now.Add(-time.Hour), LogFrom: now.Add(-59 * time.Minute)}.Answer(now, key), ageNoLog},
		"two places of the log":      {inspecttest.Installed(now.Add(-time.Hour), now.Add(-time.Hour)).Answer(now, key) + "journals=1\n", ageNoLog},
		"two folders of the log":     {inspecttest.Installed(now.Add(-time.Hour), now.Add(-time.Hour)).Answer(now, key) + "journal=1\n", ageNoLog},
		"a place without a time":     {strings.Replace(inspecttest.Installed(now.Add(-time.Hour), now.Add(-time.Hour)).Answer(now, key), "journals=", "journals=?", 1), ageNoLog},
		"put there by an installer":  {inspecttest.Installed(now.Add(-time.Hour), now.Add(-time.Hour)).Answer(now, key), ""},
	} {
		a := parseAge(tc.out, 22, false)
		if a.Problem != tc.problem {
			t.Errorf("%s: %+v, want %q", name, a, tc.problem)
		}
		if tc.problem == "" && (a.Made != time.Hour || a.Uptime != time.Hour || !a.Clock.Equal(now) || a.Used != "" || !slices.Equal(a.HostKeys, []string{ssh.FingerprintSHA256(key)})) {
			t.Errorf("%s: %+v", name, a)
		}
	}
	for name, tc := range map[string]struct {
		age            inspecttest.Age
		disks, rescues string // what shows on a system on the disks, and on one in memory
	}{
		"the port of the login":      {age: inspecttest.Age{Made: now, Ports: []int{2222}}},
		"another port":               {inspecttest.Age{Made: now, Ports: []int{2222, 8080}}, usedService + "8080", usedService + "8080"},
		"another port of SSH's":      {inspecttest.Age{Made: now, SSHPorts: []int{2222, 222}}, usedService + "222", ""},
		"both":                       {inspecttest.Age{Made: now, SSHPorts: []int{222}, Ports: []int{222}}, usedService + "222", usedService + "222"},
		"a login first":              {inspecttest.Age{Made: now, Used: []string{"history", "login"}, Ports: []int{80}}, UsedLogin, UsedLogin},
		"Hetzner's rescue system":    {inspecttest.RescueSystem(now.Add(-time.Minute)), usedHistory, ""},
		"a history of before":        {inspecttest.Age{Made: now.Add(-time.Hour), History: now.Add(-time.Hour - time.Second)}, usedHistory, ""},
		"a history of since":         {inspecttest.Age{Made: now.Add(-time.Hour), History: now.Add(-time.Hour)}, usedHistory, usedHistory},
		"a clock that was set since": {inspecttest.Age{Made: now.Add(-time.Hour), History: now.Add(-2 * time.Hour), LogFrom: now.Add(-3 * time.Hour)}, usedHistory, usedHistory},
		"SSH's port as a word of it": {age: inspecttest.Age{Made: now, Ports: []int{22}}},
	} {
		for inMemory, used := range map[bool]string{false: tc.disks, true: tc.rescues} {
			if a := parseAge(tc.age.Answer(now, key), 2222, inMemory); a.Used != used {
				t.Errorf("%s, in memory %t: %+v, want %q", name, inMemory, a, used)
			}
		}
	}
	if a := parseAge(fresh+"history=\n", 22, true); a.Used != usedHistory {
		t.Errorf("a history of which nobody knows when it was written: %+v", a)
	}
	for _, line := range []string{"port=no port\n", "sshd=no port\n"} {
		if a := parseAge(fresh+line, 22, true); a.Used != usedService+"(unknown)" {
			t.Errorf("a port that is none, %q: %+v", line, a)
		}
	}
}

// TestRealAnswers: what servers of Hetzner Cloud answered on 2026-12-26, some minutes at
// most after their start. Of them only the addresses and the host keys are others, and the
// words for the ports of the SSH service and for the history, which are those of the
// question now.
func TestRealAnswers(t *testing.T) {
	pub := func() string { return base64.StdEncoding.EncodeToString(newHostKey(t).Marshal()) }
	// The image of Ubuntu 26.04 as the ISP installs it, 3 minutes after its first start.
	// Somebody logged in for a second before meshi did, and meshi asks at its second login.
	ubuntu := `uid=0
key=1798251356
key=1798251356
pub=` + pub() + `
key=1798251356
key=1798251356
pub=` + pub() + `
key=1798251356
key=1798251356
pub=` + pub() + `
machine=1798251350
uptime=185
sshd=0016
sshd=0016
log=1798251345
login=1798251370.005751 203.0.113.9 59428
login=1798251465.215758 203.0.113.9 27116
login=1798251528.253204 203.0.113.9 27159
asks=203.0.113.9 27159
now=1798251529
end=yes
`
	first, _, _ := strings.Cut(ubuntu, "login=")
	alone := first + ubuntu[strings.Index(ubuntu, "login=1798251528"):]
	for name, tc := range map[string]struct {
		out    string
		others bool
	}{"with somebody's login": {ubuntu, true}, "with meshi's alone": {alone, false}} {
		a := parseAge(tc.out, 22, false)
		if a.Problem != "" || a.Used != "" || len(a.HostKeys) != 3 || a.Made != 179*time.Second || a.Uptime != 185*time.Second {
			t.Errorf("a fresh system, %s: %+v", name, a)
		}
		if others, _ := a.Others(""); others != tc.others {
			t.Errorf("a fresh system, %s: somebody else logged in: %t", name, others)
		}
	}

	// Debian 13 as the ISP's installer (installimage) puts it on the disks from the rescue
	// system, 20 seconds after its first start. The host keys and the machine-id are of the
	// installer, 37 seconds before the log. When the place of the logs and the system's own
	// folder in it were made was asked by hand.
	installed := `uid=0
key=1798261607
key=1798261607
pub=` + pub() + `
key=1798261607
key=1798261607
pub=` + pub() + `
key=1798261607
key=1798261607
pub=` + pub() + `
machine=1798261607
uptime=20
sshd=0016
sshd=0016
log=1798261644
journals=1798261604
journal=1798261644
login=1798261658.688978 203.0.113.9 27155
login=1798261659.533954 203.0.113.9 27175
asks=203.0.113.9 27175
now=1798261659
end=yes
`
	put := parseAge(installed, 22, false)
	if others, _ := put.Others(sumOf(put.logins[:1])); put.Problem != "" || put.Used != "" || put.Made != 52*time.Second || others {
		t.Errorf("a system that the ISP's installer made: %+v, somebody else logged in: %t", put, others)
	}
	// (as it would answer without a place for the logs on its disks)
	if a := parseAge(strings.Replace(installed, "journals=1798261604\njournal=1798261644\n", "", 1), 22, false); a.Problem != ageNoLog {
		t.Errorf("one that keeps its log in memory: %+v", a)
	}

	// The rescue system (Debian 13.6), 11 seconds after its start. Three logins, all of
	// them meshi's, which proved that nobody else was there at the second.
	rescue := `uid=0
key=1798251907
key=1798251907
pub=` + pub() + `
key=1798251907
key=1798251907
pub=` + pub() + `
key=1798251907
key=1798251907
pub=` + pub() + `
machine=1786699944
uptime=11
history=1786699944
sshd=0016
sshd=00DE
sshd=0016
sshd=00DE
log=1798251905
login=1798251909.977108 203.0.113.9 59464
login=1798251910.882231 203.0.113.9 59377
login=1798251911.502514 203.0.113.9 59412
asks=203.0.113.9 59412
now=1798251911
end=yes
`
	a := parseAge(rescue, 22, true)
	before := a.logins[:2]
	if others, _ := a.Others(sumOf(before)); a.Problem != "" || a.Used != "" || !a.Tells() || others {
		t.Errorf("a rescue system that nobody has used: %+v, somebody else logged in: %t", a, others)
	}
	if a := parseAge(rescue, 22, false); a.Used != usedHistory {
		t.Errorf("the same from a system on the disks: %+v", a)
	}
	if a := parseAge(strings.Replace(rescue, "history=1786699944", "history=1798251910", 1), 22, true); a.Used != usedHistory {
		t.Errorf("a rescue system that somebody works in: %+v", a)
	}
}

// TestOthers: whoever logged in besides meshi is found, whenever it was; meshi's own
// logins, which it was told of before, are not.
func TestOthers(t *testing.T) {
	now, key := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC), newHostKey(t)
	log := &inspecttest.SSHLog{}
	ask := func(judged string) (bool, string) {
		t.Helper()
		log.Meshi(now)
		return parseAge(inspecttest.Age{Made: now.Add(-time.Hour), Log: log}.Answer(now, key), 22, false).Others(judged)
	}
	others, first := ask("")
	if others || first == "" {
		t.Fatalf("meshi's first login: %t, %q", others, first)
	}
	others, second := ask(first)
	if others || second == first {
		t.Fatalf("its second: %t, %q", others, second)
	}
	for name, judged := range map[string]string{"nothing": "", "no sum": "2", "more than there are": strings.Replace(second, "2 ", "9 ", 1), "less than none": "-1 x", "another log's": "2 0123"} {
		if others, next := parseAge(inspecttest.Age{Made: now.Add(-time.Hour), Log: log}.Answer(now, key), 22, false).Others(judged); !others || next != judged {
			t.Errorf("%s was judged: %t, %q", name, others, next)
		}
	}
	if others, _ := ask(first); !others {
		t.Error("meshi's second login was not judged, and counts as its own")
	}
	log = &inspecttest.SSHLog{}
	_, first = ask("")
	if others, second = ask(first); others {
		t.Fatal("meshi's second login counts as somebody's")
	}
	log.Login(now, "192.0.2.250 40002") // (the port of meshi's last login, at another time)
	if others, next := ask(second); !others || next != second {
		t.Errorf("somebody logged in: %t, %q", others, next)
	}
	if others, _ := ask(second); !others {
		t.Error("somebody had logged in, and it is forgotten")
	}
	a := parseAge(inspecttest.Age{Made: now.Add(-time.Hour), NoLog: true}.Answer(now, key), 22, false)
	if others, _ := a.Others(""); !others || a.Tells() {
		t.Errorf("a log that knows of no login: %t, it tells: %t", others, a.Tells())
	}
	for from, tells := range map[time.Duration]bool{time.Hour: true, 58*time.Minute + time.Second: true, 57 * time.Minute: false} {
		if a := parseAge(inspecttest.Age{Made: now.Add(-time.Hour), LogFrom: now.Add(-from)}.Answer(now, key), 22, false); a.Tells() != tells {
			t.Errorf("a log that begins %s ago, of a system that runs for an hour, tells: %t", from, a.Tells())
		}
	}
}

// TestRunAsksForTheAge: only a login that is to ask does, after the look at the
// disks; an answer that does not come is a problem and no error.
func TestRunAsksForTheAge(t *testing.T) {
	if AgeCommand != inspecttest.AgeCommand {
		t.Fatalf("the fake server waits for %q", inspecttest.AgeCommand)
	}
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	res, err := Run(t.Context(), targetOf(srv))
	if err != nil || res.Age != nil || srv.Ages() != 0 || !res.ByKey {
		t.Fatalf("a login that does not ask: %+v, %v", res, err)
	}
	target := targetOf(srv)
	target.Age = true
	if res, err = Run(t.Context(), target); err != nil || res.Age == nil || res.Age.Used != UsedLogin || res.Age.Problem != "" || srv.Ages() != 1 {
		t.Fatalf("a system that was used for long: %+v, %v", res, err)
	}
	srv.SetAge(inspecttest.Age{Made: time.Now().Add(-5 * time.Minute)})
	if res, err = Run(t.Context(), target); err != nil || res.Age.Problem != "" || res.Age.Used != "" || !slices.Equal(res.Age.HostKeys, []string{res.HostKey}) || res.Age.Made < 4*time.Minute || res.Age.Made > 6*time.Minute {
		t.Errorf("a fresh system: %+v, %v", res.Age, err)
	}
	// (it counts from before the question, however long the answer takes)
	at, ages := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC), srv.Ages()
	target.Now = func() time.Time { return at.Add(time.Duration(srv.Ages()-ages) * time.Hour) }
	if res, err = Run(t.Context(), target); err != nil || !res.Age.Asked.Equal(at) {
		t.Errorf("asked at %s, want %s: %v", res.Age.Asked, at, err)
	}
	target.Now = nil
	srv.SetAge(inspecttest.Age{Silent: true})
	if res, err = Run(t.Context(), target); err != nil || res.Age.Problem != ageNoAnswer || res.Age.Answered || res.Disks == nil || res.Disks.Survey == nil {
		t.Errorf("no answer: %+v, %v", res.Age, err)
	}
	srv.SetPassword("a password")
	target.Signer, target.Password, target.PasswordToNewHostKey = nil, "a password", true
	if res, err = Run(t.Context(), target); err != nil || res.ByKey {
		t.Errorf("a login with a password: %+v, %v", res, err)
	}
}
