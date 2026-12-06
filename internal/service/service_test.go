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
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/oauth2"

	"github.com/go-steer/surveyor/internal/ghapp"
	"github.com/go-steer/surveyor/internal/review"
	"github.com/go-steer/surveyor/internal/route"
	"github.com/go-steer/surveyor/internal/source"
)

func sign(secret, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func TestVerifySignature(t *testing.T) {
	secret, body := []byte("s3cret"), []byte(`{"a":1}`)
	if !verifySignature(secret, body, sign(secret, body)) {
		t.Error("a correct signature should verify")
	}
	for _, h := range []string{"", "sha256=", "sha256=zz", sign([]byte("other"), body), sign(secret, []byte(`{"a":2}`)), strings.TrimPrefix(sign(secret, body), "sha256=")} {
		if verifySignature(secret, body, h) {
			t.Errorf("signature %q should not verify", h)
		}
	}
	if verifySignature(nil, body, sign(nil, body)) {
		t.Error("an empty secret must never verify")
	}
}

func prPayload(action string, draft bool) []byte {
	return []byte(`{"action":"` + action + `","pull_request":{"number":7,"draft":` + map[bool]string{true: "true", false: "false"}[draft] +
		`,"updated_at":"2026-11-29T10:00:00Z","head":{"sha":"abc123"},"user":{"login":"Gari"}},"repository":{"full_name":"go-steer/core-agent"},"installation":{"id":42}}`)
}

func TestParseEvent(t *testing.T) {
	j, err := parseEvent("pull_request", prPayload("synchronize", false))
	if err != nil || j == nil || *j != (Job{InstallationID: 42, Repo: "go-steer/core-agent", Number: 7, HeadSHA: "abc123", Author: "Gari",
		UpdatedAt: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC), Settle: true}) {
		t.Errorf("synchronize: job %+v, err %v", j, err)
	}
	for _, tc := range []struct {
		action string
		draft  bool
	}{{"opened", true}, {"closed", false}, {"labeled", false}} {
		if j, err := parseEvent("pull_request", prPayload(tc.action, tc.draft)); err != nil || j != nil {
			t.Errorf("%s (draft %v): want no job, got %+v, %v", tc.action, tc.draft, j, err)
		}
	}
	labeled := func(label, state string) []byte {
		return []byte(`{"action":"labeled","label":{"name":"` + label + `"},"pull_request":{"number":7,"state":"` + state +
			`","head":{"sha":"abc123"},"user":{"login":"Gari"}},"repository":{"full_name":"o/r"},"installation":{"id":42}}`)
	}
	if j, err := parseEvent("pull_request", prPayload("ready_for_review", false)); err != nil || j == nil || j.Settle || j.Kind != "" {
		t.Errorf("ready_for_review should start at once, incrementally if it can: %+v, %v", j, err)
	}
	if j, err := parseEvent("pull_request", labeled("Review:Deep", "open")); err != nil || j == nil || j.HeadSHA != "abc123" || j.Kind != KindFull || j.Settle {
		t.Errorf("adding review:deep should re-review the head: %+v, %v", j, err)
	}
	for _, tc := range [][2]string{{"bug", "open"}, {"review:deep", "closed"}} {
		if j, _ := parseEvent("pull_request", labeled(tc[0], tc[1])); j != nil {
			t.Errorf("label %q on a %s pull request: want no job, got %+v", tc[0], tc[1], j)
		}
	}
	rerun := []byte(`{"action":"rerequested","check_run":{"name":"surveyor","head_sha":"def456","pull_requests":[{"number":9}]},"repository":{"full_name":"o/r"},"installation":{"id":1}}`)
	if j, _ := parseEvent("check_run", rerun); j == nil || j.Number != 9 || j.HeadSHA != "def456" || j.Kind != KindFull || j.Settle {
		t.Errorf("check_run rerequested: %+v", j)
	}
	fork := []byte(`{"action":"rerequested","check_run":{"name":"surveyor","head_sha":"def456","external_id":"11","pull_requests":[]},"repository":{"full_name":"o/r"},"installation":{"id":1}}`)
	if j, _ := parseEvent("check_run", fork); j == nil || j.Number != 11 || j.HeadSHA != "def456" {
		t.Errorf("a fork's check re-run should use external_id: %+v", j)
	}
	unknown := []byte(`{"action":"rerequested","check_run":{"name":"surveyor","head_sha":"def456","pull_requests":[]}}`)
	if j, _ := parseEvent("check_run", unknown); j != nil {
		t.Errorf("a re-run with no pull request should not start a review: %+v", j)
	}
	other := []byte(`{"action":"rerequested","check_run":{"name":"ci","head_sha":"x","external_id":"9","pull_requests":[{"number":9}]}}`)
	if j, _ := parseEvent("check_run", other); j != nil {
		t.Errorf("another check's rerun should not start a review: %+v", j)
	}
	if j, _ := parseEvent("ping", []byte(`{}`)); j != nil {
		t.Errorf("ping: %+v", j)
	}
	if _, err := parseEvent("pull_request", []byte(`{`)); err == nil {
		t.Error("malformed payload: want an error")
	}
}

func TestWebhookHandler(t *testing.T) {
	secret := []byte("s3cret")
	var mu sync.Mutex
	var got []Job
	s := &Server{WebhookSecret: secret, Run: func(_ context.Context, j Job) error {
		mu.Lock()
		got = append(got, j)
		mu.Unlock()
		return nil
	}}
	h := s.Handler()
	post := func(event string, body []byte, sig string) int {
		req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-Hub-Signature-256", sig)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	body := prPayload("opened", false)
	if code := post("pull_request", body, sign([]byte("wrong"), body)); code != http.StatusUnauthorized {
		t.Errorf("bad signature: %d, want 401", code)
	}
	if code := post("pull_request", body, sign(secret, body)); code != http.StatusAccepted {
		t.Errorf("good delivery: %d, want 202", code)
	}
	ping := []byte(`{"zen":"x"}`)
	if code := post("ping", ping, sign(secret, ping)); code != http.StatusNoContent {
		t.Errorf("ping: %d, want 204", code)
	}
	s.Wait()
	if len(got) != 1 || got[0].Number != 7 {
		t.Errorf("runs = %+v, want one for #7", got)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("healthz: %d", rec.Code)
	}
}

// TestOlderDeliveryDoesNotReplaceNewer: a late delivery for an older head
// neither cancels the review of a newer head nor runs, even after that
// review is done; a re-run of the head in review replaces it, a re-run of
// another head does not.
func TestOlderDeliveryDoesNotReplaceNewer(t *testing.T) {
	t1 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	release := make(chan struct{})
	started := make(chan Job, 4)
	var mu sync.Mutex
	var ran []string
	s := &Server{Run: func(ctx context.Context, j Job) error {
		mu.Lock()
		ran = append(ran, j.HeadSHA)
		mu.Unlock()
		started <- j
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	newer := Job{Repo: "o/r", Number: 1, HeadSHA: "B", UpdatedAt: t2}
	older := Job{Repo: "o/r", Number: 1, HeadSHA: "A", UpdatedAt: t1}
	if err := s.enqueue(newer); err != nil {
		t.Fatal(err)
	}
	<-started
	if err := s.enqueue(older); !errors.Is(err, errStale) {
		t.Errorf("older delivery: err %v, want errStale", err)
	}
	if err := s.enqueue(Job{Repo: "o/r", Number: 1, HeadSHA: "A"}); !errors.Is(err, errStale) {
		t.Errorf("re-run of another head while B is in review: err %v, want errStale", err)
	}
	if err := s.enqueue(Job{Repo: "o/r", Number: 1, HeadSHA: "B"}); err != nil {
		t.Errorf("re-run of the head in review: %v", err)
	}
	<-started
	close(release)
	s.Wait()
	if err := s.enqueue(older); !errors.Is(err, errStale) {
		t.Errorf("older delivery after B finished: err %v, want errStale", err)
	}
	s.Wait()
	if want := []string{"B", "B"}; !reflect.DeepEqual(ran, want) {
		t.Errorf("ran %v, want %v", ran, want)
	}
}

// TestNewerHeadCancelsOlder: a push while a review runs cancels it.
func TestNewerHeadCancelsOlder(t *testing.T) {
	started := make(chan string, 2)
	var mu sync.Mutex
	result := map[string]error{}
	s := &Server{Run: func(ctx context.Context, j Job) error {
		started <- j.HeadSHA
		if j.HeadSHA == "old" {
			<-ctx.Done()
		}
		mu.Lock()
		result[j.HeadSHA] = ctx.Err()
		mu.Unlock()
		return ctx.Err()
	}}
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	_ = s.enqueue(Job{Repo: "o/r", Number: 1, HeadSHA: "old", UpdatedAt: t0})
	if h := <-started; h != "old" {
		t.Fatalf("first run = %s", h)
	}
	_ = s.enqueue(Job{Repo: "o/r", Number: 1, HeadSHA: "new", UpdatedAt: t0.Add(time.Minute)})
	_ = s.enqueue(Job{Repo: "o/r", Number: 2, HeadSHA: "other-pr", UpdatedAt: t0})
	s.Wait()
	if result["old"] == nil || result["new"] != nil || result["other-pr"] != nil {
		t.Errorf("results = %v; want only the old head cancelled", result)
	}
	if len(s.running) != 0 {
		t.Errorf("running = %v after all jobs finished, want empty", s.running)
	}
}

func TestDiffLines(t *testing.T) {
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -10,4 +10,5 @@ func f() {\n ctx\n-old\n+new1\n+new2\n ctx2\n\\ No newline at end of file\ndiff --git a/gone.go b/gone.go\n--- a/gone.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n"
	got := diffLines(diff)
	want := map[int]bool{10: true, 11: true, 12: true, 13: true}
	for l := range want {
		if !got["a.go"][l] {
			t.Errorf("a.go line %d missing from %v", l, got["a.go"])
		}
	}
	if len(got["a.go"]) != len(want) {
		t.Errorf("a.go lines = %v, want %v", got["a.go"], want)
	}
	if _, ok := got["gone.go"]; ok {
		t.Error("a deleted file has no new-side lines")
	}
}

func TestBuildReview(t *testing.T) {
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,3 @@\n x\n+y\n z\n"
	res := &review.Result{Findings: []review.Finding{
		{File: "a.go", Line: 2, Severity: review.SeverityImportant, Verdict: review.VerdictConfirmed, Summary: "inline one", FailureScenario: "f"},
		{File: "b.go", Line: 9, Severity: review.SeverityImportant, Verdict: review.VerdictPlausible, Summary: "outside the diff", FailureScenario: "g"},
		{File: "a.go", Line: 40, Severity: review.SeverityImportant, Verdict: review.VerdictConfirmed, Summary: "unchanged line", FailureScenario: "h"},
		{File: "a.go", Line: 1, Severity: review.SeverityNit, Summary: "a nit"},
		{File: "c.go", Line: 3, Severity: review.SeverityPreExisting, Summary: "old bug"},
		{File: "a.go", Line: 3, Severity: review.SeverityShouldFix, Verdict: review.VerdictConfirmed, Summary: "worth fixing", FailureScenario: "i"},
	}}
	body, comments := buildReview(res, diff, reviewMeta{})
	if len(comments) != 3 || comments[0].Path != "a.go" || comments[0].Line != 2 || comments[0].Side != "RIGHT" || !strings.Contains(comments[0].Body, "inline one") {
		t.Fatalf("comments = %+v; want the in-diff blocking finding first", comments)
	}
	if comments[2].Line != 3 || !strings.Contains(comments[2].Body, "should fix, not blocking") {
		t.Errorf("should-fix thread = %+v", comments[2])
	}
	// A finding on an unchanged line of a changed file is still a thread,
	// on the nearest line the diff shows (a.go shows lines 1-3).
	if comments[1].Line != 3 || !strings.Contains(comments[1].Body, "About line 40") || !strings.Contains(comments[1].Body, "unchanged line") {
		t.Errorf("unchanged-line finding = %+v; want a thread on line 3 naming line 40", comments[1])
	}
	for _, want := range []string{"shadow mode", "would request changes", "Blocking, in files this change doesn't touch", "`b.go:9`", "Pre-existing", "old bug", "Nits (1)", "a nit"} {
		if !strings.Contains(body, want) {
			t.Errorf("review body lacks %q:\n%s", want, body)
		}
	}
	if !strings.HasPrefix(comments[1].Body, "**unchanged line**") {
		t.Errorf("a thread's first line is its finding (incremental reviews read it as the headline): %q", comments[1].Body)
	}
	if at, ok := nearestLine(map[int]bool{10: true, 20: true}, 15); !ok || at != 10 {
		t.Errorf("nearestLine tie = %d, %v; want the earlier line", at, ok)
	}
	if _, ok := nearestLine(nil, 5); ok {
		t.Error("a file with no commentable lines has no nearest line")
	}
	if strings.Contains(body, "inline one") || strings.Contains(body, "unchanged line") {
		t.Error("an inline finding should not repeat in the body")
	}
	out := checkSummary(&review.Result{Coverage: review.Coverage{DiffTruncated: true}}, reviewMeta{})
	if out.Title != "Review incomplete: needs a human review" || !strings.Contains(out.Summary, "over the prompt cap") || strings.Contains(out.Summary, "Lane") {
		t.Errorf("check output = %+v", out)
	}
	lane := &route.Decision{Lane: route.Deep, Reasons: []string{"label review:deep"}}
	body, _ = buildReview(res, diff, reviewMeta{Lane: lane})
	out = checkSummary(res, reviewMeta{Lane: lane})
	for _, s := range []string{body, out.Summary} {
		if !strings.Contains(s, "Lane: deep (label review:deep)") {
			t.Errorf("the lane should be named:\n%s", s)
		}
	}
}

// route reads the routing config from the default branch tip, never the
// pull request's base; a broken config is ignored with a reason rather
// than failing the review.
func TestReviewerRoute(t *testing.T) {
	config := "routing:\n  deep_paths: [pkg/models/**]\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/contents/.github/surveyor.yaml" || r.URL.Query().Has("ref") || config == "" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, config)
	}))
	defer srv.Close()
	rv := &Reviewer{}
	src := &source.Client{BaseURL: srv.URL}
	p := review.PullRequest{Repo: "o/r", BaseSHA: "base1", Diff: "diff --git a/pkg/models/a.go b/pkg/models/a.go\n--- a/pkg/models/a.go\n+++ b/pkg/models/a.go\n@@ -1 +1,2 @@\n x\n+y\n"}
	d, err := rv.route(context.Background(), slog.Default(), src, p)
	if err != nil || d.Lane != route.Deep {
		t.Errorf("with the default branch's config: %v, %v; want deep", d, err)
	}
	config = "routing: ["
	if d, err := rv.route(context.Background(), slog.Default(), src, p); err != nil || d.Lane != route.Default || !strings.Contains(d.String(), "ignored .github/surveyor.yaml") {
		t.Errorf("with a broken config: %v, %v; want default, noting the config was ignored", d, err)
	}
	config = ""
	if d, err := rv.route(context.Background(), slog.Default(), src, p); err != nil || d.Lane != route.Default {
		t.Errorf("with no config: %v, %v; want default", d, err)
	}
}

func TestGitHubCalls(t *testing.T) {
	type call struct {
		method, path string
		body         map[string]any
	}
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth header = %q", r.Header.Get("Authorization"))
		}
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		calls = append(calls, call{r.Method, r.URL.Path, b})
		_, _ = io.WriteString(w, `{"id":99,"user":{"login":"gari"}}`)
	}))
	defer srv.Close()
	g := &gh{token: "tok", baseURL: srv.URL}
	ctx := context.Background()
	id, err := g.startCheck(ctx, "o/r", 7, "abc")
	if err != nil || id != 99 {
		t.Fatalf("startCheck = %d, %v", id, err)
	}
	if err := g.commentReview(ctx, "o/r", 7, "abc", "body", []reviewComment{{Path: "a.go", Line: 2, Side: "RIGHT", Body: "x"}}); err != nil {
		t.Fatal(err)
	}
	if err := g.finishCheck(ctx, "o/r", 99, "neutral", checkOutput{Title: "t", Summary: "s"}); err != nil {
		t.Fatal(err)
	}
	if a, err := g.prAuthor(ctx, "o/r", 7); err != nil || a != "gari" {
		t.Errorf("prAuthor = %q, %v", a, err)
	}
	if len(calls) != 4 || calls[0].path != "/repos/o/r/check-runs" || calls[0].body["status"] != "in_progress" || calls[0].body["name"] != CheckName || calls[0].body["external_id"] != "7" {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[1].path != "/repos/o/r/pulls/7/reviews" || calls[1].body["event"] != "COMMENT" || calls[1].body["commit_id"] != "abc" {
		t.Errorf("review call = %+v; the event must be COMMENT", calls[1])
	}
	if calls[2].method != http.MethodPatch || calls[2].path != "/repos/o/r/check-runs/99" || calls[2].body["conclusion"] != "neutral" {
		t.Errorf("finish call = %+v", calls[2])
	}
}

func TestStorePut(t *testing.T) {
	var gotPath, gotQuery, gotAuth string
	var gotBody Record
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, gotAuth = r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	s := &Store{bucket: "b", baseURL: srv.URL, tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "gcs", Expiry: time.Now().Add(time.Hour)})}
	rec := Record{Repo: "go-steer/core-agent", Number: 7, HeadSHA: "abc", Outcome: review.OutcomeApprove}
	if err := s.put(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/upload/storage/v1/b/b/o" || !strings.Contains(gotQuery, "name=go-steer%2Fcore-agent%2F7%2Fabc.json") || gotAuth != "Bearer gcs" {
		t.Errorf("upload = %s?%s auth %q", gotPath, gotQuery, gotAuth)
	}
	rec.Kind = KindFinal
	if err := s.put(context.Background(), rec); err != nil || !strings.Contains(gotQuery, "name=go-steer%2Fcore-agent%2F7%2Fabc.final.json") {
		t.Errorf("final review upload = %s, %v; want its own object", gotQuery, err)
	}
	if gotBody.Number != 7 || gotBody.Outcome != review.OutcomeApprove {
		t.Errorf("body = %+v", gotBody)
	}
	if err := NewStore("").put(context.Background(), rec); err != nil {
		t.Errorf("no bucket should be a no-op: %v", err)
	}
}

func TestParseActivity(t *testing.T) {
	now := time.Date(2026, 11, 29, 1, 2, 3, 0, time.UTC)
	review := []byte(`{"action":"submitted","pull_request":{"number":7},"repository":{"full_name":"o/r"},"sender":{"login":"x"},
		"review":{"id":11,"state":"commented","body":"looks off","commit_id":"abc","user":{"login":"coderabbitai[bot]","type":"Bot"}}}`)
	a, err := parseActivity("pull_request_review", review, now)
	if err != nil || a == nil || a.Actor != "coderabbitai[bot]" || a.ActorType != "Bot" || a.ReviewID != 11 || a.State != "commented" || a.Number != 7 {
		t.Errorf("review activity = %+v, %v", a, err)
	}
	comment := []byte(`{"action":"created","pull_request":{"number":7},"repository":{"full_name":"o/r"},
		"comment":{"id":21,"in_reply_to_id":20,"path":"a.go","line":5,"body":"fixed in abc","user":{"login":"gari","type":"User"}}}`)
	if a, _ := parseActivity("pull_request_review_comment", comment, now); a == nil || a.CommentID != 21 || a.InReplyTo != 20 || a.Path != "a.go" || a.Actor != "gari" {
		t.Errorf("comment activity = %+v", a)
	}
	thread := []byte(`{"action":"resolved","pull_request":{"number":7},"repository":{"full_name":"o/r"},"sender":{"login":"gari","type":"User"},
		"thread":{"node_id":"PRRT_x","comments":[{"id":20,"path":"a.go"},{"id":21,"path":"a.go"}]}}`)
	if a, _ := parseActivity("pull_request_review_thread", thread, now); a == nil || a.ThreadID != "PRRT_x" || len(a.Comments) != 2 || a.Action != "resolved" || a.Actor != "gari" {
		t.Errorf("thread activity = %+v", a)
	}
	if a, _ := parseActivity("pull_request", prPayload("opened", false), now); a != nil {
		t.Errorf("pull_request is not activity: %+v", a)
	}
	long := strings.Repeat("é", activityBodyMax)
	if c := clip(long); len(c) > activityBodyMax+len("…") || !strings.HasSuffix(c, "…") || !utf8.ValidString(c) {
		t.Errorf("clip produced %d bytes, valid UTF-8 %v", len(c), utf8.ValidString(c))
	}
	if name := activityName(*a); name != "activity/o/r/7/20261129T010203.000000000Z-pull_request_review-submitted-11.json" {
		t.Errorf("activityName = %q", name)
	}
}

func TestWebhookRecordsActivity(t *testing.T) {
	secret := []byte("s3cret")
	var mu sync.Mutex
	var got []Activity
	ran := false
	s := &Server{WebhookSecret: secret,
		Run: func(context.Context, Job) error { ran = true; return nil },
		Record: func(_ context.Context, a Activity) error {
			mu.Lock()
			got = append(got, a)
			mu.Unlock()
			return nil
		}}
	body := []byte(`{"action":"resolved","pull_request":{"number":3},"repository":{"full_name":"o/r"},"sender":{"login":"g"},"thread":{"node_id":"T"}}`)
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "pull_request_review_thread")
	req.Header.Set("X-Hub-Signature-256", sign(secret, body))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	s.Wait()
	if rec.Code != http.StatusAccepted || len(got) != 1 || got[0].ThreadID != "T" || ran {
		t.Errorf("code %d, recorded %+v, review ran %v; want one recorded thread event and no review", rec.Code, got, ran)
	}
}

func TestSuperseded(t *testing.T) {
	live := context.Background()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	killed := errors.New("source: git fetch: signal: killed")
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"no error", cancelled, nil, false},
		{"a real failure on a live job", live, killed, false},
		{"a killed subprocess on a cancelled job", cancelled, killed, true},
		{"a wrapped cancellation", live, fmt.Errorf("review: %w", context.Canceled), true},
	} {
		if got := superseded(tc.ctx, tc.err); got != tc.want {
			t.Errorf("%s: superseded = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestWebhookBodyDeadline: a delivery whose body never finishes is cut off
// before its (unchecked) signature, not held open.
func TestWebhookBodyDeadline(t *testing.T) {
	s := &Server{WebhookSecret: []byte("s"), BodyTimeout: 100 * time.Millisecond, Run: func(context.Context, Job) error { return nil }}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	conn, err := net.Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "POST /webhook HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\n{\"partial\":")
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no response before the test's own deadline: %v", err)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}
}

// TestShutdown: running reviews are cancelled with ErrShutdown and waited
// for, activity uploads finish, and new deliveries are refused.
func TestShutdown(t *testing.T) {
	secret := []byte("s3cret")
	started := make(chan struct{})
	var cause error
	var runs int
	var recorded bool
	s := &Server{WebhookSecret: secret,
		Run: func(ctx context.Context, j Job) error {
			runs++
			close(started)
			<-ctx.Done()
			cause = context.Cause(ctx)
			return ctx.Err()
		},
		Record: func(ctx context.Context, a Activity) error {
			select {
			case <-time.After(50 * time.Millisecond):
				recorded = ctx.Err() == nil
			case <-ctx.Done():
			}
			return ctx.Err()
		},
	}
	h := s.Handler()
	post := func(event string, body []byte) int {
		req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-Hub-Signature-256", sign(secret, body))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := post("pull_request", prPayload("opened", false)); code != http.StatusAccepted {
		t.Fatalf("delivery: %d", code)
	}
	<-started
	thread := []byte(`{"action":"resolved","pull_request":{"number":7},"repository":{"full_name":"o/r"},"sender":{"login":"g"},"thread":{"node_id":"T"}}`)
	if code := post("pull_request_review_thread", thread); code != http.StatusAccepted {
		t.Fatalf("activity delivery: %d", code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if !errors.Is(cause, ErrShutdown) {
		t.Errorf("job cancelled with %v, want ErrShutdown", cause)
	}
	if !recorded {
		t.Error("the activity upload should finish, not be cancelled")
	}
	if code := post("pull_request", prPayload("synchronize", false)); code != http.StatusServiceUnavailable || runs != 1 {
		t.Errorf("after shutdown: %d with %d runs, want 503 and no new run", code, runs)
	}
}

func TestCancelledOutput(t *testing.T) {
	for _, tc := range []struct {
		cause error
		title string
	}{{ErrShutdown, "Interrupted"}, {errSuperseded, "Superseded"}} {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(tc.cause)
		if got := cancelledOutput(ctx); got.Title != tc.title {
			t.Errorf("cause %v: title %q, want %q", tc.cause, got.Title, tc.title)
		}
	}
}

// TestPublishRefreshesToken: a review that outlasts its token publishes
// with a new one, not the token it started with.
func TestPublishRefreshesToken(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/installations/42/access_tokens" {
			_, _ = fmt.Fprintf(w, `{"token":"fresh","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
			return
		}
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	rv := &Reviewer{App: &ghapp.Client{AppID: "1", Key: key, BaseURL: srv.URL}, GitHubAPI: srv.URL,
		tokens: map[int64]ghapp.Token{42: {Value: "stale", ExpiresAt: time.Now().Add(5 * time.Minute)}}}
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1,2 @@\n x\n+y\n"
	res := &review.Result{Findings: []review.Finding{{File: "a.go", Line: 2, Severity: review.SeverityImportant, Verdict: review.VerdictConfirmed, Summary: "s"}}}
	if err := rv.publish(context.Background(), slog.Default(), Job{InstallationID: 42, Repo: "o/r", Number: 7, HeadSHA: "abc"}, 99, res, diff, reviewMeta{}); err != nil {
		t.Fatal(err)
	}
	if len(auths) != 2 || auths[0] != "Bearer fresh" || auths[1] != "Bearer fresh" {
		t.Errorf("publish calls used %v; want the review and the check with the fresh token", auths)
	}
}

func TestBuildReviewClean(t *testing.T) {
	res := &review.Result{Refuted: []review.Finding{{Summary: "x"}}, Duration: 25 * time.Second}
	res.Usage.CostUSD = 0.19
	body, comments := buildReview(res, "", reviewMeta{})
	if len(comments) != 0 {
		t.Errorf("comments = %+v, want none", comments)
	}
	for _, want := range []string{"shadow mode", "No findings.", "would approve", "1 candidate findings refuted by verification", "$0.19", "25s"} {
		if !strings.Contains(body, want) {
			t.Errorf("clean review body lacks %q:\n%s", want, body)
		}
	}
}

func TestCheckConclusion(t *testing.T) {
	blocking := []review.Finding{{Severity: review.SeverityImportant, Verdict: review.VerdictConfirmed}}
	for _, tc := range []struct {
		name string
		res  review.Result
		want string
	}{
		{"clean and complete", review.Result{}, "neutral"},
		{"blocking findings still pass: threads enforce them", review.Result{Findings: blocking}, "neutral"},
		{"truncated diff fails", review.Result{Coverage: review.Coverage{DiffTruncated: true}}, "failure"},
		{"a cut finder fails", review.Result{Coverage: review.Coverage{FinderCut: true}}, "failure"},
	} {
		if got := checkConclusion(&tc.res); got != tc.want {
			t.Errorf("%s: conclusion %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestCommentReviewWithoutInline: GitHub answers "comments": null with a
// 422, so a clean review must not send the field at all.
func TestCommentReviewWithoutInline(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		if v, ok := body["comments"]; ok && v == nil {
			http.Error(w, `{"message":"For 'properties/comments', nil is not an array."}`, http.StatusUnprocessableEntity)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	g := &gh{token: "t", baseURL: srv.URL}
	if err := g.commentReview(context.Background(), "o/r", 1, "abc", "No findings.", nil); err != nil {
		t.Fatalf("a review with no inline comments failed: %v", err)
	}
	if _, ok := body["comments"]; ok {
		t.Errorf("request carried a comments field: %v", body)
	}
}

// TestCheckRerunPrefersExternalID: a commit can belong to several pull
// requests, so the number surveyor stored in external_id wins.
func TestCheckRerunPrefersExternalID(t *testing.T) {
	ev := func(ext, prs string) []byte {
		return []byte(`{"action":"rerequested","check_run":{"name":"surveyor","head_sha":"h","external_id":"` + ext + `","pull_requests":` + prs + `},"repository":{"full_name":"o/r"},"installation":{"id":1}}`)
	}
	for _, tc := range []struct {
		name, ext, prs string
		want           int
	}{
		{"external_id wins over pull_requests", "11", `[{"number":9},{"number":11}]`, 11},
		{"fork: no pull_requests", "11", `[]`, 11},
		{"legacy check without external_id", "", `[{"number":9}]`, 9},
	} {
		j, err := parseEvent("check_run", ev(tc.ext, tc.prs))
		if err != nil || j == nil || j.Number != tc.want {
			t.Errorf("%s: job %+v, err %v; want PR %d", tc.name, j, err, tc.want)
		}
	}
}

// A finding that cites a rule or principle says so, linking where the
// rule was learned; one-line findings carry the rule's id.
func TestCitation(t *testing.T) {
	f := review.Finding{Summary: "ctx second", FailureScenario: "x", Verdict: review.VerdictConfirmed,
		Rule: "ctx-first", RuleOrigin: "https://github.com/o/r/pull/1#discussion_r1"}
	if got := findingText(f); !strings.Contains(got, "Rule: `ctx-first` ([learned here](https://github.com/o/r/pull/1#discussion_r1))") {
		t.Errorf("finding text = %q", got)
	}
	f.RuleOrigin = "javascript:alert(1)"
	if got := findingText(f); strings.Contains(got, "learned here") {
		t.Errorf("a non-https origin should not be linked: %q", got)
	}
	f = review.Finding{Summary: "writes outside", FailureScenario: "x", Principle: "docs/DESIGN.md", Quote: "Tools never\nwrite outside."}
	if got := shouldFixText(f); !strings.Contains(got, "Principle, from `docs/DESIGN.md`: “Tools never write outside.”") {
		t.Errorf("should-fix text = %q", got)
	}
	if got := ruleTag(review.Finding{Rule: "ctx-first"}); got != " (rule `ctx-first`)" {
		t.Errorf("rule tag = %q", got)
	}
	if findingText(review.Finding{Summary: "s", FailureScenario: "x"}) != "**s** ()\n\nx" {
		t.Error("an uncited finding's text should be unchanged")
	}
}
