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
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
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
	// App is the name of the App the review ran under, when the service
	// serves several.
	App     string         `json:"app,omitempty"`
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
	Kind   string         `json:"kind,omitempty"`
	Since  string         `json:"since,omitempty"`
	Result *review.Result `json:"result,omitempty"`
	// Decision is a decision model's shadow scores of Result's findings.
	Decision   *DecisionRecord `json:"decision,omitempty"`
	Error      string          `json:"error,omitempty"`
	ReviewedAt time.Time       `json:"reviewed_at"`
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
	_, err := s.putObject(ctx, s.objectName(r), r, 0)
	return err
}

// errChanged is putRecord's error when the record's object is no longer
// the generation the caller wrote.
var errChanged = errors.New("results: the record changed since it was written")

// putRecord writes r and returns the object's generation (0 with no
// bucket). With ifGeneration non-zero it writes only over that
// generation, returning errChanged when another write came in between: a
// late update must not replace a newer review's record of the same head.
func (s *Store) putRecord(ctx context.Context, r Record, ifGeneration int64) (int64, error) {
	return s.putObject(ctx, s.objectName(r), r, ifGeneration)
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
	_, err := s.putObject(ctx, activityName(a), a, 0)
	return err
}

func (s *Store) putObject(ctx context.Context, name string, v any, ifGeneration int64) (int64, error) {
	if s.bucket == "" {
		return 0, nil
	}
	body, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return 0, err
	}
	ts := s.tokens
	if ts == nil {
		if ts, err = google.DefaultTokenSource(ctx, "https://www.googleapis.com/auth/devstorage.read_write"); err != nil {
			return 0, fmt.Errorf("results: credentials: %w", err)
		}
	}
	tok, err := ts.Token()
	if err != nil {
		return 0, fmt.Errorf("results: token: %w", err)
	}
	base := s.baseURL
	if base == "" {
		base = "https://storage.googleapis.com"
	}
	u := fmt.Sprintf("%s/upload/storage/v1/b/%s/o?uploadType=media&name=%s",
		strings.TrimRight(base, "/"), url.PathEscape(s.bucket), url.QueryEscape(name))
	if ifGeneration != 0 {
		u += "&ifGenerationMatch=" + strconv.FormatInt(ifGeneration, 10)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	tok.SetAuthHeader(req)
	hc := s.http
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("results: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusPreconditionFailed && ifGeneration != 0 {
		return 0, errChanged
	}
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return 0, fmt.Errorf("results: upload %s: %d %s", name, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	// The object resource; its generation is an int64 as a string.
	var obj struct {
		Generation string `json:"generation"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&obj)
	gen, _ := strconv.ParseInt(obj.Generation, 10, 64)
	return gen, nil
}

// NewStore returns a store writing to bucket; an empty bucket keeps no
// records.
func NewStore(bucket string) *Store { return &Store{bucket: bucket} }
