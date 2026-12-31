// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/profile"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/machineconfig"
	"github.com/ofzhur/meshi/internal/osprofile"
)

// HostInstall is one install of an operating system on a host
// (status.installs): what meshi installed, with which versions and which
// decision about the disks, who asked, and how it ended.
type HostInstall struct {
	OperationID   string `json:"operationID"`
	Profile       string `json:"profile"`
	ProfileSource string `json:"profileSource"`
	Hostname      string `json:"hostname"`
	// System is what the new system says it is; "" until it answered.
	System string `json:"system"`
	// Admin is the user meshi logs in as on the new system.
	Admin         string `json:"admin"`
	RescueVersion string `json:"rescueVersion"`
	ImageVersion  string `json:"imageVersion"`
	// Way is the way of the decision about the disks (erase, disks or
	// keep), and Decision its hash.
	Way      string `json:"way"`
	Decision string `json:"decision"`
	// Kept is how many volumes and partitions with data the way keep left
	// as they are, KeptRoot the folder the old system's files are in, where
	// they were kept too.
	Kept     int32  `json:"kept"`
	KeptRoot string `json:"keptRoot"`
	// OldSystem says that the server runs the system that it ran before the
	// install, or has it on its disks as it was.
	OldSystem  bool       `json:"oldSystem"`
	By         string     `json:"by"`
	StartedAt  *time.Time `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt"`
	// State is Running, Succeeded or Failed.
	State   string `json:"state"`
	Message string `json:"message"`
}

// DisksWritten is what the install that took the decision about the disks
// may write to (status.written): what a retry of a half-written install
// counts as its own.
type DisksWritten struct {
	OperationID string        `json:"operationID"`
	At          *time.Time    `json:"at"`
	Disks       []WrittenDisk `json:"disks"`
}

// WrittenDisk is a disk an install writes to, by its key in the look the
// decision was made from.
type WrittenDisk struct {
	Key   string `json:"key"`
	Model string `json:"model"`
	Size  int64  `json:"size"`
	// Use is system or erase.
	Use string `json:"use"`
}

// DisksAfterwards is the look after an install (status.afterwards):
// whether what was to stay is there.
type DisksAfterwards struct {
	OperationID string     `json:"operationID"`
	At          *time.Time `json:"at"`
	// Result is Passed, Failed or NotLooked.
	Result string `json:"result"`
	// Missing say what was to stay and is not there.
	Missing []string `json:"missing"`
}

// newInstalls converts status.installs, oldest first.
func newInstalls(h *v1alpha1.MeshiHost) []HostInstall {
	out := make([]HostInstall, 0, len(h.Status.Installs))
	for _, in := range h.Status.Installs {
		out = append(out, HostInstall{
			OperationID: in.OperationID, Profile: in.Profile, ProfileSource: in.ProfileSource, Hostname: in.Hostname,
			System: in.System, Admin: in.Admin, RescueVersion: in.RescueVersion, ImageVersion: in.ImageVersion,
			Way: in.Way, Decision: in.Decision, Kept: in.Kept, KeptRoot: in.KeptRoot, OldSystem: in.OldSystem, By: in.By, StartedAt: timePtr(in.StartedAt), FinishedAt: timePtr(in.FinishedAt),
			State: string(in.State), Message: in.Message,
		})
	}
	return out
}

// newDisksWritten converts status.written; nil without it.
func newDisksWritten(w *v1alpha1.DisksWritten) *DisksWritten {
	if w == nil {
		return nil
	}
	out := &DisksWritten{OperationID: w.OperationID, At: timePtr(&w.At), Disks: make([]WrittenDisk, 0, len(w.Disks))}
	for _, d := range w.Disks {
		out.Disks = append(out.Disks, WrittenDisk{Key: d.Key, Model: d.Model, Size: d.Size, Use: d.Use})
	}
	return out
}

// newDisksAfterwards converts status.afterwards; nil without it.
func newDisksAfterwards(a *v1alpha1.DisksAfterwards) *DisksAfterwards {
	if a == nil {
		return nil
	}
	return &DisksAfterwards{OperationID: a.OperationID, At: timePtr(&a.At), Result: string(a.Result), Missing: strs(a.Missing)}
}

// checkInstall refuses an install the API can tell will not work, before
// anything is written and without asking an ISP or the server: a host
// that is not listed or not ready, an account without what the install
// needs, a profile that is not there, does not fit the server or that
// ump's installer does not take, a machine configuration that Talos cannot
// have, or that is for another system, a decision about the disks that is
// not the one the person saw, or none on a server with something on its
// disks, and a Secret in the way of the one for the machine configuration.
// The host controller checks all of it again.
func (s *Server) checkInstall(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, in *actionRequest) error {
	title := v1alpha1.Title(h)
	switch {
	case v1alpha1.ComputePhase(h) == v1alpha1.HostMissing:
		return errConflict("%s does not list the server of %s; install needs it listed", accountRef(acct.Namespace, acct.Name), title)
	case v1alpha1.AwaitsAcquisition(h):
		return errConflict("%s is Pending: acquire or accept it first", title)
	case h.Status.DetailsUpdated == nil:
		return errConflict("%s is Pending: its details are not read yet: refresh it first", title)
	}
	if problem := v1alpha1.InstallProblem(h, acct); problem != "" {
		return errInvalid("action: %s", problem)
	}
	if err := s.checkInstallProfile(ctx, h, acct, in); err != nil {
		return err
	}
	if err := s.checkInstallDisks(ctx, h, in.Params); err != nil {
		return err
	}
	if in.MachineConfig == "" {
		return nil
	}
	return s.checkConfigSecret(ctx, h)
}

// checkInstallProfile refuses a profile that is not there, whose
// architectures lack the server's, or that ump's installer does not take
// for this host (osprofile.CheckInstall), and a machine configuration that
// does not go with it (checkMachineConfig). A storage that does not answer
// refuses nothing: the install's check reads the profile again.
func (s *Server) checkInstallProfile(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, in *actionRequest) error {
	ctx, cancel := context.WithTimeout(ctx, storageWait)
	defer cancel()
	params := in.Params
	name, source := params[v1alpha1.ParamProfile], v1alpha1.ProfileSourceOf(params)
	field := "params." + v1alpha1.ParamProfile
	var p *profile.Profile
	var archs []string
	if source == v1alpha1.ProfilePublished {
		if snap := s.opts.Profiles.Catalogue(ctx); snap.Catalogue != nil {
			e, ok := snap.Lookup(name)
			if !ok {
				return errInvalid("%s: ump's storage publishes no profile %s", field, name)
			}
			archs = e.Archs
		}
		f, err := s.opts.Profiles.Profile(ctx, name)
		switch {
		case errors.Is(err, osprofile.ErrNotFound), errors.Is(err, osprofile.ErrUnreadable):
			return errInvalid("%s: %s", field, err)
		case err != nil:
			return checkMachineConfig(in, "", "")
		}
		p = f.Profile
	} else {
		var err error
		if p, err = s.ownProfile(ctx, h.Namespace, name, field); err != nil {
			return err
		}
		archs = osprofile.Summarize(ctx, s.opts.Profiles, p).Archs
	}
	if arch := hostArch(h); arch != "" && len(archs) > 0 && !slices.Contains(archs, arch) {
		return errInvalid("%s: the profile %s/%s is for %s, and %s is %s", field, source, name, strings.Join(archs, ", "), v1alpha1.Title(h), arch)
	}
	if err := checkMachineConfig(in, p.OS, source+"/"+name); err != nil {
		return err
	}
	err := osprofile.CheckInstall(ctx, s.opts.Profiles, p, osprofile.InstallCheck{
		Provider: string(acct.Spec.Type), Hostname: params[v1alpha1.ParamHostname], Address: h.Status.Addresses.IPv4,
		MachineConfig: install.MachineConfig(in.MachineConfig), NetworkFromConfig: params[v1alpha1.ParamNetworkFromConfig] != "",
	})
	switch {
	case err == nil, errors.Is(err, osprofile.ErrStorage), errors.Is(err, osprofile.ErrEntries):
		return nil
	case errors.Is(err, install.ErrMachineConfigNetwork):
		field = "params." + v1alpha1.ParamNetworkFromConfig
	}
	return errInvalid("%s: %s", field, machineconfig.Words(err))
}

// ownProfile is a profile of your own, read; field names it in a refusal.
func (s *Server) ownProfile(ctx context.Context, ns, name, field string) (*profile.Profile, error) {
	var own v1alpha1.MeshiOSProfile
	if err := s.opts.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &own); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, errInvalid("%s: namespace %s has no MeshiOSProfile %s", field, ns, name)
		}
		return nil, fmt.Errorf("reading %s: %w", osProfileRef(ns, name), err)
	}
	p, err := osprofile.Parse(name, own.Spec.YAML)
	if err != nil {
		return nil, errInvalid("%s: %s", field, err)
	}
	return p, nil
}

// hostArch is the server's architecture: the one a login read, else the
// provider's; "" when neither is known.
func hostArch(h *v1alpha1.MeshiHost) string {
	if hw := h.Status.Hardware; hw != nil && hw.Arch != "" {
		return hw.Arch
	}
	return h.Status.Provider.Arch
}

// checkInstallDisks refuses an install whose decision about the disks is
// not the one the person saw (params.decision): taken back, another one,
// run out, changed since, or used by an operation that runs; one of the
// account's rule for new servers while the server does not wait in the
// rescue system; and one that keeps the data on a server that waits there,
// where nothing says that its old system shut down before
// (v1alpha1.WaitingKeepWhy). Without the
// param only a server whose disks look empty, and that nobody decided
// about, is installed on: the install makes the decision itself.
func (s *Server) checkInstallDisks(ctx context.Context, h *v1alpha1.MeshiHost, params map[string]string) error {
	kept, err := s.getHostDisks(ctx, h)
	if err != nil {
		return err
	}
	now, title, want := s.now(), v1alpha1.Title(h), params[v1alpha1.ParamDecision]
	var dec *v1alpha1.DiskDecision
	if kept != nil && !hostdisks.Void(h, kept.Spec.Decision) {
		dec = kept.Spec.Decision
	}
	v := hostdisks.Free(h, kept, now)
	switch {
	case hostdisks.Elsewhere(h, dec) && (want == "" || want == dec.Hash):
		return errConflict("%s", v1alpha1.RuleElsewhereText(h))
	case want == "" && dec != nil:
		return errConflict("%s", v1alpha1.DecidedText(h, dec, now))
	case want == "" && hostdisks.WrittenOver(h, kept):
		return errConflict("%s", v1alpha1.WrittenText(h))
	case want == "" && v.Reason != v1alpha1.DisksFreeBlank:
		return errConflict("%s", v1alpha1.UndecidedText(h))
	case want == "":
		return nil
	case dec == nil:
		return errConflict("the decision about the disks of %s was taken back: decide again", title)
	case dec.Hash != want:
		return errConflict("%s", v1alpha1.DecidedOtherText(h, dec, now))
	case v.Problem != "":
		return errConflict("the decision about the disks of %s cannot be read: %s", title, v.Problem)
	case v.State == v1alpha1.DecisionRunOut, v.State == v1alpha1.DecisionChanged:
		return errConflict("%s", v.Message)
	case dec.UsedBy != "" && installTakes(h, dec.UsedBy):
		return errConflict("an installation is under way on %s: cancel it first", title)
	}
	if v.Way == disks.WayKeep {
		if problem := v1alpha1.WaitingKeepProblem(h, hostdisks.HalfWritten(h, kept)); problem != "" {
			return errConflict("%s", problem)
		}
		return s.checkKeepProfile(ctx, h, params)
	}
	if v.Way == disks.WayDisks {
		needs, err := s.profileNeeds(ctx, h.Namespace, params[v1alpha1.ParamProfile], v1alpha1.ProfileSourceOf(params), "params.")
		if err != nil {
			return err
		}
		if profile.Family(needs.OS) == "talos" {
			return checkTalosDisks(h, dec)
		}
	}
	return nil
}

// checkKeepProfile refuses a profile whose system cannot take the place of
// another one while the data stays, in ump's words. A storage that does not
// answer refuses nothing here: the install's check asks again.
func (s *Server) checkKeepProfile(ctx context.Context, h *v1alpha1.MeshiHost, params map[string]string) error {
	needs, err := s.profileNeeds(ctx, h.Namespace, params[v1alpha1.ParamProfile], v1alpha1.ProfileSourceOf(params), "params.")
	if err != nil {
		return err
	}
	if why := needs.NoKeep(); why != "" {
		return errInvalid("params.%s: %s", v1alpha1.ParamProfile, why)
	}
	return nil
}

// planNeeds is what the profile of a plan's request asks of a decision;
// empty without one.
func (s *Server) planNeeds(ctx context.Context, ns, name, source string) (disks.Needs, error) {
	if source == "" {
		source = v1alpha1.ProfilePublished
	}
	switch {
	case source != v1alpha1.ProfilePublished && source != v1alpha1.ProfileOwn:
		return disks.Needs{}, errInvalid("%s: must be %s or %s", v1alpha1.ParamProfileSource, v1alpha1.ProfilePublished, v1alpha1.ProfileOwn)
	case name == "":
		return disks.Needs{}, nil
	}
	return s.profileNeeds(ctx, ns, name, source, "")
}

// profileNeeds is what a profile asks of a decision about the disks: its
// system and that one's family. They are empty where ump's storage does not
// answer within storageWait. prefix stands before the name of the field in
// a refusal.
func (s *Server) profileNeeds(ctx context.Context, ns, name, source, prefix string) (disks.Needs, error) {
	ctx, cancel := context.WithTimeout(ctx, storageWait)
	defer cancel()
	field := prefix + v1alpha1.ParamProfile
	if source == v1alpha1.ProfileOwn {
		p, err := s.ownProfile(ctx, ns, name, field)
		if err != nil {
			return disks.Needs{}, err
		}
		return needsOf(p.OS), nil
	}
	if snap := s.opts.Profiles.Catalogue(ctx); snap.Catalogue != nil {
		e, ok := snap.Lookup(name)
		if !ok {
			return disks.Needs{}, errInvalid("%s: ump's storage publishes no profile %s", field, name)
		}
		return disks.Needs{OS: e.OS, Family: e.Family}, nil
	}
	f, err := s.opts.Profiles.Profile(ctx, name)
	switch {
	case errors.Is(err, osprofile.ErrNotFound), errors.Is(err, osprofile.ErrUnreadable):
		return disks.Needs{}, errInvalid("%s: %s", field, err)
	case err != nil:
		return disks.Needs{}, nil
	}
	return needsOf(f.Profile.OS), nil
}

// needsOf is what a system, named as profiles name it, asks of a decision
// about the disks.
func needsOf(os string) disks.Needs { return disks.Needs{OS: os, Family: profile.Family(os)} }

// installTakes says whether operation id is under way on the host, forward
// or cleaning up: an install that took the decision about the disks keeps
// it until it ended.
func installTakes(h *v1alpha1.MeshiHost, id string) bool {
	op := h.Status.LastOperation
	return op != nil && op.ID == id && v1alpha1.StepsActive(h)
}

// installUnderWay says whether the operation under way on a host, or
// requested of it, is an install. Until it took the decision about the
// disks, the person may still change that decision or take it back: the
// install then ends with nothing written.
func installUnderWay(h *v1alpha1.MeshiHost) bool {
	if v1alpha1.StepsActive(h) {
		return h.Status.LastOperation.Action == v1alpha1.ActionInstall
	}
	req := operationRequest(h)
	return req != nil && req.Action == v1alpha1.ActionInstall
}

// checkDecisionTaken refuses to change or take back a decision that an
// install under way took: from then on it may write to the disks.
func checkDecisionTaken(h *v1alpha1.MeshiHost, kept *v1alpha1.MeshiHostDisks) error {
	if kept != nil && kept.Spec.Decision != nil && kept.Spec.Decision.UsedBy != "" && installTakes(h, kept.Spec.Decision.UsedBy) {
		return errConflict("an installation is under way on %s: cancel it first", v1alpha1.Title(h))
	}
	return nil
}

// installable says whether meshi installs a profile, and why not: what
// ump's installation check says (osprofile.InstallProblem).
func installable(ctx context.Context, c *osprofile.Cache, p *profile.Profile) (bool, string) {
	problem := osprofile.InstallProblem(ctx, c, p)
	return problem == "", problem
}

// osProfileAnswer is a profile of your own as the API shows it, with
// whether meshi installs it: computed from its YAML as install's own check
// does, whatever an earlier check of the profile found. ctx bounds the
// wait for ump's storage (storageWait, once for a whole list): a storage
// that does not answer by then refuses nothing, as for install.
func (s *Server) osProfileAnswer(ctx context.Context, p *v1alpha1.MeshiOSProfile) OSProfile {
	out := NewOSProfile(p)
	parsed, err := osprofile.Parse(p.Name, p.Spec.YAML)
	if err != nil {
		out.Installable, out.Reason = false, err.Error()
		return out
	}
	out.Installable, out.Reason = installable(ctx, s.opts.Profiles, parsed)
	out.KeepReason = needsOf(parsed.OS).NoKeep()
	return out
}

// publishedInstallable says whether meshi installs a published profile,
// and why not. A file the storage does not give now is not known against.
func (s *Server) publishedInstallable(ctx context.Context, e osprofile.Entry) (bool, string) {
	if e.Problem != "" {
		return false, e.Problem
	}
	f, err := s.opts.Profiles.Profile(ctx, e.Name)
	switch {
	case errors.Is(err, osprofile.ErrUnreadable), errors.Is(err, osprofile.ErrNotFound):
		return false, err.Error()
	case err != nil:
		return true, ""
	}
	return installable(ctx, s.opts.Profiles, f.Profile)
}
