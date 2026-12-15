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

package route

import (
	"fmt"
	"strings"
	"testing"
)

// fileDiff is a diff for one file adding n lines.
func fileDiff(path string, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1,1 +1,%d @@\n x\n", path, path, path, path, n+1)
	for i := 0; i < n; i++ {
		b.WriteString("+line\n")
	}
	return b.String()
}

func TestRoute(t *testing.T) {
	var cfg Config
	cfg.Routing.DeepPaths = []string{"pkg/models/**", "examples/deploy/**", "*guardrail*"}
	cfg.Routing.LightPaths = []string{"examples/**"}
	wide := ""
	for i := 0; i <= DeepDirectories; i++ {
		wide += fileDiff(fmt.Sprintf("pkg/d%d/x.go", i), 1)
	}
	moves := ""
	for i := 0; i <= DeepDirectories; i++ {
		moves += fmt.Sprintf("diff --git a/pkg/d%[1]d/x.go b/pkg/merged/x%[1]d.go\nsimilarity index 100%%\nrename from pkg/d%[1]d/x.go\nrename to pkg/merged/x%[1]d.go\n", i)
	}
	deletion := "diff --git a/pkg/auth/old.go b/pkg/auth/old.go\ndeleted file mode 100644\n--- a/pkg/auth/old.go\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-a\n-b\n"
	cases := []struct {
		name, diff string
		labels     []string
		lane, why  string
	}{
		{"small change", fileDiff("pkg/runner/run.go", 10), nil, Default, ""},
		{"docs only", fileDiff("README.md", 5) + fileDiff("docs/guide/x.mdx", 5), nil, Light, "only docs"},
		{"tests only", fileDiff("pkg/runner/run_test.go", 50) + fileDiff("pkg/runner/testdata/in.json", 5), nil, Light, "only docs"},
		{"repo light path", fileDiff("examples/demo/main.go", 30), nil, Light, "only docs"},
		{"repo light path never hides a sensitive file", fileDiff("examples/demo/auth.go", 3), nil, Deep, "examples/demo/auth.go"},
		{"repo deep path under a repo light path", fileDiff("examples/deploy/role.yaml", 3), nil, Deep, "examples/deploy/role.yaml"},
		{"a repo deep path counts even for docs and tests", fileDiff("pkg/models/agents/sub.md", 3), nil, Deep, "pkg/models/agents/sub.md"},
		{"a repo name pattern skips docs and tests", fileDiff("docs/archive/guardrail-design.md", 3) + fileDiff("pkg/x/guardrail_test.go", 3), nil, Light, ""},
		{"a repo name pattern catches code", fileDiff("pkg/x/guardrail.go", 3), nil, Deep, "pkg/x/guardrail.go"},
		{"the routing config itself", fileDiff(".github/surveyor.yaml", 1), nil, Deep, ".github/surveyor.yaml"},
		{"code owners", fileDiff(".github/CODEOWNERS", 1), nil, Deep, "CODEOWNERS"},
		{"composite action", fileDiff(".github/actions/setup/action.yml", 1), nil, Deep, "sensitive paths"},
		{"built-in sensitive path", fileDiff("pkg/permissions/gate.go", 3), nil, Deep, "sensitive paths: pkg/permissions/gate.go"},
		{"workflow", fileDiff(".github/workflows/ci.yml", 1), nil, Deep, "sensitive paths"},
		{"repo deep path", fileDiff("pkg/models/anthropic/history.go", 3), nil, Deep, "pkg/models/anthropic/history.go"},
		{"deleted sensitive file", deletion, nil, Deep, "pkg/auth/old.go"},
		{"test of sensitive code stays light", fileDiff("pkg/auth/auth_test.go", 5), nil, Light, ""},
		{"label", fileDiff("pkg/runner/run.go", 1), []string{"Review:Deep"}, Deep, "label review:deep"},
		{"label beats light", fileDiff("README.md", 1), []string{DeepLabel}, Deep, "label"},
		{"large", fileDiff("pkg/runner/run.go", DeepLines+1), nil, Deep, fmt.Sprintf("%d lines changed", DeepLines+1)},
		{"large but generated", fileDiff("go.sum", 5000) + fileDiff("pkg/runner/run.go", 1), nil, Default, ""},
		{"wide", wide, nil, Deep, fmt.Sprintf("%d directories changed", DeepDirectories+1)},
		{"empty diff", "", nil, Default, ""},
		{"protected path under a docs directory", fileDiff(".github/actions/docs/action.yml", 1), nil, Deep, ".github/actions/docs/action.yml"},
		{"CODEOWNERS under docs", fileDiff("docs/CODEOWNERS", 1), nil, Deep, "docs/CODEOWNERS"},
		{"rename out of a protected path", "diff --git a/.github/workflows/ci.yml b/docs/ci.yml\nsimilarity index 100%\nrename from .github/workflows/ci.yml\nrename to docs/ci.yml\n", nil, Deep, ".github/workflows/ci.yml"},
		{"rename into a sensitive path", "diff --git a/pkg/x/a.go b/pkg/auth/a.go\nsimilarity index 100%\nrename from pkg/x/a.go\nrename to pkg/auth/a.go\n", nil, Deep, "pkg/auth/a.go"},
		{"code moved into docs", "diff --git a/pkg/runner/run.go b/docs/run.go\nsimilarity index 100%\nrename from pkg/runner/run.go\nrename to docs/run.go\n", nil, Default, ""},
		{"docs moved within docs stay light", "diff --git a/docs/a.md b/docs/old/a.md\nsimilarity index 100%\nrename from docs/a.md\nrename to docs/old/a.md\n", nil, Light, "only docs"},
		{"moves count their source directories", moves, nil, Deep, fmt.Sprintf("%d directories changed", DeepDirectories+2)},
		{"quoted path", "diff --git \"a/pkg/auth/caf\\303\\251.go\" \"b/pkg/auth/caf\\303\\251.go\"\n--- \"a/pkg/auth/caf\\303\\251.go\"\n+++ \"b/pkg/auth/caf\\303\\251.go\"\n@@ -1 +1,2 @@\n x\n+y\n", nil, Deep, "pkg/auth/café.go"},
	}
	for _, c := range cases {
		d := Route(c.diff, c.labels, cfg)
		if d.Lane != c.lane || !strings.Contains(d.String(), c.why) {
			t.Errorf("%s: got %q, want lane %s mentioning %q", c.name, d, c.lane, c.why)
		}
	}
}

func TestRouteNamesAtMostThreeSensitivePaths(t *testing.T) {
	diff := ""
	for _, f := range []string{"a/auth.go", "b/auth.go", "c/auth.go", "d/auth.go", "e/auth.go"} {
		diff += fileDiff(f, 1)
	}
	if got := Route(diff, nil, Config{}).String(); !strings.Contains(got, "c/auth.go and 2 more") || strings.Contains(got, "d/auth.go") {
		t.Errorf("got %q", got)
	}
}

func TestGlob(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          bool
	}{
		{"*.md", "docs/a/README.md", true},
		{"*.md", "main.go", false},
		{"docs", "docs/x.go", true},
		{"docs", "pkg/docs/x.go", true},
		{"docs", "pkg/docsy/x.go", false},
		{"pkg/models/**", "pkg/models/a/b.go", true},
		{"pkg/models/**", "pkg/modelsx/b.go", false},
		{"pkg/models/**", "internal/pkg/models/b.go", false},
		{"**/gen/*.go", "a/b/gen/x.go", true},
		{"**/gen/*.go", "gen/x.go", true},
		{"**/gen/*.go", "gen/sub/x.go", false},
		{"*auth*", "pkg/Auth/users.go", true},
		{"cmd/?.go", "cmd/a.go", true},
		{"cmd/?.go", "cmd/ab.go", false},
		{"pkg/認証/**", "pkg/認証/check.go", true},
		{"pkg/?/x.go", "pkg/認/x.go", true},
	}
	for _, c := range cases {
		if got := rules([]string{c.pattern}).match(c.path); got != c.want {
			t.Errorf("%q matches %q = %v, want %v", c.pattern, c.path, got, c.want)
		}
	}
}

func TestParseConfig(t *testing.T) {
	c, err := ParseConfig([]byte("routing:\n  deep_paths: [pkg/a/**]\n  light_paths: [examples/**]\nother: ignored\n"))
	if err != nil || len(c.Routing.DeepPaths) != 1 || len(c.Routing.LightPaths) != 1 {
		t.Errorf("ParseConfig = %+v, %v", c, err)
	}
	if c, err := ParseConfig(nil); err != nil || len(c.Routing.DeepPaths) != 0 {
		t.Errorf("empty config = %+v, %v", c, err)
	}
	for _, bad := range []string{"routing: [", "routing:\n  deep_paths: ['']\n"} {
		if _, err := ParseConfig([]byte(bad)); err == nil {
			t.Errorf("ParseConfig(%q) should fail", bad)
		}
	}
}

func TestParseLanes(t *testing.T) {
	lanes, err := ParseLanes(DefaultLanes)
	if err != nil {
		t.Fatal(err)
	}
	if got := lanes[Default]; len(got) != 2 || got[1] != (PassSpec{"gemini-4-hydrogen", "omissions"}) {
		t.Errorf("default lane = %v", got)
	}
	if got := lanes[Deep]; len(got) != 2 || got[0].Model != "claude-opus-5-5" || got[1] != (PassSpec{"gemini-4-hydrogen", "omissions"}) {
		t.Errorf("deep lane = %v", got)
	}
	for _, bad := range []string{
		"light=a:b;default=a:b",                    // no deep lane
		"light=a:b;default=a:b;deep=a",             // pass without a style
		"light=a:b;default=a:b;fast=a:b",           // unknown lane
		"light=a:b;light=a:b;default=a:b;deep=a:b", // twice
	} {
		if _, err := ParseLanes(bad); err == nil {
			t.Errorf("ParseLanes(%q) should fail", bad)
		}
	}
}
