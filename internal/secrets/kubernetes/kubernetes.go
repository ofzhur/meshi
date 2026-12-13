// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package kubernetes is the secrets.Store of the kubernetes backend: a
// secret is a Secret. Namespaced refs name a Secret in the namespace of
// the object that refers to it; system refs name a Secret in meshi's own
// namespace (--system-namespace).
//
// Every read is one GET through the API reader, past any cache: the
// store never lists or watches Secrets, so meshi needs no list or watch
// rights on them and keeps no Secret in memory. Writes go through the
// client with the version read as a precondition.
//
// How meshi marks what it manages:
//
//   - A Secret meshi writes for an account carries the labels
//     meshi.zhurko.de/managed-by=meshi and meshi.zhurko.de/account=<the
//     account's name>, and an owner reference to the account when its
//     UID is known. It counts as the account's only when the account
//     label names the account and, if the Secret has owner references,
//     one of them is the account's (with the account's UID).
//   - A Secret meshi writes for itself (SystemManagedRef) carries the
//     label meshi.zhurko.de/system-secret=true and the annotation
//     meshi.zhurko.de/system-item=<the item>, never the account label,
//     and an owner reference to the MeshiUser for a user's items. Its
//     owner is that MeshiUser, or else System, named after the item's
//     first segment ("auth" for auth/keyring). A Secret of an item's name
//     without both marks for that item (one made in advance by someone
//     with rights in the namespace) is neither read nor written:
//     ErrForbidden on reads, ErrNotManaged on writes, and an ERROR line
//     that names it.
//   - An account's ref to a Secret with the system-secret label, and a
//     SystemRef to a Secret with either label, are ErrForbidden: an
//     account cannot be pointed at the keyring, nor a provider at an
//     account's credentials.
//
// No error, log line or Meta holds a value.
package kubernetes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/secrets"
)

const (
	// ManagedByValue is the value of the label v1alpha1.LabelManagedBy on
	// the Secrets meshi writes for accounts.
	ManagedByValue = v1alpha1.ManagedByMeshi
	// OwnerKindAccount is the owner kind of an account's Secret.
	OwnerKindAccount = "MeshiAccount"
)

// writeAttempts bounds the read and write rounds of a write whose Secret
// changed in between, when the caller gave no version to check.
const writeAttempts = 5

// Options configure a Store.
type Options struct {
	// Reader reads Secrets, one GET each, past any cache: the manager's
	// API reader (mgr.GetAPIReader()). A cached client would make the
	// manager list and watch every Secret.
	Reader client.Reader
	// Writer creates, updates and deletes Secrets: the manager's client.
	Writer client.Writer
	// SystemNamespace holds the system secrets (--system-namespace).
	SystemNamespace string
	// Log gets an ERROR line, once per Secret version, for a Secret of a
	// system item's name that meshi did not write.
	Log logr.Logger
}

// Store is the kubernetes backend. It is safe for concurrent use.
type Store struct {
	reader client.Reader
	writer client.Writer
	sysNS  string
	log    logr.Logger
	now    func() time.Time

	mu      sync.Mutex
	state   string
	since   time.Time
	message string
	// refused holds, per Secret refused as a system item, the version an
	// ERROR line was written for.
	refused map[string]string
}

// New returns a Store over opts.
func New(opts Options) (*Store, error) {
	if opts.Reader == nil || opts.Writer == nil {
		return nil, errors.New("kubernetes secrets: a reader and a writer are needed")
	}
	if errs := validation.IsDNS1123Label(opts.SystemNamespace); len(errs) > 0 {
		return nil, fmt.Errorf("kubernetes secrets: the system namespace %q: %s", opts.SystemNamespace, strings.Join(errs, "; "))
	}
	s := &Store{
		reader: opts.Reader, writer: opts.Writer, sysNS: opts.SystemNamespace, log: opts.Log,
		now: time.Now, state: secrets.StateAvailable, refused: map[string]string{},
	}
	s.since = s.now()
	return s, nil
}

// SystemNamespace returns the namespace of the system secrets.
func (s *Store) SystemNamespace() string { return s.sysNS }

// Status implements secrets.Store: available while the API server
// answers, unavailable since a request got no answer (a transport error,
// a timeout, a 5xx or a 429), auth_failed since it refused meshi's
// credentials (401).
func (s *Store) Status() []secrets.BackendStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return []secrets.BackendStatus{{Backend: secrets.Kubernetes, State: s.state, Since: s.since, Message: s.message}}
}

// Head implements secrets.Reader.
func (s *Store) Head(ctx context.Context, ref secrets.Ref) (secrets.Meta, error) {
	sec, err := s.read(ctx, secrets.OpHead, ref)
	if err != nil {
		return secrets.Meta{}, err
	}
	return s.meta(ref, sec), nil
}

// Get implements secrets.Reader. The kubernetes backend keeps only the
// current version: another version is ErrConflict.
func (s *Store) Get(ctx context.Context, ref secrets.Ref, version string) (secrets.Meta, map[string][]byte, error) {
	sec, err := s.read(ctx, secrets.OpGet, ref)
	if err != nil {
		return secrets.Meta{}, nil, err
	}
	meta := s.meta(ref, sec)
	if version != "" && version != sec.ResourceVersion {
		return meta, nil, s.fail(secrets.OpGet, ref, fmt.Errorf("%w: version %s is not the current one (%s)", secrets.ErrConflict, version, sec.ResourceVersion))
	}
	return meta, cloneData(sec.Data), nil
}

// ReadIfChanged implements secrets.ChangeReader with one GET: the values
// only when the resourceVersion differs from known.
func (s *Store) ReadIfChanged(ctx context.Context, ref secrets.Ref, known string) (secrets.Meta, map[string][]byte, error) {
	sec, err := s.read(ctx, secrets.OpGet, ref)
	if err != nil {
		return secrets.Meta{}, nil, err
	}
	meta := s.meta(ref, sec)
	if known != "" && known == sec.ResourceVersion {
		return meta, nil, nil
	}
	return meta, cloneData(sec.Data), nil
}

// Keys implements secrets.Reader.
func (s *Store) Keys(ctx context.Context, ref secrets.Ref) (secrets.Meta, []string, error) {
	sec, err := s.read(ctx, secrets.OpKeys, ref)
	if err != nil {
		return secrets.Meta{}, nil, err
	}
	return s.meta(ref, sec), slices.Sorted(maps.Keys(sec.Data)), nil
}

// Create implements secrets.Writer.
func (s *Store) Create(ctx context.Context, ref secrets.Ref, data map[string][]byte, owner secrets.Owner) (secrets.Meta, error) {
	const op = secrets.OpCreate
	key, err := s.key(ref)
	if err != nil {
		return secrets.Meta{}, s.fail(op, ref, err)
	}
	if ref.System && !ref.IsSystemManaged() {
		return secrets.Meta{}, s.fail(op, ref, fmt.Errorf("%w: people write the Secrets SystemRef names; meshi creates its own with SystemManagedRef", secrets.ErrInvalid))
	}
	if err := checkData(data); err != nil {
		return secrets.Meta{}, s.fail(op, ref, err)
	}
	owner, err = s.checkOwner(ref, owner, true)
	if err != nil {
		return secrets.Meta{}, s.fail(op, ref, err)
	}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name},
		Type:       corev1.SecretTypeOpaque,
		Data:       cloneData(data),
	}
	if ref.IsSystemManaged() {
		sec.Labels = map[string]string{secrets.LabelSystemSecret: secrets.SystemSecretValue}
		sec.Annotations = map[string]string{secrets.AnnotationSystemItem: ref.Item}
		if owner.Kind == secrets.OwnerKindMeshiUser {
			sec.OwnerReferences = []metav1.OwnerReference{userOwnerRef(owner)}
		}
	} else {
		sec.Labels = map[string]string{v1alpha1.LabelManagedBy: ManagedByValue, v1alpha1.LabelAccount: v1alpha1.LabelValue(owner.Name)}
		if owner.UID != "" {
			sec.OwnerReferences = []metav1.OwnerReference{accountOwnerRef(owner)}
		}
	}
	if err := s.writer.Create(ctx, sec); err != nil {
		return secrets.Meta{}, s.fail(op, ref, s.cause(ctx, err, data))
	}
	return s.meta(ref, sec), nil
}

// Update implements secrets.Writer. With ifVersion, the update carries it
// as the resourceVersion precondition; without, a Secret that changes
// between the read and the write is read again.
func (s *Store) Update(ctx context.Context, ref secrets.Ref, data map[string][]byte, owner secrets.Owner, ifVersion string) (secrets.Meta, error) {
	const op = secrets.OpUpdate
	if err := checkData(data); err != nil {
		return secrets.Meta{}, s.fail(op, ref, err)
	}
	var meta secrets.Meta
	err := s.write(ctx, op, ref, owner, true, data, func(sec *corev1.Secret) (bool, error) {
		if ifVersion != "" && sec.ResourceVersion != ifVersion {
			return false, fmt.Errorf("%w: the Secret is at version %s, not %s", secrets.ErrConflict, sec.ResourceVersion, ifVersion)
		}
		sec.Data = cloneData(data)
		sec.StringData = nil
		if err := s.writer.Update(ctx, sec); err != nil {
			return ifVersion == "" && apierrors.IsConflict(err), s.cause(ctx, err, data)
		}
		meta = s.meta(ref, sec)
		return false, nil
	})
	return meta, err
}

// Bind implements secrets.Writer: it sets the UID of the owner reference
// to the owner, or adds one to an account's Secret that has none. A
// System owner has no owner reference, so there is nothing to record.
func (s *Store) Bind(ctx context.Context, ref secrets.Ref, owner secrets.Owner) error {
	const op = secrets.OpBind
	if owner.UID == "" {
		return s.fail(op, ref, fmt.Errorf("%w: Bind records the owner's UID, and the owner has none", secrets.ErrInvalid))
	}
	return s.write(ctx, op, ref, owner, false, nil, func(sec *corev1.Secret) (bool, error) {
		if !bindOwnerRef(sec, ref, owner) {
			return false, nil
		}
		if err := s.writer.Update(ctx, sec); err != nil {
			return apierrors.IsConflict(err), s.cause(ctx, err, nil)
		}
		return false, nil
	})
}

// Destroy implements secrets.Writer: it deletes the Secret, with its UID
// and the version read as preconditions. A Secret that is gone is no
// error.
func (s *Store) Destroy(ctx context.Context, ref secrets.Ref, owner secrets.Owner) error {
	const op = secrets.OpDestroy
	err := s.write(ctx, op, ref, owner, true, nil, func(sec *corev1.Secret) (bool, error) {
		uid, rv := sec.UID, sec.ResourceVersion
		if err := s.writer.Delete(ctx, sec, client.Preconditions{UID: &uid, ResourceVersion: &rv}); err != nil {
			return apierrors.IsConflict(err), s.cause(ctx, err, nil)
		}
		return false, nil
	})
	if errors.Is(err, secrets.ErrNotFound) {
		return nil
	}
	return err
}

// Delete implements secrets.Writer: it deletes the Secret only while its
// resourceVersion is ifVersion (a precondition of the DELETE).
func (s *Store) Delete(ctx context.Context, ref secrets.Ref, owner secrets.Owner, ifVersion string) error {
	const op = secrets.OpDelete
	if ifVersion == "" {
		return s.fail(op, ref, fmt.Errorf("%w: Delete needs the version to delete", secrets.ErrInvalid))
	}
	return s.write(ctx, op, ref, owner, true, nil, func(sec *corev1.Secret) (bool, error) {
		if sec.ResourceVersion != ifVersion {
			return false, fmt.Errorf("%w: the Secret is at version %s, not %s", secrets.ErrConflict, sec.ResourceVersion, ifVersion)
		}
		uid := sec.UID
		if err := s.writer.Delete(ctx, sec, client.Preconditions{UID: &uid, ResourceVersion: &ifVersion}); err != nil {
			return false, s.cause(ctx, err, nil)
		}
		return false, nil
	})
}

// write reads the Secret, checks that meshi manages it for owner and
// calls apply, which changes it and reports whether to read again (the
// Secret changed in between and the caller gave no version), at most
// writeAttempts times.
func (s *Store) write(ctx context.Context, op string, ref secrets.Ref, owner secrets.Owner, matchUID bool, data map[string][]byte, apply func(*corev1.Secret) (bool, error)) error {
	key, err := s.key(ref)
	if err != nil {
		return s.fail(op, ref, err)
	}
	if ref.System && !ref.IsSystemManaged() {
		return s.fail(op, ref, fmt.Errorf("%w: people write the Secrets SystemRef names", secrets.ErrNotManaged))
	}
	if owner, err = s.checkOwner(ref, owner, false); err != nil {
		return s.fail(op, ref, err)
	}
	for attempt := 1; ; attempt++ {
		sec, err := s.get(ctx, key)
		if err != nil {
			return s.fail(op, ref, s.cause(ctx, err, data))
		}
		if err := s.managedFor(ref, sec, owner, matchUID); err != nil {
			return s.fail(op, ref, err)
		}
		again, err := apply(sec)
		if err == nil {
			return nil
		}
		if !again || attempt == writeAttempts {
			return s.fail(op, ref, err)
		}
	}
}

// read is one GET of the Secret ref names, refused when the ref may not
// use it.
func (s *Store) read(ctx context.Context, op string, ref secrets.Ref) (*corev1.Secret, error) {
	key, err := s.key(ref)
	if err != nil {
		return nil, s.fail(op, ref, err)
	}
	sec, err := s.get(ctx, key)
	if err != nil {
		return nil, s.fail(op, ref, s.cause(ctx, err, nil))
	}
	if err := s.usable(ref, sec); err != nil {
		return nil, s.fail(op, ref, err)
	}
	return sec, nil
}

// get is the store's one way to read a Secret.
func (s *Store) get(ctx context.Context, key types.NamespacedName) (*corev1.Secret, error) {
	var sec corev1.Secret
	if err := s.reader.Get(ctx, key, &sec); err != nil {
		return nil, err
	}
	s.answered()
	return &sec, nil
}

// key is the Secret a ref names, or ErrInvalid or ErrNotConfigured.
func (s *Store) key(ref secrets.Ref) (types.NamespacedName, error) {
	if ref.Backend != secrets.Kubernetes {
		return types.NamespacedName{}, fmt.Errorf("%w: the kubernetes store does not serve %q references", secrets.ErrNotConfigured, ref.Backend)
	}
	ns := ref.Namespace
	switch {
	case ref.System && ns != "":
		return types.NamespacedName{}, fmt.Errorf("%w: a system reference has no namespace", secrets.ErrInvalid)
	case ref.System:
		ns = s.sysNS
	case ref.Item != "":
		return types.NamespacedName{}, fmt.Errorf("%w: only a system reference names an item", secrets.ErrInvalid)
	case ns == "":
		return types.NamespacedName{}, fmt.Errorf("%w: the reference has no namespace", secrets.ErrInvalid)
	default:
		if errs := validation.IsDNS1123Label(ns); len(errs) > 0 {
			return types.NamespacedName{}, fmt.Errorf("%w: %q is not a namespace name: %s", secrets.ErrInvalid, ns, strings.Join(errs, "; "))
		}
	}
	if ref.Name == "" {
		return types.NamespacedName{}, fmt.Errorf("%w: the reference has no name", secrets.ErrInvalid)
	}
	if errs := validation.IsDNS1123Subdomain(ref.Name); len(errs) > 0 {
		return types.NamespacedName{}, fmt.Errorf("%w: %q is not a Secret name: %s", secrets.ErrInvalid, ref.Name, strings.Join(errs, "; "))
	}
	if ref.IsSystemManaged() && ref.Name != secrets.KubernetesSecretName(ref.Item) {
		return types.NamespacedName{}, fmt.Errorf("%w: the Secret of item %s is %s", secrets.ErrInvalid, ref.Item, secrets.KubernetesSecretName(ref.Item))
	}
	return types.NamespacedName{Namespace: ns, Name: ref.Name}, nil
}

// usable refuses a Secret the ref may not use (ErrForbidden): a system
// item's Secret without meshi's marks for that item, a Secret with
// meshi's system mark named by an account, and a Secret with either of
// meshi's labels named by a SystemRef.
func (s *Store) usable(ref secrets.Ref, sec *corev1.Secret) error {
	_, system := sec.Labels[secrets.LabelSystemSecret]
	_, account := sec.Labels[v1alpha1.LabelManagedBy]
	switch {
	case ref.IsSystemManaged():
		if err := hasMarks(sec, ref.Item); err != nil {
			s.logRefused(sec, ref.Item, err)
			return fmt.Errorf("%w: %w", secrets.ErrForbidden, err)
		}
	case ref.System && system:
		return fmt.Errorf("%w: it is a Secret meshi writes for itself (label %s), not one people write for meshi", secrets.ErrForbidden, secrets.LabelSystemSecret)
	case ref.System && account:
		return fmt.Errorf("%w: it is an account's Secret (label %s), not one people write for meshi", secrets.ErrForbidden, v1alpha1.LabelManagedBy)
	case system:
		return fmt.Errorf("%w: it is a Secret meshi writes for itself (label %s); an account cannot use it", secrets.ErrForbidden, secrets.LabelSystemSecret)
	}
	return nil
}

// hasMarks says why a Secret is not meshi's Secret of item, or nil when
// it is.
func hasMarks(sec *corev1.Secret, item string) error {
	if sec.Labels[secrets.LabelSystemSecret] != secrets.SystemSecretValue || sec.Annotations[secrets.AnnotationSystemItem] != item {
		return fmt.Errorf("the Secret lacks the label %s=%s or the annotation %s=%s: meshi uses a Secret of this name only when it wrote it itself",
			secrets.LabelSystemSecret, secrets.SystemSecretValue, secrets.AnnotationSystemItem, item)
	}
	if _, ok := sec.Labels[v1alpha1.LabelManagedBy]; ok {
		return fmt.Errorf("the Secret carries the account label %s, which meshi never puts on its own Secrets", v1alpha1.LabelManagedBy)
	}
	return nil
}

// logRefused writes the ERROR line of a refused system Secret, once per
// version of it.
func (s *Store) logRefused(sec *corev1.Secret, item string, why error) {
	name := sec.Namespace + "/" + sec.Name
	s.mu.Lock()
	seen := s.refused[name] == sec.ResourceVersion
	s.refused[name] = sec.ResourceVersion
	s.mu.Unlock()
	if !seen {
		s.log.Error(why, "refusing a Secret of a system item that meshi did not write; delete it so that meshi can write its own", "secret", name, "item", item)
	}
}

// managedFor says why meshi does not manage the Secret for owner
// (ErrNotManaged, or ErrForbidden for an account's ref to a system
// Secret), or nil when it does. The owner's UID is compared when
// matchUID and both sides have one.
func (s *Store) managedFor(ref secrets.Ref, sec *corev1.Secret, owner secrets.Owner, matchUID bool) error {
	if ref.IsSystemManaged() {
		if err := hasMarks(sec, ref.Item); err != nil {
			s.logRefused(sec, ref.Item, err)
			return fmt.Errorf("%w: %w", secrets.ErrNotManaged, err)
		}
		rec := s.systemOwner(sec, ref.Item)
		if !sameOwner(rec, owner, matchUID) {
			return fmt.Errorf("%w: it belongs to %s", secrets.ErrNotManaged, ownerString(rec))
		}
		return nil
	}
	if err := s.usable(ref, sec); err != nil {
		return err
	}
	if sec.Labels[v1alpha1.LabelManagedBy] != ManagedByValue {
		return fmt.Errorf("%w: it lacks the label %s=%s", secrets.ErrNotManaged, v1alpha1.LabelManagedBy, ManagedByValue)
	}
	if got, want := sec.Labels[v1alpha1.LabelAccount], v1alpha1.LabelValue(owner.Name); got != want {
		return fmt.Errorf("%w: its label %s is %q, not %q", secrets.ErrNotManaged, v1alpha1.LabelAccount, got, want)
	}
	if len(sec.OwnerReferences) == 0 {
		return nil
	}
	for _, r := range sec.OwnerReferences {
		if r.Kind == owner.Kind && r.Name == owner.Name && (!matchUID || owner.UID == "" || r.UID == owner.UID) {
			return nil
		}
	}
	return fmt.Errorf("%w: its owner references do not name %s", secrets.ErrNotManaged, ownerString(owner))
}

// checkOwner refuses an owner the Secret cannot record, and fills in the
// namespace of an account's owner. For Create (forCreate) a MeshiUser
// owner needs its UID for the owner reference.
func (s *Store) checkOwner(ref secrets.Ref, o secrets.Owner, forCreate bool) (secrets.Owner, error) {
	if o.Kind == "" || o.Name == "" {
		return o, fmt.Errorf("%w: the owner needs a kind and a name", secrets.ErrInvalid)
	}
	switch {
	case !ref.System:
		// An owner reference names an object in the Secret's namespace.
		if o.Namespace == "" {
			o.Namespace = ref.Namespace
		}
		if o.Namespace != ref.Namespace {
			return o, fmt.Errorf("%w: the owner is in namespace %s, the Secret in %s", secrets.ErrInvalid, o.Namespace, ref.Namespace)
		}
	case o.Kind == secrets.OwnerKindSystem:
		if c := component(ref.Item); o.Name != c || o.Namespace != "" {
			return o, fmt.Errorf("%w: the item %s belongs to the System owner %q", secrets.ErrInvalid, ref.Item, c)
		}
	case o.Kind == secrets.OwnerKindMeshiUser:
		if o.Namespace == "" {
			o.Namespace = s.sysNS
		}
		if o.Namespace != s.sysNS {
			return o, fmt.Errorf("%w: the MeshiUser is in namespace %s, meshi's Secrets in %s", secrets.ErrInvalid, o.Namespace, s.sysNS)
		}
		if forCreate && o.UID == "" {
			return o, fmt.Errorf("%w: a MeshiUser owner needs its UID", secrets.ErrInvalid)
		}
	default:
		return o, fmt.Errorf("%w: a system item belongs to a MeshiUser or to System, not to a %s", secrets.ErrInvalid, o.Kind)
	}
	return o, nil
}

// systemOwner is the owner of a system item's Secret: the MeshiUser of
// its owner reference, or System named after the item's first segment.
func (s *Store) systemOwner(sec *corev1.Secret, item string) secrets.Owner {
	for _, r := range sec.OwnerReferences {
		if r.Kind == secrets.OwnerKindMeshiUser && group(r.APIVersion) == authv1alpha1.Group {
			return secrets.Owner{Kind: secrets.OwnerKindMeshiUser, Namespace: sec.Namespace, Name: r.Name, UID: r.UID}
		}
	}
	return secrets.Owner{Kind: secrets.OwnerKindSystem, Name: component(item)}
}

// accountOwner is the owner of an account's Secret: the meshi object of
// its owner reference (a Meshi kind of the inventory's API group), or
// the account its label names; nil for a Secret meshi does not manage.
func accountOwner(sec *corev1.Secret) *secrets.Owner {
	if sec.Labels[v1alpha1.LabelManagedBy] != ManagedByValue {
		return nil
	}
	for _, r := range sec.OwnerReferences {
		if group(r.APIVersion) == v1alpha1.GroupVersion.Group && strings.HasPrefix(r.Kind, "Meshi") {
			return &secrets.Owner{Kind: r.Kind, Namespace: sec.Namespace, Name: r.Name, UID: r.UID}
		}
	}
	if name := sec.Labels[v1alpha1.LabelAccount]; name != "" {
		return &secrets.Owner{Kind: OwnerKindAccount, Namespace: sec.Namespace, Name: name}
	}
	return nil
}

// bindOwnerRef records owner's UID on the Secret and reports whether
// that changed it.
func bindOwnerRef(sec *corev1.Secret, ref secrets.Ref, owner secrets.Owner) bool {
	if ref.IsSystemManaged() && owner.Kind == secrets.OwnerKindSystem {
		return false
	}
	for i, r := range sec.OwnerReferences {
		if r.Kind == owner.Kind && r.Name == owner.Name {
			if r.UID == owner.UID {
				return false
			}
			sec.OwnerReferences[i].UID = owner.UID
			return true
		}
	}
	if ref.IsSystemManaged() {
		sec.OwnerReferences = append(sec.OwnerReferences, userOwnerRef(owner))
	} else {
		sec.OwnerReferences = append(sec.OwnerReferences, accountOwnerRef(owner))
	}
	return true
}

func userOwnerRef(o secrets.Owner) metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: authv1alpha1.GroupVersion.String(), Kind: o.Kind, Name: o.Name, UID: o.UID}
}

func accountOwnerRef(o secrets.Owner) metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: o.Kind, Name: o.Name, UID: o.UID}
}

func (s *Store) meta(ref secrets.Ref, sec *corev1.Secret) secrets.Meta {
	m := secrets.Meta{Version: sec.ResourceVersion, Location: location(sec.Namespace, sec.Name)}
	for _, f := range sec.ManagedFields {
		if f.Time != nil && f.Time.After(m.UpdatedAt) {
			m.UpdatedAt = f.Time.Time
		}
	}
	switch {
	case ref.IsSystemManaged():
		o := s.systemOwner(sec, ref.Item)
		m.Owner = &o
	case !ref.System:
		m.Owner = accountOwner(sec)
	}
	return m
}

// fail is the *secrets.Error of an operation on ref.
func (s *Store) fail(op string, ref secrets.Ref, err error) error {
	ns := ref.Namespace
	if ref.System {
		ns = s.sysNS
	}
	return &secrets.Error{Op: op, Location: location(ns, ref.Name), Err: err}
}

// location names a Secret as meshi's other messages do.
func location(ns, name string) string { return "secret " + ns + "/" + name }

// cause maps an error of the API server or the transport to a cause of
// package secrets and records what it says about the backend's state.
// data are the values the request carried: a message that holds one is
// left out.
func (s *Store) cause(ctx context.Context, err error, data map[string][]byte) error {
	var c error
	answered := true
	switch {
	case apierrors.IsNotFound(err):
		c = secrets.ErrNotFound
	case apierrors.IsAlreadyExists(err):
		c = secrets.ErrExists
	case apierrors.IsConflict(err):
		c = fmt.Errorf("%w: the Secret changed", secrets.ErrConflict)
	case apierrors.IsForbidden(err):
		c = fmt.Errorf("%w: %s", secrets.ErrForbidden, err.Error())
	case apierrors.IsUnauthorized(err):
		c = fmt.Errorf("%w: the API server refused meshi's credentials: %s", secrets.ErrAuth, err.Error())
		s.setState(secrets.StateAuthFailed, "the Kubernetes API server refuses meshi's credentials")
		answered = false
	case apierrors.IsInvalid(err) || apierrors.IsBadRequest(err) || apierrors.IsRequestEntityTooLargeError(err):
		c = fmt.Errorf("%w: the API server refused the Secret: %s", secrets.ErrInvalid, refusal(err))
	case ctx.Err() != nil:
		// The caller gave up; that says nothing about the API server.
		return fmt.Errorf("%w: %w", secrets.ErrUnavailable, ctx.Err())
	default:
		c = fmt.Errorf("%w: %s", secrets.ErrUnavailable, err.Error())
		s.setState(secrets.StateUnavailable, "the Kubernetes API server does not answer: "+err.Error())
		answered = false
	}
	if answered {
		s.answered()
	}
	if leaks(c.Error(), data) {
		return fmt.Errorf("%w (the API server's message is left out: it holds a value)", unwrapSentinel(c))
	}
	return c
}

// refusal lists the fields an Invalid answer names, without the values
// the API server quotes.
func refusal(err error) string {
	var st apierrors.APIStatus
	if !errors.As(err, &st) || st.Status().Details == nil || len(st.Status().Details.Causes) == 0 {
		return string(apierrors.ReasonForError(err))
	}
	var parts []string
	for _, c := range st.Status().Details.Causes {
		parts = append(parts, c.Field+": "+string(c.Type))
	}
	return strings.Join(parts, ", ")
}

// leaks says whether msg holds one of the values (of at least 4 bytes).
func leaks(msg string, data map[string][]byte) bool {
	for _, v := range data {
		if len(v) >= 4 && strings.Contains(msg, string(v)) {
			return true
		}
	}
	return false
}

// unwrapSentinel returns the sentinel of package secrets that err wraps.
func unwrapSentinel(err error) error {
	for _, e := range []error{
		secrets.ErrNotFound, secrets.ErrExists, secrets.ErrConflict, secrets.ErrForbidden,
		secrets.ErrAuth, secrets.ErrInvalid, secrets.ErrUnavailable,
	} {
		if errors.Is(err, e) {
			return e
		}
	}
	return secrets.ErrUnavailable
}

// answered records that the API server answered.
func (s *Store) answered() { s.setState(secrets.StateAvailable, "") }

func (s *Store) setState(state, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != state {
		s.state, s.since = state, s.now()
	}
	s.message = message
}

func checkData(data map[string][]byte) error {
	for k := range data {
		if errs := validation.IsConfigMapKey(k); len(errs) > 0 {
			return fmt.Errorf("%w: key %q: %s", secrets.ErrInvalid, k, strings.Join(errs, "; "))
		}
	}
	return nil
}

// component is the System owner of an item: its first segment ("auth"
// for "auth/keyring").
func component(item string) string {
	c, _, _ := strings.Cut(item, "/")
	return c
}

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

func group(apiVersion string) string {
	gv, err := schema.ParseGroupVersion(apiVersion)
	if err != nil {
		return ""
	}
	return gv.Group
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
