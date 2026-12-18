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
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/go-steer/surveyor/internal/decide"
	"github.com/go-steer/surveyor/internal/review"
)

type fakeScorer struct {
	got    []review.Finding
	header string
	err    error
	cancel func() // called while scoring (to cancel the job, or write meanwhile)
}

func (f *fakeScorer) ScoreFindings(ctx context.Context, header, diff string, fs []review.Finding, budget int) ([]decide.FindingScore, int, bool, error) {
	f.got, f.header = fs, header
	if f.cancel != nil {
		f.cancel()
	}
	if f.err != nil {
		return nil, 10, false, f.err
	}
	out := make([]decide.FindingScore, len(fs))
	for i := range fs {
		out[i] = decide.FindingScore{PReal: float64(i+1) / 10}
	}
	return out, 1000, true, nil
}

func TestShadowScores(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	p := review.PullRequest{Repo: "o/r", Number: 3, Title: "T", Diff: "d"}
	res := &review.Result{
		Findings: []review.Finding{{File: "a.go", Summary: "kept 1"}, {File: "b.go", Summary: "kept 2"}},
		Refuted:  []review.Finding{{File: "c.go", Summary: "refuted"}},
	}

	if got := (&Reviewer{}).shadowScores(context.Background(), log, p, res); got != nil {
		t.Errorf("no scorer: %+v", got)
	}
	fs := &fakeScorer{}
	r := &Reviewer{Scorer: fs, ScorerModel: "gemini-decision-2"}
	if got := r.shadowScores(context.Background(), log, p, &review.Result{}); got != nil {
		t.Errorf("no findings: %+v", got)
	}

	rec := r.shadowScores(context.Background(), log, p, res)
	if rec == nil || rec.Error != "" {
		t.Fatalf("record %+v", rec)
	}
	if len(fs.got) != 3 || fs.got[2].Summary != "refuted" {
		t.Errorf("scored %+v, want the kept findings then the refuted one", fs.got)
	}
	if !strings.HasPrefix(fs.header, "Pull request o/r#3: T") {
		t.Errorf("header %q", fs.header)
	}
	if len(rec.Findings) != 2 || rec.Findings[1].PReal != 0.2 || len(rec.Refuted) != 1 || rec.Refuted[0].PReal != 0.3 {
		t.Errorf("scores not lined up: %+v", rec)
	}
	if rec.Model != "gemini-decision-2" || rec.InputTokens != 1000 || math.Abs(rec.CostUSD-0.0001) > 1e-12 || !rec.Truncated {
		t.Errorf("record %+v", rec)
	}

	// A refuted list that's empty stays out of the record.
	rec = r.shadowScores(context.Background(), log, p, &review.Result{Findings: res.Findings})
	b, _ := json.Marshal(Record{Decision: rec})
	if strings.Contains(string(b), `"refuted"`) || !strings.Contains(string(b), `"decision":{"model":"gemini-decision-2"`) {
		t.Errorf("record JSON %s", b)
	}

	// An error is recorded, not returned.
	fs.err = errors.New("decide: HTTP 429: quota")
	rec = r.shadowScores(context.Background(), log, p, res)
	if rec == nil || rec.Error != "decide: HTTP 429: quota" || rec.Findings != nil || rec.InputTokens != 10 {
		t.Errorf("failed record %+v", rec)
	}

	// A superseded or shut-down job isn't scored, and scoring it stops
	// with the job, recording nothing.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fs.err, fs.got = nil, nil
	if rec := r.shadowScores(ctx, log, p, res); rec != nil || fs.got != nil {
		t.Errorf("cancelled job scored: %+v", rec)
	}
	ctx, cancel = context.WithCancel(context.Background())
	fs.cancel = cancel
	fs.err = context.Canceled
	if rec := r.shadowScores(ctx, log, p, res); rec != nil {
		t.Errorf("job cancelled while scoring: %+v, want no record", rec)
	}
}

func TestScorerIsDecideClient(t *testing.T) {
	var _ Scorer = (*decide.Client)(nil)
}

// fakeGCS keeps one object's generations, honouring ifGenerationMatch.
type fakeGCS struct {
	mu     sync.Mutex
	gen    int64
	bodies []Record
}

func (g *fakeGCS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if want := r.URL.Query().Get("ifGenerationMatch"); want != "" && want != strconv.FormatInt(g.gen, 10) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	var rec Record
	_ = json.NewDecoder(r.Body).Decode(&rec)
	g.gen++
	g.bodies = append(g.bodies, rec)
	_, _ = fmt.Fprintf(w, `{"name":"o","generation":"%d"}`, g.gen)
}

// scoreLater writes the record again, with the scores, from the
// background, but only over the generation it scored: a newer record of
// the same head written meanwhile stays.
func TestScoreLater(t *testing.T) {
	gcs := &fakeGCS{}
	ts := httptest.NewServer(gcs)
	defer ts.Close()
	store := &Store{bucket: "b", baseURL: ts.URL, tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "gcs", Expiry: time.Now().Add(time.Hour)})}
	srv := &Server{}
	scorer := &fakeScorer{}
	r := &Reviewer{Store: store, Scorer: scorer, ScorerModel: "m", Background: srv.Go}
	log := slog.New(slog.DiscardHandler)
	rec := Record{Repo: "o/r", Number: 3, HeadSHA: "abc", Result: &review.Result{Findings: []review.Finding{{File: "a.go"}}}}

	gen, err := store.putRecord(context.Background(), rec, 0)
	if err != nil || gen != 1 {
		t.Fatalf("first write: generation %d, %v", gen, err)
	}
	r.scoreLater(log, rec, gen, review.PullRequest{Repo: "o/r", Number: 3})
	srv.Wait()
	if len(gcs.bodies) != 2 || gcs.bodies[1].Decision == nil || len(gcs.bodies[1].Decision.Findings) != 1 {
		t.Fatalf("uploads %+v, want the record again with its scores", gcs.bodies)
	}

	// A re-run of the same head writes its record while the older review
	// is being scored: the older scores are dropped.
	gen, _ = store.putRecord(context.Background(), rec, 0)
	newer := Record{Repo: "o/r", Number: 3, HeadSHA: "abc", Error: "re-run failed"}
	scorer.cancel = func() { _, _ = store.putRecord(context.Background(), newer, 0) }
	r.scoreLater(log, rec, gen, review.PullRequest{Repo: "o/r", Number: 3})
	srv.Wait()
	if last := gcs.bodies[len(gcs.bodies)-1]; last.Error != "re-run failed" || last.Decision != nil {
		t.Errorf("last write %+v, want the re-run's record to stay", last)
	}
	scorer.cancel = nil

	// After shutdown, Go refuses work: nothing is scored or written.
	n := len(gcs.bodies)
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.scoreLater(log, rec, gcs.gen, review.PullRequest{})
	srv.Wait()
	if len(gcs.bodies) != n {
		t.Errorf("%d uploads after shutdown", len(gcs.bodies)-n)
	}
}

// Go runs work outside the review workers; Shutdown cancels its context
// and waits for it.
func TestServerGo(t *testing.T) {
	s := &Server{Workers: 1}
	started, stopped := make(chan struct{}), make(chan error, 1)
	if !s.Go(func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		stopped <- context.Cause(ctx)
	}) {
		t.Fatal("Go refused before shutdown")
	}
	<-started
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case cause := <-stopped:
		if !errors.Is(cause, ErrShutdown) {
			t.Errorf("cause %v, want ErrShutdown", cause)
		}
	default:
		t.Error("Shutdown returned before the background work did")
	}
	if s.Go(func(context.Context) {}) {
		t.Error("Go accepted work after shutdown")
	}
}
