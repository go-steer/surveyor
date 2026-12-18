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

// Package decide calls Vertex AI's Decisions API, which answers fixed
// questions about an input (yes/no, multiple choice, or a score on a
// rubric) with calibrated probabilities instead of text. Models such as
// gemini-decision-2 are served only there, not by generateContent, so
// they don't go through package vertex.
package decide

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// BaseURL is the endpoint for a location: the global one for "global",
// the multi-region ones (aiplatform.us.rep.googleapis.com) for "us" and
// "eu", the regional pattern otherwise (single regions don't serve
// decision models today).
func BaseURL(location string) string {
	switch location {
	case "", "global":
		return "https://aiplatform.googleapis.com"
	case "us", "eu":
		return "https://aiplatform." + location + ".rep.googleapis.com"
	}
	return "https://" + location + "-aiplatform.googleapis.com"
}

// MaxQuestions is the most questions one request may carry.
const MaxQuestions = 1000

const cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"

// Question is one decision question. Use Yes, Choice or Score to build
// one.
type Question struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
	// Criteria is, by Type: noul, *yesCriteria (optional); choice,
	// map[string]string of option ID to description; score, []string of
	// level descriptions (index = level).
	Criteria any `json:"criteria,omitempty"`
}

type yesCriteria struct {
	True  string `json:"true_description,omitempty"`
	False string `json:"false_description,omitempty"`
}

// Yes is a yes/no question; ifTrue and ifFalse describe the outcomes
// (either may be empty).
func Yes(instructions, ifTrue, ifFalse string) Question {
	q := Question{Type: "noul", Instructions: instructions}
	if ifTrue != "" || ifFalse != "" {
		q.Criteria = &yesCriteria{True: ifTrue, False: ifFalse}
	}
	return q
}

// Choice is a single-select question over options (ID to description,
// 2 to 255 of them).
func Choice(instructions string, options map[string]string) Question {
	return Question{Type: "choice", Instructions: instructions, Criteria: options}
}

// Score is a rubric question: levels[i] describes score i (2 to 255
// levels).
func Score(instructions string, levels []string) Question {
	return Question{Type: "score", Instructions: instructions, Criteria: levels}
}

// Answer is the calibrated answer to one question. Which fields are set
// depends on Type.
type Answer struct {
	Type string `json:"type"`
	// Confidence is the probability of the winning outcome.
	Confidence float64 `json:"confidence"`
	// Yes is P(true), for "noul".
	Yes float64 `json:"noul,omitempty"`
	// Choice is the most likely option, for "choice".
	Choice string `json:"choice,omitempty"`
	// Score is the probability-weighted expected level, for "score".
	Score float64 `json:"score,omitempty"`
	// Probabilities is per option ID (choice) or per level index as a
	// decimal string (score).
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
}

// Response is a decision result.
type Response struct {
	Answers map[string]Answer `json:"answers"`
	// InputTokens is what the request was billed for (output is free).
	InputTokens int `json:"input_tokens"`
}

// ErrBlocked is returned when the input filters blocked the request (no
// answers, though the HTTP status is 200).
var ErrBlocked = errors.New("decide: input blocked")

// Client calls the Decisions API.
type Client struct {
	Project string
	// Location defaults to "global".
	Location string
	// Model defaults to "gemini-decision-2".
	Model string
	// Tokens supplies OAuth2 tokens. Nil means Application Default
	// Credentials with the cloud-platform scope.
	Tokens oauth2.TokenSource
	// BaseURL defaults to BaseURL(Location).
	BaseURL string
	// HTTP defaults to a client with a 5-minute timeout.
	HTTP *http.Client
	// Retries is how many times a 429 or 5xx is retried (default 3), after
	// Backoff, doubling (default 5s).
	Retries int
	Backoff time.Duration
}

// Decide answers the questions (keyed by caller-chosen IDs) about input.
func (c *Client) Decide(ctx context.Context, input string, questions map[string]Question) (*Response, error) {
	if c.Project == "" {
		return nil, errors.New("decide: no project")
	}
	if len(questions) == 0 || len(questions) > MaxQuestions {
		return nil, fmt.Errorf("decide: %d questions (want 1 to %d)", len(questions), MaxQuestions)
	}
	loc := c.Location
	if loc == "" {
		loc = "global"
	}
	model := c.Model
	if model == "" {
		model = "gemini-decision-2"
	}
	body, err := json.Marshal(struct {
		Model     string              `json:"model"`
		Input     string              `json:"input"`
		Questions map[string]Question `json:"questions"`
	}{model, input, questions})
	if err != nil {
		return nil, fmt.Errorf("decide: encode request: %w", err)
	}
	ts := c.Tokens
	if ts == nil {
		ts, err = google.DefaultTokenSource(ctx, cloudPlatformScope)
		if err != nil {
			return nil, fmt.Errorf("decide: find Application Default Credentials: %w", err)
		}
	}
	base := c.BaseURL
	if base == "" {
		base = BaseURL(loc)
	}
	url := fmt.Sprintf("%s/v1beta1/projects/%s/locations/%s/decisions", strings.TrimRight(base, "/"), c.Project, loc)
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Minute}
	}
	retries, backoff := c.Retries, c.Backoff
	if retries == 0 {
		retries = 3
	}
	if backoff == 0 {
		backoff = 5 * time.Second
	}
	for attempt := 0; ; attempt++ {
		resp, status, err := c.post(ctx, hc, ts, url, body)
		if err == nil {
			return resp, nil
		}
		if attempt >= retries || (status != http.StatusTooManyRequests && status < 500) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(backoff << attempt):
		}
	}
}

// post sends one request; status is the HTTP status, 0 when there was
// none (a transport error, which isn't retried).
func (c *Client) post(ctx context.Context, hc *http.Client, ts oauth2.TokenSource, url string, body []byte) (*Response, int, error) {
	tok, err := ts.Token()
	if err != nil {
		return nil, 0, fmt.Errorf("decide: get access token: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, 0, fmt.Errorf("decide: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	tok.SetAuthHeader(req)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("decide: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("decide: read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(b))
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
			msg = e.Error.Message
		}
		if len(msg) > 500 {
			msg = msg[:500] + "…"
		}
		return nil, resp.StatusCode, fmt.Errorf("decide: HTTP %d: %s", resp.StatusCode, msg)
	}
	var out struct {
		Answers        map[string]Answer `json:"answers"`
		PromptFeedback *struct {
			BlockReason        string `json:"block_reason"`
			BlockReasonMessage string `json:"block_reason_message"`
		} `json:"prompt_feedback"`
		Usage struct {
			TotalInputTokens int `json:"total_input_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("decide: decode response: %w", err)
	}
	if out.PromptFeedback != nil && out.PromptFeedback.BlockReason != "" {
		return nil, resp.StatusCode, fmt.Errorf("%w: %s %s", ErrBlocked, out.PromptFeedback.BlockReason, out.PromptFeedback.BlockReasonMessage)
	}
	if len(out.Answers) == 0 {
		return nil, resp.StatusCode, errors.New("decide: no answers")
	}
	return &Response{Answers: out.Answers, InputTokens: out.Usage.TotalInputTokens}, resp.StatusCode, nil
}
