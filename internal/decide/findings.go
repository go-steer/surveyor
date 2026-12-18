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

package decide

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-steer/surveyor/internal/review"
)

// PricePerInputToken is gemini-decision-2's price (output is free).
const PricePerInputToken = 0.10 / 1e6

// DefaultBudget is the input tokens a request aims under (the model takes
// 262,144).
const DefaultBudget = 230000

// Header introduces a pull request in a decision input.
func Header(repo string, number int, title, body string) string {
	return fmt.Sprintf("Pull request %s#%d: %s\n\n%s\n\n", repo, number, title, clip(body, 4000))
}

// tooManyTokens matches the service's error for an input over the limit.
var tooManyTokens = regexp.MustCompile(`exceeds the maximum number of tokens allowed .*input token count: (\d+)`)

// AskAboutChange asks qs about header, the diff cut to fit budget tokens
// (keeping the files in keep first), and tail. Tokens per byte vary with
// the diff, so when the service counts more than it allows, the diff is
// cut again in proportion to what was sent (a diff well under the byte
// limit can still be over in tokens). cut says whether any of the diff was
// left out.
func (c *Client) AskAboutChange(ctx context.Context, header, diff string, keep map[string]bool, tail string, qs map[string]Question, budget int) (resp *Response, cut bool, err error) {
	limit := budget*3 - len(header) - len(tail)
	for try := 0; ; try++ {
		d, cut := FitDiff(diff, keep, limit)
		resp, err := c.Decide(ctx, header+"The change (unified diff):\n\n"+d+tail, qs)
		if m := tooManyTokens.FindStringSubmatch(fmt.Sprint(err)); m != nil && try < 2 {
			got, _ := strconv.Atoi(m[1])
			limit = int(float64(min(limit, len(d))) * float64(budget) / float64(max(got, 1)) * 0.9)
			continue
		}
		return resp, cut, err
	}
}

// FindingScore is the model's answers about one finding.
type FindingScore struct {
	// PReal, PNit and PFalse are the probabilities of the judge's three
	// labels: a real defect, a true but minor point, a false alarm.
	PReal  float64 `json:"p_real"`
	PNit   float64 `json:"p_nit"`
	PFalse float64 `json:"p_false"`
	// PBlock is the probability the finding should block the merge.
	PBlock float64 `json:"p_block"`
}

// The replay judge's definitions (dev/replay/judge.go): the evaluation
// measured the model against the judge's labels.
var labelOptions = map[string]string{
	"real":           "The failure the finding describes can actually happen in this code, and it matters: wrong behaviour, a crash, a race, a security hole, lost data, a broken contract, or a violation of a rule the repository states for itself. Also real when it names a genuine defect but gets a detail of the scenario slightly wrong.",
	"nit":            "True, but minor: style, naming, wording, a missing comment, a test that could be tighter, a theoretical edge case with no realistic trigger. A careful maintainer would not hold the merge for it.",
	"false_positive": "The failure cannot happen as described (the code already handles it, the premise about the code is wrong, the API behaves differently), or the finding misreads the change.",
}

// ScoreFindings asks, for each finding, whether it is real, a nit or a
// false alarm and whether it should block, given the change. The model
// sees the severity the finder claimed (before verification lowered it),
// as it was evaluated. It returns one FindingScore per finding, in order, the
// input tokens billed, and whether any of the diff was left out.
func (c *Client) ScoreFindings(ctx context.Context, header, diff string, findings []review.Finding, budget int) ([]FindingScore, int, bool, error) {
	scores := make([]FindingScore, len(findings))
	tokens, truncated := 0, false
	const perRequest = MaxQuestions/2 - 10
	for start := 0; start < len(findings); start += perRequest {
		end := min(start+perRequest, len(findings))
		var list strings.Builder
		files := map[string]bool{}
		qs := map[string]Question{}
		for i := start; i < end; i++ {
			f := findings[i]
			sev := f.Severity
			if f.ClaimedSeverity != "" {
				sev = f.ClaimedSeverity
			}
			files[f.File] = true
			id := fmt.Sprintf("F%d", i+1)
			fmt.Fprintf(&list, "[%s] %s:%d (%s; the reviewer called it %s)\n%s\nFailure scenario: %s\n\n",
				id, f.File, f.Line, f.Category, sev, strings.TrimSpace(f.Summary), strings.TrimSpace(f.FailureScenario))
			qs[fmt.Sprintf("f%d_label", i+1)] = Choice(
				fmt.Sprintf("Judge review finding [%s] from the list in the input against the change: does the failure it describes happen, and does it matter?", id), labelOptions)
			qs[fmt.Sprintf("f%d_block", i+1)] = Yes(
				fmt.Sprintf("Should finding [%s] block the merge until it is fixed? A careful maintainer holds a merge for a defect that can realistically cause wrong behaviour, a crash, lost data, a security hole or a broken contract; not for style, wording, tighter tests or theoretical edge cases.", id),
				"block the merge", "don't block")
		}
		tail := "\nFindings that automated reviewers reported on this change:\n\n" + list.String()
		resp, cut, err := c.AskAboutChange(ctx, header, diff, files, tail, qs, budget)
		if err != nil {
			return nil, tokens, truncated, fmt.Errorf("findings %d-%d: %w", start+1, end, err)
		}
		tokens += resp.InputTokens
		truncated = truncated || cut
		for i := start; i < end; i++ {
			sc, err := findingScore(resp.Answers, i+1)
			if err != nil {
				return nil, tokens, truncated, err
			}
			scores[i] = sc
		}
	}
	return scores, tokens, truncated, nil
}

// findingScore reads finding n's two answers. One missing or malformed
// (no label probabilities, or ones that don't sum to 1) is an error: a
// zero would read as a confident "not real, don't block".
func findingScore(answers map[string]Answer, n int) (FindingScore, error) {
	lk, bk := fmt.Sprintf("f%d_label", n), fmt.Sprintf("f%d_block", n)
	l, ok := answers[lk]
	if !ok || l.Type != "choice" {
		return FindingScore{}, fmt.Errorf("decide: no choice answer for %s", lk)
	}
	sum := 0.0
	for _, k := range []string{"real", "nit", "false_positive"} {
		p, ok := l.Probabilities[k]
		if !ok || p < 0 || p > 1 {
			return FindingScore{}, fmt.Errorf("decide: %s has no probability for %q", lk, k)
		}
		sum += p
	}
	if sum < 0.98 || sum > 1.02 {
		return FindingScore{}, fmt.Errorf("decide: %s probabilities sum to %.3f", lk, sum)
	}
	// The type tells an absent answer from a zero; the service documents
	// [0.01, 0.99], but 0 or 1 is still an answer.
	b, ok := answers[bk]
	if !ok || b.Type != "noul" || b.Yes < 0 || b.Yes > 1 {
		return FindingScore{}, fmt.Errorf("decide: no yes/no answer for %s", bk)
	}
	return FindingScore{PReal: l.Probabilities["real"], PNit: l.Probabilities["nit"], PFalse: l.Probabilities["false_positive"], PBlock: b.Yes}, nil
}

// FitDiff keeps a unified diff under limit bytes by dropping whole files:
// the files in keep first, then the smallest. A dropped file leaves a
// one-line note. cut says whether any file was dropped.
func FitDiff(diff string, keep map[string]bool, limit int) (string, bool) {
	if len(diff) <= limit {
		return diff, false
	}
	parts := strings.SplitAfter(diff, "\ndiff --git ")
	type file struct {
		text, name string
		keep       bool
		i          int
	}
	var fs []file
	for i, p := range parts {
		if i > 0 {
			p = "diff --git " + p
		}
		p = strings.TrimSuffix(p, "diff --git ")
		name, kept := diffPaths(p, keep)
		fs = append(fs, file{p, name, kept, i})
	}
	sorted := append([]file(nil), fs...)
	sort.SliceStable(sorted, func(a, b int) bool {
		ka, kb := sorted[a].keep, sorted[b].keep
		if ka != kb {
			return ka
		}
		return len(sorted[a].text) < len(sorted[b].text)
	})
	kept := map[int]bool{}
	size := 0
	for _, f := range sorted {
		note := 80 + len(f.name)
		if size+len(f.text) <= limit-note*len(fs) {
			kept[f.i] = true
			size += len(f.text)
		}
	}
	var b strings.Builder
	for _, f := range fs {
		if kept[f.i] {
			b.WriteString(f.text)
		} else {
			fmt.Fprintf(&b, "[diff of %s left out: %d lines]\n", f.name, strings.Count(f.text, "\n"))
		}
	}
	return b.String(), true
}

// diffPaths names one file's section of a unified diff by its path after
// the change (before it, for a deletion), from the ---/+++ lines or a
// rename's lines, unquoting git's C-quoted paths, and says whether keep
// has either path: findings name the new path of a renamed file.
func diffPaths(section string, keep map[string]bool) (string, bool) {
	var before, after string
	// The header lines end at the first hunk; past it, "--- " starts a
	// removed line.
header:
	for _, line := range strings.SplitN(section, "\n", 12) {
		switch {
		case strings.HasPrefix(line, "--- "):
			before = diffPath(strings.TrimPrefix(line, "--- "), "a/")
		case strings.HasPrefix(line, "+++ "):
			after = diffPath(strings.TrimPrefix(line, "+++ "), "b/")
		case strings.HasPrefix(line, "rename from "):
			before = diffPath(strings.TrimPrefix(line, "rename from "), "")
		case strings.HasPrefix(line, "rename to "):
			after = diffPath(strings.TrimPrefix(line, "rename to "), "")
		case strings.HasPrefix(line, "@@"):
			break header
		}
	}
	if before == "" && after == "" {
		// No ---/+++ lines (a mode change, a binary file): the header.
		first, _, _ := strings.Cut(section, "\n")
		h := strings.TrimPrefix(first, "diff --git ")
		if a, b, ok := strings.Cut(h, " b/"); ok && !strings.HasPrefix(h, `"`) {
			before, after = strings.TrimPrefix(a, "a/"), b
		} else if i := strings.Index(h, `" "`); strings.HasPrefix(h, `"`) && i > 0 {
			before, after = diffPath(h[:i+1], "a/"), diffPath(h[i+2:], "b/")
		}
	}
	name := after
	if name == "" {
		name = before
	}
	return name, keep[after] || keep[before]
}

// diffPath is a path from a diff line without its a/ or b/ prefix,
// unquoted; "" for /dev/null.
func diffPath(s, prefix string) string {
	s = strings.TrimRight(s, "\t\r")
	if strings.HasPrefix(s, `"`) {
		if u, err := strconv.Unquote(s); err == nil {
			s = u
		}
	}
	if s == "/dev/null" {
		return ""
	}
	return strings.TrimPrefix(s, prefix)
}

// clip shortens s to at most n bytes, at a character boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
