// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// planted is a credential that must never be found in a file, a log or an
// error.
const planted = "planted-credential-0123456789"

// plantedForms are the forms in which a careless store would leave it.
var plantedForms = []string{planted, base64.StdEncoding.EncodeToString([]byte(planted))}

func checkNotPlanted(t *testing.T, where, text string) {
	t.Helper()
	for _, form := range plantedForms {
		if strings.Contains(text, form) {
			t.Errorf("the credential is in %s", where)
		}
	}
}

// sealedData are the sealed columns of all Secrets.
func sealedData(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.readers.QueryContext(t.Context(), `SELECT sealed FROM objects WHERE sealed IS NOT NULL ORDER BY name`)
	must(t, err)
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var b []byte
		must(t, rows.Scan(&b))
		out = append(out, string(b))
	}
	must(t, rows.Err())
	return out
}

// TestNoSecretInFiles: a credential is in the files encrypted only, and
// once it is replaced or deleted not even so, whether the database is open
// or not.
func TestNoSecretInFiles(t *testing.T) {
	log := &logLines{}
	opts := fileOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	c := newClient(t, s)
	check := func(when string, gone ...string) {
		t.Helper()
		raw := rawFiles(t, opts.File)
		checkNotPlanted(t, "the files "+when, raw)
		for _, sealed := range gone {
			if strings.Contains(raw, sealed[keyIDSize:]) {
				t.Errorf("the files %s still have the sealed data that is gone", when)
			}
		}
	}

	// A large one lies on pages of its own.
	small, large := newSecret("small", planted), newSecret("large", strings.Repeat(planted, 1000))
	must(t, c.Create(t.Context(), small))
	must(t, c.Create(t.Context(), large))
	check("after the creates")
	first := sealedData(t, s)
	if len(first) != 2 {
		t.Fatalf("%d secrets", len(first))
	}
	if raw := rawFiles(t, opts.File); !strings.Contains(raw, first[1][keyIDSize:]) {
		t.Fatal("this test does not find sealed data that is there")
	}

	small.Data["password"] = []byte(planted + "-2")
	must(t, c.Update(t.Context(), small))
	second := sealedData(t, s)
	must(t, c.Delete(t.Context(), small))
	must(t, c.Delete(t.Context(), large))
	gone := append(first, second...)
	check("after the deletes", gone...)

	// The tombstones, which the watches read, have none of it either.
	var n int
	must(t, s.readers.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM tombstones WHERE data LIKE '%"name":"small"%' AND data NOT LIKE '%"data"%'`).Scan(&n))
	if n != 1 {
		t.Errorf("%d tombstones without data", n)
	}
	closeTest(t, s)
	check("after closing", gone...)
	checkNotPlanted(t, "the log", log.String())
}

// TestNoSecretInErrors makes requests about a Secret fail in many ways.
func TestNoSecretInErrors(t *testing.T) {
	log := &logLines{}
	opts := testOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	c := newClient(t, s)
	secret := newSecret("robot-main-credentials", planted)
	must(t, c.Create(t.Context(), secret))

	encoded := plantedForms[1]
	patch := func(typ types.PatchType, body string) error {
		return c.Patch(t.Context(), secret.DeepCopy(), client.RawPatch(typ, []byte(body)))
	}
	stale := secret.DeepCopy()
	stale.ResourceVersion = "1"
	frozen := newSecret("frozen", planted)
	yes := true
	frozen.Immutable = &yes
	must(t, c.Create(t.Context(), frozen))
	frozen.Data["password"] = []byte(planted + planted)
	for what, err := range map[string]error{
		"a value of the wrong type": patch(types.MergePatchType, `{"data":{"password":["`+encoded+`"]}}`),
		"a value that is no base64": patch(types.MergePatchType, `{"data":{"password":"`+planted+`!"}}`),
		"a type that is an object":  patch(types.MergePatchType, `{"type":{"x":"`+planted+`"}}`),
		"a wrong name of a key":     patch(types.MergePatchType, `{"data":{"a b":"`+encoded+`"}}`),
		"a test that fails":         patch(types.JSONPatchType, `[{"op":"test","path":"/data/password","value":"`+encoded+`x"}]`),
		"no JSON":                   patch(types.MergePatchType, `{"data":{"password":"`+planted),
		"a strategic merge patch":   patch(types.StrategicMergePatchType, `{"data":{"$patch":"nonsense","password":"`+encoded+`"}}`),
		"a field that is not there": c.Create(t.Context(), newSecret("x/y", planted)),
		"the same name":             c.Create(t.Context(), newSecret("robot-main-credentials", planted)),
		"an old state":              c.Update(t.Context(), stale),
		"an immutable secret":       c.Update(t.Context(), frozen),
	} {
		if err == nil {
			t.Errorf("%s: no error", what)
			continue
		}
		checkNotPlanted(t, "the error about "+what, err.Error())
	}

	// A row that was copied to another object does not open there.
	changeDatabase(t, s, `UPDATE objects SET sealed = (SELECT sealed FROM objects WHERE name = 'frozen') WHERE name = 'robot-main-credentials'`)
	err := c.Get(t.Context(), client.ObjectKeyFromObject(secret), secret)
	if !apierrors.IsInternalError(err) {
		t.Errorf("a copied row: %v", err)
	} else {
		wantText(t, err.Error(), "secrets meshi/robot-main-credentials in the database cannot be read")
	}
	wantText(t, log.String(), "an object in the database cannot be read")
	checkNotPlanted(t, "the log", log.String())
}

func base64Key(t *testing.T) string {
	t.Helper()
	raw := make([]byte, keySize)
	_, err := rand.Read(raw)
	must(t, err)
	return base64.StdEncoding.EncodeToString(raw)
}

func readText(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	must(t, err)
	return string(b)
}

// TestKeyFile: made at the first start, for this user only, with a word
// about its backup; and later only read.
func TestKeyFile(t *testing.T) {
	log := &logLines{}
	opts := testOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newSecret("x", planted)))
	closeTest(t, s)
	made := readText(t, opts.KeyFile)
	st, err := os.Stat(opts.KeyFile)
	must(t, err)
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Errorf("the key file has the mode %v", st.Mode())
	}
	wantText(t, log.String(), "Back this file up, and apart from the database", "meshi.key")
	key := strings.Split(made, "\n")[1]
	if strings.Contains(log.String(), key) || opts.File != "" && strings.Contains(rawFiles(t, opts.File), key) {
		t.Error("the key is in the log or in the database")
	}
	if left, err := filepath.Glob(opts.KeyFile + ".*"); err != nil || len(left) != 0 {
		t.Errorf("beside it are %v (%v)", left, err)
	}

	log.lines = nil
	got := newSecret("x", "")
	must(t, newClient(t, openTest(t, opts)).Get(t.Context(), client.ObjectKeyFromObject(got), got))
	if string(got.Data["password"]) != planted {
		t.Error("after the second start the secret is another one")
	}
	if readText(t, opts.KeyFile) != made || log.String() != "" {
		t.Errorf("the second start changed the key file, or logged: %s", log)
	}
}

// TestSharedKeyFile: of several that make the same key file at once, one
// does, and all have the key that is in the file. The key of a store that
// seals with another one would be lost with its process.
func TestSharedKeyFile(t *testing.T) {
	check := func(t *testing.T, file string, got []Keys, made int) {
		t.Helper()
		want, err := readKeys(file, logr.Discard())
		must(t, err)
		for _, keys := range got {
			if len(keys) != 1 || keys[0].id != want[0].id {
				t.Errorf("one has the keys %v, and the file has %s", keys, want[0].id)
			}
		}
		if made != 1 {
			t.Errorf("%d say that they made the file", made)
		}
	}
	t.Run("two databases", func(t *testing.T) {
		for range 10 {
			opts := fileOptions(t)
			var wg sync.WaitGroup
			got, logs := make([]Keys, 2), make([]logLines, 2)
			for i := range got {
				o := opts
				o.File, o.Log = fmt.Sprintf("%s-%d", opts.File, i), logs[i].logger()
				wg.Go(func() {
					s, err := Open(t.Context(), o)
					if err != nil {
						t.Error(err)
						return
					}
					got[i] = *s.keys.Load()
					closeTest(t, s)
				})
			}
			wg.Wait()
			check(t, opts.KeyFile, got, strings.Count(logs[0].String()+logs[1].String(), "made a new key"))
		}
	})
	// The same without what is between the starts of two processes.
	t.Run("many at once", func(t *testing.T) {
		for range 50 {
			file := filepath.Join(t.TempDir(), "meshi.key")
			var wg sync.WaitGroup
			got, log := make([]Keys, 8), &logLines{}
			for i := range got {
				wg.Go(func() {
					var err error
					if got[i], err = openKeys(file, nil, log.logger()); err != nil {
						t.Error(err)
					}
				})
			}
			wg.Wait()
			check(t, file, got, strings.Count(log.String(), "made a new key"))
		}
	})
}

// TestRenameLocked is what makeKeyFile does where the file system has no
// hard links: it replaces no file either.
func TestRenameLocked(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "meshi.key")
	var wg sync.WaitGroup
	results := make([]error, 8)
	renamed := make([]bool, len(results))
	for i := range results {
		tmp := fmt.Sprintf("%s.%d", file, i)
		must(t, os.WriteFile(tmp, []byte(tmp), 0o600))
		wg.Go(func() { renamed[i], results[i] = renameLocked(tmp, file) })
	}
	wg.Wait()
	won := -1
	for i, err := range results {
		if err != nil {
			wantText(t, err.Error(), "another meshi is making "+file)
		}
		if renamed[i] {
			if won >= 0 {
				t.Errorf("both %d and %d have renamed theirs", won, i)
			}
			won = i
		}
	}
	if won < 0 || readText(t, file) != fmt.Sprintf("%s.%d", file, won) {
		t.Errorf("number %d won, and the file has %q", won, readText(t, file))
	}
	late := file + ".late"
	must(t, os.WriteFile(late, nil, 0o600))
	if renamed, err := renameLocked(late, file); renamed || err != nil {
		t.Errorf("with a file there: %v, %v", renamed, err)
	}
}

// TestWrongKeyFile: the database does not open without the keys it needs.
func TestWrongKeyFile(t *testing.T) {
	opts := testOptions(t)
	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newSecret("x", planted)))
	id := (*s.keys.Load())[0].id
	closeTest(t, s)
	right := readText(t, opts.KeyFile)
	lacks := "sealed with the key " + id + ", which is not in the key file"
	missing := []string{"is missing, and the database holds secrets sealed with the key " + id, "put the key file back from its backup"}
	if onPostgres() {
		lacks = "under the key " + id + ", which is not in the key file"
		missing = []string{"under the key " + id, "does not exist: " + adviceKeyFile}
	}
	for content, want := range map[string]string{
		base64Key(t):            lacks,
		"":                      "holds no key",
		"# nothing\n\n":         "holds no key",
		right + "not a key !\n": "line 3: not a key in base64",
		right + "c2hvcnQ=\n":    "line 3: a key has 32 bytes, not 5",
	} {
		must(t, os.WriteFile(opts.KeyFile, []byte(content), 0o600))
		text := refused(t, opts)
		wantText(t, text, want, opts.KeyFile)
		if strings.Contains(text, "not a key !") || strings.Contains(text, "c2hvcnQ=") {
			t.Errorf("the error quotes the file: %s", text)
		}
	}

	must(t, os.Remove(opts.KeyFile))
	wantText(t, refused(t, opts), missing...)
	if _, err := os.Stat(opts.KeyFile); err == nil {
		t.Error("the refused start has made a key file")
	}
	must(t, os.WriteFile(opts.KeyFile, []byte(right), 0o600))
	openTest(t, opts)
}

// TestReseal replaces a key: a new one in front, everything sealed again,
// the old one out.
func TestReseal(t *testing.T) {
	opts := fileOptions(t)
	s := openTest(t, opts)
	c := newClient(t, s)
	empty := newSecret("empty", "")
	empty.Data = nil
	for _, o := range []client.Object{newSecret("a", planted), newSecret("b", planted+"b"), empty, newHost("robot-main-1")} {
		must(t, c.Create(t.Context(), o))
	}
	oldID, old := (*s.keys.Load())[0].id, sealedData(t, s)
	closeTest(t, s)

	first := readText(t, opts.KeyFile)
	second := base64Key(t) + "\n"
	must(t, os.WriteFile(opts.KeyFile, []byte(second+first), 0o600))
	s = openTest(t, opts)
	c = newClient(t, s)
	// The new key seals at once, and the old one still opens.
	must(t, c.Create(t.Context(), newSecret("c", planted+"c")))
	before := newSecret("a", "")
	must(t, c.Get(t.Context(), client.ObjectKeyFromObject(before), before))
	n, err := s.Reseal(t.Context())
	must(t, err)
	if n != 2 {
		t.Errorf("%d secrets were sealed again, want 2", n)
	}
	if n, err := s.Reseal(t.Context()); err != nil || n != 0 {
		t.Errorf("the second time: %d, %v", n, err)
	}
	raw := rawFiles(t, opts.File)
	for _, sealed := range old {
		if strings.Contains(raw, sealed) {
			t.Error("the files still have what the old key sealed")
		}
	}
	closeTest(t, s)

	must(t, os.WriteFile(opts.KeyFile, []byte(second), 0o600))
	s = openTest(t, opts)
	c = newClient(t, s)
	var list corev1.SecretList
	must(t, c.List(t.Context(), &list, client.InNamespace(testNamespace)))
	got := map[string]string{}
	for _, o := range list.Items {
		got[o.Name] = string(o.Data["password"])
	}
	if len(got) != 4 || got["a"] != planted || got["b"] != planted+"b" || got["c"] != planted+"c" || got["empty"] != "" {
		t.Errorf("after the change of the key there are %d secrets", len(got))
	}
	after := newSecret("a", "")
	must(t, c.Get(t.Context(), client.ObjectKeyFromObject(after), after))
	if after.ResourceVersion != before.ResourceVersion {
		t.Error("sealing again gave the object a new revision")
	}
	if strings.Contains(strings.Join(sealedData(t, s), ""), oldID) {
		t.Error("a secret is still sealed with the old key")
	}
}
