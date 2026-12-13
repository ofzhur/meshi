// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package memory is a secrets.Store in memory, for tests. It keeps the
// rules of the kubernetes backend (owners, versions, check-and-set,
// system items that only count with meshi's marks) without an API
// server, and it can be told to fail: a backend state (unavailable,
// sealed, login refused) or faults on chosen calls (forbidden, a
// conflict, any other cause). It records the calls it gets, so a test
// can say "no secret was read".
package memory

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/ofzhur/meshi/internal/secrets"
)

// Store is a secrets.Store in memory. The zero value is not usable; call
// New. It is safe for concurrent use.
//
// Every write gives the secret a new version: a number counted for the
// whole store, so a version is never used twice. Only the current
// version is kept: Get of an older one is ErrConflict, as with the
// kubernetes backend.
type Store struct {
	backend secrets.Backend

	mu      sync.Mutex
	items   map[key]*item
	version uint64
	now     func() time.Time
	state   string
	since   time.Time
	faults  []*fault
	calls   []Call
}

// key identifies a secret: system secrets and every namespace's are
// apart, as in vault (in kubernetes the system namespace is a namespace
// like any other; the kubernetes backend's tests cover that).
type key struct {
	system    bool
	namespace string
	name      string
}

type item struct {
	data    map[string][]byte
	version string
	updated time.Time
	// owner is nil for a secret people wrote (Put).
	owner *secrets.Owner
	// item is the system item meshi wrote the secret for; "" for people's.
	item string
	// deleted: the current version is deleted (SoftDelete).
	deleted bool
}

// Call is one call the store got, answered or refused.
type Call struct {
	// Op is the operation: secrets.OpHead, OpGet (also ReadIfChanged),
	// OpKeys, OpCreate, OpUpdate, OpBind, OpDestroy or OpDelete.
	Op string
	// Ref is the secret the call named.
	Ref secrets.Ref
}

// Fault makes the calls it matches fail with a cause.
type Fault struct {
	// Ref limits the fault to calls that name this secret; the zero Ref
	// matches every secret.
	Ref secrets.Ref
	// Ops limits the fault to these operations (secrets.OpGet, ...);
	// empty matches every operation. ReadIfChanged is OpGet.
	Ops []string
	// Err is the cause, such as secrets.ErrForbidden, secrets.ErrConflict
	// or secrets.ErrDeleted. The call returns a *secrets.Error that
	// wraps it.
	Err error
	// Count is how many matching calls fail; 0 is every one until the
	// fault is removed.
	Count int
}

type fault struct {
	Fault
	left int
}

// New returns an empty Store for refs of backend b; refs of any other
// backend are ErrNotConfigured. Its state is available.
func New(b secrets.Backend) *Store {
	s := &Store{backend: b, items: map[key]*item{}, now: time.Now, state: secrets.StateAvailable}
	s.since = s.now()
	return s
}

// SetClock sets the clock for Meta.UpdatedAt and BackendStatus.Since.
func (s *Store) SetClock(now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}

// SetState makes the store act as a backend in state, from now on:
// StateAvailable answers calls; StateUnavailable, StateSealed and
// StateAuthFailed fail every call with ErrUnavailable, ErrSealed or
// ErrAuth. Status reports the state. Any other state panics.
func (s *Store) SetState(state string) {
	switch state {
	case secrets.StateAvailable, secrets.StateUnavailable, secrets.StateSealed, secrets.StateAuthFailed:
	default:
		panic(fmt.Sprintf("memory: SetState(%q): the state is available, unavailable, sealed or auth_failed", state))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != state {
		s.state, s.since = state, s.now()
	}
}

// Inject adds a fault. The returned function removes it.
func (s *Store) Inject(f Fault) (remove func()) {
	if f.Err == nil {
		panic("memory: Inject: the fault has no Err")
	}
	ff := &fault{Fault: f, left: f.Count}
	ff.Ops = slices.Clone(f.Ops)
	s.mu.Lock()
	s.faults = append(s.faults, ff)
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.faults = slices.DeleteFunc(s.faults, func(x *fault) bool { return x == ff })
	}
}

// Calls returns the calls the store got, oldest first.
func (s *Store) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// Put writes a secret as people do: without an owner and without meshi's
// marks, replacing whatever is there. Put at a SystemManagedRef's name
// makes a Secret meshi refuses (one made in advance by someone else).
func (s *Store) Put(ref secrets.Ref, data map[string][]byte) secrets.Meta {
	s.mu.Lock()
	defer s.mu.Unlock()
	it := &item{data: cloneData(data), version: s.nextVersion(), updated: s.now()}
	s.items[keyOf(ref)] = it
	return s.meta(ref, it)
}

// SoftDelete marks the secret's current version deleted, as a person can
// in vault: reads give ErrDeleted and a Meta with Deleted set, Create
// gives ErrExists, and Update writes a new version that is not deleted.
// It reports whether there was a secret.
func (s *Store) SoftDelete(ref secrets.Ref) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	it := s.items[keyOf(ref)]
	if it == nil {
		return false
	}
	it.deleted = true
	return true
}

// Status implements secrets.Store.
func (s *Store) Status() []secrets.BackendStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := secrets.BackendStatus{Backend: s.backend, State: s.state, Since: s.since}
	if s.state != secrets.StateAvailable {
		st.Message = "the memory store was set to " + s.state
	}
	return []secrets.BackendStatus{st}
}

// Head implements secrets.Reader.
func (s *Store) Head(ctx context.Context, ref secrets.Ref) (secrets.Meta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, err := s.read(ctx, secrets.OpHead, ref)
	if it == nil {
		return secrets.Meta{}, err
	}
	return s.meta(ref, it), err
}

// Get implements secrets.Reader. A version other than "" and the
// current one is ErrConflict.
func (s *Store) Get(ctx context.Context, ref secrets.Ref, version string) (secrets.Meta, map[string][]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, err := s.read(ctx, secrets.OpGet, ref)
	if it == nil {
		return secrets.Meta{}, nil, err
	}
	meta := s.meta(ref, it)
	if err != nil {
		return meta, nil, err
	}
	if version != "" && version != it.version {
		return meta, nil, s.fail(secrets.OpGet, ref, fmt.Errorf("%w: version %s is not the current one (%s)", secrets.ErrConflict, version, it.version))
	}
	return meta, cloneData(it.data), nil
}

// ReadIfChanged implements secrets.ChangeReader in one call (recorded as
// OpGet).
func (s *Store) ReadIfChanged(ctx context.Context, ref secrets.Ref, known string) (secrets.Meta, map[string][]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, err := s.read(ctx, secrets.OpGet, ref)
	if it == nil {
		return secrets.Meta{}, nil, err
	}
	meta := s.meta(ref, it)
	if err != nil || (known != "" && known == it.version) {
		return meta, nil, err
	}
	return meta, cloneData(it.data), nil
}

// Keys implements secrets.Reader.
func (s *Store) Keys(ctx context.Context, ref secrets.Ref) (secrets.Meta, []string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, err := s.read(ctx, secrets.OpKeys, ref)
	if it == nil {
		return secrets.Meta{}, nil, err
	}
	meta := s.meta(ref, it)
	if err != nil {
		return meta, nil, err
	}
	return meta, slices.Sorted(maps.Keys(it.data)), nil
}

// Create implements secrets.Writer.
func (s *Store) Create(ctx context.Context, ref secrets.Ref, data map[string][]byte, owner secrets.Owner) (secrets.Meta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin(ctx, secrets.OpCreate, ref); err != nil {
		return secrets.Meta{}, err
	}
	if ref.System && !ref.IsSystemManaged() {
		return secrets.Meta{}, s.fail(secrets.OpCreate, ref, fmt.Errorf("%w: people write the secrets SystemRef names; meshi creates its own with SystemManagedRef", secrets.ErrInvalid))
	}
	if err := checkData(data); err != nil {
		return secrets.Meta{}, s.fail(secrets.OpCreate, ref, err)
	}
	o, err := checkOwner(ref, owner, true)
	if err != nil {
		return secrets.Meta{}, s.fail(secrets.OpCreate, ref, err)
	}
	k := keyOf(ref)
	if s.items[k] != nil {
		return secrets.Meta{}, s.fail(secrets.OpCreate, ref, secrets.ErrExists)
	}
	it := &item{data: cloneData(data), version: s.nextVersion(), updated: s.now(), owner: &o, item: ref.Item}
	s.items[k] = it
	return s.meta(ref, it), nil
}

// Update implements secrets.Writer.
func (s *Store) Update(ctx context.Context, ref secrets.Ref, data map[string][]byte, owner secrets.Owner, ifVersion string) (secrets.Meta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin(ctx, secrets.OpUpdate, ref); err != nil {
		return secrets.Meta{}, err
	}
	if err := checkData(data); err != nil {
		return secrets.Meta{}, s.fail(secrets.OpUpdate, ref, err)
	}
	it, err := s.managed(secrets.OpUpdate, ref, owner, true)
	if err != nil {
		return secrets.Meta{}, err
	}
	if ifVersion != "" && ifVersion != it.version {
		return s.meta(ref, it), s.fail(secrets.OpUpdate, ref, fmt.Errorf("%w: the secret is at version %s, not %s", secrets.ErrConflict, it.version, ifVersion))
	}
	it.data, it.version, it.updated, it.deleted = cloneData(data), s.nextVersion(), s.now(), false
	return s.meta(ref, it), nil
}

// Bind implements secrets.Writer.
func (s *Store) Bind(ctx context.Context, ref secrets.Ref, owner secrets.Owner) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin(ctx, secrets.OpBind, ref); err != nil {
		return err
	}
	if owner.UID == "" {
		return s.fail(secrets.OpBind, ref, fmt.Errorf("%w: Bind records the owner's UID, and the owner has none", secrets.ErrInvalid))
	}
	it, err := s.managed(secrets.OpBind, ref, owner, false)
	if err != nil {
		return err
	}
	if it.owner.UID != owner.UID {
		o := *it.owner
		o.UID = owner.UID
		it.owner = &o
	}
	return nil
}

// Destroy implements secrets.Writer.
func (s *Store) Destroy(ctx context.Context, ref secrets.Ref, owner secrets.Owner) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin(ctx, secrets.OpDestroy, ref); err != nil {
		return err
	}
	if !ref.System || ref.IsSystemManaged() {
		if _, err := checkOwner(ref, owner, false); err != nil {
			return s.fail(secrets.OpDestroy, ref, err)
		}
		if s.items[keyOf(ref)] == nil {
			return nil
		}
	}
	if _, err := s.managed(secrets.OpDestroy, ref, owner, true); err != nil {
		return err
	}
	delete(s.items, keyOf(ref))
	return nil
}

// Delete implements secrets.Writer.
func (s *Store) Delete(ctx context.Context, ref secrets.Ref, owner secrets.Owner, ifVersion string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin(ctx, secrets.OpDelete, ref); err != nil {
		return err
	}
	if ifVersion == "" {
		return s.fail(secrets.OpDelete, ref, fmt.Errorf("%w: Delete needs the version to delete", secrets.ErrInvalid))
	}
	it, err := s.managed(secrets.OpDelete, ref, owner, true)
	if err != nil {
		return err
	}
	if ifVersion != it.version {
		return s.fail(secrets.OpDelete, ref, fmt.Errorf("%w: the secret is at version %s, not %s", secrets.ErrConflict, it.version, ifVersion))
	}
	delete(s.items, keyOf(ref))
	return nil
}

// begin records the call and refuses it when the ref is malformed, the
// store is not in state available, a fault matches or ctx is done. The
// caller holds s.mu.
func (s *Store) begin(ctx context.Context, op string, ref secrets.Ref) error {
	s.calls = append(s.calls, Call{Op: op, Ref: ref})
	if ref.Backend != s.backend {
		return s.fail(op, ref, fmt.Errorf("%w: the memory store serves %s, not %s", secrets.ErrNotConfigured, s.backend, ref.Backend))
	}
	if err := checkRef(ref); err != nil {
		return s.fail(op, ref, err)
	}
	if ref.IsSystemManaged() {
		if want := secrets.SystemManagedRef(s.backend, ref.Item).Name; ref.Name != want {
			return s.fail(op, ref, fmt.Errorf("%w: the secret of item %s is %s", secrets.ErrInvalid, ref.Item, want))
		}
	}
	switch s.state {
	case secrets.StateUnavailable:
		return s.fail(op, ref, fmt.Errorf("%w: the memory store was set to unavailable", secrets.ErrUnavailable))
	case secrets.StateSealed:
		return s.fail(op, ref, fmt.Errorf("%w: the memory store was set to sealed", secrets.ErrSealed))
	case secrets.StateAuthFailed:
		return s.fail(op, ref, fmt.Errorf("%w: the memory store was set to refuse meshi's login", secrets.ErrAuth))
	}
	for _, f := range s.faults {
		if (f.Ref != secrets.Ref{} && f.Ref != ref) || (len(f.Ops) > 0 && !slices.Contains(f.Ops, op)) {
			continue
		}
		if f.Count > 0 {
			if f.left == 0 {
				continue
			}
			f.left--
		}
		return s.fail(op, ref, fmt.Errorf("%w (an injected fault)", f.Err))
	}
	if err := ctx.Err(); err != nil {
		return s.fail(op, ref, fmt.Errorf("%w: %w", secrets.ErrUnavailable, err))
	}
	return nil
}

// read begins a read and returns the secret. A secret the ref may not
// use is ErrForbidden; a deleted one is returned with ErrDeleted. The
// caller holds s.mu.
func (s *Store) read(ctx context.Context, op string, ref secrets.Ref) (*item, error) {
	if err := s.begin(ctx, op, ref); err != nil {
		return nil, err
	}
	it := s.items[keyOf(ref)]
	if it == nil {
		return nil, s.fail(op, ref, secrets.ErrNotFound)
	}
	if err := usable(ref, it); err != nil {
		return nil, s.fail(op, ref, err)
	}
	if it.deleted {
		return it, s.fail(op, ref, fmt.Errorf("%w: the current version (%s) is deleted", secrets.ErrDeleted, it.version))
	}
	return it, nil
}

// managed returns the secret if meshi manages it for owner (the UID
// compared when matchUID and both have one). The caller holds s.mu.
func (s *Store) managed(op string, ref secrets.Ref, owner secrets.Owner, matchUID bool) (*item, error) {
	if ref.System && !ref.IsSystemManaged() {
		return nil, s.fail(op, ref, fmt.Errorf("%w: people write the secrets SystemRef names", secrets.ErrNotManaged))
	}
	o, err := checkOwner(ref, owner, false)
	if err != nil {
		return nil, s.fail(op, ref, err)
	}
	it := s.items[keyOf(ref)]
	if it == nil {
		return nil, s.fail(op, ref, secrets.ErrNotFound)
	}
	if it.owner == nil || it.item != ref.Item {
		return nil, s.fail(op, ref, fmt.Errorf("%w: it was not written by meshi", secrets.ErrNotManaged))
	}
	if !sameOwner(*it.owner, o, matchUID) {
		return nil, s.fail(op, ref, fmt.Errorf("%w: it belongs to %s", secrets.ErrNotManaged, ownerString(*it.owner)))
	}
	return it, nil
}

// usable refuses a secret the ref may not use: a system item without
// meshi's marks for that item, and a secret of meshi's own named by a
// SystemRef.
func usable(ref secrets.Ref, it *item) error {
	switch {
	case ref.IsSystemManaged() && it.item != ref.Item:
		return fmt.Errorf("%w: meshi did not write it for %s: meshi uses a secret of this name only when it wrote it itself", secrets.ErrForbidden, ref.Item)
	case ref.System && !ref.IsSystemManaged() && it.owner != nil:
		return fmt.Errorf("%w: it is a secret meshi manages, not one people write for meshi", secrets.ErrForbidden)
	}
	return nil
}

func (s *Store) fail(op string, ref secrets.Ref, err error) error {
	return &secrets.Error{Op: op, Location: location(ref), Err: err}
}

func (s *Store) nextVersion() string {
	s.version++
	return strconv.FormatUint(s.version, 10)
}

func (s *Store) meta(ref secrets.Ref, it *item) secrets.Meta {
	m := secrets.Meta{Version: it.version, UpdatedAt: it.updated, Deleted: it.deleted, Location: location(ref)}
	if it.owner != nil {
		o := *it.owner
		m.Owner = &o
	}
	return m
}

func keyOf(ref secrets.Ref) key {
	return key{system: ref.System, namespace: ref.Namespace, name: ref.Name}
}

// location names a secret of the store: "memory team-a/robot-main",
// "memory system/meshi-auth-keyring".
func location(ref secrets.Ref) string {
	if ref.System {
		return "memory system/" + ref.Name
	}
	return "memory " + ref.Namespace + "/" + ref.Name
}

// checkRef refuses refs the backend could not hold: a namespaced ref
// without a namespace, a system ref with one, an item on a namespaced
// ref, and names that are not Secret names (kubernetes) or not paths of
// clean segments (any other backend).
func checkRef(ref secrets.Ref) error {
	switch {
	case ref.System && ref.Namespace != "":
		return fmt.Errorf("%w: a system reference has no namespace", secrets.ErrInvalid)
	case !ref.System && ref.Namespace == "":
		return fmt.Errorf("%w: the reference has no namespace", secrets.ErrInvalid)
	case !ref.System && ref.Item != "":
		return fmt.Errorf("%w: only a system reference names an item", secrets.ErrInvalid)
	case !ref.System && len(validation.IsDNS1123Label(ref.Namespace)) > 0:
		return fmt.Errorf("%w: %q is not a namespace name", secrets.ErrInvalid, ref.Namespace)
	case ref.Name == "":
		return fmt.Errorf("%w: the reference has no name", secrets.ErrInvalid)
	case len(ref.Name) > validation.DNS1123SubdomainMaxLength:
		return fmt.Errorf("%w: the name is longer than %d bytes", secrets.ErrInvalid, validation.DNS1123SubdomainMaxLength)
	case ref.Backend == secrets.Kubernetes:
		if errs := validation.IsDNS1123Subdomain(ref.Name); len(errs) > 0 {
			return fmt.Errorf("%w: %q is not a Secret name: %s", secrets.ErrInvalid, ref.Name, strings.Join(errs, "; "))
		}
		return nil
	}
	for seg := range strings.SplitSeq(ref.Name, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.ContainsFunc(seg, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '%' || r == '\\' }) {
			return fmt.Errorf("%w: %q is not a clean path of names", secrets.ErrInvalid, ref.Name)
		}
	}
	return nil
}

// checkData refuses keys a Secret cannot have, as the kubernetes backend
// does. The message names the key, never a value.
func checkData(data map[string][]byte) error {
	for k := range data {
		if errs := validation.IsConfigMapKey(k); len(errs) > 0 {
			return fmt.Errorf("%w: key %q: %s", secrets.ErrInvalid, k, strings.Join(errs, "; "))
		}
	}
	return nil
}

// checkOwner checks an owner as the kubernetes backend does and fills
// in the namespace of a namespaced ref. For Create (forCreate) a
// MeshiUser owner needs its UID, which the kubernetes backend records
// in an owner reference.
func checkOwner(ref secrets.Ref, o secrets.Owner, forCreate bool) (secrets.Owner, error) {
	if o.Kind == "" || o.Name == "" {
		return o, fmt.Errorf("%w: the owner needs a kind and a name", secrets.ErrInvalid)
	}
	switch {
	case !ref.System:
		if o.Namespace == "" {
			o.Namespace = ref.Namespace
		}
		if o.Namespace != ref.Namespace {
			return o, fmt.Errorf("%w: the owner is in namespace %s, the secret in %s", secrets.ErrInvalid, o.Namespace, ref.Namespace)
		}
	case o.Kind == secrets.OwnerKindSystem:
		if c := component(ref.Item); o.Name != c || o.Namespace != "" {
			return o, fmt.Errorf("%w: the item %s belongs to the System owner %q", secrets.ErrInvalid, ref.Item, c)
		}
	case o.Kind == secrets.OwnerKindMeshiUser:
		if forCreate && o.UID == "" {
			return o, fmt.Errorf("%w: a MeshiUser owner needs its UID", secrets.ErrInvalid)
		}
	default:
		return o, fmt.Errorf("%w: a system item belongs to a MeshiUser or to System, not to a %s", secrets.ErrInvalid, o.Kind)
	}
	return o, nil
}

// component is the System owner of an item: its first segment ("auth"
// for "auth/keyring").
func component(itemName string) string {
	c, _, _ := strings.Cut(itemName, "/")
	return c
}

// sameOwner says whether the recorded owner is o: kind, name and
// namespace, and the UID when matchUID and both have one.
func sameOwner(rec, o secrets.Owner, matchUID bool) bool {
	if rec.Kind != o.Kind || rec.Name != o.Name || (o.Namespace != "" && rec.Namespace != o.Namespace) {
		return false
	}
	return !matchUID || rec.UID == "" || o.UID == "" || rec.UID == o.UID
}

func ownerString(o secrets.Owner) string {
	if o.Namespace == "" {
		return o.Kind + " " + o.Name
	}
	return o.Kind + " " + o.Namespace + "/" + o.Name
}

func cloneData(data map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(data))
	for k, v := range data {
		out[k] = bytes.Clone(v)
	}
	return out
}

var (
	_ secrets.Store        = (*Store)(nil)
	_ secrets.ChangeReader = (*Store)(nil)
)
