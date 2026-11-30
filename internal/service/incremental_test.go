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
	"github.com/go-steer/surveyor/internal/route"
	"github.com/go-steer/surveyor/internal/source"
)

const (
	headOld = "1111111111111111111111111111111111111111"
	headNew = "2222222222222222222222222222222222222222"
)

func TestMarker(t *testing.T) {
	body := "text\n" + marker(KindIncremental, headNew) + "\n"
	if k, ok := parseMarker(body); !ok || k != KindIncremental {
		t.Errorf("parseMarker = %q, %v", k, ok)
	}
	if k, ok := parseMarker("an older surveyor review"); ok || k != KindFull {
		t.Errorf("a review without a marker was a full review: %q, %v", k, ok)
	}
}

func TestRenderPrior(t *testing.T) {
	reviews := []priorReview{
		{Body: "intro\n- `a.go:3` pre-existing thing\n- `b.go:9` a nit\n"},
		{Body: "- `b.go:9` a nit\n- `c.go:1` outside the diff\n"},
	}
	threads := []thread{{Path: "d.go", Line: 12, Resolved: true, Comments: []threadComment{
		{Author: "go-steer-surveyor", Body: "**Nil map write** (confirmed)\n\nscenario"},
		{Author: "dev", Body: "Declined:\nthe map is always set by New."},
	}}}
	got := renderPrior(reviews, threads)
	for _, want := range []string{"d.go:12 (resolved) Nil map write (confirmed)", "reply from dev: Declined: the map is always set by New.", "`a.go:3`", "`c.go:1`"} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered prior lacks %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "`b.go:9`") != 1 {
		t.Errorf("a finding listed in two reviews should appear once:\n%s", got)
	}
}

// historyServer stubs what plan reads: the App's reviews, the compare API
// and the review threads.
func historyServer(t *testing.T, reviews, compareStatus string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/pulls/7/reviews":
			_, _ = io.WriteString(w, reviews)
		case "/repos/o/r/compare/" + headOld + "..." + headNew:
			if r.Header.Get("Accept") == "application/vnd.github.diff" {
				_, _ = io.WriteString(w, "diff --git a/n.go b/n.go\n--- a/n.go\n+++ b/n.go\n@@ -1 +1,2 @@\n x\n+y\n")
				return
			}
			_, _ = fmt.Fprintf(w, `{"status":%q}`, compareStatus)
		case "/graphql":
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":{"reviewThreads":{"nodes":[
				{"isResolved":false,"path":"n.go","line":2,"comments":{"nodes":[{"author":{"login":"surveyor-app"},"body":"**old finding**"},{"author":{"login":"dev"},"body":"won't fix: intended"}]}},
				{"isResolved":false,"path":"m.go","line":5,"comments":{"nodes":[{"author":{"login":"coderabbitai"},"body":"someone else's"}]}}]}}}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestPlan(t *testing.T) {
	appReview := `[{"user":{"login":"dev"},"body":"lgtm","commit_id":"` + headOld + `","submitted_at":"2026-11-30T10:00:00Z"},
		{"user":{"login":"surveyor-app[bot]"},"body":"review\n- ` + "`z.go:1`" + ` a nit","commit_id":"` + headOld + `","submitted_at":"2026-11-30T09:00:00Z"}]`
	p := review.PullRequest{Repo: "o/r", Number: 7, HeadSHA: headNew}
	j := Job{Repo: "o/r", Number: 7, HeadSHA: headNew}
	run := func(reviews, status string, j Job, slug string) (*review.Incremental, error) {
		srv := historyServer(t, reviews, status)
		defer srv.Close()
		g := &gh{token: "t", baseURL: srv.URL}
		rv := &Reviewer{AppSlug: slug}
		return rv.plan(context.Background(), g, &source.Client{BaseURL: srv.URL}, j, p)
	}

	inc, err := run(appReview, "ahead", j, "surveyor-app")
	if err != nil || inc == nil {
		t.Fatalf("plan = %+v, %v; want an incremental review", inc, err)
	}
	if inc.SinceSHA != headOld || !strings.Contains(inc.Diff, "+y") {
		t.Errorf("incremental = %+v", inc)
	}
	for _, want := range []string{"n.go:2 (open) old finding", "reply from dev: won't fix: intended", "`z.go:1` a nit"} {
		if !strings.Contains(inc.Prior, want) {
			t.Errorf("prior lacks %q:\n%s", want, inc.Prior)
		}
	}
	if strings.Contains(inc.Prior, "someone else's") {
		t.Error("another reviewer's thread should not be in surveyor's history")
	}

	for _, tc := range []struct {
		name, reviews, status, slug string
		job                         Job
	}{
		{"force-push or rebase", appReview, "diverged", "surveyor-app", j},
		{"no earlier surveyor review", `[{"user":{"login":"dev"},"body":"x","commit_id":"` + headOld + `"}]`, "ahead", "surveyor-app", j},
		{"forced full review", appReview, "ahead", "surveyor-app", Job{Repo: "o/r", Number: 7, HeadSHA: headNew, Kind: KindFull}},
		{"final review", appReview, "ahead", "surveyor-app", Job{Repo: "o/r", Number: 7, HeadSHA: headNew, Kind: KindFinal}},
		{"no App slug", appReview, "ahead", "", j},
	} {
		if inc, err := run(tc.reviews, tc.status, tc.job, tc.slug); err != nil || inc != nil {
			t.Errorf("%s: plan = %+v, %v; want a full review", tc.name, inc, err)
		}
	}
}

func TestLaneFor(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler()) // no routing config
	defer srv.Close()
	src := &source.Client{BaseURL: srv.URL}
	rv := &Reviewer{}
	sensitive := "diff --git a/pkg/auth/a.go b/pkg/auth/a.go\n--- a/pkg/auth/a.go\n+++ b/pkg/auth/a.go\n@@ -1 +1,2 @@\n x\n+y\n"
	plain := "diff --git a/pkg/x/a.go b/pkg/x/a.go\n--- a/pkg/x/a.go\n+++ b/pkg/x/a.go\n@@ -1 +1,2 @@\n x\n+y\n"
	p := review.PullRequest{Repo: "o/r", BaseSHA: "b", Diff: sensitive}
	ctx, log := context.Background(), slog.Default()

	if d, _ := rv.laneFor(ctx, log, src, p, KindFull, nil); d.Lane != route.Deep {
		t.Errorf("full review of a sensitive change: %v, want deep", d)
	}
	if d, _ := rv.laneFor(ctx, log, src, p, KindIncremental, &review.Incremental{Diff: sensitive}); d.Lane != route.Default || !strings.Contains(d.String(), "at most the default lane") {
		t.Errorf("incremental review: %v, want default (capped)", d)
	}
	p.Diff = plain
	if d, _ := rv.laneFor(ctx, log, src, p, KindFinal, nil); d.Lane != route.Deep || !strings.Contains(d.String(), "final review") {
		t.Errorf("final review of a default change: %v, want deep", d)
	}
	p.Diff = "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1,2 @@\n x\n+y\n"
	if d, _ := rv.laneFor(ctx, log, src, p, KindFinal, nil); d.Lane != route.Light {
		t.Errorf("final review of a docs change: %v, want light", d)
	}
}

// A push's review waits Settle; a newer push replaces it while it waits,
// so only the last head of a burst is reviewed.
func TestSettle(t *testing.T) {
	var mu sync.Mutex
	var heads []string
	s := &Server{Settle: 200 * time.Millisecond, Run: func(_ context.Context, j Job) error {
		mu.Lock()
		heads = append(heads, j.HeadSHA)
		mu.Unlock()
		return nil
	}}
	t0 := time.Now()
	for i, h := range []string{"a", "b", "c"} {
		if err := s.enqueue(Job{Repo: "o/r", Number: 1, HeadSHA: h, Settle: true, UpdatedAt: t0.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	s.Wait()
	if fmt.Sprint(heads) != "[c]" || time.Since(t0) < 200*time.Millisecond {
		t.Errorf("reviewed %v after %v; want only [c], after the settle time", heads, time.Since(t0))
	}
	// An explicit request (no Settle) starts at once.
	heads = nil
	t1 := time.Now()
	_ = s.enqueue(Job{Repo: "o/r", Number: 2, HeadSHA: "d"})
	s.Wait()
	if fmt.Sprint(heads) != "[d]" || time.Since(t1) >= 200*time.Millisecond {
		t.Errorf("an explicit request waited: %v after %v", heads, time.Since(t1))
	}
}

func TestReconcileFinal(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ts := func(ago time.Duration) string { return now.Add(-ago).UTC().Format(time.RFC3339) }
	incremental := func(ago time.Duration, _ string) string {
		return fmt.Sprintf(`[{"status":"completed","conclusion":"neutral","started_at":%q,"completed_at":%q,"output":{"summary":%q}}]`,
			ts(ago+time.Minute), ts(ago), "done\n"+marker(KindIncremental, headOld))
	}
	checks := map[string]string{
		"sha1": incremental(40*time.Minute, "sha1"), // quiet: final review
		"sha2": incremental(10*time.Minute, "sha2"), // not quiet yet
		"sha3": incremental(40*time.Minute, "sha3"), // final already posted
		"sha4": `[{"status":"completed","conclusion":"neutral","started_at":"` + ts(time.Hour) + `","completed_at":"` + ts(time.Hour) + `","output":{"summary":"full"}}]`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app/installations":
			_, _ = fmt.Fprint(w, `[{"id":5}]`)
		case r.URL.Path == "/app/installations/5/access_tokens":
			_, _ = fmt.Fprintf(w, `{"token":"t","expires_at":%q}`, now.Add(time.Hour).UTC().Format(time.RFC3339))
		case r.URL.Path == "/installation/repositories":
			_, _ = fmt.Fprint(w, `{"repositories":[{"full_name":"o/r"}]}`)
		case r.URL.Path == "/repos/o/r/pulls":
			var prs []string
			for n := 1; n <= 4; n++ {
				prs = append(prs, fmt.Sprintf(`{"number":%d,"updated_at":%q,"head":{"sha":"sha%d"},"user":{"login":"u"}}`, n, ts(0), n))
			}
			_, _ = fmt.Fprint(w, "["+strings.Join(prs, ",")+"]")
		case r.URL.Path == "/repos/o/r/pulls/3/reviews":
			_, _ = fmt.Fprintf(w, `[{"user":{"login":"surveyor-app[bot]"},"body":%q,"commit_id":"sha3"}]`, "x\n"+marker(KindFinal, headOld))
		case strings.HasSuffix(r.URL.Path, "/reviews"):
			_, _ = fmt.Fprint(w, `[]`)
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			sha := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/o/r/commits/"), "/check-runs")
			_, _ = fmt.Fprintf(w, `{"check_runs":%s}`, checks[sha])
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	var mu sync.Mutex
	var got []Job
	s := &Server{Run: func(_ context.Context, j Job) error {
		mu.Lock()
		got = append(got, j)
		mu.Unlock()
		return nil
	}}
	rv := &Reviewer{App: &ghapp.Client{AppID: "7", Key: key, BaseURL: srv.URL}, GitHubAPI: srv.URL, AppSlug: "surveyor-app"}
	rc := &Reconciler{Reviewer: rv, Server: s}
	n, err := rc.Pass(context.Background())
	s.Wait()
	if err != nil || n != 1 || len(got) != 1 || got[0].Number != 1 || got[0].Kind != KindFinal {
		t.Fatalf("Pass = %d, %v; queued %+v; want one final review, of #1", n, err, got)
	}
	// The next pass doesn't queue it again.
	if n, err := rc.Pass(context.Background()); err != nil || n != 0 {
		t.Errorf("second pass queued %d, %v; want 0", n, err)
	}
}

// A final review publishes its review but no check run.
func TestPublishFinalPostsNoCheck(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		if r.URL.Path == "/app/installations/42/access_tokens" {
			_, _ = fmt.Fprintf(w, `{"token":"t","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			return
		}
		body, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/reviews") && (!strings.Contains(string(body), "Final review") || !strings.Contains(string(body), "kind=final head="+headNew)) {
			t.Errorf("final review body = %s", body)
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	rv := &Reviewer{App: &ghapp.Client{AppID: "1", Key: key, BaseURL: srv.URL}, GitHubAPI: srv.URL}
	res := &review.Result{}
	if err := rv.publish(context.Background(), slog.Default(), Job{InstallationID: 42, Repo: "o/r", Number: 7, HeadSHA: headNew, Kind: KindFinal}, 0, res, "",
		reviewMeta{Kind: KindFinal, Head: headNew}); err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if strings.Contains(p, "check-runs") {
			t.Errorf("a final review touched a check run: %v", paths)
		}
	}
}

// One repository failing doesn't stop the pass: the others are still
// reconciled, and the failure is returned.
func TestReconcileContinuesPastFailures(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app/installations":
			_, _ = fmt.Fprint(w, `[{"id":5}]`)
		case r.URL.Path == "/app/installations/5/access_tokens":
			_, _ = fmt.Fprintf(w, `{"token":"t","expires_at":%q}`, now.Add(time.Hour).UTC().Format(time.RFC3339))
		case r.URL.Path == "/installation/repositories":
			_, _ = fmt.Fprint(w, `{"repositories":[{"full_name":"o/broken"},{"full_name":"o/ok"}]}`)
		case r.URL.Path == "/repos/o/broken/pulls":
			http.Error(w, "boom", http.StatusInternalServerError)
		case r.URL.Path == "/repos/o/ok/pulls":
			_, _ = fmt.Fprint(w, `[{"number":1,"head":{"sha":"abc"},"user":{"login":"u"}}]`)
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			_, _ = fmt.Fprint(w, `{"check_runs":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	var mu sync.Mutex
	var got []string
	s := &Server{Run: func(_ context.Context, j Job) error {
		mu.Lock()
		got = append(got, j.Key())
		mu.Unlock()
		return nil
	}}
	rv := &Reviewer{App: &ghapp.Client{AppID: "7", Key: key, BaseURL: srv.URL}, GitHubAPI: srv.URL}
	n, err := (&Reconciler{Reviewer: rv, Server: s}).Pass(context.Background())
	s.Wait()
	if n != 1 || fmt.Sprint(got) != "[o/ok#1]" || err == nil || !strings.Contains(err.Error(), "o/broken") {
		t.Errorf("Pass = %d, %v; reviewed %v; want o/ok#1 reviewed and o/broken's failure reported", n, err, got)
	}
}

// A failed terminal check update is retried.
func TestFinishCheckReliably(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			http.Error(w, "flaky", http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	(&Reviewer{}).finishCheckReliably(context.Background(), slog.Default(), &gh{token: "t", baseURL: srv.URL}, "o/r", 9, "failure", checkOutput{Title: "x"})
	if calls != 2 {
		t.Errorf("check update calls = %d, want 2 (one failure, one retry)", calls)
	}
}
