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

package review

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	adkmodel "google.golang.org/adk/v2/model"
	"google.golang.org/genai"

	"github.com/go-steer/core-agent/v3/pkg/usage"
	"github.com/go-steer/surveyor/internal/rules"
)

const goDiff = "diff --git a/pkg/a.go b/pkg/a.go\n--- a/pkg/a.go\n+++ b/pkg/a.go\n@@ -1 +1,2 @@\n x\n+y\n"

func testSet(t *testing.T) *rules.Set {
	t.Helper()
	c, err := rules.Parse([]byte(`
rules:
  - id: ctx-first
    severity: nit
    rule: Pass context.Context as the first argument.
    bad: "func Load(name string, ctx context.Context)"
    good: "func Load(ctx context.Context, name string)"
    origin: [https://github.com/o/r/pull/1#discussion_r1]
  - id: proto-compat
    severity: important
    rule: Never renumber a protobuf field.
    paths: ["*.proto"]
`), "repo")
	if err != nil {
		t.Fatal(err)
	}
	return &rules.Set{
		Rules:      c.Rules,
		Principles: []rules.Doc{{Path: "docs/DESIGN.md", Text: "Tools never write outside the workspace root."}},
		Playbook:   &rules.Doc{Path: "docs/review.md", Text: "Check every new flag has a doc line."},
	}
}

func TestFinderPromptRules(t *testing.T) {
	in := Input{PR: PullRequest{Repo: "o/r", Number: 1, HeadSHA: "h", Diff: goDiff}, Codified: testSet(t)}
	p := finderPrompt(in, 1<<20, diffPart{Index: 1, Total: 1, Diff: goDiff})
	for _, want := range []string{
		"<review_rules>\n[ctx-first] (at most nit)", "Bad:\nfunc Load(name string",
		"<design_principles>\n# docs/DESIGN.md", "quote the passage",
		"<review_playbook>\nCheck every new flag",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "proto-compat") {
		t.Error("a rule for files the change doesn't touch should be left out")
	}
	if p := finderPrompt(Input{PR: in.PR}, 1<<20, diffPart{Index: 1, Total: 1, Diff: goDiff}); strings.Contains(p, "review_rules") || strings.Contains(p, "design_principles") {
		t.Error("no rules, no rules blocks")
	}
}

func TestCite(t *testing.T) {
	set := testSet(t)
	in := Input{PR: PullRequest{Diff: goDiff}, Codified: set}
	applicable := in.applicableRules()

	f := Finding{Severity: SeverityImportant}
	if err := cite(&f, reportArgs{Rule: "ctx-first"}, set, applicable); err != nil {
		t.Fatal(err)
	}
	if f.Rule != "ctx-first" || f.Severity != SeverityNit || f.ClaimedSeverity != SeverityImportant || f.RuleOrigin == "" {
		t.Errorf("a nit rule should cap the severity and carry its origin: %+v", f)
	}
	f = Finding{Severity: SeverityPreExisting}
	if err := cite(&f, reportArgs{Rule: "ctx-first"}, set, applicable); err != nil || f.Severity != SeverityPreExisting {
		t.Errorf("pre-existing stays pre-existing: %+v, %v", f, err)
	}

	for name, args := range map[string]reportArgs{
		"unknown rule":             {Rule: "made-up"},
		"rule for untouched files": {Rule: "proto-compat"},
		"unknown principle":        {Principle: "docs/other.md", Quote: "Tools never write outside the workspace root."},
		"misquote":                 {Principle: "docs/DESIGN.md", Quote: "Tools may write outside the workspace root."},
		"quote without principle":  {Quote: "Tools never write outside the workspace root."},
	} {
		f := Finding{Severity: SeverityShouldFix}
		if err := cite(&f, args, set, applicable); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	f = Finding{Severity: SeverityShouldFix}
	if err := cite(&f, reportArgs{Principle: "docs/DESIGN.md", Quote: "tools never write outside\nthe workspace root"}, set, applicable); err != nil || f.Principle != "docs/DESIGN.md" {
		t.Errorf("a reflowed quote should be accepted: %+v, %v", f, err)
	}
	f = Finding{Severity: SeverityShouldFix}
	if err := cite(&f, reportArgs{}, nil, nil); err != nil || f.Rule != "" {
		t.Errorf("no citation needs no rules: %+v, %v", f, err)
	}
}

func TestRaiseToFloor(t *testing.T) {
	rs := []rules.Rule{
		{ID: "data-loss", Severity: rules.Important, Floor: rules.Important},
		{ID: "ctx-first", Severity: rules.Important},
	}
	cases := []struct {
		name string
		in   Finding
		want Severity
	}{
		{"confirmed under a floor", Finding{Rule: "data-loss", Verdict: VerdictConfirmed, Severity: SeverityShouldFix}, SeverityImportant},
		{"nit under a floor", Finding{Rule: "data-loss", Verdict: VerdictConfirmed, Severity: SeverityNit}, SeverityImportant},
		{"plausible keeps its severity", Finding{Rule: "data-loss", Verdict: VerdictPlausible, Severity: SeverityShouldFix}, SeverityShouldFix},
		{"pre-existing stays pre-existing", Finding{Rule: "data-loss", Verdict: VerdictConfirmed, Severity: SeverityPreExisting}, SeverityPreExisting},
		{"rule without a floor", Finding{Rule: "ctx-first", Verdict: VerdictConfirmed, Severity: SeverityNit}, SeverityNit},
		{"no rule", Finding{Verdict: VerdictConfirmed, Severity: SeverityNit}, SeverityNit},
		{"lowered, then raised back", Finding{Rule: "data-loss", Verdict: VerdictConfirmed, Severity: SeverityShouldFix, ClaimedSeverity: SeverityImportant}, SeverityImportant},
	}
	for _, c := range cases {
		got := raiseToFloor(c.in, rs)
		if got.Severity != c.want {
			t.Errorf("%s: severity %s, want %s", c.name, got.Severity, c.want)
		}
		raised := got.Severity != c.in.Severity
		if raised != strings.Contains(got.Reasoning, "floor") {
			t.Errorf("%s: reasoning %q should mention the floor exactly when raised", c.name, got.Reasoning)
		}
		if raised && got.ClaimedSeverity != "" {
			t.Errorf("%s: claimed severity %q left after a raise to %s", c.name, got.ClaimedSeverity, got.Severity)
		}
	}
	var b strings.Builder
	renderRule(&b, rs[0])
	if !strings.Contains(b.String(), "raises a confirmed finding to at least important itself") {
		t.Errorf("the finder should see the floor: %s", b.String())
	}
}

func TestVerifierPromptCitations(t *testing.T) {
	in := Input{PR: PullRequest{Repo: "o/r", Number: 1, Diff: goDiff}, Codified: testSet(t)}
	p := verifierPrompt(in, Finding{File: "pkg/a.go", Line: 2, Rule: "ctx-first", Principle: "docs/DESIGN.md", Quote: "Tools never write outside the workspace root."})
	for _, want := range []string{"<review_rule>\n[ctx-first]", "real breach is a real problem", "<principle_passage>\nTools never write"} {
		if !strings.Contains(p, want) {
			t.Errorf("verifier prompt lacks %q:\n%s", want, p)
		}
	}
	if p := verifierPrompt(in, Finding{File: "pkg/a.go", Line: 2}); strings.Contains(p, "review_rule") || strings.Contains(p, "principle_passage") {
		t.Error("an uncited finding needs no rule block")
	}
}

// A review raises a confirmed finding to its rule's floor; Verify, which
// measures the verifier alone, reports the verifier's own severity.
func TestVerifyAllAppliesFloor(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root+"/main.go", "package main\n")
	var runs atomic.Int32
	verifier := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
		if hasToolResponse(req) {
			return nil
		}
		runs.Add(1)
		return calls(&genai.FunctionCall{ID: "v", Name: "submit_verdict", Args: map[string]any{"verdict": "confirmed", "severity": "should_fix", "reasoning": "only with a bad flag"}})
	}}
	in := Input{
		PR:       PullRequest{Repo: "o/r", Number: 1, HeadSHA: "h", Diff: "diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -1 +1,2 @@\n x\n+y\n"},
		Workdir:  root,
		Codified: &rules.Set{Rules: []rules.Rule{{ID: "data-loss", Severity: rules.Important, Floor: rules.Important, Rule: "Never delete what the caller names."}}},
	}
	f := Finding{File: "main.go", Line: 1, Severity: SeverityShouldFix, Rule: "data-loss", Summary: "s", FailureScenario: "x"}
	opt := withDefaults(Options{Verifier: verifier})
	verified, _, _, _, err := verifyAll(context.Background(), in, opt, usage.NewTracker(), []Finding{f})
	if err != nil || len(verified) != 1 || verified[0].Severity != SeverityImportant {
		t.Fatalf("verifyAll = %+v, %v; want the finding raised to important", verified, err)
	}
	if n := runs.Load(); n != 2 {
		t.Errorf("verifier ran %d times; a finding the floor makes important gets a second check", n)
	}
	runs.Store(0)
	got, err := Verify(context.Background(), in, Options{Verifier: verifier}, usage.NewTracker(), f)
	if err != nil || got.Severity != SeverityShouldFix {
		t.Errorf("Verify = %s, %v; want the verifier's should_fix", got.Severity, err)
	}
}

// A second check that refutes a floored finding leaves it plausible, and
// the floor, which needs a confirmed finding, no longer raises it.
func TestFloorYieldsToSecondRefutation(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root+"/main.go", "package main\n")
	var runs atomic.Int32
	verifier := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
		if hasToolResponse(req) {
			return nil
		}
		if runs.Add(1) == 1 {
			return calls(&genai.FunctionCall{ID: "v", Name: "submit_verdict", Args: map[string]any{"verdict": "confirmed", "severity": "should_fix", "reasoning": "real"}})
		}
		return calls(&genai.FunctionCall{ID: "v", Name: "submit_verdict", Args: map[string]any{"verdict": "refuted", "reasoning": "the path is checked upstream"}})
	}}
	in := Input{
		PR:       PullRequest{Repo: "o/r", Number: 1, HeadSHA: "h", Diff: "diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -1 +1,2 @@\n x\n+y\n"},
		Workdir:  root,
		Codified: &rules.Set{Rules: []rules.Rule{{ID: "data-loss", Severity: rules.Important, Floor: rules.Important, Rule: "Never delete what the caller names."}}},
	}
	f := Finding{File: "main.go", Line: 1, Severity: SeverityShouldFix, Rule: "data-loss", Summary: "s", FailureScenario: "x"}
	verified, _, _, _, err := verifyAll(context.Background(), in, withDefaults(Options{Verifier: verifier, VerifyConcurrency: 1}), usage.NewTracker(), []Finding{f})
	if err != nil || len(verified) != 1 || verified[0].Severity != SeverityShouldFix || verified[0].Verdict != VerdictPlausible {
		t.Fatalf("verifyAll = %+v, %v; want a plausible should_fix", verified, err)
	}
}
