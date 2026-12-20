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
	"fmt"
	"path"
	"strings"

	"github.com/go-steer/surveyor/internal/route"
)

// diffPart is the part of the reviewed diff one finder sees.
type diffPart struct {
	// Index counts from 1; Total is 1 when the diff fits in one prompt.
	Index, Total int
	Diff         string
}

// chunk splits a diff over maxBytes into parts of whole files, in diff
// order, after collapsing deleted files (collapseDeletions), each up to chunkBytes. A directory's files (a package and its
// tests) share a part unless together they exceed chunkBytes; a single
// larger file is a part of its own. A diff within maxBytes, or one that
// doesn't parse, is one part.
func chunk(diff string, maxBytes, chunkBytes int) []diffPart {
	if len(diff) > maxBytes {
		diff = collapseDeletions(diff)
	}
	files := route.SplitDiff(diff)
	if len(diff) <= maxBytes || len(files) == 0 {
		return []diffPart{{Index: 1, Total: 1, Diff: diff}}
	}
	// Consecutive files of one directory form a group.
	var groups [][]route.FileDiff
	for i, f := range files {
		if i == 0 || path.Dir(f.Path) != path.Dir(files[i-1].Path) {
			groups = append(groups, nil)
		}
		groups[len(groups)-1] = append(groups[len(groups)-1], f)
	}
	var parts []diffPart
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			parts = append(parts, diffPart{Index: len(parts) + 1, Diff: b.String()})
			b.Reset()
		}
	}
	for _, g := range groups {
		size := 0
		for _, f := range g {
			size += len(f.Text)
		}
		if b.Len() > 0 && b.Len()+size > chunkBytes {
			flush() // the group starts a part of its own
		}
		for _, f := range g {
			if b.Len() > 0 && b.Len()+len(f.Text) > chunkBytes {
				flush() // a group larger than a part is split by file
			}
			b.WriteString(f.Text)
		}
	}
	flush()
	for i := range parts {
		parts[i].Total = len(parts)
	}
	return parts
}

// chunksCount is Coverage.Chunks: 0 for a diff reviewed whole.
func chunksCount(parts []diffPart) int {
	if len(parts) <= 1 {
		return 0
	}
	return len(parts)
}

// collapseDeletions replaces the removed lines of each deleted file with
// one line saying how many there were, keeping its header, so the file
// still appears as deleted. A clean-up deleting thousands of lines would
// otherwise fill many parts with code that no longer exists; what a
// reviewer checks is the code that still refers to it, which the rest of
// the diff and the checkout show.
func collapseDeletions(diff string) string {
	var b strings.Builder
	var section strings.Builder
	flush := func() {
		text := section.String()
		section.Reset()
		header, body, ok := strings.Cut(text, "\n@@")
		if !ok || !strings.HasPrefix(text, "diff --git ") || !strings.Contains(header+"\n", "\ndeleted file mode ") {
			b.WriteString(text) // anything else is kept as it is
			return
		}
		removed := 0
		for _, l := range strings.Split(body, "\n") {
			if strings.HasPrefix(l, "-") {
				removed++
			}
		}
		fmt.Fprintf(&b, "%s\n[deleted file: %d lines removed, not shown]\n", header, removed)
	}
	for _, l := range strings.SplitAfter(diff, "\n") {
		// Hunk lines start with " ", "+" or "-", so this is a file header.
		if strings.HasPrefix(l, "diff --git ") {
			flush()
		}
		section.WriteString(l)
	}
	flush()
	return b.String()
}
