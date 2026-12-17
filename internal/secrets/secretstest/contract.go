// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package secretstest is the contract every secrets.Store keeps: one
// table of behaviours that runs against each backend (memory; kubernetes
// on the fake client, on envtest and on meshi's database; vault with its
// own pull request).
//
// Every value the contract writes is a sentinel ("MESHI-LEAK-..."), and
// every error, Meta and status the store returns is searched for them:
// one hit fails the case.
package secretstest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/types"

	"github.com/ofzhur/meshi/internal/secrets"
)

// Harness is one store under test and what the contract needs around it.
type Harness struct {
	// Store is the store under test. None of the secrets the contract
	// names is there yet.
	Store secrets.Store
	// Backend is the backend the contract's refs name.
	Backend secrets.Backend
	// Namespace is the namespace of namespaced refs; for kubernetes it
	// exists.
	Namespace string
	// SystemNamespace is the namespace of the MeshiUser owners of system
	// items (--system-namespace).
	SystemNamespace string
	// MakeOwner makes the object that a case names as an owner, and
	// returns its UID. It is for a backend that refuses a secret whose
	// owner does not exist, and deletes a secret with its owner: meshi's
	// database. Nil makes the UIDs up.
	MakeOwner func(t *testing.T, kind, namespace, name string) types.UID
	// Put writes a secret as people do: without an owner and without
	// meshi's marks, replacing what is there.
	Put func(t *testing.T, ref secrets.Ref, data map[string][]byte)
	// Fail returns a store over the same secrets whose every call fails
	// with cause, secrets.ErrUnavailable or secrets.ErrForbidden, the way
	// the backend fails. Nil skips those cases.
	Fail func(t *testing.T, cause error) secrets.Store
	// SoftDelete deletes the current version of a secret as people can in
	// vault, so that reads give ErrDeleted. Nil skips the case: backends
	// without versions have nothing to soft-delete.
	SoftDelete func(t *testing.T, ref secrets.Ref)
	// KeepsVersions says that Get of an older version returns that
	// version's values (vault); without it, that is ErrConflict.
	KeepsVersions bool
}

// Run runs the contract, with a new Harness from newHarness for each
// case.
func Run(t *testing.T, newHarness func(t *testing.T) Harness) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.run(t, setUp(t, newHarness))
		})
	}
}

type testCase struct {
	name string
	run  func(t *testing.T, e *env)
}

var cases = []testCase{
	{"create and read", testCreateAndRead},
	{"create when present", testCreateWhenPresent},
	{"read if changed", testReadIfChanged},
	{"keys without values", testKeys},
	{"update", testUpdate},
	{"update of a secret meshi does not manage", testUpdateNotManaged},
	{"update of a missing secret", testUpdateMissing},
	{"concurrent updates", testConcurrentUpdates},
	{"stale version", testStaleVersion},
	{"destroy", testDestroy},
	{"delete", testDelete},
	{"concurrent deletes", testConcurrentDeletes},
	{"bind", testBind},
	{"not found", testNotFound},
	{"deleted", testDeleted},
	{"invalid", testInvalid},
	{"system items", testSystemItems},
	{"system item meshi did not write", testSystemItemNotWritten},
	{"secrets people write for meshi", testSystemRef},
	{"unavailable", func(t *testing.T, e *env) { testFailing(t, e, secrets.ErrUnavailable) }},
	{"forbidden", func(t *testing.T, e *env) { testFailing(t, e, secrets.ErrForbidden) }},
	{"no value in any error message", testNoValueInErrors},
	{"status", testStatus},
}

// env is a case's harness, with the store wrapped to search everything
// it returns for the values written.
type env struct {
	Harness
	t    *testing.T
	s    *watched
	ctx  context.Context
	seed string
	uids map[string]types.UID // of the owners, by kind and name
}

func setUp(t *testing.T, newHarness func(t *testing.T) Harness) *env {
	h := newHarness(t)
	var b [6]byte
	_, _ = rand.Read(b[:])
	l := &leaks{}
	e := &env{Harness: h, t: t, s: &watched{Store: h.Store, leaks: l}, ctx: t.Context(), seed: hex.EncodeToString(b[:]), uids: map[string]types.UID{}}
	t.Cleanup(func() {
		l.add("status", fmt.Sprintf("%+v", h.Store.Status()))
		if hit := l.hit(); hit != "" {
			t.Errorf("a value written to the store came back in %s", hit)
		}
	})
	return e
}

// values returns data whose values are sentinels, one per key.
func (e *env) values(keys ...string) map[string][]byte {
	data := make(map[string][]byte, len(keys))
	for _, k := range keys {
		var b [8]byte
		_, _ = rand.Read(b[:])
		v := "MESHI-LEAK-" + hex.EncodeToString(b[:]) + "-" + k
		e.s.leaks.value(v)
		data[k] = []byte(v)
	}
	return data
}

func (e *env) ref(name string) secrets.Ref {
	return secrets.Ref{Backend: e.Backend, Namespace: e.Namespace, Name: name}
}

// account is the account with this name, with its UID.
func (e *env) account(name string) secrets.Owner {
	e.t.Helper()
	return secrets.Owner{Kind: "MeshiAccount", Namespace: e.Namespace, Name: name, UID: e.uid("MeshiAccount", e.Namespace, name)}
}

// accountWithoutUID is an account that does not exist yet.
func (e *env) accountWithoutUID(name string) secrets.Owner {
	return secrets.Owner{Kind: "MeshiAccount", Namespace: e.Namespace, Name: name}
}

// user is the user with this name, with its UID.
func (e *env) user(name string) secrets.Owner {
	e.t.Helper()
	return secrets.UserOwner(e.SystemNamespace, name, e.uid(secrets.OwnerKindMeshiUser, e.SystemNamespace, name))
}

// uid is the UID of an owner, the same each time.
func (e *env) uid(kind, namespace, name string) types.UID {
	e.t.Helper()
	key := kind + "/" + name
	if e.uids[key] == "" {
		if e.MakeOwner != nil {
			e.uids[key] = e.MakeOwner(e.t, kind, namespace, name)
		} else {
			e.uids[key] = e.madeUpUID(len(e.uids) + 1)
		}
	}
	return e.uids[key]
}

func (e *env) madeUpUID(n int) types.UID {
	return types.UID(fmt.Sprintf("%s-0000-4000-8000-%012d", e.seed[:8], n))
}

func (e *env) put(t *testing.T, ref secrets.Ref, data map[string][]byte) {
	t.Helper()
	e.Put(t, ref, data)
}

// create creates a secret and fails the test when it cannot.
func (e *env) create(t *testing.T, ref secrets.Ref, data map[string][]byte, owner secrets.Owner) secrets.Meta {
	t.Helper()
	m, err := e.s.Create(e.ctx, ref, data, owner)
	if err != nil {
		t.Fatalf("Create(%s): %v", ref.Name, err)
	}
	return m
}

// get reads a secret and fails the test when it cannot.
func (e *env) get(t *testing.T, ref secrets.Ref) (secrets.Meta, map[string][]byte) {
	t.Helper()
	m, data, err := e.s.Get(e.ctx, ref, "")
	if err != nil {
		t.Fatalf("Get(%s): %v", ref.Name, err)
	}
	return m, data
}

// wantData fails the test when the secret's values are not data.
func (e *env) wantData(t *testing.T, ref secrets.Ref, data map[string][]byte) {
	t.Helper()
	_, got := e.get(t, ref)
	if !sameData(got, data) {
		t.Errorf("%s holds keys %v, want %v with the values written", ref.Name, slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(data)))
	}
}

// wantErr fails the test unless err is a *secrets.Error of op that wraps
// cause and names a location.
func wantErr(t *testing.T, what string, err error, op string, cause error) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: no error, want %v", what, cause)
		return
	}
	if !errors.Is(err, cause) {
		t.Errorf("%s: %v, want %v", what, err, cause)
	}
	var se *secrets.Error
	if !errors.As(err, &se) {
		t.Errorf("%s: %T is not a *secrets.Error", what, err)
		return
	}
	if se.Op != op {
		t.Errorf("%s: Op %q, want %q", what, se.Op, op)
	}
	if se.Location == "" {
		t.Errorf("%s: the error names no location", what)
	}
}

func wantNoErr(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("%s: %v", what, err)
	}
}

func wantOwner(t *testing.T, what string, m secrets.Meta, o secrets.Owner) {
	t.Helper()
	if m.Owner == nil || *m.Owner != o {
		t.Errorf("%s: owner %+v, want %+v", what, m.Owner, o)
	}
}

func sameData(a, b map[string][]byte) bool {
	return len(a) == len(b) && maps.EqualFunc(a, b, bytes.Equal)
}

func testCreateAndRead(t *testing.T, e *env) {
	ref, owner := e.ref("create-read"), e.account("robot-main")
	data := e.values("user", "password")
	m := e.create(t, ref, data, owner)
	if m.Version == "" || m.Location == "" {
		t.Errorf("Create: Meta %+v has no version or no location", m)
	}
	wantOwner(t, "Create", m, owner)

	h, err := e.s.Head(e.ctx, ref)
	wantNoErr(t, "Head", err)
	if h.Version != m.Version || h.Location != m.Location {
		t.Errorf("Head: version %q at %q, want %q at %q", h.Version, h.Location, m.Version, m.Location)
	}
	wantOwner(t, "Head", h, owner)

	g, got, err := e.s.Get(e.ctx, ref, "")
	wantNoErr(t, "Get", err)
	if g.Version != m.Version || !sameData(got, data) {
		t.Errorf("Get: version %q, keys %v; want %q and the values written", g.Version, slices.Sorted(maps.Keys(got)), m.Version)
	}
	_, got, err = e.s.Get(e.ctx, ref, m.Version)
	wantNoErr(t, "Get of the current version", err)
	if !sameData(got, data) {
		t.Errorf("Get of the current version: not the values written")
	}

	// The values returned are the caller's: changing them changes nothing
	// in the store.
	got["user"][0] = 'X'
	got["other"] = []byte("x")
	e.wantData(t, ref, data)
}

func testCreateWhenPresent(t *testing.T, e *env) {
	ref, owner := e.ref("present"), e.account("robot-main")
	data := e.values("token")
	e.create(t, ref, data, owner)
	_, err := e.s.Create(e.ctx, ref, e.values("token"), owner)
	wantErr(t, "Create of a secret meshi made", err, secrets.OpCreate, secrets.ErrExists)
	e.wantData(t, ref, data)

	theirs := e.ref("present-theirs")
	theirData := e.values("token")
	e.put(t, theirs, theirData)
	_, err = e.s.Create(e.ctx, theirs, e.values("token"), owner)
	wantErr(t, "Create of a secret people wrote", err, secrets.OpCreate, secrets.ErrExists)
	m, got := e.get(t, theirs)
	if !sameData(got, theirData) || m.Owner != nil {
		t.Errorf("a secret people wrote changed after Create: owner %+v", m.Owner)
	}
}

func testReadIfChanged(t *testing.T, e *env) {
	ref, owner := e.ref("if-changed"), e.account("robot-main")
	data := e.values("token")
	e.create(t, ref, data, owner)
	for _, r := range []struct {
		name string
		r    secrets.Reader
	}{{"the store's own", e.s}, {"head and get", headAndGet{e.s}}} {
		m, got, err := secrets.ReadIfChanged(e.ctx, r.r, ref, "")
		wantNoErr(t, r.name+": ReadIfChanged with no version known", err)
		if !sameData(got, data) || m.Version == "" {
			t.Errorf("%s: ReadIfChanged with no version known: version %q, not the values written", r.name, m.Version)
		}
		m2, got, err := secrets.ReadIfChanged(e.ctx, r.r, ref, m.Version)
		wantNoErr(t, r.name+": ReadIfChanged of the current version", err)
		if got != nil || m2.Version != m.Version {
			t.Errorf("%s: ReadIfChanged of the current version: version %q and values %v, want %q and none", r.name, m2.Version, got != nil, m.Version)
		}
		data = e.values("token", "url")
		m3, err := e.s.Update(e.ctx, ref, data, owner, m.Version)
		wantNoErr(t, "Update", err)
		m4, got, err := secrets.ReadIfChanged(e.ctx, r.r, ref, m.Version)
		wantNoErr(t, r.name+": ReadIfChanged after an update", err)
		if !sameData(got, data) || m4.Version != m3.Version {
			t.Errorf("%s: ReadIfChanged after an update: version %q, want %q with the new values", r.name, m4.Version, m3.Version)
		}
	}
	_, _, err := secrets.ReadIfChanged(e.ctx, e.s, e.ref("if-changed-missing"), "1")
	wantErr(t, "ReadIfChanged of a missing secret", err, secrets.OpGet, secrets.ErrNotFound)
	_, _, err = secrets.ReadIfChanged(e.ctx, headAndGet{e.s}, e.ref("if-changed-missing"), "1")
	wantErr(t, "ReadIfChanged (head and get) of a missing secret", err, secrets.OpHead, secrets.ErrNotFound)
}

func testKeys(t *testing.T, e *env) {
	ref := e.ref("keys")
	e.create(t, ref, e.values("user", "password", "url"), e.account("robot-main"))
	m, keys, err := e.s.Keys(e.ctx, ref)
	wantNoErr(t, "Keys", err)
	if want := []string{"password", "url", "user"}; !slices.Equal(keys, want) {
		t.Errorf("Keys: %v, want %v", keys, want)
	}
	if m.Version == "" {
		t.Errorf("Keys: Meta has no version")
	}
	theirs := e.ref("keys-theirs")
	e.put(t, theirs, e.values("ssh-privatekey"))
	_, keys, err = e.s.Keys(e.ctx, theirs)
	wantNoErr(t, "Keys of a secret people wrote", err)
	if !slices.Equal(keys, []string{"ssh-privatekey"}) {
		t.Errorf("Keys of a secret people wrote: %v", keys)
	}
}

func testUpdate(t *testing.T, e *env) {
	ref, owner := e.ref("update"), e.account("robot-main")
	m1 := e.create(t, ref, e.values("user", "password"), owner)
	data := e.values("token")
	m2, err := e.s.Update(e.ctx, ref, data, owner, m1.Version)
	wantNoErr(t, "Update with the current version", err)
	if m2.Version == "" || m2.Version == m1.Version {
		t.Errorf("Update: version %q after %q; want a new one", m2.Version, m1.Version)
	}
	wantOwner(t, "Update", m2, owner)
	e.wantData(t, ref, data)

	data = e.values("token", "url")
	m3, err := e.s.Update(e.ctx, ref, data, owner, "")
	wantNoErr(t, "Update without a version", err)
	if m3.Version == m2.Version {
		t.Errorf("Update without a version: the version stayed %q", m3.Version)
	}
	e.wantData(t, ref, data)
}

func testUpdateNotManaged(t *testing.T, e *env) {
	owner := e.account("robot-main")
	theirs := e.ref("not-managed")
	theirData := e.values("token")
	e.put(t, theirs, theirData)
	_, err := e.s.Update(e.ctx, theirs, e.values("token"), owner, "")
	wantErr(t, "Update of a secret people wrote", err, secrets.OpUpdate, secrets.ErrNotManaged)
	e.wantData(t, theirs, theirData)

	ref := e.ref("other-owner")
	data := e.values("token")
	m := e.create(t, ref, data, owner)
	_, err = e.s.Update(e.ctx, ref, e.values("token"), e.account("robot-other"), m.Version)
	wantErr(t, "Update of another account's secret", err, secrets.OpUpdate, secrets.ErrNotManaged)
	e.wantData(t, ref, data)
}

func testUpdateMissing(t *testing.T, e *env) {
	_, err := e.s.Update(e.ctx, e.ref("missing"), e.values("token"), e.account("robot-main"), "")
	wantErr(t, "Update of a missing secret", err, secrets.OpUpdate, secrets.ErrNotFound)
	_, err = e.s.Update(e.ctx, e.ref("missing"), e.values("token"), e.account("robot-main"), "7")
	wantErr(t, "Update of a missing secret with a version", err, secrets.OpUpdate, secrets.ErrNotFound)
}

func testConcurrentUpdates(t *testing.T, e *env) {
	ref, owner := e.ref("concurrent"), e.account("robot-main")
	m := e.create(t, ref, e.values("token"), owner)
	const n = 8
	errs := make([]error, n)
	datas := make([]map[string][]byte, n)
	for i := range datas {
		datas[i] = e.values("token")
	}
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			_, errs[i] = e.s.Update(e.ctx, ref, datas[i], owner, m.Version)
		})
	}
	wg.Wait()
	won := -1
	for i, err := range errs {
		switch {
		case err == nil && won >= 0:
			t.Errorf("updates %d and %d both went through with version %s", won, i, m.Version)
		case err == nil:
			won = i
		default:
			wantErr(t, fmt.Sprintf("update %d", i), err, secrets.OpUpdate, secrets.ErrConflict)
		}
	}
	if won < 0 {
		t.Fatalf("no update went through")
	}
	e.wantData(t, ref, datas[won])
	_, err := e.s.Update(e.ctx, ref, e.values("token"), owner, m.Version)
	wantErr(t, "Update with the old version", err, secrets.OpUpdate, secrets.ErrConflict)
	e.wantData(t, ref, datas[won])
}

func testStaleVersion(t *testing.T, e *env) {
	ref, owner := e.ref("stale"), e.account("robot-main")
	old := e.values("token")
	m1 := e.create(t, ref, old, owner)
	data := e.values("token")
	m2, err := e.s.Update(e.ctx, ref, data, owner, m1.Version)
	wantNoErr(t, "Update", err)
	m, got, err := e.s.Get(e.ctx, ref, m1.Version)
	if e.KeepsVersions {
		wantNoErr(t, "Get of the older version", err)
		if !sameData(got, old) || m.Version != m1.Version {
			t.Errorf("Get of the older version: version %q, want %q with its values", m.Version, m1.Version)
		}
	} else {
		wantErr(t, "Get of the older version", err, secrets.OpGet, secrets.ErrConflict)
		if got != nil {
			t.Errorf("Get of the older version returned values with its error")
		}
	}
	m, got, err = e.s.Get(e.ctx, ref, m2.Version)
	wantNoErr(t, "Get of the current version", err)
	if !sameData(got, data) || m.Version != m2.Version {
		t.Errorf("Get of the current version: version %q, want %q with its values", m.Version, m2.Version)
	}
}

func testDestroy(t *testing.T, e *env) {
	ref, owner := e.ref("destroy"), e.account("robot-main")
	e.create(t, ref, e.values("token"), owner)
	wantNoErr(t, "Destroy", e.s.Destroy(e.ctx, ref, owner))
	_, err := e.s.Head(e.ctx, ref)
	wantErr(t, "Head after Destroy", err, secrets.OpHead, secrets.ErrNotFound)
	wantNoErr(t, "Destroy of a secret that is gone", e.s.Destroy(e.ctx, ref, owner))

	theirs := e.ref("destroy-theirs")
	theirData := e.values("token")
	e.put(t, theirs, theirData)
	wantErr(t, "Destroy of a secret people wrote", e.s.Destroy(e.ctx, theirs, owner), secrets.OpDestroy, secrets.ErrNotManaged)
	e.wantData(t, theirs, theirData)

	other := e.ref("destroy-other")
	data := e.values("token")
	e.create(t, other, data, owner)
	wantErr(t, "Destroy of another account's secret", e.s.Destroy(e.ctx, other, e.account("robot-other")), secrets.OpDestroy, secrets.ErrNotManaged)
	e.wantData(t, other, data)
}

func testDelete(t *testing.T, e *env) {
	ref, owner := e.ref("delete"), e.account("robot-main")
	m1 := e.create(t, ref, e.values("token"), owner)
	data := e.values("token")
	m2, err := e.s.Update(e.ctx, ref, data, owner, m1.Version)
	wantNoErr(t, "Update", err)
	wantErr(t, "Delete with a stale version", e.s.Delete(e.ctx, ref, owner, m1.Version), secrets.OpDelete, secrets.ErrConflict)
	e.wantData(t, ref, data)
	wantErr(t, "Delete without a version", e.s.Delete(e.ctx, ref, owner, ""), secrets.OpDelete, secrets.ErrInvalid)
	e.wantData(t, ref, data)
	wantErr(t, "Delete by another account", e.s.Delete(e.ctx, ref, e.account("robot-other"), m2.Version), secrets.OpDelete, secrets.ErrNotManaged)
	e.wantData(t, ref, data)
	wantNoErr(t, "Delete with the current version", e.s.Delete(e.ctx, ref, owner, m2.Version))
	_, err = e.s.Head(e.ctx, ref)
	wantErr(t, "Head after Delete", err, secrets.OpHead, secrets.ErrNotFound)
	wantErr(t, "Delete of a secret that is gone", e.s.Delete(e.ctx, ref, owner, m2.Version), secrets.OpDelete, secrets.ErrNotFound)

	theirs := e.ref("delete-theirs")
	theirData := e.values("token")
	e.put(t, theirs, theirData)
	tm, _ := e.get(t, theirs)
	wantErr(t, "Delete of a secret people wrote", e.s.Delete(e.ctx, theirs, owner, tm.Version), secrets.OpDelete, secrets.ErrNotManaged)
	e.wantData(t, theirs, theirData)
}

// testConcurrentDeletes is how one replica alone consumes a one-time
// secret: of several Deletes with the version read, one goes through.
func testConcurrentDeletes(t *testing.T, e *env) {
	ref := secrets.SystemManagedRef(e.Backend, secrets.ItemBootstrap)
	m := e.create(t, ref, e.values("password"), secrets.AuthOwner)
	const n = 8
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { errs[i] = e.s.Delete(e.ctx, ref, secrets.AuthOwner, m.Version) })
	}
	wg.Wait()
	won := 0
	for i, err := range errs {
		if err == nil {
			won++
			continue
		}
		if !errors.Is(err, secrets.ErrNotFound) && !errors.Is(err, secrets.ErrConflict) {
			t.Errorf("delete %d: %v, want ErrNotFound or ErrConflict", i, err)
		}
	}
	if won != 1 {
		t.Errorf("%d deletes went through, want 1", won)
	}
}

func testBind(t *testing.T, e *env) {
	ref := e.ref("bind")
	// The secret of an account that was made again, for example from a
	// backup, still names the old one. Where a secret goes with its owner
	// there is none such, only one from before the account.
	before, after := e.accountWithoutUID("robot-main"), e.account("robot-main")
	if e.MakeOwner == nil {
		before.UID = e.madeUpUID(99)
	}
	e.create(t, ref, e.values("token"), before)
	wantNoErr(t, "Bind to the owner's new UID", e.s.Bind(e.ctx, ref, after))
	m, err := e.s.Head(e.ctx, ref)
	wantNoErr(t, "Head", err)
	wantOwner(t, "Head after Bind", m, after)
	data := e.values("token")
	_, err = e.s.Update(e.ctx, ref, data, after, m.Version)
	wantNoErr(t, "Update by the bound owner", err)
	e.wantData(t, ref, data)
	wantNoErr(t, "Bind to the same UID again", e.s.Bind(e.ctx, ref, after))

	// A secret written before its owner existed gets the UID.
	early := e.ref("bind-early")
	e.create(t, early, e.values("token"), e.accountWithoutUID("robot-early"))
	wantNoErr(t, "Bind of a secret written without a UID", e.s.Bind(e.ctx, early, e.account("robot-early")))
	m, err = e.s.Head(e.ctx, early)
	wantNoErr(t, "Head", err)
	wantOwner(t, "Head after Bind", m, e.account("robot-early"))

	wantErr(t, "Bind without a UID", e.s.Bind(e.ctx, ref, e.accountWithoutUID("robot-main")), secrets.OpBind, secrets.ErrInvalid)
	wantErr(t, "Bind to another account", e.s.Bind(e.ctx, ref, e.account("robot-other")), secrets.OpBind, secrets.ErrNotManaged)
	theirs := e.ref("bind-theirs")
	e.put(t, theirs, e.values("token"))
	wantErr(t, "Bind of a secret people wrote", e.s.Bind(e.ctx, theirs, after), secrets.OpBind, secrets.ErrNotManaged)
	m, _ = e.get(t, theirs)
	if m.Owner != nil {
		t.Errorf("a secret people wrote has owner %+v after Bind", m.Owner)
	}
	wantErr(t, "Bind of a missing secret", e.s.Bind(e.ctx, e.ref("bind-missing"), after), secrets.OpBind, secrets.ErrNotFound)
}

func testNotFound(t *testing.T, e *env) {
	ref, owner := e.ref("nowhere"), e.account("robot-main")
	_, err := e.s.Head(e.ctx, ref)
	wantErr(t, "Head", err, secrets.OpHead, secrets.ErrNotFound)
	_, data, err := e.s.Get(e.ctx, ref, "")
	wantErr(t, "Get", err, secrets.OpGet, secrets.ErrNotFound)
	if data != nil {
		t.Errorf("Get of a missing secret returned values")
	}
	_, keys, err := e.s.Keys(e.ctx, ref)
	wantErr(t, "Keys", err, secrets.OpKeys, secrets.ErrNotFound)
	if keys != nil {
		t.Errorf("Keys of a missing secret returned keys")
	}
	wantErr(t, "Delete", e.s.Delete(e.ctx, ref, owner, "1"), secrets.OpDelete, secrets.ErrNotFound)
	wantNoErr(t, "Destroy", e.s.Destroy(e.ctx, ref, owner))
	for _, sys := range []secrets.Ref{secrets.SystemManagedRef(e.Backend, secrets.ItemKeyring), secrets.SystemRef(e.Backend, "meshi-idp-nowhere")} {
		_, _, err := e.s.Get(e.ctx, sys, "")
		wantErr(t, "Get of "+sys.Name, err, secrets.OpGet, secrets.ErrNotFound)
	}
}

func testDeleted(t *testing.T, e *env) {
	if e.SoftDelete == nil {
		t.Skip("the backend keeps no deleted versions")
	}
	ref := e.ref("deleted")
	e.create(t, ref, e.values("token"), e.account("robot-main"))
	e.SoftDelete(t, ref)
	m, data, err := e.s.Get(e.ctx, ref, "")
	wantErr(t, "Get of a deleted version", err, secrets.OpGet, secrets.ErrDeleted)
	if data != nil {
		t.Errorf("Get of a deleted version returned values")
	}
	if !m.Deleted && err == nil {
		t.Errorf("Get of a deleted version: Meta does not say deleted")
	}
	_, _, err = e.s.Keys(e.ctx, ref)
	wantErr(t, "Keys of a deleted version", err, secrets.OpKeys, secrets.ErrDeleted)
	m, err = e.s.Head(e.ctx, ref)
	if !m.Deleted && !errors.Is(err, secrets.ErrDeleted) {
		t.Errorf("Head of a deleted version: %+v, %v; want Deleted or ErrDeleted", m, err)
	}
}

func testInvalid(t *testing.T, e *env) {
	owner := e.account("robot-main")
	refs := []secrets.Ref{
		e.ref(""), e.ref("."), e.ref(".."), e.ref("/x"), e.ref("x//y"), e.ref("x/../y"),
		{Backend: e.Backend, Name: "no-namespace"},
		{Backend: e.Backend, Namespace: e.Namespace, Name: "item-without-system", Item: secrets.ItemKeyring},
		{Backend: e.Backend, Namespace: e.Namespace, Name: "system-with-namespace", System: true},
		{Backend: e.Backend, Name: "meshi-not-the-keyring", System: true, Item: secrets.ItemKeyring},
	}
	for _, ref := range refs {
		what := fmt.Sprintf("%+v", ref)
		data := e.values("token")
		_, err := e.s.Head(e.ctx, ref)
		wantErr(t, "Head "+what, err, secrets.OpHead, secrets.ErrInvalid)
		_, _, err = e.s.Get(e.ctx, ref, "")
		wantErr(t, "Get "+what, err, secrets.OpGet, secrets.ErrInvalid)
		_, _, err = e.s.Keys(e.ctx, ref)
		wantErr(t, "Keys "+what, err, secrets.OpKeys, secrets.ErrInvalid)
		_, err = e.s.Create(e.ctx, ref, data, owner)
		wantErr(t, "Create "+what, err, secrets.OpCreate, secrets.ErrInvalid)
		_, err = e.s.Update(e.ctx, ref, data, owner, "")
		wantErr(t, "Update "+what, err, secrets.OpUpdate, secrets.ErrInvalid)
		wantErr(t, "Bind "+what, e.s.Bind(e.ctx, ref, owner), secrets.OpBind, secrets.ErrInvalid)
		wantErr(t, "Destroy "+what, e.s.Destroy(e.ctx, ref, owner), secrets.OpDestroy, secrets.ErrInvalid)
		wantErr(t, "Delete "+what, e.s.Delete(e.ctx, ref, owner, "1"), secrets.OpDelete, secrets.ErrInvalid)
	}

	ref := e.ref("bad-data")
	for _, key := range []string{"", "a/b", "..", "a b"} {
		data := e.values("token")
		data[key] = data["token"]
		_, err := e.s.Create(e.ctx, ref, data, owner)
		wantErr(t, fmt.Sprintf("Create with key %q", key), err, secrets.OpCreate, secrets.ErrInvalid)
	}
	m := e.create(t, ref, e.values("token"), owner)
	data := e.values("token")
	data["a/b"] = data["token"]
	_, err := e.s.Update(e.ctx, ref, data, owner, m.Version)
	wantErr(t, "Update with key a/b", err, secrets.OpUpdate, secrets.ErrInvalid)

	_, err = e.s.Create(e.ctx, e.ref("no-owner"), e.values("token"), secrets.Owner{})
	wantErr(t, "Create without an owner", err, secrets.OpCreate, secrets.ErrInvalid)

	other := secrets.Ref{Backend: "nonesuch", Namespace: e.Namespace, Name: "x"}
	_, _, err = e.s.Get(e.ctx, other, "")
	wantErr(t, "Get of another backend's secret", err, secrets.OpGet, secrets.ErrNotConfigured)
	_, err = e.s.Create(e.ctx, other, e.values("token"), owner)
	wantErr(t, "Create of another backend's secret", err, secrets.OpCreate, secrets.ErrNotConfigured)
}

func testSystemItems(t *testing.T, e *env) {
	keyring := secrets.SystemManagedRef(e.Backend, secrets.ItemKeyring)
	data := e.values("keys")
	m := e.create(t, keyring, data, secrets.AuthOwner)
	wantOwner(t, "Create of the keyring", m, secrets.AuthOwner)
	g, got := e.get(t, keyring)
	if !sameData(got, data) || g.Version != m.Version {
		t.Errorf("Get of the keyring: version %q, want %q with the values written", g.Version, m.Version)
	}
	wantOwner(t, "Get of the keyring", g, secrets.AuthOwner)
	_, err := e.s.Create(e.ctx, keyring, e.values("keys"), secrets.AuthOwner)
	wantErr(t, "Create of the keyring again", err, secrets.OpCreate, secrets.ErrExists)
	data = e.values("keys")
	m2, err := e.s.Update(e.ctx, keyring, data, secrets.AuthOwner, m.Version)
	wantNoErr(t, "Update of the keyring", err)
	e.wantData(t, keyring, data)

	alice := e.user("alice")
	userRef := secrets.SystemManagedRef(e.Backend, secrets.UserItem(alice.UID))
	um := e.create(t, userRef, e.values("password", "totp"), alice)
	wantOwner(t, "Create of a user's credentials", um, alice)
	h, err := e.s.Head(e.ctx, userRef)
	wantNoErr(t, "Head of a user's credentials", err)
	wantOwner(t, "Head of a user's credentials", h, alice)

	// One owner's item is not another's.
	_, err = e.s.Update(e.ctx, userRef, e.values("password"), e.user("bob"), "")
	wantErr(t, "Update of alice's credentials as bob", err, secrets.OpUpdate, secrets.ErrNotManaged)
	_, err = e.s.Update(e.ctx, userRef, e.values("password"), secrets.AuthOwner, "")
	wantErr(t, "Update of alice's credentials as System", err, secrets.OpUpdate, secrets.ErrNotManaged)
	_, err = e.s.Update(e.ctx, keyring, e.values("keys"), alice, "")
	wantErr(t, "Update of the keyring as alice", err, secrets.OpUpdate, secrets.ErrNotManaged)
	e.wantData(t, keyring, data)

	// An account's ref is never a system item, even with the same name.
	_, _, err = e.s.Get(e.ctx, e.ref(keyring.Name), "")
	if err == nil {
		t.Errorf("an account's ref named %s read the keyring", keyring.Name)
	}

	wantNoErr(t, "Destroy of a user's credentials", e.s.Destroy(e.ctx, userRef, alice))
	wantNoErr(t, "Delete of the keyring", e.s.Delete(e.ctx, keyring, secrets.AuthOwner, m2.Version))
	_, err = e.s.Head(e.ctx, keyring)
	wantErr(t, "Head of the deleted keyring", err, secrets.OpHead, secrets.ErrNotFound)
}

// testSystemItemNotWritten: a secret of a system item's name that meshi
// did not write (made in advance by someone else) is neither read nor
// written, also after Create met it.
func testSystemItemNotWritten(t *testing.T, e *env) {
	ref := secrets.SystemManagedRef(e.Backend, secrets.ItemBootstrap)
	theirs := secrets.SystemRef(e.Backend, ref.Name)
	data := e.values("password")
	e.put(t, theirs, data)

	_, err := e.s.Head(e.ctx, ref)
	wantErr(t, "Head", err, secrets.OpHead, secrets.ErrForbidden)
	_, got, err := e.s.Get(e.ctx, ref, "")
	wantErr(t, "Get", err, secrets.OpGet, secrets.ErrForbidden)
	if got != nil {
		t.Errorf("Get returned the values of a Secret meshi did not write")
	}
	_, _, err = e.s.Keys(e.ctx, ref)
	wantErr(t, "Keys", err, secrets.OpKeys, secrets.ErrForbidden)
	_, got, err = secrets.ReadIfChanged(e.ctx, e.s, ref, "")
	wantErr(t, "ReadIfChanged", err, secrets.OpGet, secrets.ErrForbidden)
	if got != nil {
		t.Errorf("ReadIfChanged returned the values of a Secret meshi did not write")
	}

	_, err = e.s.Create(e.ctx, ref, e.values("password"), secrets.AuthOwner)
	wantErr(t, "Create", err, secrets.OpCreate, secrets.ErrExists)
	_, _, err = e.s.Get(e.ctx, ref, "")
	wantErr(t, "Get after Create met it", err, secrets.OpGet, secrets.ErrForbidden)

	tm, _ := e.get(t, theirs)
	_, err = e.s.Update(e.ctx, ref, e.values("password"), secrets.AuthOwner, "")
	wantErr(t, "Update", err, secrets.OpUpdate, secrets.ErrNotManaged)
	wantErr(t, "Delete", e.s.Delete(e.ctx, ref, secrets.AuthOwner, tm.Version), secrets.OpDelete, secrets.ErrNotManaged)
	wantErr(t, "Destroy", e.s.Destroy(e.ctx, ref, secrets.AuthOwner), secrets.OpDestroy, secrets.ErrNotManaged)
	wantErr(t, "Bind", e.s.Bind(e.ctx, ref, e.user("alice")), secrets.OpBind, secrets.ErrNotManaged)
	m, got := e.get(t, theirs)
	if !sameData(got, data) || m.Version != tm.Version {
		t.Errorf("the Secret meshi did not write changed")
	}
}

// testSystemRef: secrets people write for meshi (SystemRef) are read,
// never written, and a SystemRef cannot name a secret meshi manages.
func testSystemRef(t *testing.T, e *env) {
	ref := secrets.SystemRef(e.Backend, "meshi-idp-corp")
	data := e.values("client-secret")
	e.put(t, ref, data)
	m, got := e.get(t, ref)
	if !sameData(got, data) {
		t.Errorf("Get of a secret people wrote: not the values written")
	}
	if m.Owner != nil {
		t.Errorf("Get of a secret people wrote: owner %+v", m.Owner)
	}
	_, keys, err := e.s.Keys(e.ctx, ref)
	wantNoErr(t, "Keys", err)
	if !slices.Equal(keys, []string{"client-secret"}) {
		t.Errorf("Keys: %v", keys)
	}
	m2, got, err := secrets.ReadIfChanged(e.ctx, e.s, ref, m.Version)
	wantNoErr(t, "ReadIfChanged", err)
	if got != nil || m2.Version != m.Version {
		t.Errorf("ReadIfChanged of the current version returned values")
	}

	_, err = e.s.Create(e.ctx, secrets.SystemRef(e.Backend, "meshi-idp-new"), e.values("client-secret"), secrets.AuthOwner)
	wantErr(t, "Create", err, secrets.OpCreate, secrets.ErrInvalid)
	_, err = e.s.Update(e.ctx, ref, e.values("client-secret"), secrets.AuthOwner, "")
	wantErr(t, "Update", err, secrets.OpUpdate, secrets.ErrNotManaged)
	wantErr(t, "Delete", e.s.Delete(e.ctx, ref, secrets.AuthOwner, m.Version), secrets.OpDelete, secrets.ErrNotManaged)
	wantErr(t, "Destroy", e.s.Destroy(e.ctx, ref, secrets.AuthOwner), secrets.OpDestroy, secrets.ErrNotManaged)
	wantErr(t, "Bind", e.s.Bind(e.ctx, ref, e.user("alice")), secrets.OpBind, secrets.ErrNotManaged)
	e.wantData(t, ref, data)

	// A SystemRef to the keyring's name is refused.
	keyring := secrets.SystemManagedRef(e.Backend, secrets.ItemKeyring)
	e.create(t, keyring, e.values("keys"), secrets.AuthOwner)
	_, got, err = e.s.Get(e.ctx, secrets.SystemRef(e.Backend, keyring.Name), "")
	wantErr(t, "Get of the keyring through a SystemRef", err, secrets.OpGet, secrets.ErrForbidden)
	if got != nil {
		t.Errorf("a SystemRef read the keyring's values")
	}
	_, err = e.s.Head(e.ctx, secrets.SystemRef(e.Backend, keyring.Name))
	wantErr(t, "Head of the keyring through a SystemRef", err, secrets.OpHead, secrets.ErrForbidden)
}

func testFailing(t *testing.T, e *env, cause error) {
	if e.Fail == nil {
		t.Skip("the harness cannot make the store fail")
	}
	owner := e.account("robot-main")
	ref := e.ref("failing")
	e.create(t, ref, e.values("token"), owner)
	theirs := secrets.SystemRef(e.Backend, "meshi-idp-failing")
	e.put(t, theirs, e.values("client-secret"))

	f := &watched{Store: e.Fail(t, cause), leaks: e.s.leaks}
	keyring := secrets.SystemManagedRef(e.Backend, secrets.ItemKeyring)
	for _, r := range []secrets.Ref{ref, theirs, keyring} {
		what := r.Name
		_, err := f.Head(e.ctx, r)
		wantErr(t, "Head "+what, err, secrets.OpHead, cause)
		_, data, err := f.Get(e.ctx, r, "")
		wantErr(t, "Get "+what, err, secrets.OpGet, cause)
		if data != nil {
			t.Errorf("Get %s returned values with its error", what)
		}
		_, data, err = secrets.ReadIfChanged(e.ctx, f, r, "")
		if !errors.Is(err, cause) || data != nil {
			t.Errorf("ReadIfChanged %s: %v, want %v and no values", what, err, cause)
		}
		_, _, err = f.Keys(e.ctx, r)
		wantErr(t, "Keys "+what, err, secrets.OpKeys, cause)
	}
	_, err := f.Create(e.ctx, keyring, e.values("keys"), secrets.AuthOwner)
	wantErr(t, "Create", err, secrets.OpCreate, cause)
	_, err = f.Update(e.ctx, ref, e.values("token"), owner, "")
	wantErr(t, "Update", err, secrets.OpUpdate, cause)
	wantErr(t, "Bind", f.Bind(e.ctx, ref, e.account("robot-main")), secrets.OpBind, cause)
	wantErr(t, "Destroy", f.Destroy(e.ctx, ref, owner), secrets.OpDestroy, cause)
	wantErr(t, "Delete", f.Delete(e.ctx, ref, owner, "1"), secrets.OpDelete, cause)

	var st *secrets.BackendStatus
	for _, s := range f.Status() {
		if s.Backend == e.Backend {
			st = &s
		}
	}
	switch {
	case st == nil:
		t.Errorf("Status has no entry for %s", e.Backend)
	case errors.Is(cause, secrets.ErrUnavailable) && st.State != secrets.StateUnavailable:
		t.Errorf("Status after calls without an answer: %s, want %s", st.State, secrets.StateUnavailable)
	case errors.Is(cause, secrets.ErrUnavailable) && st.Message == "":
		t.Errorf("Status after calls without an answer says no reason")
	case errors.Is(cause, secrets.ErrForbidden) && st.State != secrets.StateAvailable:
		t.Errorf("Status after calls that were denied: %s, want %s: the backend answered", st.State, secrets.StateAvailable)
	}
}

// testNoValueInErrors drives values through the ways a write fails; the
// search after every case finds them if an error repeats one.
func testNoValueInErrors(t *testing.T, e *env) {
	owner := e.account("robot-main")
	ref := e.ref("leak")
	m := e.create(t, ref, e.values("token", "password"), owner)
	_, err := e.s.Create(e.ctx, ref, e.values("token"), owner)
	wantErr(t, "Create when present", err, secrets.OpCreate, secrets.ErrExists)
	_, err = e.s.Update(e.ctx, ref, e.values("token"), owner, m.Version+"0")
	wantErr(t, "Update with a wrong version", err, secrets.OpUpdate, secrets.ErrConflict)
	_, err = e.s.Update(e.ctx, ref, e.values("token"), e.account("robot-other"), "")
	wantErr(t, "Update by another account", err, secrets.OpUpdate, secrets.ErrNotManaged)
	data := e.values("token")
	data["bad/key"] = data["token"]
	_, err = e.s.Update(e.ctx, ref, data, owner, "")
	wantErr(t, "Update with a bad key", err, secrets.OpUpdate, secrets.ErrInvalid)
	_, err = e.s.Create(e.ctx, e.ref(".."), e.values("token"), owner)
	wantErr(t, "Create with a bad name", err, secrets.OpCreate, secrets.ErrInvalid)

	theirs := e.ref("leak-theirs")
	e.put(t, theirs, e.values("token"))
	_, err = e.s.Update(e.ctx, theirs, e.values("token"), owner, "")
	wantErr(t, "Update of a secret people wrote", err, secrets.OpUpdate, secrets.ErrNotManaged)

	squatted := secrets.SystemManagedRef(e.Backend, secrets.ItemBootstrap)
	e.put(t, secrets.SystemRef(e.Backend, squatted.Name), e.values("password"))
	_, _, err = e.s.Get(e.ctx, squatted, "")
	wantErr(t, "Get of a system item meshi did not write", err, secrets.OpGet, secrets.ErrForbidden)
	_, err = e.s.Update(e.ctx, squatted, e.values("password"), secrets.AuthOwner, "")
	wantErr(t, "Update of a system item meshi did not write", err, secrets.OpUpdate, secrets.ErrNotManaged)

	if e.Fail != nil {
		f := &watched{Store: e.Fail(t, secrets.ErrUnavailable), leaks: e.s.leaks}
		_, err = f.Update(e.ctx, ref, e.values("token"), owner, "")
		wantErr(t, "Update without an answer", err, secrets.OpUpdate, secrets.ErrUnavailable)
		_, err = f.Create(e.ctx, e.ref("leak-new"), e.values("token"), owner)
		wantErr(t, "Create without an answer", err, secrets.OpCreate, secrets.ErrUnavailable)
	}
}

func testStatus(t *testing.T, e *env) {
	var found bool
	for _, s := range e.s.Status() {
		if s.Backend != e.Backend {
			continue
		}
		found = true
		if s.State != secrets.StateAvailable {
			t.Errorf("Status of a store that answers: %s (%s), want %s", s.State, s.Message, secrets.StateAvailable)
		}
	}
	if !found {
		t.Errorf("Status has no entry for %s", e.Backend)
	}
}

// headAndGet hides a store's ReadIfChanged, so that secrets.ReadIfChanged
// takes its Head and Get path.
type headAndGet struct{ r secrets.Reader }

func (h headAndGet) Head(ctx context.Context, ref secrets.Ref) (secrets.Meta, error) {
	return h.r.Head(ctx, ref)
}

func (h headAndGet) Get(ctx context.Context, ref secrets.Ref, version string) (secrets.Meta, map[string][]byte, error) {
	return h.r.Get(ctx, ref, version)
}

func (h headAndGet) Keys(ctx context.Context, ref secrets.Ref) (secrets.Meta, []string, error) {
	return h.r.Keys(ctx, ref)
}

// leaks holds the values written and everything returned but values.
type leaks struct {
	mu       sync.Mutex
	values   []string
	returned []string
}

func (l *leaks) value(v string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.values = append(l.values, v)
}

func (l *leaks) add(what, s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.returned = append(l.returned, what+": "+s)
}

// hit names the first returned text that holds a value, or "".
func (l *leaks) hit() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.returned {
		for _, v := range l.values {
			if strings.Contains(r, v) {
				what, _, _ := strings.Cut(r, ":")
				return what
			}
		}
	}
	return ""
}

// watched is a Store that keeps everything it returns but values for the
// search of leaks.
type watched struct {
	secrets.Store
	leaks *leaks
}

func (w *watched) note(op string, m secrets.Meta, err error) {
	w.leaks.add(op+" meta", fmt.Sprintf("%+v %+v", m, m.Owner))
	if err != nil {
		w.leaks.add(op+" error", fmt.Sprintf("%v %+v %#v", err, err, err))
	}
}

func (w *watched) Head(ctx context.Context, ref secrets.Ref) (secrets.Meta, error) {
	m, err := w.Store.Head(ctx, ref)
	w.note(secrets.OpHead, m, err)
	return m, err
}

func (w *watched) Get(ctx context.Context, ref secrets.Ref, version string) (secrets.Meta, map[string][]byte, error) {
	m, data, err := w.Store.Get(ctx, ref, version)
	w.note(secrets.OpGet, m, err)
	return m, data, err
}

func (w *watched) ReadIfChanged(ctx context.Context, ref secrets.Ref, known string) (secrets.Meta, map[string][]byte, error) {
	m, data, err := secrets.ReadIfChanged(ctx, w.Store, ref, known)
	w.note("read if changed", m, err)
	return m, data, err
}

func (w *watched) Keys(ctx context.Context, ref secrets.Ref) (secrets.Meta, []string, error) {
	m, keys, err := w.Store.Keys(ctx, ref)
	w.note(secrets.OpKeys, m, err)
	return m, keys, err
}

func (w *watched) Create(ctx context.Context, ref secrets.Ref, data map[string][]byte, owner secrets.Owner) (secrets.Meta, error) {
	m, err := w.Store.Create(ctx, ref, data, owner)
	w.note(secrets.OpCreate, m, err)
	return m, err
}

func (w *watched) Update(ctx context.Context, ref secrets.Ref, data map[string][]byte, owner secrets.Owner, ifVersion string) (secrets.Meta, error) {
	m, err := w.Store.Update(ctx, ref, data, owner, ifVersion)
	w.note(secrets.OpUpdate, m, err)
	return m, err
}

func (w *watched) Bind(ctx context.Context, ref secrets.Ref, owner secrets.Owner) error {
	err := w.Store.Bind(ctx, ref, owner)
	w.note(secrets.OpBind, secrets.Meta{}, err)
	return err
}

func (w *watched) Destroy(ctx context.Context, ref secrets.Ref, owner secrets.Owner) error {
	err := w.Store.Destroy(ctx, ref, owner)
	w.note(secrets.OpDestroy, secrets.Meta{}, err)
	return err
}

func (w *watched) Delete(ctx context.Context, ref secrets.Ref, owner secrets.Owner, ifVersion string) error {
	err := w.Store.Delete(ctx, ref, owner, ifVersion)
	w.note(secrets.OpDelete, secrets.Meta{}, err)
	return err
}

func (w *watched) Status() []secrets.BackendStatus {
	st := w.Store.Status()
	w.leaks.add("status", fmt.Sprintf("%+v", st))
	return st
}

var (
	_ secrets.Store        = (*watched)(nil)
	_ secrets.ChangeReader = (*watched)(nil)
)
