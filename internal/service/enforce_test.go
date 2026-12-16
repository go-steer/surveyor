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
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-steer/surveyor/internal/ghapp"
	"github.com/go-steer/surveyor/internal/review"
)

func TestGate(t *testing.T) {
	c, out := gate(2, checkOutput{Title: "x", Summary: "summary"})
	if c != "failure" || out.Title != "2 blocking findings open" || !strings.Contains(out.Summary, "Open blocking threads: 2.") || !strings.Contains(out.Summary, gateMarker) {
		t.Errorf("gate(2) = %s %+v", c, out)
	}
	// Re-gating rewrites the section rather than adding one.
	c, out = gate(0, out)
	if c != "success" || out.Title != "No open blocking findings" || strings.Count(out.Summary, "Open blocking threads") != 1 ||
		!strings.HasPrefix(out.Summary, "summary\n\nOpen blocking threads: 0.") {
		t.Errorf("gate(0) = %s %+v", c, out)
	}
	if _, out := gate(1, checkOutput{}); out.Title != "1 blocking finding open" {
		t.Errorf("gate(1) title = %q", out.Title)
	}
}

// threadNode is one review thread in a GraphQL response.
func threadNode(resolved bool, author, body string) string {
	return fmt.Sprintf(`{"isResolved":%t,"path":"a.go","line":2,"comments":{"nodes":[{"author":{"login":%q},"body":%q}]}}`, resolved, author, body)
}

// enforceServer fakes the GitHub API for enforce mode: installation
// tokens, the pull request, its surveyor check runs per head, review
// threads (two pages), reviews, and check updates, which it records.
type enforceServer struct {
	*httptest.Server
	mu      sync.Mutex
	runs    map[string]string // head -> check_runs JSON
	threads [2][]string       // thread nodes per page
	patched map[string]string // check-run path -> last PATCH body
	reviews []string          // POSTed review bodies
	// onReview, when set, runs as a review is posted.
	onReview func()
	// failPatches fails that many check updates and creations first.
	failPatches int
	created     []string // POSTed check runs
	// For approvals: the pull request's JSON (default: just its head),
	// surveyor's reviews (GET 404s when empty), the changed files and
	// CODEOWNERS (404 when empty), and the dismissals made.
	pr, reviewList, files, codeowners string
	dismissed                         []string
	// filesGets counts reads of the changed files; codeownersStatus,
	// when set, fails CODEOWNERS reads with that status.
	filesGets, codeownersStatus int
	// permission is the PR author's access to the repository (404 when
	// empty); permissionStatus, when set, fails the lookup with it.
	permission       string
	permissionStatus int
}

func newEnforceServer(t *testing.T) *enforceServer {
	es := &enforceServer{runs: map[string]string{}, patched: map[string]string{}}
	es.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		es.mu.Lock()
		defer es.mu.Unlock()
		switch {
		case r.URL.Path == "/app/installations/42/access_tokens":
			_, _ = fmt.Fprintf(w, `{"token":"t","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/7":
			if es.pr != "" {
				_, _ = io.WriteString(w, es.pr)
				return
			}
			_, _ = fmt.Fprintf(w, `{"head":{"sha":%q}}`, headNew)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/7/reviews" && es.reviewList != "":
			_, _ = io.WriteString(w, es.reviewList)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/7/files" && es.files != "":
			es.filesGets++
			_, _ = io.WriteString(w, es.files)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/o/r/contents/") && es.codeownersStatus != 0:
			w.WriteHeader(es.codeownersStatus)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/contents/.github/CODEOWNERS" && es.codeowners != "":
			_, _ = io.WriteString(w, es.codeowners)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/o/r/collaborators/") && es.permissionStatus != 0:
			w.WriteHeader(es.permissionStatus)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/o/r/collaborators/") && es.permission != "":
			_, _ = fmt.Fprintf(w, `{"permission":%q}`, es.permission)
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/dismissals"):
			es.dismissed = append(es.dismissed, r.URL.Path)
			_, _ = io.WriteString(w, `{}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/o/r/commits/"):
			head := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/o/r/commits/"), "/check-runs")
			runs := es.runs[head]
			if runs == "" {
				runs = "[]"
			}
			// Like GitHub, only the latest run (the last listed here)
			// unless filter=all.
			if r.URL.Query().Get("filter") != "all" {
				var all []json.RawMessage
				_ = json.Unmarshal([]byte(runs), &all)
				if len(all) > 1 {
					runs = "[" + string(all[len(all)-1]) + "]"
				}
			}
			_, _ = io.WriteString(w, `{"check_runs":`+runs+`}`)
		case r.URL.Path == "/graphql":
			var q struct {
				Variables struct {
					After *string `json:"after"`
				} `json:"variables"`
			}
			_ = json.Unmarshal(body, &q)
			page, next := 0, `"hasNextPage":true,"endCursor":"c1"`
			if q.Variables.After != nil {
				page, next = 1, `"hasNextPage":false,"endCursor":"c2"`
			}
			_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{%s},"nodes":[%s]}}}}}`, next, strings.Join(es.threads[page], ","))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/pulls/7/reviews":
			es.reviews = append(es.reviews, string(body))
			if es.onReview != nil {
				es.onReview()
			}
			_, _ = io.WriteString(w, `{}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/check-runs":
			if es.failPatches > 0 {
				es.failPatches--
				http.Error(w, "boom", http.StatusBadGateway)
				return
			}
			es.created = append(es.created, string(body))
			_, _ = io.WriteString(w, `{"id":77}`)
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/repos/o/r/check-runs/"):
			if es.failPatches > 0 {
				es.failPatches--
				http.Error(w, "boom", http.StatusBadGateway)
				return
			}
			es.patched[r.URL.Path] = string(body)
			_, _ = io.WriteString(w, `{}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(es.Close)
	return es
}

func (es *enforceServer) patch(id int) string {
	es.mu.Lock()
	defer es.mu.Unlock()
	return es.patched[fmt.Sprintf("/repos/o/r/check-runs/%d", id)]
}

func enforcingReviewer(t *testing.T, url string) *Reviewer {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return &Reviewer{App: &ghapp.Client{AppID: "1", Key: key, BaseURL: url}, GitHubAPI: url, AppSlug: "surveyor-app",
		Store: NewStore(""), RetryDelays: []time.Duration{}, Mode: ModeEnforce, Log: slog.New(slog.DiscardHandler)}
}

// Only the App's unresolved threads tagged blocking count, across pages.
func TestOpenBlocking(t *testing.T) {
	es := newEnforceServer(t)
	es.threads = [2][]string{
		{threadNode(false, "surveyor-app", "**bug**\n\nx\n"+blockingMarker), threadNode(true, "surveyor-app", "**fixed**\n"+blockingMarker),
			threadNode(false, "surveyor-app", "**should fix** (not blocking)")},
		{threadNode(false, "coderabbitai", "copied "+blockingMarker), threadNode(false, "surveyor-app", "**another**\n"+blockingMarker)},
	}
	rv := enforcingReviewer(t, es.URL)
	n, err := rv.openBlocking(context.Background(), &gh{token: "t", baseURL: es.URL}, "o/r", 7)
	if err != nil || n != 2 {
		t.Errorf("openBlocking = %d, %v; want 2", n, err)
	}
}

func TestRegate(t *testing.T) {
	gated := func(conclusion string) string {
		_, out := gate(1, checkOutput{Summary: "1 blocking.\n" + marker(KindFull, headNew)})
		b, _ := json.Marshal(map[string]any{"id": 9, "status": "completed", "conclusion": conclusion, "started_at": "2026-12-04T10:00:00Z", "output": out})
		return "[" + string(b) + "]"
	}
	resolve := Activity{Event: "pull_request_review_thread", Action: "resolved", Repo: "o/r", Number: 7, InstallationID: 42}

	t.Run("the last open thread resolved passes the check", func(t *testing.T) {
		es := newEnforceServer(t)
		es.runs[headNew] = gated("failure")
		es.threads[0] = []string{threadNode(true, "surveyor-app", "**bug**\n"+blockingMarker)}
		if err := enforcingReviewer(t, es.URL).Regate(context.Background(), resolve); err != nil {
			t.Fatal(err)
		}
		if p := es.patch(9); !strings.Contains(p, `"conclusion":"success"`) || !strings.Contains(p, "Open blocking threads: 0.") ||
			strings.Count(p, "Open blocking threads") != 1 || !strings.Contains(p, "kind=full head="+headNew) {
			t.Errorf("check updated with %s", p)
		}
	})
	t.Run("a thread unresolved fails it again", func(t *testing.T) {
		es := newEnforceServer(t)
		es.runs[headNew] = gated("success")
		es.threads[0] = []string{threadNode(false, "surveyor-app", "**bug**\n"+blockingMarker)}
		a := resolve
		a.Action = "unresolved"
		if err := enforcingReviewer(t, es.URL).Regate(context.Background(), a); err != nil {
			t.Fatal(err)
		}
		if p := es.patch(9); !strings.Contains(p, `"conclusion":"failure"`) || !strings.Contains(p, "1 blocking finding open") {
			t.Errorf("check updated with %s", p)
		}
	})
	t.Run("no change, no update", func(t *testing.T) {
		es := newEnforceServer(t)
		es.runs[headNew] = gated("failure")
		es.threads[0] = []string{threadNode(false, "surveyor-app", "**bug**\n"+blockingMarker)}
		if err := enforcingReviewer(t, es.URL).Regate(context.Background(), resolve); err != nil || es.patch(9) != "" {
			t.Errorf("Regate = %v, patched %q", err, es.patch(9))
		}
	})
	t.Run("a check that isn't thread-gated is left alone", func(t *testing.T) {
		es := newEnforceServer(t)
		es.runs[headNew] = `[{"id":9,"status":"completed","conclusion":"failure","output":{"title":"Review incomplete","summary":"x"}}]`
		if err := enforcingReviewer(t, es.URL).Regate(context.Background(), resolve); err != nil || es.patch(9) != "" {
			t.Errorf("Regate = %v, patched %q", err, es.patch(9))
		}
	})
	t.Run("shadow mode and other activity do nothing", func(t *testing.T) {
		es := newEnforceServer(t)
		es.runs[headNew] = gated("failure")
		rv := enforcingReviewer(t, es.URL)
		comment := resolve
		comment.Event = "pull_request_review_comment"
		_ = rv.Regate(context.Background(), comment)
		rv.Mode = ModeShadow
		_ = rv.Regate(context.Background(), resolve)
		if es.patch(9) != "" {
			t.Errorf("patched %q", es.patch(9))
		}
	})
}

func TestPublishEnforced(t *testing.T) {
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,3 @@\n x\n+y\n z\n"
	blocking := review.Finding{File: "a.go", Line: 2, Severity: review.SeverityImportant, Verdict: review.VerdictConfirmed, Summary: "nil map write", FailureScenario: "f"}
	j := Job{InstallationID: 42, Repo: "o/r", Number: 7, HeadSHA: headNew}
	m := reviewMeta{Kind: KindFull, Head: headNew}
	log := slog.New(slog.DiscardHandler)

	t.Run("an open blocking thread fails the check", func(t *testing.T) {
		es := newEnforceServer(t)
		// After the review is posted, its thread is open.
		es.threads[0] = []string{threadNode(false, "surveyor-app", "**nil map write**\n"+blockingMarker)}
		rv := enforcingReviewer(t, es.URL)
		if err := rv.publish(context.Background(), log, j, 9, &review.Result{Findings: []review.Finding{blocking}}, diff, m); err != nil {
			t.Fatal(err)
		}
		if len(es.reviews) != 1 || !strings.Contains(es.reviews[0], `"event":"COMMENT"`) || !strings.Contains(es.reviews[0], "surveyor review.") ||
			!strings.Contains(es.reviews[0], "1 blocking finding") || strings.Contains(es.reviews[0], "shadow mode") {
			t.Errorf("review = %v", es.reviews)
		}
		var posted struct {
			Comments []reviewComment `json:"comments"`
		}
		_ = json.Unmarshal([]byte(es.reviews[0]), &posted)
		if len(posted.Comments) != 1 || !strings.Contains(posted.Comments[0].Body, blockingMarker) {
			t.Errorf("the blocking comment should carry the marker: %+v", posted.Comments)
		}
		if p := es.patch(9); !strings.Contains(p, `"conclusion":"failure"`) || !strings.Contains(p, "gate=threads") || !strings.Contains(p, "1 blocking finding open") {
			t.Errorf("check = %s", p)
		}
	})
	t.Run("threads just posted count before the thread list shows them", func(t *testing.T) {
		es := newEnforceServer(t) // no threads listed
		rv := enforcingReviewer(t, es.URL)
		if err := rv.publish(context.Background(), log, j, 9, &review.Result{Findings: []review.Finding{blocking}}, diff, m); err != nil {
			t.Fatal(err)
		}
		if p := es.patch(9); !strings.Contains(p, `"conclusion":"failure"`) {
			t.Errorf("check = %s", p)
		}
	})
	t.Run("should-fix threads don't fail the check", func(t *testing.T) {
		es := newEnforceServer(t)
		es.threads[0] = []string{threadNode(false, "surveyor-app", "**worth fixing** (confirmed; should fix, not blocking)")}
		rv := enforcingReviewer(t, es.URL)
		sf := blocking
		sf.Severity = review.SeverityShouldFix
		if err := rv.publish(context.Background(), log, j, 9, &review.Result{Findings: []review.Finding{sf}}, diff, m); err != nil {
			t.Fatal(err)
		}
		if p := es.patch(9); !strings.Contains(p, `"conclusion":"success"`) {
			t.Errorf("check = %s", p)
		}
		if len(es.reviews) != 1 || !strings.Contains(es.reviews[0], "should fix, not blocking") {
			t.Errorf("review = %v", es.reviews)
		}
	})
	t.Run("a clean review passes", func(t *testing.T) {
		es := newEnforceServer(t)
		rv := enforcingReviewer(t, es.URL)
		if err := rv.publish(context.Background(), log, j, 9, &review.Result{}, diff, m); err != nil {
			t.Fatal(err)
		}
		if p := es.patch(9); !strings.Contains(p, `"conclusion":"success"`) || !strings.Contains(p, "gate=threads") {
			t.Errorf("check = %s", p)
		}
	})
	t.Run("an incomplete review fails without the gate", func(t *testing.T) {
		es := newEnforceServer(t)
		rv := enforcingReviewer(t, es.URL)
		if err := rv.publish(context.Background(), log, j, 9, &review.Result{Coverage: review.Coverage{FinderHitCap: true}}, diff, m); err != nil {
			t.Fatal(err)
		}
		if p := es.patch(9); !strings.Contains(p, `"conclusion":"failure"`) || strings.Contains(p, "gate=threads") {
			t.Errorf("check = %s", p)
		}
	})
	t.Run("a blocking finding outside the diff fails without the gate", func(t *testing.T) {
		es := newEnforceServer(t)
		rv := enforcingReviewer(t, es.URL)
		outside := blocking
		outside.File = "b.go"
		if err := rv.publish(context.Background(), log, j, 9, &review.Result{Findings: []review.Finding{outside}}, diff, m); err != nil {
			t.Fatal(err)
		}
		if p := es.patch(9); !strings.Contains(p, `"conclusion":"failure"`) || strings.Contains(p, "gate=threads") || !strings.Contains(p, "couldn't be posted as threads") {
			t.Errorf("check = %s", p)
		}
	})
	t.Run("a final review's threads hold the head's check", func(t *testing.T) {
		es := newEnforceServer(t)
		_, out := gate(0, checkOutput{Summary: "clean"})
		b, _ := json.Marshal(out)
		es.runs[headNew] = `[{"id":5,"status":"completed","conclusion":"success","output":` + string(b) + `}]`
		es.threads[0] = []string{threadNode(false, "surveyor-app", "**late find**\n"+blockingMarker)}
		rv := enforcingReviewer(t, es.URL)
		final := m
		final.Kind = KindFinal
		if err := rv.publish(context.Background(), log, j, 0, &review.Result{Findings: []review.Finding{blocking}}, diff, final); err != nil {
			t.Fatal(err)
		}
		if p := es.patch(5); !strings.Contains(p, `"conclusion":"failure"`) {
			t.Errorf("head check = %q", p)
		}
	})
}

func TestNoChangeCheckEnforced(t *testing.T) {
	j := Job{InstallationID: 42, Repo: "o/r", Number: 7, HeadSHA: headNew}
	m := reviewMeta{Kind: KindIncremental, Since: headOld, Head: headNew, NoChange: true}
	g := func(es *enforceServer) *gh { return &gh{token: "t", baseURL: es.URL} }

	es := newEnforceServer(t)
	es.runs[headOld] = `[{"id":3,"status":"completed","conclusion":"failure","started_at":"2026-12-04T10:00:00Z","output":{"title":"Review incomplete: needs a human review","summary":"x"}}]`
	c, out, err := enforcingReviewer(t, es.URL).noChangeCheck(context.Background(), g(es), j, 9, m)
	if err != nil || c != "failure" || !strings.Contains(out.Summary, "Review incomplete") || strings.Contains(out.Summary, gateMarker) {
		t.Errorf("after an incomplete review: %s %+v %v", c, out, err)
	}

	es = newEnforceServer(t)
	_, prior := gate(1, checkOutput{Summary: "x"})
	b, _ := json.Marshal(prior)
	es.runs[headOld] = `[{"id":3,"status":"completed","conclusion":"failure","started_at":"2026-12-04T10:00:00Z","output":` + string(b) + `}]`
	es.threads[0] = []string{threadNode(true, "surveyor-app", "**bug**\n"+blockingMarker)}
	c, out, err = enforcingReviewer(t, es.URL).noChangeCheck(context.Background(), g(es), j, 9, m)
	if err != nil || c != "success" || !strings.Contains(out.Summary, gateMarker) || !strings.Contains(out.Summary, "no change") && !strings.Contains(out.Summary, "already reviewed") {
		t.Errorf("after a gated review whose thread was resolved: %s %+v %v", c, out, err)
	}
}

func TestQuietAfterIncrementalEnforced(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	rc := &Reconciler{Now: func() time.Time { return now }}
	run := func(conclusion string) []checkRun {
		c := checkRun{Status: "completed", Conclusion: conclusion, StartedAt: now.Add(-2 * time.Hour), CompletedAt: now.Add(-time.Hour)}
		c.Output.Summary = marker(KindIncremental, headNew)
		return []checkRun{c}
	}
	if !rc.quietAfterIncremental(run("success")) || !rc.quietAfterIncremental(run("neutral")) {
		t.Error("a passing incremental check should lead to a final review")
	}
	if rc.quietAfterIncremental(run("failure")) {
		t.Error("a pull request held by blocking findings isn't ready for a final review")
	}
}

func TestParseActivityInstallation(t *testing.T) {
	body := []byte(`{"action":"resolved","pull_request":{"number":7},"repository":{"full_name":"o/r"},"installation":{"id":42},"thread":{"node_id":"T1"}}`)
	a, err := parseActivity("pull_request_review_thread", body, time.Now())
	if err != nil || a.InstallationID != 42 || a.ThreadID != "T1" {
		t.Errorf("activity = %+v, %v", a, err)
	}
	with, _ := json.Marshal(a)
	a.InstallationID = 0
	without, _ := json.Marshal(a)
	if string(with) != string(without) {
		t.Errorf("the installation isn't recorded: %s", with)
	}
}

// A re-delivery of the same head: its own in-progress run is the latest,
// and must not hide the earlier failed review.
func TestNoChangeCheckSameHead(t *testing.T) {
	es := newEnforceServer(t)
	es.runs[headNew] = `[{"id":3,"status":"completed","conclusion":"failure","started_at":"2026-12-04T10:00:00Z","output":{"title":"Review failed: re-run this check","summary":"x"}},` +
		`{"id":9,"status":"in_progress","started_at":"2026-12-04T11:00:00Z","output":{"title":"Reviewing","summary":""}}]`
	m := reviewMeta{Kind: KindIncremental, Since: headNew, Head: headNew, NoChange: true}
	c, _, err := enforcingReviewer(t, es.URL).noChangeCheck(context.Background(), &gh{token: "t", baseURL: es.URL},
		Job{InstallationID: 42, Repo: "o/r", Number: 7, HeadSHA: headNew}, 9, m)
	if err != nil || c != "failure" {
		t.Errorf("same-head re-delivery after a failed review = %s, %v; want failure", c, err)
	}
}

// Shadow-mode threads carry no marker, so a later switch to enforce mode
// doesn't count them.
func TestShadowThreadsUntagged(t *testing.T) {
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,3 @@\n x\n+y\n z\n"
	res := &review.Result{Findings: []review.Finding{{File: "a.go", Line: 2, Severity: review.SeverityImportant, Verdict: review.VerdictConfirmed, Summary: "s", FailureScenario: "f"},
		{File: "a.go", Line: 40, Severity: review.SeverityImportant, Verdict: review.VerdictConfirmed, Summary: "t", FailureScenario: "g"}}}
	_, shadow := buildReview(res, diff, reviewMeta{})
	_, enforced := buildReview(res, diff, reviewMeta{Enforce: true})
	if len(shadow) != 2 || len(enforced) != 2 {
		t.Fatalf("comments: %d shadow, %d enforced", len(shadow), len(enforced))
	}
	for i := range shadow {
		if strings.Contains(shadow[i].Body, blockingMarker) || !strings.HasSuffix(enforced[i].Body, blockingMarker) {
			t.Errorf("comment %d: shadow %q, enforced %q", i, shadow[i].Body, enforced[i].Body)
		}
	}
}

func TestFinalReviewUnthreadedFailsHeadCheck(t *testing.T) {
	es := newEnforceServer(t)
	_, out := gate(0, checkOutput{Summary: "clean"})
	b, _ := json.Marshal(out)
	es.runs[headNew] = `[{"id":5,"status":"completed","conclusion":"success","output":` + string(b) + `}]`
	rv := enforcingReviewer(t, es.URL)
	outside := review.Finding{File: "b.go", Line: 9, Severity: review.SeverityImportant, Verdict: review.VerdictConfirmed, Summary: "s", FailureScenario: "f"}
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1,2 @@\n x\n+y\n"
	err := rv.publish(context.Background(), slog.New(slog.DiscardHandler), Job{InstallationID: 42, Repo: "o/r", Number: 7, HeadSHA: headNew}, 0,
		&review.Result{Findings: []review.Finding{outside}}, diff, reviewMeta{Kind: KindFinal, Head: headNew})
	c := es.createdChecks()
	if err != nil || len(c) != 1 || !strings.Contains(c[0], `"conclusion":"failure"`) || !strings.Contains(c[0], `"status":"completed"`) ||
		!strings.Contains(c[0], `"external_id":"7"`) || !strings.Contains(c[0], `"head_sha":"`+headNew) ||
		strings.Contains(c[0], "gate=threads") || !strings.Contains(c[0], "couldn't be posted as threads") {
		t.Errorf("publish = %v; created checks = %q", err, c)
	}
	if p := es.patch(5); p != "" {
		t.Errorf("the existing check should be left to its own review: %q", p)
	}
}

// The reconciler repairs a thread-gated check whose re-evaluation was lost.
func TestReconcileRegates(t *testing.T) {
	es := newEnforceServer(t)
	_, out := gate(1, checkOutput{Summary: "x"})
	b, _ := json.Marshal(out)
	es.runs[headNew] = `[{"id":9,"status":"completed","conclusion":"failure","started_at":"2026-12-04T10:00:00Z","output":` + string(b) + `}]`
	es.threads[0] = []string{threadNode(true, "surveyor-app", "**bug**\n"+blockingMarker)}
	rv := enforcingReviewer(t, es.URL)
	rc := &Reconciler{Reviewer: rv, Log: slog.New(slog.DiscardHandler)}
	pr := openPR{Number: 7}
	pr.Head.SHA = headNew
	if _, err := rc.reconcilePR(context.Background(), &gh{token: "t", baseURL: es.URL}, 42, "o/r", pr); err != nil {
		t.Fatal(err)
	}
	if p := es.patch(9); !strings.Contains(p, `"conclusion":"success"`) {
		t.Errorf("check = %q", p)
	}
}

// A quiet incremental check that passed, but a blocking thread has since
// been unresolved: the reconciler turns it to failure and, deciding on
// the check as it now stands, starts no final review.
func TestReconcileNoFinalAfterRegateFails(t *testing.T) {
	es := newEnforceServer(t)
	_, out := gate(0, checkOutput{Summary: "x\n" + marker(KindIncremental, headNew)})
	b, _ := json.Marshal(out)
	es.runs[headNew] = `[{"id":9,"status":"completed","conclusion":"success","started_at":"2026-12-04T08:00:00Z","completed_at":"2026-12-04T09:00:00Z","output":` + string(b) + `}]`
	es.threads[0] = []string{threadNode(false, "surveyor-app", "**bug**\n"+blockingMarker)}
	var queued []Job
	var mu sync.Mutex
	srv := &Server{Run: func(_ context.Context, j Job) error { mu.Lock(); queued = append(queued, j); mu.Unlock(); return nil }}
	rv := enforcingReviewer(t, es.URL)
	rv.FinalMinLines = -1
	rc := &Reconciler{Reviewer: rv, Server: srv, Log: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC) }}
	pr := openPR{Number: 7}
	pr.Head.SHA = headNew
	n, err := rc.reconcilePR(context.Background(), &gh{token: "t", baseURL: es.URL}, 42, "o/r", pr)
	srv.Wait()
	if err != nil || n != 0 || len(queued) != 0 {
		t.Errorf("reconcilePR = %d, %v; queued %v; want no final review", n, err, queued)
	}
	if p := es.patch(9); !strings.Contains(p, `"conclusion":"failure"`) {
		t.Errorf("check = %q", p)
	}
}

// A newer head cancelling the job after its review is posted doesn't stop
// the check from completing with the review's verdict.
func TestPublishFinishesAfterCancel(t *testing.T) {
	es := newEnforceServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	es.onReview = cancel
	rv := enforcingReviewer(t, es.URL)
	err := rv.publish(ctx, slog.New(slog.DiscardHandler), Job{InstallationID: 42, Repo: "o/r", Number: 7, HeadSHA: headNew}, 9,
		&review.Result{Coverage: review.Coverage{FinderHitCap: true}}, "", reviewMeta{Kind: KindFull, Head: headNew})
	if p := es.patch(9); err != nil || !strings.Contains(p, `"conclusion":"failure"`) || !strings.Contains(p, "Review incomplete") {
		t.Errorf("publish = %v; check = %q", err, p)
	}
	if superseded(ctx, postedError{errors.New("x")}) {
		t.Error("a failure after posting must not count as superseded")
	}
}

func TestFinalReviewGatesHeadCheck(t *testing.T) {
	blocking := review.Finding{File: "a.go", Line: 2, Severity: review.SeverityImportant, Verdict: review.VerdictConfirmed, Summary: "late find", FailureScenario: "f"}
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,3 @@\n x\n+y\n z\n"
	j := Job{InstallationID: 42, Repo: "o/r", Number: 7, HeadSHA: headNew}
	final := reviewMeta{Kind: KindFinal, Head: headNew}
	run := func(t *testing.T, check string, res *review.Result) string {
		es := newEnforceServer(t)
		es.runs[headNew] = check
		es.threads[0] = []string{threadNode(false, "surveyor-app", "**late find**\n"+blockingMarker)}
		if err := enforcingReviewer(t, es.URL).publish(context.Background(), slog.New(slog.DiscardHandler), j, 0, res, diff, final); err != nil {
			t.Fatal(err)
		}
		return es.patch(5)
	}
	_, out := gate(0, checkOutput{Summary: "clean"})
	b, _ := json.Marshal(out)
	gated := `[{"id":5,"status":"completed","conclusion":"success","output":` + string(b) + `}]`
	shadow := `[{"id":5,"status":"completed","conclusion":"neutral","output":{"title":"Shadow: would approve","summary":"0 blocking\n` + marker(KindIncremental, headNew) + `"}}]`
	incomplete := `[{"id":5,"status":"completed","conclusion":"failure","output":{"title":"Review incomplete: needs a human review","summary":"x\n` + marker(KindFull, headNew) + `"}}]`

	t.Run("an incomplete final review's threads still hold the check", func(t *testing.T) {
		p := run(t, gated, &review.Result{Findings: []review.Finding{blocking}, Coverage: review.Coverage{VerifiersHitCap: 1}})
		if !strings.Contains(p, `"conclusion":"failure"`) || !strings.Contains(p, "gate=threads") {
			t.Errorf("head check = %q", p)
		}
	})
	t.Run("a passing shadow-mode check is adopted", func(t *testing.T) {
		p := run(t, shadow, &review.Result{Findings: []review.Finding{blocking}})
		if !strings.Contains(p, `"conclusion":"failure"`) || !strings.Contains(p, "gate=threads") || !strings.Contains(p, "1 blocking finding open") {
			t.Errorf("head check = %q", p)
		}
	})
	t.Run("an incomplete check is never adopted", func(t *testing.T) {
		if p := run(t, incomplete, &review.Result{Findings: []review.Finding{blocking}}); p != "" {
			t.Errorf("head check = %q; want it left failed and ungated", p)
		}
	})
}

// An unchanged head waits for an earlier review of its change that is
// still publishing, and takes its verdict.
func TestNoChangeCheckWaitsForEarlierReview(t *testing.T) {
	j := Job{InstallationID: 42, Repo: "o/r", Number: 7, HeadSHA: headNew}
	m := reviewMeta{Kind: KindIncremental, Since: headOld, Head: headNew, NoChange: true}
	started := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	running := `[{"id":3,"status":"in_progress","started_at":"` + started + `","output":{"title":"Reviewing","summary":""}}]`
	failed := `[{"id":3,"status":"completed","conclusion":"failure","started_at":"` + started + `","output":{"title":"Review incomplete: needs a human review","summary":"x"}}]`

	t.Run("it finishes: its verdict carries over", func(t *testing.T) {
		es := newEnforceServer(t)
		es.runs[headOld] = running
		go func() {
			time.Sleep(100 * time.Millisecond)
			es.mu.Lock()
			es.runs[headOld] = failed
			es.mu.Unlock()
		}()
		rv := enforcingReviewer(t, es.URL)
		rv.PriorWait = 5 * time.Second
		c, out, err := rv.noChangeCheck(context.Background(), &gh{token: "t", baseURL: es.URL}, j, 9, m)
		if err != nil || c != "failure" || !strings.Contains(out.Summary, "Review incomplete") {
			t.Errorf("= %s %+v %v", c, out, err)
		}
	})
	t.Run("it doesn't finish: fail closed", func(t *testing.T) {
		es := newEnforceServer(t)
		es.runs[headOld] = running
		rv := enforcingReviewer(t, es.URL)
		rv.PriorWait = 100 * time.Millisecond
		c, out, err := rv.noChangeCheck(context.Background(), &gh{token: "t", baseURL: es.URL}, j, 9, m)
		if err != nil || c != "failure" || !strings.Contains(out.Title, "still running") {
			t.Errorf("= %s %+v %v", c, out, err)
		}
	})
	t.Run("a long-lost check doesn't count", func(t *testing.T) {
		es := newEnforceServer(t)
		es.runs[headOld] = `[{"id":3,"status":"in_progress","started_at":"2026-01-01T00:00:00Z","output":{"title":"Reviewing","summary":""}}]`
		rv := enforcingReviewer(t, es.URL)
		rv.PriorWait = 100 * time.Millisecond
		c, _, err := rv.noChangeCheck(context.Background(), &gh{token: "t", baseURL: es.URL}, j, 9, m)
		if err != nil || c != "success" {
			t.Errorf("= %s, %v; want success", c, err)
		}
	})
}

// Failing the head check for unthreaded final-review findings is retried:
// nothing repairs it later.
func TestFailHeadCheckRetries(t *testing.T) {
	es := newEnforceServer(t)
	_, out := gate(0, checkOutput{Summary: "clean"})
	b, _ := json.Marshal(out)
	es.runs[headNew] = `[{"id":5,"status":"completed","conclusion":"success","output":` + string(b) + `}]`
	es.failPatches = 2
	rv := enforcingReviewer(t, es.URL)
	rv.UpdateDelays = []time.Duration{0, time.Millisecond, time.Millisecond}
	if err := rv.failHeadCheck(context.Background(), slog.New(slog.DiscardHandler), &gh{token: "t", baseURL: es.URL}, "o/r", 7, 1); err != nil {
		t.Fatal(err)
	}
	if c := es.createdChecks(); len(c) != 1 || !strings.Contains(c[0], `"conclusion":"failure"`) {
		t.Errorf("created checks = %q", c)
	}
}

func (es *enforceServer) createdChecks() []string {
	es.mu.Lock()
	defer es.mu.Unlock()
	return append([]string(nil), es.created...)
}

// A final review's unthreaded findings fail the head even while its check
// is in progress (a re-run): the failure is a check run of its own.
func TestFailHeadCheckWhileInProgress(t *testing.T) {
	es := newEnforceServer(t)
	es.runs[headNew] = `[{"id":5,"status":"in_progress","output":{"title":"Reviewing","summary":""}}]`
	rv := enforcingReviewer(t, es.URL)
	if err := rv.failHeadCheck(context.Background(), slog.New(slog.DiscardHandler), &gh{token: "t", baseURL: es.URL}, "o/r", 7, 2); err != nil {
		t.Fatal(err)
	}
	if c := es.createdChecks(); len(c) != 1 || !strings.Contains(c[0], `"conclusion":"failure"`) || !strings.Contains(c[0], "2 blocking findings") {
		t.Errorf("created checks = %q", c)
	}
}
