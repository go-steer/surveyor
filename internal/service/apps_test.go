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
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-steer/surveyor/internal/ghapp"
)

// TestWebhookPerApp: each App is served on its own path and verified with
// its own secret only; a delivery for another App or another owner's
// repository is refused, and what is accepted carries the App's name.
func TestWebhookPerApp(t *testing.T) {
	var mu sync.Mutex
	var jobs []Job
	var acts []Activity
	s := &Server{
		Apps: []HookApp{
			{Name: "go-steer", AppID: "100", Owner: "go-steer", Secret: []byte("gs"), Legacy: true},
			{Name: "demos", AppID: "200", Owner: "gke-demos", Secret: []byte("gd")},
		},
		Run: func(_ context.Context, j Job) error {
			mu.Lock()
			jobs = append(jobs, j)
			mu.Unlock()
			return nil
		},
		Record: func(_ context.Context, a Activity) error {
			mu.Lock()
			acts = append(acts, a)
			mu.Unlock()
			return nil
		},
	}
	h := s.Handler()
	post := func(path, event, target string, body, secret []byte) int {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-Hub-Signature-256", sign(secret, body))
		if target != "" {
			req.Header.Set("X-GitHub-Hook-Installation-Target-ID", target)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	pr := func(repo string, n int) []byte {
		return []byte(fmt.Sprintf(`{"action":"ready_for_review","pull_request":{"number":%d,"head":{"sha":"h%d"},"updated_at":"2026-12-19T10:00:00Z"},"repository":{"full_name":%q},"installation":{"id":%d}}`, n, n, repo, n))
	}
	thread := []byte(`{"action":"resolved","pull_request":{"number":9},"repository":{"full_name":"gke-demos/kode-gopher"},"sender":{"login":"u"},"thread":{"node_id":"T"},"installation":{"id":9}}`)
	for _, c := range []struct {
		name, path, event, target string
		body, secret              []byte
		want                      int
	}{
		{"go-steer on its path", "/webhook/go-steer", "pull_request", "100", pr("go-steer/surveyor", 1), []byte("gs"), http.StatusAccepted},
		{"go-steer on the legacy path", "/webhook", "pull_request", "100", pr("go-steer/core-agent", 2), []byte("gs"), http.StatusAccepted},
		{"demos on its path", "/webhook/demos", "pull_request", "200", pr("gke-demos/kode-gopher", 3), []byte("gd"), http.StatusAccepted},
		{"demos activity", "/webhook/demos", "pull_request_review_thread", "200", thread, []byte("gd"), http.StatusAccepted},
		{"another App's secret", "/webhook/demos", "pull_request", "200", pr("gke-demos/kode-gopher", 4), []byte("gs"), http.StatusUnauthorized},
		{"demos not on the legacy path", "/webhook", "pull_request", "200", pr("gke-demos/kode-gopher", 5), []byte("gd"), http.StatusUnauthorized},
		{"another App's target", "/webhook/demos", "pull_request", "100", pr("gke-demos/kode-gopher", 6), []byte("gd"), http.StatusForbidden},
		{"no target header", "/webhook/demos", "pull_request", "", pr("gke-demos/kode-gopher", 7), []byte("gd"), http.StatusForbidden},
		{"another owner's repository", "/webhook/demos", "pull_request", "200", pr("go-steer/surveyor", 8), []byte("gd"), http.StatusForbidden},
		{"owner in another case", "/webhook/demos", "pull_request", "200", pr("GKE-Demos/kode-gopher", 10), []byte("gd"), http.StatusAccepted},
		{"unknown App", "/webhook/other", "pull_request", "300", pr("x/y", 11), []byte("gd"), http.StatusNotFound},
	} {
		if got := post(c.path, c.event, c.target, c.body, c.secret); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	s.Wait()
	got := map[int]string{}
	for _, j := range jobs {
		got[j.Number] = j.App
	}
	if want := map[int]string{1: "go-steer", 2: "go-steer", 3: "demos", 10: "demos"}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("jobs by App = %v, want %v", got, want)
	}
	if len(acts) != 1 || acts[0].App != "demos" {
		t.Errorf("activity = %+v, want one from demos", acts)
	}
}

func TestAppsRoute(t *testing.T) {
	apps := Apps{
		"a": {Name: "a", Owner: "oa"},
		"b": {Name: "b", Owner: "ob"},
	}
	// Each reviewer refuses another owner's repository before calling
	// GitHub, which tells which reviewer a job reached.
	for _, c := range []struct {
		app, repo string
		want      string
	}{
		{"a", "ob/r", "outside oa"},
		{"b", "oa/r", "outside ob"},
		{"c", "oa/r", `no App named "c"`},
	} {
		err := apps.Run(context.Background(), Job{App: c.app, Repo: c.repo, Number: 1})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("job for %s on %s: %v, want %q", c.app, c.repo, err, c.want)
		}
	}
	if err := apps.Regate(context.Background(), Activity{App: "c"}); err != nil {
		t.Errorf("activity from an unknown App: %v, want it ignored", err)
	}
}

// TestReconcileSkipsOtherOwners: an App's reconciler never queues a review
// for a repository outside its owner, even if GitHub lists one.
func TestReconcileSkipsOtherOwners(t *testing.T) {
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
			_, _ = fmt.Fprint(w, `{"repositories":[{"full_name":"mine/r"},{"full_name":"theirs/r"}]}`)
		case strings.HasSuffix(r.URL.Path, "/pulls"):
			_, _ = fmt.Fprintf(w, `[{"number":1,"updated_at":%q,"head":{"sha":"s"},"user":{"login":"u"}}]`, now.UTC().Format(time.RFC3339))
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			_, _ = fmt.Fprint(w, `{"check_runs":[]}`)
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
	rv := &Reviewer{App: &ghapp.Client{AppID: "7", Key: key, BaseURL: srv.URL}, GitHubAPI: srv.URL, Name: "mine", Owner: "mine"}
	n, err := (&Reconciler{Reviewer: rv, Server: s}).Pass(context.Background())
	s.Wait()
	if err != nil || n != 1 || len(got) != 1 || got[0].Repo != "mine/r" || got[0].App != "mine" {
		t.Errorf("Pass = %d, %v; jobs %+v, want one for mine/r under App mine", n, err, got)
	}
}
