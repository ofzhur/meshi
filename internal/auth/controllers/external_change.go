// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
)

// FieldManager is the field manager of the writes of meshi's API to
// MeshiUsers and MeshiRoleBindings.
const FieldManager = "meshi"

// AnnotationDeletedBy is set by meshi's API on a MeshiUser or
// MeshiRoleBinding just before it deletes it, to the principal's name:
// a deletion leaves no field manager behind, and this tells
// ExternalChange that the deletion is meshi's.
const AnnotationDeletedBy = authv1alpha1.Group + "/deleted-by"

// OwnManagers are the field managers whose writes are meshi's own:
// FieldManager, and the name of the running program, which the API
// server records for writes that name no field manager (sign-ins,
// local's controller).
func OwnManagers() []string {
	out := []string{FieldManager}
	if len(os.Args) > 0 && os.Args[0] != "" {
		if p := filepath.Base(os.Args[0]); p != FieldManager {
			out = append(out, p)
		}
	}
	return out
}

// WrittenBy is the field manager of the newest write of obj's metadata
// or spec (managedFields not of a subresource): "" when obj has none.
// managedFields record times to the second: of two writes within one
// second, the entry listed last counts.
func WrittenBy(obj metav1.Object) string {
	manager := ""
	var newest metav1.Time
	for _, mf := range obj.GetManagedFields() {
		if mf.Subresource != "" {
			continue
		}
		var t metav1.Time
		if mf.Time != nil {
			t = *mf.Time
		}
		if manager == "" || !t.Before(&newest) {
			manager, newest = mf.Manager, t
		}
	}
	return manager
}

// InformerSource gives the informers of the manager's cache
// (mgr.GetCache()).
type InformerSource interface {
	GetInformer(ctx context.Context, obj client.Object, opts ...cache.InformerGetOption) (cache.Informer, error)
}

// ExternalChangeOptions configure an ExternalChange.
type ExternalChangeOptions struct {
	// Namespace is meshi's own namespace; objects elsewhere are ignored.
	// Required.
	Namespace string
	// Informers are the manager's cache, which watches MeshiUsers and
	// MeshiRoleBindings in Namespace with their managedFields. Required.
	Informers InformerSource
	// Managers are meshi's own field managers; nil is OwnManagers().
	Managers []string
	// Recorder receives the auth.external-change events. Required.
	Recorder audit.Recorder
	// Log gets a line for each change.
	Log logr.Logger
}

// ExternalChange records auth.external-change for every MeshiUser and
// MeshiRoleBinding created, changed or deleted outside meshi's API: by a
// field manager that is not meshi's (kubectl, a GitOps tool), with the
// spec before and after. Writes of the status alone are not changes.
// Deletions name no field manager; one without meshi's
// AnnotationDeletedBy is recorded with the actor "kubernetes:unknown".
// Setting that annotation outside meshi's API is itself recorded, as a
// change of the annotations.
// It runs on the leader, from the moment it is elected: objects that
// exist then are not changes.
type ExternalChange struct {
	ns        string
	informers InformerSource
	managers  []string
	rec       audit.Recorder
	log       logr.Logger

	mu sync.Mutex
	// deleting are the objects whose deletion was recorded (or found to
	// be meshi's) when their deletionTimestamp appeared; the delete event
	// that follows is not recorded again.
	deleting map[types.UID]bool
}

// NewExternalChange makes the runnable.
func NewExternalChange(opts ExternalChangeOptions) (*ExternalChange, error) {
	switch {
	case opts.Namespace == "":
		return nil, errors.New("controllers: ExternalChangeOptions.Namespace is required")
	case opts.Informers == nil:
		return nil, errors.New("controllers: ExternalChangeOptions.Informers is required")
	case opts.Recorder == nil:
		return nil, errors.New("controllers: ExternalChangeOptions.Recorder is required")
	}
	if opts.Managers == nil {
		opts.Managers = OwnManagers()
	}
	if opts.Log.GetSink() == nil {
		opts.Log = logr.Discard()
	}
	return &ExternalChange{
		ns: opts.Namespace, informers: opts.Informers, managers: slices.Clone(opts.Managers),
		rec: opts.Recorder, log: opts.Log, deleting: map[types.UID]bool{},
	}, nil
}

// NeedLeaderElection is true: one replica records the changes.
func (e *ExternalChange) NeedLeaderElection() bool { return true }

// Start watches the MeshiUsers and MeshiRoleBindings until ctx ends.
func (e *ExternalChange) Start(ctx context.Context) error {
	var regs []func()
	defer func() {
		for _, remove := range regs {
			remove()
		}
	}()
	for _, obj := range []client.Object{&authv1alpha1.MeshiUser{}, &authv1alpha1.MeshiRoleBinding{}} {
		inf, err := e.informers.GetInformer(ctx, obj)
		if err != nil {
			return fmt.Errorf("controllers: the informer of %T: %w", obj, err)
		}
		reg, err := inf.AddEventHandler(e.Handler())
		if err != nil {
			return fmt.Errorf("controllers: watching %T: %w", obj, err)
		}
		regs = append(regs, func() { _ = inf.RemoveEventHandler(reg) })
	}
	<-ctx.Done()
	return nil
}

// Handler is the informer event handler of MeshiUsers and
// MeshiRoleBindings. Start adds it; tests call it directly.
func (e *ExternalChange) Handler() toolscache.ResourceEventHandler {
	return toolscache.ResourceEventHandlerDetailedFuncs{
		AddFunc: func(obj any, initial bool) {
			if !initial {
				e.Added(obj)
			}
		},
		UpdateFunc: e.Updated,
		DeleteFunc: e.Deleted,
	}
}

// Change parts, in the event's details ("fields").
const (
	partSpec        = "spec"
	partLabels      = "labels"
	partAnnotations = "annotations"
	partFinalizers  = "finalizers"
	partDeletion    = "deletion"
)

// kindOf is the kind and the spec of obj; ok false for other objects.
func kindOf(obj any) (o client.Object, kind string, spec any, ok bool) {
	switch v := obj.(type) {
	case *authv1alpha1.MeshiUser:
		return v, "MeshiUser", v.Spec, true
	case *authv1alpha1.MeshiRoleBinding:
		return v, "MeshiRoleBinding", v.Spec, true
	}
	return nil, "", nil, false
}

// own says whether manager is one of meshi's.
func (e *ExternalChange) own(manager string) bool {
	return slices.Contains(e.managers, manager)
}

// Added records an object made outside meshi's API.
func (e *ExternalChange) Added(obj any) {
	o, kind, spec, ok := kindOf(obj)
	if !ok || o.GetNamespace() != e.ns {
		return
	}
	manager := WrittenBy(o)
	if e.own(manager) {
		return
	}
	e.record(o, kind, "created", manager, []string{partSpec}, nil, spec)
}

// Updated records a change of the spec, labels, annotations, finalizers
// or a deletion that starts, made outside meshi's API.
func (e *ExternalChange) Updated(oldObj, newObj any) {
	oldO, kind, oldSpec, ok := kindOf(oldObj)
	newO, _, newSpec, ok2 := kindOf(newObj)
	if !ok || !ok2 || newO.GetNamespace() != e.ns {
		return
	}
	var parts []string
	if !equality.Semantic.DeepEqual(oldSpec, newSpec) {
		parts = append(parts, partSpec)
	}
	if !equality.Semantic.DeepEqual(oldO.GetLabels(), newO.GetLabels()) {
		parts = append(parts, partLabels)
	}
	if !equality.Semantic.DeepEqual(oldO.GetAnnotations(), newO.GetAnnotations()) {
		parts = append(parts, partAnnotations)
	}
	if !slices.Equal(oldO.GetFinalizers(), newO.GetFinalizers()) {
		parts = append(parts, partFinalizers)
	}
	deletion := oldO.GetDeletionTimestamp() == nil && newO.GetDeletionTimestamp() != nil
	if deletion {
		parts = append(parts, partDeletion)
		e.mu.Lock()
		e.deleting[newO.GetUID()] = true
		e.mu.Unlock()
	}
	if len(parts) == 0 {
		return
	}
	manager := changedBy(oldO.GetManagedFields(), newO.GetManagedFields())
	if manager == "" && !deletion {
		// The same manager wrote the same fields again within the second
		// its entry records: the newest entry is the writer's. A deletion
		// changes no entry and names no manager.
		manager = WrittenBy(newO)
	}
	switch {
	case manager != "" && e.own(manager):
		return
	case manager == "" && newO.GetAnnotations()[AnnotationDeletedBy] != "":
		// A deletion through meshi's API.
		return
	}
	what := "updated"
	if deletion {
		what = "deleted"
	}
	e.record(newO, kind, what, manager, parts, oldSpec, newSpec)
}

// Deleted records an object deleted outside meshi's API, unless its
// deletion was seen when it started.
func (e *ExternalChange) Deleted(obj any) {
	if t, ok := obj.(toolscache.DeletedFinalStateUnknown); ok {
		obj = t.Obj
	}
	o, kind, spec, ok := kindOf(obj)
	if !ok || o.GetNamespace() != e.ns {
		return
	}
	e.mu.Lock()
	seen := e.deleting[o.GetUID()]
	delete(e.deleting, o.GetUID())
	e.mu.Unlock()
	if seen || o.GetAnnotations()[AnnotationDeletedBy] != "" {
		return
	}
	e.record(o, kind, "deleted", "", []string{partDeletion}, spec, nil)
}

// changedBy is the field manager of the write that turned before into
// after (managedFields not of a subresource): the API server gives the
// writer's entry the time of the write, and adds the fields it set;
// another manager's entry only loses the fields the writer took over.
// So the writer's entry is new, has a new time or gained fields; failing
// that, it lost fields (the writer removed some of its own); failing
// that, it went away. "" when no entry changed.
func changedBy(before, after []metav1.ManagedFieldsEntry) string {
	key := func(mf metav1.ManagedFieldsEntry) string {
		return mf.Manager + "\x00" + string(mf.Operation) + "\x00" + mf.APIVersion
	}
	old := map[string]metav1.ManagedFieldsEntry{}
	for _, mf := range before {
		if mf.Subresource == "" {
			old[key(mf)] = mf
		}
	}
	manager, rank := "", 0
	var newest metav1.Time
	for _, mf := range after {
		if mf.Subresource != "" {
			continue
		}
		prev, had := old[key(mf)]
		delete(old, key(mf))
		r := 2
		switch {
		case !had || !prev.Time.Equal(mf.Time) || fieldsGained(fieldsOf(prev), fieldsOf(mf)):
		case bytes.Equal(fieldsOf(prev), fieldsOf(mf)):
			continue
		default:
			r = 1
		}
		var t metav1.Time
		if mf.Time != nil {
			t = *mf.Time
		}
		if r > rank || (r == rank && !t.Before(&newest)) {
			manager, rank, newest = mf.Manager, r, t
		}
	}
	if manager != "" {
		return manager
	}
	gone := make([]string, 0, len(old))
	for _, mf := range old {
		gone = append(gone, mf.Manager)
	}
	slices.Sort(gone)
	if len(gone) > 0 {
		return gone[0]
	}
	return ""
}

func fieldsOf(mf metav1.ManagedFieldsEntry) []byte {
	if mf.FieldsV1 == nil {
		return nil
	}
	return mf.FieldsV1.Raw
}

// fieldsGained says whether the field set after (FieldsV1 JSON) holds a
// field that before does not. A set that does not parse counts as
// gained when it differs.
func fieldsGained(before, after []byte) bool {
	var b, a map[string]any
	if json.Unmarshal(after, &a) != nil {
		return !bytes.Equal(before, after)
	}
	if len(before) == 0 {
		return len(a) > 0
	}
	if json.Unmarshal(before, &b) != nil {
		return !bytes.Equal(before, after)
	}
	return !fieldsWithin(a, b)
}

// fieldsWithin says whether every field of a is in b.
func fieldsWithin(a, b map[string]any) bool {
	for k, v := range a {
		bv, ok := b[k]
		if !ok {
			return false
		}
		am, aok := v.(map[string]any)
		bm, bok := bv.(map[string]any)
		if aok && len(am) > 0 && (!bok || !fieldsWithin(am, bm)) {
			return false
		}
	}
	return true
}

// record records auth.external-change and logs it.
func (e *ExternalChange) record(o client.Object, kind, what, manager string, parts []string, before, after any) {
	name := manager
	if name == "" {
		name = "unknown"
	}
	details := map[string]string{"change": what, "fields": strings.Join(parts, ",")}
	if before != nil {
		details["before"] = specJSON(before)
	}
	if after != nil {
		details["after"] = specJSON(after)
	}
	e.rec.Record(context.Background(), audit.Event{
		Event:   audit.ExternalChange,
		Outcome: audit.Success,
		Actor:   audit.Actor{Name: "kubernetes:" + audit.Truncate(name, 128), Kind: audit.KindKubernetes},
		Target:  &audit.Target{Kind: kind, Namespace: o.GetNamespace(), Name: o.GetName()},
		Details: details,
	})
	e.log.Info("a "+kind+" was changed outside meshi's API", "name", o.GetName(), "change", what,
		"fields", details["fields"], "fieldManager", name)
}

// MaxSpecDetail is the most bytes of a spec in an event's details; a
// longer spec is cut.
const MaxSpecDetail = 8 << 10

// specJSON is a spec as compact JSON, for the event's details, cut to
// MaxSpecDetail bytes.
func specJSON(spec any) string {
	b, err := json.Marshal(spec)
	if err != nil {
		return ""
	}
	return audit.Truncate(string(b), MaxSpecDetail)
}
