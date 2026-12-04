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
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-steer/core-agent/v3/pkg/usage"

	"github.com/go-steer/surveyor/internal/review"
	"github.com/go-steer/surveyor/internal/source"
	"github.com/go-steer/surveyor/internal/vertex"
)

// verify-audit tests surveyor's verifier on findings a judge has already
// labelled: it should refute the false alarms and keep the real findings.
// A verifier that keeps everything adds cost and filters nothing.

// AuditItem is one labelled finding and the verifier's verdict on it.
type AuditItem struct {
	Repo     string         `json:"repo"`
	PR       int            `json:"pr"`
	HeadSHA  string         `json:"head_sha,omitempty"`
	Reviewer string         `json:"reviewer"` // who reported it
	Label    string         `json:"label"`    // the judge's: real, nit, false_positive
	Finding  review.Finding `json:"finding"`
	// Deserved is the judge's severity (blocking, non-blocking, nit or
	// none), for a severity audit; Severity is the verifier's.
	Deserved string         `json:"deserved,omitempty"`
	Verdict  string         `json:"verdict"`
	Severity string         `json:"severity,omitempty"`
	Reason   string         `json:"reason"`
	CostUSD  float64        `json:"cost_usd"`
	Error    string         `json:"error,omitempty"`
	// Model and Level are the verifier settings that produced Verdict.
	Model string `json:"model"`
	Level string `json:"level"`
}

func cmdVerifyAudit(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("verify-audit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dirs := fs.String("dirs", "", "comma-separated judged replay directories to draw findings from")
	itemsFile := fs.String("items", "", "instead of --dirs: a JSON file of findings to verify (AuditItem, with head_sha and finding set)")
	work := fs.String("work", "", "with --items: directory for checkouts (one per head)")
	out := fs.String("out", "", "output JSON file (resumable: items already in it are skipped)")
	nReal := fs.Int("real", 40, "real findings to sample (all false alarms are used)")
	nNit := fs.Int("nit", 10, "nits to sample")
	model := fs.String("model", "claude-sonnet-5-5", "verifier model")
	level := fs.String("level", "medium", "verifier thinking level")
	project := fs.String("project", "go-steer-drydock", "GCP project for Vertex AI")
	region := fs.String("region", "global", "Vertex AI region")
	parallel := fs.Int("parallel", 4, "verifiers at once")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if (*dirs == "") == (*itemsFile == "") || *out == "" || (*itemsFile != "" && *work == "") {
		return errors.New("--out and one of --dirs or --items (with --work) are required")
	}
	var items []auditSource
	var err error
	if *itemsFile != "" {
		items, err = auditItems(*itemsFile, *work)
	} else {
		items, err = auditSample(strings.Split(*dirs, ","), *nReal, *nNit)
	}
	if err != nil {
		return err
	}
	var done []AuditItem
	if err := readJSON(*out, &done); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Keep only successful earlier results; failed ones are retried.
	res, err := resumeAudit(done, *model, *level)
	if err != nil {
		return fmt.Errorf("%s: %w", *out, err)
	}
	seen := map[string]bool{}
	for _, d := range res {
		seen[auditKey(d)] = true
	}
	models, err := vertex.Open(*project, *region)
	if err != nil {
		return err
	}
	m, err := models.Model(ctx, *model)
	if err != nil {
		return err
	}
	opt := review.Options{Verifier: m, VerifierLevel: *level, Pricing: models.Pricing, Backends: models.Backends()}
	cache, _ := os.UserCacheDir()
	cache = filepath.Join(cache, "surveyor", "gomod")
	token := githubToken(ctx)

	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, max(1, *parallel))
		prs = map[string]*review.Input{}
	)
	input := func(it auditSource) (*review.Input, error) {
		mu.Lock()
		defer mu.Unlock()
		key := fmt.Sprintf("%s#%d@%s", it.c.Repo, it.c.Number, it.c.HeadSHA)
		if in, ok := prs[key]; ok {
			return in, nil
		}
		src, err := checkout(ctx, it.dir, token, it.c)
		if err != nil {
			return nil, err
		}
		// The diff as of the recorded head, which the checkout is at.
		pr, err := (&source.Client{Token: token}).FetchPRAt(ctx, it.c.Repo, it.c.Number, it.c.HeadSHA)
		if err != nil {
			return nil, err
		}
		in := &review.Input{PR: pr, Workdir: src}
		if ok, err := source.DownloadGoModules(ctx, src, cache); err == nil && ok {
			in.ReadOnlyRoots = []string{cache}
		}
		prs[key] = in
		return in, nil
	}
	todo, before := 0, len(res)
	for _, it := range items {
		if seen[auditKey(it.item)] {
			continue
		}
		todo++
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			item := it.item
			item.Model, item.Level = *model, *level
			// An --items record may hold an earlier run's outcome.
			item.Verdict, item.Reason, item.Severity, item.CostUSD, item.Error = "", "", "", 0, ""
			in, err := input(it)
			if err == nil {
				tracker := usage.NewTracker()
				f := item.Finding
				f.Verdict, f.Reasoning = "", ""
				// Replay from the finder's claim, not an earlier verifier's
				// downgrade, which settle would otherwise keep.
				if f.ClaimedSeverity != "" {
					f.Severity, f.ClaimedSeverity = f.ClaimedSeverity, ""
				}
				f, err = review.Verify(ctx, *in, opt, tracker, f)
				item.Verdict, item.Reason, item.CostUSD = string(f.Verdict), f.Reasoning, tracker.Totals().CostUSD
				item.Severity = string(f.Severity)
			}
			if err != nil {
				item.Error = err.Error()
			}
			mu.Lock()
			res = append(res, item)
			if werr := writeJSON(*out, res); werr != nil {
				_, _ = fmt.Fprintf(stderr, "write: %v\n", werr)
			}
			_, _ = fmt.Fprintf(stderr, "%s %s#%d %s -> %s %s\n", time.Now().Format("15:04:05"), item.Repo, item.PR, item.Label, item.Verdict, item.Error)
			mu.Unlock()
		}()
	}
	_, _ = fmt.Fprintf(stderr, "verify-audit: %d to verify (%d sampled, %d done before)\n", todo, len(items), before)
	wg.Wait()
	// The saves above are best effort; this one decides success, so a
	// resume never silently repeats paid verifications.
	if err := writeJSON(*out, res); err != nil {
		return fmt.Errorf("saving results: %w", err)
	}
	printAudit(stdout, res, *model, *level)
	return ctx.Err()
}

// resumeAudit returns the successful results of an earlier run to keep. A
// run with another verifier model or level is refused: its verdicts would
// be reported as this run's.
func resumeAudit(done []AuditItem, model, level string) ([]AuditItem, error) {
	var keep []AuditItem
	for _, d := range done {
		if d.Model != model || d.Level != level {
			return nil, fmt.Errorf("holds results from verifier %q at %q, not %q at %q; use another --out", d.Model, d.Level, model, level)
		}
		if d.Error == "" {
			keep = append(keep, d)
		}
	}
	return keep, nil
}

type auditSource struct {
	dir  string
	c    Case
	item AuditItem
}

func auditKey(a AuditItem) string {
	return fmt.Sprintf("%s#%d@%s|%s|%s|%d|%s", a.Repo, a.PR, a.HeadSHA, a.Reviewer, a.Finding.File, a.Finding.Line, a.Finding.Summary)
}

// auditItems reads findings to verify from a file. Each head gets its own
// checkout under work, so findings from several heads of one pull request
// can be verified at once.
func auditItems(file, work string) ([]auditSource, error) {
	var items []AuditItem
	if err := readJSON(file, &items); err != nil {
		return nil, err
	}
	var out []auditSource
	for _, it := range items {
		if it.Repo == "" || it.PR == 0 || it.HeadSHA == "" {
			return nil, fmt.Errorf("%s: an item needs repo, pr and head_sha: %+v", file, it)
		}
		c := Case{Repo: it.Repo, Number: it.PR, HeadSHA: it.HeadSHA}
		out = append(out, auditSource{dir: filepath.Join(work, it.HeadSHA), c: c, item: it})
	}
	return out, nil
}

// auditSample collects every judged false alarm and a seeded sample of real
// findings and nits, deduplicated across directories. Findings a verifier
// already refuted are left out: the point is what reaches the verifier.
func auditSample(dirs []string, nReal, nNit int) ([]auditSource, error) {
	by := map[string][]auditSource{}
	seen := map[string]bool{}
	for _, dir := range dirs {
		cases, err := loadCases(dir)
		if err != nil {
			return nil, err
		}
		for _, c := range cases {
			var j Judged
			// A case not judged yet is skipped; a damaged result is an error,
			// not a silent gap in the audit.
			jp := filepath.Join(caseDir(dir, c.Number), "judge.json")
			if err := readJSON(jp, &j); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return nil, fmt.Errorf("%s: %w", jp, err)
			}
			for _, x := range j.Judgements {
				if x.Refuted || x.Label == "" {
					continue
				}
				it := AuditItem{Repo: c.Repo, PR: c.Number, HeadSHA: c.HeadSHA, Reviewer: x.Reviewer, Label: x.Label, Finding: x.Finding}
				k := fmt.Sprintf("%s#%d@%s|%s|%d|%s", it.Repo, it.PR, it.HeadSHA, it.Finding.File, it.Finding.Line, it.Finding.Summary)
				if seen[k] {
					continue
				}
				seen[k] = true
				by[x.Label] = append(by[x.Label], auditSource{dir: dir, c: c, item: it})
			}
		}
	}
	rng := rand.New(rand.NewPCG(7, 7))
	pick := func(xs []auditSource, n int) []auditSource {
		sort.Slice(xs, func(i, j int) bool { return auditKey(xs[i].item) < auditKey(xs[j].item) })
		rng.Shuffle(len(xs), func(i, j int) { xs[i], xs[j] = xs[j], xs[i] })
		if n < len(xs) {
			xs = xs[:n]
		}
		return xs
	}
	out := pick(by["false_positive"], len(by["false_positive"]))
	out = append(out, pick(by["real"], nReal)...)
	out = append(out, pick(by["nit"], nNit)...)
	return out, nil
}

func printAudit(w io.Writer, items []AuditItem, model, level string) {
	type row struct{ n, refuted, plausible, confirmed, failed int }
	rows := map[string]*row{}
	cost := 0.0
	for _, it := range items {
		r := rows[it.Label]
		if r == nil {
			r = &row{}
			rows[it.Label] = r
		}
		r.n++
		cost += it.CostUSD
		switch {
		case it.Error != "":
			r.failed++
		case it.Verdict == string(review.VerdictRefuted):
			r.refuted++
		case it.Verdict == string(review.VerdictPlausible):
			r.plausible++
		default:
			r.confirmed++
		}
	}
	_, _ = fmt.Fprintf(w, "Verifier %s at %s on judged findings ($%.2f):\n\n| judge's label | findings | refuted | plausible | confirmed | failed |\n|---|---|---|---|---|---|\n", model, level, cost)
	for _, l := range []string{"false_positive", "minor", "nit", "real"} {
		if r := rows[l]; r != nil {
			_, _ = fmt.Fprintf(w, "| %s | %d | %d (%s) | %d | %d | %d |\n", l, r.n, r.refuted, pct(r.refuted, r.n), r.plausible, r.confirmed, r.failed)
		}
	}
	printSeverityAudit(w, items)
}

// printSeverityAudit tabulates the verifier's severity against the
// judge's, for items that carry one.
func printSeverityAudit(w io.Writer, items []AuditItem) {
	cols := []string{"refuted", "important", "should_fix", "nit", "pre_existing"}
	rows := map[string]map[string]int{}
	for _, it := range items {
		if it.Deserved == "" || it.Error != "" {
			continue
		}
		col := it.Severity
		if it.Verdict == string(review.VerdictRefuted) {
			col = "refuted"
		}
		if rows[it.Deserved] == nil {
			rows[it.Deserved] = map[string]int{}
		}
		rows[it.Deserved][col]++
	}
	if len(rows) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "\nSeverity after verification, by the judge's severity:\n\n| judge | %s |\n|---|%s\n", strings.Join(cols, " | "), strings.Repeat("---|", len(cols)))
	for _, d := range []string{"blocking", "non-blocking", "nit", "none"} {
		r := rows[d]
		if r == nil {
			continue
		}
		cells := make([]string, len(cols))
		for i, c := range cols {
			cells[i] = fmt.Sprint(r[c])
		}
		_, _ = fmt.Fprintf(w, "| %s | %s |\n", d, strings.Join(cells, " | "))
	}
}
