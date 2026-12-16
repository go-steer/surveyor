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
)

func TestSelfReview(t *testing.T) {
	for name, c := range map[string]struct{ body, want string }{
		"heading up to the next one": {
			body: "## Summary\nAdds X.\n\n## Adversarial review\nChecked retries on 4xx.\n### Findings\nNone left.\n## Test plan\ngo test",
			want: "Checked retries on 4xx.\n### Findings\nNone left.",
		},
		"heading to the end":              {body: "# Adversarial Review\r\nThe nil map case is handled.", want: "The nil map case is handled."},
		"commit-body paragraph":           {body: "fix: x\n\nAdversarial review: ran the skeptic pass;\nthe race on close is fixed.\n\nOther text.", want: "ran the skeptic pass;\nthe race on close is fixed."},
		"bold lead":                       {body: "**Adversarial review:** checked the error path.", want: "checked the error path."},
		"label on its own line":           {body: "**Adversarial review:**\n\n- checked retries on 4xx\n- nil map handled\n\nMore text.", want: "- checked retries on 4xx\n- nil map handled"},
		"empty label, then heading":       {body: "Adversarial review:\n\n## Test plan\ngo test ./...\n\nNotes", want: ""},
		"label, list, heading":            {body: "Adversarial review:\n- nil map handled\n## Test plan\ngo test", want: "- nil map handled"},
		"template comment only":           {body: "## Adversarial review\n<!-- Describe the risks you checked,\nand what you did about each -->\n\n## Test plan", want: ""},
		"comment beside text":             {body: "## Adversarial review\n<!-- hint -->\nChecked the 4xx path.", want: "Checked the 4xx path."},
		"comment mentioned in prose":      {body: "## Summary\nIgnore `<!--` in markdown.\n\n## Adversarial review\nChecked nil map.\n\n## Test plan\n<!-- template -->", want: "Checked nil map."},
		"comment syntax in review":        {body: "## Adversarial review\nStrips `<!--` to `-->` spans.\n## Next", want: "Strips `<!--` to `-->` spans."},
		"comment inside a fence":          {body: "## Adversarial review\n~~~\n<!-- kept -->\n~~~\nok", want: "~~~\n<!-- kept -->\n~~~\nok"},
		"unclosed comment":                {body: "## Adversarial review\n<!-- fill in\nChecked nil map.", want: ""},
		"comment inside a paragraph":      {body: "Adversarial review: checked retries;\n<!-- hint -->\nnil map handled.\n\nMore.", want: "checked retries;\nnil map handled."},
		"paragraph mention, then heading": {body: "Adversarial review: see below.\n\n## Adversarial review\nChecked nil map.", want: "Checked nil map."},
		"text on the heading line":        {body: "## Adversarial review: checked X and Y.\nAlso Z.\n## Next", want: "checked X and Y.\nAlso Z."},
		"empty heading, paragraph form":   {body: "## Adversarial review\n## Test plan\nok\n\nAdversarial review: checked X.", want: "checked X."},
		"inline code is not a fence":      {body: "```foo``` was checked.\n\n## Adversarial review\nChecked nil map.", want: "Checked nil map."},
		"longer fence holds a short one":  {body: "## Adversarial review\nChecked:\n````\n```\n## not a heading\n````\nDone.\n## Next", want: "Checked:\n````\n```\n## not a heading\n````\nDone."},
		"heading inside a fence is code":  {body: "```\n## Adversarial review\nfake\n```\n## Adversarial review\nreal", want: "real"},
		"fence ends a paragraph":          {body: "Adversarial review: checked X.\n```\ncode\n```", want: "checked X."},
		"none":                            {body: "## Summary\nNo review section here.", want: ""},
		"mentioned, not a section":        {body: "This PR skips the adversarial review for docs.", want: ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := selfReview(c.body); got != c.want {
				t.Errorf("selfReview = %q, want %q", got, c.want)
			}
		})
	}
	if got := selfReview("## Adversarial review\n" + strings.Repeat("x", 2*maxSelfReview)); len(got) != maxSelfReview {
		t.Errorf("len = %d, want the cap %d", len(got), maxSelfReview)
	}
}

func TestCiteSelfReview(t *testing.T) {
	sr := "Checked: retries stop on 4xx errors.\nThe regression test fails on the pre-fix code."
	var f Finding
	if err := citeSelfReview(&f, "retries stop on 4xx  errors", sr); err != nil || f.SelfReview == "" {
		t.Errorf("a claim in the review = %v, %q; want it set", err, f.SelfReview)
	}
	if err := citeSelfReview(&Finding{}, "every path was fuzzed", sr); err == nil {
		t.Error("a claim not in the review should be refused")
	}
	if err := citeSelfReview(&Finding{}, "retries stop on 4xx errors", ""); err == nil {
		t.Error("a claim with no review should be refused")
	}
	if err := citeSelfReview(&Finding{}, "", ""); err != nil {
		t.Errorf("no claim = %v, want nil", err)
	}
}

func TestPromptsCarrySelfReview(t *testing.T) {
	in := Input{PR: PullRequest{Repo: "o/r", Number: 1, Body: "## Adversarial review\nThe nil map case is handled.", Diff: "diff --git a/a.go b/a.go\n"}}
	p := finderPrompt(in, 1<<20, diffPart{Diff: in.PR.Diff, Index: 1, Total: 1})
	if !strings.Contains(p, "<author_self_review>\nThe nil map case is handled.\n</author_self_review>") || !strings.Contains(p, "never as assurance") {
		t.Errorf("finder prompt lacks the self-review block:\n%s", p)
	}
	if p := finderPrompt(Input{PR: PullRequest{Repo: "o/r", Number: 1, Body: "no section"}}, 1<<20, diffPart{Index: 1, Total: 1}); strings.Contains(p, "author_self_review") {
		t.Error("a description without a self-review shouldn't get the block")
	}
	v := verifierPrompt(in, Finding{File: "a.go", Line: 1, SelfReview: "The nil map case is handled."})
	if !strings.Contains(v, "<self_review_claim>") || !strings.Contains(v, "not evidence") {
		t.Errorf("verifier prompt lacks the claim:\n%s", v)
	}
}
