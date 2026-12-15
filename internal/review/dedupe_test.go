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

package review

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	adkmodel "google.golang.org/adk/v2/model"
	"google.golang.org/genai"

	"github.com/go-steer/core-agent/v3/pkg/usage"
)

func TestClusters(t *testing.T) {
	fs := []Finding{
		{File: "a.go", Line: 10},  // 0
		{File: "b.go", Line: 5},   // 1
		{File: "a.go", Line: 20},  // 2
		{File: "a.go", Line: 390}, // 3: far away, still compared
		{File: "c.go", Line: 15},  // 4: alone in its file
	}
	if got, want := clusters(fs), [][]int{{0, 2, 3}}; !reflect.DeepEqual(got, want) {
		t.Errorf("clusters = %v, want %v", got, want)
	}
}

func TestDedupeDropsMarkedDuplicates(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root+"/main.go", "package main\n")
	fs := []Finding{
		{File: "w.go", Line: 1034, Summary: "writer drops thinking_level"},
		{File: "f.go", Line: 311, Summary: "facade drops thinking_level"},
		{File: "w.go", Line: 1034, Summary: "Markdown write loses the level"},
		{File: "w.go", Line: 1040, Summary: "a different defect nearby"},
	}
	var prompt string
	m := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
		if hasToolResponse(req) {
			return nil
		}
		prompt = userText(req)
		return calls(&genai.FunctionCall{ID: "d", Name: "mark_duplicate", Args: map[string]any{"id": "D3", "of": "D1"}})
	}}
	got := dedupe(context.Background(), Input{Workdir: root}, Options{Verifier: m}, usage.NewTracker(), fs)
	if len(got) != 3 || got[0].Summary != fs[0].Summary || got[1].Summary != fs[1].Summary || got[2].Summary != fs[3].Summary {
		t.Errorf("dedupe kept %+v; want D3 dropped and the rest in order", got)
	}
	if strings.Contains(prompt, "facade drops") {
		t.Errorf("a finding alone in its file and range should not be sent: %s", prompt)
	}

	// A model that marks a later finding as the original is refused, and a
	// failure keeps every finding.
	bad := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
		if hasToolResponse(req) {
			return nil
		}
		return calls(&genai.FunctionCall{ID: "d", Name: "mark_duplicate", Args: map[string]any{"id": "D1", "of": "D3"}})
	}}
	if got := dedupe(context.Background(), Input{Workdir: root}, Options{Verifier: bad}, usage.NewTracker(), fs); len(got) != 4 {
		t.Errorf("a backwards mark should drop nothing; kept %d", len(got))
	}
}

// TestDedupeRefusesCrossGroupAndLessSevereMarks: a mark across files, or
// one that would drop a more severe report in favour of a less severe one,
// is refused; a same-file mark at equal or lower severity still drops.
func TestDedupeRefusesCrossGroupAndLessSevereMarks(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root+"/main.go", "package main\n")
	fs := []Finding{
		{File: "a.go", Line: 1, Severity: SeverityNit, Summary: "D1"},
		{File: "a.go", Line: 2, Severity: SeverityImportant, Summary: "D2"},
		{File: "b.go", Line: 1, Severity: SeverityImportant, Summary: "D3"},
		{File: "b.go", Line: 2, Severity: SeverityImportant, Summary: "D4"},
		{File: "a.go", Line: 3, Severity: SeverityNit, Summary: "D5"},
	}
	var results []string
	m := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
		if hasToolResponse(req) {
			for _, c := range req.Contents {
				for _, p := range c.Parts {
					if p.FunctionResponse != nil {
						results = append(results, fmt.Sprint(p.FunctionResponse.Response))
					}
				}
			}
			return nil
		}
		return calls(
			&genai.FunctionCall{ID: "x", Name: "mark_duplicate", Args: map[string]any{"id": "D3", "of": "D1"}}, // another file
			&genai.FunctionCall{ID: "s", Name: "mark_duplicate", Args: map[string]any{"id": "D2", "of": "D1"}}, // would drop the important one
			&genai.FunctionCall{ID: "n", Name: "mark_duplicate", Args: map[string]any{"id": "D5", "of": "D1"}}, // nit of nit: dropped
			&genai.FunctionCall{ID: "b", Name: "mark_duplicate", Args: map[string]any{"id": "D4", "of": "D3"}}, // same file and severity: dropped
		)
	}}
	got := dedupe(context.Background(), Input{Workdir: root}, Options{Verifier: m}, usage.NewTracker(), fs)
	var kept []string
	for _, f := range got {
		kept = append(kept, f.Summary)
	}
	if want := []string{"D1", "D2", "D3"}; !reflect.DeepEqual(kept, want) {
		t.Errorf("kept %v, want %v (tool results %v)", kept, want, results)
	}
}

// A report citing a rule isn't dropped for one that doesn't cite it.
func TestDedupeKeepsRuleCitation(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root+"/main.go", "package main\n")
	fs := []Finding{
		{File: "a.go", Line: 1, Severity: SeverityShouldFix, Summary: "D1"},
		{File: "a.go", Line: 1, Severity: SeverityShouldFix, Summary: "D2", Rule: "data-loss"},
	}
	m := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
		if hasToolResponse(req) {
			return nil
		}
		return calls(&genai.FunctionCall{ID: "d", Name: "mark_duplicate", Args: map[string]any{"id": "D2", "of": "D1"}})
	}}
	got := dedupe(context.Background(), Input{Workdir: root}, Options{Verifier: m}, usage.NewTracker(), fs)
	if len(got) != 2 {
		t.Errorf("kept %d findings, want both: the rule-citing one can't be dropped for an uncited one", len(got))
	}
}
