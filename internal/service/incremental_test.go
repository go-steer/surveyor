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
	"sort"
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
	head5   = "5555555555555555555555555555555555555555"
	head6   = "6666666666666666666666666666666666666666"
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

const base = "3333333333333333333333333333333333333333"

// fd is a diff of one file adding lines.
func fd(path string, lines ...string) string {
	return fmt.Sprintf("diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1 +1,%d @@\n x\n", path, path, path, path, len(lines)+1) + strings.Join(lines, "\n") + "\n"
}

// historyServer stubs what plan reads: the App's reviews, the compare API
// (the new commits since headOld, and the change as it stood at headOld,
// or 404 for an empty oldChange) and the review threads.
func historyServer(t *testing.T, reviews, compareStatus, oldChange string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		diff := r.Header.Get("Accept") == "application/vnd.github.diff"
		switch r.URL.Path {
		case "/repos/o/r/pulls/7/reviews":
			_, _ = io.WriteString(w, reviews)
		case "/repos/o/r/compare/" + headOld + "..." + headNew:
			if diff {
				// The new commits: base.go is what a merge from the base
				// branch would bring in, h.go a file the change drops.
				_, _ = io.WriteString(w, fd("n.go", "+y")+fd("base.go", "+b")+
					"diff --git a/h.go b/h.go\ndeleted file mode 100644\n--- a/h.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-h\n")
				return
			}
			status, merge, _ := strings.Cut(compareStatus, "+")
			commits := `[{"parents":[{}]}]`
			if merge == "merge" {
				commits = `[{"parents":[{}]},{"parents":[{},{}]}]`
			}
			_, _ = fmt.Fprintf(w, `{"status":%q,"commits":%s}`, status, commits)
		case "/repos/o/r/compare/" + base + "..." + headOld:
			if oldChange == "" || !diff {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, oldChange)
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
	now := fd("n.go", "+x", "+y") + fd("o.go", "+o")
	before := fd("n.go", "+x") + fd("o.go", "+o")
	p := review.PullRequest{Repo: "o/r", Number: 7, BaseSHA: base, HeadSHA: headNew, Diff: now}
	j := Job{Repo: "o/r", Number: 7, HeadSHA: headNew}
	run := func(reviews, status, oldChange string, j Job, slug string) (*review.Incremental, error) {
		srv := historyServer(t, reviews, status, oldChange)
		defer srv.Close()
		g := &gh{token: "t", baseURL: srv.URL}
		rv := &Reviewer{AppSlug: slug}
		return rv.plan(context.Background(), g, &source.Client{BaseURL: srv.URL}, j, p)
	}

	// New commits: just their changes, without what the merge from the
	// base branch brought in.
	inc, err := run(appReview, "ahead", before, j, "surveyor-app")
	if err != nil || inc == nil {
		t.Fatalf("plan = %+v, %v; want an incremental review", inc, err)
	}
	if inc.SinceSHA != headOld || inc.Diff != fd("n.go", "+y") || inc.Rebased {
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

	// New commits that merge the base branch in: the changed files' whole
	// current changes, as after a rebase.
	if inc, err := run(appReview, "ahead+merge", before, j, "surveyor-app"); err != nil || inc == nil || inc.Diff != fd("n.go", "+x", "+y") || !inc.Rebased {
		t.Errorf("merge from base: plan = %+v, %v; want n.go's whole change", inc, err)
	}
	// A dropped file: the new commits' deletion of it is reviewed; after
	// a rebase there is none to show, so the review is full.
	withHelper := before + fd("h.go", "+h")
	if inc, err := run(appReview, "ahead", withHelper, j, "surveyor-app"); err != nil || inc == nil || !strings.Contains(inc.Diff, "deleted file mode") || !strings.Contains(inc.Diff, "+y") {
		t.Errorf("dropped file: plan = %+v, %v; want n.go's step and h.go's deletion", inc, err)
	}
	if inc, err := run(appReview, "diverged", withHelper, j, "surveyor-app"); err != nil || inc != nil {
		t.Errorf("dropped file after a rebase: plan = %+v, %v; want a full review", inc, err)
	}
	if inc, err := run(appReview, "diverged", now+fd("h.go", "+h"), j, "surveyor-app"); err != nil || inc != nil {
		t.Errorf("only a dropped file, after a rebase: plan = %+v, %v; want a full review, not 'no change'", inc, err)
	}

	// A rebase: the changed files' whole current changes.
	if inc, err := run(appReview, "diverged", before, j, "surveyor-app"); err != nil || inc == nil || inc.Diff != fd("n.go", "+x", "+y") || !inc.Rebased {
		t.Errorf("rebase: plan = %+v, %v; want n.go's whole change", inc, err)
	}
	// A rebase that left the change alone: nothing to review.
	if inc, err := run(appReview, "diverged", now, j, "surveyor-app"); err != nil || inc == nil || inc.Diff != "" {
		t.Errorf("unchanged rebase: plan = %+v, %v; want an empty incremental review", inc, err)
	}
	// A head already reviewed (a reopened pull request): nothing to review.
	again := Job{Repo: "o/r", Number: 7, HeadSHA: headOld}
	p.HeadSHA = headOld
	if inc, err := run(appReview, "identical", "", again, "surveyor-app"); err != nil || inc == nil || inc.Diff != "" || inc.SinceSHA != headOld {
		t.Errorf("head already reviewed: plan = %+v, %v; want an empty incremental review", inc, err)
	}
	p.HeadSHA = headNew

	for _, tc := range []struct {
		name, reviews, status, old, slug string
		job                              Job
	}{
		{"earlier head gone", appReview, "diverged", "", "surveyor-app", j},
		{"no earlier surveyor review", `[{"user":{"login":"dev"},"body":"x","commit_id":"` + headOld + `"}]`, "ahead", before, "surveyor-app", j},
		{"forced full review", appReview, "ahead", before, "surveyor-app", Job{Repo: "o/r", Number: 7, HeadSHA: headNew, Kind: KindFull}},
		{"final review", appReview, "ahead", before, "surveyor-app", Job{Repo: "o/r", Number: 7, HeadSHA: headNew, Kind: KindFinal}},
		{"no App slug", appReview, "ahead", before, "", j},
	} {
		if inc, err := run(tc.reviews, tc.status, tc.old, tc.job, tc.slug); err != nil || inc != nil {
			t.Errorf("%s: plan = %+v, %v; want a full review", tc.name, inc, err)
		}
	}
}

func TestLaneFor(t *testing.T) {
	sensitive := fd("pkg/auth/a.go", "+y")
	plain := fd("pkg/x/a.go", "+y")
	reviews := "[]"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/pulls/7/reviews":
			_, _ = io.WriteString(w, reviews)
		case "/repos/o/r/compare/" + base + "..." + headOld: // the change at the full review
			_, _ = io.WriteString(w, plain)
		default:
			http.NotFound(w, r) // no routing config
		}
	}))
	defer srv.Close()
	src, g := &source.Client{BaseURL: srv.URL}, &gh{token: "t", baseURL: srv.URL}
	rv := &Reviewer{AppSlug: "surveyor-app"}
	p := review.PullRequest{Repo: "o/r", Number: 7, BaseSHA: base, HeadSHA: headNew, Diff: sensitive}
	ctx, log := context.Background(), slog.Default()

	if d, _ := rv.laneFor(ctx, log, g, src, p, KindFull, nil); d.Lane != route.Deep {
		t.Errorf("full review of a sensitive change: %v, want deep", d)
	}
	if d, _ := rv.laneFor(ctx, log, g, src, p, KindIncremental, &review.Incremental{Diff: sensitive}); d.Lane != route.Default || !strings.Contains(d.String(), "at most the default lane") {
		t.Errorf("incremental review: %v, want default (capped)", d)
	}
	// With no whole-change review yet, a final review routes the whole
	// change, and never light.
	p.Diff = plain
	if d, _ := rv.laneFor(ctx, log, g, src, p, KindFinal, nil); d.Lane != route.Default {
		t.Errorf("final review of a default change: %v, want default", d)
	}
	p.Diff = fd("README.md", "+y")
	if d, _ := rv.laneFor(ctx, log, g, src, p, KindFinal, nil); d.Lane != route.Default {
		t.Errorf("final review of a docs change: %v, want default", d)
	}
	// After a full review of the plain file, adding a sensitive one makes
	// the final review deep; the plain file alone wouldn't.
	reviews = fmt.Sprintf(`[{"user":{"login":"surveyor-app[bot]"},"body":%q,"commit_id":%q}]`, "x\n"+marker(KindFull, headOld), headOld)
	p.Diff = plain + sensitive
	if d, err := rv.laneFor(ctx, log, g, src, p, KindFinal, nil); err != nil || d.Lane != route.Deep || !strings.Contains(d.String(), "1 lines changed since the whole-change review") {
		t.Errorf("final review after a sensitive change: %v, %v; want deep", d, err)
	}
	p.Diff = plain
	if d, err := rv.laneFor(ctx, log, g, src, p, KindFinal, nil); err != nil || d.Lane != route.Default || d.Lines != 0 {
		t.Errorf("final review with nothing changed since the full review: %v (%d lines), %v; want default, 0 lines", d, d.Lines, err)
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
		head5:  incremental(40*time.Minute, head5), // little changed since the full review: skipped
		head6:  incremental(40*time.Minute, head6), // much changed: final review
	}
	heads := map[int]string{1: "sha1", 2: "sha2", 3: "sha3", 4: "sha4", 5: head5, 6: head6}
	atFull := fd("pkg/x/a.go", "+a")
	changes := map[string]string{
		head5: atFull + fd("pkg/x/b.go", "+b"),
		head6: atFull + fd("pkg/x/b.go", strings.Split(strings.Repeat("+b\n", DefaultFinalMinLines), "\n")[:DefaultFinalMinLines]...),
	}
	fullReview := fmt.Sprintf(`[{"user":{"login":"surveyor-app[bot]"},"body":%q,"commit_id":%q}]`, "x\n"+marker(KindFull, headOld), headOld)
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
			for n := 1; n <= 6; n++ {
				prs = append(prs, fmt.Sprintf(`{"number":%d,"updated_at":%q,"head":{"sha":%q},"user":{"login":"u"}}`, n, ts(0), heads[n]))
			}
			_, _ = fmt.Fprint(w, "["+strings.Join(prs, ",")+"]")
		case r.URL.Path == "/repos/o/r/pulls/3/reviews":
			_, _ = fmt.Fprintf(w, `[{"user":{"login":"surveyor-app[bot]"},"body":%q,"commit_id":"sha3"}]`, "x\n"+marker(KindFinal, headOld))
		case r.URL.Path == "/repos/o/r/pulls/5/reviews" || r.URL.Path == "/repos/o/r/pulls/6/reviews":
			_, _ = fmt.Fprint(w, fullReview)
		case r.URL.Path == "/repos/o/r/pulls/5" || r.URL.Path == "/repos/o/r/pulls/6":
			_, _ = fmt.Fprintf(w, `{"base":{"sha":%q},"head":{"sha":%q}}`, base, heads[int(r.URL.Path[len(r.URL.Path)-1]-'0')])
		case r.URL.Path == "/repos/o/r/compare/"+base+"..."+headOld:
			_, _ = fmt.Fprint(w, atFull)
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/compare/"+base+"..."):
			_, _ = fmt.Fprint(w, changes[strings.TrimPrefix(r.URL.Path, "/repos/o/r/compare/"+base+"...")])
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
	sort.Slice(got, func(a, b int) bool { return got[a].Number < got[b].Number })
	if err != nil || n != 2 || len(got) != 2 || got[0].Number != 1 || got[1].Number != 6 || got[0].Kind != KindFinal || got[1].Kind != KindFinal {
		t.Fatalf("Pass = %d, %v; queued %+v; want final reviews of #1 and #6", n, err, got)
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

// A rebase that leaves the change alone ends its check neutral, as an
// incremental review, without a model, a checkout or a posted review.
func TestRunNoChangeSinceLastReview(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	change := fd("pkg/x/a.go", "+a")
	var mu sync.Mutex
	var calls []string
	var finished string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		diff := r.Header.Get("Accept") == "application/vnd.github.diff"
		switch {
		case r.URL.Path == "/app/installations/42/access_tokens":
			_, _ = fmt.Fprintf(w, `{"token":"t","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/check-runs":
			_, _ = io.WriteString(w, `{"id":9}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/o/r/check-runs/9":
			mu.Lock()
			finished = string(body)
			mu.Unlock()
			_, _ = io.WriteString(w, `{}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/7/reviews":
			_, _ = fmt.Fprintf(w, `[{"user":{"login":"surveyor-app[bot]"},"body":%q,"commit_id":%q}]`, "x\n"+marker(KindFull, headOld), headOld)
		case r.URL.Path == "/repos/o/r/pulls/7" && !diff:
			_, _ = fmt.Fprintf(w, `{"base":{"sha":%q},"head":{"sha":%q}}`, base, headNew)
		case r.URL.Path == "/repos/o/r/pulls/7",
			r.URL.Path == "/repos/o/r/compare/"+base+"..."+headNew,
			r.URL.Path == "/repos/o/r/compare/"+base+"..."+headOld:
			_, _ = io.WriteString(w, change) // the same change before and after the rebase
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/compare/"+headOld+"..."):
			_, _ = io.WriteString(w, `{"status":"diverged"}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer srv.Close()
	rv := &Reviewer{App: &ghapp.Client{AppID: "1", Key: key, BaseURL: srv.URL}, GitHubAPI: srv.URL, AppSlug: "surveyor-app",
		Store: NewStore(""), RetryDelays: []time.Duration{}}
	if err := rv.Run(context.Background(), Job{InstallationID: 42, Repo: "o/r", Number: 7, HeadSHA: headNew}); err != nil {
		t.Fatalf("Run = %v (calls %v)", err, calls)
	}
	if !strings.Contains(finished, `"conclusion":"neutral"`) || !strings.Contains(finished, "no change since the last review") ||
		!strings.Contains(finished, "kind=incremental head="+headNew) {
		t.Errorf("check finished with %s", finished)
	}
	for _, c := range calls {
		if c == "POST /repos/o/r/pulls/7/reviews" {
			t.Errorf("posted a review: %v", calls)
		}
	}
}
