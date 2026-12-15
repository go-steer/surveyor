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
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Modes. In shadow mode a complete review's check is neutral whatever it
// found. In enforce mode the check fails while any of surveyor's blocking
// threads on the pull request is open, so a person resolving a thread
// (after a fix, or with a reply saying why it doesn't apply) is what
// clears it. Both modes post COMMENT reviews: approval is a separate step
// (docs/DESIGN.md §6).
const (
	ModeShadow  = "shadow"
	ModeEnforce = "enforce"
)

// blockingMarker tags the first comment of a blocking finding's thread, so
// the gate can tell it from should-fix threads and from threads posted
// before enforce mode.
const blockingMarker = "<!-- surveyor blocking -->"

// gateMarker tags a check whose conclusion follows the open blocking
// threads; only such a check is re-evaluated when a thread is resolved or
// unresolved. A failed or incomplete review's check doesn't carry it: a
// re-run clears those.
const gateMarker = "<!-- surveyor gate=threads -->"

const gateLine = "\n\nOpen blocking threads: "

func (r *Reviewer) mode() string {
	if r.Mode == "" {
		return ModeShadow
	}
	return r.Mode
}

func (r *Reviewer) enforcing() bool { return r.Mode == ModeEnforce }

// openBlocking counts the App's unresolved blocking threads on a pull
// request.
func (r *Reviewer) openBlocking(ctx context.Context, g *gh, repo string, number int) (int, error) {
	threads, err := g.appThreads(ctx, repo, number, r.AppSlug)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range threads {
		if !t.Resolved && len(t.Comments) > 0 && strings.Contains(t.Comments[0].Body, blockingMarker) {
			n++
		}
	}
	return n, nil
}

// gate is the conclusion and output of a thread-gated check: out with its
// gate section (re)written for open blocking threads.
func gate(open int, out checkOutput) (string, checkOutput) {
	out.Summary = stripGate(out.Summary) + fmt.Sprintf("%s%d. Fix each blocking finding, or reply with why it doesn't apply, and resolve its thread; the check passes once none is open.\n%s", gateLine, open, gateMarker)
	switch open {
	case 0:
		out.Title = "No open blocking findings"
		return "success", out
	case 1:
		out.Title = "1 blocking finding open"
	default:
		out.Title = fmt.Sprintf("%d blocking findings open", open)
	}
	return "failure", out
}

// regate re-evaluates the head's thread-gated check against the open
// blocking threads: after a thread is resolved or unresolved, after a
// review completes the check (a thread event during the review found it
// in progress and was skipped), or after a final review (which posts no
// check of its own) adds threads. A check that is in progress or not
// thread-gated is left alone. floor is the fewest open threads to assume:
// those just posted, which the thread list may not show yet. adopt also
// gates a passing shadow-mode check (neutral, from a whole review), for a
// final review after the switch to enforce mode; failed and incomplete
// checks are never adopted. It returns the check as it stands after
// re-evaluation, or nil when it left the check alone.
func (r *Reviewer) regate(ctx context.Context, log *slog.Logger, g *gh, repo string, number, floor int, adopt bool) (*checkRun, error) {
	r.regateMu.Lock()
	defer r.regateMu.Unlock()
	head, err := g.prHead(ctx, repo, number)
	if err != nil {
		return nil, err
	}
	runs, err := g.checkRuns(ctx, repo, head, r.App.AppID, false)
	if err != nil || len(runs) == 0 {
		return nil, err
	}
	l := latestRun(runs)
	_, reviewed := parseMarker(l.Output.Summary)
	gated := strings.Contains(l.Output.Summary, gateMarker) || adopt && l.Conclusion == "neutral" && reviewed
	if l.Status != "completed" || !gated {
		return nil, nil
	}
	open, err := r.openBlocking(ctx, g, repo, number)
	if err != nil {
		return nil, err
	}
	conclusion, out := gate(max(open, floor), checkOutput{Title: l.Output.Title, Summary: l.Output.Summary})
	if conclusion == l.Conclusion && out.Title == l.Output.Title {
		r.syncApproval(ctx, log, g, repo, number, head, conclusion == "success")
		return &l, nil
	}
	log.Info("check re-evaluated", "repo", repo, "pr", number, "head", short(head), "open_blocking", open, "conclusion", conclusion)
	if err := g.finishCheck(ctx, repo, l.ID, conclusion, out); err != nil {
		return nil, err
	}
	l.Conclusion, l.Output.Title, l.Output.Summary = conclusion, out.Title, out.Summary
	r.syncApproval(ctx, log, g, repo, number, head, conclusion == "success")
	return &l, nil
}

// Regate handles a thread being resolved or unresolved: in enforce mode it
// re-evaluates the head's check. Other activity is ignored.
func (r *Reviewer) Regate(ctx context.Context, a Activity) error {
	if !r.enforcing() || a.Event != "pull_request_review_thread" || (a.Action != "resolved" && a.Action != "unresolved") || a.InstallationID == 0 {
		return nil
	}
	log := r.Log
	if log == nil {
		log = slog.Default()
	}
	// Retry a failed update: a lost one leaves the check wrong until the
	// reconciler's next pass repairs it.
	var err error
	for i, wait := range []time.Duration{0, 5 * time.Second, 20 * time.Second} {
		if i > 0 {
			select {
			case <-ctx.Done():
				return err
			case <-time.After(wait):
			}
		}
		var g *gh
		if g, err = r.client(ctx, a.InstallationID); err == nil {
			if _, err = r.regate(ctx, log, g, a.Repo, a.Number, 0, false); err == nil {
				return nil
			}
		}
		log.Warn("re-evaluating the check failed", "repo", a.Repo, "pr", a.Number, "attempt", i+1, "err", err)
	}
	return err
}

// enforcedUnthreaded is an enforce-mode check for a complete review that posted
// unthreaded blocking findings in its body (GitHub refused to place them):
// nothing can resolve those, so the check fails until a fix and a new
// review, or a re-run.
func enforcedUnthreaded(n int, out checkOutput) (string, checkOutput) {
	out.Title = "Blocking findings in the review body"
	out.Summary += fmt.Sprintf("\n\n%d blocking findings couldn't be posted as threads and are listed in the review body. Fix them and push, or re-run this check for a fresh review.", n)
	return "failure", out
}

// stripGate removes a check summary's gate section and marker.
func stripGate(summary string) string {
	if i := strings.Index(summary, gateLine); i >= 0 {
		return summary[:i]
	}
	return summary
}

// failHeadCheck fails the head for n blocking findings a final review
// couldn't post as threads. It creates a completed `surveyor` check run of
// its own rather than updating the existing one: that one may still be in
// progress (a re-run or re-delivery of the head), and the review running
// it would overwrite an update when it finishes. The newest run is the one
// GitHub counts. It carries no gate marker, so resolving threads doesn't
// clear it; a new review (a push or a re-run of this check) does.
func (r *Reviewer) failHeadCheck(ctx context.Context, log *slog.Logger, g *gh, repo string, number, n int) error {
	r.regateMu.Lock()
	defer r.regateMu.Unlock()
	head, err := g.prHead(ctx, repo, number)
	if err != nil {
		return err
	}
	conclusion, out := enforcedUnthreaded(n, checkOutput{
		Summary: fmt.Sprintf("A final review of %s found blocking findings it couldn't post as threads.\n%s", short(head), marker(KindFinal, head))})
	log.Info("head failed by a final review's unthreaded findings", "repo", repo, "pr", number, "head", short(head), "findings", n)
	// Retried: nothing repairs this later (the findings have no threads
	// for the reconciler to count).
	for i, wait := range r.updateDelays() {
		if i > 0 {
			select {
			case <-ctx.Done():
				return err
			case <-time.After(wait):
			}
		}
		if err = g.completedCheck(ctx, repo, number, head, conclusion, out); err == nil {
			r.syncApproval(ctx, log, g, repo, number, head, false)
			return nil
		}
		log.Warn("failing the head failed", "repo", repo, "pr", number, "attempt", i+1, "err", err)
	}
	return err
}

// completedCheck creates a completed `surveyor` check run on head. Like
// startCheck, it keeps the pull request's number in external_id for a
// re-run.
func (g *gh) completedCheck(ctx context.Context, repo string, number int, head, conclusion string, out checkOutput) error {
	return g.do(ctx, http.MethodPost, "/repos/"+repo+"/check-runs", map[string]any{
		"name": CheckName, "head_sha": head, "status": "completed", "conclusion": conclusion,
		"external_id": strconv.Itoa(number), "output": out,
	}, nil)
}

// updateDelays are the waits before each attempt of a check update that
// nothing would repair later.
func (r *Reviewer) updateDelays() []time.Duration {
	if r.UpdateDelays != nil {
		return r.UpdateDelays
	}
	return []time.Duration{0, 2 * time.Second, 10 * time.Second}
}

// priorWait is how long a head with an unchanged change waits for an
// earlier review of that change to finish publishing.
func (r *Reviewer) priorWait() time.Duration {
	if r.PriorWait > 0 {
		return r.PriorWait
	}
	return 3 * time.Minute
}

// pendingWithin is how recent an in-progress check must be to count as a
// review still running; an older one was lost (a killed pod).
const pendingWithin = 90 * time.Minute

// noChangeCheck is an enforce-mode check for a head whose change is the
// same as at m.Since: the earlier verdict carries over. If the review at
// m.Since failed or was incomplete, so is this one; otherwise the open
// blocking threads decide.
func (r *Reviewer) noChangeCheck(ctx context.Context, g *gh, j Job, checkID int64, m reviewMeta) (string, checkOutput, error) {
	out := noChangeSummary(m)
	// Every run, not just the latest: on a re-delivery of the same head
	// the latest is this delivery's own, in progress. An earlier review
	// still running (superseded, but finishing its publication) decides
	// the verdict, so wait for it; if it doesn't finish, fail closed.
	wait := r.priorWait()
	deadline := time.Now().Add(wait)
	var runs []checkRun
	for {
		var err error
		if runs, err = g.checkRuns(ctx, j.Repo, m.Since, r.App.AppID, true); err != nil {
			return "", out, err
		}
		pending := false
		for _, c := range runs {
			if c.ID != checkID && c.Status != "completed" && time.Since(c.StartedAt) < pendingWithin {
				pending = true
			}
		}
		if !pending {
			break
		}
		if time.Now().After(deadline) {
			out.Title = "An earlier review is still running: re-run this check"
			out.Summary = fmt.Sprintf("The change is the same as at %s, whose review hadn't finished after %s. Re-run this check once it has.\n%s",
				short(m.Since), wait, marker(KindIncremental, m.Head))
			return "failure", out, nil
		}
		select {
		case <-ctx.Done():
			return "", out, ctx.Err()
		case <-time.After(max(wait/18, time.Millisecond)):
		}
	}
	var prior []checkRun
	for _, c := range runs {
		if c.ID != checkID && c.Status == "completed" && c.Conclusion != "cancelled" {
			prior = append(prior, c)
		}
	}
	if len(prior) > 0 {
		if l := latestRun(prior); l.Conclusion == "failure" && !strings.Contains(l.Output.Summary, gateMarker) {
			out.Title = "The last review didn't pass: re-run this check"
			out.Summary = fmt.Sprintf("The change is the same as at %s, whose review failed or was incomplete (%q). Re-run this check for a fresh full review.\n%s",
				short(m.Since), l.Output.Title, marker(KindIncremental, m.Head))
			return "failure", out, nil
		}
	}
	open, err := r.openBlocking(ctx, g, j.Repo, j.Number)
	if err != nil {
		return "", out, err
	}
	conclusion, out := gate(open, out)
	return conclusion, out, nil
}

// prHead returns a pull request's head commit.
func (g *gh) prHead(ctx context.Context, repo string, number int) (string, error) {
	var out struct {
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), nil, &out)
	return out.Head.SHA, err
}
