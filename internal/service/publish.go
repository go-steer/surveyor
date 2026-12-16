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

package service

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/go-steer/surveyor/internal/review"
	"github.com/go-steer/surveyor/internal/route"
)

// diffLines maps each file in a unified diff to the new-side line numbers
// the diff shows (added and context lines). GitHub accepts an inline
// review comment only on such a line.
func diffLines(diff string) map[string]map[int]bool {
	out := map[string]map[int]bool{}
	var file string
	line := 0
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "+++ "):
			file = ""
			if p, ok := strings.CutPrefix(l, "+++ b/"); ok {
				file = p
				out[file] = map[int]bool{}
			}
		case strings.HasPrefix(l, "@@ "):
			// @@ -a,b +c,d @@
			if i := strings.Index(l, "+"); i >= 0 {
				rest := l[i+1:]
				if j := strings.IndexAny(rest, ", "); j >= 0 {
					rest = rest[:j]
				}
				line, _ = strconv.Atoi(rest)
			}
		case file == "":
		case strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++"):
			out[file][line] = true
			line++
		case strings.HasPrefix(l, " "):
			out[file][line] = true
			line++
		}
		// Deleted lines ("-") and "\ No newline" markers don't advance the
		// new side.
	}
	return out
}

// shadowNote opens every shadow-mode review so readers know it is advisory.
const shadowNote = "**surveyor (shadow mode).** Its verdict is advisory and never blocks a merge. Inline comments are review threads like any other: fix the finding or answer it, then resolve the thread (repositories that require conversation resolution block the merge until every thread is resolved). Findings were checked by a second pass before posting."

// enforceNote opens every enforce-mode review.
const enforceNote = "**surveyor review.** Blocking findings are inline threads, and the `surveyor` check fails while any is open: fix the finding, or reply with why it doesn't apply, then resolve the thread. Findings were checked by a second pass before posting."

// enforcedWords is an enforce-mode review's outcome.
func enforcedWords(res *review.Result) string {
	switch n := len(res.Blocking()); {
	case !res.Coverage.Complete():
		return "incomplete review: the check fails until a re-run or a human review"
	case n == 1:
		return "1 blocking finding"
	case n > 1:
		return fmt.Sprintf("%d blocking findings", n)
	}
	return "no blocking findings"
}

// buildReview renders a result as one COMMENT review: each blocking
// finding as an inline thread, everything else in the body. A finding on
// a line the diff doesn't show sits on the nearest line it does show in
// the same file, saying which line it means: threads get answered and
// resolved, body lists mostly don't (91% against 41% of blocking findings
// fixed in shadow mode). Only a finding in a file the change doesn't
// touch, where GitHub takes no comment, goes in the body.
func buildReview(res *review.Result, diff string, m reviewMeta) (body string, comments []reviewComment) {
	lines := diffLines(diff)
	var inBody []review.Finding
	// In enforce mode a blocking thread is tagged, so the gate can count
	// it; shadow-mode threads stay untagged and never gate.
	tag := func(body string) string {
		if m.Enforce {
			return body + "\n" + blockingMarker
		}
		return body
	}
	for _, f := range res.Blocking() {
		switch at, ok := nearestLine(lines[f.File], f.Line); {
		case !ok:
			inBody = append(inBody, f)
		case at == f.Line:
			comments = append(comments, reviewComment{Path: f.File, Line: f.Line, Side: "RIGHT", Body: tag(findingText(f))})
		default:
			comments = append(comments, reviewComment{Path: f.File, Line: at, Side: "RIGHT",
				Body: tag(fmt.Sprintf("%s\n\n_About line %d, which this change doesn't show: the comment sits on the nearest line it does._", findingText(f), f.Line))})
		}
	}
	// Should-fix findings are threads too, marked as not blocking: real
	// defects get answered where they are, but don't hold the outcome.
	var shouldFixBody []review.Finding
	for _, f := range res.ShouldFix() {
		if lines[f.File][f.Line] {
			comments = append(comments, reviewComment{Path: f.File, Line: f.Line, Side: "RIGHT", Body: shouldFixText(f)})
		} else {
			shouldFixBody = append(shouldFixBody, f)
		}
	}
	var b strings.Builder
	if m.Enforce {
		b.WriteString(enforceNote + "\n\n")
	} else {
		b.WriteString(shadowNote + "\n\n")
	}
	if k := kindNote(m); k != "" {
		b.WriteString(k + "\n\n")
	}
	if len(res.Findings) == 0 {
		b.WriteString("No findings. ")
	}
	if m.Enforce {
		fmt.Fprintf(&b, "Outcome: **%s**.%s\n\n", enforcedWords(res), coverageNote(res.Coverage))
	} else {
		fmt.Fprintf(&b, "Outcome if enforced: **%s**.%s\n\n", outcomeWords(res.Outcome()), coverageNote(res.Coverage))
	}

	if len(inBody) > 0 {
		b.WriteString("### Blocking, in files this change doesn't touch\n\n")
		for _, f := range inBody {
			fmt.Fprintf(&b, "- `%s:%d` %s\n", f.File, f.Line, findingText(f))
		}
		b.WriteString("\n")
	}
	if len(shouldFixBody) > 0 {
		b.WriteString("### Should fix (not blocking), outside the diff\n\n")
		for _, f := range shouldFixBody {
			fmt.Fprintf(&b, "- `%s:%d` %s%s\n", f.File, f.Line, oneLine(f.Summary), ruleTag(f))
		}
		b.WriteString("\n")
	}
	if pre := res.PreExisting(); len(pre) > 0 {
		b.WriteString("### Pre-existing (not introduced here)\n\n")
		for _, f := range pre {
			fmt.Fprintf(&b, "- `%s:%d` %s%s\n", f.File, f.Line, oneLine(f.Summary), ruleTag(f))
		}
		b.WriteString("\n")
	}
	if nits := res.Nits(); len(nits) > 0 {
		fmt.Fprintf(&b, "<details><summary>Nits (%d)</summary>\n\n", len(nits))
		for _, f := range nits {
			fmt.Fprintf(&b, "- `%s:%d` %s%s\n", f.File, f.Line, oneLine(f.Summary), ruleTag(f))
		}
		b.WriteString("\n</details>\n")
	}
	fmt.Fprintf(&b, "\n<sub>%s%d candidate findings refuted by verification · $%.2f · %s</sub>\n",
		laneNote(m.Lane, " · "), len(res.Refuted), res.Usage.CostUSD, res.Duration.Round(1e9))
	if m.Head != "" {
		b.WriteString(marker(m.Kind, m.Head) + "\n")
	}
	return b.String(), comments
}

// nearestLine is the line in lines (a file's commentable lines) closest to
// want, the earlier one on a tie; false when the file has none.
func nearestLine(lines map[int]bool, want int) (int, bool) {
	best, ok := 0, false
	for l := range lines {
		d, bd := abs(l-want), abs(best-want)
		if !ok || d < bd || (d == bd && l < best) {
			best, ok = l, true
		}
	}
	return best, ok
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// kindNote says what an incremental or final review covered; empty for a
// full review.
func kindNote(m reviewMeta) string {
	switch m.Kind {
	case KindIncremental:
		return fmt.Sprintf("Incremental review: the commits since %s, with earlier findings and replies taken into account.", short(m.Since))
	case KindFinal:
		return "Final review: one fresh look at the whole change now that it has gone quiet. It posts no check, so it doesn't hold up a merge; blocking findings are threads as usual."
	}
	return ""
}

// shouldFixText is a should-fix finding's thread: the finding, marked as
// not blocking.
func shouldFixText(f review.Finding) string {
	return fmt.Sprintf("**%s** (%s; should fix, not blocking)\n\n%s%s", oneLine(f.Summary), f.Verdict, strings.TrimSpace(f.FailureScenario), citation(f))
}

func findingText(f review.Finding) string {
	return fmt.Sprintf("**%s** (%s)\n\n%s%s", oneLine(f.Summary), f.Verdict, strings.TrimSpace(f.FailureScenario), citation(f))
}

// ruleTag is a one-line finding's rule, if it cites one.
func ruleTag(f review.Finding) string {
	if f.Rule == "" {
		return ""
	}
	return " (rule `" + f.Rule + "`)"
}

// citation names the review rule or design principle a finding rests on,
// so a reader can see where the rule came from and argue with the rule
// rather than the finding.
func citation(f review.Finding) string {
	var b strings.Builder
	if f.Rule != "" {
		fmt.Fprintf(&b, "\n\nRule: `%s`", f.Rule)
		if o := f.RuleOrigin; strings.HasPrefix(o, "https://") {
			fmt.Fprintf(&b, " ([learned here](%s))", o)
		}
	}
	if f.Principle != "" {
		fmt.Fprintf(&b, "\n\nPrinciple, from `%s`: “%s”", f.Principle, oneLine(f.Quote))
	}
	if f.SelfReview != "" {
		fmt.Fprintf(&b, "\n\nThe description's adversarial review says: “%s”", oneLine(f.SelfReview))
	}
	return b.String()
}

// checkConclusion is the `surveyor` check's conclusion. The check gates on
// surveyor having reviewed the whole change, never on its verdict: a
// complete review ends neutral (which a required check accepts) whatever it
// found, and blocking findings are enforced as review threads. A review
// that could not read the whole change fails, so a person looks instead.
func checkConclusion(res *review.Result) string {
	if !res.Coverage.Complete() {
		return "failure"
	}
	return "neutral"
}

// checkSummary is the `surveyor` check's output.
func checkSummary(res *review.Result, m reviewMeta) checkOutput {
	title := fmt.Sprintf("Shadow: %s", outcomeWords(res.Outcome()))
	if !res.Coverage.Complete() {
		title = "Review incomplete: needs a human review"
	}
	s := fmt.Sprintf("%d blocking, %d should fix, %d pre-existing, %d nits; %d refuted by verification.%s\n\n%sCost $%.2f, %s.",
		len(res.Blocking()), len(res.ShouldFix()), len(res.PreExisting()), len(res.Nits()), len(res.Refuted),
		coverageNote(res.Coverage)+partsNote(res.Coverage), laneNote(m.Lane, ". "), res.Usage.CostUSD, res.Duration.Round(1e9))
	if k := kindNote(m); k != "" {
		s = k + "\n\n" + s
	}
	if m.Head != "" {
		s += "\n" + marker(m.Kind, m.Head)
	}
	return checkOutput{Title: title, Summary: s}
}

// noChangeSummary is the check output of a head whose change is the same
// as at the last review: a rebase, a force-push or a merge from the base
// branch that left the change's own lines alone.
func noChangeSummary(m reviewMeta) checkOutput {
	why := fmt.Sprintf("The change is the same as at %s, which surveyor already reviewed: the branch was rebased, force-pushed or merged with its base without touching the change's own lines.", short(m.Since))
	if m.Since == m.Head {
		why = "surveyor already reviewed this commit."
	}
	return checkOutput{Title: "Shadow: no change since the last review",
		Summary: why + " Nothing new to review; re-run this check for a fresh full review.\n" + marker(KindIncremental, m.Head)}
}

// partsNote says a diff too large for one prompt was reviewed in parts.
func partsNote(c review.Coverage) string {
	if c.Chunks == 0 {
		return ""
	}
	return fmt.Sprintf(" The diff was reviewed in %d parts.", c.Chunks)
}

// laneNote names the review lane and why it was picked, followed by sep;
// empty when the service doesn't route.
func laneNote(lane *route.Decision, sep string) string {
	if lane == nil {
		return ""
	}
	return "Lane: " + lane.String() + sep
}

func outcomeWords(o review.Outcome) string {
	switch o {
	case review.OutcomeApprove:
		return "would approve"
	case review.OutcomeRequestChanges:
		return "would request changes"
	default:
		return "incomplete review, would not approve"
	}
}

func coverageNote(c review.Coverage) string {
	if c.Complete() {
		return ""
	}
	var why []string
	if c.DiffTruncated {
		why = append(why, "the diff was over the prompt cap")
	}
	if c.FinderHitCap {
		why = append(why, "a finder pass reached its call cap")
	}
	if c.FinderCut {
		why = append(why, "a finder pass was cut short for context")
	}
	if c.VerifiersHitCap > 0 {
		why = append(why, fmt.Sprintf("%d verifiers reached their call cap", c.VerifiersHitCap))
	}
	if c.VerifiersCut > 0 {
		why = append(why, fmt.Sprintf("%d verifiers were cut short for context", c.VerifiersCut))
	}
	return " The review did not read the whole change: " + strings.Join(why, "; ") + "."
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
