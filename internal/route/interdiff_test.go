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
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// hunk is one file's diff with the given hunk position, context and
// changed lines.
func hunk(path string, at int, index, context string, changed ...string) string {
	s := "diff --git a/" + path + " b/" + path + "\nindex " + index + " 100644\n--- a/" + path + "\n+++ b/" + path + "\n"
	s += "@@ -" + strconv.Itoa(at) + ",3 +" + strconv.Itoa(at) + ",4 @@ func x()\n " + context + "\n"
	for _, c := range changed {
		s += c + "\n"
	}
	return s
}

func TestSplitDiff(t *testing.T) {
	d := hunk("a.go", 1, "1..2", "ctx", "+x") + hunk("b/c.go", 2, "3..4", "ctx", "-y")
	got := SplitDiff(d)
	if len(got) != 2 || got[0].Path != "a.go" || got[1].Path != "b/c.go" || got[0].Text+got[1].Text != d {
		t.Fatalf("SplitDiff = %+v", got)
	}
	if got := SplitDiff("diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b"); len(got) != 1 || !strings.HasSuffix(got[0].Text, "+b\n") {
		t.Errorf("a diff without a final newline = %+v", got)
	}
	if got := SplitDiff(""); len(got) != 0 {
		t.Errorf("empty diff = %+v", got)
	}
}

func TestChanged(t *testing.T) {
	before := hunk("a.go", 1, "1..2", "ctx", "+x") + hunk("b.go", 2, "3..4", "ctx", "-y") + hunk("gone.go", 1, "5..6", "c", "+z")
	cases := []struct {
		name, now      string
		files, dropped []string
	}{
		{"rebase moves hunks and hashes", hunk("a.go", 7, "9..8", "ctx", "+x") + hunk("b.go", 5, "7..7", "ctx", "-y") + hunk("gone.go", 1, "5..6", "c", "+z"), nil, nil},
		{"base changes next to a hunk", hunk("a.go", 7, "9..8", "other", "+x") + hunk("b.go", 2, "3..4", "ctx", "-y") + hunk("gone.go", 1, "5..6", "c", "+z"), []string{"a.go"}, nil},
		{"an edit moved to another function", strings.Replace(hunk("a.go", 1, "1..2", "ctx", "+x"), "func x()", "func y()", 1) + hunk("b.go", 2, "3..4", "ctx", "-y") + hunk("gone.go", 1, "5..6", "c", "+z"), []string{"a.go"}, nil},
		{"an edited file", hunk("a.go", 1, "1..2", "ctx", "+x", "+x2") + hunk("b.go", 2, "3..4", "ctx", "-y") + hunk("gone.go", 1, "5..6", "c", "+z"), []string{"a.go"}, nil},
		{"a new and a dropped file", hunk("a.go", 1, "1..2", "ctx", "+x") + hunk("b.go", 2, "3..4", "ctx", "-y") + hunk("new.go", 1, "0..1", "c", "+n"), []string{"new.go"}, []string{"gone.go"}},
	}
	for _, c := range cases {
		d := Changed(before, c.now)
		if !reflect.DeepEqual(d.Files, c.files) || !reflect.DeepEqual(d.Dropped, c.dropped) {
			t.Errorf("%s: files %v dropped %v, want %v and %v", c.name, d.Files, d.Dropped, c.files, c.dropped)
		}
		var want strings.Builder
		for _, f := range SplitDiff(c.now) {
			for _, p := range c.files {
				if f.Path == p {
					want.WriteString(f.Text)
				}
			}
		}
		if d.Diff != want.String() {
			t.Errorf("%s: diff = %q, want %q", c.name, d.Diff, want.String())
		}
	}
}

// Delta counts the lines that changed since, not whole patches, and
// includes dropped files.
func TestChangedDelta(t *testing.T) {
	long := make([]string, 200)
	for i := range long {
		long[i] = "+line " + strconv.Itoa(i)
	}
	before := hunk("a.go", 1, "1..2", "ctx", long...) + hunk("helper.go", 1, "3..4", "ctx", "+func helper() {}") + hunk("b.go", 1, "5..6", "ctx", "+x")
	now := hunk("a.go", 1, "1..2", "ctx", append(long, "+one more")...) + hunk("b.go", 1, "5..6", "ctx", "+z")
	d := Changed(before, now)
	if !reflect.DeepEqual(d.Files, []string{"a.go", "b.go"}) || !reflect.DeepEqual(d.Dropped, []string{"helper.go"}) || d.Empty() {
		t.Fatalf("files %v dropped %v", d.Files, d.Dropped)
	}
	// a.go: one added line; b.go: an edit, two lines; helper.go: one.
	if got := Route(d.Delta, nil, Config{}); got.Lines != 4 || got.Directories != 1 {
		t.Errorf("delta routes as %d lines in %d directories, want 4 in 1:\n%s", got.Lines, got.Directories, d.Delta)
	}
	if got := Route(d.Diff, nil, Config{}).Lines; got != 202 {
		t.Errorf("the review diff keeps whole patches: %d lines, want 202", got)
	}
	// Only a dropped file: still a change.
	if d := Changed(before, hunk("a.go", 1, "1..2", "ctx", long...)+hunk("b.go", 1, "5..6", "ctx", "+x")); d.Empty() || d.Diff != "" || len(d.Dropped) != 1 {
		t.Errorf("a dropped file alone = %+v, want a change with no diff", d)
	}
}

// The delta counts lines in order: reordering is change.
func TestChangedDeltaOrder(t *testing.T) {
	lines := make([]string, 60)
	reversed := make([]string, 60)
	for i := range lines {
		lines[i] = "+stmt " + strconv.Itoa(i)
		reversed[59-i] = lines[i]
	}
	d := Changed(hunk("a.go", 1, "1..2", "ctx", lines...), hunk("a.go", 1, "1..2", "ctx", reversed...))
	if got := Route(d.Delta, nil, Config{}).Lines; got < 50 {
		t.Errorf("reversing 60 lines counts %d changed lines, want at least 50", got)
	}
}

// A rename keeps its source path in the delta, so a sensitive source
// still routes deep.
func TestChangedDeltaRename(t *testing.T) {
	now := "diff --git a/pkg/auth/handler.go b/docs/handler.md\nsimilarity index 90%\nrename from pkg/auth/handler.go\nrename to docs/handler.md\n--- a/pkg/auth/handler.go\n+++ b/docs/handler.md\n@@ -1 +1,2 @@\n x\n+y\n"
	d := Changed("", now)
	if got := Route(d.Delta, nil, Config{}); got.Lane != Deep || !strings.Contains(got.String(), "pkg/auth/handler.go") {
		t.Errorf("rename out of a sensitive path routes %v:\n%s", got, d.Delta)
	}
}

func TestEditDistance(t *testing.T) {
	s := func(v string) []string { return strings.Split(v, "") }
	for _, c := range []struct {
		a, b string
		max  int
		want int
	}{
		{"", "", 10, 0}, {"abc", "abc", 10, 0}, {"abc", "abxc", 10, 1}, {"abc", "axc", 10, 2},
		{"abc", "cba", 10, 4}, {"", "abcd", 10, 4}, {"abcdef", "ghijkl", 5, 5},
	} {
		if got := editDistance(s(c.a), s(c.b), c.max); got != c.want {
			t.Errorf("editDistance(%q, %q, %d) = %d, want %d", c.a, c.b, c.max, got, c.want)
		}
	}
}

func TestChangedBinaryAndMode(t *testing.T) {
	bin := func(index string) string {
		return "diff --git a/i.png b/i.png\nindex " + index + " 100644\nBinary files a/i.png and b/i.png differ\n"
	}
	if d := Changed(bin("1..2"), bin("1..3")); len(d.Files) != 1 {
		t.Errorf("a binary file changed again should count: %+v", d)
	}
	if d := Changed(bin("1..2"), bin("1..2")); len(d.Files) != 0 {
		t.Errorf("the same binary change should not count: %+v", d)
	}
	mode := func(m string) string { return "diff --git a/run.sh b/run.sh\nold mode 100644\nnew mode " + m + "\n" }
	if d := Changed(mode("100755"), mode("100700")); len(d.Files) != 1 {
		t.Errorf("a different mode change should count: %+v", d)
	}
}
