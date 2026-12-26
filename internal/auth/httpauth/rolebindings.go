// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/controllers"
)

// Sources of a role binding, RoleBinding.Source.
const (
	// SourceAPI is a MeshiRoleBinding last written through meshi's API.
	SourceAPI = "api"
	// SourceConfiguration is a binding of auth.yaml (or the bootstrap
	// binding): read-only in the API.
	SourceConfiguration = authz.SourceConfiguration
	// SourceKubernetes is a MeshiRoleBinding last written by another
	// field manager: kubectl, a GitOps tool.
	SourceKubernetes = "kubernetes"
)

// RoleBinding is a role binding as the administration pages show it.
type RoleBinding struct {
	Name        string `json:"name"`
	Role        string `json:"role"`
	Description string `json:"description"`
	// Source is api, configuration or kubernetes.
	Source string `json:"source"`
	// Namespaces are namespace names, or ["*"] for all.
	Namespaces []string               `json:"namespaces"`
	Subjects   []authv1alpha1.Subject `json:"subjects"`
	ExpiresAt  *time.Time             `json:"expiresAt"`
	// Expired says that the binding gives nothing any more.
	Expired bool `json:"expired"`
	// Warnings are what may be a mistake: a user or a provider that does
	// not exist.
	Warnings        []string `json:"warnings"`
	ResourceVersion string   `json:"resourceVersion"`
	// YAML is the binding as a MeshiRoleBinding manifest (GET of one
	// binding).
	YAML string `json:"yaml,omitempty"`
}

// RoleBindingList is the answer of GET /api/v1/rolebindings.
type RoleBindingList struct {
	Items []RoleBinding `json:"items"`
}

// roleBindingRequest is POST /api/v1/rolebindings (with the name) and
// PUT /api/v1/rolebindings/{name} (with the resourceVersion read).
type roleBindingRequest struct {
	Name            string                 `json:"name,omitempty"`
	Role            string                 `json:"role"`
	Namespaces      []string               `json:"namespaces"`
	Subjects        []authv1alpha1.Subject `json:"subjects"`
	Description     string                 `json:"description,omitempty"`
	ExpiresAt       *time.Time             `json:"expiresAt,omitempty"`
	ResourceVersion string                 `json:"resourceVersion,omitempty"`
}

// spec is the request's MeshiRoleBindingSpec.
func (in *roleBindingRequest) spec() authv1alpha1.MeshiRoleBindingSpec {
	spec := authv1alpha1.MeshiRoleBindingSpec{
		Role:        in.Role,
		Namespaces:  slices.Clone(in.Namespaces),
		Subjects:    slices.Clone(in.Subjects),
		Description: strings.TrimSpace(in.Description),
	}
	if in.ExpiresAt != nil {
		t := metav1.NewTime(in.ExpiresAt.UTC().Truncate(time.Second))
		spec.ExpiresAt = &t
	}
	return spec
}

// bindingObject is a MeshiRoleBinding of meshi's namespace.
func (s *Service) bindingObject(name string, spec authv1alpha1.MeshiRoleBindingSpec) *authv1alpha1.MeshiRoleBinding {
	return &authv1alpha1.MeshiRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: s.ns, Name: name},
		Spec:       spec,
	}
}

// bindingSource is the source of a MeshiRoleBinding: api when its last
// write of metadata or spec was meshi's, kubernetes otherwise (also when
// it carries no managedFields).
func bindingSource(obj *authv1alpha1.MeshiRoleBinding) string {
	if m := controllers.WrittenBy(obj); m != "" && slices.Contains(controllers.OwnManagers(), m) {
		return SourceAPI
	}
	return SourceKubernetes
}

// bindingView is what the answers of the bindings need besides the
// binding: who exists, the snapshot and the time.
type bindingView struct {
	users map[string]bool
	snap  *authz.Snapshot
	now   time.Time
}

// bindingView reads the users from the cache.
func (s *Service) bindingView(ctx context.Context) (*bindingView, error) {
	users, err := s.listUsers(ctx)
	if err != nil {
		return nil, err
	}
	v := &bindingView{users: make(map[string]bool, len(users)), snap: s.snapshot(), now: s.now()}
	for i := range users {
		if users[i].DeletionTimestamp == nil {
			v.users[users[i].Name] = true
		}
	}
	return v, nil
}

// bindingOf is b as the pages show it, with its source.
func (s *Service) bindingOf(b *authz.Binding, source string, v *bindingView) RoleBinding {
	out := RoleBinding{
		Name:            b.Name,
		Role:            string(b.Role),
		Description:     b.Description,
		Source:          source,
		Namespaces:      slices.Clone(b.Namespaces),
		Subjects:        slices.Clone(b.Subjects),
		Expired:         b.Expired(v.now),
		Warnings:        s.bindingWarnings(b, source, v),
		ResourceVersion: b.ResourceVersion,
	}
	if out.Namespaces == nil {
		out.Namespaces = []string{}
	}
	if out.Subjects == nil {
		out.Subjects = []authv1alpha1.Subject{}
	}
	if b.ExpiresAt != nil {
		t := b.ExpiresAt.UTC()
		out.ExpiresAt = &t
	}
	return out
}

// bindingWarnings are a binding's possible mistakes: a User subject that
// names no user (it gives nothing until the user is made), a provider
// the configuration does not have or whose users the subject cannot
// match, and a MeshiRoleBinding named like a binding of the
// configuration (both apply).
func (s *Service) bindingWarnings(b *authz.Binding, source string, v *bindingView) []string {
	out := []string{}
	add := func(w string) {
		if !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	if b.UserUID != "" {
		// The bootstrap binding: meshi's, matched by UID.
		return out
	}
	c := s.config()
	for _, sub := range b.Subjects {
		if sub.Kind == authv1alpha1.SubjectUser {
			if !v.users[sub.Name] {
				add("no user " + sub.Name)
			}
			continue
		}
		warning, err := c.CheckSubject(sub)
		switch {
		case err != nil:
			add(err.Error())
		case warning != "":
			add(warning)
		}
	}
	if source != SourceConfiguration && v.snap != nil && v.snap.Reserved(b.Name) {
		add("a binding of the configuration has the same name; both apply")
	}
	return out
}

// manifest is a MeshiRoleBinding as YAML, for GitOps.
func (s *Service) manifest(name string, spec authv1alpha1.MeshiRoleBindingSpec) (string, error) {
	m := struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"metadata"`
		Spec authv1alpha1.MeshiRoleBindingSpec `json:"spec"`
	}{APIVersion: authv1alpha1.GroupVersion.String(), Kind: "MeshiRoleBinding", Spec: spec}
	m.Metadata.Name, m.Metadata.Namespace = name, s.ns
	b, err := yaml.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("the manifest of binding %s: %w", name, err)
	}
	return string(b), nil
}

// specOf is the MeshiRoleBindingSpec of a binding of the configuration.
func specOf(b *authz.Binding) authv1alpha1.MeshiRoleBindingSpec {
	spec := authv1alpha1.MeshiRoleBindingSpec{
		Role:        string(b.Role),
		Namespaces:  slices.Clone(b.Namespaces),
		Subjects:    slices.Clone(b.Subjects),
		Description: b.Description,
	}
	if b.ExpiresAt != nil {
		t := metav1.NewTime(*b.ExpiresAt)
		spec.ExpiresAt = &t
	}
	return spec
}

// configurationBindings are the bindings of auth.yaml and the bootstrap
// binding, in their order.
func (s *Service) configurationBindings(snap *authz.Snapshot) []authz.Binding {
	if snap == nil {
		return s.config().Bindings()
	}
	var out []authz.Binding
	for _, b := range snap.Bindings() {
		if b.Source == authz.SourceConfiguration {
			out = append(out, b)
		}
	}
	return out
}

// bindingObjects lists the MeshiRoleBindings from the cache, by name.
func (s *Service) bindingObjects(ctx context.Context) ([]authv1alpha1.MeshiRoleBinding, error) {
	var l authv1alpha1.MeshiRoleBindingList
	if err := s.client.List(ctx, &l, client.InNamespace(s.ns)); err != nil {
		return nil, fmt.Errorf("listing role bindings: %w", err)
	}
	slices.SortFunc(l.Items, func(a, b authv1alpha1.MeshiRoleBinding) int { return strings.Compare(a.Name, b.Name) })
	return l.Items, nil
}

// handleListBindings answers GET /api/v1/rolebindings: the bindings of
// the configuration first, in their order, then the MeshiRoleBindings by
// name.
func (s *Service) handleListBindings(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	v, err := s.bindingView(ctx)
	if err != nil {
		return err
	}
	objs, err := s.bindingObjects(ctx)
	if err != nil {
		return err
	}
	cfg := s.configurationBindings(v.snap)
	out := RoleBindingList{Items: make([]RoleBinding, 0, len(cfg)+len(objs))}
	for i := range cfg {
		out.Items = append(out.Items, s.bindingOf(&cfg[i], SourceConfiguration, v))
	}
	for i := range objs {
		if objs[i].DeletionTimestamp != nil {
			continue
		}
		b := authz.BindingFromObject(&objs[i])
		out.Items = append(out.Items, s.bindingOf(&b, bindingSource(&objs[i]), v))
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// readBinding reads a MeshiRoleBinding: from the cache (else the API
// server), or from the API server with live; nil when there is none.
func (s *Service) readBinding(ctx context.Context, name string, live bool) (*authv1alpha1.MeshiRoleBinding, error) {
	obj := &authv1alpha1.MeshiRoleBinding{}
	key := client.ObjectKey{Namespace: s.ns, Name: name}
	var err error
	if live {
		err = s.reader.Get(ctx, key, obj)
	} else if err = s.client.Get(ctx, key, obj); apierrors.IsNotFound(err) {
		err = s.reader.Get(ctx, key, obj)
	}
	switch {
	case apierrors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("reading role binding %s: %w", name, err)
	case obj.DeletionTimestamp != nil:
		return nil, nil
	}
	return obj, nil
}

// handleGetBinding answers GET /api/v1/rolebindings/{name}: the
// MeshiRoleBinding of that name, else the binding of the configuration
// (the first, for the two bootstrap bindings), with its manifest.
func (s *Service) handleGetBinding(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	name := r.PathValue("name")
	v, err := s.bindingView(ctx)
	if err != nil {
		return err
	}
	var (
		out  RoleBinding
		spec authv1alpha1.MeshiRoleBindingSpec
	)
	obj, err := s.readBinding(ctx, name, false)
	if err != nil {
		return err
	}
	switch {
	case obj != nil:
		b := authz.BindingFromObject(obj)
		out, spec = s.bindingOf(&b, bindingSource(obj), v), obj.Spec
	default:
		var found *authz.Binding
		for _, b := range s.configurationBindings(v.snap) {
			if b.Name == name {
				found = &b
				break
			}
		}
		if found == nil {
			return errNotFound("no role binding %s", name)
		}
		out, spec = s.bindingOf(found, SourceConfiguration, v), specOf(found)
	}
	if out.YAML, err = s.manifest(name, spec); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// checkBindingRequest checks what CheckBindingChange does not: the
// shape (422 invalid), the subjects against the configuration (422
// invalid), and that every User subject names a user (422 unknown_user).
func (s *Service) checkBindingRequest(ctx context.Context, b *authz.Binding) error {
	if err := authz.ValidateBinding(b); err != nil {
		return errInvalid("%s", err.Error())
	}
	c := s.config()
	for _, sub := range b.Subjects {
		if sub.Kind == authv1alpha1.SubjectUser {
			continue
		}
		if _, err := c.CheckSubject(sub); err != nil {
			return errInvalid("%s", err.Error())
		}
	}
	for _, sub := range b.Subjects {
		if sub.Kind != authv1alpha1.SubjectUser {
			continue
		}
		u, err := s.cachedUser(ctx, sub.Name)
		if err != nil {
			return err
		}
		if u == nil {
			return &httpError{
				status: http.StatusUnprocessableEntity, code: authz.CodeUnknownUser,
				message: fmt.Sprintf("no user %s: a binding through the API names users that exist; make the user first", sub.Name),
			}
		}
	}
	return nil
}

// applyBinding gives the authorizer of this replica a binding the API
// wrote, at once; the informer brings it to the others.
func (s *Service) applyBinding(obj *authv1alpha1.MeshiRoleBinding, deleted bool) {
	type writer interface {
		UpsertRoleBinding(*authv1alpha1.MeshiRoleBinding)
		DeleteRoleBinding(string)
	}
	bw, ok := s.bindings.(writer)
	switch {
	case !ok:
	case deleted:
		bw.DeleteRoleBinding(obj.Name)
	default:
		bw.UpsertRoleBinding(obj)
	}
}

// bindingSpecJSON is a binding's spec in JSON, for the audit log, cut to
// controllers.MaxSpecDetail bytes.
func bindingSpecJSON(spec authv1alpha1.MeshiRoleBindingSpec) string {
	b, err := json.Marshal(spec)
	if err != nil {
		return ""
	}
	return audit.Truncate(string(b), controllers.MaxSpecDetail)
}

// errConfigurationBinding is the 409 of a change of a binding of the
// configuration.
func errConfigurationBinding(name string) error {
	return errConflict("binding %s is part of the configuration (auth.yaml); change it there", name)
}

// handleCreateBinding answers POST /api/v1/rolebindings: a
// MeshiRoleBinding (201), after the rules of section 4.4: no permission
// the caller lacks (403 escalation), no binding that names the caller
// (403 self_grant), user-admin in all namespaces only, no name of a
// binding of the configuration (409), User subjects that exist (422
// unknown_user), and the caller's second factor from now (accessProof). It
// records binding.created with the spec.
func (s *Service) handleCreateBinding(w http.ResponseWriter, r *http.Request) error {
	p, err := caller(r)
	if err != nil {
		return err
	}
	var in roleBindingRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	if in.ResourceVersion != "" {
		return errInvalid("resourceVersion: a new binding has none")
	}
	ctx := r.Context()
	snap, err := s.bindingsSnapshot()
	if err != nil {
		return err
	}
	obj := s.bindingObject(in.Name, in.spec())
	after := authz.BindingFromObject(obj)
	if err := s.checkBindingRequest(ctx, &after); err != nil {
		return err
	}
	users, err := s.listUsers(ctx)
	if err != nil {
		return err
	}
	if err := snap.CheckBindingChange(p, nil, &after, users, s.now()); err != nil {
		return err
	}
	if err := s.accessProof(r, p); err != nil {
		return err
	}
	if err := s.client.Create(ctx, obj, ownWrite); err != nil {
		return writeFailed(err, "role binding", in.Name)
	}
	s.applyBinding(obj, false)
	s.record(r, p, audit.BindingCreated, &audit.Target{Kind: "MeshiRoleBinding", Namespace: s.ns, Name: obj.Name}, "",
		map[string]string{"after": bindingSpecJSON(obj.Spec)})
	s.log.Info("role binding created", "binding", obj.Name, "role", obj.Spec.Role, "principal", p.Name)
	v, err := s.bindingView(ctx)
	if err != nil {
		return err
	}
	b := authz.BindingFromObject(obj)
	writeJSON(w, http.StatusCreated, s.bindingOf(&b, SourceAPI, v))
	return nil
}

// bindingFor reads the MeshiRoleBinding a change names, live: 409 for a
// binding of the configuration, 404 when there is none.
func (s *Service) bindingFor(ctx context.Context, snap *authz.Snapshot, name string) (*authv1alpha1.MeshiRoleBinding, error) {
	obj, err := s.readBinding(ctx, name, true)
	if err != nil {
		return nil, err
	}
	if obj == nil {
		if len(snap.Configuration(name)) > 0 {
			return nil, errConfigurationBinding(name)
		}
		return nil, errNotFound("no role binding %s", name)
	}
	return obj, nil
}

// handleUpdateBinding answers PUT /api/v1/rolebindings/{name}: the spec
// of a MeshiRoleBinding, at the resourceVersion read (409 when it
// changed since), after the rules of a creation for the binding as it is
// and as it would be. It records binding.updated with the spec before
// and after.
func (s *Service) handleUpdateBinding(w http.ResponseWriter, r *http.Request) error {
	p, err := caller(r)
	if err != nil {
		return err
	}
	name := r.PathValue("name")
	var in roleBindingRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	switch {
	case in.Name != "" && in.Name != name:
		return errInvalid("a binding's name cannot change")
	case in.ResourceVersion == "":
		return errInvalid("resourceVersion: the version that was read is required")
	}
	ctx := r.Context()
	snap, err := s.bindingsSnapshot()
	if err != nil {
		return err
	}
	obj, err := s.bindingFor(ctx, snap, name)
	if err != nil {
		return err
	}
	if obj.ResourceVersion != in.ResourceVersion {
		return errConflict("role binding %s changed since it was read; read it again", name)
	}
	updated := obj.DeepCopy()
	updated.Spec = in.spec()
	if equality.Semantic.DeepEqual(obj.Spec, updated.Spec) {
		v, err := s.bindingView(ctx)
		if err != nil {
			return err
		}
		b := authz.BindingFromObject(obj)
		writeJSON(w, http.StatusOK, s.bindingOf(&b, bindingSource(obj), v))
		return nil
	}
	before, after := authz.BindingFromObject(obj), authz.BindingFromObject(updated)
	if err := s.checkBindingRequest(ctx, &after); err != nil {
		return err
	}
	users, err := s.listUsers(ctx)
	if err != nil {
		return err
	}
	if err := snap.CheckBindingChange(p, &before, &after, users, s.now()); err != nil {
		return err
	}
	if err := s.accessProof(r, p); err != nil {
		return err
	}
	if err := s.client.Update(ctx, updated, ownWrite); err != nil {
		return writeFailed(err, "role binding", name)
	}
	s.applyBinding(updated, false)
	s.record(r, p, audit.BindingUpdated, &audit.Target{Kind: "MeshiRoleBinding", Namespace: s.ns, Name: name}, "",
		map[string]string{"before": bindingSpecJSON(obj.Spec), "after": bindingSpecJSON(updated.Spec)})
	s.log.Info("role binding updated", "binding", name, "role", updated.Spec.Role, "principal", p.Name)
	v, err := s.bindingView(ctx)
	if err != nil {
		return err
	}
	b := authz.BindingFromObject(updated)
	writeJSON(w, http.StatusOK, s.bindingOf(&b, SourceAPI, v))
	return nil
}

// handleDeleteBinding answers DELETE /api/v1/rolebindings/{name}: not a
// binding that names the caller (403 self_grant), not the last that
// gives an enabled user access.manage (409 last_user_admin). It records
// binding.deleted with the spec.
func (s *Service) handleDeleteBinding(w http.ResponseWriter, r *http.Request) error {
	p, err := caller(r)
	if err != nil {
		return err
	}
	name := r.PathValue("name")
	ctx := r.Context()
	snap, err := s.bindingsSnapshot()
	if err != nil {
		return err
	}
	obj, err := s.bindingFor(ctx, snap, name)
	if err != nil {
		return err
	}
	before := authz.BindingFromObject(obj)
	users, err := s.listUsers(ctx)
	if err != nil {
		return err
	}
	if err := snap.CheckBindingChange(p, &before, nil, users, s.now()); err != nil {
		return err
	}
	if err := s.deleteMarked(ctx, obj, p.Name); err != nil {
		return writeFailed(err, "role binding", name)
	}
	s.applyBinding(obj, true)
	s.record(r, p, audit.BindingDeleted, &audit.Target{Kind: "MeshiRoleBinding", Namespace: s.ns, Name: name}, "",
		map[string]string{"before": bindingSpecJSON(obj.Spec)})
	s.log.Info("role binding deleted", "binding", name, "principal", p.Name)
	w.WriteHeader(http.StatusNoContent)
	return nil
}
