// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"cmp"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

const hostKind = "meshihosts.infrastructure.cluster.x-k8s.io"

// member is an object of a family.
type member struct {
	kind, name string
	uid        types.UID
	rev        int64
	owners     []string // their names
	finalizer  bool
	deleted    bool // and still there, because of its finalizer
}

// family are objects that own each other. It says what a database has to hold
// after a deletion, by going from one object to the next.
type family struct {
	rev     int64
	members map[string]*member
	removed []string // the tombstones, by their revisions
}

func (f *family) next() int64 {
	f.rev++
	return f.rev
}

func (f *family) delete(m *member) {
	switch {
	case !m.finalizer:
		f.remove(m)
	case !m.deleted:
		m.deleted, m.rev = true, f.next()
	}
}

func (f *family) remove(m *member) {
	delete(f.members, m.name)
	f.removed = append(f.removed, fmt.Sprintf("%d %s %s", f.next(), m.kind, m.name))
	dependents := slices.DeleteFunc(slices.Collect(maps.Values(f.members)), func(d *member) bool { return !slices.Contains(d.owners, m.name) })
	slices.SortFunc(dependents, func(a, b *member) int {
		return cmp.Or(strings.Compare(a.kind, b.kind), strings.Compare(a.name, b.name))
	})
	for _, d := range dependents {
		if f.members[d.name] == nil {
			continue
		}
		others := slices.DeleteFunc(slices.Clone(d.owners), func(name string) bool { return name == m.name })
		if slices.ContainsFunc(others, func(name string) bool { return f.members[name] != nil }) {
			d.owners, d.rev = others, f.next()
		} else {
			f.delete(d)
		}
	}
}

func (f *family) String() string {
	var out []string
	for _, m := range f.members {
		out = append(out, fmt.Sprintf("%s %s, revision %d, owners %q, deleted %v", m.kind, m.name, m.rev, m.owners, m.deleted))
	}
	slices.Sort(out)
	return strings.Join(append(out, f.removed...), "\n")
}

// familyIn is what the database holds, in the words of family.
func familyIn(t *testing.T, s *Store, c client.Client) string {
	t.Helper()
	var hosts v1alpha1.MeshiHostList
	var secrets corev1.SecretList
	must(t, c.List(t.Context(), &hosts))
	must(t, c.List(t.Context(), &secrets))
	var out []string
	add := func(kind string, o metav1.Object) {
		var owners []string
		for _, ref := range o.GetOwnerReferences() {
			owners = append(owners, ref.Name)
		}
		out = append(out, fmt.Sprintf("%s %s, revision %s, owners %q, deleted %v", kind, o.GetName(), o.GetResourceVersion(), owners, o.GetDeletionTimestamp() != nil))
	}
	for i := range hosts.Items {
		add(hostKind, &hosts.Items[i])
	}
	for i := range secrets.Items {
		add("secrets", &secrets.Items[i])
	}
	slices.Sort(out)
	texts := func(query string) (lines []string) {
		t.Helper()
		rows, err := s.readers.QueryContext(t.Context(), query)
		must(t, err)
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var line string
			must(t, rows.Scan(&line))
			lines = append(lines, line)
		}
		must(t, rows.Err())
		return lines
	}
	if gone := texts(`SELECT w.name FROM owners w LEFT JOIN objects o ON o.kind = w.kind AND o.name = w.name WHERE o.name IS NULL`); len(gone) > 0 {
		t.Errorf("the table owners still has %q", gone)
	}
	return strings.Join(append(out, texts(`SELECT rev || ' ' || kind || ' ' || name FROM tombstones ORDER BY rev`)...), "\n")
}

// TestCascade: what a deletion does to all that depends on an object is the
// same as going from one to the next, down to the order of the revisions,
// whatever owns what: with several owners, finalizers, chains and circles.
func TestCascade(t *testing.T) {
	for seed := range uint64(5) {
		random := rand.New(rand.NewPCG(20261225, seed))
		s := openTest(t, testOptions(t))
		c := newClient(t, s)
		f := &family{members: map[string]*member{}}
		object := func(m *member) client.Object {
			if m.kind == "secrets" {
				return newSecret(m.name, planted)
			}
			return newHost(m.name)
		}
		stored := func(m *member) client.Object {
			o := object(m)
			must(t, c.Get(t.Context(), client.ObjectKeyFromObject(o), o))
			return o
		}
		own := func(o client.Object, m, owner *member) {
			ref := metav1.OwnerReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiHost", Name: owner.name, UID: owner.uid}
			if owner.kind == "secrets" {
				ref.APIVersion, ref.Kind = "v1", "Secret"
			}
			o.SetOwnerReferences(append(o.GetOwnerReferences(), ref))
			m.owners = append(m.owners, owner.name)
		}
		var err error
		f.rev, err = revision(t.Context(), s.readers)
		must(t, err)
		var all []*member
		for i := range 40 {
			m := &member{kind: []string{hostKind, "secrets"}[random.IntN(2)], name: fmt.Sprintf("m-%02d", random.IntN(50)*50+i), finalizer: random.IntN(6) == 0}
			o := object(m)
			if m.finalizer {
				o.SetFinalizers([]string{"meshi.zhurko.de/test"})
			}
			for _, at := range random.Perm(len(all))[:min(len(all), 1+random.IntN(3))] {
				own(o, m, all[at])
			}
			must(t, c.Create(t.Context(), o))
			m.uid, m.rev = o.GetUID(), f.next()
			f.members[m.name] = m
			all = append(all, m)
		}
		for range 6 { // owners that are younger than what they own, which makes circles
			m, owner := all[random.IntN(len(all))], all[random.IntN(len(all))]
			if m == owner || slices.Contains(m.owners, owner.name) {
				continue
			}
			o := stored(m)
			own(o, m, owner)
			must(t, c.Update(t.Context(), o))
			m.rev = f.next()
		}
		if got := familyIn(t, s, c); got != f.String() {
			t.Fatalf("seed %d: before a deletion the database holds\n%s\nand this test thinks\n%s", seed, got, f)
		}
		order := append(random.Perm(len(all)), random.Perm(len(all))...)
		if seed%2 == 0 { // the oldest first: more goes with each, and over more steps
			slices.Sort(order)
		}
		for _, at := range order {
			m := all[at]
			switch {
			case f.members[m.name] == nil:
				continue
			case m.deleted: // its finalizer goes, and it with that
				o := stored(m)
				o.SetFinalizers(nil)
				must(t, c.Update(t.Context(), o))
				f.remove(m)
			default:
				must(t, c.Delete(t.Context(), object(m)))
				f.delete(m)
			}
			if got := familyIn(t, s, c); got != f.String() {
				t.Fatalf("seed %d: after the deletion of %s the database holds\n%s\nwant\n%s", seed, m.name, got, f)
			}
		}
	}
}

// TestCascadePlan: a deletion looks for the owner that is gone and what it
// had, and does not go through the owners of the whole fleet. Every other write
// waits for it.
func TestCascadePlan(t *testing.T) {
	s := openTest(t, fileOptions(t))
	rows, err := s.readers.QueryContext(t.Context(), `EXPLAIN QUERY PLAN `+belowOwner, "")
	must(t, err)
	defer func() { must(t, rows.Close()) }()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var step string
		must(t, rows.Scan(&id, &parent, &unused, &step))
		plan = append(plan, step)
		if strings.HasPrefix(step, "SCAN ") && step != "SCAN gone" {
			t.Errorf("the statement goes through a whole table: %s", step)
		}
	}
	must(t, rows.Err())
	if !slices.Contains(plan, "SCAN gone") {
		t.Errorf("the plan %q does not begin with what is gone: this test tests nothing", plan)
	}
}

// fillAccount makes an account with so many hosts, each with the record of
// its disks, as a synchronization does it.
func fillAccount(t *testing.T, s *Store, hosts int) *v1alpha1.MeshiAccount {
	t.Helper()
	c := newClient(t, s)
	account := newAccount("robot-main")
	must(t, c.Create(t.Context(), account))
	for i := range hosts {
		host := newHost(fmt.Sprintf("robot-main-%d", i))
		host.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(account, v1alpha1.GroupVersion.WithKind("MeshiAccount"))}
		must(t, c.Create(t.Context(), host))
		disks := &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: host.Name}}
		disks.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(host, v1alpha1.GroupVersion.WithKind("MeshiHost"))}
		must(t, c.Create(t.Context(), disks))
	}
	return account
}

// TestPostgresCascadeTrips: the deletion of an account with many hosts goes
// back and forth between meshi and the server a few times only, and not for
// each host. Every other write waits for it, and it has writeLimit as a whole.
func TestPostgresCascadeTrips(t *testing.T) {
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	const hosts = 400
	account := fillAccount(t, openTest(t, direct), hosts)
	c := newClient(t, openSettled(t, opts, direct))
	before, trips := newestRevision(t, direct), 0
	p.script(func(message string) fault {
		if strings.HasPrefix(message, "Q") || strings.HasPrefix(message, "S") { // it waits for an answer after a Query or a Sync
			trips++
		}
		return deliver
	})
	must(t, c.Delete(t.Context(), account))
	p.script(nil)
	if after := newestRevision(t, direct); after != before+1+2*hosts {
		t.Errorf("the revision %d became %d, want one more for each object", before, after)
	}
	if trips < 4 || trips > 30 {
		t.Errorf("%d round trips for %d dependents", trips, 2*hosts)
	}
	var list v1alpha1.MeshiHostDisksList
	must(t, c.List(t.Context(), &list))
	if len(list.Items) != 0 {
		t.Errorf("%d dependents are left", len(list.Items))
	}
}
