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

// Package service is `surveyor serve`: it receives GitHub webhooks for one
// or more GitHub Apps (one per organisation, apps.go), reviews each pull
// request head with the engine,
// and in shadow mode posts a comment-only review and a neutral `surveyor`
// check (docs/surveyor-app.md). Approval and the blocking check belong to
// the approver, a separate process (docs/DESIGN.md).
package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// Runner reviews one job. The production runner is (*Reviewer).Run.
type Runner func(ctx context.Context, j Job) error

// ErrShutdown is the cause of a job's cancellation when the server shuts
// down; errSuperseded when a newer delivery for the pull request replaces
// it. context.Cause on the job's context tells them apart.
var (
	ErrShutdown   = errors.New("surveyor is shutting down")
	errSuperseded = errors.New("a newer delivery replaced this review")
	// errTimedOut ends a review that ran past ReviewTimeout. Unlike the
	// causes above it is a failure, not a cancellation.
	errTimedOut = errors.New("the review ran past its time limit")
	// errStale refuses a delivery older than one already taken for the
	// pull request, or a re-run of a head other than the one in review.
	errStale = errors.New("an older head than the one already in review")
)

// HookApp is one GitHub App whose webhooks the server receives, on
// POST /webhook/<Name> (and POST /webhook when Legacy).
type HookApp struct {
	// Name is the App's name in the Apps config; jobs and activity carry
	// it, so they reach that App's reviewer.
	Name string
	// AppID, when set, must match a delivery's
	// X-GitHub-Hook-Installation-Target-ID header.
	AppID string
	// Owner, when set, is the only account whose repositories the App
	// reviews; deliveries for other repositories are refused.
	Owner string
	// Secret verifies the App's deliveries, and no other App's.
	Secret []byte
	// Legacy also serves the App on POST /webhook.
	Legacy bool
}

// Server receives webhooks and runs reviews in the background.
type Server struct {
	// Apps are the GitHub Apps served, each on its own path. With none,
	// WebhookSecret serves one unnamed App on POST /webhook.
	Apps          []HookApp
	WebhookSecret []byte
	Run           Runner
	// Record, when set, keeps review, comment and thread activity for
	// shadow-mode measurement.
	Record func(ctx context.Context, a Activity) error
	// Regate, when set, acts on review activity after it is recorded: in
	// enforce mode, a thread resolved or unresolved re-evaluates the
	// pull request's check.
	Regate func(ctx context.Context, a Activity) error
	// ReviewTimeout bounds one review, retries included. Default 45m: a
	// large diff is reviewed in parts, several finders after another.
	ReviewTimeout time.Duration
	// Workers bounds reviews running at once. Default 2.
	Workers int
	// Settle is how long a push's review waits before starting, so a
	// burst of pushes is reviewed once, at its last head; a newer push
	// replaces a waiting review for free. Zero starts at once.
	Settle time.Duration
	// BodyTimeout bounds reading a webhook body. Default 30s.
	BodyTimeout time.Duration
	Log         *slog.Logger

	once    sync.Once
	slots   *slots
	mu      sync.Mutex
	running map[string]running
	// latest is the newest UpdatedAt taken per pull request.
	latest map[string]time.Time
	gen    uint64
	closed bool
	wg     sync.WaitGroup
	base   context.Context
	stop   context.CancelCauseFunc
}

func (s *Server) init() {
	s.once.Do(func() {
		n := s.Workers
		if n <= 0 {
			n = 2
		}
		s.slots = newSlots(n)
		s.running = map[string]running{}
		s.latest = map[string]time.Time{}
		if s.Log == nil {
			s.Log = slog.Default()
		}
		s.base, s.stop = context.WithCancelCause(context.Background())
	})
}

// Handler serves /healthz and each App's webhook path.
func (s *Server) Handler() http.Handler {
	s.init()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	apps := s.Apps
	if len(apps) == 0 {
		apps = []HookApp{{Secret: s.WebhookSecret, Legacy: true}}
	}
	for _, a := range apps {
		h := func(w http.ResponseWriter, r *http.Request) { s.webhook(w, r, a) }
		if a.Name != "" {
			mux.HandleFunc("POST /webhook/"+a.Name, h)
		}
		if a.Legacy {
			mux.HandleFunc("POST /webhook", h)
		}
	}
	return mux
}

func (s *Server) webhook(w http.ResponseWriter, r *http.Request, app HookApp) {
	// The body is read before the signature can be checked: bound the
	// time as well as the size, so an unsigned slow body can't hold the
	// connection. (Unsupported only under test recorders.)
	bt := s.BodyTimeout
	if bt <= 0 {
		bt = 30 * time.Second
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(bt))
	body, err := io.ReadAll(io.LimitReader(r.Body, 25<<20))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	event := r.Header.Get("X-GitHub-Event")
	log := s.Log.With("event", event, "delivery", r.Header.Get("X-GitHub-Delivery"))
	if app.Name != "" {
		log = log.With("app", app.Name)
	}
	if !verifySignature(app.Secret, body, r.Header.Get("X-Hub-Signature-256")) {
		log.Warn("webhook rejected: bad signature")
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	// A valid signature proves the sender knows this App's secret; these
	// also make sure the delivery is for this App and its organisation.
	if target := r.Header.Get("X-GitHub-Hook-Installation-Target-ID"); app.AppID != "" && target != app.AppID {
		log.Warn("webhook rejected: for another App", "target", target)
		http.Error(w, "wrong App", http.StatusForbidden)
		return
	}
	if repo := deliveryRepo(body); app.Owner != "" && repo != "" && !ownedBy(repo, app.Owner) {
		log.Warn("webhook rejected: repository outside the App's owner", "repo", repo, "owner", app.Owner)
		http.Error(w, "wrong owner", http.StatusForbidden)
		return
	}
	if a, err := parseActivity(event, body, time.Now()); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	} else if a != nil {
		a.App = app.Name
		if s.Record != nil || s.Regate != nil {
			// Shutdown drains activity uploads and re-evaluations (they
			// are short) rather than cancelling them.
			ok := s.start(func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(s.base), time.Minute)
				defer cancel()
				if s.Record != nil {
					if err := s.Record(ctx, *a); err != nil {
						s.Log.Error("recording activity failed", "event", a.Event, "repo", a.Repo, "pr", a.Number, "err", err)
					}
				}
				if s.Regate != nil {
					if err := s.Regate(ctx, *a); err != nil {
						s.Log.Error("re-evaluating the check failed", "event", a.Event, "repo", a.Repo, "pr", a.Number, "err", err)
					}
				}
			})
			if !ok {
				http.Error(w, "shutting down", http.StatusServiceUnavailable)
				return
			}
		}
		log.Info("webhook recorded", "action", a.Action, "repo", a.Repo, "pr", a.Number, "actor", a.Actor)
		w.WriteHeader(http.StatusAccepted)
		return
	}
	job, err := parseEvent(event, body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if job == nil {
		log.Info("webhook ignored")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	job.App = app.Name
	switch err := s.enqueue(*job); {
	case errors.Is(err, errStale):
		log.Info("webhook ignored: older than the head in review", "repo", job.Repo, "pr", job.Number, "head", short(job.HeadSHA))
		w.WriteHeader(http.StatusNoContent)
		return
	case err != nil:
		log.Warn("webhook refused: shutting down", "repo", job.Repo, "pr", job.Number)
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
		return
	}
	log.Info("webhook queued a review", "repo", job.Repo, "pr", job.Number, "head", short(job.HeadSHA))
	w.WriteHeader(http.StatusAccepted)
}

// start runs f in the background unless the server is shutting down.
func (s *Server) start(f func()) bool {
	s.init()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		f()
	}()
	return true
}

type running struct {
	gen    uint64
	head   string
	cancel context.CancelCauseFunc
}

// enqueue starts a review, cancelling any still running for the same pull
// request: only the newest head matters. Deliveries are ordered by the
// pull request's updated_at, not by arrival, so a late or retried delivery
// for an older head is refused (errStale) instead of replacing a newer
// one. A check re-run carries no time: it replaces a review of its own
// head, but not of another. Once shutdown begins it returns ErrShutdown.
func (s *Server) enqueue(j Job) error { return s.submit(j, false) }

// errBusy refuses an EnqueueIfIdle while a review for the pull request is
// waiting or running.
var errBusy = errors.New("a review for this pull request is already in progress")

// submit is enqueue; with ifIdle it refuses (errBusy) when a review for the
// pull request is waiting or running, deciding under the same lock that
// registers the new review, so a delivery arriving in between can't be
// cancelled by it.
func (s *Server) submit(j Job, ifIdle bool) error {
	s.init()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrShutdown
	}
	prev, busy := s.running[j.Key()]
	if ifIdle && busy {
		s.mu.Unlock()
		return errBusy
	}
	switch {
	case !j.UpdatedAt.IsZero() && j.UpdatedAt.Before(s.latest[j.Key()]):
		s.mu.Unlock()
		return errStale
	case !j.UpdatedAt.IsZero():
		s.latest[j.Key()] = j.UpdatedAt
	case busy && prev.head != j.HeadSHA:
		s.mu.Unlock()
		return errStale
	}
	ctx, cancel := context.WithCancelCause(s.base)
	if busy {
		prev.cancel(errSuperseded)
	}
	s.gen++
	gen := s.gen
	s.running[j.Key()] = running{gen: gen, head: j.HeadSHA, cancel: cancel}
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			// Remove only our own entry; a newer job may have replaced it.
			if cur, ok := s.running[j.Key()]; ok && cur.gen == gen {
				delete(s.running, j.Key())
			}
			s.mu.Unlock()
			cancel(nil)
		}()
		if j.Settle && s.Settle > 0 {
			t := time.NewTimer(s.Settle)
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				return
			}
		}
		if s.slots.acquire(ctx, j.App) != nil {
			return
		}
		defer s.slots.release()
		if ctx.Err() != nil {
			return
		}
		log := s.Log.With("repo", j.Repo, "pr", j.Number, "head", short(j.HeadSHA))
		if j.App != "" {
			log = log.With("app", j.App)
		}
		log.Info("review started")
		timeout := s.reviewTimeout()
		ctx, stop := context.WithTimeoutCause(ctx, timeout, errTimedOut)
		defer stop()
		if err := s.Run(ctx, j); err != nil {
			if errors.Is(err, context.Canceled) && !errors.Is(context.Cause(ctx), errTimedOut) {
				log.Info("review cancelled", "cause", context.Cause(ctx))
				return
			}
			log.Error("review failed", "err", err)
			return
		}
		log.Info("review finished")
	}()
	return nil
}

// EnqueueIfIdle starts a review unless one is already running for the pull
// request, whatever its head: the reconciler uses it to fill gaps without
// interrupting work in progress. It reports whether a review was started.
func (s *Server) EnqueueIfIdle(j Job) bool {
	return s.submit(j, true) == nil
}

// Go runs f in the background, outside the review workers, with a context
// that Shutdown cancels; Shutdown waits for it. It reports false, without
// running f, once the server is shutting down.
func (s *Server) Go(f func(ctx context.Context)) bool {
	s.init()
	return s.start(func() { f(s.base) })
}

// Wait blocks until every started review has returned (tests, shutdown).
func (s *Server) Wait() { s.wg.Wait() }

// Shutdown stops taking work, cancels running reviews with ErrShutdown
// (each still finishes its check, as interrupted, so it can be re-run),
// lets activity uploads finish, and waits for all of it until ctx ends.
func (s *Server) Shutdown(ctx context.Context) error {
	s.init()
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.stop(ErrShutdown)
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

// reviewTimeout is ReviewTimeout or its default.
func (s *Server) reviewTimeout() time.Duration {
	if s == nil || s.ReviewTimeout <= 0 {
		return 45 * time.Minute
	}
	return s.ReviewTimeout
}
