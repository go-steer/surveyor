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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-steer/surveyor/internal/review"
)

func writeLines(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseClaudeCode(t *testing.T) {
	init := `{"type":"system","subtype":"init","model":"claude-opus-5-5"}`
	report := func(file string) string {
		return `{"type":"assistant","parent_tool_use_id":null,"message":{"content":[{"type":"tool_use","name":"ReportFindings","input":{"findings":[{"file":"` + file + `","line":7,"severity":"important","summary":"s","failure_scenario":"f","verdict":"CONFIRMED"}]}}]}}`
	}
	// A subagent's tool call must not count as the reviewer's report.
	sub := `{"type":"assistant","parent_tool_use_id":"toolu_1","message":{"content":[{"type":"tool_use","name":"ReportFindings","input":{"findings":[{"file":"sub.go","line":1,"severity":"nit","summary":"x","failure_scenario":"y"}]}}]}}`
	userText := `{"type":"user","message":{"content":"plain string content"}}`
	result := `{"type":"result","subtype":"success","total_cost_usd":1.5,"duration_ms":2000,"result":"done"}`

	r, err := parseClaudeCode(writeLines(t, init, userText, report("a.go"), sub, report("b.go"), result))
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "claude-opus-5-5" || r.CostUSD != 1.5 || r.Seconds != 2 || r.Text != "done" || r.NoReportTool {
		t.Errorf("run = %+v", r)
	}
	if len(r.Findings) != 1 || r.Findings[0].File != "b.go" || r.Findings[0].Verdict != review.VerdictConfirmed {
		t.Errorf("findings = %+v, want only the last report's b.go, verdict lower-cased", r.Findings)
	}

	r, err = parseClaudeCode(writeLines(t, init, result))
	if err != nil || !r.NoReportTool || len(r.Findings) != 0 {
		t.Errorf("no report: run %+v, err %v; want NoReportTool and no findings", r, err)
	}

	if _, err := parseClaudeCode(writeLines(t, init, `{"type":"result","subtype":"error_max_turns","is_error":true,"result":"x"}`)); err == nil {
		t.Error("error result: want an error")
	}
	if _, err := parseClaudeCode(writeLines(t, init, report("a.go"))); err == nil {
		t.Error("truncated transcript: want an error")
	}
}

func TestSkip(t *testing.T) {
	pr := func(login, title string, files ...string) ghPR {
		p := ghPR{Title: title}
		p.Author.Login = login
		for _, f := range files {
			p.Files = append(p.Files, struct {
				Path string `json:"path"`
			}{f})
		}
		return p
	}
	for _, tc := range []struct {
		p    ghPR
		want string
	}{
		{pr("app/dependabot", "build(deps): bump x", "go.mod"), "bot"},
		{pr("me", "chore(changelog): promote", "CHANGELOG.md"), "release chore"},
		{pr("me", "docs: x", "README.md", "docs/a.md"), "no code"},
		{pr("me", "fix: y", "README.md", "pkg/a.go"), ""},
		{pr("me", "ci: z", ".github/workflows/ci.yml"), ""},
	} {
		if got := skip(tc.p); got != tc.want {
			t.Errorf("skip(%q) = %q, want %q", tc.p.Title, got, tc.want)
		}
	}
}

// TestReport checks the arithmetic on a hand-built judged case: grouping,
// known bugs, verifier losses and false alarms.
func TestReport(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(writeJSON(filepath.Join(dir, "cases.json"), []Case{{Repo: "o/r", Number: 7, Title: "feat: x"}}))
	f := func(s string) review.Finding { return review.Finding{File: "a.go", Line: 1, Summary: s} }
	must(writeJSON(resultPath(dir, 7, "surveyor"), Run{Reviewer: "surveyor", Model: "sonnet", CostUSD: 0.5, Seconds: 60,
		Findings: []review.Finding{f("bug A"), f("wrong B")}, Refuted: []review.Finding{f("bug C")}}))
	must(writeJSON(resultPath(dir, 7, "claude-code"), Run{Reviewer: "claude-code", Model: "opus", CostUSD: 2, Seconds: 200,
		Findings: []review.Finding{f("bug A again"), f("bug C"), f("tiny")}}))
	must(writeJSON(filepath.Join(caseDir(dir, 7), "judge.json"), Judged{PR: 7, Model: "judge", Reviewers: []string{"surveyor", "claude-code"},
		KnownBugs: []KnownBug{{IntroducingPR: 7, FixPR: 9, Description: "bug A"}},
		Judgements: []Judgement{
			{ID: "F1", Reviewer: "claude-code", Finding: f("bug A again"), Label: "real", Group: "F1", KnownBug: 0},
			{ID: "F2", Reviewer: "surveyor", Finding: f("bug A"), Label: "real", Group: "F1", KnownBug: 0},
			{ID: "F3", Reviewer: "surveyor", Finding: f("wrong B"), Label: "false_positive", Group: "F3", KnownBug: -1},
			{ID: "F4", Reviewer: "surveyor", Refuted: true, Finding: f("bug C"), Label: "real", Group: "F4", KnownBug: -1},
			{ID: "F5", Reviewer: "claude-code", Finding: f("bug C"), Label: "real", Group: "F4", KnownBug: -1},
			{ID: "F6", Reviewer: "claude-code", Finding: f("tiny"), Label: "nit", Group: "F6", KnownBug: -1},
		}}))
	var out, errOut bytes.Buffer
	if err := cmdReport([]string{"--dir", dir}, &out, &errOut); err != nil {
		t.Fatalf("report: %v\n%s", err, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"| | claude-code | surveyor |",
		"| findings reported | 3 | 2 |",
		"| real / nit / false alarm | 2 / 1 / 0 | 1 / 0 / 1 |",
		"| defects found (of those found by anyone in the PRs it reviewed) | 2 of 2 (100%) | 1 of 2 (50%) |",
		"| defects only this reviewer found | 1 | 0 |",
		"| known bugs caught | 1 of 1 | 1 of 1 |",
		"surveyor's verifier refuted 1 findings: 0 false alarms and 0 nits correctly dropped, 1 real findings lost",
		"| #7 | `a.go:1` | bug C | yes | refuted |",
		"#7 `a.go:1` wrong B",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report lacks %q\n%s", want, got)
		}
	}
}

func TestPRAgentFindings(t *testing.T) {
	var out prAgentOutput
	if err := json.Unmarshal([]byte(`{"review":{"key_issues_to_review":[
		{"relevant_file":"a.go","issue_header":"Possible Bug","issue_content":"nil map write","start_line":12,"end_line":14}],
		"security_concerns":"No\n"},"usage":{"prompt_tokens":10,"completion_tokens":2}}`), &out); err != nil {
		t.Fatal(err)
	}
	fs := out.findings()
	if len(fs) != 1 || fs[0].File != "a.go" || fs[0].Line != 12 || fs[0].Category != "possible-bug" ||
		fs[0].Summary != "Possible Bug: nil map write" || fs[0].Severity != review.SeverityImportant {
		t.Errorf("findings = %+v", fs)
	}
	out.Review.Security = "Sensitive information exposure: the token is logged."
	if fs := out.findings(); len(fs) != 2 || fs[1].Category != "security" {
		t.Errorf("a security concern should become a finding: %+v", fs)
	}
}

func TestParseCodeRabbit(t *testing.T) {
	out := strings.Join([]string{
		`{"type":"review_context","baseCommit":"abc"}`,
		`{"type":"heartbeat","status":"reviewing"}`,
		`{"type":"finding","severity":"major","fileName":"a.go","startLine":5,"title":"Nil map","comment":"writes to a nil map"}`,
		`{"type":"finding","severity":"minor","fileName":"b.go","startLine":9,"title":"Typo","comment":"wording"}`,
		`{"type":"complete","status":"review_completed","findings":2,"reviewedFiles":["a.go","b.go"]}`,
	}, "\n")
	r, err := parseCodeRabbit([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Findings) != 2 || r.Findings[0].Severity != review.SeverityImportant || r.Findings[1].Severity != review.SeverityNit ||
		r.Findings[0].File != "a.go" || r.Findings[0].Line != 5 {
		t.Errorf("findings = %+v", r.Findings)
	}
	cov, text := crCoverage([]byte("a.go\x00b.go\x00c.go\x00go.sum\x00"), nil, r.Text)
	if !cov.DiffTruncated || text != "2 files reviewed; not reviewed: c.go" {
		t.Errorf("coverage = %+v, %q; want c.go missing and go.sum ignored", cov, text)
	}
	if _, err := parseCodeRabbit([]byte(`{"type":"complete","status":"action_required","message":"rate limited"}`)); err == nil ||
		!strings.Contains(err.Error(), "rate limited") {
		t.Errorf("an incomplete review should fail with its message: %v", err)
	}
	if _, err := parseCodeRabbit([]byte(`{"type":"heartbeat"}`)); err == nil {
		t.Error("output with no complete event should fail")
	}
}

func TestSurveyorModel(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "claude-sonnet-5-5"},
		{[]string{"--project", "p", "--model", "claude-opus-5-5"}, "claude-opus-5-5"},
		{[]string{"-model", "a", "--model=b"}, "b"},
		{[]string{"-model=c"}, "c"},
		{[]string{"--verify-model", "x"}, "claude-sonnet-5-5"},
	} {
		if got := surveyorModel(tc.args); got != tc.want {
			t.Errorf("surveyorModel(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

// TestReportKnownBugAcrossGroups: when the judge puts two reviewers'
// findings about one known bug in separate groups, both get the credit.
func TestReportKnownBugAcrossGroups(t *testing.T) {
	dir := t.TempDir()
	f := review.Finding{File: "a.go", Line: 1, Summary: "bug"}
	for _, err := range []error{
		writeJSON(filepath.Join(dir, "cases.json"), []Case{{Repo: "o/r", Number: 3}}),
		writeJSON(resultPath(dir, 3, "surveyor"), Run{Reviewer: "surveyor", Findings: []review.Finding{f}}),
		writeJSON(resultPath(dir, 3, "claude-code"), Run{Reviewer: "claude-code", Findings: []review.Finding{f}}),
		writeJSON(filepath.Join(caseDir(dir, 3), "judge.json"), Judged{PR: 3, Reviewers: []string{"surveyor", "claude-code"},
			KnownBugs: []KnownBug{{IntroducingPR: 3, FixPR: 4, Description: "bug"}},
			Judgements: []Judgement{
				{ID: "F1", Reviewer: "surveyor", Finding: f, Label: "real", Group: "F1", KnownBug: 0},
				{ID: "F2", Reviewer: "claude-code", Finding: f, Label: "real", Group: "F2", KnownBug: 0},
			}}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	var out, errOut bytes.Buffer
	if err := cmdReport([]string{"--dir", dir}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| known bugs caught | 1 of 1 | 1 of 1 |", "| #3 | #4 | bug | caught | caught |"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q\n%s", want, out.String())
		}
	}
}

func TestParseCodeRabbitRateLimit(t *testing.T) {
	_, err := parseCodeRabbit([]byte(`{"type":"error","errorType":"rate_limit","message":"Rate limit exceeded","metadata":{"waitTime":"14 minutes and 45 seconds"}}`))
	var rl errRateLimited
	if !errors.As(err, &rl) || rl.wait != 14*time.Minute+45*time.Second {
		t.Errorf("err = %v; want a rate limit asking for 14m45s", err)
	}
	if got := parseWait("1 hour and 2 minutes"); got != time.Hour+2*time.Minute {
		t.Errorf("parseWait = %v", got)
	}
}

func TestCRCoverage(t *testing.T) {
	// A name with a space stays one file.
	cov, text := crCoverage([]byte("my file.go\x00a.go\x00"), nil, "my file.go\na.go")
	if cov == nil || cov.DiffTruncated || text != "2 files reviewed" {
		t.Errorf("coverage = %+v, %q; want complete", cov, text)
	}
	// A failed lookup leaves coverage unknown, not complete.
	cov, text = crCoverage(nil, errors.New("git diff: bad object"), "a.go")
	if cov != nil || text != "1 files reviewed; changed files unknown: git diff: bad object" {
		t.Errorf("coverage = %+v, %q; want unknown", cov, text)
	}
}

func TestJudgeReviewers(t *testing.T) {
	names, opt := judgeReviewers("surveyor, claude-code,surveyor", "surveyor,coderabbit,,coderabbit")
	if strings.Join(names, ",") != "surveyor,claude-code" || strings.Join(opt, ",") != "coderabbit" {
		t.Errorf("judgeReviewers = %q, %q; want each reviewer once", names, opt)
	}
}

// TestCheckoutSerialized: reviewers of one case share its checkout, so
// concurrent checkouts of one case must not overlap.
func TestCheckoutSerialized(t *testing.T) {
	var mu sync.Mutex
	active, most, calls := 0, 0, 0
	old := fetchCheckout
	t.Cleanup(func() { fetchCheckout = old })
	fetchCheckout = func(_ context.Context, _ string, _ Case, src string) error {
		mu.Lock()
		active++
		calls++
		most = max(most, active)
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		active--
		mu.Unlock()
		return nil
	}
	dir := t.TempDir()
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := checkout(context.Background(), dir, "", Case{Number: 1, HeadSHA: "abc"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if calls != 4 || most != 1 {
		t.Errorf("%d checkouts, %d at once; want 4, one at a time", calls, most)
	}
}

// TestPRAgentIgnoresCheckoutModules: a pr_agent package in the PR's
// checkout must not run in place of the installed PR-Agent.
func TestPRAgentIgnoresCheckoutModules(t *testing.T) {
	if exec.Command("python3", "-P", "-c", "").Run() != nil {
		t.Skip("needs python3 3.11 or later")
	}
	src := t.TempDir()
	marker := filepath.Join(t.TempDir(), "ran")
	if err := os.MkdirAll(filepath.Join(src, "pr_agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"__init__.py": "",
		"cli.py":      "open(" + strconv.Quote(marker) + ", 'w').close()\n",
	} {
		if err := os.WriteFile(filepath.Join(src, "pr_agent", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := prAgentCommand(context.Background(), "python3", src, "d", "j", "m")
	_ = cmd.Run() // fails where PR-Agent is not installed; that is fine
	if exists(marker) {
		t.Error("the checkout's pr_agent package ran")
	}
}

// TestReportNotReviewed: a reviewer that ran on only some PRs is marked
// "not reviewed" on the others, not "missed" or "0 real of 0"; cells stay
// on one line and descriptions are not cut.
func TestReportNotReviewed(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("word ", 60) + "end"
	f := review.Finding{File: "a.go\n", Line: 1, Summary: long}
	for _, err := range []error{
		writeJSON(filepath.Join(dir, "cases.json"), []Case{{Repo: "o/r", Number: 3}, {Repo: "o/r", Number: 5}}),
		writeJSON(resultPath(dir, 3, "surveyor"), Run{Reviewer: "surveyor", Findings: []review.Finding{f}}),
		writeJSON(resultPath(dir, 5, "surveyor"), Run{Reviewer: "surveyor"}),
		writeJSON(resultPath(dir, 5, "coderabbit"), Run{Reviewer: "coderabbit"}),
		writeJSON(filepath.Join(caseDir(dir, 3), "judge.json"), Judged{PR: 3, Reviewers: []string{"surveyor"},
			KnownBugs:  []KnownBug{{IntroducingPR: 3, FixPR: 4, Description: long}},
			Judgements: []Judgement{{ID: "F1", Reviewer: "surveyor", Finding: f, Label: "real", Group: "F1", KnownBug: 0}}}),
		writeJSON(filepath.Join(caseDir(dir, 5), "judge.json"), Judged{PR: 5, Reviewers: []string{"surveyor", "coderabbit"}}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	var out, errOut bytes.Buffer
	if err := cmdReport([]string{"--dir", dir}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"| #3 | #4 | " + long + " | not reviewed | caught |",
		"| #3 |  | not reviewed | 1 real of 1, $0.00, 0s |",
		"| #5 |  | 0 real of 0, $0.00, 0s | 0 real of 0, $0.00, 0s |",
		"| #3 | `a.go:1` | " + long + " (known bug) | not reviewed | yes |",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q\n%s", want, out.String())
		}
	}
}

// TestJudgePromptIsBlind: the judge must not see fields whose vocabulary
// identifies the reviewer.
func TestJudgePromptIsBlind(t *testing.T) {
	j := &Judged{Judgements: []Judgement{{ID: "F1", Reviewer: "pr-agent",
		Finding: review.Finding{File: "a.go", Line: 3, Severity: review.SeverityImportant, Category: "possible-bug", Summary: "s", FailureScenario: "f"}}}}
	p := judgePrompt(review.PullRequest{Repo: "o/r", Number: 1}, j, nil)
	for _, leak := range []string{"possible-bug", "important", "pr-agent"} {
		if strings.Contains(p, leak) {
			t.Errorf("judge prompt contains %q:\n%s", leak, p)
		}
	}
	if !strings.Contains(p, "F1. a.go:3") {
		t.Errorf("judge prompt lacks the finding:\n%s", p)
	}
}

// TestAuditSampleKeepsRepos: the same PR number in two repositories is two
// cases, sampled and keyed apart.
func TestAuditSampleKeepsRepos(t *testing.T) {
	var dirs []string
	for _, repo := range []string{"o/one", "o/two"} {
		dir := t.TempDir()
		if err := writeJSON(filepath.Join(dir, "cases.json"), []Case{{Repo: repo, Number: 12, HeadSHA: "h"}}); err != nil {
			t.Fatal(err)
		}
		j := Judged{PR: 12, Judgements: []Judgement{{Reviewer: "surveyor", Label: "real",
			Finding: review.Finding{File: "a.go", Line: 1, Summary: "same words"}}}}
		if err := writeJSON(filepath.Join(caseDir(dir, 12), "judge.json"), j); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, dir)
	}
	items, err := auditSample(dirs, 10, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].item.Repo == items[1].item.Repo || auditKey(items[0].item) == auditKey(items[1].item) {
		t.Errorf("items = %+v; want one per repository, keyed apart", items)
	}
}

// TestResumeAudit: earlier results are kept only for the same verifier
// settings, and failed ones are retried.
func TestResumeAudit(t *testing.T) {
	done := []AuditItem{
		{Repo: "o/r", PR: 1, Verdict: "confirmed", Model: "m", Level: "medium"},
		{Repo: "o/r", PR: 2, Error: "boom", Model: "m", Level: "medium"},
	}
	keep, err := resumeAudit(done, "m", "medium")
	if err != nil || len(keep) != 1 || keep[0].PR != 1 {
		t.Errorf("same settings: kept %+v, %v; want the successful result", keep, err)
	}
	for _, tc := range [][2]string{{"other", "medium"}, {"m", "high"}} {
		if _, err := resumeAudit(done, tc[0], tc[1]); err == nil {
			t.Errorf("resuming with %s at %s: want an error", tc[0], tc[1])
		}
	}
	if _, err := resumeAudit([]AuditItem{{PR: 1, Verdict: "confirmed"}}, "m", "medium"); err == nil {
		t.Error("results without settings: want an error")
	}
}
