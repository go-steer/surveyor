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

package decide

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func testClient(url string) *Client {
	return &Client{
		Project: "p",
		Tokens:  oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "tok", TokenType: "Bearer"}),
		BaseURL: url,
		Backoff: time.Millisecond,
	}
}

// The response a real call returned (2026-12-18), trimmed.
const okResponse = `{"answers":{
 "kind":{"confidence":0.99,"choice":"go","probabilities":{"py":0.01,"go":0.99},"type":"choice"},
 "risk":{"confidence":0.69,"score":1.14,"probabilities":{"2":0.22,"0":0.08,"1":0.70},"legend":{"2":"dangerous","0":"safe","1":"minor"},"type":"score"},
 "crash":{"confidence":0.99,"noul":0.99,"type":"noul"}},
 "usage":{"total_tokens":197,"total_input_tokens":197,"total_output_tokens":0}}`

func TestDecide(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta1/projects/p/locations/global/decisions" || r.Method != http.MethodPost {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		if h := r.Header.Get("Authorization"); h != "Bearer tok" {
			t.Errorf("Authorization %q", h)
		}
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &got); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, okResponse)
	}))
	defer srv.Close()
	resp, err := testClient(srv.URL).Decide(context.Background(), "func f() {}", map[string]Question{
		"crash": Yes("Can it panic?", "", ""),
		"kind":  Choice("What is it?", map[string]string{"go": "Go", "py": "Python"}),
		"risk":  Score("How risky?", []string{"safe", "minor", "dangerous"}),
		"why":   Yes("Is it tested?", "it has tests", ""),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got["model"] != "gemini-decision-2" || got["input"] != "func f() {}" {
		t.Errorf("model/input: %v %v", got["model"], got["input"])
	}
	qs := got["questions"].(map[string]any)
	if q := qs["crash"].(map[string]any); q["type"] != "noul" || q["criteria"] != nil {
		t.Errorf("crash question %v", q)
	}
	if q := qs["why"].(map[string]any); q["criteria"].(map[string]any)["true_description"] != "it has tests" {
		t.Errorf("why question %v", q)
	}
	if q := qs["risk"].(map[string]any); q["type"] != "score" || len(q["criteria"].([]any)) != 3 {
		t.Errorf("risk question %v", q)
	}
	if a := resp.Answers["crash"]; a.Yes != 0.99 {
		t.Errorf("crash answer %+v", a)
	}
	if a := resp.Answers["kind"]; a.Choice != "go" || a.Probabilities["py"] != 0.01 {
		t.Errorf("kind answer %+v", a)
	}
	if a := resp.Answers["risk"]; a.Score != 1.14 || a.Probabilities["1"] != 0.70 {
		t.Errorf("risk answer %+v", a)
	}
	if resp.InputTokens != 197 {
		t.Errorf("input tokens %d", resp.InputTokens)
	}
}

func TestBaseURL(t *testing.T) {
	for loc, want := range map[string]string{
		"":            "https://aiplatform.googleapis.com",
		"global":      "https://aiplatform.googleapis.com",
		"us":          "https://aiplatform.us.rep.googleapis.com",
		"eu":          "https://aiplatform.eu.rep.googleapis.com",
		"us-central1": "https://us-central1-aiplatform.googleapis.com",
	} {
		if got := BaseURL(loc); got != want {
			t.Errorf("BaseURL(%q) = %q, want %q", loc, got, want)
		}
	}
}

func TestDecideRetries(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) < 3 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"code":429,"message":"Resource exhausted"}}`)
			return
		}
		_, _ = io.WriteString(w, okResponse)
	}))
	defer srv.Close()
	if _, err := testClient(srv.URL).Decide(context.Background(), "x", map[string]Question{"q": Yes("?", "", "")}); err != nil {
		t.Fatal(err)
	}
	if n.Load() != 3 {
		t.Errorf("%d attempts, want 3", n.Load())
	}
}

func TestDecideErrors(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		want       string
		attempts   int32
	}{
		{"bad request is not retried", `{"error":{"message":"Unexpected model name format"}}`, 400, "HTTP 400: Unexpected model name format", 1},
		{"blocked", `{"answers":{},"prompt_feedback":{"block_reason":"SAFETY"}}`, 200, "input blocked: SAFETY", 1},
		{"no answers", `{"answers":{}}`, 200, "no answers", 1},
		{"server error gives up", `oops`, 503, "HTTP 503: oops", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var n atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n.Add(1)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			_, err := testClient(srv.URL).Decide(context.Background(), "x", map[string]Question{"q": Yes("?", "", "")})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
			if tc.name == "blocked" && !errors.Is(err, ErrBlocked) {
				t.Error("not ErrBlocked")
			}
			if n.Load() != tc.attempts {
				t.Errorf("%d attempts, want %d", n.Load(), tc.attempts)
			}
		})
	}
}

func TestDecideQuestionCount(t *testing.T) {
	c := testClient("http://unused")
	if _, err := c.Decide(context.Background(), "x", nil); err == nil {
		t.Error("no questions accepted")
	}
	many := map[string]Question{}
	for i := range MaxQuestions + 1 {
		many[strings.Repeat("q", 1)+string(rune('a'+i%26))+strings.Repeat("x", i/26)] = Yes("?", "", "")
	}
	if _, err := c.Decide(context.Background(), "x", many); err == nil {
		t.Error("too many questions accepted")
	}
}

func TestFitDiff(t *testing.T) {
	file := func(name string, lines int) string {
		return "diff --git a/" + name + " b/" + name + "\n" + strings.Repeat("+x\n", lines)
	}
	diff := file("a.go", 10) + file("big.go", 1000) + file("named.go", 400)
	if got, cut := FitDiff(diff, nil, len(diff)); cut || got != diff {
		t.Error("a diff that fits was changed")
	}
	got, cut := FitDiff(diff, map[string]bool{"named.go": true}, 2000)
	if !cut {
		t.Fatal("not cut")
	}
	if !strings.Contains(got, file("named.go", 400)) || !strings.Contains(got, file("a.go", 10)) {
		t.Errorf("kept the wrong files:\n%.300s", got)
	}
	if !strings.Contains(got, "[diff of big.go left out: 1001 lines]") || strings.Contains(got, strings.Repeat("+x\n", 500)) {
		t.Errorf("big.go not left out:\n%.300s", got)
	}
	if len(got) > 2000 {
		t.Errorf("%d bytes, over the limit", len(got))
	}
}

// A diff under the byte limit but over the token limit (dense content)
// is cut on the retry, not resent whole.
func TestAskAboutChangeCutsDenseDiff(t *testing.T) {
	var inputs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		inputs = append(inputs, req.Input)
		// One token a byte, 1,000 allowed.
		if n := len(req.Input); n > 1000 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"error":{"message":"The input token count exceeds the maximum number of tokens allowed (1000); input token count: %d."}}`, n)
			return
		}
		_, _ = io.WriteString(w, okResponse)
	}))
	defer srv.Close()
	file := func(name string, n int) string {
		return "diff --git a/" + name + " b/" + name + "\n" + strings.Repeat("+x\n", n)
	}
	diff := file("big.go", 300) + file("small.go", 50) // ~1,100 bytes, under the 3,000-byte limit
	_, cut, err := testClient(srv.URL).AskAboutChange(context.Background(), "H\n", diff, nil, "", map[string]Question{"q": Yes("?", "", "")}, 1000)
	if err != nil {
		t.Fatalf("%v (after %d requests)", err, len(inputs))
	}
	if !cut || len(inputs) != 2 || !strings.Contains(inputs[1], "[diff of big.go left out") || !strings.Contains(inputs[1], file("small.go", 50)) {
		t.Errorf("cut %v after %d requests; last input:\n%.200s", cut, len(inputs), inputs[len(inputs)-1])
	}
}
