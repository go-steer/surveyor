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
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-steer/surveyor/internal/ghapp"
)

func TestNeedsReview(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	rc := &Reconciler{Now: func() time.Time { return now }, StaleAfter: 45 * time.Minute}
	run := func(status, conclusion string, ago time.Duration) checkRun {
		return checkRun{Status: status, Conclusion: conclusion, StartedAt: now.Add(-ago)}
	}
	for _, tc := range []struct {
		name string
		runs []checkRun
		want bool
	}{
		{"no check", nil, true},
		{"completed neutral", []checkRun{run("completed", "neutral", time.Hour)}, false},
		{"completed failure is left for a person to re-run", []checkRun{run("completed", "failure", time.Hour)}, false},
		{"interrupted", []checkRun{run("completed", "cancelled", time.Hour)}, true},
		{"in progress, fresh", []checkRun{run("in_progress", "", 10*time.Minute)}, false},
		{"in progress, stuck", []checkRun{run("in_progress", "", 2*time.Hour)}, true},
		{"only the newest run counts", []checkRun{run("completed", "cancelled", 2*time.Hour), run("completed", "neutral", time.Hour)}, false},
	} {
		if got := rc.needsReview(tc.runs) != ""; got != tc.want {
			t.Errorf("%s: needsReview = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestReconcilePass(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ts := func(ago time.Duration) string { return now.Add(-ago).UTC().Format(time.RFC3339) }
	checks := map[string]string{
		"sha1": `[]`,
		"sha3": `[{"status":"completed","conclusion":"neutral","started_at":"` + ts(time.Hour) + `"}]`,
		"sha4": `[{"status":"completed","conclusion":"cancelled","started_at":"` + ts(time.Hour) + `"}]`,
		"sha5": `[{"status":"in_progress","started_at":"` + ts(5*time.Minute) + `"}]`,
		"sha6": `[{"status":"in_progress","started_at":"` + ts(3*time.Hour) + `"}]`,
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
			prs := []string{}
			for n := 1; n <= 6; n++ {
				prs = append(prs, fmt.Sprintf(`{"number":%d,"draft":%v,"updated_at":%q,"head":{"sha":"sha%d"},"user":{"login":"u%d"}}`, n, n == 2, ts(0), n, n))
			}
			_, _ = fmt.Fprint(w, "["+strings.Join(prs, ",")+"]")
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/commits/") && strings.HasSuffix(r.URL.Path, "/check-runs"):
			if r.URL.Query().Get("check_name") != CheckName || r.URL.Query().Get("app_id") != "7" {
				t.Errorf("check-runs query = %q; want check_name=surveyor and app_id=7", r.URL.RawQuery)
			}
			sha := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/o/r/commits/"), "/check-runs")
			_, _ = fmt.Fprintf(w, `{"check_runs":%s}`, checks[sha])
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	var mu sync.Mutex
	var got []int
	s := &Server{Run: func(_ context.Context, j Job) error {
		mu.Lock()
		got = append(got, j.Number)
		mu.Unlock()
		if j.InstallationID != 5 || j.Author != fmt.Sprintf("u%d", j.Number) {
			t.Errorf("job = %+v", j)
		}
		return nil
	}}
	rv := &Reviewer{App: &ghapp.Client{AppID: "7", Key: key, BaseURL: srv.URL}, GitHubAPI: srv.URL}
	n, err := (&Reconciler{Reviewer: rv, Server: s}).Pass(context.Background())
	s.Wait()
	sort.Ints(got)
	if err != nil || n != 3 || fmt.Sprint(got) != "[1 4 6]" {
		t.Errorf("Pass = %d, %v; reviewed %v, want [1 4 6] (no check, interrupted, stuck)", n, err, got)
	}
}

func TestEnqueueIfIdle(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	s := &Server{Run: func(ctx context.Context, j Job) error {
		started <- struct{}{}
		<-release
		return nil
	}}
	if !s.EnqueueIfIdle(Job{Repo: "o/r", Number: 1, HeadSHA: "a"}) {
		t.Fatal("an idle pull request should be queued")
	}
	<-started
	if s.EnqueueIfIdle(Job{Repo: "o/r", Number: 1, HeadSHA: "a"}) {
		t.Error("a pull request already in review must not be interrupted")
	}
	close(release)
	s.Wait()
}

func TestRetry(t *testing.T) {
	calls, retries := 0, 0
	err := retry(context.Background(), []time.Duration{0, 0}, func() error {
		calls++
		if calls < 3 {
			return errors.New("transient")
		}
		return nil
	}, func(int, error) { retries++ })
	if err != nil || calls != 3 || retries != 2 {
		t.Errorf("succeeding on the third try: err %v, calls %d, retries %d", err, calls, retries)
	}
	calls = 0
	err = retry(context.Background(), []time.Duration{0}, func() error { calls++; return errors.New("permanent") }, func(int, error) {})
	if err == nil || calls != 2 {
		t.Errorf("exhausted retries: err %v after %d calls, want the error after 2", err, calls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	calls = 0
	err = retry(ctx, []time.Duration{time.Hour}, func() error { calls++; cancel(); return errors.New("x") }, func(int, error) {})
	if err == nil || calls != 1 {
		t.Errorf("a cancelled job must not retry: %d calls", calls)
	}
}

func TestTimeoutIsNotSuperseded(t *testing.T) {
	ctx, cancel := context.WithTimeoutCause(context.Background(), time.Nanosecond, errTimedOut)
	defer cancel()
	<-ctx.Done()
	if superseded(ctx, context.DeadlineExceeded) {
		t.Error("a review that ran out of time is a failure, not superseded")
	}
}
