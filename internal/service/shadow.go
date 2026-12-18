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
	"errors"
	"log/slog"
	"time"

	"github.com/go-steer/surveyor/internal/decide"
	"github.com/go-steer/surveyor/internal/review"
)

// Scorer gives findings a decision model's calibrated scores
// (decide.Client.ScoreFindings); *decide.Client implements it.
type Scorer interface {
	ScoreFindings(ctx context.Context, header, diff string, findings []review.Finding, budget int) ([]decide.FindingScore, int, bool, error)
}

// DecisionRecord is a decision model's scores of a review's findings, in
// shadow: recorded for comparison with how their threads end, and used
// for nothing else (docs/replay/2026-12-decision-model.md).
type DecisionRecord struct {
	Model string `json:"model"`
	// Findings and Refuted line up with Result.Findings and
	// Result.Refuted.
	Findings    []decide.FindingScore `json:"findings"`
	Refuted     []decide.FindingScore `json:"refuted,omitempty"`
	InputTokens int                   `json:"input_tokens"`
	CostUSD     float64               `json:"cost_usd"`
	// Truncated is set when part of the diff was left out to fit.
	Truncated bool          `json:"truncated,omitempty"`
	Duration  time.Duration `json:"duration"`
	Error     string        `json:"error,omitempty"`
}

// scoreTimeout bounds shadow scoring.
const scoreTimeout = 2 * time.Minute

// scoreLater scores rec's findings in the background, once rec is
// written as generation gen, and writes it again with the scores, only
// over that generation: if another review of the same head wrote its
// record meanwhile (a check re-run), the scores are dropped rather than
// bring back the older record. It runs outside the review workers, so a
// slow or rate-limited Decisions API never holds up another review; a
// shutdown stops it, leaving the record without scores.
func (r *Reviewer) scoreLater(log *slog.Logger, rec Record, gen int64, p review.PullRequest) {
	r.Background(func(ctx context.Context) {
		d := r.shadowScores(ctx, log, p, rec.Result)
		if d == nil {
			return
		}
		rec.Decision = d
		put, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		switch _, err := r.Store.putRecord(put, rec, gen); {
		case errors.Is(err, errChanged):
			log.Info("shadow scores dropped: a newer record of the head was written", "repo", rec.Repo, "pr", rec.Number)
		case err != nil:
			log.Error("results upload with shadow scores failed", "err", err)
		}
	})
}

// shadowScores scores res's findings, the verifier's refuted ones too
// (a filter before verification would see them), when a scorer is set.
// It never fails the review: an error is recorded and logged. It stops
// when ctx ends (a shutdown), recording nothing.
func (r *Reviewer) shadowScores(ctx context.Context, log *slog.Logger, p review.PullRequest, res *review.Result) *DecisionRecord {
	if r.Scorer == nil || res == nil || len(res.Findings)+len(res.Refuted) == 0 || ctx.Err() != nil {
		return nil
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, scoreTimeout)
	defer cancel()
	start := time.Now()
	all := append(append([]review.Finding(nil), res.Findings...), res.Refuted...)
	scores, tokens, cut, err := r.Scorer.ScoreFindings(ctx, decide.Header(p.Repo, p.Number, p.Title, p.Body), p.Diff, all, decide.DefaultBudget)
	rec := &DecisionRecord{Model: r.ScorerModel, InputTokens: tokens, CostUSD: float64(tokens) * decide.PricePerInputToken,
		Truncated: cut, Duration: time.Since(start).Round(time.Millisecond)}
	if err != nil {
		if parent.Err() != nil {
			return nil
		}
		rec.Error = err.Error()
		log.Warn("shadow scoring failed", "repo", p.Repo, "pr", p.Number, "err", err)
		return rec
	}
	rec.Findings, rec.Refuted = scores[:len(res.Findings)], scores[len(res.Findings):]
	if len(rec.Refuted) == 0 {
		rec.Refuted = nil
	}
	return rec
}
