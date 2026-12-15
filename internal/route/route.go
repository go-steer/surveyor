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

// Package route picks a review lane for a pull request. A lane is a set of
// finder passes (docs/surveyor-app.md, "Routing"):
//
//   - light: every changed file is documentation, tests or generated;
//   - deep: the change is risky (security-sensitive paths, a large or
//     wide change, or the review:deep label);
//   - default: everything else.
//
// Deep wins over light: a repository's light paths never hide a sensitive
// file. Repositories add their own paths in .github/surveyor.yaml, read
// from the default branch tip so a pull request cannot reroute its own
// review and one branched long ago is routed by today's config. Nothing a pull request can do moves it
// to a cheaper lane than the built-in rules give.
package route

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Lanes, cheapest first.
const (
	Light   = "light"
	Default = "default"
	Deep    = "deep"
)

// DeepLabel on a pull request asks for the deep lane.
const DeepLabel = "review:deep"

// ConfigFile is the repository's surveyor settings (routing here, review
// rules in package rules), read from the default branch tip.
const ConfigFile = ".github/surveyor.yaml"

// Thresholds above which a change goes deep. Lines are added plus removed;
// both counts leave out files on the light list (docs, tests, generated).
const (
	DeepLines       = 1000
	DeepDirectories = 8
)

// Built-in path rules. A pattern without a slash matches a file's base
// name or any directory name on its path; one with a slash matches the
// whole path, with ** spanning directories.
var (
	builtinDeep = []string{
		"*auth*", "*security*", "*secret*", "*credential*", "*crypto*",
		"*permission*", "*sandbox*", "*token*", "*tls*", "*rbac*",
	}
	// builtinProtected are always sensitive, docs and tests included: CI,
	// and the files that decide how changes are reviewed and gated.
	builtinProtected = []string{
		".github/workflows/**", ".github/actions/**", ".github/surveyor.yaml", "CODEOWNERS",
	}
	builtinLight = []string{
		"*.md", "docs", "*_test.go", "testdata", "changelog.d/**",
		"LICENSE", "go.sum", "*.pb.go", "*_gen.go", "zz_generated*",
	}
)

// Config is the routing part of .github/surveyor.yaml:
//
//	routing:
//	  deep_paths: [pkg/tools/**, pkg/permissions/**]
//	  light_paths: [examples/**]
type Config struct {
	Routing struct {
		DeepPaths  []string `yaml:"deep_paths"`
		LightPaths []string `yaml:"light_paths"`
	} `yaml:"routing"`
}

// ParseConfig reads .github/surveyor.yaml. Empty input is the zero Config.
func ParseConfig(data []byte) (Config, error) {
	var c Config
	if err := yaml.Unmarshal(data, &c); err != nil {
		return c, fmt.Errorf("route: %s: %w", ConfigFile, err)
	}
	for _, p := range append(append([]string{}, c.Routing.DeepPaths...), c.Routing.LightPaths...) {
		if _, err := compile(p); err != nil {
			return c, fmt.Errorf("route: %s: %w", ConfigFile, err)
		}
	}
	return c, nil
}

// Decision is the lane for a pull request and why.
type Decision struct {
	Lane    string   `json:"lane"`
	Reasons []string `json:"reasons,omitempty"`
	// Lines and Directories measure the change, leaving out light files.
	Lines       int `json:"lines"`
	Directories int `json:"directories"`
}

// String is a one-line account, e.g. "deep (412 lines changed)".
func (d Decision) String() string {
	if len(d.Reasons) == 0 {
		return d.Lane
	}
	return fmt.Sprintf("%s (%s)", d.Lane, strings.Join(d.Reasons, "; "))
}

// Route picks the lane for a diff and the pull request's labels.
func Route(diff string, labels []string, cfg Config) Decision {
	files := parseDiff(diff)
	// Repository deep patterns with a slash name paths explicitly and
	// always count; name patterns (no slash) act like the built-ins.
	var deepNames, deepPaths []string
	for _, p := range cfg.Routing.DeepPaths {
		if strings.Contains(strings.Trim(p, "/ "), "/") {
			deepPaths = append(deepPaths, p)
		} else {
			deepNames = append(deepNames, p)
		}
	}
	builtinDeepRules := rules(append(append([]string{}, builtinDeep...), deepNames...))
	always := rules(append(append([]string{}, builtinProtected...), deepPaths...))
	docsAndTests, repoLight := rules(builtinLight), rules(cfg.Routing.LightPaths)

	var reasons []string
	for _, l := range labels {
		if strings.EqualFold(l, DeepLabel) {
			reasons = append(reasons, "label "+DeepLabel)
		}
	}
	var sensitive []string
	lines := 0
	dirs := map[string]bool{}
	allLight := len(files) > 0
	for _, f := range files {
		// A built-in light file (docs, tests, generated) matching a name
		// pattern is not sensitive: a test or a doc page about auth is not
		// an auth change. Protected paths and a repository's deep path
		// patterns (with a slash) always count, so a repository can send
		// Markdown agent manifests deep. Its light_paths never hide a
		// sensitive file. A rename or deletion is judged by both paths:
		// moving a workflow out of .github/workflows removes it, and
		// moving code into docs removes code, so a move is light only if
		// both ends are.
		sensitivePath := func(p string) bool {
			return p != "" && (always.match(p) || (!docsAndTests.match(p) && builtinDeepRules.match(p)))
		}
		lightPath := func(p string) bool { return docsAndTests.match(p) || repoLight.match(p) }
		moved := f.old != "" && f.old != f.path
		sens := sensitivePath(f.path) || (moved && sensitivePath(f.old))
		if !sens && lightPath(f.path) && (!moved || lightPath(f.old)) {
			continue // light: counts for nothing
		}
		if sens {
			name := f.path
			if !sensitivePath(f.path) {
				name = f.old
			}
			sensitive = append(sensitive, name)
		}
		allLight = false
		lines += f.lines
		dirs[path.Dir(f.path)] = true
		if moved && !lightPath(f.old) {
			dirs[path.Dir(f.old)] = true // a move changes its source directory too
		}
	}
	if len(sensitive) > 0 {
		sort.Strings(sensitive)
		more := ""
		if len(sensitive) > 3 {
			more = fmt.Sprintf(" and %d more", len(sensitive)-3)
			sensitive = sensitive[:3]
		}
		reasons = append(reasons, "sensitive paths: "+strings.Join(sensitive, ", ")+more)
	}
	if lines > DeepLines {
		reasons = append(reasons, fmt.Sprintf("%d lines changed", lines))
	}
	if len(dirs) > DeepDirectories {
		reasons = append(reasons, fmt.Sprintf("%d directories changed", len(dirs)))
	}
	d := Decision{Lane: Default, Lines: lines, Directories: len(dirs)}
	switch {
	case len(reasons) > 0:
		d.Lane, d.Reasons = Deep, reasons
	case allLight:
		d.Lane, d.Reasons = Light, []string{"only docs, tests or generated files"}
	}
	return d
}

type changedFile struct {
	path  string // the new path; the old one for a deletion
	old   string // the old path, when known (renames, deletions)
	lines int    // added plus removed
}

// parseDiff lists a unified diff's files and their changed line counts.
// Paths git C-quotes (unusual characters) are decoded.
func parseDiff(diff string) []changedFile {
	var files []changedFile
	cur := -1
	inHunk := false
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			files = append(files, changedFile{path: diffGitPath(l)})
			cur, inHunk = len(files)-1, false
		case cur < 0:
		case !inHunk && strings.HasPrefix(l, "rename from "):
			files[cur].old = unquote(strings.TrimPrefix(l, "rename from "))
		case !inHunk && strings.HasPrefix(l, "rename to "):
			files[cur].path = unquote(strings.TrimPrefix(l, "rename to "))
		case !inHunk && strings.HasPrefix(l, "+++ "):
			if p, ok := strings.CutPrefix(unquote(strings.TrimPrefix(l, "+++ ")), "b/"); ok {
				files[cur].path = p
			}
		case !inHunk && strings.HasPrefix(l, "--- "):
			if p, ok := strings.CutPrefix(unquote(strings.TrimPrefix(l, "--- ")), "a/"); ok {
				files[cur].old = p
				if files[cur].path == "" {
					files[cur].path = p
				}
			}
		case strings.HasPrefix(l, "@@"):
			inHunk = true
		case inHunk && (strings.HasPrefix(l, "+") || strings.HasPrefix(l, "-")):
			files[cur].lines++
		}
	}
	for i := range files {
		if files[i].path == "" {
			files[i].path = files[i].old
		}
	}
	return files
}

// diffGitPath takes the b/ path from "diff --git a/x b/x" (or its quoted
// form). The +++ and rename lines, when present, override it; this covers
// binary files, which have neither.
func diffGitPath(l string) string {
	rest := strings.TrimPrefix(l, "diff --git ")
	if i := strings.LastIndex(rest, ` "b/`); i >= 0 {
		return strings.TrimPrefix(unquote(rest[i+1:]), "b/")
	}
	if i := strings.LastIndex(rest, " b/"); i >= 0 {
		return rest[i+3:]
	}
	return ""
}

// unquote decodes a path git wrote C-quoted ("a/caf\303\251.go"), and
// returns any other path as is. Go's string-literal escapes cover git's.
func unquote(p string) string {
	if len(p) >= 2 && p[0] == '"' && p[len(p)-1] == '"' {
		if u, err := strconv.Unquote(p); err == nil {
			return u
		}
	}
	return p
}

type rule struct {
	re *regexp.Regexp
	// anyElement is set for a slash-free pattern, which matches any one
	// element of the path.
	anyElement bool
}

type ruleSet []rule

func rules(patterns []string) ruleSet {
	var rs ruleSet
	for _, p := range patterns {
		if re, err := compile(p); err == nil {
			rs = append(rs, rule{re, !strings.Contains(strings.Trim(p, "/ "), "/")})
		}
	}
	return rs
}

// match tests the whole path, and for slash-free patterns each element.
func (rs ruleSet) match(p string) bool {
	parts := strings.Split(p, "/")
	for _, r := range rs {
		if r.re.MatchString(p) {
			return true
		}
		if r.anyElement {
			for _, part := range parts {
				if r.re.MatchString(part) {
					return true
				}
			}
		}
	}
	return false
}

// Matcher reports whether a path matches any of patterns, in the routing
// config's pattern syntax: a pattern without a slash matches a base name
// or any directory name on the path; one with a slash matches the whole
// path, with ** spanning directories.
func Matcher(patterns []string) (func(path string) bool, error) {
	for _, p := range patterns {
		if _, err := compile(p); err != nil {
			return nil, err
		}
	}
	rs := rules(patterns)
	return rs.match, nil
}

// compile turns a glob into an anchored, case-insensitive regexp: ** spans
// directories, * and ? stay within one.
func compile(glob string) (*regexp.Regexp, error) {
	glob = strings.Trim(strings.TrimSpace(glob), "/")
	if glob == "" {
		return nil, fmt.Errorf("empty path pattern")
	}
	var b strings.Builder
	b.WriteString("(?i)^")
	for i := 0; i < len(glob); i++ {
		switch c := glob[i]; {
		case strings.HasPrefix(glob[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(glob[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			r, size := utf8.DecodeRuneInString(glob[i:])
			b.WriteString(regexp.QuoteMeta(string(r)))
			i += size - 1
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

// PassSpec is one finder pass of a lane, by model name.
type PassSpec struct {
	Model string
	Style string
}

// DefaultLanes are the lanes' finder passes, measured on the replay
// harness (docs/surveyor-app.md, "Routing"; docs/replay.md):
//
//   - light: one Sonnet pass with the completeness check;
//   - default: Sonnet lenses plus one Gemini Hydrogen pass, since a
//     second model family finds defects a second Sonnet pass doesn't;
//   - deep: one Opus and one Gemini Hydrogen pass. Neon in place of
//     Hydrogen found 146 defects to 136 at 1.7 times the cost
//     (docs/replay/2026-12-core-agent-deep-and-rules.md).
const DefaultLanes = "light=claude-sonnet-5-5:omissions;" +
	"default=claude-sonnet-5-5:lenses,gemini-4-hydrogen:omissions;" +
	"deep=claude-opus-5-5:omissions,gemini-4-hydrogen:omissions"

// ParseLanes reads a lane spec, "lane=model:style,model:style;lane=...".
// Every lane must be given; styles are checked by the caller.
func ParseLanes(spec string) (map[string][]PassSpec, error) {
	out := map[string][]PassSpec{}
	for _, part := range strings.Split(spec, ";") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		lane, list, ok := strings.Cut(part, "=")
		lane = strings.TrimSpace(lane)
		if !ok || (lane != Light && lane != Default && lane != Deep) {
			return nil, fmt.Errorf("route: lane spec %q: want light=, default= or deep=", part)
		}
		if _, dup := out[lane]; dup {
			return nil, fmt.Errorf("route: lane %s given twice", lane)
		}
		for _, p := range strings.Split(list, ",") {
			model, style, ok := strings.Cut(strings.TrimSpace(p), ":")
			if !ok || model == "" || style == "" {
				return nil, fmt.Errorf("route: lane %s: pass %q: want model:style", lane, p)
			}
			out[lane] = append(out[lane], PassSpec{Model: model, Style: style})
		}
	}
	for _, lane := range []string{Light, Default, Deep} {
		if len(out[lane]) == 0 {
			return nil, fmt.Errorf("route: lane spec has no %s lane", lane)
		}
	}
	return out, nil
}
