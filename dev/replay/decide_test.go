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
	"slices"
	"testing"
	"time"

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

// One reviewer run judged in two sets is one run, so its catches count
// once.
func TestRunIDAcrossSets(t *testing.T) {
	ran := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	f := review.Finding{File: "a.go", Line: 1, Summary: "bug"}
	var dirs []string
	for _, name := range []string{"a", "b"} {
		dir := filepath.Join(t.TempDir(), name)
		dirs = append(dirs, dir)
		if err := writeJSON(filepath.Join(dir, "cases.json"), []Case{{Repo: "o/r", Number: 7, HeadSHA: "abc"}}); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(filepath.Join(caseDir(dir, 7), "x.json"), Run{Reviewer: "x", PR: 7, RanAt: ran}); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(filepath.Join(caseDir(dir, 7), "judge.json"), Judged{PR: 7, KnownBugs: []KnownBug{{}}, Judgements: []Judgement{
			{ID: "F1", Reviewer: "x", Finding: f, Label: "real", Group: "F1", KnownBug: 0},
			{ID: "F2", Reviewer: "y", Finding: f, Label: "real", Group: "F1", KnownBug: 0}, // no result file
		}}); err != nil {
			t.Fatal(err)
		}
	}
	cs, err := decideCases(dirs)
	if err != nil {
		t.Fatal(err)
	}
	runs := cs[0].Findings[0].Runs
	slices.Sort(runs)
	want := []string{dirs[0] + "|y", dirs[1] + "|y", "x@2026-11-27T10:00:00Z"}
	if !slices.Equal(runs, want) {
		t.Errorf("runs %q, want %q", runs, want)
	}
	if got := catchesLost(cs, func(DecideFinding) bool { return true }); got != "3 of 3" {
		t.Errorf("catches %s, want 3 (x once, y per set)", got)
	}
}

func TestDecideTodoRescoresChangedCases(t *testing.T) {
	f := func(label, summary string) DecideFinding {
		return DecideFinding{Runs: []string{"a@1"}, Label: label, finding: review.Finding{File: "x.go", Line: 1, Summary: summary}}
	}
	c := DecideCase{Repo: "o/r", PR: 7, HeadSHA: "abc", Findings: []DecideFinding{f("real", "s1")}}
	scored := c
	scored.Model, scored.Inputs = "m", decideInputs(c)
	scored.Findings = []DecideFinding{f("real", "s1")}
	scored.Findings[0].PReal = 0.9 // scores do not count as inputs
	other := scored
	other.Model = "other"
	done := []DecideCase{other, scored}

	added := c
	added.Findings = append([]DecideFinding{f("nit", "s2")}, c.Findings...)
	relabeled := c
	relabeled.Findings = []DecideFinding{f("nit", "s1")}
	failed := scored
	failed.Error = "boom"
	old := scored
	old.Inputs = "" // written before inputs were recorded

	for _, tc := range []struct {
		name string
		done []DecideCase
		c    DecideCase
		want int
	}{
		{"unchanged", done, c, 0},
		{"finding added", done, added, 1},
		{"label changed", done, relabeled, 1},
		{"failed before", []DecideCase{failed}, c, 1},
		{"no fingerprint", []DecideCase{old}, c, 1},
		{"other model only", []DecideCase{other}, c, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			results, slot, todo := decideTodo(tc.done, []DecideCase{tc.c}, "m")
			if len(todo) != tc.want || len(results) != len(tc.done) {
				t.Fatalf("todo %d results %d, want %d and %d", len(todo), len(results), tc.want, len(tc.done))
			}
			if i, ok := slot[decideKey(tc.c)]; tc.name != "other model only" && (!ok || results[i].Model != "m") {
				t.Errorf("slot %d %v", i, ok)
			}
		})
	}
}

func TestDecideInputsIgnoresDirSpellingAndOrder(t *testing.T) {
	// mk builds a case from one finding per set, given as dir and the
	// finding's summary; the sets have no result files, so run IDs fall
	// back to "dir|reviewer".
	mk := func(sets ...[2]string) DecideCase {
		c := DecideCase{Repo: "o/r", PR: 7, HeadSHA: "abc"}
		for _, d := range sets {
			x := Judgement{Label: "real", KnownBug: -1, Group: "g1", Finding: review.Finding{File: "x.go", Line: 1, Severity: "important", Summary: d[1]}}
			c.Findings = append(c.Findings, newDecideFinding(x, d[0], runID(d[0], 7, "r")))
		}
		return c
	}
	base := decideInputs(mk([2]string{"a", "s1"}, [2]string{"b", "s2"}))
	for name, c := range map[string]DecideCase{
		"spelling": mk([2]string{"./a", "s1"}, [2]string{"./b/", "s2"}),
		"order":    mk([2]string{"/abs/b", "s2"}, [2]string{"/abs/a", "s1"}),
	} {
		if decideInputs(c) != base {
			t.Errorf("%s: fingerprint changed", name)
		}
	}
	changed := mk([2]string{"a", "s1"}, [2]string{"b", "s2"})
	changed.Findings[1].Label = "nit"
	if decideInputs(changed) == base {
		t.Error("a changed label kept the fingerprint")
	}
}
