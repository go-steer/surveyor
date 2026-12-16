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
	"strconv"
	"strings"
	"time"
)

// CheckName is the check run surveyor owns on each pull request.
const CheckName = "surveyor"

// gh is the slice of the GitHub REST API the shadow publisher uses, called
// with an installation token.
type gh struct {
	token   string
	baseURL string
	http    *http.Client
}

func (g *gh) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	base := g.baseURL
	if base == "" {
		base = "https://api.github.com"
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", "Bearer "+g.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := g.http
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return &apiError{Method: method, Path: path, Status: resp.StatusCode, Msg: strings.TrimSpace(string(msg))}
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// apiError is a GitHub API response outside 2xx.
type apiError struct {
	Method, Path string
	Status       int
	Msg          string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("github: %s %s: %d %s", e.Method, e.Path, e.Status, e.Msg)
}

type checkOutput struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
}

// startCheck creates the in-progress `surveyor` check run on head. Its
// external_id is the pull request number: GitHub leaves a check run's
// pull_requests empty for a fork's branch, and a re-run needs the number.
func (g *gh) startCheck(ctx context.Context, repo string, number int, head string) (int64, error) {
	var out struct {
		ID int64 `json:"id"`
	}
	err := g.do(ctx, http.MethodPost, "/repos/"+repo+"/check-runs", map[string]any{
		"name": CheckName, "head_sha": head, "status": "in_progress", "external_id": strconv.Itoa(number),
		"output": checkOutput{Title: "Reviewing", Summary: "surveyor is reviewing this commit."},
	}, &out)
	return out.ID, err
}

// progressCheck updates an in-progress check run's output.
func (g *gh) progressCheck(ctx context.Context, repo string, id int64, out checkOutput) error {
	return g.do(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/check-runs/%d", repo, id), map[string]any{
		"status": "in_progress", "output": out,
	}, nil)
}

// finishCheck completes a check run. In shadow mode the conclusion is
// always neutral: the check reports, it never blocks.
func (g *gh) finishCheck(ctx context.Context, repo string, id int64, conclusion string, out checkOutput) error {
	return g.do(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/check-runs/%d", repo, id), map[string]any{
		"status": "completed", "conclusion": conclusion, "output": out,
	}, nil)
}

type reviewComment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Side string `json:"side"`
	Body string `json:"body"`
}

// commentReview posts a COMMENT review: never APPROVE or REQUEST_CHANGES,
// which belong to the approver (docs/DESIGN.md).
func (g *gh) commentReview(ctx context.Context, repo string, number int, head, body string, comments []reviewComment) error {
	req := map[string]any{"commit_id": head, "event": "COMMENT", "body": body}
	// GitHub rejects "comments": null with a 422, so a review with no
	// inline comments (every clean review) must leave the field out.
	if len(comments) > 0 {
		req["comments"] = comments
	}
	return g.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/pulls/%d/reviews", repo, number), req, nil)
}

// prAuthor returns the login of the pull request's author.
func (g *gh) prAuthor(ctx context.Context, repo string, number int) (string, error) {
	var out struct {
		User struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), nil, &out)
	return out.User.Login, err
}
