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
)

// FileDiff is one file's section of a unified diff.
type FileDiff struct {
	Path string // the new path; the old one for a deletion
	Old  string // the old path, when known
	Text string // the section, from its "diff --git" line, ending in a newline
}

// SplitDiff splits a unified diff into its files' sections.
func SplitDiff(diff string) []FileDiff {
	var out []FileDiff
	lines := strings.SplitAfter(diff, "\n")
	start := -1
	flush := func(end int) {
		if start < 0 {
			return
		}
		text := strings.Join(lines[start:end], "")
		if !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		if fs := parseDiff(text); len(fs) == 1 {
			out = append(out, FileDiff{Path: fs[0].path, Old: fs[0].old, Text: text})
		}
	}
	for i, l := range lines {
		// Hunk lines start with " ", "+" or "-", so this is a file header.
		if strings.HasPrefix(l, "diff --git ") {
			flush(i)
			start = i
		}
	}
	flush(len(lines))
	return out
}

// Interdiff is how a change differs from the same change earlier, file by
// file.
type Interdiff struct {
	// Diff is the current sections of the files whose own changes differ:
	// edited since, or new to the change.
	Diff string
	// Files are their paths, in diff order.
	Files []string
	// Dropped are the files the change touched before and no longer does.
	Dropped []string
	// Delta is a diff for routing only, not review: per changed or dropped
	// file, a header naming both ends of a rename, and one placeholder
	// line per added or removed line that differs from before (an
	// order-aware line diff), so Route counts what changed since rather
	// than whole patches.
	Delta string
}

// Empty reports whether nothing changed.
func (d Interdiff) Empty() bool { return len(d.Files) == 0 && len(d.Dropped) == 0 }

// Changed compares two diffs of one change, each against its own base:
// before (at an earlier head) and now. A file counts as changed when its
// added, removed or context lines, hunk headings, mode or rename differ.
// A rebase that leaves the change's own hunks alone changes nothing, and
// neither does a merge from the base branch; an edit moved elsewhere, or
// base changes right next to one, count as changed.
func Changed(before, now string) Interdiff {
	old := map[string]FileDiff{}
	for _, f := range SplitDiff(before) {
		old[f.Path] = f
	}
	var d Interdiff
	var b, delta strings.Builder
	seen := map[string]bool{}
	for _, f := range SplitDiff(now) {
		seen[f.Path] = true
		o, had := old[f.Path]
		if had && patchKey(o.Text) == patchKey(f.Text) {
			continue
		}
		b.WriteString(f.Text)
		d.Files = append(d.Files, f.Path)
		writeDelta(&delta, f, editDistance(patchLines(o.Text), patchLines(f.Text), maxDelta))
	}
	for _, f := range SplitDiff(before) {
		if !seen[f.Path] {
			d.Dropped = append(d.Dropped, f.Path)
			writeDelta(&delta, f, len(patchLines(f.Text)))
		}
	}
	d.Diff, d.Delta = b.String(), delta.String()
	return d
}

// patchLines are a section's added and removed lines.
func patchLines(text string) []string {
	var out []string
	inHunk := false
	for _, l := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(l, "@@"):
			inHunk = true
		case inHunk && (strings.HasPrefix(l, "+") || strings.HasPrefix(l, "-")):
			out = append(out, l)
		}
	}
	return out
}

// maxDelta caps the changed lines counted per file, well above the deep
// lane's threshold, to bound the line diff's work.
const maxDelta = 5000

// editDistance is how many lines must be added or removed to turn a into
// b, in order (Myers' algorithm), or max when it is more.
func editDistance(a, b []string, max int) int {
	n, m := len(a), len(b)
	if max > n+m {
		max = n + m
	}
	off := max + 1
	v := make([]int, 2*max+3)
	for d := 0; d <= max; d++ {
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[off+k-1] < v[off+k+1]) {
				x = v[off+k+1] // a line added
			} else {
				x = v[off+k-1] + 1 // a line removed
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x, y = x+1, y+1
			}
			v[off+k] = x
			if x >= n && y >= m {
				return d
			}
		}
	}
	return max
}

// writeDelta writes one file's routing section with n changed lines.
// Paths are written plainly, unquoted: the section is only parsed by
// Route.
func writeDelta(b *strings.Builder, f FileDiff, n int) {
	if f.Old != "" && f.Old != f.Path {
		fmt.Fprintf(b, "diff --git a/%s b/%s\nrename from %s\nrename to %s\n@@ -1 +1 @@\n", f.Old, f.Path, f.Old, f.Path)
	} else {
		fmt.Fprintf(b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1 +1 @@\n", f.Path, f.Path, f.Path, f.Path)
	}
	b.WriteString(strings.Repeat("+\n", n))
}

// patchKey is what a file's section changes, without what a rebase moves:
// hunk positions and blob hashes. It keeps context lines and the hunk
// headings (the enclosing function), so an edit moved to another place
// counts as changed. A binary file, which has no hunks, keeps its hashes.
func patchKey(text string) string {
	var b strings.Builder
	inHunk, binary := false, false
	index := ""
	for _, l := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(l, "@@"):
			inHunk = true
			b.WriteString("@@") // the position goes; the heading stays
			if i := strings.Index(l[2:], "@@"); i >= 0 {
				b.WriteString(l[2+i+2:])
			}
			b.WriteByte('\n')
		case inHunk:
			if strings.HasPrefix(l, "+") || strings.HasPrefix(l, "-") || strings.HasPrefix(l, " ") {
				b.WriteString(l)
				b.WriteByte('\n')
			}
		case strings.HasPrefix(l, "index "):
			index = l
		case strings.HasPrefix(l, "Binary files ") || strings.HasPrefix(l, "GIT binary patch"):
			binary = true
		case hasAnyPrefix(l, "new file mode", "deleted file mode", "old mode", "new mode", "rename from", "rename to", "copy from", "copy to"):
			b.WriteString(l)
			b.WriteByte('\n')
		}
	}
	if binary {
		b.WriteString(index)
	}
	return b.String()
}

func hasAnyPrefix(s string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
