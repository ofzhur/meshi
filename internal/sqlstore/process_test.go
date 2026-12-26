// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// childFile is the variable with which a test starts its own program
// again as a second process (TestChild): the database it is to open.
const childFile = "MESHI_TEST_CHILD_DATABASE"

// TestChild is no test but the second process. It opens the database and
// creates hosts until it is killed, and prints the number of each one
// once the database has acknowledged it.
func TestChild(t *testing.T) {
	file := os.Getenv(childFile)
	if file == "" {
		t.Skip("run by TestKill")
	}
	s, err := Open(t.Context(), Options{File: file, KeyFile: file + ".key", CRDs: meshiCRDs(t)})
	if err != nil {
		fmt.Println("refused:", err)
		return
	}
	c := newClient(t, s)
	var before v1alpha1.MeshiHostList
	must(t, c.List(t.Context(), &before))
	for n := len(before.Items); ; n++ {
		o := newHost("host-" + strconv.Itoa(n))
		must(t, c.Create(t.Context(), o))
		must(t, c.Create(t.Context(), newSecret(o.Name, planted)))
		// And something that frees pages.
		must(t, c.Delete(t.Context(), newSecret(o.Name, "")))
		fmt.Println("created", n)
	}
}

// child is a running second process.
type child struct {
	cmd *exec.Cmd
	out *bufio.Reader
}

func startChild(t *testing.T, file string) *child {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestChild$", "-test.count=1", "-test.timeout=2m")
	cmd.Env = append(os.Environ(), childFile+"="+file)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	c := &child{cmd: cmd, out: bufio.NewReader(out)}
	t.Cleanup(func() { c.kill() })
	return c
}

// line is the next line of the child's output.
func (c *child) line(t *testing.T) string {
	t.Helper()
	text, err := c.out.ReadString('\n')
	if err != nil {
		t.Fatalf("the second process ended: %q %v", text, err)
	}
	return text
}

// kill kills the child with SIGKILL and returns the rest of its output.
func (c *child) kill() string {
	_ = c.cmd.Process.Kill()
	rest, _ := io.ReadAll(c.out)
	_ = c.cmd.Wait()
	return string(rest)
}

// TestKill kills a process in the middle of its writes, several times:
// what it was told to be stored is there, the database is intact, and no
// lock stays behind.
func TestKill(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	file := filepath.Join(t.TempDir(), "meshi.db")
	opts := Options{File: file, KeyFile: file + ".key", CRDs: meshiCRDs(t)}
	last := -1
	for round := range 4 {
		c := startChild(t, file)
		acknowledged := func(line string) {
			_, err := fmt.Sscanf(line, "created %d\n", &last)
			must(t, err)
		}
		for range 10 + 7*round {
			acknowledged(c.line(t))
		}
		// It writes all the time: the moment is as good as any.
		time.Sleep(time.Duration(round) * time.Millisecond)
		for line := range strings.Lines(c.kill()) {
			if strings.HasSuffix(line, "\n") {
				acknowledged(line)
			}
		}

		s := openTest(t, opts)
		var ok string
		must(t, writerOf(s).QueryRowContext(t.Context(), `PRAGMA integrity_check`).Scan(&ok))
		if ok != "ok" {
			t.Fatalf("the database is damaged: %s", ok)
		}
		api := newClient(t, s)
		for n := range last + 1 {
			o := newHost("host-" + strconv.Itoa(n))
			must(t, api.Get(t.Context(), client.ObjectKeyFromObject(o), o))
		}
		closeTest(t, s)
	}
	checkNotPlanted(t, "the files of the killed processes", rawFiles(t, file))
}

// TestOneProcess: a second process, and a second Store of this one, are
// refused with a word about why, also by another name of the file. When
// the first is gone, the next one may.
func TestOneProcess(t *testing.T) {
	file := filepath.Join(t.TempDir(), "meshi.db")
	opts := Options{File: file, KeyFile: file + ".key", CRDs: meshiCRDs(t)}
	s := openTest(t, opts)
	const why = "another meshi has the database "
	wantText(t, refused(t, opts), why, "meshi.db", "only one process can use it at a time")
	link := file + "-link"
	if err := os.Symlink(file, link); err == nil {
		wantText(t, refused(t, Options{File: link, KeyFile: opts.KeyFile, CRDs: opts.CRDs}), why)
	}
	// The refused ones have not taken the lock of the first away.
	if !testing.Short() {
		wantText(t, startChild(t, file).line(t), "refused:", why)
	}
	must(t, newClient(t, s).Create(context.Background(), newHost("robot-main-1")))
	closeTest(t, s)
	openTest(t, opts)
}
