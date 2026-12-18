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
	"fmt"
	"io"
	"math"
	"sort"

	"github.com/go-steer/surveyor/internal/decide"
)

// printDecide reports how well the decision model's answers separate what
// the judge separated, next to the baselines surveyor already has.
func printDecide(w io.Writer, cases []DecideCase) {
	var ok []DecideCase
	failed, tokens, truncated, findings := 0, 0, 0, 0
	for _, c := range cases {
		if c.Error != "" {
			failed++
			continue
		}
		ok = append(ok, c)
		tokens += c.InputTokens
		findings += len(c.Findings)
		if c.Truncated {
			truncated++
		}
	}
	p := func(f string, a ...any) { _, _ = fmt.Fprintf(w, f, a...) }
	p("Decision model on %d judged cases (%d failed, %d with a diff cut to fit), %d findings; %d input tokens, $%.2f.\n\n",
		len(ok), failed, truncated, findings, tokens, float64(tokens)*decide.PricePerInputToken)

	// Real versus nit: the pre-filter question.
	var all []DecideFinding
	for _, c := range ok {
		all = append(all, c.Findings...)
	}
	is := func(l string) func(DecideFinding) bool { return func(f DecideFinding) bool { return f.Label == l } }
	realOrNit := filterF(all, func(f DecideFinding) bool { return f.Label == "real" || f.Label == "nit" })
	p("## Real or nit\n\nAUROC (0.5 is chance, 1 is perfect) for telling the judge's real findings from its nits:\n\n")
	p("| scorer | findings | AUROC |\n|---|---|---|\n")
	p("| model P(real) | %d | %.3f |\n", len(realOrNit), aurocF(realOrNit, is("real"), func(f DecideFinding) float64 { return f.PReal }))
	p("| model P(block) | %d | %.3f |\n", len(realOrNit), aurocF(realOrNit, is("real"), func(f DecideFinding) float64 { return f.PBlock }))
	p("| finder's severity | %d | %.3f |\n", len(realOrNit), aurocF(realOrNit, is("real"), sevRank))
	p("| severity after verification | %d | %.3f |\n", len(realOrNit), aurocF(realOrNit, is("real"), verifiedRank))
	verdicted := filterF(realOrNit, func(f DecideFinding) bool { return f.Verdict != "" })
	p("| verifier's verdict | %d | %.3f |\n", len(verdicted), aurocF(verdicted, is("real"), verdictRank))
	p("| model P(real), same findings | %d | %.3f |\n\n", len(verdicted), aurocF(verdicted, is("real"), func(f DecideFinding) float64 { return f.PReal }))

	p("Demoting findings below a P(real) threshold (what a pre-filter would do):\n\n")
	p("| P(real) below | nits demoted | real demoted | false alarms demoted | known-bug findings demoted | known-bug catches lost |\n|---|---|---|---|---|---|\n")
	for _, t := range []float64{0.1, 0.2, 0.3, 0.4, 0.5, 0.6} {
		below := func(f DecideFinding) bool { return f.PReal < t }
		p("| %.1f | %s | %s | %s | %s | %s |\n", t,
			share(all, is("nit"), below), share(all, is("real"), below), share(all, is("false_positive"), below),
			share(all, func(f DecideFinding) bool { return f.KnownBug >= 0 }, below),
			catchesLost(ok, below))
	}

	p("\n## Should it block\n\nAUROC of P(block) for findings of a known bug (a defect a later change had to fix) against other real findings, and against everything else:\n\n")
	known := func(f DecideFinding) bool { return f.KnownBug >= 0 }
	realOnly := filterF(all, is("real"))
	p("| scorer | known bug vs other real | known bug vs all |\n|---|---|---|\n")
	for _, s := range []struct {
		name  string
		score func(DecideFinding) float64
	}{
		{"model P(block)", func(f DecideFinding) float64 { return f.PBlock }},
		{"model P(real)", func(f DecideFinding) float64 { return f.PReal }},
		{"finder's severity", sevRank},
		{"severity after verification", verifiedRank},
	} {
		p("| %s | %.3f | %.3f |\n", s.name, aurocF(realOnly, known, s.score), aurocF(all, known, s.score))
	}

	p("\n## False alarms\n\nAUROC of P(false alarm) for the judge's false alarms against everything else: %.3f (%d false alarms); the verifier's verdict, reversed: %.3f.\n",
		aurocF(all, is("false_positive"), func(f DecideFinding) float64 { return f.PFalse }),
		len(filterF(all, is("false_positive"))),
		aurocF(filterF(all, func(f DecideFinding) bool { return f.Verdict != "" }), is("false_positive"), func(f DecideFinding) float64 { return -verdictRank(f) }))

	// Routing.
	p("\n## Routing (from the diff alone)\n\nPer pull request: AUROC for the ones that introduced a known bug, and Spearman correlation with the real defects judges found:\n\n")
	p("| scorer | known-bug PRs | AUROC | Spearman vs real defects |\n|---|---|---|---|\n")
	nb := 0
	for _, c := range ok {
		if c.KnownBugs > 0 {
			nb++
		}
	}
	for _, s := range []struct {
		name  string
		score func(DecideCase) float64
	}{
		{"model risk score", func(c DecideCase) float64 { return c.Risk }},
		{"model P(needs deep)", func(c DecideCase) float64 { return c.PDeep }},
		{"model P(later fix)", func(c DecideCase) float64 { return c.PBug }},
		{"lines changed", func(c DecideCase) float64 { return float64(c.Additions + c.Deletions) }},
	} {
		var pos, neg, xs, ys []float64
		for _, c := range ok {
			v := s.score(c)
			if c.KnownBugs > 0 {
				pos = append(pos, v)
			} else {
				neg = append(neg, v)
			}
			xs, ys = append(xs, v), append(ys, float64(c.RealDefects))
		}
		p("| %s | %d of %d | %.3f | %.3f |\n", s.name, nb, len(ok), auroc(pos, neg), spearman(xs, ys))
	}
	p("\nSending the lowest-scoring PRs to the light lane: known-bug PRs among them.\n\n| share sent light | by risk score | by P(needs deep) | by lines changed |\n|---|---|---|---|\n")
	for _, frac := range []float64{0.2, 0.3, 0.4} {
		p("| %.0f%% | %s | %s | %s |\n", frac*100,
			lowest(ok, frac, func(c DecideCase) float64 { return c.Risk }),
			lowest(ok, frac, func(c DecideCase) float64 { return c.PDeep }),
			lowest(ok, frac, func(c DecideCase) float64 { return float64(c.Additions + c.Deletions) }))
	}
}

func filterF(fs []DecideFinding, keep func(DecideFinding) bool) []DecideFinding {
	var out []DecideFinding
	for _, f := range fs {
		if keep(f) {
			out = append(out, f)
		}
	}
	return out
}

func aurocF(fs []DecideFinding, pos func(DecideFinding) bool, score func(DecideFinding) float64) float64 {
	var p, n []float64
	for _, f := range fs {
		if pos(f) {
			p = append(p, score(f))
		} else {
			n = append(n, score(f))
		}
	}
	return auroc(p, n)
}

// share is "k of n (x%)": of the findings in, how many demote picks.
func share(fs []DecideFinding, in, demote func(DecideFinding) bool) string {
	k, n := 0, 0
	for _, f := range fs {
		if !in(f) {
			continue
		}
		n++
		if demote(f) {
			k++
		}
	}
	if n == 0 {
		return "-"
	}
	return fmt.Sprintf("%d of %d (%.0f%%)", k, n, 100*float64(k)/float64(n))
}

// catchesLost counts reviewer runs that caught a known bug and would lose
// it: every finding of theirs about that bug is demoted.
func catchesLost(cases []DecideCase, demote func(DecideFinding) bool) string {
	type catch struct {
		pr   int
		run  string
		bug  int
		head string
	}
	kept := map[catch]bool{}
	for _, c := range cases {
		for _, f := range c.Findings {
			if f.KnownBug < 0 {
				continue
			}
			for _, r := range f.Runs {
				k := catch{c.PR, r, f.KnownBug, c.HeadSHA}
				kept[k] = kept[k] || !demote(f)
			}
		}
	}
	lost := 0
	for _, v := range kept {
		if !v {
			lost++
		}
	}
	return fmt.Sprintf("%d of %d", lost, len(kept))
}

// lowest is how many known-bug PRs fall in the lowest-scoring share frac.
func lowest(cases []DecideCase, frac float64, score func(DecideCase) float64) string {
	cs := append([]DecideCase(nil), cases...)
	sort.SliceStable(cs, func(i, j int) bool { return score(cs[i]) < score(cs[j]) })
	n := int(math.Round(frac * float64(len(cs))))
	k := 0
	for _, c := range cs[:n] {
		if c.KnownBugs > 0 {
			k++
		}
	}
	return fmt.Sprintf("%d of %d", k, n)
}

// verifiedRank is the severity verification left: below every severity
// for a finding it refuted (which isn't posted at all).
func verifiedRank(f DecideFinding) float64 {
	if f.Refuted || f.Verdict == "refuted" {
		return -1
	}
	if f.Verified != "" {
		f.Severity = f.Verified
	}
	return sevRank(f)
}

func sevRank(f DecideFinding) float64 {
	switch f.Severity {
	case "important":
		return 3
	case "should_fix":
		return 2
	case "pre_existing":
		return 1
	}
	return 0
}

func verdictRank(f DecideFinding) float64 {
	switch f.Verdict {
	case "confirmed":
		return 2
	case "plausible":
		return 1
	}
	return 0
}

// auroc is the probability that a random positive scores above a random
// negative (ties count half); NaN when either side is empty.
func auroc(pos, neg []float64) float64 {
	if len(pos) == 0 || len(neg) == 0 {
		return math.NaN()
	}
	r := ranks(append(append([]float64(nil), pos...), neg...))
	sum := 0.0
	for i := range pos {
		sum += r[i]
	}
	np, nn := float64(len(pos)), float64(len(neg))
	return (sum - np*(np+1)/2) / (np * nn)
}

// ranks gives 1-based ranks, ties getting their average rank.
func ranks(xs []float64) []float64 {
	idx := make([]int, len(xs))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return xs[idx[a]] < xs[idx[b]] })
	r := make([]float64, len(xs))
	for i := 0; i < len(idx); {
		j := i
		for j+1 < len(idx) && xs[idx[j+1]] == xs[idx[i]] {
			j++
		}
		avg := float64(i+j)/2 + 1
		for k := i; k <= j; k++ {
			r[idx[k]] = avg
		}
		i = j + 1
	}
	return r
}

// spearman is the rank correlation of xs and ys; NaN when undefined.
func spearman(xs, ys []float64) float64 {
	if len(xs) < 2 {
		return math.NaN()
	}
	rx, ry := ranks(xs), ranks(ys)
	mean := (float64(len(xs)) + 1) / 2
	var sxy, sxx, syy float64
	for i := range rx {
		dx, dy := rx[i]-mean, ry[i]-mean
		sxy += dx * dy
		sxx += dx * dx
		syy += dy * dy
	}
	if sxx == 0 || syy == 0 {
		return math.NaN()
	}
	return sxy / math.Sqrt(sxx*syy)
}
