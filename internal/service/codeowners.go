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
	"regexp"
	"strings"
)

// codeOwners is a parsed CODEOWNERS file: its rules in file order.
type codeOwners []ownerRule

type ownerRule struct {
	re    *regexp.Regexp
	owned bool // the rule names at least one owner
}

// parseCodeowners reads CODEOWNERS rules. The matching errs towards
// owning. A rule naming owners whose pattern GitHub reads more narrowly
// (docs/* stopping at one level, say) is read as covering the whole
// subtree. A rule naming none, which un-owns what it matches, is read as
// narrowly as GitHub does. Either way, the reading can only keep surveyor
// from approving, never let it approve an owned path. GitLab's sections
// ([Docs] @team) aren't GitHub syntax: GitHub skips such a line, and here
// it matches no path.
func parseCodeowners(text string) codeOwners {
	var out codeOwners
	for _, line := range strings.Split(text, "\n") {
		if i := strings.Index(line, "#"); i >= 0 && (i == 0 || line[i-1] != '\\') {
			line = line[:i]
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		owned := len(fields) > 1
		out = append(out, ownerRule{re: ownerPattern(strings.ReplaceAll(fields[0], `\#`, "#"), owned), owned: owned})
	}
	return out
}

// owned reports whether CODEOWNERS gives path a code owner: the last rule
// that matches decides, as on GitHub, and a rule naming no owner leaves
// the path unowned.
func (c codeOwners) owned(path string) bool {
	owned := false
	for _, r := range c {
		if r.re.MatchString(path) {
			owned = r.owned
		}
	}
	return owned
}

// ownerPattern compiles a CODEOWNERS pattern (gitignore syntax, without
// negation or character classes) to a regexp over repository paths. A
// pattern matches a path, or anything under it when the path is a
// directory. With broad unset, a pattern whose last segment has a
// wildcard (docs/*, *.md) matches only what it names, not anything
// under it, as GitHub reads docs/*.
func ownerPattern(p string, broad bool) *regexp.Regexp {
	dirOnly := strings.HasSuffix(p, "/")
	p = strings.TrimSuffix(p, "/")
	// A slash at the start or in the middle anchors the pattern at the
	// root; otherwise it matches at any depth.
	anchored := strings.Contains(p, "/")
	p = strings.TrimPrefix(p, "/")
	var b strings.Builder
	b.WriteString("^")
	if !anchored {
		b.WriteString("(?:.*/)?")
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		last := i == len(segs)-1
		if s == "**" {
			if last {
				b.WriteString(".*")
			} else {
				b.WriteString("(?:.*/)?")
			}
			continue
		}
		for _, c := range s {
			switch c {
			case '*':
				b.WriteString("[^/]*")
			case '?':
				b.WriteString("[^/]")
			default:
				b.WriteString(regexp.QuoteMeta(string(c)))
			}
		}
		if !last {
			b.WriteString("/")
		}
	}
	lastSeg := segs[len(segs)-1]
	switch {
	case dirOnly:
		b.WriteString("/.*$")
	case !broad && lastSeg != "**" && strings.ContainsAny(lastSeg, "*?"):
		b.WriteString("$")
	default:
		b.WriteString("(?:/.*)?$")
	}
	re, err := regexp.Compile(b.String())
	if err != nil {
		// Unreachable (every character is quoted), but fail towards
		// owning everything.
		return regexp.MustCompile(".*")
	}
	return re
}
