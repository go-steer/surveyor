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
	"strings"
	"testing"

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
