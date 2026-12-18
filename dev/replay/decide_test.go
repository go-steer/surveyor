// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-steer/surveyor/internal/review"
)

func TestAUROC(t *testing.T) {
	for _, tc := range []struct {
		pos, neg []float64
		want     float64
	}{
		{[]float64{0.9, 0.8}, []float64{0.1, 0.2}, 1},
		{[]float64{0.1, 0.2}, []float64{0.9, 0.8}, 0},
		{[]float64{0.5, 0.5}, []float64{0.5}, 0.5},
		{[]float64{0.9, 0.3}, []float64{0.5, 0.1}, 0.75},
	} {
		if got := auroc(tc.pos, tc.neg); math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("auroc(%v, %v) = %v, want %v", tc.pos, tc.neg, got, tc.want)
		}
	}
	if !math.IsNaN(auroc(nil, []float64{1})) {
		t.Error("empty side isn't NaN")
	}
}

func TestSpearman(t *testing.T) {
	if got := spearman([]float64{1, 2, 3, 4}, []float64{10, 20, 30, 40}); math.Abs(got-1) > 1e-9 {
		t.Errorf("monotone: %v", got)
	}
	if got := spearman([]float64{1, 2, 3, 4}, []float64{4, 3, 2, 1}); math.Abs(got+1) > 1e-9 {
		t.Errorf("reversed: %v", got)
	}
	if !math.IsNaN(spearman([]float64{1, 1}, []float64{1, 2})) {
		t.Error("constant isn't NaN")
	}
}

func TestFitDiff(t *testing.T) {
	file := func(name string, lines int) string {
		return "diff --git a/" + name + " b/" + name + "\n" + strings.Repeat("+x\n", lines)
	}
	diff := file("a.go", 10) + file("big.go", 1000) + file("named.go", 400)
	if got, cut := fitDiff(diff, nil, len(diff)); cut || got != diff {
		t.Error("a diff that fits was changed")
	}
	got, cut := fitDiff(diff, map[string]bool{"named.go": true}, 2000)
	if !cut {
		t.Fatal("not cut")
	}
	if !strings.Contains(got, file("named.go", 400)) || !strings.Contains(got, file("a.go", 10)) {
		t.Errorf("kept the wrong files:\n%.300s", got)
	}
	if !strings.Contains(got, "[diff of big.go left out: 1001 lines]") || strings.Contains(got, strings.Repeat("+x\n", 500)) {
		t.Errorf("big.go not left out:\n%.300s", got)
	}
	if len(got) > 2000 {
		t.Errorf("%d bytes, over the limit", len(got))
	}
}

func TestDecideCasesAndCatches(t *testing.T) {
	dir := t.TempDir()
	c := Case{Repo: "o/r", Number: 7, HeadSHA: "abc", Additions: 5}
	f1 := review.Finding{File: "a.go", Line: 1, Summary: "bug", Severity: review.SeverityImportant}
	f2 := review.Finding{File: "a.go", Line: 2, Summary: "style", Severity: review.SeverityNit}
	if err := writeJSON(filepath.Join(dir, "cases.json"), []Case{c}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(caseDir(dir, 7), "judge.json"), Judged{PR: 7, KnownBugs: []KnownBug{{}}, Judgements: []Judgement{
		{ID: "F1", Reviewer: "x", Finding: f1, Label: "real", Group: "F1", KnownBug: 0},
		{ID: "F2", Reviewer: "y", Finding: f1, Label: "real", Group: "F1", KnownBug: 0},
		{ID: "F3", Reviewer: "y", Finding: f2, Label: "nit", Group: "F3", KnownBug: -1},
		{ID: "F4", Reviewer: "y", Finding: f2, Label: "", Group: "F4", KnownBug: -1},
	}}); err != nil {
		t.Fatal(err)
	}
	cs, err := decideCases([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 1 || cs[0].KnownBugs != 1 || cs[0].RealDefects != 1 || len(cs[0].Findings) != 2 {
		t.Fatalf("cases %+v", cs)
	}
	if got := cs[0].Findings[0].Runs; len(got) != 2 {
		t.Errorf("runs %v, want both reviewers", got)
	}
	cs[0].Findings[0].PReal = 0.2
	if got := catchesLost(cs, func(f DecideFinding) bool { return f.PReal < 0.5 }); got != "2 of 2" {
		t.Errorf("catches lost %s", got)
	}
	if got := catchesLost(cs, func(f DecideFinding) bool { return f.PReal < 0.1 }); got != "0 of 2" {
		t.Errorf("catches lost %s", got)
	}
}

func TestVerifiedRank(t *testing.T) {
	for _, tc := range []struct {
		f    DecideFinding
		want float64
	}{
		{DecideFinding{Severity: "important"}, 3},
		{DecideFinding{Severity: "important", Verified: "should_fix"}, 2},
		{DecideFinding{Severity: "important", Verdict: "refuted", Refuted: true}, -1},
		{DecideFinding{Severity: "nit", Verdict: "refuted"}, -1},
	} {
		if got := verifiedRank(tc.f); got != tc.want {
			t.Errorf("verifiedRank(%+v) = %v, want %v", tc.f, got, tc.want)
		}
	}
}

// The merged finding is the same whatever order the judgements come in.
func TestMergeFindingOrder(t *testing.T) {
	refuted := DecideFinding{Runs: []string{"a|x"}, Label: "real", KnownBug: -1, Group: "a|F1", Severity: "important", Verdict: "refuted", Refuted: true}
	posted := DecideFinding{Runs: []string{"b|y"}, Label: "nit", KnownBug: 2, Group: "b|F7", Severity: "important", Verified: "should_fix", Verdict: "confirmed"}
	ab := mergeFinding(refuted, posted, "b|y")
	ba := mergeFinding(posted, refuted, "a|x")
	for _, m := range []DecideFinding{ab, ba} {
		if m.Refuted || m.Verified != "should_fix" || m.Verdict != "confirmed" || m.Label != "disputed" || m.KnownBug != 2 || m.Group != "a|F1" || len(m.Runs) != 2 {
			t.Errorf("merged %+v", m)
		}
	}
	same := mergeFinding(posted, posted, "b|y")
	if same.Label != "nit" || len(same.Runs) != 1 {
		t.Errorf("merged with itself: %+v", same)
	}
}
