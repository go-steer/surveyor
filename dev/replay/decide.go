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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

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
	// Runs are the reviewer runs that reported it ("reviewer@ran_at", the
	// same in every set a run was copied into; "dir|reviewer" when its
	// result file is missing).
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
	// Inputs fingerprints what was scored (see decideInputs); resume
	// rescores a case whose findings or labels have changed since.
	Inputs string `json:"inputs,omitempty"`
	Error  string `json:"error,omitempty"`

	dir  string
	kase Case
}

func cmdDecideAudit(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("decide-audit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dirs := fs.String("dirs", "", "comma-separated judged replay directories")
	out := fs.String("out", "", "output JSON file (resumable: cases already scored from the same findings are skipped)")
	model := fs.String("model", "gemini-decision-2", "decision model")
	project := fs.String("project", "go-steer-drydock", "GCP project for Vertex AI")
	location := fs.String("location", "global", "Vertex AI location (global, us or eu)")
	parallel := fs.Int("parallel", 4, "cases at once")
	budget := fs.Int("budget", decide.DefaultBudget, "input token budget per request; larger diffs drop files")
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
	results, slot, todo := decideTodo(done, cases, *model)
	client := &decide.Client{Project: *project, Location: *location, Model: *model}
	gh := &source.Client{Token: githubToken(ctx)}
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, max(1, *parallel))
	)
	for _, c := range todo {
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

// decideTodo returns the cases still to score and where results go.
// Every entry in done is kept (other models', other cases', failed ones);
// slot maps a case to this model's entry, which a new result replaces. A
// case is skipped only if this model scored it without error from the
// same findings and labels.
func decideTodo(done, cases []DecideCase, model string) (results []DecideCase, slot map[string]int, todo []DecideCase) {
	have := map[string]string{}
	slot = map[string]int{}
	results = append([]DecideCase(nil), done...)
	for i, d := range results {
		if d.Model == model {
			slot[decideKey(d)] = i
			if d.Error == "" {
				have[decideKey(d)] = d.Inputs
			}
		}
	}
	for _, c := range cases {
		c.Inputs = decideInputs(c)
		if in, ok := have[decideKey(c)]; ok && in == c.Inputs {
			continue
		}
		todo = append(todo, c)
	}
	return results, slot, todo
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

// decideInputs fingerprints a case's scoring inputs: every finding as
// the reviewer wrote it and as judged, plus the case's known-bug and
// real-defect counts. It leaves out the model's scores and Group (which
// neither the model nor the report reads), drops the directory from
// fallback run IDs and sorts runs and findings, so neither the spelling
// nor the order of --dirs changes it.
func decideInputs(c DecideCase) string {
	type in struct {
		DecideFinding
		Finding review.Finding `json:"finding"`
	}
	fs := make([]string, len(c.Findings))
	for i, f := range c.Findings {
		f.PReal, f.PNit, f.PFalse, f.PBlock, f.Group = 0, 0, 0, 0, ""
		f.Runs = append([]string(nil), f.Runs...)
		for j, r := range f.Runs {
			if k := strings.LastIndex(r, "|"); k >= 0 {
				f.Runs[j] = r[k:] // "dir|reviewer" → "|reviewer"
			}
		}
		sort.Strings(f.Runs)
		fs[i] = string(mustJSON(in{f, f.finding}))
	}
	sort.Strings(fs)
	h := sha256.Sum256(mustJSON(struct {
		Findings    []string
		KnownBugs   int
		RealDefects int
	}{fs, c.KnownBugs, c.RealDefects}))
	return hex.EncodeToString(h[:12])
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // plain data; cannot fail
	}
	return b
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
				run := runID(dir, c.Number, x.Reviewer)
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

// runID names a reviewer run by its reviewer and when it ran, read from
// its result file, so one run judged in two sets counts once.
func runID(dir string, number int, reviewer string) string {
	var r Run
	if err := readJSON(filepath.Join(caseDir(dir, number), reviewer+".json"), &r); err == nil && !r.RanAt.IsZero() {
		return reviewer + "@" + r.RanAt.UTC().Format(time.RFC3339Nano)
	}
	return dir + "|" + reviewer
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
	header := decide.Header(c.Repo, c.PR, pr.Title, pr.Body)

	// Routing: the diff alone, as a router sees it before any review.
	resp, cut, err := client.AskAboutChange(ctx, header, pr.Diff, nil, "", map[string]decide.Question{
		"risk": decide.Score("How likely is it that this change introduces a defect a careful reviewer should catch before merge? Judge the change itself.", riskLevels),
		"deep": decide.Yes("Does this change need a deep review by the strongest reviewer: subtle concurrency, state, security, data-loss or cross-component behaviour where a defect would be easy to miss?",
			"needs a deep review", "an ordinary review is enough"),
		"bug": decide.Yes("Will a later change have to fix a defect that this change introduces?", "", ""),
	}, budget)
	if err != nil {
		return fmt.Errorf("routing: %w", err)
	}
	c.InputTokens += resp.InputTokens
	c.Truncated = c.Truncated || cut
	c.Risk, c.RiskProbs = resp.Answers["risk"].Score, resp.Answers["risk"].Probabilities
	c.PDeep, c.PBug = resp.Answers["deep"].Yes, resp.Answers["bug"].Yes

	fs := make([]review.Finding, len(c.Findings))
	for i, f := range c.Findings {
		fs[i] = f.finding
	}
	scores, tokens, cut, err := client.ScoreFindings(ctx, header, pr.Diff, fs, budget)
	c.InputTokens += tokens
	c.Truncated = c.Truncated || cut
	if err != nil {
		return err
	}
	for i, sc := range scores {
		c.Findings[i].PReal, c.Findings[i].PNit, c.Findings[i].PFalse, c.Findings[i].PBlock = sc.PReal, sc.PNit, sc.PFalse, sc.PBlock
	}
	return nil
}
