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
	"context"
	"crypto/rsa"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-steer/surveyor/internal/decide"
	"github.com/go-steer/surveyor/internal/ghapp"
	"github.com/go-steer/surveyor/internal/gsecret"
	"github.com/go-steer/surveyor/internal/review"
	"github.com/go-steer/surveyor/internal/route"
	"github.com/go-steer/surveyor/internal/service"
	"github.com/go-steer/surveyor/internal/vertex"
)

// serveVerifyModel is serve's default verifier, for every lane.
const serveVerifyModel = "claude-sonnet-5-5"

// serve runs the webhook service for the go-steer-surveyor App in shadow
// mode (docs/surveyor-app.md). Every setting has a SURVEYOR_* environment
// default so the Kubernetes manifest needs no arguments.
func serve(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", ":"+envOr("PORT", "8080"), "listen address")
	appID := fs.String("app-id", os.Getenv("SURVEYOR_APP_ID"), "GitHub App ID")
	keySecret := fs.String("key-secret", os.Getenv("SURVEYOR_APP_KEY_SECRET"), "Secret Manager name of the App's private key")
	hookSecret := fs.String("webhook-secret", os.Getenv("SURVEYOR_WEBHOOK_SECRET"), "Secret Manager name of the webhook secret")
	bucket := fs.String("results-bucket", os.Getenv("SURVEYOR_RESULTS_BUCKET"), "GCS bucket for review records (empty: none)")
	project := fs.String("project", envOr("SURVEYOR_PROJECT", "go-steer-drydock"), "GCP project for Vertex AI")
	region := fs.String("region", envOr("SURVEYOR_REGION", "global"), "Vertex AI region")
	lanesSpec := fs.String("lanes", envOr("SURVEYOR_LANES", route.DefaultLanes), "finder passes per review lane: lane=model:style,...;... (lanes light, default, deep)")
	verifyModel := fs.String("verify-model", envOr("SURVEYOR_VERIFY_MODEL", serveVerifyModel), "verifier model, all lanes")
	authors := fs.String("authors", os.Getenv("SURVEYOR_AUTHORS"), "comma-separated logins to review (empty: everyone)")
	workers := fs.Int("workers", envInt("SURVEYOR_WORKERS", 2), "reviews at once")
	reviewTimeout := fs.Duration("review-timeout", envDuration("SURVEYOR_REVIEW_TIMEOUT", 45*time.Minute), "time limit for one review, retries included")
	appSlug := fs.String("app-slug", envOr("SURVEYOR_APP_SLUG", "go-steer-surveyor"), "the App's login without [bot], to find its earlier reviews for incremental re-reviews (empty: review every head in full)")
	settle := fs.Duration("settle", envDuration("SURVEYOR_SETTLE", 4*time.Minute), "how long a push's review waits for further pushes")
	finalMin := fs.Int("final-min-lines", envInt("SURVEYOR_FINAL_MIN_LINES", service.DefaultFinalMinLines), "lines (outside docs, tests and generated files) that must change after a whole-change review before a quiet pull request gets a final review (0 or less: always)")
	quiet := fs.Duration("quiet-after", envDuration("SURVEYOR_QUIET_AFTER", 30*time.Minute), "how long a pull request stays unchanged after an incremental review before its final review (negative: none)")
	mode := fs.String("mode", envOr("SURVEYOR_MODE", service.ModeShadow), "shadow (the check reports, never blocks) or enforce (the check fails while a blocking finding's thread is open)")
	approve := fs.String("approve-repos", os.Getenv("SURVEYOR_APPROVE_REPOS"), "comma-separated owner/name repositories where surveyor approves a pull request whose check passed (enforce mode only; empty: it never approves)")
	modCache := fs.String("modcache", envOr("SURVEYOR_MODCACHE", ""), "writable Go module cache for dependency source (empty: none)")
	decideModel := fs.String("decide-model", os.Getenv("SURVEYOR_DECIDE_MODEL"), "decision model that scores each review's findings into its record, in shadow (e.g. gemini-decision-2; empty: none)")
	decideLocation := fs.String("decide-location", envOr("SURVEYOR_DECIDE_LOCATION", "global"), "Vertex AI location of the decision model (global, us or eu)")
	appsFile := fs.String("apps", os.Getenv("SURVEYOR_APPS"), "YAML file of the GitHub Apps to serve, one private App per organisation, in place of --app-id, --key-secret, --webhook-secret, --app-slug, --mode, --approve-repos and --authors")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	var apps []appConfig
	if *appsFile != "" {
		// Each App's settings come from the file; a leftover single-App
		// setting would be silently ignored, so it is an error.
		var stray []string
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "app-id", "key-secret", "webhook-secret", "app-slug", "mode", "approve-repos", "authors":
				stray = append(stray, "--"+f.Name)
			}
		})
		for _, env := range []string{"SURVEYOR_APP_ID", "SURVEYOR_APP_KEY_SECRET", "SURVEYOR_WEBHOOK_SECRET", "SURVEYOR_APP_SLUG", "SURVEYOR_MODE", "SURVEYOR_APPROVE_REPOS", "SURVEYOR_AUTHORS"} {
			if os.Getenv(env) != "" {
				stray = append(stray, env)
			}
		}
		if len(stray) > 0 {
			return fail(stderr, fmt.Errorf("--apps sets every App's settings; remove %s", strings.Join(stray, ", ")))
		}
		data, err := os.ReadFile(*appsFile)
		if err != nil {
			return fail(stderr, err)
		}
		if apps, err = parseApps(data); err != nil {
			return fail(stderr, err)
		}
	} else {
		if *appID == "" || *keySecret == "" || *hookSecret == "" {
			_, _ = fmt.Fprintln(stderr, "surveyor serve: --apps, or --app-id, --key-secret and --webhook-secret, are required")
			return 2
		}
		one := appConfig{AppID: *appID, Slug: *appSlug, KeySecret: *keySecret, WebhookSecret: *hookSecret, Mode: *mode,
			ApproveRepos: splitList(*approve), Authors: splitList(*authors), LegacyPath: true}
		if err := one.check(); err != nil {
			return fail(stderr, err)
		}
		apps = []appConfig{one}
	}
	if *decideModel != "" && *bucket == "" {
		return fail(stderr, fmt.Errorf("--decide-model needs --results-bucket: its scores go only into the review records"))
	}
	secrets := &gsecret.Client{}
	type appSecrets struct {
		key  *rsa.PrivateKey
		hook []byte
	}
	keys := make([]appSecrets, len(apps))
	for i, a := range apps {
		pemBytes, err := secrets.Access(ctx, a.KeySecret)
		if err != nil {
			return fail(stderr, fmt.Errorf("%s: %w", a.label(), err))
		}
		if keys[i].key, err = ghapp.ParsePrivateKey(pemBytes); err != nil {
			return fail(stderr, fmt.Errorf("%s: %w", a.label(), err))
		}
		hook, err := secrets.Access(ctx, a.WebhookSecret)
		if err != nil {
			return fail(stderr, fmt.Errorf("%s: %w", a.label(), err))
		}
		keys[i].hook = []byte(strings.TrimSpace(string(hook)))
	}
	models, err := vertex.Open(*project, *region)
	if err != nil {
		return fail(stderr, err)
	}
	lanes, err := openLanes(ctx, models, *lanesSpec)
	if err != nil {
		return fail(stderr, err)
	}
	verifier, err := models.Model(ctx, *verifyModel)
	if err != nil {
		return fail(stderr, err)
	}
	store := service.NewStore(*bucket)
	var scorer service.Scorer
	if *decideModel != "" {
		scorer = &decide.Client{Project: *project, Location: *decideLocation, Model: *decideModel}
	}
	finalMinLines := *finalMin
	if finalMinLines <= 0 {
		finalMinLines = -1 // always; 0 would mean the default
	}
	reviewers := service.Apps{}
	var hooks []service.HookApp
	for i, a := range apps {
		alog := log
		if a.Name != "" {
			alog = log.With("app", a.Name)
		}
		rv := &service.Reviewer{
			App:   &ghapp.Client{AppID: a.AppID, Key: keys[i].key},
			Name:  a.Name,
			Owner: a.Owner,
			Lanes: lanes, Verifier: verifier,
			Options: review.Options{FinderLevel: "high", VerifierLevel: "medium",
				Pricing: models.Pricing, Backends: models.Backends()},
			ModCache:      *modCache,
			Store:         store,
			Authors:       set(a.Authors),
			AppSlug:       a.Slug,
			Mode:          a.Mode,
			Log:           alog,
			FinalMinLines: finalMinLines,
			ApproveRepos:  set(a.ApproveRepos),
		}
		if scorer != nil {
			rv.Scorer, rv.ScorerModel = scorer, *decideModel
		}
		reviewers[a.Name] = rv
		hooks = append(hooks, service.HookApp{Name: a.Name, AppID: a.AppID, Owner: a.Owner, Secret: keys[i].hook, Legacy: a.LegacyPath})
	}
	srv := &service.Server{Apps: hooks, Run: reviewers.Run, Record: store.PutActivity,
		Regate: reviewers.Regate, Workers: *workers, Settle: *settle, ReviewTimeout: *reviewTimeout, Log: log}
	for _, rv := range reviewers {
		rv.Background = srv.Go
	}
	hs := &http.Server{Addr: *addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: time.Minute, WriteTimeout: time.Minute, IdleTimeout: 2 * time.Minute,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	log.Info("surveyor serve listening", "addr", *addr, "apps", len(apps), "lanes", *lanesSpec, "verify_model", *verifyModel,
		"settle", settle.String(), "quiet_after", quiet.String())
	for _, a := range apps {
		path := "/webhook/" + a.Name
		if a.Name == "" {
			path = "/webhook"
		} else if a.LegacyPath {
			path += " and /webhook"
		}
		log.Info("serving App", "app", a.Name, "owner", a.Owner, "app_id", a.AppID, "app_slug", a.Slug, "mode", a.Mode,
			"approve_repos", strings.Join(a.ApproveRepos, ","), "authors", strings.Join(a.Authors, ","), "webhook", path)
	}
	served := make(chan error, 1)
	go func() { served <- hs.ListenAndServe() }()
	// The reconciler queues reviews for heads a missed webhook or a restart
	// left without a surveyor check; it stops with ctx.
	// One per App, each over its own installations.
	for _, rv := range reviewers {
		go (&service.Reconciler{Reviewer: rv, Server: srv, QuietAfter: *quiet, Log: rv.Log}).Run(ctx)
	}
	select {
	case err := <-served:
		return fail(stderr, err)
	case <-ctx.Done():
	}
	// Within the pod's 60s termination grace: stop taking deliveries,
	// then cancel running reviews (each marks its check interrupted, so
	// it can be re-run) and wait for them and for activity uploads.
	shut, cancel := context.WithTimeout(context.Background(), shutdownBudget)
	defer cancel()
	log.Info("surveyor serve shutting down")
	if err := hs.Shutdown(shut); err != nil {
		log.Warn("http shutdown incomplete", "err", err)
	}
	if err := srv.Shutdown(shut); err != nil {
		log.Warn("reviews still running at exit", "err", err)
	}
	if err := <-served; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fail(stderr, err)
	}
	return 0
}

// openLanes parses a lane spec and opens each model once.
func openLanes(ctx context.Context, models *vertex.Models, spec string) (map[string][]review.Pass, error) {
	specs, err := route.ParseLanes(spec)
	if err != nil {
		return nil, err
	}
	styles := map[string]bool{review.FinderStrict: true, review.FinderBroad: true, review.FinderOmissions: true, review.FinderLenses: true}
	lanes := map[string][]review.Pass{}
	for lane, passes := range specs {
		for _, p := range passes {
			if !styles[p.Style] {
				return nil, fmt.Errorf("lane %s: unknown finder style %q", lane, p.Style)
			}
			m, err := models.Model(ctx, p.Model)
			if err != nil {
				return nil, fmt.Errorf("lane %s: %w", lane, err)
			}
			lanes[lane] = append(lanes[lane], review.Pass{Model: m, Style: p.Style})
		}
	}
	return lanes, nil
}

// shutdownBudget is the time serve takes to stop, under the manifest's
// terminationGracePeriodSeconds (60).
const shutdownBudget = 45 * time.Second

func envDuration(key string, def time.Duration) time.Duration {
	if v, err := time.ParseDuration(os.Getenv(key)); err == nil {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(key)); err == nil {
		return v
	}
	return def
}
