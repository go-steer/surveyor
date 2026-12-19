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
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The reconciler makes the required `surveyor` check self-healing. Webhooks
// can be missed (a delivery during a deploy, which GitHub doesn't retry)
// and reviews can be lost (a restart drops the in-memory queue), and either
// leaves a pull request unable to merge. GitHub is the source of truth:
// every few minutes, and at startup, the reconciler lists each
// installation's open, ready pull requests and queues a review for any
// whose head has no `surveyor` check, a check stuck in progress, or a
// check cancelled by a restart. It never interrupts a review in progress.
//
// It also queues the final review: once a pull request whose latest
// review was incremental has gone quiet (no new head for QuietAfter), one
// fresh full review of the whole change, which posts no check.

// Reconciler finds pull request heads that need a review.
type Reconciler struct {
	Reviewer *Reviewer
	Server   *Server
	// Interval between passes. Default 5 minutes.
	Interval time.Duration
	// StaleAfter is how long a check may stay in progress before it is
	// taken to be lost. It must exceed Server.ReviewTimeout. Default
	// ReviewTimeout plus 15m.
	StaleAfter time.Duration
	// QuietAfter is how long the head of a pull request whose latest
	// review was incremental must stay unchanged before its final review.
	// Default 30m; negative turns final reviews off.
	QuietAfter time.Duration
	Log        *slog.Logger
	// Now defaults to time.Now; tests override it.
	Now func() time.Time

	mu sync.Mutex
	// finals are the heads a final review was queued for, so a failed one
	// isn't retried every pass.
	finals map[string]bool
}

// Run passes immediately and then every Interval until ctx ends.
func (rc *Reconciler) Run(ctx context.Context) {
	every := rc.Interval
	if every <= 0 {
		every = 5 * time.Minute
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if n, err := rc.Pass(ctx); err != nil {
			rc.log().Error("reconcile pass failed", "err", err)
		} else {
			rc.log().Info("reconcile pass", "queued", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (rc *Reconciler) log() *slog.Logger {
	if rc.Log != nil {
		return rc.Log
	}
	return slog.Default()
}

// Pass checks every open pull request once and returns how many reviews
// it queued. A failure on one installation, repository or pull request
// doesn't stop the others: they are still checked, and the failures are
// returned together.
func (rc *Reconciler) Pass(ctx context.Context) (int, error) {
	installs, err := rc.Reviewer.App.Installations(ctx)
	if err != nil {
		return 0, fmt.Errorf("listing installations: %w", err)
	}
	queued := 0
	var errs []error
	for _, inst := range installs {
		if ctx.Err() != nil {
			return queued, ctx.Err()
		}
		g, err := rc.Reviewer.client(ctx, inst)
		if err != nil {
			errs = append(errs, fmt.Errorf("installation %d: %w", inst, err))
			continue
		}
		repos, err := g.installationRepos(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("installation %d: listing repositories: %w", inst, err))
			continue
		}
		for _, repo := range repos {
			if ctx.Err() != nil {
				return queued, ctx.Err()
			}
			if o := rc.Reviewer.Owner; o != "" && !ownedBy(repo, o) {
				rc.log().Warn("reconcile skipped a repository outside the App's owner", "repo", repo, "owner", o, "installation", inst)
				continue
			}
			prs, err := g.openPRs(ctx, repo)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: listing pull requests: %w", repo, err))
				continue
			}
			for _, pr := range prs {
				if pr.Draft {
					continue
				}
				q, err := rc.reconcilePR(ctx, g, inst, repo, pr)
				if err != nil {
					errs = append(errs, fmt.Errorf("%s#%d: %w", repo, pr.Number, err))
					continue
				}
				queued += q
			}
		}
	}
	return queued, errors.Join(errs...)
}

// reconcilePR queues a review for one pull request if it needs one, and
// reports how many it queued (0 or 1).
func (rc *Reconciler) reconcilePR(ctx context.Context, g *gh, inst int64, repo string, pr openPR) (int, error) {
	runs, err := g.checkRuns(ctx, repo, pr.Head.SHA, rc.Reviewer.App.AppID, false)
	if err != nil {
		return 0, err
	}
	// In enforce mode, repair a thread-gated check whose re-evaluation
	// was lost (a failed update after a thread was resolved), and decide
	// what follows on the check as it now stands: a check just turned to
	// failure doesn't lead to a final review. If the check's state is
	// unknown, no final review starts this pass.
	finalOK := true
	if rc.Reviewer.enforcing() && len(runs) > 0 {
		l := latestRun(runs)
		if l.Status == "completed" && !strings.Contains(l.Output.Summary, gateMarker) && l.Conclusion != "success" {
			// A failed review's check: retry withdrawing an approval
			// whose dismissal was lost.
			rc.Reviewer.syncApproval(ctx, rc.log(), g, repo, pr.Number, pr.Head.SHA, false)
		}
		if l.Status == "completed" && strings.Contains(l.Output.Summary, gateMarker) {
			now, err := rc.Reviewer.regate(ctx, rc.log(), g, repo, pr.Number, 0, false)
			switch {
			case err != nil:
				rc.log().Warn("re-evaluating the check failed", "repo", repo, "pr", pr.Number, "err", err)
				finalOK = false
			case now != nil:
				for i := range runs {
					if runs[i].ID == now.ID {
						runs[i] = *now
					}
				}
			}
		}
	}
	j := Job{App: rc.Reviewer.Name, InstallationID: inst, Repo: repo, Number: pr.Number, HeadSHA: pr.Head.SHA,
		Author: pr.User.Login, UpdatedAt: pr.UpdatedAt}
	why := rc.needsReview(runs)
	if why == "" && finalOK && rc.quietAfterIncremental(runs) && rc.claimFinal(repo, pr.Number, pr.Head.SHA) {
		done, err := rc.hasFinal(ctx, g, repo, pr.Number, pr.Head.SHA)
		if err != nil {
			rc.releaseFinal(repo, pr.Number, pr.Head.SHA) // decide again next pass
			return 0, err
		}
		if !done {
			worth, skip, err := rc.Reviewer.finalWorth(ctx, rc.log(), g, pr.Number, repo, pr.Head.SHA)
			if err != nil {
				rc.releaseFinal(repo, pr.Number, pr.Head.SHA)
				return 0, err
			}
			if worth {
				why, j.Kind = "quiet after incremental reviews: final review", KindFinal
			} else {
				// The claim stays: this head is decided.
				rc.log().Info("final review skipped", "repo", repo, "pr", pr.Number, "head", short(pr.Head.SHA), "why", skip)
			}
		}
	}
	if why != "" && rc.Server.EnqueueIfIdle(j) {
		rc.log().Info("reconcile queued a review", "repo", repo, "pr", pr.Number, "head", short(pr.Head.SHA), "why", why)
		return 1, nil
	}
	return 0, nil
}

// needsReview says why a head's `surveyor` check runs call for a review,
// or "" when they don't. Only the newest run counts.
func (rc *Reconciler) needsReview(runs []checkRun) string {
	if len(runs) == 0 {
		return "no surveyor check"
	}
	latest := latestRun(runs)
	now := time.Now
	if rc.Now != nil {
		now = rc.Now
	}
	stale := rc.StaleAfter
	if stale <= 0 {
		stale = rc.Server.reviewTimeout() + 15*time.Minute
	}
	switch {
	case latest.Status != "completed" && now().Sub(latest.StartedAt) > stale:
		return "check stuck in progress"
	case latest.Status == "completed" && latest.Conclusion == "cancelled":
		// On the current head, a cancelled check was interrupted (a
		// restart); "superseded" only happens to older heads.
		return "check was interrupted"
	}
	return ""
}

type openPR struct {
	Number    int       `json:"number"`
	Draft     bool      `json:"draft"`
	UpdatedAt time.Time `json:"updated_at"`
	Head      struct {
		SHA string `json:"sha"`
	} `json:"head"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
}

type checkRun struct {
	ID          int64     `json:"id"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
	Output      struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
	} `json:"output"`
}

func latestRun(runs []checkRun) checkRun {
	latest := runs[0]
	for _, r := range runs[1:] {
		if r.StartedAt.After(latest.StartedAt) {
			latest = r
		}
	}
	return latest
}

// quietAfterIncremental reports whether the head's latest check is a
// complete incremental review that finished at least QuietAfter ago.
func (rc *Reconciler) quietAfterIncremental(runs []checkRun) bool {
	if rc.QuietAfter < 0 || len(runs) == 0 {
		return false
	}
	quiet := rc.QuietAfter
	if quiet == 0 {
		quiet = 30 * time.Minute
	}
	now := time.Now
	if rc.Now != nil {
		now = rc.Now
	}
	l := latestRun(runs)
	kind, ok := parseMarker(l.Output.Summary)
	// A passing check: neutral in shadow mode, success in enforce mode. A
	// pull request held by blocking findings isn't ready for a final look.
	return ok && kind == KindIncremental && l.Status == "completed" && (l.Conclusion == "neutral" || l.Conclusion == "success") &&
		now().Sub(l.CompletedAt) >= quiet
}

// claimFinal records that this head's final review is being decided, and
// reports whether it was the first time.
func (rc *Reconciler) claimFinal(repo string, number int, head string) bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if rc.finals == nil {
		rc.finals = map[string]bool{}
	}
	k := fmt.Sprintf("%s#%d@%s", repo, number, head)
	if rc.finals[k] {
		return false
	}
	rc.finals[k] = true
	return true
}

func (rc *Reconciler) releaseFinal(repo string, number int, head string) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	delete(rc.finals, fmt.Sprintf("%s#%d@%s", repo, number, head))
}

// hasFinal reports whether surveyor already posted a final review of head
// (before a restart, say).
func (rc *Reconciler) hasFinal(ctx context.Context, g *gh, repo string, number int, head string) (bool, error) {
	reviews, err := g.appReviews(ctx, repo, number, rc.Reviewer.AppSlug)
	if err != nil {
		return false, err
	}
	for _, r := range reviews {
		if r.Kind == KindFinal && r.CommitID == head {
			return true, nil
		}
	}
	return false, nil
}

// installationRepos lists the repositories (owner/name) the installation
// token covers.
func (g *gh) installationRepos(ctx context.Context) ([]string, error) {
	var names []string
	for page := 1; ; page++ {
		var out struct {
			Repositories []struct {
				FullName string `json:"full_name"`
			} `json:"repositories"`
		}
		if err := g.do(ctx, http.MethodGet, fmt.Sprintf("/installation/repositories?per_page=100&page=%d", page), nil, &out); err != nil {
			return nil, err
		}
		for _, r := range out.Repositories {
			names = append(names, r.FullName)
		}
		if len(out.Repositories) < 100 {
			return names, nil
		}
	}
}

// openPRs lists a repository's open pull requests.
func (g *gh) openPRs(ctx context.Context, repo string) ([]openPR, error) {
	var all []openPR
	for page := 1; ; page++ {
		var out []openPR
		if err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls?state=open&per_page=100&page=%d", repo, page), nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out...)
		if len(out) < 100 {
			return all, nil
		}
	}
}

// checkRuns lists the `surveyor` check runs on a commit made by the App
// (appID): another App's check of the same name doesn't count. GitHub
// returns only the latest run unless all is set.
func (g *gh) checkRuns(ctx context.Context, repo, sha, appID string, all bool) ([]checkRun, error) {
	q := url.Values{"check_name": {CheckName}, "per_page": {"100"}}
	if all {
		q.Set("filter", "all")
	}
	if _, err := strconv.ParseInt(appID, 10, 64); err == nil {
		q.Set("app_id", appID)
	}
	var out struct {
		CheckRuns []checkRun `json:"check_runs"`
	}
	err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/commits/%s/check-runs?%s", repo, sha, q.Encode()), nil, &out)
	return out.CheckRuns, err
}
