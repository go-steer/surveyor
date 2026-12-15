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

package rules

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func mustParse(t *testing.T, data, layer string) Config {
	t.Helper()
	c, err := Parse([]byte(data), layer)
	if err != nil {
		t.Fatalf("Parse(%s): %v", layer, err)
	}
	return c
}

func ids(rs []Rule) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.ID)
	}
	return out
}

func TestParse(t *testing.T) {
	c := mustParse(t, `
rules:
  - id: ctx-first
    rule: Pass context.Context as the first argument.
    paths: ["*.go"]
  - id: no-panics
    severity: important
    rule: Library code returns errors instead of panicking.
principles: [docs/DESIGN.md]
playbook: docs/review.md
routing:
  deep_paths: [pkg/**]
`, "repo")
	if got := ids(c.Rules); !reflect.DeepEqual(got, []string{"ctx-first", "no-panics"}) {
		t.Errorf("ids = %v", got)
	}
	if c.Rules[0].Severity != ShouldFix || c.Rules[1].Severity != Important {
		t.Errorf("severities = %q, %q; want the should_fix default, then important", c.Rules[0].Severity, c.Rules[1].Severity)
	}
	if f := mustParse(t, "rules: [{id: aa, rule: x, severity: important, floor: important}]", "org"); f.Rules[0].Floor != Important {
		t.Errorf("floor = %q", f.Rules[0].Floor)
	}
	if c.Rules[0].Layer != "repo" {
		t.Errorf("layer = %q", c.Rules[0].Layer)
	}
	if c, err := Parse(nil, "repo"); err != nil || len(c.Rules) != 0 {
		t.Errorf("empty input: %+v, %v", c, err)
	}

	for name, data := range map[string]string{
		"bad id":              "rules: [{id: Bad_ID, rule: x}]",
		"duplicate id":        "rules: [{id: aa, rule: x}, {id: aa, rule: y}]",
		"empty rule":          "rules: [{id: aa}]",
		"bad severity":        "rules: [{id: aa, rule: x, severity: blocker}]",
		"bad floor":           "rules: [{id: aa, rule: x, floor: blocker}]",
		"floor above cap":     "rules: [{id: aa, rule: x, severity: should_fix, floor: important}]",
		"floor above default": "rules: [{id: aa, rule: x, floor: important}]",
		"bad path":            "rules: [{id: aa, rule: x, paths: ['']}]",
		"overridable in repo": "rules: [{id: aa, rule: x, overridable: true}]",
		"escaping principle":  "principles: [../secrets.md]",
		"absolute playbook":   "playbook: /etc/passwd",
		"query in path":       "principles: [docs/a.md?ref=other-branch]",
		"fragment in path":    "playbook: docs/review.md#x",
		"escape in path":      "principles: [docs/%2e%2e/x.md]",
		"not yaml":            "rules: [",
		"huge rule":           "rules: [{id: aa, rule: " + strings.Repeat("x", maxRuleBytes+1) + "}]",
	} {
		if _, err := Parse([]byte(data), "repo"); err == nil {
			t.Errorf("%s: parsed without error", name)
		}
	}
	if _, err := Parse([]byte("rules: [{id: aa, rule: x}]\nplaybook: x.md"), "org"); err == nil {
		t.Error("the organisation file should take only rules")
	}
}

func TestMerge(t *testing.T) {
	org := mustParse(t, `
rules:
  - {id: fixed, rule: org fixed, severity: important}
  - {id: soft, rule: org soft, overridable: true}
  - {id: optional, rule: org optional, overridable: true}
`, "org")
	repo := mustParse(t, `
rules:
  - {id: fixed, rule: repo tries to weaken, severity: nit}
  - {id: soft, rule: repo version, severity: nit}
  - {id: local, rule: repo only}
disable_rules: [optional, fixed, missing]
`, "repo")
	got, warnings := Merge(org, repo)
	if want := []string{"fixed", "soft", "local"}; !reflect.DeepEqual(ids(got), want) {
		t.Errorf("rules = %v, want %v", ids(got), want)
	}
	if got[0].Rule != "org fixed" || got[0].Severity != Important {
		t.Errorf("a non-overridable rule was weakened: %+v", got[0])
	}
	if got[1].Rule != "repo version" || got[1].Layer != "repo" {
		t.Errorf("an overridable rule should take the repository's version: %+v", got[1])
	}
	joined := strings.Join(warnings, "\n")
	for _, want := range []string{`rule "fixed": organisation rule is not overridable`, `"fixed" is not overridable`, `"missing" is not an organisation rule`} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings lack %q:\n%s", want, joined)
		}
	}

	// Replacing an overridable rule turns it back on even if disabled.
	repo = mustParse(t, "rules: [{id: optional, rule: back}]\ndisable_rules: [optional]", "repo")
	if got, _ := Merge(org, repo); !reflect.DeepEqual(ids(got), []string{"fixed", "soft", "optional"}) {
		t.Errorf("rules = %v", ids(got))
	}
}

func TestFor(t *testing.T) {
	c := mustParse(t, `
rules:
  - {id: everywhere, rule: x}
  - {id: go-only, rule: x, paths: ["*.go"]}
  - {id: tools, rule: x, paths: [pkg/tools/**]}
`, "repo")
	s := &Set{Rules: c.Rules}
	if got := ids(s.For([]string{"README.md"})); !reflect.DeepEqual(got, []string{"everywhere"}) {
		t.Errorf("docs change: %v", got)
	}
	if got := ids(s.For([]string{"pkg/tools/gate.go"})); !reflect.DeepEqual(got, []string{"everywhere", "go-only", "tools"}) {
		t.Errorf("tools change: %v", got)
	}
	var none *Set
	if none.For([]string{"a.go"}) != nil || !none.Empty() {
		t.Error("a nil set has no rules")
	}
	if _, ok := none.Rule("x"); ok {
		t.Error("a nil set has no rules")
	}
}

func TestQuotes(t *testing.T) {
	d := Doc{Path: "docs/DESIGN.md", Text: "## Errors\n\nEvery tool call **must** return\na typed error, never a bare string.\n"}
	for _, q := range []string{
		"Every tool call must return a typed error",
		"every tool call   MUST return\n a typed error, never a bare string.",
	} {
		if !d.Quotes(q) {
			t.Errorf("%q should be found", q)
		}
	}
	for _, q := range []string{"Every tool call should return a typed error", "typed", ""} {
		if d.Quotes(q) {
			t.Errorf("%q should not count as a quote", q)
		}
	}
}

type fakeFetcher struct {
	files map[string]string // "repo:path" at the default branch
	err   error
	refs  []string
}

func (f *fakeFetcher) FileAt(_ context.Context, repo, ref, name string) ([]byte, error) {
	f.refs = append(f.refs, ref)
	if f.err != nil {
		return nil, f.err
	}
	if s, ok := f.files[repo+":"+name]; ok {
		return []byte(s), nil
	}
	return nil, nil
}

func TestLoad(t *testing.T) {
	f := &fakeFetcher{files: map[string]string{
		"go-steer/.github:surveyor.yaml": "rules: [{id: org-rule, rule: from the org}]",
		"go-steer/surveyor:.github/surveyor.yaml": `
rules: [{id: repo-rule, rule: from the repo}]
principles: [docs/DESIGN.md, docs/gone.md]
playbook: docs/review.md
`,
		"go-steer/surveyor:docs/DESIGN.md": "Design.",
		"go-steer/surveyor:docs/review.md": "Review this way.",
	}}
	s, err := Load(context.Background(), f, "go-steer/surveyor")
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(s.Rules); !reflect.DeepEqual(got, []string{"org-rule", "repo-rule"}) {
		t.Errorf("rules = %v", got)
	}
	if len(s.Principles) != 1 || s.Principles[0].Text != "Design." {
		t.Errorf("principles = %+v", s.Principles)
	}
	if s.Playbook == nil || s.Playbook.Text != "Review this way." {
		t.Errorf("playbook = %+v", s.Playbook)
	}
	if len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], "docs/gone.md") {
		t.Errorf("warnings = %v", s.Warnings)
	}
	for _, ref := range f.refs {
		if ref != "" {
			t.Errorf("read at %q; everything comes from the default branch", ref)
		}
	}

	// A broken layer is skipped with a warning; the other still applies.
	f.files["go-steer/surveyor:.github/surveyor.yaml"] = "rules: ["
	s, err = Load(context.Background(), f, "go-steer/surveyor")
	if err != nil || !reflect.DeepEqual(ids(s.Rules), []string{"org-rule"}) || len(s.Warnings) != 1 {
		t.Errorf("broken repo file: %v, %v, %v", ids(s.Rules), s.Warnings, err)
	}

	// No files at all is an empty set.
	s, err = Load(context.Background(), &fakeFetcher{}, "o/r")
	if err != nil || !s.Empty() || len(s.Warnings) != 0 {
		t.Errorf("no files: %+v, %v", s, err)
	}

	// Failing to read fails the load.
	if _, err := Load(context.Background(), &fakeFetcher{err: errors.New("HTTP 502")}, "o/r"); err == nil {
		t.Error("a fetch error should fail the load")
	}
}

// Principles and playbook share one budget, since they go into every
// finder prompt beside the diff.
func TestLoadDocBudget(t *testing.T) {
	big := strings.Repeat("x", maxDocBytes)
	f := &fakeFetcher{files: map[string]string{
		"o/r:.github/surveyor.yaml": "principles: [a.md, b.md, c.md]\nplaybook: p.md",
		"o/r:a.md":                  big, "o/r:b.md": big, "o/r:c.md": big, "o/r:p.md": "playbook",
	}}
	s, err := Load(context.Background(), f, "o/r")
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, d := range s.Principles {
		total += len(d.Text)
	}
	if len(s.Principles) != 2 || s.Playbook != nil || total > maxAllDocsBytes+64 {
		t.Errorf("%d principles, %d bytes, playbook %v; want two within the budget and no playbook", len(s.Principles), total, s.Playbook)
	}
	if len(s.Warnings) != 2 {
		t.Errorf("warnings = %v", s.Warnings)
	}
}

// A whole short document can be quoted; a short fragment of a longer one
// can't.
func TestQuotesShortDocument(t *testing.T) {
	if !(Doc{Text: "No panics."}).Quotes("no panics.") {
		t.Error("the whole of a short principle should count as a quote")
	}
	if (Doc{Text: "No panics in library code."}).Quotes("No panics.") {
		t.Error("a short fragment of a longer document should not count")
	}
}

type checkingFetcher struct {
	*fakeFetcher
	readable bool
	err      error
}

func (c checkingFetcher) Readable(context.Context, string) (bool, error) { return c.readable, c.err }

// A missing organisation file is no rules only when the .github repository
// is readable; otherwise the review is warned that the layer was skipped.
func TestLoadUnreadableOrgRepo(t *testing.T) {
	ff := &fakeFetcher{files: map[string]string{"o/r:.github/surveyor.yaml": "rules: [{id: local, rule: x}]"}}
	s, err := Load(context.Background(), checkingFetcher{fakeFetcher: ff, readable: false}, "o/r")
	if err != nil || len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], "o/.github does not exist or this installation can't read it") || len(s.Rules) != 1 {
		t.Errorf("unreadable: %+v, %v", s, err)
	}
	s, err = Load(context.Background(), checkingFetcher{fakeFetcher: ff, readable: true}, "o/r")
	if err != nil || len(s.Warnings) != 0 {
		t.Errorf("readable, no file: %+v, %v", s.Warnings, err)
	}
	if _, err := Load(context.Background(), checkingFetcher{fakeFetcher: ff, err: errors.New("HTTP 502")}, "o/r"); err == nil {
		t.Error("a failed readability check should fail the load")
	}
	ff.files["o/.github:surveyor.yaml"] = "rules: [{id: org, rule: y}]"
	if s, err := Load(context.Background(), checkingFetcher{fakeFetcher: ff, readable: false}, "o/r"); err != nil || len(s.Warnings) != 0 || len(s.Rules) != 2 {
		t.Errorf("an org file that was read needs no check: %+v, %v", s, err)
	}
}

// Rule text counts against a per-layer budget, and a document cut on
// reading is reported.
func TestRuleAndDocLimits(t *testing.T) {
	var b strings.Builder
	b.WriteString("rules:\n")
	for i := 0; i*(maxRuleBytes-100) <= maxLayerRuleBytes; i++ {
		fmt.Fprintf(&b, "  - {id: r%d, rule: %s}\n", i, strings.Repeat("x", maxRuleBytes-100))
	}
	if _, err := Parse([]byte(b.String()), "repo"); err == nil || !strings.Contains(err.Error(), "together") {
		t.Errorf("a layer over the rule-text budget: %v", err)
	}
	f := &fakeFetcher{files: map[string]string{
		"o/r:.github/surveyor.yaml": "playbook: p.md",
		"o/r:p.md":                  strings.Repeat("x", maxDocBytes+1),
	}}
	s, err := Load(context.Background(), f, "o/r")
	if err != nil || s.Playbook == nil || len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], "p.md truncated") {
		t.Errorf("an oversized playbook: %+v, %v", s.Warnings, err)
	}
}
