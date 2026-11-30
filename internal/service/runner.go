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
	"strings"
	"sync"
	"time"

	adkmodel "google.golang.org/adk/v2/model"

	"github.com/go-steer/surveyor/internal/ghapp"
	"github.com/go-steer/surveyor/internal/review"
	"github.com/go-steer/surveyor/internal/route"
	"github.com/go-steer/surveyor/internal/source"
)

// Reviewer is the production Runner: it reviews a job's head with the
// engine and publishes in shadow mode.
type Reviewer struct {
	App *ghapp.Client
	// Finder and Verifier are opened models; Options carries everything
	// else (style, levels, pricing).
	Finder, Verifier adkmodel.LLM
	Options          review.Options
	// Lanes, when set, route each pull request (internal/route) and run
	// its lane's finder passes in place of Finder and Options.FinderStyle.
	Lanes map[string][]review.Pass
	// ModCache is a writable directory for the reviewed modules'
	// dependencies; empty skips dependency download.
	ModCache string
	Store    *Store
	// Authors, when non-empty, limits reviews to pull requests by these
	// logins: a quiet start for shadow mode.
	Authors map[string]bool
	// RetryDelays are the waits before each retry of a failed review; nil
	// means two retries, after 30 seconds and 2 minutes.
	RetryDelays []time.Duration
	// AppSlug is the App's login without "[bot]" (go-steer-surveyor). It
	// finds surveyor's earlier reviews for incremental re-reviews; empty
	// reviews every head in full.
	AppSlug string
	// GitHubAPI overrides https://api.github.com (tests).
	GitHubAPI string
	Log       *slog.Logger

	mu     sync.Mutex
	tokens map[int64]ghapp.Token
}

// token returns an installation token valid for at least ten minutes.
func (r *Reviewer) token(ctx context.Context, installation int64) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tokens == nil {
		r.tokens = map[int64]ghapp.Token{}
	}
	if t, ok := r.tokens[installation]; ok && t.ValidFor(10*time.Minute, time.Now()) {
		return t.Value, nil
	}
	t, err := r.App.InstallationToken(ctx, installation, ghapp.TokenOptions{})
	if err != nil {
		return "", fmt.Errorf("installation token: %w", err)
	}
	r.tokens[installation] = t
	return t.Value, nil
}

// client returns a GitHub client with a token valid for at least ten
// minutes from now. A review can outlast the token it started with, so
// each phase asks again.
func (r *Reviewer) client(ctx context.Context, installation int64) (*gh, error) {
	tok, err := r.token(ctx, installation)
	if err != nil {
		return nil, err
	}
	return &gh{token: tok, baseURL: r.GitHubAPI}, nil
}

// Run reviews one job and publishes the result. Errors after the check run
// exists are reported on the check, which stays neutral in shadow mode.
func (r *Reviewer) Run(ctx context.Context, j Job) (err error) {
	log := r.Log
	if log == nil {
		log = slog.Default()
	}
	g, err := r.client(ctx, j.InstallationID)
	if err != nil {
		return err
	}
	if len(r.Authors) > 0 {
		author := j.Author
		if author == "" {
			if author, err = g.prAuthor(ctx, j.Repo, j.Number); err != nil {
				return err
			}
		}
		if !r.Authors[strings.ToLower(author)] {
			log.Info("skipped: author not in the shadow-mode list", "repo", j.Repo, "pr", j.Number, "author", author)
			return nil
		}
		j.Author = author
	}

	// A final review posts no check run (checkID 0): it must not hold up a
	// pull request that is ready to merge.
	var checkID int64
	if j.Kind != KindFinal {
		if checkID, err = g.startCheck(ctx, j.Repo, j.Number, j.HeadSHA); err != nil {
			return err
		}
	}
	rec := Record{Repo: j.Repo, Number: j.Number, HeadSHA: j.HeadSHA, Author: j.Author, Mode: "shadow"}
	defer func() {
		// The job's context may be cancelled (a newer head); the final
		// updates still need to land.
		fin, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		if fg, ferr := r.client(fin, j.InstallationID); ferr == nil {
			g = fg
		} else {
			log.Warn("refreshing the installation token failed; finishing with the old one", "err", ferr)
		}
		rec.ReviewedAt = time.Now().UTC()
		switch {
		case superseded(ctx, err):
			// Report the cancellation itself, not whatever it interrupted
			// (a killed git fetch surfaces as "signal: killed").
			err = context.Canceled
			if checkID != 0 {
				r.finishCheckReliably(fin, log, g, j.Repo, checkID, "cancelled", cancelledOutput(ctx))
			}
			return
		case err != nil:
			if errors.Is(context.Cause(ctx), errTimedOut) {
				err = errTimedOut
			}
			rec.Error = err.Error()
			// A review that didn't happen must not count as one: the
			// check is required, so it fails until someone re-runs it.
			if checkID != 0 {
				r.finishCheckReliably(fin, log, g, j.Repo, checkID, "failure", checkOutput{Title: "Review failed: re-run this check",
					Summary: "surveyor could not finish this review: " + err.Error() + "\n\nRe-run this check to try again."})
			}
		}
		if perr := r.Store.put(fin, rec); perr != nil {
			log.Error("results upload failed", "err", perr)
		}
	}()

	var (
		res *review.Result
		p   review.PullRequest
		m   reviewMeta
	)
	delays := r.retryDelays()
	err = retry(ctx, delays, func() error {
		var aerr error
		res, p, m, aerr = r.attempt(ctx, log, j)
		return aerr
	}, func(attempt int, aerr error) {
		// The check stays in progress across attempts, so a transient
		// failure (a model rate limit, a GitHub hiccup) never shows as a
		// failed review.
		log.Warn("review attempt failed; retrying", "repo", j.Repo, "pr", j.Number, "attempt", attempt, "err", aerr)
		if pg, perr := r.client(ctx, j.InstallationID); perr == nil && checkID != 0 {
			_ = pg.progressCheck(ctx, j.Repo, checkID, checkOutput{
				Title:   fmt.Sprintf("Retrying (attempt %d of %d)", attempt+1, len(delays)+1),
				Summary: "The previous attempt failed: " + aerr.Error()})
		}
	})
	// A failed review keeps its lane and kind too.
	rec.Route, rec.Kind, rec.Since = m.Lane, m.Kind, m.Since
	if err != nil {
		return err
	}
	rec.Result, rec.Outcome = res, res.Outcome()
	return r.publish(ctx, log, j, checkID, res, p.Diff, m)
}

// finishCheckReliably completes a check run, retrying a failed update
// within ctx: a check left in progress blocks the merge until the
// reconciler takes it for lost. A final failure is logged.
func (r *Reviewer) finishCheckReliably(ctx context.Context, log *slog.Logger, g *gh, repo string, id int64, conclusion string, out checkOutput) {
	var err error
	for i, wait := range []time.Duration{0, 2 * time.Second, 10 * time.Second} {
		if i > 0 {
			select {
			case <-ctx.Done():
				log.Error("completing the check failed", "repo", repo, "check", id, "err", err)
				return
			case <-time.After(wait):
			}
		}
		if err = g.finishCheck(ctx, repo, id, conclusion, out); err == nil {
			return
		}
	}
	log.Error("completing the check failed", "repo", repo, "check", id, "conclusion", conclusion, "err", err)
}

// reviewMeta is what kind of review ran, and in which lane.
type reviewMeta struct {
	Kind  string // KindFull, KindIncremental or KindFinal
	Since string // the earlier head, for an incremental review
	Head  string
	Lane  *route.Decision // nil when the service doesn't route
}

// attempt fetches, plans (full or incremental), routes, checks out and
// reviews the job's head once.
func (r *Reviewer) attempt(ctx context.Context, log *slog.Logger, j Job) (*review.Result, review.PullRequest, reviewMeta, error) {
	m := reviewMeta{Kind: KindFull, Head: j.HeadSHA}
	g, err := r.client(ctx, j.InstallationID)
	if err != nil {
		return nil, review.PullRequest{}, m, err
	}
	src := &source.Client{Token: g.token, BaseURL: r.GitHubAPI}
	p, err := src.FetchPRAt(ctx, j.Repo, j.Number, j.HeadSHA)
	if err != nil {
		return nil, p, m, err
	}
	m.Head = p.HeadSHA
	inc, err := r.plan(ctx, g, src, j, p)
	if err != nil {
		return nil, p, m, err
	}
	switch {
	case j.Kind == KindFinal:
		m.Kind = KindFinal
	case inc != nil:
		m.Kind, m.Since = KindIncremental, inc.SinceSHA
	}
	opt := r.Options
	opt.Finder, opt.Verifier = r.Finder, r.Verifier
	if r.Lanes != nil {
		d, err := r.laneFor(ctx, log, src, p, m.Kind, inc)
		if err != nil {
			return nil, p, m, err
		}
		if opt.Passes = r.Lanes[d.Lane]; len(opt.Passes) == 0 {
			return nil, p, m, fmt.Errorf("lane %s has no finder passes", d.Lane)
		}
		m.Lane = &d
	}
	dir, err := source.TempDir()
	if err != nil {
		return nil, p, m, err
	}
	defer func() { _ = source.Clean(dir) }()
	rules, err := src.Checkout(ctx, j.Repo, p.BaseSHA, p.HeadSHA, dir)
	if err != nil {
		return nil, p, m, err
	}
	in := review.Input{PR: p, Workdir: dir, Rules: rules, Incremental: inc}
	if r.ModCache != "" {
		if ok, derr := source.DownloadGoModules(ctx, dir, r.ModCache); derr == nil && ok {
			in.ReadOnlyRoots = []string{r.ModCache}
		}
	}
	res, err := review.Review(ctx, in, opt)
	return res, p, m, err
}

// plan decides whether the job's head can be reviewed incrementally: the
// pull request has an earlier surveyor review whose head is an ancestor
// of this one. A forced full review (a check re-run, the deep label), a
// final review, a first review, a force-push or a rebase reviews the
// whole change (nil).
func (r *Reviewer) plan(ctx context.Context, g *gh, src *source.Client, j Job, p review.PullRequest) (*review.Incremental, error) {
	if j.Kind != "" || r.AppSlug == "" {
		return nil, nil
	}
	reviews, err := g.appReviews(ctx, j.Repo, j.Number, r.AppSlug)
	if err != nil {
		return nil, fmt.Errorf("listing earlier reviews: %w", err)
	}
	if len(reviews) == 0 {
		return nil, nil
	}
	last := reviews[len(reviews)-1]
	if last.CommitID == "" || last.CommitID == p.HeadSHA {
		return nil, nil
	}
	status, diff, err := src.Compare(ctx, j.Repo, last.CommitID, p.HeadSHA)
	if err != nil {
		return nil, fmt.Errorf("comparing with the last reviewed head: %w", err)
	}
	if status != "ahead" || strings.TrimSpace(diff) == "" {
		return nil, nil
	}
	threads, err := g.appThreads(ctx, j.Repo, j.Number, r.AppSlug)
	if err != nil {
		return nil, fmt.Errorf("reading earlier review threads: %w", err)
	}
	return &review.Incremental{SinceSHA: last.CommitID, Diff: diff, Prior: renderPrior(reviews, threads)}, nil
}

// laneFor routes a review by its kind. A full review routes the whole
// change. An incremental review routes only the new commits, and never
// runs deep: deep reviews belong to full reviews, so a busy pull request
// doesn't pay for one per push. A final review of a default-lane change
// runs deep, for a different set of models than the first review had.
func (r *Reviewer) laneFor(ctx context.Context, log *slog.Logger, src *source.Client, p review.PullRequest, kind string, inc *review.Incremental) (route.Decision, error) {
	switch kind {
	case KindIncremental:
		q := p
		q.Diff, q.Labels = inc.Diff, nil
		d, err := r.route(ctx, log, src, q)
		if err == nil && d.Lane == route.Deep {
			d.Lane = route.Default
			d.Reasons = append(d.Reasons, "incremental reviews run at most the default lane")
		}
		return d, err
	case KindFinal:
		d, err := r.route(ctx, log, src, p)
		if err == nil && d.Lane == route.Default {
			d.Lane = route.Deep
			d.Reasons = append(d.Reasons, "the final review of a default-lane change runs deep")
		}
		return d, err
	}
	return r.route(ctx, log, src, p)
}

// route picks the pull request's lane, with the routing config from its
// base commit. A config that doesn't parse is ignored, with a reason in
// the decision, rather than blocking the review: the built-in rules still
// apply.
func (r *Reviewer) route(ctx context.Context, log *slog.Logger, src *source.Client, p review.PullRequest) (route.Decision, error) {
	data, err := src.FileAt(ctx, p.Repo, p.BaseSHA, route.ConfigFile)
	if err != nil {
		return route.Decision{}, fmt.Errorf("reading %s: %w", route.ConfigFile, err)
	}
	cfg, cerr := route.ParseConfig(data)
	if cerr != nil {
		log.Warn("ignoring the routing config", "repo", p.Repo, "err", cerr)
		cfg = route.Config{}
	}
	d := route.Route(p.Diff, p.Labels, cfg)
	if cerr != nil {
		d.Reasons = append(d.Reasons, "ignored "+route.ConfigFile+": "+cerr.Error())
	}
	return d, nil
}

// retryDelays are the waits before each retry. Nil means the default: two
// retries, after 30 seconds and 2 minutes.
func (r *Reviewer) retryDelays() []time.Duration {
	if r.RetryDelays != nil {
		return r.RetryDelays
	}
	return []time.Duration{30 * time.Second, 2 * time.Minute}
}

// retry runs f, and again after each delay while it fails, unless the
// context ends (a newer head, a shutdown, the review's time limit).
// onRetry is told about each failure that will be retried.
func retry(ctx context.Context, delays []time.Duration, f func() error, onRetry func(attempt int, err error)) error {
	for attempt := 1; ; attempt++ {
		err := f()
		if err == nil || ctx.Err() != nil || attempt > len(delays) {
			return err
		}
		onRetry(attempt, err)
		t := time.NewTimer(delays[attempt-1])
		select {
		case <-ctx.Done():
			t.Stop()
			return err
		case <-t.C:
		}
	}
}

// publish posts the comment review and completes the check, with a token
// fetched now rather than the one the review started with.
func (r *Reviewer) publish(ctx context.Context, log *slog.Logger, j Job, checkID int64, res *review.Result, diff string, m reviewMeta) error {
	g, err := r.client(ctx, j.InstallationID)
	if err != nil {
		return err
	}
	// Always post, even with no findings: in shadow mode the review is how
	// people see that surveyor looked, and it puts surveyor in the PR's
	// Reviewers list the way any submitted review does.
	body, comments := buildReview(res, diff, m)
	if err := g.commentReview(ctx, j.Repo, j.Number, j.HeadSHA, body, comments); err != nil && len(comments) > 0 {
		// An inline comment GitHub won't place rejects the whole review;
		// post everything in the body instead.
		log.Warn("inline review rejected; posting in the body", "err", err)
		if err := g.commentReview(ctx, j.Repo, j.Number, j.HeadSHA, bodyWithInline(body, comments), nil); err != nil {
			return fmt.Errorf("posting the review: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("posting the review: %w", err)
	}
	if checkID == 0 {
		return nil
	}
	return g.finishCheck(ctx, j.Repo, checkID, checkConclusion(res), checkSummary(res, m))
}

// superseded reports whether a job ended because a newer head cancelled
// it. The job's context decides, not the error: cancelling interrupts
// subprocesses and requests, whose errors don't wrap context.Canceled.
func superseded(ctx context.Context, err error) bool {
	if err == nil || errors.Is(context.Cause(ctx), errTimedOut) {
		return false
	}
	return errors.Is(err, context.Canceled) || ctx.Err() != nil
}

// cancelledOutput is the check output for a cancelled job: interrupted by
// a shutdown, which a re-run of the check retries, or replaced by a newer
// delivery.
func cancelledOutput(ctx context.Context) checkOutput {
	if errors.Is(context.Cause(ctx), ErrShutdown) {
		return checkOutput{Title: "Interrupted", Summary: "surveyor restarted before this review finished. Re-run this check to review the commit."}
	}
	return checkOutput{Title: "Superseded", Summary: "A newer delivery for this pull request is being reviewed instead."}
}

// bodyWithInline folds inline comments into the review body, for when
// GitHub refuses to place them.
func bodyWithInline(body string, comments []reviewComment) string {
	var b strings.Builder
	b.WriteString(body)
	b.WriteString("\n### Blocking\n\n")
	for _, c := range comments {
		fmt.Fprintf(&b, "- `%s:%d` %s\n", c.Path, c.Line, strings.ReplaceAll(c.Body, "\n\n", " "))
	}
	return b.String()
}
