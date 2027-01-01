// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// olderVersions are those of the newest release that wrote older objects
// than this meshi, and olderRelease is that release.
var olderVersions, olderRelease = func() (versions, string) {
	for _, f := range formats {
		if f.objects < objectVersion {
			return f.versions, f.release
		}
	}
	return versions{}, ""
}()

// makeOlder has the closed database say that olderRelease has written it.
// Only the versions differ: that release would write the same rows.
func makeOlder(t *testing.T, file string) {
	t.Helper()
	changeClosed(t, file, `UPDATE meta SET schema_version = ?, object_version = ?`, olderVersions.tables, olderVersions.objects)
}

// rowsIn is every row of the tables of a database that nobody has open.
func rowsIn(t *testing.T, file string) string {
	t.Helper()
	db, err := sql.Open("sqlite", dataSource(file, url.Values{"mode": {"ro"}}))
	must(t, err)
	defer func() { must(t, db.Close()) }()
	var out strings.Builder
	for _, table := range []string{"meta", "objects", "owners", "tombstones", "compactions"} {
		rows, err := db.QueryContext(t.Context(), `SELECT * FROM `+table+` ORDER BY 1, 2`)
		must(t, err)
		columns, err := rows.Columns()
		must(t, err)
		for rows.Next() {
			values := make([]any, len(columns))
			for i := range values {
				values[i] = new(any)
			}
			must(t, rows.Scan(values...))
			fmt.Fprint(&out, table)
			for _, v := range values {
				fmt.Fprintf(&out, " %v", *v.(*any))
			}
			fmt.Fprintln(&out)
		}
		must(t, errors.Join(rows.Err(), rows.Close()))
	}
	return out.String()
}

// copiesOf are the names of the copies that updates have made of the
// database in file. It fails for anything else beside the database.
func copiesOf(t *testing.T, file string) []string {
	t.Helper()
	form := regexp.MustCompile(`^\.for-` + regexp.QuoteMeta(olderRelease) + `-\d{8}T\d{6}Z(-\d+)?$`)
	var out []string
	for _, rest := range filesIn(t, file) {
		switch {
		case form.MatchString(rest):
			out = append(out, file+rest)
		case !slices.Contains([]string{"", ".key", ".lock"}, rest):
			t.Errorf("beside the database is %s%s", filepath.Base(file), rest)
		}
	}
	return out
}

// TestUpdate: a newer meshi leaves the database as an older one had it
// beside the one that it updates, says so once, and the copy can be put
// back as any backup.
func TestUpdate(t *testing.T) {
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	if got := copiesOf(t, opts.File); len(got) != 0 {
		t.Errorf("a new database has the copies %q", got)
	}
	makeOlder(t, opts.File)
	before := rowsIn(t, opts.File)
	log := &logLines{}
	opts.Log = log.logger()
	fill(t, opts, "robot-main-2")
	if got := contents(t, opts); got != holds("robot-main-1", "robot-main-2") { // opened once more
		t.Errorf("the database holds %s", got)
	}

	file, err := Path(opts.File)
	must(t, err)
	copies := copiesOf(t, file)
	if len(copies) != 1 {
		t.Fatalf("the copies are %q", copies)
	}
	if st, err := os.Stat(copies[0]); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("the copy is %v (%v)", st, err)
	}
	if got := rowsIn(t, copies[0]); got != before {
		t.Errorf("the copy has\n%s\nand the database had\n%s", got, before)
	}
	if text := log.String(); strings.Count(text, "brought the database up to date") != 1 ||
		!strings.Contains(text, `"copy"="`+copies[0]+`"`) || !strings.Contains(text, `"opensWith"="`+olderRelease+`"`) {
		t.Errorf("the log says\n%s", text)
	}
	if v := versionsAt(t, opts.File); v != formats[0].versions {
		t.Errorf("the database says %+v", v)
	}
	checkNotPlanted(t, "the copy", readText(t, copies[0]))

	// Back to it, and on again.
	f := openFile(t, opts.File)
	done, err := f.Restore(t.Context(), copies[0], opts.KeyFile, time.Now())
	must(t, errors.Join(err, f.Close()))
	if got := rowsIn(t, opts.File); got != before {
		t.Errorf("the database has\n%s\nand had\n%s", got, before)
	}
	must(t, os.Remove(done.Old))
	raw := readText(t, copies[0])
	if got := contents(t, opts); got != holds("robot-main-1") {
		t.Errorf("after the second update the database holds %s", got)
	}
	if again := copiesOf(t, file); len(again) != 2 || !slices.Contains(again, copies[0]) || readText(t, copies[0]) != raw {
		t.Errorf("after the second update the copies are %q", again)
	}
}

// versionsAt are the versions of a database that nobody has open.
func versionsAt(t *testing.T, file string) versions {
	t.Helper()
	db, err := sql.Open("sqlite", dataSource(file, url.Values{"mode": {"ro"}}))
	must(t, err)
	v, err := versionsIn(t.Context(), db)
	must(t, errors.Join(err, db.Close()))
	return v
}

// TestUpdateKeepsCopies: a copy never takes the place of a file, also not
// of one from the same second.
func TestUpdateKeepsCopies(t *testing.T) {
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	f := openFile(t, opts.File)
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	name := f.Name() + ".for-" + olderRelease + "-20261224T100000Z"
	must(t, os.WriteFile(name, []byte("a letter"), 0o600))
	for _, want := range []string{name + "-2", name + "-3"} {
		got, err := f.keepOlder(t.Context(), olderVersions, now)
		must(t, err)
		if got != want {
			t.Errorf("the copy is %s, want %s", got, want)
		}
		must(t, restorable(t, got, opts.KeyFile))
	}
	if readText(t, name) != "a letter" {
		t.Error("the copy took the place of another file")
	}
	// Numbers that no release has are said as they are.
	got, err := f.keepOlder(t.Context(), versions{1, 99}, now)
	must(t, err)
	if want := f.Name() + ".for-tables-1-objects-99-20261224T100000Z"; got != want {
		t.Errorf("the copy is %s, want %s", got, want)
	}
}

// TestUpdateClearsUp: an update removes the copy that a killed one has not
// finished, and nothing that somebody else has put beside the database.
func TestUpdateClearsUp(t *testing.T) {
	opts := fileOptions(t)
	fill(t, opts, "robot-main-1")
	makeOlder(t, opts.File)
	ours := []string{".updating.1234567890", ".updating.1234567890-journal", ".updating.17"}
	theirs := []string{".updating", ".updating-to-the-next-version", ".updating.old", ".updating.17.old", ".updating.17-wal.txt", "-old.updating.17"}
	for _, rest := range slices.Concat(ours, theirs) {
		must(t, os.WriteFile(opts.File+rest, []byte("a copy"), 0o600))
	}
	for _, rest := range []string{".updating.d", ".updating.18"} { // directories that are not empty
		must(t, os.Mkdir(opts.File+rest, 0o700))
		theirs = append(theirs, rest, filepath.Join(rest, "x"))
		must(t, os.WriteFile(filepath.Join(opts.File+rest, "x"), []byte("a copy"), 0o600))
	}
	fill(t, opts, "robot-main-2")
	for _, rest := range ours {
		if isThere(opts.File + rest) {
			t.Errorf("meshi.db%s is still there", rest)
		}
	}
	for _, rest := range theirs {
		if !isThere(opts.File + rest) {
			t.Errorf("the update has removed meshi.db%s", rest)
		}
	}
	if got := copiesBeside(t, opts.File); len(got) != 1 {
		t.Errorf("the copies are %q", got)
	}
}

// catchUpTo updates the closed database of opts with the migrations steps.
func catchUpTo(t *testing.T, opts Options, steps []migration) error {
	t.Helper()
	writer, readers, err := connect(opts.File)
	must(t, err)
	defer func() { must(t, errors.Join(readers.Close(), writer.Close())) }()
	f := openFile(t, opts.File)
	defer func() { must(t, f.Close()) }()
	d := &sqliteDialect{log: opts.Log, file: f.Name(), lock: f.lock, writer: writer}
	return d.catchUp(t.Context(), steps, objectVersion)
}

// TestUpdateFails: an update that fails after the copy leaves the database
// as it was, and no copy: the next start tries again and makes another one.
func TestUpdateFails(t *testing.T) {
	opts := fileOptions(t)
	log := &logLines{}
	opts.Log = log.logger()
	fill(t, opts, "robot-main-1")
	makeOlder(t, opts.File)
	before := rowsIn(t, opts.File)
	copied := 0
	broken := func(context.Context, *sql.Tx) error {
		copied = len(copiesBeside(t, opts.File))
		return errors.New("broken")
	}
	err := catchUpTo(t, opts, append(slices.Clone(migrations), addColumn("a"), broken))
	wantText(t, fmt.Sprint(err), fmt.Sprintf("updating the tables to version %d: broken", len(migrations)+2))
	if copied != 1 {
		t.Errorf("there were %d copies before the update", copied)
	}
	if got := copiesOf(t, opts.File); len(got) != 0 {
		t.Errorf("left are the copies %q", got)
	}
	if got := rowsIn(t, opts.File); got != before {
		t.Errorf("the database has\n%s\nand had\n%s", got, before)
	}
	if strings.Contains(log.String(), "up to date") {
		t.Errorf("the log says %s", log)
	}
	if got := contents(t, opts); got != holds("robot-main-1") {
		t.Errorf("the database holds %s", got)
	}
}

// copiesBeside are the names of the whole copies beside a database that
// may be open.
func copiesBeside(t *testing.T, file string) []string {
	t.Helper()
	var out []string
	for _, rest := range filesIn(t, file) {
		if strings.HasPrefix(rest, olderSuffix) {
			out = append(out, file+rest)
		}
	}
	return out
}

// TestUpdateInterrupted: a start that ends while it makes the copy, as when
// somebody stops the service, leaves the database as it was and nothing of
// the copy.
func TestUpdateInterrupted(t *testing.T) {
	opts := fileOptions(t)
	s := openTest(t, opts)
	large(t, s, 32)
	must(t, newClient(t, s).Create(t.Context(), newHost("robot-main-1")))
	closeTest(t, s)
	makeOlder(t, opts.File)
	before := rowsIn(t, opts.File)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			found, _ := filepath.Glob(opts.File + updatingSuffix + "*")
			if slices.ContainsFunc(found, func(name string) bool { st, err := os.Stat(name); return err == nil && st.Size() > 0 }) {
				cancel()
			}
		}
	}()
	s, err := Open(ctx, opts)
	if err == nil {
		closeTest(t, s)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("an update that was interrupted: %v", err)
	}
	if got := copiesOf(t, opts.File); len(got) != 0 {
		t.Errorf("left are the copies %q", got)
	}
	if got := rowsIn(t, opts.File); got != before {
		t.Errorf("the database has\n%s\nand had\n%s", got, before)
	}
}

// TestUpdateKilled kills a process while it updates a database, at
// different moments: the database is the old one or the updated one, each
// copy that has its name is whole, an updated database has one, and the
// next start clears up what was not whole yet.
func TestUpdateKilled(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	file := filepath.Join(t.TempDir(), "meshi.db")
	opts := Options{File: file, KeyFile: file + ".key", CRDs: meshiCRDs(t)}
	fill(t, opts, "robot-main-1")
	s := openTest(t, opts)
	large(t, s, 16)
	closeTest(t, s)
	makeOlder(t, file)
	older := rowsIn(t, file)
	raw := readText(t, file)
	// updating starts a process on the older database, and returns when it
	// has begun with the copy. The channel ends with the update.
	updating := func() (*child, <-chan struct{}) {
		must(t, os.WriteFile(file, []byte(raw), 0o600))
		c := startChild(t, file)
		updated := make(chan struct{})
		go func() {
			defer close(updated)
			_, _ = c.out.ReadString('\n')
		}()
		for {
			select {
			case <-updated:
				return c, updated
			case <-time.After(time.Millisecond):
			}
			if slices.ContainsFunc(filesIn(t, file), func(rest string) bool { return strings.HasPrefix(rest, updatingSuffix) }) {
				return c, updated
			}
		}
	}
	const rounds = 8
	var takes time.Duration // the first process is killed after its update
	for round := range rounds {
		c, updated := updating()
		if begin := time.Now(); round == 0 {
			<-updated
			takes = time.Since(begin)
		} else {
			time.Sleep(takes * time.Duration(round-1) / (rounds - 2))
		}
		_ = c.cmd.Process.Kill()
		<-updated
		c.kill()

		copies := copiesBeside(t, file)
		for _, name := range copies {
			if got := rowsIn(t, name); got != older {
				t.Errorf("round %d: the copy %s has\n%s\nand the database had\n%s", round, name, got, older)
			}
			must(t, restorable(t, name, opts.KeyFile))
		}
		f := openFile(t, file)
		r, err := f.Check(t.Context(), opts.KeyFile)
		must(t, errors.Join(err, r.Err(), f.Close()))
		switch got := (versions{r.Tables, r.Objects}); {
		case got == formats[0].versions && len(copies) == 0:
			t.Errorf("round %d: the database is updated, and there is no copy", round)
		case got != formats[0].versions && got != olderVersions:
			t.Errorf("round %d: the database says %+v", round, got)
		}
		t.Logf("round %d: the process has left the version %d of the objects, and %d copies", round, r.Objects, len(copies))
		s := openTest(t, opts)
		must(t, newClient(t, s).Get(t.Context(), client.ObjectKeyFromObject(newHost("robot-main-1")), newHost("")))
		closeTest(t, s)
		left := copiesOf(t, file) // which fails for anything else
		if len(left) == 0 {
			t.Errorf("round %d: no copy is left", round)
		}
		for _, name := range left {
			must(t, os.Remove(name))
		}
	}
}

// TestUpdateRelease opens the databases that releases have written. Each of them
// would drop what it does not know, so from here on it has to refuse the
// database, and to open the copy. v0.1.0-rc.4 knows neither a host's own login
// nor the servers that wait, v0.1.0-rc.5 no new servers that meshi takes by
// itself, v0.1.0-rc.6 not that an install left the server its old system, and
// v0.1.0-rc.7 not which disks a cluster took.
func TestUpdateRelease(t *testing.T) {
	for _, tc := range []struct {
		release string
		opens   versions // what the release has in its own tables and objects
		objects func(t *testing.T, c client.Client, account *v1alpha1.MeshiAccount, host *v1alpha1.MeshiHost, disks *v1alpha1.MeshiHostDisks)
	}{
		{"v0.1.0-rc.4", versions{1, 1}, func(t *testing.T, c client.Client, _ *v1alpha1.MeshiAccount, host *v1alpha1.MeshiHost, disks *v1alpha1.MeshiHostDisks) {
			if host.Spec.Hold == nil || host.Spec.Hold.Note != "until January" || host.Spec.Price == nil || host.Spec.Price.Amount != "39.90" ||
				host.Labels["rack"] != "a" || host.Status.Phase != v1alpha1.HostHeld || len(host.Status.History) != 1 {
				t.Errorf("the host is %+v", host)
			}
			if d := disks.Spec.Decision; d == nil || d.By != "user:alice" || disks.Status.LastCheck == nil {
				t.Errorf("the disks are %+v", disks)
			}
			// A field that the release does not know, in an object that it wrote.
			must(t, c.Patch(t.Context(), host, client.RawPatch(mergePatch, []byte(`{"spec":{"login":{"user":"admin","port":2222}}}`))))
			must(t, c.Get(t.Context(), client.ObjectKeyFromObject(host), host))
			if host.Spec.Login == nil || host.Spec.Login.Port != 2222 {
				t.Errorf("the login is %+v", host.Spec.Login)
			}
		}},
		{"v0.1.0-rc.5", versions{1, 2}, func(t *testing.T, c client.Client, account *v1alpha1.MeshiAccount, host *v1alpha1.MeshiHost, disks *v1alpha1.MeshiHostDisks) {
			if !v1alpha1.RescueRequired(account) || v1alpha1.AsksForNewServers(account) || v1alpha1.KnownOf(account) != nil {
				t.Errorf("the account's acquisition is %+v, %+v", account.Spec.Acquisition, account.Status.Acquisition)
			}
			w := host.Status.Waiting
			if in := host.Spec.Login; in == nil || in.User != "admin" || in.Port != 2222 || host.Status.Phase != v1alpha1.HostAvailable || len(host.Status.History) != 1 ||
				w == nil || w.State != v1alpha1.WaitingReady || w.Clean == nil || !*w.Clean || len(w.OwnKeys) != 1 || w.OwnLogins != "" || v1alpha1.CameNew(host) {
				t.Errorf("the host is %+v, and its server waits as %+v", host, w)
			}
			if d := disks.Spec.Decision; d == nil || d.By != "user:alice" || d.Source != v1alpha1.DecisionByPerson || d.Policy != "" || disks.Status.LastCheck == nil {
				t.Errorf("the disks are %+v", disks)
			}
			must(t, c.Patch(t.Context(), account, client.RawPatch(mergePatch, []byte(`{"spec":{"acquisition":{"rescue":{"newServers":true}}}}`))))
			must(t, c.Get(t.Context(), client.ObjectKeyFromObject(account), account))
			if !v1alpha1.AsksForNewServers(account) {
				t.Errorf("the account's acquisition is %+v", account.Spec.Acquisition)
			}
		}},
		{"v0.1.0-rc.6", versions{1, 3}, func(t *testing.T, c client.Client, account *v1alpha1.MeshiAccount, host *v1alpha1.MeshiHost, disks *v1alpha1.MeshiHostDisks) {
			// An install that failed says nothing of the system before it: the
			// newest one counts, as it does for the release.
			if in := v1alpha1.SystemInstall(host); len(host.Status.Installs) != 2 || in != v1alpha1.LatestInstall(host) || in.State != v1alpha1.InstallFailed ||
				v1alpha1.RunsInstalledSystem(host) || v1alpha1.LoginUser(host, account) != "root" || host.Status.Phase != v1alpha1.HostHeld {
				t.Errorf("the host is %+v", host)
			}
			if d := disks.Spec.Decision; d == nil || d.By != "user:alice" || disks.Status.LastCheck == nil {
				t.Errorf("the disks are %+v", disks)
			}
			host.Status.Installs[1].OldSystem = true
			must(t, c.Status().Update(t.Context(), host))
			must(t, c.Get(t.Context(), client.ObjectKeyFromObject(host), host))
			if !v1alpha1.RunsInstalledSystem(host) || v1alpha1.LoginUser(host, account) != "ump" {
				t.Errorf("the installs are %+v", host.Status.Installs)
			}
		}},
		{"v0.1.0-rc.7", versions{1, 4}, func(t *testing.T, c client.Client, _ *v1alpha1.MeshiAccount, host *v1alpha1.MeshiHost, disks *v1alpha1.MeshiHostDisks) {
			if in := v1alpha1.SystemInstall(host); len(host.Status.Installs) != 2 || in == nil || in.Profile != "talos-1.15" || in.State != v1alpha1.InstallSucceeded ||
				!host.Status.Installs[1].OldSystem || len(host.Status.History) != 2 || host.Spec.Hold == nil || host.Spec.Hold.Reason != v1alpha1.HoldInstall || host.Status.Phase != v1alpha1.HostHeld {
				t.Errorf("the host is %+v", host)
			}
			if d := disks.Spec.Decision; d == nil || d.By != "user:alice" || disks.Status.Claimed != nil {
				t.Errorf("the disks are %+v", disks)
			}
			// The release's own hold stays valid under the new rules, and nothing
			// claims the host beside it.
			claim := client.RawPatch(mergePatch, []byte(`{"spec":{"consumerRef":{"kind":"MeshiMachine","namespace":"clusters","name":"first-abc"}}}`))
			if err := c.Patch(t.Context(), host, claim); !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "a held host cannot be claimed") {
				t.Errorf("the claim of a held host: %v", err)
			}
			must(t, c.Patch(t.Context(), host, client.RawPatch(mergePatch, []byte(`{"metadata":{"labels":{"rack":"b"}}}`))))
			must(t, c.Patch(t.Context(), host, client.RawPatch(mergePatch, []byte(`{"spec":{"hold":null}}`))))
			must(t, c.Patch(t.Context(), host, claim))
			must(t, c.Patch(t.Context(), host, client.RawPatch(mergePatch, []byte(`{"spec":{"hold":{"by":"machine:clusters/first-abc","operationID":"machine-1","reason":"Install"}}}`))))
			consumer := v1alpha1.HostConsumer{Namespace: "clusters", Name: "first-abc", UID: "1234"}
			disks.Status.Claimed = &v1alpha1.DisksClaimed{Consumer: consumer, OperationID: "machine-1", At: disks.Spec.Decision.At,
				Disks: []v1alpha1.WrittenDisk{{Key: "disk-1", Size: 480 << 30}}, Tables: []string{"11111111-2222-3333-4444-555555555555"}}
			must(t, c.Status().Update(t.Context(), disks))
			must(t, c.Get(t.Context(), client.ObjectKeyFromObject(disks), disks))
			if w := disks.Status.Claimed; w == nil || w.Consumer != consumer || len(w.Disks) != 1 || len(w.Tables) != 1 {
				t.Errorf("the cluster took %+v", w)
			}
			// It is given back, and how far that is stays.
			must(t, c.Patch(t.Context(), host, client.RawPatch(mergePatch, []byte(`{"spec":{"giveBack":{"disks":"Erase","by":"alice","provisioned":true}}}`))))
			if err := c.Patch(t.Context(), host, client.RawPatch(mergePatch, []byte(`{"spec":{"giveBack":null}}`))); !apierrors.IsInvalid(err) {
				t.Errorf("the order taken back: %v", err)
			}
			must(t, c.Get(t.Context(), client.ObjectKeyFromObject(host), host))
			host.Status.GiveBack = v1alpha1.NewGiveBack(consumer, "")
			must(t, c.Status().Update(t.Context(), host))
			disks.Status.Claimed.Erase = "how far it is"
			must(t, c.Status().Update(t.Context(), disks))
			must(t, c.Get(t.Context(), client.ObjectKeyFromObject(host), host))
			must(t, c.Get(t.Context(), client.ObjectKeyFromObject(disks), disks))
			if st := host.Status.GiveBack; !v1alpha1.GivingBack(host) || st == nil || st.Consumer != consumer || st.State != v1alpha1.GiveBackStopping || disks.Status.Claimed.Erase != "how far it is" {
				t.Errorf("the order is %+v, the answer %+v, the record %+v", host.Spec.GiveBack, st, disks.Status.Claimed)
			}
		}},
	} {
		t.Run(tc.release, func(t *testing.T) {
			opts := fileOptions(t)
			statements, err := os.ReadFile(filepath.Join("testdata", tc.release+".sql"))
			must(t, err)
			db, err := sql.Open("sqlite", dataSource(opts.File, nil))
			must(t, err)
			_, err = db.ExecContext(t.Context(), string(statements))
			must(t, errors.Join(err, db.Close()))
			before := rowsIn(t, opts.File)

			s := openTest(t, opts)
			c := newClient(t, s)
			account, host, disks := newAccount("robot-main"), newHost("robot-main-2345678"), &v1alpha1.MeshiHostDisks{}
			account.Namespace, host.Namespace = "default", "default"
			key := client.ObjectKeyFromObject(host)
			must(t, c.Get(t.Context(), client.ObjectKeyFromObject(account), account))
			must(t, c.Get(t.Context(), key, host))
			must(t, c.Get(t.Context(), key, disks))
			tc.objects(t, c, account, host, disks)
			binding := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "auth.meshi.zhurko.de/v1alpha1", "kind": "MeshiRoleBinding"}}
			must(t, c.Get(t.Context(), client.ObjectKey{Namespace: testNamespace, Name: "team-a"}, binding))
			if role, _, _ := unstructured.NestedString(binding.Object, "spec", "role"); role != "viewer" {
				t.Errorf("the role binding is %v", binding.Object)
			}
			// The owner references work on.
			must(t, c.Delete(t.Context(), account))
			if err := c.Get(t.Context(), key, host); !apierrors.IsNotFound(err) {
				t.Errorf("the host of the deleted account: %v", err)
			}
			closeTest(t, s)

			copies := copiesBeside(t, opts.File)
			if len(copies) != 1 || !strings.HasPrefix(copies[0], opts.File+".for-"+tc.release+"-") {
				t.Fatalf("the copies are %q", copies)
			}
			if got := rowsIn(t, copies[0]); got != before {
				t.Errorf("the copy has\n%s\nand the database had\n%s", got, before)
			}
			open := func(file string) error { return tooNew(versionsAt(t, file), tc.opens.tables, tc.opens.objects) } // as the release asks
			if err := open(opts.File); err == nil {
				t.Error("the release would open the updated database, and drop what it does not know")
			}
			must(t, open(copies[0]))
		})
	}
}
