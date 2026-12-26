// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// kindSecrets and kindHosts are kinds as the database names them.
const (
	kindSecrets = "secrets"
	kindHosts   = "meshihosts.infrastructure.cluster.x-k8s.io"
)

// markHosts gives every host a label and a last operation, as an Amendment
// of each sort.
func markHosts() []Amendment {
	return []Amendment{
		{Kind: kindHosts, Manager: "forgetter", Change: func(o *unstructured.Unstructured) error {
			o.SetLabels(map[string]string{"marked": "yes"})
			return nil
		}},
		{Kind: kindHosts, Status: true, Manager: "forgetter", Change: func(o *unstructured.Unstructured) error {
			return unstructured.SetNestedField(o.Object, "marked too", "status", "provider", "serverName")
		}},
	}
}

// lostKey is the database of opts with two hosts and two Secrets, and
// without its key file, whose text it returns with the key's id.
func lostKey(t *testing.T, opts Options) (key, id string) {
	t.Helper()
	fill(t, opts, "robot-main-1")
	fill(t, opts, "robot-main-2")
	key = readText(t, opts.KeyFile)
	must(t, os.Remove(opts.KeyFile))
	return key, idOf(t, key)
}

// idOf is the id of the first key in the text of a key file.
func idOf(t *testing.T, text string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "text")
	must(t, os.WriteFile(file, []byte(text), 0o600))
	lines, err := readKeyLines(file)
	must(t, err)
	return lines.keys()[0].id
}

// TestForgetKey: the Secrets of a lost key go, everything else stays, and
// the database has a new key. A copy from before is kept, which the key
// opens when it turns up.
func TestForgetKey(t *testing.T) {
	opts := fileOptions(t)
	key, id := lostKey(t, opts)
	wantText(t, refused(t, opts), "is missing", "meshi help database forget-key")

	f := openFile(t, opts.File)
	lost, err := f.Lost(t.Context(), opts.KeyFile, kindHosts)
	must(t, err)
	if !lost.NoKeyFile || !slices.Equal(lost.Keys, []string{id}) || lost.Kinds[kindSecrets] != 2 || lost.Kinds[kindHosts] != 2 {
		t.Errorf("%+v", lost)
	}
	if len(lost.Secrets) != 2 || lost.Secrets[1].GetName() != "robot-main-2" || lost.Secrets[1].Object["data"] != nil {
		t.Errorf("the lost secrets are %v", lost.Secrets)
	}
	if hosts := lost.Objects[kindHosts]; len(hosts) != 2 || hosts[0].GetName() != "robot-main-1" {
		t.Errorf("the hosts are %v", hosts)
	}
	if got := filesIn(t, opts.File); !slices.Equal(got, []string{"", ".lock"}) {
		t.Errorf("a look has left %q", got)
	}

	at := time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)
	log := &logLines{}
	logged := opts
	logged.Log = log.logger()
	done, err := f.ForgetKey(t.Context(), logged, at, markHosts()...)
	must(t, err)
	must(t, f.Close())
	kept := opts.File + ".before-20261224T093000Z"
	if done.Secrets != 2 || !slices.Equal(done.Keys, []string{id}) || done.New == "" || done.New == id || done.KeyFile != opts.KeyFile ||
		filepath.Base(done.Kept) != filepath.Base(kept) {
		t.Errorf("%+v", done)
	}
	if st, err := os.Stat(opts.KeyFile); err != nil || st.Mode().Perm() != 0o600 || idOf(t, readText(t, opts.KeyFile)) != done.New {
		t.Errorf("the key file: %v %v", st, err)
	}
	if got := contents(t, opts); got != "robot-main-1 robot-main-2" {
		t.Errorf("the database holds %s", got)
	}
	s := openTest(t, opts)
	c := newClient(t, s)
	h := newHost("robot-main-1")
	must(t, c.Get(t.Context(), client.ObjectKeyFromObject(h), h))
	if h.Labels["marked"] != "yes" || h.Status.Provider.ServerName != "marked too" || h.Generation != 1 || !slices.ContainsFunc(h.ManagedFields, func(m metav1.ManagedFieldsEntry) bool { return m.Manager == "forgetter" }) {
		t.Errorf("the host is %+v", h)
	}
	must(t, c.Create(t.Context(), newSecret("robot-main-1", planted+"new")))
	closeTest(t, s)

	// Only the copy has what was sealed, and it has it sealed.
	checkNotPlanted(t, "the files", rawFiles(t, opts.File)+readText(t, opts.KeyFile))
	checkNotPlanted(t, "the log", log.String()+fmt.Sprintf("%+v %+v", done, lost))
	wantFiles := []string{"", ".before-20261224T093000Z", ".lock"}
	if got := filesIn(t, opts.File); !slices.Equal(got, wantFiles) {
		t.Errorf("beside the database are %q, want %q", got, wantFiles)
	}
	if strings.Contains(readText(t, opts.File), id) {
		t.Error("the database still has what the lost key has sealed")
	}

	// The key turns up.
	must(t, os.WriteFile(opts.KeyFile, []byte(key), 0o600))
	f = openFile(t, opts.File)
	_, err = f.Restore(t.Context(), kept, opts.KeyFile, at.Add(time.Hour))
	must(t, err)
	must(t, f.Close())
	if got := contents(t, opts); got != holds("robot-main-1", "robot-main-2") {
		t.Errorf("with the key that was found the database holds %s", got)
	}
}

// TestForgetOneKey: when the file has another key of the database, only
// what the lost one has sealed goes, and the file stays as it is.
func TestForgetOneKey(t *testing.T) {
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	old := idOf(t, readText(t, opts.KeyFile))
	s := openTest(t, opts)
	_, err := s.addKey(t.Context()) // a rotation that was interrupted
	must(t, err)
	closeTest(t, s)
	fill(t, opts, "robot-main-2")
	lines := strings.SplitAfter(readText(t, opts.KeyFile), "\n")
	left := lines[0] + lines[1]
	must(t, os.WriteFile(opts.KeyFile, []byte(left), 0o600))
	wantText(t, refused(t, opts), "sealed with the key "+old)

	f := openFile(t, opts.File)
	lost, err := f.Lost(t.Context(), opts.KeyFile)
	must(t, err)
	if lost.NoKeyFile || !slices.Equal(lost.Keys, []string{old}) || len(lost.Secrets) != 1 || lost.Secrets[0].GetName() != "robot-main-1" || lost.Kinds[kindSecrets] != 2 {
		t.Errorf("%+v", lost)
	}
	done, err := f.ForgetKey(t.Context(), opts, time.Now())
	must(t, err)
	must(t, f.Close())
	if done.Secrets != 1 || done.New != "" || readText(t, opts.KeyFile) != left {
		t.Errorf("%+v", done)
	}
	if got := contents(t, opts); got != "robot-main-1 "+holds("robot-main-2") {
		t.Errorf("the database holds %s", got)
	}
}

// unreadable makes a file that this process may not read.
func unreadable(t *testing.T, file, text string) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("this process may read everything")
	}
	must(t, os.WriteFile(file, []byte(text), 0o600))
	must(t, os.Chmod(file, 0))
}

// TestForgetKeyRefused: a key that is not lost is not forgotten, and the
// error says where it is, or which file is the wrong one. Nothing changes.
func TestForgetKeyRefused(t *testing.T) {
	const away = "Only when no copy of the key is left: move that file away"
	other := base64Key(t)
	for _, c := range []struct {
		name string
		do   func(t *testing.T, opts *Options, key string)
		// want are parts of the error; KEY is the id of the database's key,
		// and OTHER that of another one. Only where away is among them may it
		// have the key file moved away.
		want []string
	}{
		{"the right key", func(t *testing.T, opts *Options, key string) {
			must(t, os.WriteFile(opts.KeyFile, []byte(key), 0o600))
		}, []string{"the key is not lost", "has every key that the database needs, the key KEY", "--database-key-file="}},
		{"the right key behind another one", func(t *testing.T, opts *Options, key string) {
			must(t, os.WriteFile(opts.KeyFile, []byte(other+"\n"+key), 0o600))
		}, []string{"has every key that the database needs, the key KEY"}},
		{"the file of another database", func(t *testing.T, opts *Options, _ string) {
			must(t, os.WriteFile(opts.KeyFile, []byte(other+"\n"), 0o600))
		}, []string{"meshi.key is not the one of this database: it has the key OTHER, and the database needs the key KEY", away + ", as another database may need it"}},
		{"a damaged file", func(t *testing.T, opts *Options, _ string) {
			must(t, os.WriteFile(opts.KeyFile, []byte("planted nonsense !"), 0o600))
		}, []string{"needs the key KEY, and the key file cannot be read", "line 1: not a key in base64", away}},
		{"an empty file", func(t *testing.T, opts *Options, _ string) {
			must(t, os.WriteFile(opts.KeyFile, nil, 0o600))
		}, []string{"needs the key KEY, and the key file cannot be read", "holds no key", away}},
		{"the right key below words", func(t *testing.T, opts *Options, key string) {
			must(t, os.WriteFile(opts.KeyFile, []byte("planted words\n"+key), 0o600))
		}, []string{"the key is not lost: the key file ", "meshi.key has the key KEY, which the database needs", "put # before its line 1, which is no key, and start meshi"}},
		{"the right key among many words", func(t *testing.T, opts *Options, key string) {
			must(t, os.WriteFile(opts.KeyFile, []byte(strings.Repeat("planted words\n\n", 4)+key+strings.Repeat("planted words\n", 3)), 0o600))
		}, []string{"the key is not lost: ", "put # before each of its lines 1, 3, 5, 7, 11 and 2 more, which are no keys, and start meshi"}},
		{"the right key below words, renamed", func(t *testing.T, opts *Options, key string) {
			must(t, os.WriteFile(opts.KeyFile+".damaged", []byte("planted words\n"+key), 0o600))
		}, []string{"the key is not lost: ", "meshi.key.damaged has it: put it back as ", "meshi does not read meshi.key.damaged as it is: put # before its line 1, which is no key"}},
		{"a damaged file and a copy beside it", func(t *testing.T, opts *Options, key string) {
			must(t, os.WriteFile(opts.KeyFile, []byte("planted nonsense !"), 0o600))
			must(t, os.WriteFile(opts.KeyFile+".old", []byte(key), 0o600))
		}, []string{"meshi.key.old has it: name it with --database-key-file, or move the key file ", "away, which is damaged, and put it there"}},
		{"the right key of another user", func(t *testing.T, opts *Options, key string) {
			unreadable(t, opts.KeyFile, key)
		}, []string{"needs the key KEY, and the key file may have it: ", "permission denied: the user who runs meshi needs the right to read", "(chown, chmod 600), and run this command again"}},
		{"the right key of another user, renamed", func(t *testing.T, opts *Options, key string) {
			unreadable(t, opts.KeyFile+".old", key)
		}, []string{"needs the key KEY, and the file ", "meshi.key.old may have it: ", "permission denied: the user who runs meshi needs the right to read", "(chown, chmod 600), and run this command again"}},
		{"the same beside the file of another database", func(t *testing.T, opts *Options, key string) {
			must(t, os.WriteFile(opts.KeyFile, []byte(other+"\n"), 0o600))
			unreadable(t, opts.File+".key.old", key)
		}, []string{"meshi.db.key.old may have it: "}},
		{"a copy behind one of another user", func(t *testing.T, opts *Options, key string) {
			unreadable(t, opts.File+".key.old", other+"\n")
			must(t, os.WriteFile(opts.KeyFile+".old", []byte(key), 0o600))
		}, []string{"the key is not lost: ", "meshi.key.old has it: put it back as "}},
		{"a copy beside it", func(t *testing.T, opts *Options, key string) {
			must(t, os.WriteFile(opts.File+".key.bak", []byte(other+"\n"+key), 0o600))
		}, []string{"the key is not lost: the database needs the key KEY, and the file ", "meshi.db.key.bak has it: put it back as "}},
		{"a copy beside the file of another database", func(t *testing.T, opts *Options, key string) {
			must(t, os.WriteFile(opts.KeyFile, []byte(other+"\n"), 0o600))
			must(t, os.WriteFile(filepath.Join(filepath.Dir(opts.File), "old-Keys.txt"), []byte(key), 0o600))
		}, []string{"old-Keys.txt has it: name it with --database-key-file, or add its key to the key file "}},
		{"a disk that is not mounted", func(t *testing.T, opts *Options, _ string) {
			opts.KeyFile = filepath.Join(filepath.Dir(opts.File), "disk", "meshi.key")
		}, []string{"does not exist", "on a disk that is not mounted now"}},
		{"a link to a disk that is not mounted", func(t *testing.T, opts *Options, _ string) {
			if err := os.Symlink(filepath.Join(filepath.Dir(opts.File), "disk", "meshi.key"), opts.KeyFile); err != nil {
				t.Skip(err)
			}
		}, []string{"is a symbolic link to ", "on a disk that is not mounted now"}},
		{"a newer meshi's database", func(t *testing.T, opts *Options, _ string) {
			changeClosed(t, opts.File, `UPDATE meta SET object_version = 99`)
		}, []string{"a newer meshi wrote it"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			opts := fileOptions(t)
			key, id := lostKey(t, opts)
			c.do(t, &opts, key)
			before, files := readText(t, opts.File), filesIn(t, opts.File)
			f := openFile(t, opts.File)
			_, err := f.Lost(t.Context(), opts.KeyFile)
			_, again := f.ForgetKey(t.Context(), opts, time.Now(), markHosts()...)
			must(t, f.Close())
			if err == nil || again == nil || again.Error() != err.Error() {
				t.Fatalf("a look says %v, and the deed %v", err, again)
			}
			for _, part := range c.want {
				wantText(t, err.Error(), strings.NewReplacer("KEY", id, "OTHER", idOf(t, other)).Replace(part))
			}
			if strings.Contains(err.Error(), "planted") || strings.Contains(err.Error(), other) {
				t.Errorf("the error quotes the file: %v", err)
			}
			if strings.Contains(err.Error(), "that file away") && !slices.ContainsFunc(c.want, func(part string) bool { return strings.Contains(part, away) }) {
				t.Errorf("the error has a file moved away that may have the key: %v", err)
			}
			if got := filesIn(t, opts.File); !slices.Equal(got, files) || readText(t, opts.File) != before {
				t.Errorf("something has changed: %q, before %q", got, files)
			}
		})
	}
}

// TestForgetDamagedLine: of two keys in use, one has a line that was cut.
// The other one is not lost with it, and once the line does not count any
// more, only what its key has sealed goes.
func TestForgetDamagedLine(t *testing.T) {
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	old := idOf(t, readText(t, opts.KeyFile))
	s := openTest(t, opts)
	left, err := s.addKey(t.Context()) // a rotation that was interrupted
	must(t, err)
	closeTest(t, s)
	fill(t, opts, "robot-main-2")
	lines := strings.Split(strings.TrimSpace(readText(t, opts.KeyFile)), "\n")
	cut := lines[2][:41]
	must(t, os.WriteFile(opts.KeyFile, []byte(lines[0]+"\n"+lines[1]+"\n"+cut+"\n"), 0o600))
	wantText(t, refused(t, opts), "line 3: not a key in base64", "forget-key")

	f := openFile(t, opts.File)
	_, err = f.Lost(t.Context(), opts.KeyFile)
	if err == nil {
		t.Fatal("both keys are lost")
	}
	wantText(t, err.Error(), "meshi.key has the key "+left+", which the database needs", "put # before its line 3, which is no key, and run this command again",
		"The database needs the key "+old+" too, which is in no line of the file")
	if text := err.Error(); strings.Contains(text, "not lost") || strings.Contains(text, "file away") || strings.Contains(text, cut) {
		t.Errorf("the error is %s", text)
	}

	must(t, os.WriteFile(opts.KeyFile, []byte(lines[0]+"\n"+lines[1]+"\n# "+cut+"\n"), 0o600))
	done, err := f.ForgetKey(t.Context(), opts, time.Now())
	must(t, err)
	must(t, f.Close())
	if done.Secrets != 1 || done.New != "" || !slices.Equal(done.Keys, []string{old}) {
		t.Errorf("%+v", done)
	}
	if got := contents(t, opts); got != "robot-main-1 "+holds("robot-main-2") {
		t.Errorf("the database holds %s", got)
	}
}

// TestLostUnread: what may have the key by its name only, and cannot be
// read, is named, and is no reason to refuse: it may be a key of somebody
// else. What is no file, and what is too large for a key file, is not
// looked into.
func TestLostUnread(t *testing.T) {
	opts := fileOptions(t)
	dir := filepath.Dir(opts.File)
	keys := filepath.Join(dir, "meshi.keys")
	must(t, os.Mkdir(keys, 0o700))
	opts.KeyFile = filepath.Join(keys, "meshi.key")
	key, id := lostKey(t, opts)
	must(t, os.WriteFile(filepath.Join(dir, "old-key.log"), []byte(key+strings.Repeat("# a line\n", maxKeyFile/8)), 0o600))
	unreadable(t, filepath.Join(dir, "other-key.pem"), base64Key(t))
	must(t, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte(key), 0))
	must(t, os.Chmod(keys, 0o300)) // no right to list it
	t.Cleanup(func() { _ = os.Chmod(keys, 0o700) })
	f := openFile(t, opts.File)
	lost, err := f.Lost(t.Context(), opts.KeyFile)
	must(t, err)
	if want := []string{keys, filepath.Join(dir, "other-key.pem")}; !slices.Equal(lost.Keys, []string{id}) || len(lost.Unread) != 2 ||
		!strings.Contains(lost.Unread[0], want[0]+": ") || !strings.Contains(lost.Unread[1], want[1]+": ") {
		t.Errorf("lost are %v, and unread %q, want %q", lost.Keys, lost.Unread, want)
	}
	must(t, os.Chmod(keys, 0o700))
	done, err := f.ForgetKey(t.Context(), opts, time.Now())
	must(t, err)
	if done.Secrets != 2 || done.New == "" {
		t.Errorf("%+v", done)
	}
}

// TestLostKeyAdvice: a start that has not the key it needs says what is left
// to do, after what is to be tried first. One that has another problem does
// not lead anybody to delete anything.
func TestLostKeyAdvice(t *testing.T) {
	for _, c := range []struct {
		name string
		do   func(t *testing.T, opts Options)
		want bool
	}{
		{"no file", func(*testing.T, Options) {}, true},
		{"another key", func(t *testing.T, opts Options) {
			must(t, os.WriteFile(opts.KeyFile, []byte(base64Key(t)+"\n"), 0o600))
		}, true},
		{"a damaged file", func(t *testing.T, opts Options) { must(t, os.WriteFile(opts.KeyFile, []byte("no key"), 0o600)) }, true},
		{"an empty file", func(t *testing.T, opts Options) { must(t, os.WriteFile(opts.KeyFile, nil, 0o600)) }, true},
		{"a directory in its place", func(t *testing.T, opts Options) { must(t, os.Mkdir(opts.KeyFile, 0o700)) }, false},
		{"a file of somebody else", func(t *testing.T, opts Options) {
			if os.Geteuid() == 0 {
				t.Skip("root may read everything")
			}
			must(t, os.WriteFile(opts.KeyFile, []byte(base64Key(t)+"\n"), 0o200))
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			opts := fileOptions(t)
			lostKey(t, opts)
			c.do(t, opts)
			if got := refused(t, opts); strings.HasSuffix(got, "see 'meshi help database forget-key'") != c.want {
				t.Errorf("the start says %s", got)
			}
		})
	}
	opts := fileOptions(t) // which holds no secret
	must(t, os.WriteFile(opts.KeyFile, []byte("no key"), 0o600))
	if got := refused(t, opts); strings.Contains(got, "forget-key") || !strings.Contains(got, "not a key in base64") {
		t.Errorf("without a secret, the start says %s", got)
	}
}

// TestForgetKeyInUse: a database that is open stays as it is.
func TestForgetKeyInUse(t *testing.T) {
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	s := openTest(t, opts)
	must(t, os.Remove(opts.KeyFile))
	f := openFile(t, opts.File)
	if _, err := f.Lost(t.Context(), opts.KeyFile); !errors.Is(err, ErrInUse) {
		t.Errorf("a look at a database that is open: %v", err)
	}
	if _, err := f.ForgetKey(t.Context(), opts, time.Now()); !errors.Is(err, ErrInUse) {
		t.Errorf("a database that is open: %v", err)
	}
	if n := len(sealedData(t, s)); n != 1 {
		t.Errorf("%d secrets are left", n)
	}
}

// TestForgetNothing: a database without a Secret has lost none.
func TestForgetNothing(t *testing.T) {
	opts := fileOptions(t)
	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newHost("robot-main-1")))
	closeTest(t, s)
	look := func() (*Lost, error) {
		t.Helper()
		f := openFile(t, opts.File)
		defer func() { must(t, f.Close()) }()
		_, err := f.ForgetKey(t.Context(), opts, time.Now())
		if err == nil {
			t.Error("a key was forgotten")
		}
		return f.Lost(t.Context(), opts.KeyFile)
	}
	lost, err := look()
	must(t, err)
	if len(lost.Keys) != 0 || len(lost.Secrets) != 0 || lost.NoKeyFile || lost.Kinds[kindHosts] != 1 {
		t.Errorf("%+v", lost)
	}
	must(t, os.Remove(opts.KeyFile))
	lost, err = look()
	must(t, err)
	if len(lost.Keys) != 0 || !lost.NoKeyFile {
		t.Errorf("%+v", lost)
	}
	must(t, os.WriteFile(opts.KeyFile, []byte("no key"), 0o600))
	_, err = look()
	wantText(t, fmt.Sprint(err), "holds no secret, so no key is lost", "not a key in base64")
}

// TestForgetKeyFails: when one of the changes fails, none of them stays,
// and no copy either. So it is when the database does not open for it.
func TestForgetKeyFails(t *testing.T) {
	opts := fileOptions(t)
	key, _ := lostKey(t, opts)
	f := openFile(t, opts.File)
	_, err := f.ForgetKey(t.Context(), opts, time.Now(), failing()...)
	wantText(t, fmt.Sprint(err), "deleting the secrets that the lost key has encrypted", "robot-main-1: no. Nothing has changed")
	unforgotten(t, opts, key, "", ".lock")

	must(t, os.Remove(opts.KeyFile))
	broken := opts
	broken.CRDs = fstest.MapFS{"broken.yaml": {Data: []byte("no CRD")}}
	_, err = openFile(t, opts.File).ForgetKey(t.Context(), broken, time.Now(), markHosts()...)
	wantText(t, fmt.Sprint(err), "the kinds of the database", ". Nothing has changed")
	unforgotten(t, opts, key, "", ".lock")
}

// failing are changes of which the last one fails.
func failing() []Amendment {
	return append(markHosts(), Amendment{Kind: kindHosts, Change: func(*unstructured.Unstructured) error { return errors.New("no") }})
}

// TestForgetKeyOlder: the database of an older meshi is brought up to date
// first, which stays when the rest fails. So the copy from before stays too,
// and nobody says that nothing has changed.
func TestForgetKeyOlder(t *testing.T) {
	opts := fileOptions(t)
	key, _ := lostKey(t, opts)
	const older = 0
	changeClosed(t, opts.File, `UPDATE meta SET object_version = ?`, older)
	version := func(file string) (n int) {
		t.Helper()
		writer, readers, err := connect(file)
		must(t, err)
		must(t, writer.QueryRowContext(t.Context(), `SELECT object_version FROM meta`).Scan(&n))
		must(t, errors.Join(readers.Close(), writer.Close()))
		return n
	}
	at := time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)
	kept := opts.File + ".before-20261224T093000Z"
	_, err := openFile(t, opts.File).ForgetKey(t.Context(), opts, at, failing()...)
	wantText(t, fmt.Sprint(err), "robot-main-1: no. No secret has been deleted. But this meshi has brought the database up to date", "meshi.db.before-20261224T093000Z is the database from before")
	if strings.Contains(fmt.Sprint(err), "Nothing has changed") {
		t.Errorf("the database has changed, and the error is %v", err)
	}
	if got, copied := version(opts.File), version(kept); got != objectVersion || copied != older {
		t.Errorf("the database has the version %d, and the copy %d", got, copied)
	}

	// With the key, the copy opens, and has everything.
	must(t, os.WriteFile(opts.KeyFile, []byte(key), 0o600))
	for _, file := range []string{opts.File, kept} {
		of := opts
		of.File = file
		if got := contents(t, of); got != holds("robot-main-1", "robot-main-2") {
			t.Errorf("%s holds %s", file, got)
		}
	}

	// And when nothing fails.
	must(t, os.Remove(opts.KeyFile))
	changeClosed(t, opts.File, `UPDATE meta SET object_version = ?`, older)
	done, err := openFile(t, opts.File).ForgetKey(t.Context(), opts, at.Add(time.Hour))
	must(t, err)
	if got, copied := version(opts.File), version(done.Kept); done.Secrets != 2 || got != objectVersion || copied != older {
		t.Errorf("%+v; the database has the version %d, and the copy %d", done, got, copied)
	}
}

// TestForgetKeyUnsure: when it fails and the database cannot be read after
// it, nobody can tell whether that is as it was: the copy stays.
func TestForgetKeyUnsure(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("this process may read everything")
	}
	opts := fileOptions(t)
	key, _ := lostKey(t, opts)
	at := time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)
	_, err := openFile(t, opts.File).ForgetKey(t.Context(), opts, at, Amendment{Kind: kindHosts, Change: func(*unstructured.Unstructured) error {
		return errors.Join(errors.New("no"), os.Chmod(opts.File, 0))
	}})
	wantText(t, fmt.Sprint(err), "robot-main-1: no. No secret has been deleted. But this meshi may have brought the database up to date", "meshi.db.before-20261224T093000Z is the database from before")
	must(t, os.WriteFile(opts.KeyFile, []byte(key), 0o600))
	opts.File += ".before-20261224T093000Z"
	if got := contents(t, opts); got != holds("robot-main-1", "robot-main-2") {
		t.Errorf("the copy holds %s", got)
	}
}

// TestForgetKeyInterrupted: once the first change is made, it goes on to the
// end.
func TestForgetKeyInterrupted(t *testing.T) {
	opts := fileOptions(t)
	lostKey(t, opts)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done, err := openFile(t, opts.File).ForgetKey(ctx, opts, time.Now(), append(markHosts(), Amendment{Kind: kindHosts, Change: func(*unstructured.Unstructured) error {
		cancel()
		return nil
	}})...)
	must(t, err)
	if done.Secrets != 2 || done.New == "" || ctx.Err() == nil {
		t.Errorf("%+v", done)
	}
	if got := contents(t, opts); got != "robot-main-1 robot-main-2" {
		t.Errorf("the database holds %s", got)
	}
}

// TestForgetKeyLeavesOne: the change is refused as a whole when the
// database needs another lost key after it: it would not open.
func TestForgetKeyLeavesOne(t *testing.T) {
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	old := idOf(t, readText(t, opts.KeyFile))
	s := openTest(t, opts)
	other, err := s.addKey(t.Context())
	must(t, err)
	closeTest(t, s)
	fill(t, opts, "robot-main-2")
	key := readText(t, opts.KeyFile)
	must(t, os.Remove(opts.KeyFile))
	opts.lost = []string{old, other}
	s = openTest(t, opts)
	_, err = s.forget(t.Context(), []string{old}, nil)
	wantText(t, fmt.Sprint(err), "sealed with the key "+other)
	closeTest(t, s)
	opts.lost = nil
	must(t, os.WriteFile(opts.KeyFile, []byte(key), 0o600))
	if got := contents(t, opts); got != holds("robot-main-1", "robot-main-2") {
		t.Errorf("the database holds %s", got)
	}
}

// unforgotten checks that the database of opts has all that lostKey made,
// with the files beside it.
func unforgotten(t *testing.T, opts Options, key string, files ...string) {
	t.Helper()
	if got := filesIn(t, opts.File); !slices.Equal(got, files) {
		t.Errorf("beside the database are %q, want %q", got, files)
	}
	if _, err := os.Stat(opts.KeyFile); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("there is a key file: %v", err)
	}
	must(t, os.WriteFile(opts.KeyFile, []byte(key), 0o600))
	if got := contents(t, opts); got != holds("robot-main-1", "robot-main-2") {
		t.Errorf("the database holds %s", got)
	}
	s := openTest(t, opts)
	defer closeTest(t, s)
	h := newHost("robot-main-1")
	must(t, newClient(t, s).Get(t.Context(), client.ObjectKeyFromObject(h), h))
	if h.Labels != nil || h.Status.Provider.ServerName != "" {
		t.Errorf("the host is %+v", h)
	}
}

// killedFile is the variable with which TestForgetKeyKilled starts its own
// program as the process that is killed (TestForgetChild).
const killedFile = "MESHI_TEST_FORGET_DATABASE"

// TestForgetChild is no test but the process that is killed: it dies with
// every Secret deleted and every host changed, before that is stored.
func TestForgetChild(t *testing.T) {
	file := os.Getenv(killedFile)
	if file == "" {
		t.Skip("run by TestForgetKeyKilled")
	}
	f := openFile(t, file)
	last := Amendment{Kind: kindHosts, Change: func(*unstructured.Unstructured) error {
		self, err := os.FindProcess(os.Getpid())
		must(t, errors.Join(err, self.Kill()))
		select {}
	}}
	_, err := f.ForgetKey(t.Context(), Options{KeyFile: filepath.Join(filepath.Dir(file), "meshi.key"), CRDs: meshiCRDs(t)}, time.Now(), append(markHosts(), last)...)
	t.Fatal("it is still there", err)
}

// TestForgetKeyKilled: a process that is killed before its changes are
// stored leaves the database as it was, and the next one does it all. One
// that is killed before the new key file is there leaves that to the next
// start.
func TestForgetKeyKilled(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	opts := fileOptions(t)
	key, _ := lostKey(t, opts)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestForgetChild$", "-test.count=1", "-test.timeout=2m")
	cmd.Env = append(os.Environ(), killedFile+"="+opts.File)
	out, err := cmd.CombinedOutput()
	if exit := (*exec.ExitError)(nil); !errors.As(err, &exit) || exit.Exited() {
		t.Fatalf("the process was not killed: %v\n%s", err, out)
	}
	names, err := filepath.Glob(opts.File + keptSuffix + "*")
	must(t, err)
	if len(names) != 1 {
		t.Fatalf("the copies are %q", names)
	}
	_ = os.Remove(names[0])
	for _, suffix := range []string{"-wal", "-shm"} { // which the next one that opens it clears up
		if _, err := os.Stat(opts.File + suffix); err != nil {
			t.Errorf("the process was killed too late or too early: %v", err)
		}
	}
	f := openFile(t, opts.File)
	lost, err := f.Lost(t.Context(), opts.KeyFile)
	must(t, err)
	if len(lost.Secrets) != 2 {
		t.Errorf("%d secrets are lost", len(lost.Secrets))
	}
	must(t, f.Close())
	unforgotten(t, opts, key, "", ".lock")

	must(t, os.Remove(opts.KeyFile))
	f = openFile(t, opts.File)
	_, err = f.ForgetKey(t.Context(), opts, time.Now(), markHosts()...)
	must(t, err)
	must(t, f.Close())
	must(t, os.Remove(opts.KeyFile)) // as if it had been killed before that
	if got := contents(t, opts); got != "robot-main-1 robot-main-2" {
		t.Errorf("the database holds %s", got)
	}
	if _, err := os.Stat(opts.KeyFile); err != nil {
		t.Errorf("the start has made no key file: %v", err)
	}
}

// TestForgetKeyNoFile: when the new key file cannot be made, the database
// is done all the same, and the error says who makes it.
func TestForgetKeyNoFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may write everywhere")
	}
	opts := fileOptions(t)
	dir := filepath.Join(filepath.Dir(opts.File), "keys")
	must(t, os.Mkdir(dir, 0o700))
	opts.KeyFile = filepath.Join(dir, "meshi.key")
	lostKey(t, opts)
	must(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	f := openFile(t, opts.File)
	done, err := f.ForgetKey(t.Context(), opts, time.Now())
	must(t, f.Close())
	if done == nil || done.Secrets != 2 || done.New != "" {
		t.Errorf("%+v", done)
	}
	wantText(t, fmt.Sprint(err), "making a new key file", "The next start of meshi makes one")
	must(t, os.Chmod(dir, 0o700))
	if got := contents(t, opts); got != "robot-main-1 robot-main-2" {
		t.Errorf("the database holds %s", got)
	}
}
