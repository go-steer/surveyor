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
	"strings"
	"sync"
	"testing"

	adkmodel "google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// partDiff is a diff for one file adding n lines.
func partDiff(path string, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1 +1,%d @@\n x\n", path, path, path, path, n+1)
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "+%s line %d\n", path, i)
	}
	return b.String()
}

func TestChunk(t *testing.T) {
	small := partDiff("a.go", 2)
	if got := chunk(small, 1000, 500); len(got) != 1 || got[0].Diff != small || got[0].Total != 1 || chunksCount(got) != 0 {
		t.Errorf("a diff that fits = %+v", got)
	}
	var diff string
	for _, p := range []string{"pkg/a/a.go", "pkg/a/a_test.go", "pkg/b/b.go", "pkg/c/c.go", "pkg/c/c_test.go"} {
		diff += partDiff(p, 5)
	}
	size := len(partDiff("pkg/a/a.go", 5)) + len(partDiff("pkg/a/a_test.go", 5))
	parts := chunk(diff, size, size)
	var joined string
	for i, p := range parts {
		joined += p.Diff
		if p.Index != i+1 || p.Total != len(parts) || len(p.Diff) > size {
			t.Errorf("part %d = index %d of %d, %d bytes", i, p.Index, p.Total, len(p.Diff))
		}
	}
	if joined != diff || len(parts) != 3 || chunksCount(parts) != 3 {
		t.Fatalf("%d parts don't rejoin to the diff", len(parts))
	}
	if !strings.Contains(parts[0].Diff, "a_test.go") || strings.Contains(parts[0].Diff, "pkg/b/") {
		t.Errorf("a file and its test should share a part: %q", parts[0].Diff)
	}
	// A directory that fits in a part isn't split, even when the part
	// before it has room for some of its files.
	sized := func(p string, n int) string { return partDiff(p, n) }
	pkgs := sized("a/a.go", 100) + sized("b/b.go", 40) + sized("b/b_test.go", 40) + sized("c/c.go", 40)
	limit := len(sized("a/a.go", 100)) + len(sized("b/b.go", 40)) + 10
	got := chunk(pkgs, limit, limit+len(sized("b/b_test.go", 40))/2)
	for _, p := range got {
		if strings.Contains(p.Diff, "b/b.go") != strings.Contains(p.Diff, "b/b_test.go") {
			t.Errorf("package b was split across parts: %d parts", len(got))
		}
	}
	// A file larger than a part is a part of its own.
	big := partDiff("big.go", 50) + partDiff("z.go", 1)
	if got := chunk(big, 100, 100); len(got) != 2 || !strings.Contains(got[0].Diff, "big.go") {
		t.Errorf("an oversized file = %d parts", len(got))
	}
}

func TestFinderPromptPart(t *testing.T) {
	diff := partDiff("a.go", 1) + partDiff("b.go", 1) + partDiff("c.go", 1)
	in := Input{PR: PullRequest{Repo: "o/r", Number: 1, HeadSHA: "h", Diff: diff}}
	p := finderPrompt(in, 1<<20, diffPart{Index: 2, Total: 3, Diff: partDiff("b.go", 1)})
	for _, want := range []string{"part 2 of 3", "<diff>\ndiff --git a/b.go", "<pull_request_files>\na.go\nb.go\nc.go"} {
		if !strings.Contains(p, want) {
			t.Errorf("part prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "a.go line 0") || strings.Contains(p, "c.go line 0") {
		t.Errorf("a part's prompt should hold only its own diff:\n%s", p)
	}
	in.Incremental = &Incremental{SinceSHA: "h0", Diff: diff}
	if p := finderPrompt(in, 1<<20, diffPart{Index: 1, Total: 3, Diff: partDiff("a.go", 1)}); !strings.Contains(p, "part 1 of 3") || !strings.Contains(p, "<diff_since_last_review>\ndiff --git a/a.go") || strings.Contains(p, "b.go line 0") {
		t.Errorf("incremental part prompt:\n%s", p)
	}
}

// A diff over the prompt cap is reviewed in parts: every part gets a
// finder, every part's findings are verified, and the review is complete.
func TestReviewChunked(t *testing.T) {
	root := t.TempDir()
	var diff string
	files := []string{"a.go", "b.go", "c.go"}
	for _, f := range files {
		mustWrite(t, root+"/"+f, "package main\n")
		diff += partDiff(f, 20)
	}
	var mu sync.Mutex
	prompts := map[string]bool{}
	finder := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
		if hasToolResponse(req) {
			return &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "summary"}}}
		}
		p := userText(req)
		mu.Lock()
		defer mu.Unlock()
		for _, f := range files {
			if strings.Contains(p, f+" line 0") {
				prompts[f] = true
				return calls(finding("f-"+f, f, 2, "important", "defect in "+f))
			}
		}
		t.Errorf("a finder prompt held no part's diff:\n%s", p)
		return nil
	}}
	verifier := &scriptLLM{step: func(req *adkmodel.LLMRequest) *genai.Content {
		if hasToolResponse(req) {
			return nil
		}
		return calls(&genai.FunctionCall{ID: "v", Name: "submit_verdict", Args: map[string]any{"verdict": "confirmed", "reasoning": "read it"}})
	}}
	one := len(partDiff("a.go", 20))
	res, err := Review(context.Background(), Input{PR: PullRequest{Repo: "o/r", Number: 1, HeadSHA: "h", Diff: diff}, Workdir: root},
		Options{Finder: finder, Verifier: verifier, MaxDiffBytes: one + 10, ChunkBytes: one + 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(prompts) != 3 || len(res.Findings) != 3 {
		t.Errorf("finders saw %v, findings %d; want 3 parts, 3 findings", prompts, len(res.Findings))
	}
	if c := res.Coverage; c.Chunks != 3 || c.DiffTruncated || !c.Complete() || c.DiffBytes != len(diff) {
		t.Errorf("coverage = %+v; want 3 chunks, complete", c)
	}
	if strings.Count(res.Summary, "summary") != 3 {
		t.Errorf("summary = %q; want one per part", res.Summary)
	}
}

func TestChangedFilesListsEveryFile(t *testing.T) {
	diff := partDiff("a.go", 1) +
		"diff --git a/gone.go b/gone.go\ndeleted file mode 100644\n--- a/gone.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n" +
		"diff --git a/old.go b/new.go\nsimilarity index 100%\nrename from old.go\nrename to new.go\n" +
		"diff --git a/i.png b/i.png\nindex 1..2 100644\nBinary files a/i.png and b/i.png differ\n"
	got := strings.Join(changedFiles(diff), "|")
	if got != "a.go|gone.go (deleted)|old.go -> new.go|i.png" {
		t.Errorf("changedFiles = %q", got)
	}
}

func TestCollapseDeletions(t *testing.T) {
	kept := "diff --git a/a.go b/a.go\nindex 1..2 100644\n--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,2 @@\n-old\n+new\n ctx\n"
	gone := "diff --git a/old/x.go b/old/x.go\ndeleted file mode 100644\nindex 3..0\n--- a/old/x.go\n+++ /dev/null\n@@ -1,3 +0,0 @@\n-one\n-two\n--- three\n"
	bin := "diff --git a/b.png b/b.png\ndeleted file mode 100644\nindex 4..0\nBinary files a/b.png and /dev/null differ\n"
	got := collapseDeletions("preamble\n" + kept + gone + bin)
	want := "preamble\n" + kept +
		"diff --git a/old/x.go b/old/x.go\ndeleted file mode 100644\nindex 3..0\n--- a/old/x.go\n+++ /dev/null\n[deleted file: 3 lines removed, not shown]\n" + bin
	if got != want {
		t.Errorf("collapseDeletions =\n%s\nwant\n%s", got, want)
	}
}

// TestChunkCollapsesDeletions: a diff over the prompt cap mostly from
// deleted files is collapsed, and then fits in one part.
func TestChunkCollapsesDeletions(t *testing.T) {
	kept := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n"
	var b strings.Builder
	b.WriteString(kept)
	for i := range 50 {
		fmt.Fprintf(&b, "diff --git a/d%d.go b/d%d.go\ndeleted file mode 100644\n--- a/d%d.go\n+++ /dev/null\n@@ -1,40 +0,0 @@\n%s", i, i, i, strings.Repeat("-a removed line of code\n", 40))
	}
	parts := chunk(b.String(), 10_000, 5_000)
	if len(parts) != 1 || !strings.HasPrefix(parts[0].Diff, kept) || strings.Count(parts[0].Diff, "[deleted file: 40 lines removed, not shown]") != 50 {
		t.Errorf("chunk = %d parts, first %q", len(parts), parts[0].Diff[:min(200, len(parts[0].Diff))])
	}
	// Within the cap nothing is collapsed.
	if small := kept + "diff --git a/d.go b/d.go\ndeleted file mode 100644\n--- a/d.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n"; chunk(small, 10_000, 5_000)[0].Diff != small {
		t.Error("a diff within the cap was changed")
	}
}
