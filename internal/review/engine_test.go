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
	"context"
	"iter"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	adkmodel "google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/genai"

	"github.com/go-steer/core-agent/v3/pkg/agent"
	"github.com/go-steer/core-agent/v3/pkg/permissions"
	"github.com/go-steer/core-agent/v3/pkg/usage"
)

// scriptLLM answers each request with step(req); a nil content ends the
// turn with "done".
type scriptLLM struct {
	step func(req *adkmodel.LLMRequest) *genai.Content
}

func (s *scriptLLM) Name() string { return "script" }

func (s *scriptLLM) GenerateContent(_ context.Context, req *adkmodel.LLMRequest, _ bool) iter.Seq2[*adkmodel.LLMResponse, error] {
	c := s.step(req)
	if c == nil {
		c = &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "done"}}}
	}
	return func(yield func(*adkmodel.LLMResponse, error) bool) {
		yield(&adkmodel.LLMResponse{Content: c, TurnComplete: true}, nil)
	}
}

func calls(fcs ...*genai.FunctionCall) *genai.Content {
	c := &genai.Content{Role: genai.RoleModel}
	for _, fc := range fcs {
		c.Parts = append(c.Parts, &genai.Part{FunctionCall: fc})
	}
	return c
}

func hasToolResponse(req *adkmodel.LLMRequest) bool {
	for _, c := range req.Contents {
		for _, p := range c.Parts {
			if p.FunctionResponse != nil {
				return true
			}
		}
	}
	return false
}

func userText(req *adkmodel.LLMRequest) string {
	var b strings.Builder
	for _, c := range req.Contents {
		if c.Role != genai.RoleUser {
			continue
		}
		for _, p := range c.Parts {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func finding(id, file string, line int, sev, summary string) *genai.FunctionCall {
	return &genai.FunctionCall{ID: id, Name: "report_finding", Args: map[string]any{
		"file": file, "line": line, "severity": sev, "category": "correctness",
		"summary": summary, "failure_scenario": "an empty slice reaches index 0 and panics",
	}}
}

func TestReviewFindsThenVerifies(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root+"/main.go", "package main\n")

	var finderPrompt string
	finder := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
		if hasToolResponse(req) {
			return &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "Adds a helper; checked callers."}}}
		}
		finderPrompt = userText(req)
		return calls(
			finding("f1", "main.go", 3, "important", "Index without length check"),
			finding("f2", "main.go", 9, "nit", "Bogus claim"),
			finding("f3", "./main.go", 3, "important", "Index without length check"), // duplicate
		)
	}}

	var inFlight, maxInFlight atomic.Int32
	var mu sync.Mutex
	verifierPrompts := map[string]bool{}
	verifier := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
		if hasToolResponse(req) {
			return nil
		}
		n := inFlight.Add(1)
		for {
			m := maxInFlight.Load()
			if n <= m || maxInFlight.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		inFlight.Add(-1)
		p := userText(req)
		mu.Lock()
		verifierPrompts[p] = true
		mu.Unlock()
		v := "confirmed"
		if strings.Contains(p, "Bogus claim") {
			v = "refuted"
		}
		return calls(&genai.FunctionCall{ID: "v", Name: "submit_verdict", Args: map[string]any{"verdict": v, "severity": "important", "reasoning": "read main.go:3"}})
	}}

	res, err := Review(context.Background(), Input{
		PR: PullRequest{
			Repo: "go-steer/example", Number: 7, Title: "Add helper", HeadSHA: "abc123",
			Diff: "diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -1 +1,3 @@\n package main\n+func f(s []int) int { return s[0] }\n",
		},
		Workdir: root,
		Rules:   "Every exported function needs a test.",
	}, Options{Finder: finder, Verifier: verifier})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 1 || res.Findings[0].Summary != "Index without length check" || res.Findings[0].Verdict != VerdictConfirmed {
		t.Fatalf("findings = %+v; want the one confirmed finding", res.Findings)
	}
	if len(res.Refuted) != 1 || res.Refuted[0].Summary != "Bogus claim" {
		t.Errorf("refuted = %+v; want the bogus claim", res.Refuted)
	}
	if res.Summary != "Adds a helper; checked callers." {
		t.Errorf("summary = %q", res.Summary)
	}
	if len(verifierPrompts) != 2 {
		t.Errorf("verifier ran %d times; want 2 (the duplicate dropped)", len(verifierPrompts))
	}
	if maxInFlight.Load() < 2 {
		t.Errorf("verifiers ran one at a time; want them concurrent")
	}
	for _, want := range []string{"<diff>", "<repository_rules>", "Every exported function needs a test.", "<pull_request_title>"} {
		if !strings.Contains(finderPrompt, want) {
			t.Errorf("finder prompt lacks %q", want)
		}
	}
}

func TestReviewRequiresModels(t *testing.T) {
	if _, err := Review(context.Background(), Input{Workdir: t.TempDir()}, Options{}); err == nil {
		t.Fatal("want an error without models")
	}
}

func TestDiffHelpers(t *testing.T) {
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-x\n+y\ndiff --git a/dir/b.go b/dir/b.go\n--- a/dir/b.go\n+++ b/dir/b.go\n@@ -1 +1 @@\n-p\n+q\n"
	if got := changedFiles(diff); len(got) != 2 || got[0] != "a.go" || got[1] != "dir/b.go" {
		t.Errorf("changedFiles = %v", got)
	}
	if h := fileDiff(diff, "dir/b.go"); !strings.Contains(h, "+q") || strings.Contains(h, "+y") {
		t.Errorf("fileDiff(dir/b.go) = %q", h)
	}
	if h := fileDiff(diff, "a.go"); !strings.Contains(h, "+y") || strings.Contains(h, "+q") {
		t.Errorf("fileDiff(a.go) = %q", h)
	}
	if fileDiff(diff, "missing.go") != "" {
		t.Error("fileDiff for an untouched file should be empty")
	}
}

// finalReportCall reports whether req is core-agent's last call at a step
// cap: tools stay declared (Claude binds thinking to them) but function
// calling is NONE.
func finalReportCall(req *adkmodel.LLMRequest) bool {
	if req.Config == nil || len(req.Config.Tools) == 0 {
		return true
	}
	tc := req.Config.ToolConfig
	return tc != nil && tc.FunctionCallingConfig != nil && tc.FunctionCallingConfig.Mode == genai.FunctionCallingConfigModeNone
}

// systemText is the request's system instruction.
func systemText(req *adkmodel.LLMRequest) string {
	var b strings.Builder
	if req.Config != nil && req.Config.SystemInstruction != nil {
		for _, p := range req.Config.SystemInstruction.Parts {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func TestReviewCoverage(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root+"/main.go", "package main\n")
	diff := "diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -1 +1,2 @@\n package main\n+var x = 1\n"
	in := Input{PR: PullRequest{Repo: "o/r", Number: 1, Diff: diff}, Workdir: root}

	// A finder that never stops calling tools while it has them: it runs
	// into its cap, and so does each verifier.
	var finderSystem string
	busy := func(call *genai.FunctionCall) *scriptLLM {
		return &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
			if finalReportCall(req) {
				return &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "out of calls"}}}
			}
			if strings.Contains(systemText(req), "reviewing a pull request") {
				finderSystem = systemText(req)
			}
			return calls(call)
		}}
	}
	finder := busy(finding("f", "main.go", 2, "important", "Same claim every time"))
	verifier := busy(&genai.FunctionCall{ID: "s", Name: "stat", Args: map[string]any{"path": "main.go"}})
	res, err := Review(context.Background(), in, Options{Finder: finder, Verifier: verifier,
		FinderStyle: FinderBroad, FinderMaxSteps: 3, VerifierMaxSteps: 2, MaxDiffBytes: 10})
	if err != nil {
		t.Fatal(err)
	}
	c := res.Coverage
	if !c.FinderHitCap || c.FinderCalls != 4 || c.FinderMaxSteps != 3 {
		t.Errorf("finder coverage = %+v; want the cap hit after 3 calls plus the final report", c)
	}
	if c.VerifiersHitCap != 1 {
		t.Errorf("VerifiersHitCap = %d, want 1", c.VerifiersHitCap)
	}
	if !c.DiffTruncated || c.DiffBytes != len(diff) {
		t.Errorf("diff coverage = %+v; want truncated at 10 bytes", c)
	}
	if c.Complete() {
		t.Error("Complete() = true for a capped review")
	}
	if !strings.Contains(finderSystem, "a missed defect costs more here than a wrong one") {
		t.Errorf("FinderBroad did not select the broad prompt:\n%s", finderSystem)
	}

	// A finder that answers at once read the whole (small) change.
	quick := &scriptLLM{step: func(*adkmodel.LLMRequest) *genai.Content { return nil }}
	res, err = Review(context.Background(), in, Options{Finder: quick, Verifier: quick})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Coverage.Complete() || res.Coverage.FinderCalls != 1 {
		t.Errorf("coverage = %+v; want complete after one call", res.Coverage)
	}

	if _, err := Review(context.Background(), in, Options{Finder: quick, Verifier: quick, FinderStyle: "loose"}); err == nil {
		t.Error("unknown finder style: want an error")
	}
}

func TestReviewMoreFinders(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root+"/main.go", "package main\n")
	in := Input{PR: PullRequest{Repo: "o/r", Number: 1, Diff: "diff --git a/main.go b/main.go\n"}, Workdir: root}
	finderReporting := func(fcs ...*genai.FunctionCall) *scriptLLM {
		return &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
			if hasToolResponse(req) {
				return nil
			}
			return calls(fcs...)
		}}
	}
	a := finderReporting(finding("a", "main.go", 1, "important", "Shared defect"), finding("b", "main.go", 2, "important", "Only A sees this"))
	b := finderReporting(finding("c", "main.go", 1, "important", "Shared defect"), finding("d", "main.go", 3, "important", "Only B sees this"))
	confirm := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
		if hasToolResponse(req) {
			return nil
		}
		return calls(&genai.FunctionCall{ID: "v", Name: "submit_verdict", Args: map[string]any{"verdict": "confirmed", "severity": "important", "reasoning": "read it"}})
	}}
	res, err := Review(context.Background(), in, Options{Finder: a, MoreFinders: []adkmodel.LLM{b}, Verifier: confirm})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range res.Findings {
		got[f.Summary] = true
	}
	if len(res.Findings) != 3 || !got["Shared defect"] || !got["Only A sees this"] || !got["Only B sees this"] {
		t.Errorf("findings = %+v; want the union of both passes with the shared one once", res.Findings)
	}
	if res.Coverage.FinderCalls != 4 {
		t.Errorf("FinderCalls = %d, want 4 (two calls per pass)", res.Coverage.FinderCalls)
	}
}

// TestReviewSalvagesCappedFinder: a finder that reaches its cap and writes
// its finding as text still gets that finding verified.
func TestReviewSalvagesCappedFinder(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root+"/main.go", "package main\n")
	in := Input{PR: PullRequest{Repo: "o/r", Number: 1, Diff: "diff --git a/main.go b/main.go\n"}, Workdir: root}
	finder := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
		if finalReportCall(req) {
			return &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "Findings: main.go:1 (important) the slice index panics on empty input."}}}
		}
		return calls(&genai.FunctionCall{ID: "s", Name: "stat", Args: map[string]any{"path": "main.go"}})
	}}
	var salvagePrompt string
	verifier := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
		if hasToolResponse(req) {
			return nil
		}
		if strings.Contains(userText(req), "<review_text>") {
			salvagePrompt = userText(req)
			return calls(finding("r", "main.go", 1, "important", "Slice index panics on empty input"))
		}
		return calls(&genai.FunctionCall{ID: "v", Name: "submit_verdict", Args: map[string]any{"verdict": "confirmed", "severity": "important", "reasoning": "read it"}})
	}}
	res, err := Review(context.Background(), in, Options{Finder: finder, Verifier: verifier, FinderMaxSteps: 2})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(salvagePrompt, "the slice index panics") {
		t.Errorf("salvage prompt lacks the finder's text: %q", salvagePrompt)
	}
	if len(res.Findings) != 1 || res.Findings[0].Verdict != VerdictConfirmed || res.Coverage.FinderSalvaged != 1 || !res.Coverage.FinderHitCap {
		t.Errorf("findings = %+v, coverage = %+v; want the salvaged finding verified", res.Findings, res.Coverage)
	}
}

func TestReviewFinderStyles(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root+"/main.go", "package main\n")
	in := Input{PR: PullRequest{Repo: "o/r", Number: 1, Diff: "diff --git a/main.go b/main.go\n"}, Workdir: root}
	var mu sync.Mutex
	var systems []string
	finder := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
		mu.Lock()
		systems = append(systems, systemText(req))
		mu.Unlock()
		return nil
	}}
	quiet := &scriptLLM{step: func(*adkmodel.LLMRequest) *genai.Content { return nil }}

	if _, err := Review(context.Background(), in, Options{Finder: finder, Verifier: quiet, FinderStyle: FinderLenses}); err != nil {
		t.Fatal(err)
	}
	if len(systems) != 3 {
		t.Fatalf("lenses ran %d passes, want 3", len(systems))
	}
	for _, want := range []string{"logic and contracts", "completeness and consistency", "concurrency, resources, security"} {
		found := 0
		for _, s := range systems {
			if strings.Contains(s, want) {
				found++
			}
		}
		if found != 1 {
			t.Errorf("%d lens passes focus on %q, want exactly 1", found, want)
		}
	}

	systems = nil
	if _, err := Review(context.Background(), in, Options{Finder: finder, Verifier: quiet, FinderStyle: FinderOmissions}); err != nil {
		t.Fatal(err)
	}
	if len(systems) != 1 || !strings.Contains(systems[0], "A missing update is a defect") || !strings.Contains(systems[0], "a missed defect costs more here") {
		t.Errorf("omissions should be one broad pass with the completeness check:\n%v", systems)
	}
}

// Passes give each model its own style: lenses on one, a single omissions
// pass on another.
func TestReviewPassesMixStyles(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root+"/main.go", "package main\n")
	in := Input{PR: PullRequest{Repo: "o/r", Number: 1, Diff: "diff --git a/main.go b/main.go\n"}, Workdir: root}
	var mu sync.Mutex
	seen := map[string][]string{}
	recorder := func(name string) *scriptLLM {
		return &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
			mu.Lock()
			seen[name] = append(seen[name], systemText(req))
			mu.Unlock()
			return nil
		}}
	}
	a, b := recorder("a"), recorder("b")
	quiet := &scriptLLM{step: func(*adkmodel.LLMRequest) *genai.Content { return nil }}
	opt := Options{Verifier: quiet, Passes: []Pass{{Model: a, Style: FinderLenses}, {Model: b, Style: FinderOmissions}}}
	if _, err := Review(context.Background(), in, opt); err != nil {
		t.Fatal(err)
	}
	if len(seen["a"]) != 3 || len(seen["b"]) != 1 || !strings.Contains(seen["b"][0], "A missing update is a defect") {
		t.Errorf("model a ran %d passes (want 3 lenses), model b %d (want 1 omissions pass)", len(seen["a"]), len(seen["b"]))
	}
	if _, err := Review(context.Background(), in, Options{Verifier: quiet, Passes: []Pass{{Model: a, Style: "loose"}}}); err == nil {
		t.Error("an unknown pass style should fail")
	}
	if _, err := Review(context.Background(), in, Options{Verifier: quiet, Passes: []Pass{{Style: FinderStrict}}}); err == nil {
		t.Error("a pass without a model should fail")
	}
}

// interruptLLM records a finding on its first call, then interrupts its
// own agent mid-turn, which is how core-agent's context-budget guard cuts
// a turn whose next request would overflow the window
// (Agent.cutTurnForContextBudget -> Interrupt).
type interruptLLM struct {
	calls     int
	interrupt func()
}

func (c *interruptLLM) Name() string { return "interrupt" }

func (c *interruptLLM) GenerateContent(ctx context.Context, _ *adkmodel.LLMRequest, _ bool) iter.Seq2[*adkmodel.LLMResponse, error] {
	c.calls++
	n := c.calls
	return func(yield func(*adkmodel.LLMResponse, error) bool) {
		if n == 1 {
			yield(&adkmodel.LLMResponse{Content: calls(finding("f", "main.go", 1, "important", "Recorded before the cut")), TurnComplete: true}, nil)
			return
		}
		c.interrupt()
		<-ctx.Done()
		yield(nil, ctx.Err())
	}
}

func TestRunTreatsInternalCutAsIncomplete(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root+"/main.go", "package main\n")
	in := Input{PR: PullRequest{Repo: "o/r", Number: 1}, Workdir: root}
	sink := &findingSink{}
	report, err := newReportTool(sink, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	m := &interruptLLM{}
	tracker := usage.NewTracker()
	a, err := newAgent(AgentSpec{Model: m, Instruction: "review", MaxSteps: 10, Tools: []tool.Tool{report}}, in, Options{}, tracker)
	if err != nil {
		t.Fatal(err)
	}
	m.interrupt = func() { a.Interrupt() }
	r, err := run(permissions.WithWorkDir(context.Background(), root), a, "go", tracker, Options{})
	if err != nil {
		t.Fatalf("an internal cut should not be an error: %v", err)
	}
	if !r.Cut {
		t.Errorf("run = %+v; want Cut", r)
	}
	if got := sink.all(); len(got) != 1 || got[0].Summary != "Recorded before the cut" {
		t.Errorf("findings = %+v; want the one recorded before the cut", got)
	}

	// A cancellation by the caller is still an error.
	ctx, cancel := context.WithCancel(context.Background())
	m2 := &interruptLLM{interrupt: cancel}
	a2, err := newAgent(AgentSpec{Model: m2, Instruction: "review", MaxSteps: 10, Tools: []tool.Tool{report}}, in, Options{}, tracker)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run(permissions.WithWorkDir(ctx, root), a2, "go", tracker, Options{}); err == nil {
		t.Error("a cancelled caller context should be an error")
	}
}

// TestReviewCountsCutVerifier: a verifier cut for context before its
// verdict keeps the finding as plausible, and the review is incomplete.
func TestReviewCountsCutVerifier(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root+"/main.go", "package main\n")
	in := Input{PR: PullRequest{Repo: "o/r", Number: 1}, Workdir: root}
	finder := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
		if hasToolResponse(req) {
			return nil
		}
		return calls(finding("f", "main.go", 1, "nit", "A nit"))
	}}
	verifier := &cutLLM{}
	newAgentHook = func(spec AgentSpec, a *agent.Agent) {
		if spec.Model == adkmodel.LLM(verifier) {
			verifier.agent.Store(a)
		}
	}
	defer func() { newAgentHook = nil }()
	res, err := Review(context.Background(), in, Options{Finder: finder, Verifier: verifier, FinderStyle: FinderBroad})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 1 || res.Findings[0].Verdict != VerdictPlausible {
		t.Errorf("findings = %+v; want the nit kept as plausible", res.Findings)
	}
	if res.Coverage.VerifiersCut != 1 || res.Coverage.Complete() {
		t.Errorf("coverage = %+v; want one cut verifier and an incomplete review", res.Coverage)
	}
	if res.Outcome() == OutcomeApprove {
		t.Error("a review with a cut verifier should not display approve")
	}
}

// cutLLM interrupts its own agent on its first call, before any verdict,
// as core-agent's context-budget guard does.
type cutLLM struct{ agent atomic.Pointer[agent.Agent] }

func (*cutLLM) Name() string { return "cut" }

func (c *cutLLM) GenerateContent(ctx context.Context, _ *adkmodel.LLMRequest, _ bool) iter.Seq2[*adkmodel.LLMResponse, error] {
	return func(yield func(*adkmodel.LLMResponse, error) bool) {
		c.agent.Load().Interrupt()
		<-ctx.Done()
		yield(nil, ctx.Err())
	}
}

// The verifier's severity lowers a finding's, and the claim is kept.
func TestVerifyLowersSeverity(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root+"/main.go", "package main\n")
	var prompt string
	verifier := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
		if hasToolResponse(req) {
			return nil
		}
		prompt = userText(req)
		return calls(&genai.FunctionCall{ID: "v", Name: "submit_verdict", Args: map[string]any{"verdict": "confirmed", "severity": "should_fix", "reasoning": "needs an unusual config"}})
	}}
	in := Input{PR: PullRequest{Repo: "o/r", Number: 1, HeadSHA: "h"}, Workdir: root}
	f, err := Verify(context.Background(), in, Options{Verifier: verifier}, usage.NewTracker(),
		Finding{File: "main.go", Line: 1, Severity: SeverityImportant, Summary: "s", FailureScenario: "x"})
	if err != nil || f.Severity != SeverityShouldFix || f.ClaimedSeverity != SeverityImportant || f.Verdict != VerdictConfirmed {
		t.Errorf("Verify = %+v, %v; want should_fix, claimed important", f, err)
	}
	if !strings.Contains(prompt, "how severe it is") {
		t.Errorf("verifier prompt doesn't ask for severity:\n%s", prompt)
	}
}

// An important finding stays important only when a second verifier
// agrees.
func TestVerifyImportantNeedsTwoVerifiers(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root+"/main.go", "package main\n")
	in := Input{PR: PullRequest{Repo: "o/r", Number: 1, HeadSHA: "h"}, Workdir: root}
	for _, c := range []struct {
		name         string
		second       map[string]any
		want         Severity
		wantVerdict  Verdict
		wantRuns     int32
		firstVerdict string
	}{
		{"both important", map[string]any{"verdict": "confirmed", "severity": "important"}, SeverityImportant, VerdictConfirmed, 2, "confirmed"},
		{"second says should_fix", map[string]any{"verdict": "confirmed", "severity": "should_fix"}, SeverityShouldFix, VerdictConfirmed, 2, "confirmed"},
		{"second says nit", map[string]any{"verdict": "plausible", "severity": "nit"}, SeverityShouldFix, VerdictConfirmed, 2, "confirmed"},
		{"second refutes", map[string]any{"verdict": "refuted"}, SeverityShouldFix, VerdictPlausible, 2, "confirmed"},
		{"first refutes: no second run", nil, SeverityImportant, VerdictRefuted, 1, "refuted"},
		{"second never decides", nil, SeverityShouldFix, VerdictConfirmed, 2, "confirmed"},
		{"first never decides: no second run", nil, SeverityShouldFix, VerdictPlausible, 1, ""},
	} {
		var runs atomic.Int32
		verifier := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
			if hasToolResponse(req) {
				return nil
			}
			args := map[string]any{"verdict": c.firstVerdict, "severity": "important", "reasoning": "first"}
			n := runs.Add(1)
			if n == 2 {
				args = c.second
			}
			if args == nil || args["verdict"] == "" { // never decides
				return nil
			}
			if n == 2 {
				args["reasoning"] = "second"
			}
			return calls(&genai.FunctionCall{ID: "v", Name: "submit_verdict", Args: args})
		}}
		f, err := Verify(context.Background(), in, Options{Verifier: verifier}, usage.NewTracker(),
			Finding{File: "main.go", Line: 1, Severity: SeverityImportant, Summary: "s", FailureScenario: "x"})
		if err != nil || f.Severity != c.want || f.Verdict != c.wantVerdict || runs.Load() != c.wantRuns {
			t.Errorf("%s: %s/%s after %d runs, %v; want %s/%s after %d", c.name, f.Severity, f.Verdict, runs.Load(), err, c.want, c.wantVerdict, c.wantRuns)
		}
		if c.want == SeverityShouldFix && c.wantRuns == 2 && (f.ClaimedSeverity != SeverityImportant || !strings.Contains(f.Reasoning, "second")) {
			t.Errorf("%s: a downgrade should keep the claim and say why: %+v", c.name, f)
		}
	}
}
