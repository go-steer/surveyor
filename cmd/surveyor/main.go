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

// Command surveyor reviews a pull request.
//
//	surveyor review --repo go-steer/core-agent --pr 1603
//
// It checks out the pull request's head commit in a temporary directory,
// runs the finder and the verifiers (internal/review) with Claude on
// Vertex AI, and prints the verified findings. Nothing is posted.
//
// Credentials: Google Application Default Credentials for Vertex AI, and
// a GitHub token from GH_TOKEN, GITHUB_TOKEN or `gh auth token` (public
// repositories work without one, within GitHub's anonymous rate limit).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	adkmodel "google.golang.org/adk/v2/model"

	"github.com/go-steer/surveyor/internal/review"
	"github.com/go-steer/surveyor/internal/route"
	"github.com/go-steer/surveyor/internal/source"
	"github.com/go-steer/surveyor/internal/vertex"
)

func main() {
	// Kubernetes stops a pod with SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "serve" {
		return serve(ctx, args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "route" {
		return routeCmd(ctx, args[1:], stdout, stderr)
	}
	if len(args) == 0 || args[0] != "review" {
		_, _ = fmt.Fprintln(stderr, "usage: surveyor review --repo owner/name --pr N [flags]\n       surveyor route --repo owner/name [--config file] PR...\n       surveyor serve [flags]")
		return 2
	}
	fs := flag.NewFlagSet("review", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repo := fs.String("repo", "", "repository, owner/name")
	pr := fs.Int("pr", 0, "pull request number")
	model := fs.String("model", "claude-sonnet-5-5", "finder model (claude-* or gemini-*)")
	verifyModel := fs.String("verify-model", "", "verifier model (default: --model)")
	head := fs.String("head", "", "review the pull request as of this earlier head commit (SHA, full or abbreviated)")
	alsoModels := fs.String("also-model", "", "comma-separated models for further finder passes alongside --model")
	level := fs.String("level", "high", "finder thinking level (minimal..max)")
	verifyLevel := fs.String("verify-level", "medium", "verifier thinking level")
	finderStyle := fs.String("finder-style", review.FinderLenses, "finder prompt: strict (report only traced failures), broad (report every suspected defect; the verifiers filter), omissions (broad plus a completeness check) or lenses (three broad passes, each on one area)")
	finderSteps := fs.Int("finder-steps", 60, "finder model-call cap")
	verifySteps := fs.Int("verify-steps", 25, "verifier model-call cap")
	project := fs.String("project", envOr("ANTHROPIC_VERTEX_PROJECT_ID", "go-steer-drydock"), "GCP project for Vertex AI")
	region := fs.String("region", envOr("CLOUD_ML_REGION", "global"), "Vertex AI region")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	keep := fs.Bool("keep", false, "keep the checkout and print its path")
	deps := fs.Bool("deps", true, "download Go modules into surveyor's own cache so the review can read dependency source")
	lane := fs.String("lane", "", "run a review lane's finder passes, as surveyor serve does: auto (route the pull request, reading .github/surveyor.yaml from the default branch), light, default or deep; replaces --model, --also-model and --finder-style")
	lanesSpec := fs.String("lanes", route.DefaultLanes, "finder passes per lane, for --lane: lane=model:style,...;...")
	routeConfig := fs.String("route-config", "", "for --lane auto: route with this routing config file instead of the default branch's .github/surveyor.yaml")
	rulesConfig := fs.String("rules-config", "", "review against the rules, principles and playbook in this file instead of the default branch's .github/surveyor.yaml (documents it names are still read from the default branch)")
	orgRules := fs.String("org-rules", "", "use this file as the organisation rules instead of surveyor.yaml in the owner's .github repository")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *repo == "" || *pr <= 0 {
		_, _ = fmt.Fprintln(stderr, "surveyor: --repo and --pr are required")
		return 2
	}
	switch *lane {
	case "", "auto", route.Light, route.Default, route.Deep:
	default:
		_, _ = fmt.Fprintf(stderr, "surveyor: --lane %q: want auto, %s, %s or %s\n", *lane, route.Light, route.Default, route.Deep)
		return 2
	}
	var fixedRoute *route.Config
	if *routeConfig != "" {
		if *lane != "auto" {
			_, _ = fmt.Fprintln(stderr, "surveyor: --route-config needs --lane auto")
			return 2
		}
		data, err := os.ReadFile(*routeConfig)
		if err == nil {
			var c route.Config
			if c, err = route.ParseConfig(data); err == nil {
				fixedRoute = &c
			}
		}
		if err != nil {
			// A file asked for by name must be used, not skipped.
			return fail(stderr, fmt.Errorf("--route-config: %w", err))
		}
	}
	if *verifyModel == "" {
		*verifyModel = *model
		if *lane != "" {
			*verifyModel = serveVerifyModel
		}
	}

	src := &source.Client{Token: githubToken(ctx)}
	var (
		p   review.PullRequest
		err error
	)
	if *head != "" {
		p, err = src.FetchPRAt(ctx, *repo, *pr, *head)
	} else {
		p, err = src.FetchPR(ctx, *repo, *pr)
	}
	if err != nil {
		return fail(stderr, err)
	}
	dir, err := source.TempDir()
	if err != nil {
		return fail(stderr, err)
	}
	if *keep {
		_, _ = fmt.Fprintf(stderr, "surveyor: checkout at %s\n", dir)
	} else {
		defer func() { _ = source.Clean(dir) }()
	}
	rules, err := src.Checkout(ctx, *repo, p.BaseSHA, p.HeadSHA, dir)
	if err != nil {
		return fail(stderr, err)
	}
	var readOnly []string
	if *deps {
		cache, err := modCacheDir()
		if err != nil {
			return fail(stderr, err)
		}
		_, _ = fmt.Fprintf(stderr, "surveyor: downloading Go modules into %s\n", cache)
		if ok, err := source.DownloadGoModules(ctx, dir, cache); err != nil {
			// Not fatal: the review still runs, it just cannot read
			// dependency source.
			_, _ = fmt.Fprintf(stderr, "surveyor: %v (continuing without dependency source)\n", err)
		} else if ok {
			readOnly = append(readOnly, cache)
		}
	}

	codified, err := loadRules(ctx, src, *repo, *rulesConfig, *orgRules)
	if err != nil {
		return fail(stderr, err)
	}
	for _, w := range codified.Warnings {
		_, _ = fmt.Fprintf(stderr, "surveyor: review rules: %s\n", w)
	}
	if !codified.Empty() {
		_, _ = fmt.Fprintf(stderr, "surveyor: %d review rules, %d principles documents%s\n", len(codified.Rules), len(codified.Principles), map[bool]string{true: ", a playbook"}[codified.Playbook != nil])
	}

	claude, err := vertex.Open(*project, *region)
	if err != nil {
		return fail(stderr, err)
	}
	var (
		passes   []review.Pass
		decision *route.Decision
	)
	if *lane != "" {
		d := route.Decision{Lane: *lane, Reasons: []string{"--lane " + *lane}}
		if *lane == "auto" {
			var ignored string
			cfg := fixedRoute
			if cfg == nil {
				data, err := src.FileAt(ctx, *repo, "", route.ConfigFile)
				if err != nil {
					return fail(stderr, fmt.Errorf("reading the routing config: %w", err))
				}
				c, cerr := route.ParseConfig(data)
				if cerr != nil {
					// As serve does: ignore a broken config, route by the
					// built-in rules, and say so in the decision.
					_, _ = fmt.Fprintf(stderr, "surveyor: ignoring %s: %v\n", route.ConfigFile, cerr)
					c = route.Config{}
					ignored = "ignored " + route.ConfigFile + ": " + cerr.Error()
				}
				cfg = &c
			}
			d = route.Route(p.Diff, p.Labels, *cfg)
			if ignored != "" {
				d.Reasons = append(d.Reasons, ignored)
			}
		}
		lanes, err := openLanes(ctx, claude, *lanesSpec)
		if err != nil {
			return fail(stderr, err)
		}
		if passes = lanes[d.Lane]; len(passes) == 0 {
			return fail(stderr, fmt.Errorf("lane %s has no finder passes", d.Lane))
		}
		decision = &d
		_, _ = fmt.Fprintf(stderr, "surveyor: lane %s\n", d.String())
	}
	// A lane's passes replace --model and --also-model, so those models
	// are opened only without --lane: an unused model must not stop the
	// review.
	var (
		finder adkmodel.LLM
		more   []adkmodel.LLM
	)
	if len(passes) == 0 {
		if finder, err = claude.Model(ctx, *model); err != nil {
			return fail(stderr, err)
		}
		for _, name := range strings.Split(*alsoModels, ",") {
			if name = strings.TrimSpace(name); name == "" {
				continue
			}
			m, err := claude.Model(ctx, name)
			if err != nil {
				return fail(stderr, err)
			}
			more = append(more, m)
		}
	}
	verifier := finder
	if finder == nil || *verifyModel != *model {
		if verifier, err = claude.Model(ctx, *verifyModel); err != nil {
			return fail(stderr, err)
		}
	}

	finderNames := *model
	if decision != nil {
		finderNames = "lane " + decision.Lane
	}
	_, _ = fmt.Fprintf(stderr, "surveyor: reviewing %s#%d (%s) with %s\n", *repo, *pr, short(p.HeadSHA), finderNames)
	res, err := review.Review(ctx, review.Input{PR: p, Workdir: dir, Rules: rules, Codified: codified, ReadOnlyRoots: readOnly}, review.Options{
		Finder: finder, Verifier: verifier, MoreFinders: more, Passes: passes,
		FinderLevel: *level, VerifierLevel: *verifyLevel,
		FinderStyle: *finderStyle, FinderMaxSteps: *finderSteps, VerifierMaxSteps: *verifySteps,
		Pricing: claude.Pricing, Backends: claude.Backends(),
	})
	if err != nil {
		return fail(stderr, err)
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		out := struct {
			*review.Result
			Outcome review.Outcome  `json:"outcome"`
			Lane    *route.Decision `json:"lane,omitempty"`
		}{res, res.Outcome(), decision}
		if err := enc.Encode(out); err != nil {
			return fail(stderr, err)
		}
		return 0
	}
	printMarkdown(stdout, p, res)
	return 0
}

func printMarkdown(w io.Writer, p review.PullRequest, res *review.Result) {
	_, _ = fmt.Fprintf(w, "# Review of %s#%d: %s\n\n", p.Repo, p.Number, p.Title)
	if res.Summary != "" {
		_, _ = fmt.Fprintf(w, "%s\n\n", res.Summary)
	}
	_, _ = fmt.Fprintf(w, "**Outcome: %s**\n\n", res.Outcome())
	if len(res.Findings) == 0 {
		_, _ = fmt.Fprintln(w, "No findings.")
	}
	// Blocking and pre-existing findings in full; nits on one line each, so
	// a thorough review's many minor notes do not bury what matters.
	n := 0
	for _, sec := range []struct {
		title    string
		findings []review.Finding
	}{{"Blocking", res.Blocking()}, {"Should fix (not blocking)", res.ShouldFix()}, {"Pre-existing", res.PreExisting()}} {
		if len(sec.findings) == 0 {
			continue
		}
		_, _ = fmt.Fprintf(w, "## %s\n\n", sec.title)
		for _, f := range sec.findings {
			n++
			_, _ = fmt.Fprintf(w, "### %d. [%s] %s:%d\n\n**%s**\n\n- Failure: %s\n- Verifier: %s\n\n",
				n, f.Verdict, f.File, f.Line, f.Summary, f.FailureScenario, f.Reasoning)
		}
	}
	if nits := res.Nits(); len(nits) > 0 {
		_, _ = fmt.Fprintf(w, "## Nits (%d)\n\n", len(nits))
		for _, f := range nits {
			_, _ = fmt.Fprintf(w, "- `%s:%d` %s\n", f.File, f.Line, f.Summary)
		}
		_, _ = fmt.Fprintln(w)
	}
	u := res.Usage
	cost := fmt.Sprintf("$%.2f", u.CostUSD)
	if u.UnpricedTurns > 0 {
		cost += "+ (some turns unpriced)"
	}
	if c := res.Coverage; !c.Complete() {
		_, _ = fmt.Fprintln(w, "**Incomplete review:** findings may be missing.")
		if c.DiffTruncated {
			_, _ = fmt.Fprintf(w, "- The diff (%d bytes) was over the prompt cap; the finder got the file list.\n", c.DiffBytes)
		}
		if c.FinderCut {
			_, _ = fmt.Fprintln(w, "- A finder pass was cut short: its reads would have overflowed the context window.")
		}
		if c.FinderHitCap {
			_, _ = fmt.Fprintf(w, "- The finder reached its %d-call cap.\n", c.FinderMaxSteps)
		}
		if c.VerifiersHitCap > 0 {
			_, _ = fmt.Fprintf(w, "- %d verifiers reached their call cap.\n", c.VerifiersHitCap)
		}
		if c.VerifiersCut > 0 {
			_, _ = fmt.Fprintf(w, "- %d verifiers were cut short for context before a verdict.\n", c.VerifiersCut)
		}
		_, _ = fmt.Fprintln(w)
	}
	_, _ = fmt.Fprintf(w, "---\n%d findings kept, %d refuted. %d model calls, %d input (%d cached) and %d output tokens, %s, %s.\n",
		len(res.Findings), len(res.Refuted), u.Turns, u.InputTokens, u.CachedInputTokens, u.OutputTokens, cost, res.Duration.Round(1e9))
}

// githubToken finds a token without asking: GH_TOKEN, GITHUB_TOKEN, then
// the gh CLI's stored login. Empty is fine for public repositories.
func githubToken(ctx context.Context) string {
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	out, err := exec.CommandContext(ctx, "gh", "auth", "token").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// modCacheDir is surveyor's own Go module cache, never the user's.
func modCacheDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "surveyor", "gomod"), nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

func fail(w io.Writer, err error) int {
	if errors.Is(err, context.Canceled) {
		_, _ = fmt.Fprintln(w, "surveyor: interrupted")
		return 130
	}
	_, _ = fmt.Fprintf(w, "surveyor: %v\n", err)
	return 1
}
