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
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-steer/surveyor/internal/review"
)

// The CodeRabbit CLI reviews a local checkout: `coderabbit review --agent
// --deep --committed --base-commit <merge base>` in a worktree at the PR's
// head, with the repository's AGENTS.md passed as instructions. Its
// results differ from CodeRabbit's hosted PR bot (no PR description, for
// one), so they are reported as the CLI's. The CLI needs a full-history
// clone to find the merge base; one clone under D/coderabbit-repo serves
// every case, with a worktree per case.

func isCodeRabbit(name string) bool {
	return name == "coderabbit" || strings.HasPrefix(name, "coderabbit-")
}

// crRepoMu serializes git operations on the shared clone.
var crRepoMu sync.Mutex

func (rc *runConfig) crWorktree(ctx context.Context, c Case) (dir, mergeBase string, err error) {
	crRepoMu.Lock()
	defer crRepoMu.Unlock()
	repo := filepath.Join(rc.dir, "coderabbit-repo")
	git := func(args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...).Output()
		return strings.TrimSpace(string(out)), exitDetail(err)
	}
	if !exists(filepath.Join(repo, ".git")) {
		if out, err := exec.CommandContext(ctx, "git", "clone", "-q", "--filter=blob:none",
			"https://github.com/"+c.Repo, repo).CombinedOutput(); err != nil {
			return "", "", fmt.Errorf("clone: %w: %s", err, out)
		}
	}
	if _, err := git("fetch", "-q", "origin", fmt.Sprintf("+refs/pull/%d/head:refs/remotes/pr/%d", c.Number, c.Number)); err != nil {
		return "", "", fmt.Errorf("fetch PR head: %w", err)
	}
	if mergeBase, err = git("merge-base", c.BaseSHA, c.HeadSHA); err != nil {
		return "", "", fmt.Errorf("merge-base: %w", err)
	}
	dir = filepath.Join(caseDir(rc.dir, c.Number), "coderabbit-src")
	if head, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "HEAD").Output(); err == nil &&
		strings.TrimSpace(string(head)) == c.HeadSHA {
		return dir, mergeBase, nil
	}
	_, _ = git("worktree", "remove", "--force", dir)
	if _, err := git("worktree", "add", "-q", "--detach", dir, c.HeadSHA); err != nil {
		return "", "", fmt.Errorf("worktree: %w", err)
	}
	return dir, mergeBase, nil
}

type crEvent struct {
	Type          string   `json:"type"`
	Severity      string   `json:"severity"`
	FileName      string   `json:"fileName"`
	StartLine     int      `json:"startLine"`
	Title         string   `json:"title"`
	Comment       string   `json:"comment"`
	Status        string   `json:"status"`
	Outcome       string   `json:"outcome"`
	Message       string   `json:"message"`
	ReviewedFiles []string `json:"reviewedFiles"`
	ErrorType     string   `json:"errorType"`
	Metadata      struct {
		WaitTime string `json:"waitTime"`
	} `json:"metadata"`
}

// errRateLimited is a CodeRabbit rate limit; wait is how long it asked
// for, or 0 if it did not say.
type errRateLimited struct{ wait time.Duration }

func (e errRateLimited) Error() string { return fmt.Sprintf("rate limited (wait %s)", e.wait) }

// parseWait reads CodeRabbit's "14 minutes and 45 seconds".
func parseWait(s string) time.Duration {
	var d time.Duration
	f := strings.Fields(strings.ReplaceAll(s, " and ", " "))
	for i := 0; i+1 < len(f); i += 2 {
		n, err := strconv.Atoi(f[i])
		if err != nil {
			return 0
		}
		switch strings.TrimSuffix(f[i+1], "s") {
		case "hour":
			d += time.Duration(n) * time.Hour
		case "minute":
			d += time.Duration(n) * time.Minute
		case "second":
			d += time.Duration(n) * time.Second
		}
	}
	return d
}

func (rc *runConfig) runCodeRabbit(ctx context.Context, c Case, name string) (*Run, error) {
	src, mergeBase, err := rc.crWorktree(ctx, c)
	if err != nil {
		return nil, err
	}
	args := []string{"review", "--agent", "--committed", "--base-commit", mergeBase}
	if rc.crDeep {
		args = append(args, "--deep")
	}
	if exists(filepath.Join(src, "AGENTS.md")) {
		args = append(args, "-c", "AGENTS.md")
	}
	out := filepath.Join(caseDir(rc.dir, c.Number), name+".ndjson")
	start := time.Now()
	// The free tiers allow a few CLI reviews an hour: wait out a rate
	// limit rather than fail the case.
	for attempt := 0; ; attempt++ {
		var stdout, stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, "coderabbit", args...)
		cmd.WaitDelay = 30 * time.Second
		cmd.Dir, cmd.Stdout, cmd.Stderr = src, &stdout, &stderr
		runErr := cmd.Run()
		if err := os.WriteFile(out, stdout.Bytes(), 0o644); err != nil {
			return nil, err
		}
		r, perr := parseCodeRabbit(stdout.Bytes())
		if perr == nil && runErr == nil {
			r.Reviewer, r.Model, r.PR, r.RanAt = name, "coderabbit-cli", c.Number, start.UTC()
			r.Seconds = time.Since(start).Seconds()
			changed, err := exec.CommandContext(ctx, "git", "-C", src, "diff", "-z", "--name-only", mergeBase, c.HeadSHA).Output()
			r.Coverage, r.Text = crCoverage(changed, exitDetail(err), r.Text)
			return r, nil
		}
		detail := strings.TrimSpace(stderr.String())
		if perr != nil {
			detail = perr.Error() + "; " + detail
		}
		var rl errRateLimited
		if errors.As(perr, &rl) && attempt < rc.crRetries {
			wait := rc.crWait
			if rl.wait > 0 {
				wait = rl.wait + time.Minute
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
			}
			continue
		}
		return nil, fmt.Errorf("coderabbit: %v: %s", runErr, detail)
	}
}

// parseCodeRabbit reads `coderabbit review --agent` NDJSON. Severities
// critical and major count as important, the rest as nits.
func parseCodeRabbit(b []byte) (*Run, error) {
	r := &Run{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	done := false
	var reviewed []string
	for sc.Scan() {
		var ev crEvent
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "finding":
			sev := review.SeverityNit
			if ev.Severity == "critical" || ev.Severity == "major" {
				sev = review.SeverityImportant
			}
			r.Findings = append(r.Findings, review.Finding{File: ev.FileName, Line: ev.StartLine, Severity: sev,
				Category: ev.Severity, Summary: strings.TrimSpace(ev.Title), FailureScenario: strings.TrimSpace(ev.Comment)})
		case "error":
			if ev.ErrorType == "rate_limit" {
				return nil, errRateLimited{wait: parseWait(ev.Metadata.WaitTime)}
			}
			return nil, fmt.Errorf("coderabbit error %s: %s", ev.ErrorType, ev.Message)
		case "complete":
			if ev.Status != "review_completed" {
				return nil, fmt.Errorf("review ended %s (%s): %s", ev.Status, ev.Outcome, ev.Message)
			}
			done, reviewed = true, ev.ReviewedFiles
		}
	}
	if !done {
		return nil, fmt.Errorf("no complete event in coderabbit output")
	}
	r.Text = strings.Join(reviewed, "\n")
	return r, sc.Err()
}

// crCoverage compares the files CodeRabbit reviewed (one per line) with
// the files the PR changed (`git diff -z --name-only` output, which keeps
// names with spaces intact). Lockfiles and generated sums are expected to
// be skipped. If the changed files could not be listed (gitErr), coverage
// is left unknown: nil, not complete.
func crCoverage(changed []byte, gitErr error, reviewedText string) (*review.Coverage, string) {
	reviewed := map[string]bool{}
	for _, f := range splitLines(reviewedText) {
		reviewed[f] = true
	}
	text := strconv.Itoa(len(reviewed)) + " files reviewed"
	if gitErr != nil {
		return nil, text + "; changed files unknown: " + gitErr.Error()
	}
	var missing []string
	for _, f := range splitNUL(changed) {
		if !reviewed[f] && !strings.HasSuffix(f, ".sum") {
			missing = append(missing, f)
		}
	}
	cov := &review.Coverage{DiffTruncated: len(missing) > 0}
	if len(missing) > 0 {
		text += "; not reviewed: " + strings.Join(missing, ", ")
	}
	return cov, text
}

// splitNUL splits `git diff -z --name-only` output, which keeps names
// with spaces or unusual characters intact.
func splitNUL(b []byte) []string {
	var out []string
	for _, f := range strings.Split(string(b), "\x00") {
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}

func splitLines(s string) []string {
	var out []string
	for _, f := range strings.Split(s, "\n") {
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}
