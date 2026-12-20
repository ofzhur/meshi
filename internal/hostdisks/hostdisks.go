// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package hostdisks is the way between ump's survey of a server's disks
// (pkg/disks) and what meshi keeps of one: the MeshiHostDisks of a host
// and the summary in the host's status. Whoever reads a stored survey
// reads it here: one that this meshi does not know counts as none.
package hostdisks

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/ofzhur/ump/pkg/disks"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// Words are ump's words for a server's disks, in the order of meshi's
// lists: what asks for the most care first.
var Words = []string{disks.HasData, disks.CannotTell, disks.OldSystem, disks.Blank, disks.NotLooked}

// words are the words of status.disks for ump's.
var words = map[string]v1alpha1.DisksWord{
	disks.NotLooked:  v1alpha1.DisksNotLooked,
	disks.HasData:    v1alpha1.DisksHasData,
	disks.CannotTell: v1alpha1.DisksCannotTell,
	disks.OldSystem:  v1alpha1.DisksOldSystem,
	disks.Blank:      v1alpha1.DisksBlank,
}

// Word is the word of status.disks for ump's word; NotLooked for one this
// meshi does not know.
func Word(word string) v1alpha1.DisksWord {
	if w, ok := words[word]; ok {
		return w
	}
	return v1alpha1.DisksNotLooked
}

// WordOf is ump's word for that of status.disks, as the API writes it.
func WordOf(word v1alpha1.DisksWord) string {
	for ump, w := range words {
		if w == word {
			return ump
		}
	}
	return disks.NotLooked
}

// Encode is a survey as a MeshiHostDisks keeps it. at is when the look
// ended, operationID the operation that looked.
func Encode(s *disks.Survey, at time.Time, operationID string) (*v1alpha1.DiskSurvey, error) {
	if s.Word() == disks.NotLooked {
		return nil, fmt.Errorf("the survey says that nobody looked")
	}
	text, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("writing the survey: %w", err)
	}
	if len(text) > v1alpha1.MaxDiskSurvey {
		return nil, fmt.Errorf("the survey has %d bytes, at most %d are kept", len(text), v1alpha1.MaxDiskSurvey)
	}
	return &v1alpha1.DiskSurvey{
		Format: int32(s.Format), At: metav1.NewTime(at), From: from(s), OperationID: operationID, Hash: s.Hash(), Text: string(text),
	}, nil
}

// from is the system that the look ran in.
func from(s *disks.Survey) v1alpha1.DisksFrom {
	if s.From == disks.FromRescue {
		return v1alpha1.DisksFromRescue
	}
	return v1alpha1.DisksFromRunning
}

// Decode reads a stored survey; false when there is none, when this
// meshi's ump does not know its format, or when the text is none of ump's.
func Decode(kept *v1alpha1.DiskSurvey) (*disks.Survey, bool) {
	if kept == nil || kept.Format != disks.Format || len(kept.Text) > v1alpha1.MaxDiskSurvey {
		return nil, false
	}
	var s disks.Survey
	if err := json.Unmarshal([]byte(kept.Text), &s); err != nil || s.Word() == disks.NotLooked {
		return nil, false
	}
	return &s, true
}

// Summary is what a host's status says of a survey that was made at at.
func Summary(s *disks.Survey, at time.Time) *v1alpha1.HostDisks {
	out := &v1alpha1.HostDisks{
		Word: Word(s.Word()), Sentence: Cut(s.Sentence()), At: &metav1.Time{Time: at}, From: from(s), Shape: s.Shape(),
	}
	counted := map[string]bool{}
	for _, d := range s.Disks {
		seen := false
		for _, name := range d.SeenAs {
			seen = seen || counted[name]
		}
		counted[d.Name] = true
		if !seen {
			out.Count++
			// the sizes are the server's word: their sum may be too large
			out.Size += min(d.Size, math.MaxInt64-out.Size)
		}
	}
	return out
}

// DropFolders takes the folders out of a survey that ump's script measures
// only when asked to (disks.Options.Folders), and keeps the known data
// folders: those that every look measures. Who may not ask for the others
// does not see them either.
func DropFolders(survey *disks.Survey) {
	for i := range survey.Things {
		t := &survey.Things[i]
		t.Folders = slices.DeleteFunc(t.Folders, func(f disks.Folder) bool { return !f.Data })
		if len(t.Folders) == 0 {
			t.Folders = nil
		}
	}
}

// Cut is a sentence or a reason as status.disks keeps it: at most
// v1alpha1.MaxDisksText characters.
func Cut(text string) string {
	if utf8.RuneCountInString(text) <= v1alpha1.MaxDisksText {
		return text
	}
	return string([]rune(text)[:v1alpha1.MaxDisksText-3]) + "..."
}
