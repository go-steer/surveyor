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

	"github.com/go-steer/surveyor/internal/review"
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

// Findings name a renamed file by its new path; git C-quotes unusual
// paths. Both are still kept first when the diff is cut.
func TestFitDiffPaths(t *testing.T) {
	body := strings.Repeat("+x\n", 300)
	renamed := "diff --git a/old.go b/new.go\nsimilarity index 90%\nrename from old.go\nrename to new.go\n--- a/old.go\n+++ b/new.go\n@@ -1 +1 @@\n--- not a header\n" + body
	quoted := "diff --git \"a/sp ace\\303\\251.go\" \"b/sp ace\\303\\251.go\"\n--- \"a/sp ace\\303\\251.go\"\n+++ \"b/sp ace\\303\\251.go\"\n@@ -1 +1 @@\n" + body
	deleted := "diff --git a/gone.go b/gone.go\ndeleted file mode 100644\n--- a/gone.go\n+++ /dev/null\n@@ -1 +0,0 @@\n" + strings.Repeat("-x\n", 300)
	small := "diff --git a/small.go b/small.go\n--- a/small.go\n+++ b/small.go\n@@ -1 +1 @@\n+y\n"
	diff := small + renamed + quoted + deleted
	for _, tc := range []struct {
		keep, want, gone string
	}{
		{"new.go", "rename to new.go", "+++ /dev/null"},
		{"sp aceé.go", `+++ "b/sp ace\303\251.go"`, "rename to new.go"},
		{"gone.go", "+++ /dev/null", "rename to new.go"},
	} {
		got, cut := FitDiff(diff, map[string]bool{tc.keep: true}, len(renamed)+len(small)+400)
		if !cut || !strings.Contains(got, tc.want) || strings.Contains(got, tc.gone) {
			t.Errorf("keep %q: cut %v, got:\n%.400s", tc.keep, cut, got)
		}
	}
	if name, _ := diffPaths(renamed, nil); name != "new.go" {
		t.Errorf("renamed file named %q", name)
	}
	if name, _ := diffPaths(deleted, nil); name != "gone.go" {
		t.Errorf("deleted file named %q", name)
	}
}

// A response missing a finding's answer, or with malformed probabilities,
// is an error, not a zero score.
func TestScoreFindingsChecksAnswers(t *testing.T) {
	good := `"f1_label":{"type":"choice","choice":"real","confidence":0.7,"probabilities":{"real":0.7,"nit":0.2,"false_positive":0.1}},"f1_block":{"type":"noul","noul":0.6,"confidence":0.6}`
	for _, tc := range []struct {
		name, answers, want string
	}{
		{"ok", good, ""},
		{"block zero", `"f1_label":{"type":"choice","probabilities":{"real":0.7,"nit":0.2,"false_positive":0.1}},"f1_block":{"type":"noul","noul":0}`, ""},
		{"block missing", `"f1_label":{"type":"choice","probabilities":{"real":0.7,"nit":0.2,"false_positive":0.1}}`, "no yes/no answer for f1_block"},
		{"label missing", `"f1_block":{"type":"noul","noul":0.6}`, "no choice answer for f1_label"},
		{"block untyped", `"f1_label":{"type":"choice","probabilities":{"real":0.7,"nit":0.2,"false_positive":0.1}},"f1_block":{"noul":0.6}`, "no yes/no answer for f1_block"},
		{"block out of range", `"f1_label":{"type":"choice","probabilities":{"real":0.7,"nit":0.2,"false_positive":0.1}},"f1_block":{"type":"noul","noul":1.5}`, "no yes/no answer for f1_block"},
		{"no probabilities", `"f1_label":{"type":"choice","choice":"real"},"f1_block":{"type":"noul","noul":0.6}`, `has no probability for "real"`},
		{"bad sum", `"f1_label":{"type":"choice","probabilities":{"real":0.7,"nit":0.7,"false_positive":0.1}},"f1_block":{"type":"noul","noul":0.6}`, "sum to 1.500"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"answers":{`+tc.answers+`},"usage":{"total_input_tokens":5}}`)
			}))
			defer srv.Close()
			sc, _, _, err := testClient(srv.URL).ScoreFindings(context.Background(), "H", "d", []review.Finding{{File: "a.go"}}, 1000)
			if tc.want == "" {
				if err != nil || sc[0].PReal != 0.7 || (sc[0].PBlock != 0.6 && tc.name == "ok") || (sc[0].PBlock != 0 && tc.name == "block zero") {
					t.Errorf("scores %+v, %v", sc, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err %v, want %q", err, tc.want)
			}
		})
	}
}
