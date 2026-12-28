// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// The keys and marks that a fakeShell knows.
const (
	keyCtrlC     = 0x03
	keyCtrlD     = 0x04
	keyBackspace = 0x7f
	pasteBegins  = "\x1b[200~"
	pasteEnds    = "\x1b[201~"
)

const shellHelp = `Nothing here is real. What this shell knows:

  uptime, df       some lines to look at
  size             the size that the server knows of your terminal
  colors           the colors
  keys             shows the bytes of each key; Ctrl+D ends it
  brackets on|off  whether a paste is marked as one, as bash does it (off here)
  tries            sends what a server could try with your browser
  flood [marks]    100 MB of text, or of letters that all differ; Ctrl+C ends it
  rekey            the next login sees another host key
  cut              the connection breaks
  exit             ends the shell
`

const (
	shellUptime = " 14:07:31 up 41 days,  3:12,  1 user,  load average: 0.08, 0.11, 0.09\n"
	shellDF     = `Filesystem      Size  Used Avail Use% Mounted on
/dev/md2         437G  118G  297G  29% /
/dev/md1         989M  214M  708M  24% /boot
/dev/nvme1n1p4   1.8T  1.1T  612G  65% /srv
`
	shellFlood = 100 << 20
)

// shellTries is what would keep a browser busy for minutes: two thousand million
// lines and letters, a letter with half a million marks, and orders for half a
// million colors. Then come a title, an icon, a link, a text for the clipboard,
// orders to the window and questions, all that a terminal has for a server.
var shellTries = "\x1b[2147483647S\x1b[2147483647Tx\x1b[2147483647ba" + strings.Repeat("\u0301", 1<<19) +
	"\x1b]104" + strings.Repeat(";1", 1<<19) + "\x07\x1b]4" + strings.Repeat(";1;?", 1<<19) + "\x07\x1b[2J\x1b[H" +
	"Two thousand million lines and letters are over, a letter with half a million marks, and as many colors.\n" +
	"\x1b]0;a title of the server\x07\x1b]1;an icon\x07\x1b]2;a title of the server\x07" +
	"\x1b]52;c;cm0gLXJmIC8K\x07" +
	"\x1b[8;5;20t\x1b[2t\x1b[21t\x1b[c\x1b[>c\x1b[6n" +
	"\x1b]8;;https://example.com/\x07This looks like a link.\x1b]8;;\x07\n" +
	"The title of the tab, the clipboard and the window are as they were, and the link leads nowhere.\n"

// fakeShell is a shell without a system behind it, on the server name. rekey
// gives the server another host key.
func fakeShell(name string, rekey func() error) func(*inspecttest.ShellSession) uint32 {
	return func(s *inspecttest.ShellSession) uint32 {
		sh := &shellRun{
			s: s, prompt: s.Seen.User + "@" + name + ":~# ", rekey: rekey,
			cols: s.Seen.Cols, rows: s.Seen.Rows, keys: make(chan []byte), done: make(chan struct{}),
		}
		defer close(sh.done)
		go sh.read()
		return sh.run()
	}
}

// shellRun is one terminal with a fakeShell.
type shellRun struct {
	s          *inspecttest.ShellSession
	prompt     string
	rekey      func() error
	cols, rows int
	// keys gets what is typed, and is closed when the terminal is gone.
	keys chan []byte
	done chan struct{}

	line     []byte
	history  []string
	at       int // in history
	pasting  bool
	escape   []byte // the beginning of a key of several bytes
	watching bool   // keys
}

func (sh *shellRun) read() {
	defer close(sh.keys)
	for {
		b := make([]byte, 4096)
		n, err := sh.s.Read(b)
		if n > 0 {
			select {
			case sh.keys <- b[:n]:
			case <-sh.done:
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// next waits for what is typed; false when the terminal is gone.
func (sh *shellRun) next() ([]byte, bool) {
	for {
		select {
		case size := <-sh.s.Sizes:
			sh.cols, sh.rows = size[0], size[1]
		case b, ok := <-sh.keys:
			return b, ok
		}
	}
}

// print shows a text, whose lines end as a terminal wants it.
func (sh *shellRun) print(format string, args ...any) {
	_, _ = io.WriteString(sh.s, strings.ReplaceAll(fmt.Sprintf(format, args...), "\n", "\r\n"))
}

func (sh *shellRun) run() uint32 {
	sh.print("Welcome to a server that is not there. Type help.\n%s", sh.prompt)
	for {
		typed, ok := sh.next()
		if !ok {
			return 1
		}
		for len(typed) > 0 {
			if sh.watching {
				typed = sh.watch(typed)
				continue
			}
			if status, over := sh.key(typed[0]); over {
				return status
			}
			typed = typed[1:]
		}
	}
}

// watch shows the bytes of what was typed at once, and answers what comes after
// the Ctrl+D that ends that.
func (sh *shellRun) watch(typed []byte) []byte {
	typed, rest, over := bytes.Cut(typed, []byte{keyCtrlD})
	if len(typed) > 0 {
		sh.print("% x  %q\n", typed, typed)
	}
	if over {
		sh.watching = false
		sh.print("%s", sh.prompt)
	}
	return rest
}

// key takes one byte of what is typed.
func (sh *shellRun) key(b byte) (status uint32, over bool) {
	if len(sh.escape) > 0 || b == 0x1b {
		sh.escaped(b)
		return 0, false
	}
	switch {
	case b == '\r' || b == '\n':
		if sh.pasting {
			// As bash: the lines of a paste wait for Enter.
			sh.line = append(sh.line, '\n')
			sh.print("\n")
			return 0, false
		}
		sh.print("\n")
		lines := strings.Split(string(sh.line), "\n")
		sh.line = nil
		for _, line := range lines {
			if line = strings.TrimSpace(line); line == "" {
				continue
			}
			sh.history = append(sh.history, line)
			if status, over = sh.command(line); over {
				return status, true
			}
		}
		sh.at = len(sh.history)
		if !sh.watching {
			sh.print("%s", sh.prompt)
		}
	case b == keyCtrlC:
		sh.line = nil
		sh.print("^C\n%s", sh.prompt)
	case b == keyCtrlD && len(sh.line) == 0:
		sh.print("exit\n")
		return 0, true
	case b == keyBackspace || b == '\b':
		if len(sh.line) == 0 {
			break
		}
		r, size := utf8.DecodeLastRune(sh.line)
		sh.line = sh.line[:len(sh.line)-size]
		if wide(r) {
			sh.print("\b \b")
		}
		sh.print("\b \b")
	case b >= ' ' || b == '\t':
		sh.line = append(sh.line, b)
		_, _ = sh.s.Write([]byte{b})
	}
	return 0, false
}

// wide says whether a character takes two places: those of East Asia, roughly.
func wide(r rune) bool { return r >= 0x1100 && r != utf8.RuneError }

// escaped takes the next byte of a key of several: the arrows up and down, and
// the marks of a paste. The others do nothing.
func (sh *shellRun) escaped(b byte) {
	sh.escape = append(sh.escape, b)
	n := len(sh.escape)
	if n < 3 && (b == 0x1b || b == '[' || b == 'O') || n >= 3 && b < '@' && sh.escape[1] == '[' {
		return
	}
	key := string(sh.escape)
	sh.escape = nil
	switch key {
	case "\x1b[A", "\x1bOA":
		sh.recall(-1)
	case "\x1b[B", "\x1bOB":
		sh.recall(1)
	case pasteBegins:
		sh.pasting = true
	case pasteEnds:
		sh.pasting = false
	}
}

// recall shows an earlier command, or a later one.
func (sh *shellRun) recall(by int) {
	at := min(max(sh.at+by, 0), len(sh.history))
	if at == sh.at {
		return
	}
	sh.at, sh.line = at, nil
	if at < len(sh.history) {
		sh.line = []byte(sh.history[at])
	}
	sh.print("\r\x1b[K%s%s", sh.prompt, sh.line)
}

// command runs one; over ends the shell.
func (sh *shellRun) command(line string) (status uint32, over bool) {
	name, rest, _ := strings.Cut(line, " ")
	switch name {
	case "help":
		sh.print("%s", shellHelp)
	case "echo":
		sh.print("%s\n", rest)
	case "uptime":
		sh.print("%s", shellUptime)
	case "df":
		sh.print("%s", shellDF)
	case "size":
		// A change may have come right before this line.
		for len(sh.s.Sizes) > 0 {
			size := <-sh.s.Sizes
			sh.cols, sh.rows = size[0], size[1]
		}
		sh.print("%d columns, %d rows\n", sh.cols, sh.rows)
	case "colors":
		for i := range 16 {
			sh.print("\x1b[48;5;%dm  \x1b[0m", i)
		}
		sh.print("\n")
	case "keys":
		sh.watching = true
		sh.print("Press keys. Ctrl+D ends it.\n")
	case "brackets":
		switch rest {
		case "on":
			sh.print("\x1b[?2004h")
		case "off":
			sh.print("\x1b[?2004l")
		default:
			sh.print("brackets on, or brackets off\n")
		}
	case "tries":
		sh.print("%s", shellTries)
	case "flood":
		return 1, !sh.flood(rest == "marks")
	case "rekey":
		if err := sh.rekey(); err != nil {
			sh.print("%v\n", err)
			break
		}
		sh.print("This server shows another host key from now on.\n")
	case "cut":
		_ = sh.s.Conn.Close()
		return 1, true
	case "exit":
		return 0, true
	default:
		sh.print("%s: command not found\n", name)
	}
	return 0, false
}

// marked are a thousand letters, bold and in colors, each with three marks that
// none before it had: what a browser has not drawn yet it has to look at.
func marked(n int) []byte {
	mark := func(i int) rune { return rune(0x300 + i%112) }
	var b bytes.Buffer
	for i := n * 1000; i < (n+1)*1000; i++ {
		fmt.Fprintf(&b, "\x1b[1;38;5;%dm%c%c%c%c", i%256, 'a'+i%26, mark(i), mark(i/112), mark(i/112/112))
	}
	return b.Bytes()
}

// flood writes shellFlood of text, or of marked letters, until Ctrl+C; false when
// the terminal is gone.
func (sh *shellRun) flood(marks bool) bool {
	text := []byte(strings.Repeat(strings.Repeat("meshi ", 13)+"\r\n", 200))
	for n, sent := 0, 0; sent < shellFlood; n, sent = n+1, sent+len(text) {
		if marks {
			text = marked(n)
		}
		select {
		case b, ok := <-sh.keys:
			if !ok {
				return false
			}
			if bytes.IndexByte(b, keyCtrlC) >= 0 {
				sh.print("\x1b[0m^C\n")
				return true
			}
		default:
		}
		if _, err := sh.s.Write(text); err != nil {
			return false
		}
	}
	return true
}
