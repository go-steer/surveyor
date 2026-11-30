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
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/go-steer/surveyor/internal/review"
	"github.com/go-steer/surveyor/internal/route"
)

// Record is what the results history keeps per review: enough to compare
// shadow-mode findings with what happened to the pull request later.
type Record struct {
	Repo    string         `json:"repo"`
	Number  int            `json:"number"`
	HeadSHA string         `json:"head_sha"`
	Author  string         `json:"author"`
	Mode    string         `json:"mode"`
	Outcome review.Outcome `json:"outcome"`
	// Route is the lane the review ran in, when the service routes.
	Route *route.Decision `json:"route,omitempty"`
	// Kind is full, incremental or final; Since is the earlier head an
	// incremental review started from.
	Kind       string         `json:"kind,omitempty"`
	Since      string         `json:"since,omitempty"`
	Result     *review.Result `json:"result,omitempty"`
	Error      string         `json:"error,omitempty"`
	ReviewedAt time.Time      `json:"reviewed_at"`
}

// Store writes records to a GCS bucket as owner/name/<number>/<head>.json,
// or <head>.final.json for a final review, which reviews a head that
// already has a record of its own.
type Store struct {
	bucket  string
	tokens  oauth2.TokenSource // nil: Application Default Credentials
	baseURL string             // tests
	http    *http.Client
}

func (s *Store) objectName(r Record) string {
	if r.Kind == KindFinal {
		return fmt.Sprintf("%s/%d/%s.final.json", r.Repo, r.Number, r.HeadSHA)
	}
	return fmt.Sprintf("%s/%d/%s.json", r.Repo, r.Number, r.HeadSHA)
}

func (s *Store) put(ctx context.Context, r Record) error {
	return s.putObject(ctx, s.objectName(r), r)
}

// activityName files activity under activity/owner/name/<number>/, named so
// a listing sorts by time.
func activityName(a Activity) string {
	id := a.CommentID
	if id == 0 {
		id = a.ReviewID
	}
	return fmt.Sprintf("activity/%s/%d/%s-%s-%s-%d.json", a.Repo, a.Number, a.At.Format("20060102T150405.000000000Z"), a.Event, a.Action, id)
}

// PutActivity records one review, comment or thread event.
func (s *Store) PutActivity(ctx context.Context, a Activity) error {
	return s.putObject(ctx, activityName(a), a)
}

func (s *Store) putObject(ctx context.Context, name string, v any) error {
	if s.bucket == "" {
		return nil
	}
	body, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	ts := s.tokens
	if ts == nil {
		if ts, err = google.DefaultTokenSource(ctx, "https://www.googleapis.com/auth/devstorage.read_write"); err != nil {
			return fmt.Errorf("results: credentials: %w", err)
		}
	}
	tok, err := ts.Token()
	if err != nil {
		return fmt.Errorf("results: token: %w", err)
	}
	base := s.baseURL
	if base == "" {
		base = "https://storage.googleapis.com"
	}
	u := fmt.Sprintf("%s/upload/storage/v1/b/%s/o?uploadType=media&name=%s",
		strings.TrimRight(base, "/"), url.PathEscape(s.bucket), url.QueryEscape(name))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	tok.SetAuthHeader(req)
	hc := s.http
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("results: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("results: upload %s: %d %s", name, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

// NewStore returns a store writing to bucket; an empty bucket keeps no
// records.
func NewStore(bucket string) *Store { return &Store{bucket: bucket} }
