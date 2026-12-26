// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
)

// staleAfter is how old a look at the disks may be before its answer says
// so: a server that runs writes on.
const staleAfter = 7 * 24 * time.Hour

// notReadable is the reason of a survey that another version of meshi
// wrote.
const notReadable = "what the last look found was written by another version of meshi, and this one cannot read it"

// DisksSummary is what meshi saw last on a server's disks, in a line
// (status.disks).
type DisksSummary struct {
	// Word is ump's: has-data, cannot-tell, old-system, blank or
	// not-looked.
	Word     string `json:"word"`
	Sentence string `json:"sentence"`
	Count    int32  `json:"count"`
	// Size is that of all disks, in bytes.
	Size int64 `json:"size"`
	// At is when the look ended; null when none went through.
	At *time.Time `json:"at"`
	// From is the system that the look ran in: running or rescue; "" when
	// none went through.
	From string `json:"from"`
	// Shape is the same for servers whose disks look alike.
	Shape string `json:"shape"`
	// Reason is why the last look failed; "" when it did not.
	Reason string `json:"reason"`
	// Decision is where the decision about the disks is: None, Decided,
	// Free, Changed or RunOut, as the host controller wrote it.
	Decision string `json:"decision"`
	// Way is the decision's way (erase, disks, keep), By who made it and
	// DecidedAt when; empty without one.
	Way       string     `json:"way"`
	By        string     `json:"by"`
	DecidedAt *time.Time `json:"decidedAt"`
	// Gate says that the host is Pending until its disks are free (an
	// acquisition set it).
	Gate bool `json:"gate"`
	// Free is the host's condition DisksFree; null where the host
	// controller wrote none yet.
	Free *DisksFree `json:"free"`
	// Waits says that somebody is to decide what happens to the disks:
	// the condition says Undecided, Changed or RunOut, and the host is
	// neither claimed, left alone nor archived.
	Waits bool `json:"waits"`
}

// HostDisks is the answer of GET /api/v1/hosts/{namespace}/{name}/disks.
type HostDisks struct {
	// Host is the host's name.
	Host string `json:"host"`
	// ResourceVersion is the MeshiHostDisks'; "" without one.
	ResourceVersion string `json:"resourceVersion"`
	// Survey is what the last look found that went through; null when
	// there was none.
	Survey *DiskSurvey `json:"survey"`
	// Reason is why the last look failed, or why this meshi cannot read
	// what it found; "" otherwise.
	Reason string `json:"reason"`
	// Decision is the decision about the disks; null when nobody decided.
	Decision *DiskDecision `json:"decision"`
	// LastCheck is the last look compared with the decision, or with the
	// look before; null without one.
	LastCheck *DiskCheck `json:"lastCheck"`
	// Written is what the install that took the decision may write to;
	// null without one.
	Written *DisksWritten `json:"written"`
	// Afterwards is the last look after an install; null without one.
	Afterwards *DisksAfterwards `json:"afterwards"`
	// Condition is the host's condition DisksFree as it is now.
	Condition *DisksFree `json:"condition"`
	// NothingToLose says that the decision lets everything on the disks go:
	// acquire-rescue resets the server then when its system does not shut down,
	// without the parameter hard.
	NothingToLose bool `json:"nothingToLose"`
}

// DiskSurvey is ump's survey of a server's disks (pkg/disks), which says
// what each field means. -1 is a number that is not known.
type DiskSurvey struct {
	At   *time.Time `json:"at"`
	From string     `json:"from"`
	Hash string     `json:"hash"`
	// Stale says that the look is older than seven days.
	Stale    bool   `json:"stale"`
	Word     string `json:"word"`
	Sentence string `json:"sentence"`
	// Up is how long the system that answered had been running, in
	// seconds.
	Up      int64        `json:"up"`
	Machine DiskMachine  `json:"machine"`
	Systems []DiskSystem `json:"systems"`
	Disks   []SurveyDisk `json:"disks"`
	Things  []DiskThing  `json:"things"`
	Groups  []DiskGroup  `json:"groups"`
	Notes   []SurveyNote `json:"notes"`
	// TooMany is how many things there are, or disks when there are more
	// of them, when they are too many to list; 0 otherwise.
	TooMany int `json:"tooMany"`
}

// DiskMachine is what the firmware says about the machine.
type DiskMachine struct {
	Vendor  string `json:"vendor"`
	Product string `json:"product"`
	Serial  string `json:"serial"`
	UUID    string `json:"uuid"`
}

// DiskSystem is an operating system on the disks.
type DiskSystem struct {
	Name     string `json:"name"`
	ID       string `json:"id"`
	Version  string `json:"version"`
	HostName string `json:"hostName"`
	// Root is the key of the thing with its root file system.
	Root    string `json:"root"`
	Running bool   `json:"running"`
}

// DiskIdentity is a name by which a disk or a thing is known again.
type DiskIdentity struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// SurveyDisk is a disk of the server.
type SurveyDisk struct {
	Key   string `json:"key"`
	Name  string `json:"name"`
	Model string `json:"model"`
	// ID is the serial number where the disk says one, else what else it
	// is known by; null without anything.
	ID       *DiskIdentity `json:"id"`
	Size     int64         `json:"size"`
	Kind     string        `json:"kind"`
	ReadOnly bool          `json:"readOnly"`
	SeenAs   []string      `json:"seenAs"`
	Unusable string        `json:"unusable"`
	Word     string        `json:"word"`
}

// DiskThing is something that lies on the disks.
type DiskThing struct {
	Key  string   `json:"key"`
	On   []string `json:"on"`
	Kind string   `json:"kind"`
	Name string   `json:"name"`
	// ID is that of what is in it, else that of where it is; null without
	// any.
	ID      *DiskIdentity `json:"id"`
	Holds   string        `json:"holds"`
	Label   string        `json:"label"`
	Start   int64         `json:"start"`
	Size    int64         `json:"size"`
	Used    int64         `json:"used"`
	At      []string      `json:"at"`
	Mounted bool          `json:"mounted"`
	// Written is how many seconds before the look it was last written to.
	Written int64        `json:"written"`
	Role    string       `json:"role"`
	Needs   []string     `json:"needs"`
	Folders []DiskFolder `json:"folders"`
}

// DiskFolder is a well-known data folder on a system's root.
type DiskFolder struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Data bool   `json:"data"`
}

// DiskGroup is a set of things that stays whole or goes whole.
type DiskGroup struct {
	Kind    string   `json:"kind"`
	Name    string   `json:"name"`
	UUID    string   `json:"uuid"`
	Level   string   `json:"level"`
	Size    int64    `json:"size"`
	Free    int64    `json:"free"`
	Disks   []string `json:"disks"`
	Members []string `json:"members"`
	Missing int      `json:"missing"`
}

// SurveyNote says what could not be told, or what is odd.
type SurveyNote struct {
	Code string `json:"code"`
	Text string `json:"text"`
	// Key is the thing or the disk; "" when it is the whole look.
	Key string `json:"key"`
}

// newDisksSummary converts a host's status.disks and its condition
// DisksFree; nil when nobody looked and nobody decided.
func newDisksSummary(h *v1alpha1.MeshiHost) *DisksSummary {
	d := h.Status.Disks
	if d == nil {
		return nil
	}
	out := &DisksSummary{
		Word: hostdisks.WordOf(d.Word), Sentence: d.Sentence, Count: d.Count, Size: d.Size,
		At: timePtr(d.At), From: strings.ToLower(string(d.From)), Shape: d.Shape, Reason: d.Reason,
		Decision: cmp.Or(string(d.Decision), string(v1alpha1.DecisionNone)), Way: d.Way, By: d.By, DecidedAt: timePtr(d.DecidedAt),
		Gate: d.Gate, Waits: v1alpha1.WaitsForDecision(h),
	}
	if c := v1alpha1.DisksFreeCondition(h); c != nil {
		out.Free = &DisksFree{Status: string(c.Status), Reason: c.Reason, Message: c.Message}
	}
	return out
}

// disksDecide is the value of the filter "disks" for the hosts that wait
// for a decision about their disks.
const disksDecide = "decide"

// disksWords are the values of the filter "disks" that a host matches:
// its word (not-looked for a host that nobody looked at), and decide
// when it waits for a decision.
func disksWords(h *Host) []string {
	if h.Disks == nil {
		return []string{disks.NotLooked}
	}
	if h.Disks.Waits {
		return []string{h.Disks.Word, disksDecide}
	}
	return []string{h.Disks.Word}
}

// handleHostDisks answers what meshi saw last on a server's disks, and
// what was decided about them. It reads past the cache, which keeps no
// texts of them (internal/manager).
func (s *Server) handleHostDisks(w http.ResponseWriter, r *http.Request) error {
	h, err := s.getHost(r.Context(), r.PathValue("namespace"), r.PathValue("name"))
	if err != nil {
		return err
	}
	kept, err := s.getHostDisks(r.Context(), h)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, s.disksAnswer(r, h, kept))
	return nil
}

// getHostDisks reads the MeshiHostDisks of a host; nil when it has none.
// One that belongs to a host of the same name that is gone is none.
func (s *Server) getHostDisks(ctx context.Context, h *v1alpha1.MeshiHost) (*v1alpha1.MeshiHostDisks, error) {
	var d v1alpha1.MeshiHostDisks
	if err := s.reader.Get(ctx, client.ObjectKeyFromObject(h), &d); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading meshihostdisks %s/%s: %w", h.Namespace, h.Name, err)
	}
	if !metav1.IsControlledBy(&d, h) {
		return nil, nil
	}
	return &d, nil
}

// newDiskSurvey converts a survey, and kept beside it.
func newDiskSurvey(kept *v1alpha1.DiskSurvey, s *disks.Survey, now time.Time) *DiskSurvey {
	out := &DiskSurvey{
		At: timePtr(&kept.At), From: s.From, Hash: kept.Hash, Stale: now.Sub(kept.At.Time) > staleAfter,
		Word: s.Word(), Sentence: s.Sentence(), Up: s.Uptime, TooMany: s.TooMany,
		Machine: DiskMachine(s.Machine),
		Systems: make([]DiskSystem, 0, len(s.Systems)),
		Disks:   make([]SurveyDisk, 0, len(s.Disks)),
		Things:  make([]DiskThing, 0, len(s.Things)),
		Groups:  make([]DiskGroup, 0, len(s.Groups)),
		Notes:   make([]SurveyNote, 0, len(s.Notes)),
	}
	for _, x := range s.Systems {
		out.Systems = append(out.Systems, DiskSystem{Name: x.Name, ID: x.ID, Version: x.Version, HostName: x.HostName, Root: x.Root, Running: x.Running})
	}
	for _, d := range s.Disks {
		out.Disks = append(out.Disks, SurveyDisk{
			Key: d.Key, Name: d.Name, Model: d.Model, ID: diskID(d.IDs), Size: d.Size, Kind: d.Kind, ReadOnly: d.ReadOnly,
			SeenAs: strs(d.SeenAs), Unusable: d.Unusable, Word: d.Word,
		})
	}
	for _, t := range s.Things {
		folders := make([]DiskFolder, 0, len(t.Folders))
		for _, f := range t.Folders {
			folders = append(folders, DiskFolder(f))
		}
		out.Things = append(out.Things, DiskThing{
			Key: t.Key, On: strs(t.On), Kind: t.Kind, Name: t.Name, ID: firstID(t.Contents, t.Place), Holds: t.Holds, Label: t.Label,
			Start: t.Start, Size: t.Size, Used: t.Used, At: strs(t.At), Mounted: t.Mounted, Written: t.Written, Role: t.Role,
			Needs: strs(t.Needs), Folders: folders,
		})
	}
	for _, g := range s.Groups {
		out.Groups = append(out.Groups, DiskGroup{
			Kind: g.Kind, Name: g.Name, UUID: g.UUID, Level: g.Level, Size: g.Size, Free: g.Free,
			Disks: strs(g.Disks), Members: strs(g.Members), Missing: g.Missing,
		})
	}
	for _, n := range s.Notes {
		out.Notes = append(out.Notes, SurveyNote(n))
	}
	return out
}

// strs is a list as the API answers it: never null.
func strs(list []string) []string { return append([]string{}, list...) }

// firstID is the first identity of the lists; nil without any.
func firstID(lists ...[]disks.Identity) *DiskIdentity {
	for _, ids := range lists {
		if len(ids) > 0 {
			return &DiskIdentity{Kind: ids[0].Kind, Value: ids[0].Value}
		}
	}
	return nil
}

// diskID is a disk's serial number, which stands on the disk itself, else
// what else it is known by.
func diskID(ids []disks.Identity) *DiskIdentity {
	for _, id := range ids {
		if strings.HasPrefix(id.Kind, "serial-") {
			return &DiskIdentity{Kind: id.Kind, Value: id.Value}
		}
	}
	return firstID(ids)
}
