// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"bytes"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	sqlite3 "modernc.org/sqlite/lib"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TestOddPaths: characters that mean something in a URI are characters of
// the file's name.
func TestOddPaths(t *testing.T) {
	names := []string{"a b", "what? # 100%25 & more=1", "ü-%zz", "file:x"}
	if runtime.GOOS == "windows" {
		names = []string{"a b", "# 100%25 & more=1", "ü-%zz"}
	}
	for _, name := range names {
		opts := fileOptions(t)
		dir := filepath.Join(filepath.Dir(opts.File), name)
		must(t, os.Mkdir(dir, 0o700))
		opts.File, opts.KeyFile = filepath.Join(dir, name+".db"), filepath.Join(dir, name+".key")
		s := openTest(t, opts)
		must(t, newClient(t, s).Create(t.Context(), newSecret("x", planted)))
		for _, file := range []string{opts.File, opts.File + "-wal", opts.File + ".lock", opts.KeyFile} {
			if _, err := os.Stat(file); err != nil {
				t.Errorf("%q: %v", name, err)
			}
		}
		closeTest(t, s)
		must(t, newClient(t, openTest(t, opts)).Get(t.Context(), client.ObjectKeyFromObject(newSecret("x", "")), newSecret("", "")))
	}
}

// TestWrongPaths: the error names what is missing, and nothing is made.
func TestWrongPaths(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	must(t, os.WriteFile(file, nil, 0o600))
	missing, link := filepath.Join(dir, "missing"), filepath.Join(dir, "link")
	const slash = string(filepath.Separator)
	type wrong struct {
		change func(o *Options)
		want   []string
	}
	cases := map[string]wrong{
		"no file":                           {func(o *Options) { o.File = "" }, []string{"the database needs a file"}},
		"no key file":                       {func(o *Options) { o.KeyFile = "" }, []string{"the database needs a key file"}},
		"a missing directory":               {func(o *Options) { o.File = filepath.Join(missing, "meshi.db") }, []string{"the directory " + missing + " of the database does not exist: make it"}},
		"a missing directory for the keys":  {func(o *Options) { o.KeyFile = filepath.Join(missing, "meshi.key") }, []string{"the directory " + missing + " of the database's key file does not exist"}},
		"a file in the place of the folder": {func(o *Options) { o.File = filepath.Join(file, "meshi.db") }, []string{file, "directory"}},
		"a directory in the file's place":   {func(o *Options) { o.File = dir }, []string{"opening the database", dir, "it is a directory: name a file in it"}},
		"a directory's name":                {func(o *Options) { o.File = dir + slash }, []string{"the database " + dir + slash + " names a directory: name a file in it, such as " + filepath.Join(dir, "meshi.db")}},
		"a missing directory's name":        {func(o *Options) { o.File = missing + slash }, []string{"the database " + missing + slash + " names a directory: name a file in it, such as " + filepath.Join(missing, "meshi.db")}},
	}
	if err := os.Symlink(missing, link); err == nil { // Windows may not allow it
		cases["a link that leads to no file"] = wrong{func(o *Options) { o.File = link },
			[]string{"the database " + link + " is a symbolic link that cannot be followed", missing}}
	}
	for what, c := range cases {
		opts := fileOptions(t)
		c.change(&opts)
		t.Run(what, func(t *testing.T) { wantText(t, refused(t, opts), c.want...) })
		if _, err := os.Stat(missing); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s: %s was made", what, missing)
		}
	}
	for _, name := range []string{dir, missing} {
		if _, err := os.Stat(name + ".lock"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the directory %s got a lock beside it (error %v)", name, err)
		}
	}
}

// TestAdvice: who reads why the database does not open also reads what to
// do about it, on one line.
func TestAdvice(t *testing.T) {
	const rights = "the user who runs meshi needs the right to read and write this file"
	for what, c := range map[string]struct {
		file func(o Options) string // gets the letter
		mode fs.FileMode
		want string
	}{
		"a letter as the database":  {func(o Options) string { return o.File }, 0o600, "name the database of a meshi, or a file that does not exist yet"},
		"a letter as the key file":  {func(o Options) string { return o.KeyFile }, 0o600, "name the key file of this database, or put it back from its backup"},
		"a database without rights": {func(o Options) string { return o.File }, 0, rights},
		"a key file without rights": {func(o Options) string { return o.KeyFile }, 0, rights},
	} {
		t.Run(what, func(t *testing.T) {
			if c.mode == 0 && (runtime.GOOS == "windows" || os.Geteuid() == 0) {
				t.Skip("this user may read every file")
			}
			opts := fileOptions(t)
			must(t, os.WriteFile(c.file(opts), []byte("This is a letter, and nothing of meshi's."), 0o600))
			must(t, os.Chmod(c.file(opts), c.mode))
			text := refused(t, opts)
			wantText(t, text, c.file(opts), c.want)
			if strings.Contains(text, "\n") {
				t.Errorf("it is more than one line: %s", text)
			}
		})
	}
	for code, want := range map[error]string{
		errForeign:      "name the database of a meshi",
		fs.ErrNotExist:  "",
		errors.New("x"): "",
		syscall.ENOSPC:  "make room on the disk",
	} {
		if got := advise(fmt.Errorf("opening: %w", code)); !errors.Is(got, code) || !strings.Contains(got.Error(), want) || want == "" && got.Error() != "opening: "+code.Error() {
			t.Errorf("%v becomes %v", code, got)
		}
	}
	// No test can make SQLite's errors with these codes.
	for code, want := range map[int]string{
		sqlite3.SQLITE_FULL:          "make room on the disk",
		sqlite3.SQLITE_IOERR:         "the disk may be full or failing: make room on it",
		sqlite3.SQLITE_IOERR_SHMSIZE: "the disk may be full or failing: make room on it",
		sqlite3.SQLITE_ERROR:         "",
	} {
		if got := adviceForCode(code); !strings.Contains(got, want) || want == "" && got != "" {
			t.Errorf("the advice for the code %d is %q", code, got)
		}
	}
}

// TestDamagedTables: a damaged database of meshi's is not taken for
// another program's, whichever of its tables the start reads first. The
// way out is the backup, and not another file.
func TestDamagedTables(t *testing.T) {
	for _, table := range []string{"meta", "objects"} {
		opts := fileOptions(t)
		s := openTest(t, opts)
		must(t, newClient(t, s).Create(t.Context(), newSecret("x", planted)))
		closeTest(t, s)
		var page, size int64
		db, err := sql.Open("sqlite", dataSource(opts.File, nil))
		must(t, err)
		must(t, db.QueryRowContext(t.Context(), `SELECT rootpage, page_size FROM sqlite_master, pragma_page_size WHERE name = ?`, table).Scan(&page, &size))
		must(t, db.Close())
		f, err := os.OpenFile(opts.File, os.O_WRONLY, 0)
		must(t, err)
		_, err = f.WriteAt(bytes.Repeat([]byte{0xff}, int(size)), (page-1)*size)
		must(t, errors.Join(err, f.Close()))

		before := readText(t, opts.File)
		text := refused(t, opts)
		wantText(t, text, opts.File, "malformed", "the file is damaged; put the database and its key file back from a backup")
		if strings.Contains(text, errForeign.Error()) || strings.Contains(text, "\n") {
			t.Errorf("the message for a damaged table %s is %q", table, text)
		}
		if readText(t, opts.File) != before {
			t.Errorf("the start changed the database with the damaged table %s", table)
		}
	}
}

// foreignDatabase makes the SQLite database of another program. Without a
// pragma it has the journal that SQLite uses by itself, a rollback journal.
func foreignDatabase(t *testing.T, file string, pragmas ...string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", dataSource(file, url.Values{"_pragma": pragmas}))
	must(t, err)
	_, err = db.ExecContext(t.Context(), `CREATE TABLE songs (id INTEGER)`)
	must(t, err)
	return db
}

// copyFiles copies an open database and the file with the suffix beside it,
// as they are when the program that has it open is killed.
func copyFiles(t *testing.T, from, to, suffix string) {
	t.Helper()
	for _, end := range []string{"", suffix} {
		must(t, os.WriteFile(to+end, []byte(readText(t, from+end)), 0o600))
	}
}

// copyLive copies a database that is open, with its write-ahead log. The log
// goes first: meshi may empty it into the database at any moment, and what
// it held would be in neither copy when the database had gone first.
func copyLive(t *testing.T, from, to string) {
	t.Helper()
	for _, end := range []string{"-wal", ""} {
		must(t, os.WriteFile(to+end, []byte(readText(t, from+end)), 0o600))
	}
}

// TestForeignFiles: another file in the place of the database or of the
// key file stays as it is, with the rights that others have on it, and so
// does what another program has left beside it.
func TestForeignFiles(t *testing.T) {
	const letter = "This is a letter, and nothing of meshi's."
	write := func(t *testing.T, file string) { must(t, os.WriteFile(file, []byte(letter), 0o600)) }
	for what, c := range map[string]struct {
		file func(o Options) string
		make func(t *testing.T, file string)
		want string
	}{
		"a letter as the database": {func(o Options) string { return o.File }, write, "not a database"},
		"a letter as the key file": {func(o Options) string { return o.KeyFile }, write, "line 1: not a key in base64"},
		"another program's database": {func(o Options) string { return o.File }, func(t *testing.T, file string) {
			must(t, foreignDatabase(t, file).Close())
		}, "it is an SQLite database, but not one of meshi's"},
		"another program's database with a write-ahead log": {func(o Options) string { return o.File }, func(t *testing.T, file string) {
			other := filepath.Join(t.TempDir(), "other.db")
			db := foreignDatabase(t, other, "journal_mode(WAL)")
			copyFiles(t, other, file, "-wal")
			must(t, db.Close())
		}, "it is an SQLite database, but not one of meshi's"},
		"another program's database with a rollback journal": {func(o Options) string { return o.File }, func(t *testing.T, file string) {
			other := filepath.Join(t.TempDir(), "other.db")
			db := foreignDatabase(t, other, "cache_size(1)") // so that a transaction writes before its commit
			tx, err := db.BeginTx(t.Context(), nil)
			must(t, err)
			_, err = tx.ExecContext(t.Context(), `INSERT INTO songs WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 10000) SELECT i FROM n`)
			must(t, err)
			copyFiles(t, other, file, "-journal")
			must(t, errors.Join(tx.Rollback(), db.Close()))
		}, "it is an SQLite database, but not one of meshi's"},
	} {
		t.Run(what, func(t *testing.T) {
			opts := fileOptions(t)
			file := c.file(opts)
			c.make(t, file)
			must(t, os.Chmod(file, 0o664))
			mode := func() fs.FileMode {
				st, err := os.Stat(file)
				must(t, err)
				return st.Mode()
			}
			// left is what is beside the file, when there is something.
			left := func(suffix string) string {
				b, err := os.ReadFile(file + suffix)
				if !errors.Is(err, fs.ErrNotExist) {
					must(t, err)
				}
				return string(b)
			}
			text, log, journal, rights := readText(t, file), left("-wal"), left("-journal"), mode()
			wantText(t, refused(t, opts), file, c.want)
			if readText(t, file) != text {
				t.Error("the file has changed")
			}
			if left("-wal") != log || left("-journal") != journal {
				t.Error("the log or the journal beside the file has changed")
			}
			if got := mode(); got != rights {
				t.Errorf("the mode %v became %v", rights, got)
			}
		})
	}
}

// TestKilledFirstStart: a start that was killed while SQLite made the file
// leaves a rollback journal. The next start takes the file for a new one.
func TestKilledFirstStart(t *testing.T) {
	opts := fileOptions(t)
	writer, readers, err := connect(opts.File)
	must(t, err)
	must(t, errors.Join(writer.PingContext(t.Context()), readers.Close(), writer.Close()))
	// The header of a journal, from SQLite's description of its files: the
	// database had no page before, and nothing is to be put back.
	journal := make([]byte, 512)
	copy(journal, "\xd9\xd5\x05\xf9\x20\xa1\x63\xd7")
	binary.BigEndian.PutUint32(journal[20:], 512)  // the size of a sector
	binary.BigEndian.PutUint32(journal[24:], 4096) // the size of a page
	must(t, os.WriteFile(opts.File+"-journal", journal, 0o600))

	must(t, newClient(t, openTest(t, opts)).Create(t.Context(), newHost("robot-main-1")))
	if _, err := os.Stat(opts.File + "-journal"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the journal is still there (error %v)", err)
	}
}

// TestDurability: a killed process (TestKill) does not show whether a
// commit waits for the disk. That a power failure takes nothing rests on
// these settings.
func TestDurability(t *testing.T) {
	s := openTest(t, fileOptions(t))
	for pragma, want := range map[string]string{"journal_mode": "wal", "synchronous": "2", "fullfsync": "1", "secure_delete": "1", "temp_store": "2"} {
		var got string
		must(t, writerOf(s).QueryRowContext(t.Context(), "PRAGMA "+pragma).Scan(&got))
		if got != want {
			t.Errorf("%s is %s, want %s", pragma, got, want)
		}
	}
}
