// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hostdisks

import (
	"math"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/disks"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

func survey(t *testing.T, recording string) *disks.Survey {
	t.Helper()
	s, err := inspecttest.SurveyOf(recording)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSummaryAndEncode(t *testing.T) {
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		recording string
		word      v1alpha1.DisksWord
		from      v1alpha1.DisksFrom
		count     int32
		size      int64
	}{
		"data":       {inspecttest.DisksData, v1alpha1.DisksHasData, v1alpha1.DisksFromRunning, 3, 2*512110190592 + 4000787030016},
		"old system": {inspecttest.DisksOldSystem, v1alpha1.DisksOldSystem, v1alpha1.DisksFromRunning, 1, 512110190592},
		"empty":      {inspecttest.DisksEmpty, v1alpha1.DisksBlank, v1alpha1.DisksFromRescue, 2, 2 * 4000787030016},
		// 16 disks, two of which are one
		"mixed": {inspecttest.DisksMixedRescue, v1alpha1.DisksHasData, v1alpha1.DisksFromRescue, 15, 15 * 2147483648},
	} {
		s := survey(t, tc.recording)
		sum := Summary(s, at)
		if sum.Word != tc.word || sum.From != tc.from || sum.Count != tc.count || sum.Size != tc.size || !sum.At.Time.Equal(at) || sum.Reason != "" {
			t.Errorf("%s: %+v", name, sum)
		}
		if sum.Sentence != s.Sentence() || !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(sum.Shape) {
			t.Errorf("%s: the sentence %q, the shape %q", name, sum.Sentence, sum.Shape)
		}
		kept, err := Encode(s, at, "0123456789abcdef")
		if err != nil {
			t.Fatal(err)
		}
		if kept.Format != 1 || kept.From != tc.from || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(kept.Hash) || kept.OperationID != "0123456789abcdef" {
			t.Errorf("%s: %+v", name, kept)
		}
		again, ok := Decode(kept)
		if !ok || again.Hash() != kept.Hash || again.Sentence() != s.Sentence() || again.Shape() != sum.Shape {
			t.Errorf("%s: the survey read again differs", name)
		}
	}
	if _, err := Encode(survey(t, inspecttest.DisksNoRoot), at, ""); err == nil {
		t.Error("a look without root is kept as a survey")
	}
}

// TestSummaryOfHugeDisks: sizes that no disk has, which a server may name
// all the same, add up to the largest number there is, not to one below
// zero.
func TestSummaryOfHugeDisks(t *testing.T) {
	s := survey(t, inspecttest.DisksEmpty)
	for i := range s.Disks {
		s.Disks[i].Size = 1 << 62
	}
	if sum := Summary(s, time.Now()); sum.Count != 2 || sum.Size != math.MaxInt64 {
		t.Errorf("%d disks of %d bytes", sum.Count, sum.Size)
	}
}

func TestDecodeUnknown(t *testing.T) {
	kept, err := Encode(survey(t, inspecttest.DisksData), time.Now(), "")
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*v1alpha1.DiskSurvey){
		"a format of a later ump":    func(d *v1alpha1.DiskSurvey) { d.Format = 2 },
		"that format in the text":    func(d *v1alpha1.DiskSurvey) { d.Text = strings.Replace(d.Text, `"format":1`, `"format":2`, 1) },
		"no JSON":                    func(d *v1alpha1.DiskSurvey) { d.Text = "{" },
		"no survey":                  func(d *v1alpha1.DiskSurvey) { d.Text = "{}" },
		"fields of other kinds":      func(d *v1alpha1.DiskSurvey) { d.Text = strings.Replace(d.Text, `"disks":[`, `"disks":"x","d":[`, 1) },
		"a look that was no look":    func(d *v1alpha1.DiskSurvey) { d.Text = strings.Replace(d.Text, `"root":true`, `"root":false`, 1) },
		"more than is ever written ": func(d *v1alpha1.DiskSurvey) { d.Text += strings.Repeat(" ", v1alpha1.MaxDiskSurvey) },
	} {
		d := *kept
		change(&d)
		if s, ok := Decode(&d); ok || s != nil {
			t.Errorf("%s: read as %+v", name, s)
		}
	}
	if _, ok := Decode(nil); ok {
		t.Error("no survey is one")
	}
}

func TestWords(t *testing.T) {
	if len(Words) != len(words) {
		t.Errorf("%d words, %d of them in order", len(words), len(Words))
	}
	for _, w := range Words {
		if WordOf(Word(w)) != w {
			t.Errorf("%s becomes %s and then %s", w, Word(w), WordOf(Word(w)))
		}
	}
	if Word("later") != v1alpha1.DisksNotLooked || WordOf("Later") != disks.NotLooked {
		t.Error("a word of a later ump is not taken as not looked at")
	}
}

func TestCut(t *testing.T) {
	long := strings.Repeat("ä", 300)
	if got := Cut(long); len([]rune(got)) != 256 || !strings.HasSuffix(got, "...") {
		t.Errorf("%d characters", len([]rune(got)))
	}
	if Cut("short") != "short" {
		t.Error("a short text changed")
	}
}
