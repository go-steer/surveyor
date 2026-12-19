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
	"strings"
	"sync"
	"time"

	adkmodel "google.golang.org/adk/v2/model"

	"github.com/go-steer/surveyor/internal/ghapp"
	"github.com/go-steer/surveyor/internal/review"
	"github.com/go-steer/surveyor/internal/route"
	"github.com/go-steer/surveyor/internal/rules"
	"github.com/go-steer/surveyor/internal/source"
)

// Reviewer is the production Runner: it reviews a job's head with the
// engine and publishes in shadow mode.
type Reviewer struct {
	App *ghapp.Client
	// Name is the App's name in the Apps config (HookApp.Name), recorded
	// with each review; empty with a single unnamed App.
	Name string
	// Owner, when set, is the only account whose repositories this App
	// reviews: anything else is refused, and the reconciler skips it.
	Owner string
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
	// Scorer, when set with Background, scores every published review's
	// findings with a decision model (ScorerModel) into the record, in
	// shadow: nothing acts on the scores yet.
	Scorer      Scorer
	ScorerModel string
	// Background runs work outside the review workers, with a context
	// that shutdown cancels (Server.Go); false means it won't.
	Background func(func(context.Context)) bool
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
	// FinalMinLines is how many lines must change after a whole-change
	// review before a quiet pull request gets a final review: 0 means
	// DefaultFinalMinLines, negative always.
	FinalMinLines int
	// Mode is ModeShadow (the default) or ModeEnforce: whether the check
	// gates on open blocking findings.
	Mode string
	// ApproveRepos lists the repositories (owner/name, lower case) where surveyor,
	// in enforce mode, approves a pull request whose check passed
	// (approve.go). Elsewhere its reviews only comment.
	ApproveRepos map[string]bool
	// PriorWait bounds how long an unchanged head waits for an earlier
	// review of its change to finish; 0 means 3 minutes.
	PriorWait time.Duration
	// UpdateDelays are the waits before each attempt of a check update
	// nothing repairs later; nil means 0, 2s and 10s.
	UpdateDelays []time.Duration
	// GitHubAPI overrides https://api.github.com (tests).
	GitHubAPI string
	Log       *slog.Logger

	mu     sync.Mutex
	tokens map[int64]ghapp.Token
	// regateMu serializes check re-evaluations, so two threads resolved
	// at once can't land their updates out of order.
	regateMu sync.Mutex

	// owned caches each head's owned-path verdict for approvals
	// (approve.go), so passing pull requests re-checked on every
	// reconcile pass don't fetch CODEOWNERS and their files each time.
	// noticed records which reasons for not approving were logged.
	ownedMu sync.Mutex
	owned   map[string]ownedVerdict
	noticed map[string]time.Time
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
	if r.Owner != "" && !ownedBy(j.Repo, r.Owner) {
		return fmt.Errorf("%s is outside %s, the App's owner", j.Repo, r.Owner)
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
		// The head's check is in progress again, so no approval
		// stands: neither one of an earlier push, nor one of this head
		// from before a re-run.
		r.syncApproval(ctx, log, g, j.Repo, j.Number, j.HeadSHA, false)
	}
	rec := Record{App: r.Name, Repo: j.Repo, Number: j.Number, HeadSHA: j.HeadSHA, Author: j.Author, Mode: r.mode()}
	// afterRecord, when set, runs once the record is written, with its
	// generation (shadow scoring, which adds to it).
	var afterRecord func(Record, int64)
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
				r.syncApproval(fin, log, g, j.Repo, j.Number, j.HeadSHA, false)
			}
		}
		gen, perr := r.Store.putRecord(fin, rec, 0)
		if perr != nil {
			log.Error("results upload failed", "err", perr)
		}
		if err == nil && perr == nil && gen != 0 && afterRecord != nil {
			afterRecord(rec, gen)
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
	if m.NoChange {
		log.Info("no change since the last review", "repo", j.Repo, "pr", j.Number, "since", short(m.Since))
		if checkID == 0 {
			return nil
		}
		if r.enforcing() {
			conclusion, out, err := r.noChangeCheck(ctx, g, j, checkID, m)
			if err != nil {
				return err
			}
			if err := g.finishCheck(ctx, j.Repo, checkID, conclusion, out); err != nil {
				return err
			}
			r.settleApproval(ctx, log, g, j, out, 0)
			return nil
		}
		return g.finishCheck(ctx, j.Repo, checkID, "neutral", noChangeSummary(m))
	}
	rec.Result, rec.Outcome = res, res.Outcome()
	if err := r.publish(ctx, log, j, checkID, res, p.Diff, m); err != nil {
		return err
	}
	if r.Scorer != nil && r.Background != nil {
		afterRecord = func(rec Record, gen int64) { r.scoreLater(log, rec, gen, p) }
	}
	return nil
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
	// NoChange marks an incremental review with nothing to review: the
	// change's own patches are as they were at Since.
	NoChange bool
	// Enforce is set for publishing in enforce mode.
	Enforce bool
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
		if inc.Diff == "" {
			m.NoChange = true // a rebase that left the change alone
			return nil, p, m, nil
		}
	}
	opt := r.Options
	opt.Finder, opt.Verifier = r.Finder, r.Verifier
	if r.Lanes != nil {
		d, err := r.laneFor(ctx, log, g, src, p, m.Kind, inc)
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
	if in.Codified, err = r.loadRules(ctx, log, src, j.Repo); err != nil {
		return nil, p, m, err
	}
	if r.ModCache != "" {
		if ok, derr := source.DownloadGoModules(ctx, dir, r.ModCache); derr == nil && ok {
			in.ReadOnlyRoots = []string{r.ModCache}
		}
	}
	res, err := review.Review(ctx, in, opt)
	return res, p, m, err
}

// plan decides whether the job's head can be reviewed incrementally,
// against the pull request's latest surveyor review. What changed is
// judged by the change's own patches (route.Changed), so a rebase, a
// force-push or a merge from the base branch doesn't force a full review,
// and one that changes nothing in the change itself leaves nothing to
// review: an Incremental with an empty Diff. So does a head surveyor
// already reviewed (a reopened pull request, an interrupted check whose
// review was posted). A forced full review (a check re-run, the deep
// label), a final review, a first review, or an earlier head GitHub no
// longer has reviews the whole change (nil).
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
	if last.CommitID == "" {
		return nil, nil
	}
	if last.CommitID == p.HeadSHA {
		return &review.Incremental{SinceSHA: last.CommitID}, nil
	}
	ch, err := changedSince(ctx, src, p, last.CommitID)
	if gone(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("comparing with the last reviewed head: %w", err)
	}
	inc := &review.Incremental{SinceSHA: last.CommitID, Diff: ch.Diff, Rebased: true}
	if ch.Empty() {
		return inc, nil
	}
	// When the new commits follow the reviewed head and merge nothing in,
	// show just their changes to those files, dropped files included.
	// Otherwise (a rebase, a force-push, a merge from the base branch)
	// show the changed files' whole current changes: commits from
	// elsewhere would mix into the new commits' diff. A file the change
	// dropped has no current change to show, so then review in full.
	if cmp, err := src.Compare(ctx, j.Repo, last.CommitID, p.HeadSHA); err == nil && cmp.Status == "ahead" && !cmp.Merge {
		inc.Diff, inc.Rebased = pickFiles(cmp.Diff, ch), false
	} else if len(ch.Dropped) > 0 {
		return nil, nil
	}
	if inc.Diff == "" {
		return nil, nil // changed, but no diff to show
	}
	threads, err := g.appThreads(ctx, j.Repo, j.Number, r.AppSlug)
	if err != nil {
		return nil, fmt.Errorf("reading earlier review threads: %w", err)
	}
	inc.Prior = renderPrior(reviews, threads)
	return inc, nil
}

// changedSince is how p's change differs from the change as it stood at
// commit since (route.Changed).
func changedSince(ctx context.Context, src *source.Client, p review.PullRequest, since string) (route.Interdiff, error) {
	before, err := src.Diff(ctx, p.Repo, p.BaseSHA, since)
	if err != nil {
		return route.Interdiff{}, err
	}
	return route.Changed(before, p.Diff), nil
}

// pickFiles is the new commits' diff (step) cut to the changed and
// dropped files; a changed file the step lacks keeps its whole current
// change.
func pickFiles(step string, ch route.Interdiff) string {
	steps := map[string]string{}
	for _, f := range route.SplitDiff(step) {
		steps[f.Path] = f.Text
	}
	var b strings.Builder
	for _, f := range route.SplitDiff(ch.Diff) {
		if t, ok := steps[f.Path]; ok {
			b.WriteString(t)
		} else {
			b.WriteString(f.Text)
		}
	}
	for _, p := range ch.Dropped {
		b.WriteString(steps[p])
	}
	return b.String()
}

// gone reports whether GitHub can't produce a diff: an earlier head it no
// longer has (404), or a diff too large to serve (406, 422).
func gone(err error) bool {
	var he *source.HTTPError
	return errors.As(err, &he) && (he.Status == http.StatusNotFound || he.Status == http.StatusNotAcceptable || he.Status == http.StatusUnprocessableEntity)
}

// laneFor routes a review by its kind. A full review routes the whole
// change. An incremental review routes only what changed, and never runs
// deep: deep reviews belong to whole-change reviews, so a busy pull
// request doesn't pay for one per push. A final review routes what
// changed since the last whole-change review: deep only when that
// touches a sensitive path or is large, else default.
func (r *Reviewer) laneFor(ctx context.Context, log *slog.Logger, g *gh, src *source.Client, p review.PullRequest, kind string, inc *review.Incremental) (route.Decision, error) {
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
		d, err := r.finalRoute(ctx, log, g, src, p)
		if err == nil && d.Lane == route.Light {
			d.Lane = route.Default
		}
		return d, err
	}
	return r.route(ctx, log, src, p)
}

// finalRoute routes what changed since the pull request's last
// whole-change review (routeSince).
func (r *Reviewer) finalRoute(ctx context.Context, log *slog.Logger, g *gh, src *source.Client, p review.PullRequest) (route.Decision, error) {
	whole, err := r.lastWhole(ctx, g, p.Repo, p.Number)
	if err != nil {
		return route.Decision{}, err
	}
	return r.routeSince(ctx, log, src, p, whole)
}

// lastWhole is the head of the pull request's last whole-change (full or
// final) surveyor review, or "".
func (r *Reviewer) lastWhole(ctx context.Context, g *gh, repo string, number int) (string, error) {
	reviews, err := g.appReviews(ctx, repo, number, r.AppSlug)
	if err != nil {
		return "", fmt.Errorf("listing earlier reviews: %w", err)
	}
	whole := ""
	for _, rv := range reviews {
		if (rv.Kind == KindFull || rv.Kind == KindFinal) && rv.CommitID != "" {
			whole = rv.CommitID
		}
	}
	return whole, nil
}

// routeSince routes what changed in p since its change at commit whole;
// with no such commit, or one GitHub no longer has, the whole change. Its
// Lines say how much changed.
func (r *Reviewer) routeSince(ctx context.Context, log *slog.Logger, src *source.Client, p review.PullRequest, whole string) (route.Decision, error) {
	if whole == "" {
		return r.route(ctx, log, src, p)
	}
	ch, err := changedSince(ctx, src, p, whole)
	if gone(err) {
		return r.route(ctx, log, src, p)
	}
	if err != nil {
		return route.Decision{}, fmt.Errorf("comparing with the last whole review: %w", err)
	}
	// Route the lines that changed since, not the changed files' whole
	// patches: one line added to a long patch is one line.
	q := p
	q.Diff, q.Labels = ch.Delta, nil
	d, err := r.route(ctx, log, src, q)
	d.Reasons = append([]string{fmt.Sprintf("final review; %d lines changed since the whole-change review of %s", d.Lines, short(whole))}, d.Reasons...)
	return d, err
}

// DefaultFinalMinLines is how many lines (outside docs, tests and
// generated files) must change after a whole-change review before a quiet
// pull request gets a final review.
const DefaultFinalMinLines = 50

// finalWorth decides whether a quiet pull request's head gets its final
// review: only when enough changed since its last whole-change review.
// Smaller changes had their incremental reviews. The reason says why not.
func (r *Reviewer) finalWorth(ctx context.Context, log *slog.Logger, g *gh, number int, repo, head string) (bool, string, error) {
	min := r.FinalMinLines
	if min == 0 {
		min = DefaultFinalMinLines
	}
	if min < 0 {
		return true, "", nil
	}
	whole, err := r.lastWhole(ctx, g, repo, number)
	switch {
	case err != nil:
		return false, "", err
	case whole == "":
		return true, "", nil
	case whole == head:
		return false, "this head already had a whole-change review", nil
	}
	src := &source.Client{Token: g.token, BaseURL: r.GitHubAPI}
	p, err := src.FetchPRAt(ctx, repo, number, head)
	if err != nil {
		return false, "", err
	}
	d, err := r.routeSince(ctx, log, src, p, whole)
	if err != nil {
		return false, "", err
	}
	if d.Lines < min {
		return false, fmt.Sprintf("%d lines changed since the last whole-change review, under %d", d.Lines, min), nil
	}
	return true, "", nil
}

// route picks the pull request's lane, with the routing config from the
// default branch tip: a pull request can't reroute itself, and one
// branched long ago is routed by today's config. A config that doesn't parse is ignored, with a reason in
// the decision, rather than blocking the review: the built-in rules still
// apply.
func (r *Reviewer) route(ctx context.Context, log *slog.Logger, src *source.Client, p review.PullRequest) (route.Decision, error) {
	data, err := src.FileAt(ctx, p.Repo, "", route.ConfigFile)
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

// loadRules reads the review rules, principles and playbook from the
// default branch (package rules). Problems with the files are logged, not
// fatal; failing to read them fails the review, which is retried.
func (r *Reviewer) loadRules(ctx context.Context, log *slog.Logger, src *source.Client, repo string) (*rules.Set, error) {
	set, err := rules.Load(ctx, src, repo)
	if err != nil {
		return nil, fmt.Errorf("loading review rules: %w", err)
	}
	for _, w := range set.Warnings {
		log.Warn("review rules", "repo", repo, "problem", w)
	}
	return set, nil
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
	// From here on the job's cancellation (a newer head) is ignored: the
	// finished review is posted and its check completed, so a cancelled
	// check always means no review was posted. (A head with the same
	// change carries the posted verdict over, which a cancelled check
	// would lose.)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	// Always post, even with no findings: in shadow mode the review is how
	// people see that surveyor looked, and it puts surveyor in the PR's
	// Reviewers list the way any submitted review does.
	m.Enforce = r.enforcing()
	body, comments := buildReview(res, diff, m)
	threaded := 0 // blocking findings posted as threads
	for _, c := range comments {
		if strings.Contains(c.Body, blockingMarker) {
			threaded++
		}
	}
	if err := g.commentReview(ctx, j.Repo, j.Number, j.HeadSHA, body, comments); err != nil && len(comments) > 0 {
		// An inline comment GitHub won't place rejects the whole review;
		// post everything in the body instead.
		log.Warn("inline review rejected; posting in the body", "err", err)
		if err := g.commentReview(ctx, j.Repo, j.Number, j.HeadSHA, bodyWithInline(body, comments), nil); err != nil {
			return fmt.Errorf("posting the review: %w", err)
		}
		threaded = 0
	} else if err != nil {
		return fmt.Errorf("posting the review: %w", err)
	}
	if err := r.finishPublished(ctx, log, g, j, checkID, res, m, threaded); err != nil {
		return postedError{err}
	}
	return nil
}

// postedError is a failure after the review was posted: the check fails
// ("Review failed") rather than ending as cancelled, even if the job was
// cancelled meanwhile.
type postedError struct{ err error }

func (e postedError) Error() string { return e.err.Error() }
func (e postedError) Unwrap() error { return e.err }

// finishPublished completes the check of a posted review; for a final
// review, which has no check of its own, it updates the head's check.
func (r *Reviewer) finishPublished(ctx context.Context, log *slog.Logger, g *gh, j Job, checkID int64, res *review.Result, m reviewMeta, threaded int) error {
	if !m.Enforce {
		if checkID == 0 {
			return nil
		}
		return g.finishCheck(ctx, j.Repo, checkID, checkConclusion(res), checkSummary(res, m))
	}
	if checkID == 0 {
		// A final review's new threads hold the head's check too, and
		// so do blocking findings it couldn't post as threads. That
		// holds for an incomplete final review as well; its
		// incompleteness alone doesn't fail a check a whole review
		// already passed. It may gate a passing shadow-mode check.
		if n := len(res.Blocking()) - threaded; n > 0 {
			return r.failHeadCheck(ctx, log, g, j.Repo, j.Number, n)
		}
		_, err := r.regate(ctx, log, g, j.Repo, j.Number, threaded, true)
		return err
	}
	conclusion, out := checkConclusion(res), checkSummary(res, m)
	switch {
	case !res.Coverage.Complete():
	case len(res.Blocking()) > threaded:
		conclusion, out = enforcedUnthreaded(len(res.Blocking())-threaded, out)
	default:
		open, err := r.openBlocking(ctx, g, j.Repo, j.Number)
		if err != nil {
			return fmt.Errorf("counting open blocking threads: %w", err)
		}
		// The threads just posted are open, even if the thread list
		// doesn't show them yet.
		conclusion, out = gate(max(open, threaded), out)
	}
	if err := g.finishCheck(ctx, j.Repo, checkID, conclusion, out); err != nil {
		return err
	}
	r.settleApproval(ctx, log, g, j, out, threaded)
	return nil
}

// settleApproval follows a check the job just completed. A thread
// resolved or unresolved while the review ran found the check in progress
// and was skipped, so a thread-gated check is counted again now it's
// complete, under regate's lock; the re-evaluation also approves the
// head, or withdraws approval. Any other check doesn't pass the gate, so
// no approval stands.
func (r *Reviewer) settleApproval(ctx context.Context, log *slog.Logger, g *gh, j Job, out checkOutput, threaded int) {
	if !strings.Contains(out.Summary, gateMarker) {
		r.syncApproval(ctx, log, g, j.Repo, j.Number, j.HeadSHA, false)
		return
	}
	if _, err := r.regate(ctx, log, g, j.Repo, j.Number, threaded, false); err != nil {
		log.Warn("re-evaluating the check failed", "repo", j.Repo, "pr", j.Number, "err", err)
	}
}

// superseded reports whether a job ended because a newer head cancelled
// it. The job's context decides, not the error: cancelling interrupts
// subprocesses and requests, whose errors don't wrap context.Canceled.
func superseded(ctx context.Context, err error) bool {
	var posted postedError
	if err == nil || errors.Is(context.Cause(ctx), errTimedOut) || errors.As(err, &posted) {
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
