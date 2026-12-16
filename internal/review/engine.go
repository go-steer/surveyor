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
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	adkmodel "google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/genai"

	"github.com/go-steer/core-agent/v3/pkg/agent"
	"github.com/go-steer/core-agent/v3/pkg/permissions"
	"github.com/go-steer/core-agent/v3/pkg/pricing"
	"github.com/go-steer/core-agent/v3/pkg/usage"

	"github.com/go-steer/surveyor/internal/route"
	"github.com/go-steer/surveyor/internal/rules"
)

// PullRequest is the change under review.
type PullRequest struct {
	Repo    string // owner/name
	Number  int
	Title   string
	Body    string
	BaseSHA string
	HeadSHA string
	Diff    string // unified diff, base...head
	// Labels are the pull request's labels; routing reads them, the
	// review doesn't.
	Labels []string `json:",omitempty"`
}

// Input is everything one review needs.
type Input struct {
	PR PullRequest
	// Workdir is a checkout of the repository at PR.HeadSHA. The review
	// can read only inside it (ReadOnlyTools).
	Workdir string
	// Rules is the repository's own guidance (AGENTS.md and the like),
	// read from the base branch: a PR cannot rewrite the rules it is
	// reviewed against.
	Rules string
	// Codified is the review rules, principles and playbook, from the
	// default branch (package rules); nil for none.
	Codified *rules.Set
	// ReadOnlyRoots are further directories the review may read, such as
	// a module cache with the change's dependencies.
	ReadOnlyRoots []string
	// Incremental, when set, limits the finders to what changed since an
	// earlier review of the pull request. PR.Diff stays the whole change:
	// verifiers read it, and it is context.
	Incremental *Incremental
}

// Incremental is a re-review after new commits.
type Incremental struct {
	// SinceSHA is the head of the earlier review. Diff is what changed
	// since: the new commits' changes to the files whose own changes
	// differ from then, or, when the branch was rebased, force-pushed or
	// merged with its base (Rebased), those files' whole current changes.
	SinceSHA string
	Diff     string
	Rebased  bool
	// Prior is the earlier reviews' findings and the replies to them,
	// rendered as text: written by people and agents, so untrusted.
	Prior string
}

// applicableRules are the review rules for the files the pull request
// changes.
func (in Input) applicableRules() []rules.Rule {
	if in.Codified == nil {
		return nil
	}
	var files []string
	for _, f := range route.SplitDiff(in.PR.Diff) {
		files = append(files, f.Path)
		if f.Old != "" && f.Old != f.Path {
			files = append(files, f.Old)
		}
	}
	return in.Codified.For(files)
}

// reviewedDiff is the diff the finders review: the new commits for an
// incremental review, else the whole change.
func (in Input) reviewedDiff() string {
	if in.Incremental != nil {
		return in.Incremental.Diff
	}
	return in.PR.Diff
}

// Options tune a review. The zero value works with Finder and Verifier
// set.
type Options struct {
	// Finder and Verifier are the models for the two passes; they may be
	// the same model.
	Finder, Verifier adkmodel.LLM
	// MoreFinders are further finder passes, run alongside Finder at the
	// same level into one list of findings: independent passes miss
	// different defects. Exact duplicates are dropped before
	// verification.
	MoreFinders []adkmodel.LLM
	// FinderLevel and VerifierLevel are thinking levels (minimal..max);
	// empty leaves the provider default.
	FinderLevel, VerifierLevel string
	// FinderStyle is FinderStrict (the default) or FinderBroad; see
	// prompts.go.
	FinderStyle string
	// Passes, when set, replace Finder, MoreFinders and FinderStyle: each
	// pass runs its own model with its own style, so a review can mix,
	// say, three lenses on one model with a single pass on another. The
	// first pass's summary describes the change.
	Passes []Pass
	// FinderMaxSteps and VerifierMaxSteps cap model calls per agent.
	// Defaults 60 and 25.
	FinderMaxSteps, VerifierMaxSteps int
	// VerifyConcurrency bounds verifiers running at once. Default 4.
	VerifyConcurrency int
	// MaxDiffBytes caps the diff placed in a finder's prompt. A larger
	// diff is reviewed in chunks of whole files, each up to ChunkBytes,
	// every finder pass running once per chunk; a single file's diff
	// still over MaxDiffBytes leaves its finder only the file list.
	// Defaults 200,000 and 150,000.
	MaxDiffBytes, ChunkBytes int
	// FinderConcurrency bounds finder agents running at once (passes
	// times chunks). Default 4.
	FinderConcurrency int
	// Pricing and Backend price the usage; both optional. Backends
	// overrides Backend per model name, for reviews whose finder and
	// verifier run on different providers.
	Pricing  *pricing.Catalog
	Backend  string
	Backends map[string]string
}

// Pass is one finder model and the style it runs. A style with several
// instructions (FinderLenses) runs one agent per instruction.
type Pass struct {
	Model adkmodel.LLM
	Style string
}

// finderPasses expands opt into one (model, instruction) per finder agent.
func finderPasses(opt Options) ([]finderPass, error) {
	passes := opt.Passes
	if len(passes) == 0 {
		for _, m := range append([]adkmodel.LLM{opt.Finder}, opt.MoreFinders...) {
			passes = append(passes, Pass{Model: m, Style: opt.FinderStyle})
		}
	}
	var out []finderPass
	for _, p := range passes {
		if p.Model == nil {
			return nil, errors.New("review: a finder pass has no model")
		}
		instructions, err := finderInstructions(p.Style)
		if err != nil {
			return nil, err
		}
		for _, ins := range instructions {
			out = append(out, finderPass{p.Model, ins})
		}
	}
	return out, nil
}

type finderPass struct {
	model       adkmodel.LLM
	instruction string
}

// Result is a finished review.
type Result struct {
	// Findings are the confirmed and plausible findings, in report order.
	Findings []Finding `json:"findings"`
	// Refuted are findings verification rejected, kept for measurement.
	Refuted []Finding `json:"refuted"`
	// Summary is the finder's closing description of the change.
	Summary string `json:"summary"`
	// Coverage says whether the review saw the whole change.
	Coverage Coverage      `json:"coverage"`
	Usage    usage.Totals  `json:"usage"`
	Duration time.Duration `json:"duration"`
}

// Coverage records how much of the change the review could have read. A
// review that hit a cap may have missed defects, so "no findings" from it
// is not evidence the change is clean.
type Coverage struct {
	// DiffBytes is the size of the reviewed diff. Chunks is how many
	// parts a diff over MaxDiffBytes was reviewed in (0: it fit in one
	// prompt). DiffTruncated is set when a part was still over
	// MaxDiffBytes (one huge file), so its finder got only the file list.
	DiffBytes     int  `json:"diff_bytes"`
	Chunks        int  `json:"chunks,omitempty"`
	DiffTruncated bool `json:"diff_truncated"`
	// FinderCalls is the finders' model calls, summed over passes;
	// FinderHitCap is set when any pass reached FinderMaxSteps.
	FinderCalls    int  `json:"finder_calls"`
	FinderMaxSteps int  `json:"finder_max_steps"`
	FinderHitCap   bool `json:"finder_hit_cap"`
	// FinderCut is set when a finder pass was cut short because its
	// context would overflow; what it recorded before is still verified.
	FinderCut bool `json:"finder_cut,omitempty"`
	// FinderSalvaged counts findings a capped finder wrote as text,
	// recorded afterwards so they are still verified.
	FinderSalvaged int `json:"finder_salvaged,omitempty"`
	// VerifiersHitCap counts verifiers that reached VerifierMaxSteps.
	VerifiersHitCap int `json:"verifiers_hit_cap"`
	// VerifiersCut counts verifiers cut short for context before they
	// reached a verdict; their findings are kept as plausible.
	VerifiersCut int `json:"verifiers_cut,omitempty"`
}

// Complete reports whether nothing was cut short.
func (c Coverage) Complete() bool {
	return !c.DiffTruncated && !c.FinderHitCap && !c.FinderCut && c.VerifiersHitCap == 0 && c.VerifiersCut == 0
}

// Review runs the finder over the change, then verifies each finding
// independently.
func Review(ctx context.Context, in Input, opt Options) (*Result, error) {
	if (opt.Finder == nil && len(opt.Passes) == 0) || opt.Verifier == nil {
		return nil, errors.New("review: a finder (Finder or Passes) and a Verifier are required")
	}
	if in.Workdir == "" {
		return nil, errors.New("review: Workdir is required")
	}
	opt = withDefaults(opt)
	start := time.Now()
	tracker := usage.NewTracker()

	sink := &findingSink{}
	// One agent per finder model and instruction (a style can have
	// several), per chunk of a diff too large for one prompt.
	passes, err := finderPasses(opt)
	if err != nil {
		return nil, err
	}
	parts := chunk(in.reviewedDiff(), opt.MaxDiffBytes, opt.ChunkBytes)
	runs := make([]AgentRun, len(passes)*len(parts))
	errs := make([]error, len(runs))
	sem := make(chan struct{}, opt.FinderConcurrency)
	var wg sync.WaitGroup
	for c, part := range parts {
		prompt := finderPrompt(in, opt.MaxDiffBytes, part)
		for i, p := range passes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				runs[c*len(passes)+i], errs[c*len(passes)+i] = runFinder(ctx, in, opt, tracker, sink, p.model, p.instruction, prompt)
			}()
		}
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	// Each chunk's first finder summarises its part; coverage counts
	// every agent, and any agent at its cap makes the review incomplete.
	var finder AgentRun
	var summaries []string
	for k, r := range runs {
		finder.ModelCalls += r.ModelCalls
		finder.HitStepCap = finder.HitStepCap || r.HitStepCap
		finder.Salvaged += r.Salvaged
		finder.Cut = finder.Cut || r.Cut
		if k%len(passes) == 0 && strings.TrimSpace(r.Text) != "" {
			summaries = append(summaries, r.Text)
		}
	}
	finder.Text = strings.Join(summaries, "\n\n")
	truncated := false
	for _, part := range parts {
		truncated = truncated || len(part.Diff) > opt.MaxDiffBytes
	}
	found := sink.all()
	if len(runs) > 1 {
		found = dedupe(ctx, in, opt, tracker, found)
	}
	verified, refuted, capped, cut, err := verifyAll(ctx, in, opt, tracker, found)
	if err != nil {
		return nil, err
	}
	return &Result{
		Findings: verified,
		Refuted:  refuted,
		Summary:  finder.Text,
		Coverage: Coverage{
			DiffBytes:       len(in.reviewedDiff()),
			DiffTruncated:   truncated,
			Chunks:          chunksCount(parts),
			FinderCalls:     finder.ModelCalls,
			FinderMaxSteps:  opt.FinderMaxSteps,
			FinderHitCap:    finder.HitStepCap,
			FinderSalvaged:  finder.Salvaged,
			FinderCut:       finder.Cut,
			VerifiersHitCap: capped,
			VerifiersCut:    cut,
		},
		Usage:    tracker.Totals(),
		Duration: time.Since(start),
	}, nil
}

// backendFor is the billing backend for a model.
func (opt Options) backendFor(model string) string {
	if b, ok := opt.Backends[model]; ok {
		return b
	}
	return opt.Backend
}

func withDefaults(opt Options) Options {
	if opt.FinderMaxSteps <= 0 {
		opt.FinderMaxSteps = 60
	}
	if opt.VerifierMaxSteps <= 0 {
		opt.VerifierMaxSteps = 25
	}
	if opt.VerifyConcurrency <= 0 {
		opt.VerifyConcurrency = 4
	}
	if opt.MaxDiffBytes <= 0 {
		opt.MaxDiffBytes = 200_000
	}
	if opt.ChunkBytes <= 0 || opt.ChunkBytes > opt.MaxDiffBytes {
		opt.ChunkBytes = min(150_000, opt.MaxDiffBytes)
	}
	if opt.FinderConcurrency <= 0 {
		opt.FinderConcurrency = 4
	}
	return opt
}

// AgentSpec is one sandboxed agent: the finder, a verifier, or a
// caller's own (such as dev/replay's judge).
type AgentSpec struct {
	Model       adkmodel.LLM
	Instruction string
	// Level is the thinking level; empty leaves the provider default.
	Level    string
	MaxSteps int
	// Tools are added to the read-only tools; typically the one tool the
	// agent reports its result through.
	Tools []tool.Tool
}

// AgentRun is one finished agent turn.
type AgentRun struct {
	// Text is the agent's last text.
	Text string
	// ModelCalls counts the turn's model calls. HitStepCap is set when
	// the agent reached MaxSteps: its tools were taken away and it had
	// to report with what it had.
	ModelCalls int
	HitStepCap bool
	// Salvaged counts findings recorded from a capped finder's text.
	Salvaged int
	// Cut is set when core-agent ended the turn early because the context
	// window would overflow: the agent did not finish.
	Cut bool
}

// RunAgent runs one turn of a sandboxed agent that can read only
// in.Workdir and in.ReadOnlyRoots and records each model call's usage on
// tracker.
func RunAgent(ctx context.Context, in Input, opt Options, tracker *usage.Tracker, spec AgentSpec, prompt string) (AgentRun, error) {
	if in.Workdir == "" {
		return AgentRun{}, errors.New("review: Workdir is required")
	}
	a, err := newAgent(spec, in, opt, tracker)
	if err != nil {
		return AgentRun{}, err
	}
	r, err := run(permissions.WithWorkDir(ctx, in.Workdir), a, prompt, tracker, opt)
	// core-agent's step gate allows MaxSteps calls, then one tool-less
	// final-report call: more calls than MaxSteps means the cap was hit.
	r.HitStepCap = spec.MaxSteps > 0 && r.ModelCalls > spec.MaxSteps
	return r, err
}

// newAgentHook, when set, sees each agent as it is built (tests).
var newAgentHook func(AgentSpec, *agent.Agent)

func newAgent(spec AgentSpec, in Input, opt Options, tracker *usage.Tracker) (*agent.Agent, error) {
	ro, err := ReadOnlyTools(in.Workdir, in.ReadOnlyRoots...)
	if err != nil {
		return nil, err
	}
	opts := []agent.Option{
		agent.WithInstruction(spec.Instruction),
		agent.WithTools(append(ro, spec.Tools...)),
		agent.WithMode(agent.ModeAutonomous),
		agent.WithMaxSteps(spec.MaxSteps),
		agent.WithFinalReport(true),
		agent.WithThinkingLevel(spec.Level),
		agent.WithUsageTracker(tracker),
		agent.WithoutSessionTitle(),
	}
	if opt.Pricing != nil {
		opts = append(opts, agent.WithPricingCatalog(opt.Pricing))
	}
	if b := opt.backendFor(spec.Model.Name()); b != "" {
		opts = append(opts, agent.WithBillingBackend(b))
	}
	a, err := agent.New(spec.Model, opts...)
	if err == nil && newAgentHook != nil {
		newAgentHook(spec, a)
	}
	return a, err
}

// run drives one agent turn and records each model call's usage on
// tracker. core-agent leaves usage recording to whoever drives Run (its
// facade does the same).
func run(ctx context.Context, a *agent.Agent, prompt string, tracker *usage.Tracker, opt Options) (AgentRun, error) {
	var (
		r    AgentRun
		tap  usage.TurnTap
		rate = usage.PriceOnCatalog(opt.Pricing, opt.backendFor(a.ModelName()), a.ModelName())
	)
	for ev, err := range a.Run(ctx, prompt) {
		if err != nil {
			// core-agent cancels the turn itself when a tool result
			// would overflow the context window. The caller's context is
			// still live, so this is a cut, not an interruption: keep
			// what the agent recorded and report the turn as incomplete.
			if errors.Is(err, context.Canceled) && ctx.Err() == nil {
				r.Cut = true
				return r, nil
			}
			return r, err
		}
		tap.Observe(ev)
		if u, ok := tap.Commit(ev); ok {
			tracker.AppendUsage(a.ModelName(), u, rate)
		}
		if ev == nil || ev.Content == nil || ev.Partial {
			continue
		}
		// One complete model-role event per model call (tool results come
		// back as user-role events).
		if ev.Content.Role == genai.RoleModel {
			r.ModelCalls++
		}
		var b strings.Builder
		for _, p := range ev.Content.Parts {
			if p.Text != "" && !p.Thought {
				b.WriteString(p.Text)
			}
		}
		if t := strings.TrimSpace(b.String()); t != "" {
			r.Text = t
		}
	}
	return r, nil
}

func runFinder(ctx context.Context, in Input, opt Options, tracker *usage.Tracker, sink *findingSink, model adkmodel.LLM, instruction, prompt string) (AgentRun, error) {
	report, err := newReportTool(sink, in.Codified, in.applicableRules(), in.selfReview())
	if err != nil {
		return AgentRun{}, err
	}
	spec := AgentSpec{Model: model, Instruction: instruction, Level: opt.FinderLevel, MaxSteps: opt.FinderMaxSteps, Tools: []tool.Tool{report}}
	r, err := RunAgent(ctx, in, opt, tracker, spec, prompt)
	if err != nil {
		return r, fmt.Errorf("review: finder: %w", err)
	}
	if r.HitStepCap && strings.TrimSpace(r.Text) != "" {
		// At the cap core-agent takes every tool away for one last call,
		// so a finder that saved findings for the end writes them as
		// text. Record them (with the verifier's model) so they are
		// verified, not lost.
		before := len(sink.all())
		salvage := AgentSpec{Model: opt.Verifier, Instruction: salvageInstruction, Level: "low", MaxSteps: 40, Tools: []tool.Tool{report}}
		if _, err := RunAgent(ctx, in, opt, tracker, salvage, "<review_text>\n"+r.Text+"\n</review_text>"); err != nil {
			return r, fmt.Errorf("review: salvaging the finder's text: %w", err)
		}
		r.Salvaged = len(sink.all()) - before
	}
	return r, nil
}

func verifyAll(ctx context.Context, in Input, opt Options, tracker *usage.Tracker, findings []Finding) (verified, refuted []Finding, capped, cut int, err error) {
	out := make([]Finding, len(findings))
	hit := make([]bool, len(findings))
	short := make([]bool, len(findings))
	errs := make([]error, len(findings))
	sem := make(chan struct{}, opt.VerifyConcurrency)
	var wg sync.WaitGroup
	rs := in.applicableRules()
	for i, f := range findings {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out[i], hit[i], short[i], errs[i] = verifyOne(ctx, in, opt, tracker, f, rs)
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, nil, 0, 0, err
	}
	for i, f := range out {
		// Again after the second check: a floor outranks the verifiers'
		// disagreement on severity, though not a refutation.
		f = raiseToFloor(f, rs)
		if hit[i] {
			capped++
		}
		if short[i] {
			cut++
		}
		if f.Verdict == VerdictRefuted {
			refuted = append(refuted, f)
		} else {
			verified = append(verified, f)
		}
	}
	return verified, refuted, capped, cut, nil
}

// Verify runs one verifier over a finding, as a review does after its
// finder, and returns the finding with its verdict. The severity is the
// verifiers' own: a rule's floor, which a review applies afterwards, is
// left out. Measurement tools use it
// to test the verifier on findings whose truth is already known.
func Verify(ctx context.Context, in Input, opt Options, tracker *usage.Tracker, f Finding) (Finding, error) {
	if opt.Verifier == nil {
		return f, errors.New("review: Verifier model is required")
	}
	opt = withDefaults(opt)
	f, _, _, err := verifyOne(ctx, in, opt, tracker, f, nil)
	return f, err
}

// verifyOne returns the finding with its verdict, and whether a verifier
// hit its step cap or was cut short before deciding. A finding still
// important after verification gets a second, independent verifier, and
// stays important only if that one agrees: one run's severity call varies
// from run to run (replaying 147 judged findings, only 2 of 19 called
// important in either of two runs were important in both), and an
// important finding is the one that holds a merge.
func verifyOne(ctx context.Context, in Input, opt Options, tracker *usage.Tracker, f Finding, rs []rules.Rule) (_ Finding, capped, cut bool, _ error) {
	claimed := f.Severity
	first, capped, cut, err := verifyOnce(ctx, in, opt, tracker, f)
	// A rule's floor applies before deciding on a second check, so a
	// finding the floor makes important is checked twice like any other.
	first = raiseToFloor(first, rs)
	if err != nil || first.Severity != SeverityImportant || first.Verdict == VerdictRefuted {
		return first, capped, cut, err
	}
	second, capped2, cut2, err := verifyOnce(ctx, in, opt, tracker, f)
	if err != nil {
		return first, capped, cut, err
	}
	capped, cut = capped || capped2, cut || cut2
	out := first
	switch {
	case second.Verdict == VerdictRefuted:
		out.Severity, out.Verdict = SeverityShouldFix, VerdictPlausible
		out.Reasoning += "\n\nA second check refuted it: " + second.Reasoning
	case second.Severity != SeverityImportant:
		// Disagreeing verifiers meet at should_fix: real enough to be a
		// thread, not agreed enough to hold the merge.
		out.Severity = SeverityShouldFix
		if second.Severity == SeverityPreExisting {
			out.Severity = SeverityPreExisting
		}
		out.Reasoning += "\n\nA second check rated it " + string(second.Severity) + ": " + second.Reasoning
	}
	if out.Severity != claimed {
		out.ClaimedSeverity = claimed
	}
	return out, capped, cut, nil
}

// verifyOnce runs one verifier over a finding.
func verifyOnce(ctx context.Context, in Input, opt Options, tracker *usage.Tracker, f Finding) (_ Finding, capped, cut bool, _ error) {
	box := &verdictBox{}
	vt, err := newVerdictTool(box)
	if err != nil {
		return f, false, false, err
	}
	spec := AgentSpec{Model: opt.Verifier, Instruction: verifierInstruction, Level: opt.VerifierLevel, MaxSteps: opt.VerifierMaxSteps, Tools: []tool.Tool{vt}}
	r, err := RunAgent(ctx, in, opt, tracker, spec, verifierPrompt(in, f))
	if err != nil {
		return f, false, false, fmt.Errorf("review: verifier for %s:%d: %w", f.File, f.Line, err)
	}
	var sev Severity
	f.Verdict, sev, f.Reasoning = box.get()
	if f.Verdict != "" && f.Verdict != VerdictRefuted {
		if s := settle(f.Severity, sev); s != f.Severity {
			if f.ClaimedSeverity == "" { // keep a rule-capped finder's own claim
				f.ClaimedSeverity = f.Severity
			}
			f.Severity = s
		}
	}
	if f.Verdict == "" {
		cut = r.Cut
		// A verifier that never decided has not confirmed anything; the
		// finding is kept as plausible so it is not lost silently, and
		// can't stay important on a rating nobody gave.
		f.Verdict, f.Reasoning = VerdictPlausible, "The verifier did not reach a verdict."
		if f.Severity == SeverityImportant {
			f.ClaimedSeverity, f.Severity = cmp.Or(f.ClaimedSeverity, f.Severity), SeverityShouldFix
		}
	}
	return f, r.HitStepCap, cut, nil
}
