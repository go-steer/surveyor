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
	"net/url"
	"strconv"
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

// Reconciler finds pull request heads that need a review.
type Reconciler struct {
	Reviewer *Reviewer
	Server   *Server
	// Interval between passes. Default 5 minutes.
	Interval time.Duration
	// StaleAfter is how long a check may stay in progress before it is
	// taken to be lost. It must exceed Server.ReviewTimeout. Default 45m.
	StaleAfter time.Duration
	Log        *slog.Logger
	// Now defaults to time.Now; tests override it.
	Now func() time.Time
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
// it queued.
func (rc *Reconciler) Pass(ctx context.Context) (int, error) {
	installs, err := rc.Reviewer.App.Installations(ctx)
	if err != nil {
		return 0, fmt.Errorf("listing installations: %w", err)
	}
	queued := 0
	for _, inst := range installs {
		g, err := rc.Reviewer.client(ctx, inst)
		if err != nil {
			return queued, err
		}
		repos, err := g.installationRepos(ctx)
		if err != nil {
			return queued, err
		}
		for _, repo := range repos {
			prs, err := g.openPRs(ctx, repo)
			if err != nil {
				return queued, err
			}
			for _, pr := range prs {
				if pr.Draft {
					continue
				}
				runs, err := g.checkRuns(ctx, repo, pr.Head.SHA, rc.Reviewer.App.AppID)
				if err != nil {
					return queued, err
				}
				if why := rc.needsReview(runs); why != "" {
					j := Job{InstallationID: inst, Repo: repo, Number: pr.Number, HeadSHA: pr.Head.SHA,
						Author: pr.User.Login, UpdatedAt: pr.UpdatedAt}
					if rc.Server.EnqueueIfIdle(j) {
						rc.log().Info("reconcile queued a review", "repo", repo, "pr", pr.Number, "head", short(pr.Head.SHA), "why", why)
						queued++
					}
				}
			}
		}
	}
	return queued, nil
}

// needsReview says why a head's `surveyor` check runs call for a review,
// or "" when they don't. Only the newest run counts.
func (rc *Reconciler) needsReview(runs []checkRun) string {
	if len(runs) == 0 {
		return "no surveyor check"
	}
	latest := runs[0]
	for _, r := range runs[1:] {
		if r.StartedAt.After(latest.StartedAt) {
			latest = r
		}
	}
	now := time.Now
	if rc.Now != nil {
		now = rc.Now
	}
	stale := rc.StaleAfter
	if stale <= 0 {
		stale = 45 * time.Minute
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
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	StartedAt  time.Time `json:"started_at"`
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
// (appID): another App's check of the same name doesn't count.
func (g *gh) checkRuns(ctx context.Context, repo, sha, appID string) ([]checkRun, error) {
	q := url.Values{"check_name": {CheckName}, "per_page": {"100"}}
	if _, err := strconv.ParseInt(appID, 10, 64); err == nil {
		q.Set("app_id", appID)
	}
	var out struct {
		CheckRuns []checkRun `json:"check_runs"`
	}
	err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/commits/%s/check-runs?%s", repo, sha, q.Encode()), nil, &out)
	return out.CheckRuns, err
}
