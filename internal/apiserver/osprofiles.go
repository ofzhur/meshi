// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/osprofile"
)

// The sources of an OS profile: published in ump's storage, or your own.
// A profile is named by its source and its name.
const (
	profileSourcePublished = "published"
	profileSourceOwn       = "own"
)

// storageWait is how long a request waits for ump's storage: what the
// cache has is answered then, and the reading goes on for the next one.
const storageWait = 10 * time.Second

// OSProfile is a MeshiOSProfile, an OS profile of your own, as the API
// shows it.
type OSProfile struct {
	// Source is "own".
	Source      string   `json:"source"`
	Namespace   string   `json:"namespace"`
	Name        string   `json:"name"`
	YAML        string   `json:"yaml"`
	OS          string   `json:"os"`
	Family      string   `json:"family"`
	Archs       []string `json:"archs"`
	Description string   `json:"description"`
	// Valid is what meshi's last check said; Checked says that it was of
	// this YAML.
	Valid   OSProfileValid `json:"valid"`
	Checked bool           `json:"checked"`
	// Installable says whether meshi installs the profile; Reason says
	// why not.
	Installable bool   `json:"installable"`
	Reason      string `json:"reason"`
	// KeepReason says why the profile's system cannot take the place of
	// another one while the data stays (the way keep), in ump's words; ""
	// when it can.
	KeepReason string `json:"keepReason"`
}

// OSProfileValid is the condition Valid of a profile: True, False or
// Unknown, with its reason and message. Before the first check it is
// Unknown without a reason.
type OSProfileValid struct {
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// OSProfileList is the answer of GET /api/v1/osprofiles.
type OSProfileList struct {
	Items []OSProfile `json:"items"`
}

// PublishedProfile is a profile of the catalogue of ump's storage.
type PublishedProfile struct {
	// Source is "published".
	Source      string   `json:"source"`
	Name        string   `json:"name"`
	OS          string   `json:"os"`
	Family      string   `json:"family"`
	Archs       []string `json:"archs"`
	Description string   `json:"description"`
	// Offered says that meshi offers the profile itself.
	Offered bool `json:"offered"`
	// Problem says why meshi, or the ump in it, cannot install the
	// profile, as far as the catalogue tells; "" when nothing is known.
	Problem string `json:"problem"`
	// Installable says whether meshi installs the profile; Reason says
	// why not: the problem where there is one, else what ump's
	// installation check says.
	Installable bool   `json:"installable"`
	Reason      string `json:"reason"`
	// KeepReason says why the profile's system cannot take the place of
	// another one while the data stays (the way keep), in ump's words; ""
	// when it can.
	KeepReason string `json:"keepReason"`
}

// OSProfileCatalogue is the answer of GET /api/v1/osprofile-catalogue.
type OSProfileCatalogue struct {
	// Storage is the base URL of ump's storage.
	Storage string `json:"storage"`
	// Builtin says that the storage has no index and the list is the one
	// meshi's ump was built with.
	Builtin bool `json:"builtin"`
	// FetchedAt is when the list was read; null when it never was.
	FetchedAt *time.Time `json:"fetchedAt"`
	// Error is why the last reading failed; the list is then the one read
	// before, or empty.
	Error    string             `json:"error"`
	Profiles []PublishedProfile `json:"profiles"`
}

// PublishedProfileFile is the answer of GET
// /api/v1/osprofile-catalogue/{name}.
type PublishedProfileFile struct {
	Source string `json:"source"`
	Name   string `json:"name"`
	// YAML is the file as the storage has it; "" when meshi cannot read
	// it.
	YAML string `json:"yaml"`
	// Problem says why meshi, or the ump in it, cannot read or install
	// it; "" when it can.
	Problem string `json:"problem"`
}

// osProfileCreate is the body of POST /api/v1/osprofiles.
type osProfileCreate struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	YAML      string `json:"yaml"`
}

// osProfilePatch is the body of PATCH
// /api/v1/osprofiles/{namespace}/{name}: the YAML, replaced whole.
type osProfilePatch struct {
	YAML Optional[string] `json:"yaml"`
}

// osProfileRef names a profile of your own in messages.
func osProfileRef(ns, name string) string { return "meshiosprofile " + ns + "/" + name }

// NewOSProfile is the API's view of a MeshiOSProfile.
func NewOSProfile(p *v1alpha1.MeshiOSProfile) OSProfile {
	out := OSProfile{
		Source: profileSourceOwn, Namespace: p.Namespace, Name: p.Name, YAML: p.Spec.YAML,
		OS: p.Status.OS, Family: p.Status.Family, Archs: append([]string{}, p.Status.Archs...), Description: p.Status.Description,
		Valid: OSProfileValid{Status: string(metav1.ConditionUnknown)},
	}
	if c := meta.FindStatusCondition(p.Status.Conditions, v1alpha1.ConditionValid); c != nil {
		out.Valid = OSProfileValid{Status: string(c.Status), Reason: c.Reason, Message: c.Message}
		out.Checked = p.Status.ObservedGeneration == p.Generation
	}
	return out
}

// getOSProfile reads a profile of your own from r: the cache to show it,
// the API server to write it, as a change made just before may not be in
// the cache yet.
func getOSProfile(ctx context.Context, r client.Reader, ns, name string) (*v1alpha1.MeshiOSProfile, error) {
	var p v1alpha1.MeshiOSProfile
	if err := r.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &p); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, errNotFound("%s not found", osProfileRef(ns, name))
		}
		return nil, fmt.Errorf("reading %s: %w", osProfileRef(ns, name), err)
	}
	return &p, nil
}

// handleListOSProfiles answers the profiles of your own in the
// namespaces where the principal holds inventory.read.
func (s *Server) handleListOSProfiles(w http.ResponseWriter, r *http.Request) error {
	var l v1alpha1.MeshiOSProfileList
	if err := listScope(r).list(r.Context(), s.opts.Client, &l); err != nil {
		return fmt.Errorf("listing meshiosprofiles: %w", err)
	}
	sort.Slice(l.Items, func(i, j int) bool {
		a, b := &l.Items[i], &l.Items[j]
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.Name < b.Name
	})
	// the list waits for ump's storage once, not once per profile
	ctx, cancel := context.WithTimeout(r.Context(), storageWait)
	defer cancel()
	out := OSProfileList{Items: make([]OSProfile, 0, len(l.Items))}
	for i := range l.Items {
		out.Items = append(out.Items, s.osProfileAnswer(ctx, &l.Items[i]))
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) handleGetOSProfile(w http.ResponseWriter, r *http.Request) error {
	p, err := getOSProfile(r.Context(), s.opts.Client, r.PathValue("namespace"), r.PathValue("name"))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), storageWait)
	defer cancel()
	writeJSON(w, http.StatusOK, s.osProfileAnswer(ctx, p))
	return nil
}

// checkRequested says whether a write asks for a check only
// (?dryRun=true): everything the write does happens but the storing, and
// the request leaves no api.write event. Any other value than true and
// false is refused, so that a mistyped one never writes.
func checkRequested(w http.ResponseWriter, r *http.Request) (bool, error) {
	switch v := r.URL.Query().Get("dryRun"); v {
	case "", "false":
		return false, nil
	case "true":
		setAuditSkipped(w)
		return true, nil
	default:
		return false, errBadRequest("dryRun: must be true or false, not %q", v)
	}
}

// checkOSProfileYAML checks the YAML of the profile NAME as far as that
// goes without ump's storage; the profile controller, or a check, says
// the rest.
func checkOSProfileYAML(p *problems, name, yaml string) {
	if yaml == "" {
		p.add("yaml", "is required: the profile, as ump writes it")
		return
	}
	if _, err := osprofile.Parse(name, yaml); err != nil {
		p.add("yaml", "%s", err)
	}
}

// answerCheck answers a check (?dryRun=true) of a profile: the object the
// write would leave, with what ump says of it, the storage's named
// entries included.
func (s *Server) answerCheck(w http.ResponseWriter, r *http.Request, p *v1alpha1.MeshiOSProfile) {
	ctx, cancel := context.WithTimeout(r.Context(), storageWait)
	defer cancel()
	v := osprofile.Check(ctx, s.opts.Profiles, p.Name, p.Spec.YAML)
	out := s.osProfileAnswer(ctx, p)
	out.OS, out.Family, out.Archs, out.Description = v.Summary.OS, v.Summary.Family, append([]string{}, v.Summary.Archs...), v.Summary.Description
	out.Valid = OSProfileValid{Status: string(v.Status), Reason: v.Reason, Message: v.Message}
	out.Checked = true
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateOSProfile(w http.ResponseWriter, r *http.Request) error {
	check, err := checkRequested(w, r)
	if err != nil {
		return err
	}
	var in osProfileCreate
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	if in.Namespace == "" {
		in.Namespace = s.opts.DefaultNamespace
	}
	// The route needs accounts.write in some namespace; the profile needs
	// it in its own.
	if err := s.require(r, authz.AccountsWrite, in.Namespace); err != nil {
		return err
	}
	var p problems
	s.checkNewNamespace(&p, in.Namespace, "the profile")
	if in.Name == "" {
		p.add("name", "is required")
	} else if err := osprofile.CheckName(in.Name); err != nil {
		p.add("name", "%s", err)
	} else {
		checkOSProfileYAML(&p, in.Name, in.YAML)
	}
	if err := p.err(); err != nil {
		return err
	}

	ctx, cancel := writeContext(r)
	defer cancel()
	obj := &v1alpha1.MeshiOSProfile{
		ObjectMeta: metav1.ObjectMeta{Namespace: in.Namespace, Name: in.Name},
		Spec:       v1alpha1.MeshiOSProfileSpec{YAML: in.YAML},
	}
	var opts []client.CreateOption
	if check {
		opts = append(opts, client.DryRunAll)
	}
	if err := s.opts.Client.Create(ctx, obj, opts...); err != nil {
		if apierrors.IsAlreadyExists(err) {
			return errConflict("%s already exists", osProfileRef(in.Namespace, in.Name))
		}
		return fmt.Errorf("creating %s: %w", osProfileRef(in.Namespace, in.Name), err)
	}
	if check {
		s.answerCheck(w, r, obj)
		return nil
	}
	s.opts.Log.Info("OS profile created", "profile", in.Namespace+"/"+in.Name, "by", principalOf(r))
	answerCtx, answered := context.WithTimeout(r.Context(), storageWait)
	defer answered()
	writeJSON(w, http.StatusCreated, s.osProfileAnswer(answerCtx, obj))
	return nil
}

func (s *Server) handlePatchOSProfile(w http.ResponseWriter, r *http.Request) error {
	check, err := checkRequested(w, r)
	if err != nil {
		return err
	}
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	var in osProfilePatch
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	var p problems
	checkOSProfileYAML(&p, name, in.YAML.Value)
	if err := p.err(); err != nil {
		return err
	}

	ctx, cancel := writeContext(r)
	defer cancel()
	var opts []client.PatchOption
	if check {
		opts = append(opts, client.DryRunAll)
	}
	obj, err := s.patchOSProfile(ctx, ns, name, in.YAML.Value, opts...)
	if err != nil {
		return err
	}
	if check {
		s.answerCheck(w, r, obj)
		return nil
	}
	s.opts.Log.Info("OS profile changed", "profile", ns+"/"+name, "by", principalOf(r))
	answerCtx, answered := context.WithTimeout(r.Context(), storageWait)
	defer answered()
	writeJSON(w, http.StatusOK, s.osProfileAnswer(answerCtx, obj))
	return nil
}

// patchOSProfile gives a profile the YAML. The patch holds what differs
// from the profile as it was read, so it is read past the cache, and the
// patch holds only if nobody changed the profile meanwhile: made from an
// older one, it could lack the very change, or store another text than
// the answer shows. On a conflict it reads the profile again and retries.
func (s *Server) patchOSProfile(ctx context.Context, ns, name, yaml string, opts ...client.PatchOption) (*v1alpha1.MeshiOSProfile, error) {
	var p *v1alpha1.MeshiOSProfile
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		var err error
		if p, err = getOSProfile(ctx, s.reader, ns, name); err != nil {
			return err
		}
		before := p.DeepCopy()
		p.Spec.YAML = yaml
		if err := s.opts.Client.Patch(ctx, p, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}), opts...); err != nil {
			return fmt.Errorf("changing %s: %w", osProfileRef(ns, name), err)
		}
		return nil
	})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, errNotFound("%s not found", osProfileRef(ns, name))
		}
		if apierrors.IsConflict(err) {
			return nil, errConflict("%s keeps changing; try again", osProfileRef(ns, name))
		}
		return nil, err
	}
	return p, nil
}

func (s *Server) handleDeleteOSProfile(w http.ResponseWriter, r *http.Request) error {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	p, err := getOSProfile(r.Context(), s.reader, ns, name)
	if err != nil {
		return err
	}
	ctx, cancel := writeContext(r)
	defer cancel()
	var opts []client.DeleteOption
	if p.UID != "" {
		opts = append(opts, client.Preconditions{UID: &p.UID})
	}
	if err := s.opts.Client.Delete(ctx, p, opts...); err != nil {
		if apierrors.IsNotFound(err) {
			return errNotFound("%s not found", osProfileRef(ns, name))
		}
		if apierrors.IsConflict(err) {
			return errConflict("%s was replaced meanwhile; try again", osProfileRef(ns, name))
		}
		return fmt.Errorf("deleting %s: %w", osProfileRef(ns, name), err)
	}
	s.opts.Log.Info("OS profile deleted", "profile", ns+"/"+name, "by", principalOf(r))
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// handleOSProfileCatalogue answers the profiles ump's storage publishes:
// 200 also when the storage cannot be read, with the error and the list
// read before, if there is one.
func (s *Server) handleOSProfileCatalogue(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := context.WithTimeout(r.Context(), storageWait)
	defer cancel()
	snap := s.opts.Profiles.Catalogue(ctx)
	out := OSProfileCatalogue{Storage: s.opts.Profiles.URL(), Profiles: []PublishedProfile{}}
	if snap.Err != nil {
		out.Error = snap.Err.Error()
	}
	if !snap.FetchedAt.IsZero() {
		at := snap.FetchedAt.UTC()
		out.FetchedAt = &at
	}
	if snap.Catalogue != nil {
		out.Builtin = snap.Catalogue.Builtin
	}
	for _, e := range osprofile.Entries(snap.Catalogue) {
		installable, reason := s.publishedInstallable(ctx, e)
		out.Profiles = append(out.Profiles, PublishedProfile{
			Source: profileSourcePublished, Name: e.Name, OS: e.OS, Family: e.Family, Archs: append([]string{}, e.Archs...),
			Description: e.Description, Offered: e.Offered, Problem: e.Problem, Installable: installable, Reason: reason,
			KeepReason: disks.Needs{OS: e.OS, Family: e.Family}.NoKeep(),
		})
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// handlePublishedProfile answers a published profile's file as the
// storage has it.
func (s *Server) handlePublishedProfile(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := context.WithTimeout(r.Context(), storageWait)
	defer cancel()
	v, err := s.opts.Profiles.View(ctx, r.PathValue("name"))
	switch {
	case errors.Is(err, osprofile.ErrNotFound):
		return errNotFound("%s", err)
	case err != nil:
		return newError(http.StatusServiceUnavailable, CodeUnavailable, "%s", err)
	}
	writeJSON(w, http.StatusOK, PublishedProfileFile{Source: profileSourcePublished, Name: v.Name, YAML: v.YAML, Problem: v.Problem})
	return nil
}
