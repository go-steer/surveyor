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
	"errors"
	"fmt"
	"strings"
	"sync"

	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"

	"github.com/go-steer/surveyor/internal/rules"
)

// Severity says whether a finding should block approval.
type Severity string

const (
	// SeverityImportant is a defect this change introduces that should
	// hold the merge (see severityCriteria). Only these block approval.
	SeverityImportant Severity = "important"
	// SeverityShouldFix is a real defect this change introduces that is
	// worth fixing but not worth holding the merge.
	SeverityShouldFix Severity = "should_fix"
	// SeverityPreExisting is a real defect the change did not introduce:
	// reported, never blocking.
	SeverityPreExisting Severity = "pre_existing"
	// SeverityNit is minor.
	SeverityNit Severity = "nit"
)

// Verdict is the verifier's judgement of a finding.
type Verdict string

const (
	// VerdictConfirmed: the verifier traced the failure in the code.
	VerdictConfirmed Verdict = "confirmed"
	// VerdictPlausible: likely, but it rests on something the code alone
	// cannot settle (a caller outside the repo, runtime configuration).
	VerdictPlausible Verdict = "plausible"
	// VerdictRefuted: the failure cannot happen as described.
	VerdictRefuted Verdict = "refuted"
)

// Finding is one problem the review found.
type Finding struct {
	File     string   `json:"file"`
	Line     int      `json:"line"`
	Severity Severity `json:"severity"`
	// ClaimedSeverity is the finder's severity when verification lowered
	// it.
	ClaimedSeverity Severity `json:"claimed_severity,omitempty"`
	Category        string   `json:"category"`
	Summary         string   `json:"summary"`
	FailureScenario string   `json:"failure_scenario"`
	// Rule is the review rule the finding cites, by id (package rules).
	Rule string `json:"rule,omitempty"`
	// RuleOrigin links a review thread the rule was learned from.
	RuleOrigin string `json:"rule_origin,omitempty"`
	// Principle is the design document the finding cites, and Quote the
	// passage from it, checked to be there verbatim.
	Principle string `json:"principle,omitempty"`
	Quote     string `json:"quote,omitempty"`
	// SelfReview is the claim in the author's adversarial review that the
	// finding contradicts, checked to be there verbatim.
	SelfReview string `json:"self_review,omitempty"`

	// Set by verification.
	Verdict   Verdict `json:"verdict,omitempty"`
	Reasoning string  `json:"reasoning,omitempty"`
}

func (f Finding) key() string {
	return fmt.Sprintf("%s:%d:%s", f.File, f.Line, strings.ToLower(strings.TrimSpace(f.Summary)))
}

// reportArgs is what the finder sends for one finding. The jsonschema
// descriptions are prompt text: they say what each field must contain.
type reportArgs struct {
	File            string `json:"file" jsonschema:"Path of the file, relative to the repository root, as it is after the change."`
	Line            int    `json:"line" jsonschema:"Line number in the changed file where the problem is, as it is after the change."`
	Severity        string `json:"severity" jsonschema:"important: a defect this change introduces that should block the merge; should_fix: a real defect this change introduces, worth fixing but not blocking; pre_existing: a real defect the change did not introduce; nit: minor."`
	Category        string `json:"category" jsonschema:"One short kebab-case word for the kind of problem, e.g. correctness, concurrency, security, error-handling, test-coverage, docs."`
	Summary         string `json:"summary" jsonschema:"The defect in one sentence."`
	FailureScenario string `json:"failure_scenario" jsonschema:"The concrete inputs or state and the wrong result they produce, traced through the code you read."`
	Rule            string `json:"rule,omitempty" jsonschema:"Only when the change breaks one of the review rules you were given: that rule's id. Empty otherwise."`
	Principle       string `json:"principle,omitempty" jsonschema:"Only when the change goes against one of the design principles documents you were given: that document's path. Empty otherwise."`
	Quote           string `json:"quote,omitempty" jsonschema:"With principle: the passage the change goes against, copied exactly from the document (a sentence or two). The failure scenario must then say how the change breaks it."`
	SelfReview      string `json:"self_review,omitempty" jsonschema:"Only when the finding contradicts a claim in the author's adversarial review (a case it says is handled, an area it says was checked, a test it says fails without the fix): that claim, copied exactly (a sentence). Empty otherwise."`
}

type reportResult struct {
	Recorded bool `json:"recorded"`
}

// findingSink collects reported findings, dropping exact duplicates.
type findingSink struct {
	mu       sync.Mutex
	seen     map[string]bool
	findings []Finding
}

func (s *findingSink) add(f Finding) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	if s.seen[f.key()] {
		return false
	}
	s.seen[f.key()] = true
	s.findings = append(s.findings, f)
	return true
}

func (s *findingSink) all() []Finding {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Finding(nil), s.findings...)
}

// cite checks a finding's citations against the rules the review was
// given, so a finding can't lean on a rule that doesn't apply or a
// passage that isn't there. A rule caps the finding's severity: a nit
// rule never blocks. The error goes back to the finder to correct.
func cite(f *Finding, in reportArgs, set *rules.Set, applicable []rules.Rule) error {
	if id := strings.TrimSpace(in.Rule); id != "" {
		var r rules.Rule
		ok := false
		for _, a := range applicable {
			if a.ID == id {
				r, ok = a, true
				break
			}
		}
		if !ok {
			return fmt.Errorf("rule %q is not one of the review rules for this change; leave rule empty or use an id from the list", id)
		}
		f.Rule = id
		if len(r.Origin) > 0 {
			f.RuleOrigin = r.Origin[0]
		}
		if f.Severity != SeverityPreExisting && introducedRank(f.Severity) > introducedRank(Severity(r.Severity)) {
			f.ClaimedSeverity, f.Severity = f.Severity, Severity(r.Severity)
		}
	}
	if path := strings.TrimSpace(in.Principle); path != "" {
		d, ok := set.Principle(path)
		if !ok {
			return fmt.Errorf("principle %q is not one of the design principles documents; leave principle empty or use a path from the list", path)
		}
		quote := strings.TrimSpace(in.Quote)
		if !d.Quotes(quote) {
			return fmt.Errorf("the quote is not in %s; copy the passage exactly, or leave principle and quote empty if no passage applies", path)
		}
		f.Principle, f.Quote = path, quote
	} else if strings.TrimSpace(in.Quote) != "" {
		return errors.New("a quote needs the principle it comes from")
	}
	return nil
}

// citeSelfReview sets the claim from the author's adversarial review that
// a finding contradicts, once it is checked to be there, so a finding
// can't pin a claim on the author that they never made.
func citeSelfReview(f *Finding, claim, selfReview string) error {
	claim = strings.TrimSpace(claim)
	switch {
	case claim == "":
		return nil
	case selfReview == "":
		return errors.New("the pull request has no adversarial review; leave self_review empty")
	case !(rules.Doc{Text: selfReview}).Quotes(claim):
		return errors.New("self_review is not in the author's adversarial review; copy the claim exactly, or leave self_review empty")
	}
	f.SelfReview = claim
	return nil
}

// raiseToFloor raises a confirmed finding to the floor of the rule it
// cites. A floor is the rule's owners deciding that the class always
// matters this much (data loss, say), so it holds even where the
// verifiers rated the finding lower or disagreed. Plausible findings and
// pre-existing ones keep their severity: the floor is for defects the
// change brings in and a verifier confirmed.
func raiseToFloor(f Finding, rs []rules.Rule) Finding {
	if f.Rule == "" || f.Verdict != VerdictConfirmed || f.Severity == SeverityPreExisting {
		return f
	}
	for _, r := range rs {
		if r.ID != f.Rule || r.Floor == "" {
			continue
		}
		if floor := Severity(r.Floor); introducedRank(f.Severity) < introducedRank(floor) {
			f.Reasoning += fmt.Sprintf("\n\nRaised from %s to %s: rule %s sets that as its floor.", f.Severity, floor, r.ID)
			f.Severity = floor
			if introducedRank(f.ClaimedSeverity) <= introducedRank(f.Severity) {
				// ClaimedSeverity records a lowering; after the raise
				// there is none left to record.
				f.ClaimedSeverity = ""
			}
		}
		break
	}
	return f
}

// introducedRank orders the severities of defects a change introduces:
// nit, should_fix, important.
func introducedRank(s Severity) int {
	switch s {
	case SeverityImportant:
		return 3
	case SeverityShouldFix:
		return 2
	case SeverityNit:
		return 1
	}
	return 0
}

func newReportTool(sink *findingSink, set *rules.Set, applicable []rules.Rule, selfReview string) (tool.Tool, error) {
	return functiontool.New(functiontool.Config{
		Name: "report_finding",
		Description: "Record one problem in the change. Call it once per distinct problem, " +
			"only after reading the code that shows the failure.",
	}, func(_ adkagent.Context, in reportArgs) (reportResult, error) {
		f := Finding{
			File:            strings.TrimPrefix(strings.TrimSpace(in.File), "./"),
			Line:            in.Line,
			Severity:        Severity(strings.TrimSpace(in.Severity)),
			Category:        strings.TrimSpace(in.Category),
			Summary:         strings.TrimSpace(in.Summary),
			FailureScenario: strings.TrimSpace(in.FailureScenario),
		}
		switch f.Severity {
		case SeverityImportant, SeverityShouldFix, SeverityPreExisting, SeverityNit:
		default:
			return reportResult{}, fmt.Errorf("severity must be important, should_fix, pre_existing or nit, not %q", in.Severity)
		}
		if f.File == "" || f.Summary == "" || f.FailureScenario == "" {
			return reportResult{}, errors.New("file, summary and failure_scenario are required")
		}
		if err := cite(&f, in, set, applicable); err != nil {
			return reportResult{}, err
		}
		if err := citeSelfReview(&f, in.SelfReview, selfReview); err != nil {
			return reportResult{}, err
		}
		return reportResult{Recorded: sink.add(f)}, nil
	})
}

type verdictArgs struct {
	Verdict   string `json:"verdict" jsonschema:"confirmed: you traced the failure in the code; plausible: likely, but it depends on something the code cannot settle; refuted: it cannot happen as described."`
	Severity  string `json:"severity,omitempty" jsonschema:"Required unless refuted: important, should_fix, nit or pre_existing, by the criteria in your instructions. At most the claimed severity."`
	Reasoning string `json:"reasoning" jsonschema:"What you read and why it supports the verdict, citing files and lines."`
}

type verdictResult struct {
	Recorded bool `json:"recorded"`
}

// verdictBox holds a verifier's single verdict.
type verdictBox struct {
	mu        sync.Mutex
	verdict   Verdict
	severity  Severity
	reasoning string
}

func (b *verdictBox) get() (Verdict, Severity, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.verdict, b.severity, b.reasoning
}

func newVerdictTool(box *verdictBox) (tool.Tool, error) {
	return functiontool.New(functiontool.Config{
		Name:        "submit_verdict",
		Description: "Record your verdict on the claimed problem. Call it exactly once, after reading the code.",
	}, func(_ adkagent.Context, in verdictArgs) (verdictResult, error) {
		v := Verdict(strings.TrimSpace(in.Verdict))
		switch v {
		case VerdictConfirmed, VerdictPlausible, VerdictRefuted:
		default:
			return verdictResult{}, fmt.Errorf("verdict must be confirmed, plausible or refuted, not %q", in.Verdict)
		}
		s := Severity(strings.TrimSpace(in.Severity))
		switch {
		case s == "" && v == VerdictRefuted:
		case s == SeverityImportant, s == SeverityShouldFix, s == SeverityNit, s == SeverityPreExisting:
		default:
			// A verifier that leaves severity out would keep the finder's,
			// which is what verification is meant to check.
			return verdictResult{}, fmt.Errorf("a %s verdict needs a severity: important, should_fix, nit or pre_existing (got %q)", v, in.Severity)
		}
		box.mu.Lock()
		defer box.mu.Unlock()
		box.verdict, box.severity, box.reasoning = v, s, strings.TrimSpace(in.Reasoning)
		return verdictResult{Recorded: true}, nil
	})
}

// rank orders the severities a verifier may lower a finding through:
// important, then should_fix, then nit. pre_existing sits outside it.
func rank(s Severity) int {
	switch s {
	case SeverityImportant:
		return 3
	case SeverityShouldFix:
		return 2
	case SeverityNit:
		return 1
	}
	return 0
}

// settle is a finding's severity after verification: the verifier's, if
// it gave one that doesn't raise the claim. Calling a finding
// pre_existing is always allowed: it says who introduced the defect, not
// how bad it is.
func settle(claimed, verified Severity) Severity {
	switch {
	case verified == "":
		return claimed
	case verified == SeverityPreExisting:
		return verified
	case claimed == SeverityPreExisting || rank(verified) > rank(claimed):
		return claimed
	}
	return verified
}
