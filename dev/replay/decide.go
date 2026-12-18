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
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/go-steer/surveyor/internal/decide"
	"github.com/go-steer/surveyor/internal/review"
	"github.com/go-steer/surveyor/internal/source"
)

// decide-audit asks a decision model (calibrated probabilities, no text)
// about judged cases, and measures how well its answers match the judge:
//   - per finding: real, nit or false alarm, and whether it should block
//     the merge, from the diff and the finding;
//   - per pull request, from the diff alone (as a router would see it):
//     a risk score, whether it needs the deep lane, and whether a later
//     change will have to fix a bug it introduces.
//
// The baselines are what surveyor has without the model: the finder's
// severity and the verifier's verdict for findings, the change's size for
// routing.

// DecideFinding is one judged finding and the model's answers about it.
type DecideFinding struct {
	// Runs are the reviewer runs that reported it ("dir|reviewer").
	Runs     []string `json:"runs"`
	Label    string   `json:"label"`
	KnownBug int      `json:"known_bug"`
	Group    string   `json:"group"`
	// Severity is the finder's; Verified is the severity after
	// verification and rule caps, when they changed it.
	Severity string `json:"severity"`
	Verified string `json:"verified,omitempty"`
	Verdict  string `json:"verdict,omitempty"`
	Refuted  bool   `json:"refuted,omitempty"`

	PReal  float64 `json:"p_real"`
	PNit   float64 `json:"p_nit"`
	PFalse float64 `json:"p_false"`
	PBlock float64 `json:"p_block"`

	finding review.Finding
}

// DecideCase is one pull request.
type DecideCase struct {
	Repo      string `json:"repo"`
	PR        int    `json:"pr"`
	HeadSHA   string `json:"head_sha"`
	Title     string `json:"title"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	KnownBugs int    `json:"known_bugs"`
	// RealDefects is the most distinct real defects any one judge found.
	RealDefects int             `json:"real_defects"`
	Findings    []DecideFinding `json:"findings"`

	Risk      float64            `json:"risk"`
	RiskProbs map[string]float64 `json:"risk_probs,omitempty"`
	PDeep     float64            `json:"p_deep"`
	PBug      float64            `json:"p_bug"`

	InputTokens int    `json:"input_tokens"`
	Truncated   bool   `json:"truncated,omitempty"`
	Model       string `json:"model"`
	Error       string `json:"error,omitempty"`

	dir  string
	kase Case
}

// tooManyTokens matches the service's error for an input over the limit.
var tooManyTokens = regexp.MustCompile(`exceeds the maximum number of tokens allowed .*input token count: (\d+)`)

// Price of the decision model per input token (output is free).
const decidePerToken = 0.10 / 1e6

func cmdDecideAudit(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("decide-audit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dirs := fs.String("dirs", "", "comma-separated judged replay directories")
	out := fs.String("out", "", "output JSON file (resumable: cases already in it are skipped)")
	model := fs.String("model", "gemini-decision-2", "decision model")
	project := fs.String("project", "go-steer-drydock", "GCP project for Vertex AI")
	location := fs.String("location", "global", "Vertex AI location (global, us or eu)")
	parallel := fs.Int("parallel", 4, "cases at once")
	budget := fs.Int("budget", 230000, "input token budget per request; larger diffs drop files")
	only := fs.String("only", "", "comma-separated PR numbers to limit to")
	reportOnly := fs.Bool("report", false, "only print the report from --out")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" || (*dirs == "" && !*reportOnly) {
		return errors.New("--out and --dirs are required (--report needs only --out)")
	}
	var done []DecideCase
	if err := readJSON(*out, &done); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if *reportOnly {
		printDecide(stdout, ofModel(done, *model))
		return nil
	}
	cases, err := decideCases(strings.Split(*dirs, ","))
	if err != nil {
		return err
	}
	if *only != "" {
		want := map[int]bool{}
		for _, s := range strings.Split(*only, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(s))
			if err != nil {
				return fmt.Errorf("--only: %w", err)
			}
			want[n] = true
		}
		var keep []DecideCase
		for _, c := range cases {
			if want[c.PR] {
				keep = append(keep, c)
			}
		}
		cases = keep
	}
	// Every entry in --out is kept (other models', other cases', failed
	// ones); a new result replaces only this model's entry for its case.
	have := map[string]bool{}
	slot := map[string]int{}
	results := append([]DecideCase(nil), done...)
	for i, d := range results {
		if d.Model == *model {
			slot[decideKey(d)] = i
			have[decideKey(d)] = d.Error == ""
		}
	}
	client := &decide.Client{Project: *project, Location: *location, Model: *model}
	gh := &source.Client{Token: githubToken(ctx)}
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, max(1, *parallel))
	)
	for _, c := range cases {
		if have[decideKey(c)] {
			continue
		}
		wg.Add(1)
		go func(c DecideCase) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			c.Model = *model
			if err := decideCase(ctx, client, gh, &c, *budget); err != nil {
				c.Error = err.Error()
			}
			mu.Lock()
			defer mu.Unlock()
			if i, ok := slot[decideKey(c)]; ok {
				results[i] = c
			} else {
				slot[decideKey(c)] = len(results)
				results = append(results, c)
			}
			if err := writeJSON(*out, results); err != nil {
				_, _ = fmt.Fprintf(stderr, "write %s: %v\n", *out, err)
			}
			status := "ok"
			if c.Error != "" {
				status = "error: " + c.Error
			}
			_, _ = fmt.Fprintf(stderr, "%s#%d: %d findings, %d tokens, %s\n", c.Repo, c.PR, len(c.Findings), c.InputTokens, status)
		}(c)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	printDecide(stdout, ofModel(results, *model))
	return nil
}

func ofModel(cs []DecideCase, model string) []DecideCase {
	var out []DecideCase
	for _, c := range cs {
		if c.Model == model {
			out = append(out, c)
		}
	}
	return out
}

func decideKey(c DecideCase) string { return fmt.Sprintf("%s#%06d@%s", c.Repo, c.PR, c.HeadSHA) }

// decideCases merges the judged findings of every directory by pull
// request and head, the same whatever the directories' order. A finding
// reported or judged more than once (the same run judged in two sets)
// keeps the verification of the run that posted it furthest, counts as a
// known bug if any judge matched one, and is "disputed" when judges gave
// it different labels.
func decideCases(dirs []string) ([]DecideCase, error) {
	by := map[string]*DecideCase{}
	var order []string
	for _, dir := range dirs {
		dir = strings.TrimSpace(dir)
		cases, err := loadCases(dir)
		if err != nil {
			return nil, err
		}
		for _, c := range cases {
			var j Judged
			jp := filepath.Join(caseDir(dir, c.Number), "judge.json")
			if err := readJSON(jp, &j); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return nil, fmt.Errorf("%s: %w", jp, err)
			}
			k := fmt.Sprintf("%s#%d@%s", c.Repo, c.Number, c.HeadSHA)
			dc := by[k]
			if dc == nil {
				dc = &DecideCase{Repo: c.Repo, PR: c.Number, HeadSHA: c.HeadSHA, Title: c.Title,
					Additions: c.Additions, Deletions: c.Deletions, dir: dir, kase: c}
				by[k] = dc
				order = append(order, k)
			}
			dc.KnownBugs = max(dc.KnownBugs, len(j.KnownBugs))
			idx := map[string]int{}
			for i, f := range dc.Findings {
				idx[findingKey(f.finding)] = i
			}
			real := map[string]bool{}
			for _, x := range j.Judgements {
				if x.Label == "" {
					continue
				}
				if x.Label == "real" {
					real[x.Group] = true
				}
				run := dir + "|" + x.Reviewer
				df := newDecideFinding(x, dir, run)
				fk := findingKey(x.Finding)
				i, ok := idx[fk]
				if !ok {
					idx[fk] = len(dc.Findings)
					dc.Findings = append(dc.Findings, df)
					continue
				}
				dc.Findings[i] = mergeFinding(dc.Findings[i], df, run)
			}
			dc.RealDefects = max(dc.RealDefects, len(real))
		}
	}
	out := make([]DecideCase, 0, len(order))
	for _, k := range order {
		out = append(out, *by[k])
	}
	return out, nil
}

// newDecideFinding is one judgement of a finding. The model sees what the
// finder claimed, as a filter before verification would.
func newDecideFinding(x Judgement, dir, run string) DecideFinding {
	f := x.Finding
	df := DecideFinding{
		Runs: []string{run}, Label: x.Label, KnownBug: x.KnownBug, Group: dir + "|" + x.Group,
		Severity: string(f.Severity), Verdict: string(f.Verdict), Refuted: x.Refuted,
	}
	if f.ClaimedSeverity != "" {
		df.Severity, df.Verified = string(f.ClaimedSeverity), string(f.Severity)
		f.Severity, f.ClaimedSeverity = f.ClaimedSeverity, ""
	}
	df.finding = f
	return df
}

// mergeFinding folds another judgement of the same finding into a, so the
// result doesn't depend on which came first.
func mergeFinding(a, b DecideFinding, run string) DecideFinding {
	runs := a.Runs
	if !contains(runs, run) {
		runs = append(runs, run)
	}
	label, known, group := a.Label, a.KnownBug, a.Group
	if b.Label != a.Label {
		label = "disputed"
	}
	if b.KnownBug >= 0 && (known < 0 || b.KnownBug < known) {
		known = b.KnownBug
	}
	if b.Group < group {
		group = b.Group
	}
	if postedFurther(b, a) {
		a = b
	}
	a.Runs, a.Label, a.KnownBug, a.Group = runs, label, known, group
	return a
}

// postedFurther orders judgements of one finding by how far the run
// posted it: severity after verification, then the finder's claim, then
// the verdict, then the text (so equal ones still order the same way).
func postedFurther(a, b DecideFinding) bool {
	ka := [3]float64{verifiedRank(a), sevRank(a), verdictRank(a)}
	kb := [3]float64{verifiedRank(b), sevRank(b), verdictRank(b)}
	if ka != kb {
		for i := range ka {
			if ka[i] != kb[i] {
				return ka[i] > kb[i]
			}
		}
	}
	return a.finding.FailureScenario+a.finding.Category < b.finding.FailureScenario+b.finding.Category
}

func findingKey(f review.Finding) string {
	return fmt.Sprintf("%s|%d|%s", f.File, f.Line, strings.TrimSpace(f.Summary))
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// The judge's definitions (judge.go), so the model answers the question
// the labels answer.
var labelOptions = map[string]string{
	"real":           "The failure the finding describes can actually happen in this code, and it matters: wrong behaviour, a crash, a race, a security hole, lost data, a broken contract, or a violation of a rule the repository states for itself. Also real when it names a genuine defect but gets a detail of the scenario slightly wrong.",
	"nit":            "True, but minor: style, naming, wording, a missing comment, a test that could be tighter, a theoretical edge case with no realistic trigger. A careful maintainer would not hold the merge for it.",
	"false_positive": "The failure cannot happen as described (the code already handles it, the premise about the code is wrong, the API behaves differently), or the finding misreads the change.",
}

var riskLevels = []string{
	"Trivial: documentation, comments, formatting, renames, or a change to tests only.",
	"Low: a small, local change whose behaviour is obvious from the diff.",
	"Moderate: an ordinary feature or fix with some logic a reviewer should read.",
	"Elevated: non-trivial logic, error handling or API changes where a bug is plausible.",
	"High: concurrency, state machines, security, persistence, or behaviour other components rely on.",
	"Very high: a broad or subtle change where a defect is likely and easy to miss.",
}

// decideCase asks both sets of questions for one case.
func decideCase(ctx context.Context, client *decide.Client, gh *source.Client, c *DecideCase, budget int) error {
	pr, err := gh.FetchPRAt(ctx, c.Repo, c.PR, c.HeadSHA)
	if err != nil {
		return err
	}
	head := fmt.Sprintf("Pull request %s#%d: %s\n\n%s\n\n", c.Repo, c.PR, pr.Title, clip(pr.Body, 4000))

	// ask sends head, the diff cut to fit and tail. Tokens per byte vary
	// with the diff, so when the service counts more tokens than allowed,
	// the diff is cut again in proportion.
	ask := func(files map[string]bool, tail string, qs map[string]decide.Question) (*decide.Response, error) {
		limit := budget*3 - len(head) - len(tail)
		for try := 0; ; try++ {
			diff, cut := fitDiff(pr.Diff, files, limit)
			resp, err := client.Decide(ctx, head+"The change (unified diff):\n\n"+diff+tail, qs)
			if m := tooManyTokens.FindStringSubmatch(fmt.Sprint(err)); m != nil && try < 2 {
				got, _ := strconv.Atoi(m[1])
				limit = int(float64(limit) * float64(budget) / float64(max(got, 1)) * 0.9)
				continue
			}
			c.Truncated = c.Truncated || cut
			return resp, err
		}
	}

	// Routing: the diff alone, as a router sees it before any review.
	resp, err := ask(nil, "", map[string]decide.Question{
		"risk": decide.Score("How likely is it that this change introduces a defect a careful reviewer should catch before merge? Judge the change itself.", riskLevels),
		"deep": decide.Yes("Does this change need a deep review by the strongest reviewer: subtle concurrency, state, security, data-loss or cross-component behaviour where a defect would be easy to miss?",
			"needs a deep review", "an ordinary review is enough"),
		"bug": decide.Yes("Will a later change have to fix a defect that this change introduces?", "", ""),
	})
	if err != nil {
		return fmt.Errorf("routing: %w", err)
	}
	c.InputTokens += resp.InputTokens
	c.Risk, c.RiskProbs = resp.Answers["risk"].Score, resp.Answers["risk"].Probabilities
	c.PDeep, c.PBug = resp.Answers["deep"].Yes, resp.Answers["bug"].Yes

	// Findings, in chunks under the question limit.
	const perRequest = decide.MaxQuestions/2 - 10
	for start := 0; start < len(c.Findings); start += perRequest {
		end := min(start+perRequest, len(c.Findings))
		var list strings.Builder
		files := map[string]bool{}
		qs := map[string]decide.Question{}
		for i := start; i < end; i++ {
			f := c.Findings[i].finding
			files[f.File] = true
			id := fmt.Sprintf("F%d", i+1)
			fmt.Fprintf(&list, "[%s] %s:%d (%s; the reviewer called it %s)\n%s\nFailure scenario: %s\n\n",
				id, f.File, f.Line, f.Category, f.Severity, strings.TrimSpace(f.Summary), strings.TrimSpace(f.FailureScenario))
			qs[fmt.Sprintf("f%d_label", i+1)] = decide.Choice(
				fmt.Sprintf("Judge review finding [%s] from the list in the input against the change: does the failure it describes happen, and does it matter?", id), labelOptions)
			qs[fmt.Sprintf("f%d_block", i+1)] = decide.Yes(
				fmt.Sprintf("Should finding [%s] block the merge until it is fixed? A careful maintainer holds a merge for a defect that can realistically cause wrong behaviour, a crash, lost data, a security hole or a broken contract; not for style, wording, tighter tests or theoretical edge cases.", id),
				"block the merge", "don't block")
		}
		tail := "\nFindings that automated reviewers reported on this change:\n\n" + list.String()
		resp, err := ask(files, tail, qs)
		if err != nil {
			return fmt.Errorf("findings %d-%d: %w", start+1, end, err)
		}
		c.InputTokens += resp.InputTokens
		for i := start; i < end; i++ {
			l := resp.Answers[fmt.Sprintf("f%d_label", i+1)]
			c.Findings[i].PReal, c.Findings[i].PNit, c.Findings[i].PFalse = l.Probabilities["real"], l.Probabilities["nit"], l.Probabilities["false_positive"]
			c.Findings[i].PBlock = resp.Answers[fmt.Sprintf("f%d_block", i+1)].Yes
		}
	}
	return nil
}

// fitDiff keeps a unified diff under limit bytes by dropping whole files:
// files the findings name are kept first, then the smallest. A dropped
// file leaves a one-line note.
func fitDiff(diff string, keep map[string]bool, limit int) (string, bool) {
	if len(diff) <= limit {
		return diff, false
	}
	parts := strings.SplitAfter(diff, "\ndiff --git ")
	type file struct {
		text, name string
		i          int
	}
	var fs []file
	for i, p := range parts {
		if i > 0 {
			p = "diff --git " + p
		}
		p = strings.TrimSuffix(p, "diff --git ")
		name := ""
		if first, _, _ := strings.Cut(p, "\n"); strings.HasPrefix(first, "diff --git a/") {
			name, _, _ = strings.Cut(strings.TrimPrefix(first, "diff --git a/"), " b/")
		}
		fs = append(fs, file{p, name, i})
	}
	sorted := append([]file(nil), fs...)
	sort.SliceStable(sorted, func(a, b int) bool {
		ka, kb := keep[sorted[a].name], keep[sorted[b].name]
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
