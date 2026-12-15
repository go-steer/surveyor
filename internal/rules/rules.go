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

// Package rules loads the review rules a pull request is reviewed against
// (docs/surveyor-app.md, "Rules"): the codified lessons of earlier
// reviews, in two layers.
//
//   - Organisation rules, in surveyor.yaml at the root of the owner's
//     .github repository, apply to every repository.
//   - Repository rules, in .github/surveyor.yaml, add to them. A
//     repository can't weaken an organisation rule unless the rule says
//     it is overridable: it may then replace it (same id) or turn it off
//     (disable_rules).
//
// Both are read from the default branch tip, never from the pull request
// or its base: a pull request can't rewrite the rules it is reviewed
// against, and one branched long ago still gets today's rules.
//
// .github/surveyor.yaml can also name design documents (principles) and a
// review rulebook (playbook), read from the default branch too. A finding
// that cites a principle must quote the passage it relies on, verbatim;
// the review checks the quote is really there.
package rules

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/go-steer/surveyor/internal/route"
)

// OrgRepo and OrgFile locate the organisation rules: OrgFile in the
// owner's OrgRepo repository.
const (
	OrgRepo = ".github"
	OrgFile = "surveyor.yaml"
)

// Limits on what goes into a prompt.
const (
	maxRules = 100
	// maxRuleBytes caps one rule's text (rule, why, bad, good) and
	// maxLayerRuleBytes a layer's rules together: every finder prompt
	// carries them beside the diff.
	maxRuleBytes      = 4 << 10
	maxLayerRuleBytes = 48 << 10
	maxDocBytes       = 64 << 10
	maxDocs           = 8
	// maxAllDocsBytes caps the principles and playbook together: they go
	// into every finder prompt, beside the diff.
	maxAllDocsBytes = 128 << 10
)

// Severities a rule may carry, as review findings spell them.
const (
	Important = "important"
	ShouldFix = "should_fix"
	Nit       = "nit"
)

// Rule is one codified review rule.
type Rule struct {
	// ID is unique and kebab-case, e.g. "ctx-first-arg". Findings cite it.
	ID string `yaml:"id"`
	// Severity is the most a finding under this rule can be: important,
	// should_fix (the default) or nit.
	Severity string `yaml:"severity"`
	// Floor is the least a confirmed finding under this rule can be, for
	// classes of defect that must always block or always be raised (data
	// loss, say). Empty means no floor; it can't be above Severity.
	Floor string `yaml:"floor,omitempty"`
	// Paths limit the rule to changes touching matching files, in the
	// routing config's pattern syntax. Empty means every file.
	Paths []string `yaml:"paths,omitempty"`
	// Rule is what to check, Why the reason for it.
	Rule string `yaml:"rule"`
	Why  string `yaml:"why,omitempty"`
	// Bad and Good are short examples.
	Bad  string `yaml:"bad,omitempty"`
	Good string `yaml:"good,omitempty"`
	// Origin links the review threads the rule was learned from.
	Origin []string `yaml:"origin,omitempty"`
	// Overridable, on an organisation rule, lets a repository replace or
	// disable it.
	Overridable bool `yaml:"overridable,omitempty"`

	// Layer is "org" or "repo", set on loading.
	Layer string `yaml:"-"`
	match func(string) bool
}

// Config is one layer's file. The organisation file uses only Rules.
type Config struct {
	Rules []Rule `yaml:"rules"`
	// DisableRules turns off overridable organisation rules.
	DisableRules []string `yaml:"disable_rules,omitempty"`
	// Principles are paths of design documents a change should follow.
	Principles []string `yaml:"principles,omitempty"`
	// Playbook is the path of a review rulebook: how to review this
	// repository, read as guidance.
	Playbook string `yaml:"playbook,omitempty"`
}

// rank orders a rule's severities, nit lowest.
func rank(s string) int {
	switch s {
	case Important:
		return 3
	case ShouldFix:
		return 2
	case Nit:
		return 1
	}
	return 0
}

var idRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

// Parse reads one layer ("org" or "repo"). Empty input is the zero
// Config. Rules that don't validate are an error: a typo in a rules file
// should be fixed, not silently skipped.
func Parse(data []byte, layer string) (Config, error) {
	var c Config
	if err := yaml.Unmarshal(data, &c); err != nil {
		return c, err
	}
	if len(c.Rules) > maxRules {
		return c, fmt.Errorf("%d rules, more than %d", len(c.Rules), maxRules)
	}
	seen := map[string]bool{}
	total := 0
	for i := range c.Rules {
		r := &c.Rules[i]
		r.Layer = layer
		if !idRE.MatchString(r.ID) {
			return c, fmt.Errorf("rule %q: id must be kebab-case, 2 to 63 characters", r.ID)
		}
		if seen[r.ID] {
			return c, fmt.Errorf("rule %q: duplicate id", r.ID)
		}
		seen[r.ID] = true
		if strings.TrimSpace(r.Rule) == "" {
			return c, fmt.Errorf("rule %q: rule text is empty", r.ID)
		}
		size := len(r.Rule) + len(r.Why) + len(r.Bad) + len(r.Good)
		if size > maxRuleBytes {
			return c, fmt.Errorf("rule %q: %d bytes of rule, why, bad and good, more than %d", r.ID, size, maxRuleBytes)
		}
		if total += size; total > maxLayerRuleBytes {
			return c, fmt.Errorf("rules: more than %d bytes of rule text together", maxLayerRuleBytes)
		}
		switch r.Severity {
		case "":
			r.Severity = ShouldFix
		case Important, ShouldFix, Nit:
		default:
			return c, fmt.Errorf("rule %q: severity %q: want important, should_fix or nit", r.ID, r.Severity)
		}
		switch r.Floor {
		case "":
		case Important, ShouldFix, Nit:
			if rank(r.Floor) > rank(r.Severity) {
				return c, fmt.Errorf("rule %q: floor %s is above severity %s", r.ID, r.Floor, r.Severity)
			}
		default:
			return c, fmt.Errorf("rule %q: floor %q: want important, should_fix or nit", r.ID, r.Floor)
		}
		if layer == "repo" && r.Overridable {
			return c, fmt.Errorf("rule %q: overridable applies only to organisation rules", r.ID)
		}
		m, err := route.Matcher(r.Paths)
		if err != nil {
			return c, fmt.Errorf("rule %q: %w", r.ID, err)
		}
		if len(r.Paths) > 0 {
			r.match = m
		}
	}
	if layer == "org" && (len(c.DisableRules) > 0 || len(c.Principles) > 0 || c.Playbook != "") {
		return c, errors.New("the organisation rules file takes only rules")
	}
	if len(c.Principles) > maxDocs {
		return c, fmt.Errorf("%d principles, more than %d", len(c.Principles), maxDocs)
	}
	for _, p := range append(append([]string{}, c.Principles...), c.Playbook) {
		if p != "" && !docPath(p) {
			return c, fmt.Errorf("document path %q must be relative to the repository root", p)
		}
	}
	return c, nil
}

// Merge layers repository rules over organisation rules. What the
// repository may not do (replace or disable a rule that isn't
// overridable, disable one that doesn't exist) is skipped with a warning;
// the organisation rule stays.
func Merge(org, repo Config) (rules []Rule, warnings []string) {
	byID := map[string]int{}
	for _, r := range org.Rules {
		byID[r.ID] = len(rules)
		rules = append(rules, r)
	}
	off := map[string]bool{}
	for _, id := range repo.DisableRules {
		i, ok := byID[id]
		switch {
		case !ok:
			warnings = append(warnings, fmt.Sprintf("disable_rules: %q is not an organisation rule", id))
		case !rules[i].Overridable:
			warnings = append(warnings, fmt.Sprintf("disable_rules: organisation rule %q is not overridable", id))
		default:
			off[id] = true
		}
	}
	for _, r := range repo.Rules {
		i, ok := byID[r.ID]
		if !ok {
			byID[r.ID] = len(rules)
			rules = append(rules, r)
			continue
		}
		if !rules[i].Overridable {
			warnings = append(warnings, fmt.Sprintf("rule %q: organisation rule is not overridable; the repository's version is ignored", r.ID))
			continue
		}
		rules[i] = r
		delete(off, r.ID) // replacing a rule turns it back on
	}
	out := rules[:0]
	for _, r := range rules {
		if !off[r.ID] {
			out = append(out, r)
		}
	}
	return out, warnings
}

// Doc is a document read from the default branch.
type Doc struct {
	Path string
	Text string
	cut  bool // truncated to maxDocBytes on reading
}

// Set is everything a review is held to beyond the repository's own
// guidance files.
type Set struct {
	Rules      []Rule
	Principles []Doc
	Playbook   *Doc
	// Warnings are problems loading the rules, for the log.
	Warnings []string
	docBytes int
}

// Empty reports whether the set adds nothing to a review.
func (s *Set) Empty() bool {
	return s == nil || (len(s.Rules) == 0 && len(s.Principles) == 0 && s.Playbook == nil)
}

// For returns the rules that apply to a change touching files.
func (s *Set) For(files []string) []Rule {
	if s == nil {
		return nil
	}
	var out []Rule
	for _, r := range s.Rules {
		if r.match == nil {
			out = append(out, r)
			continue
		}
		for _, f := range files {
			if r.match(f) {
				out = append(out, r)
				break
			}
		}
	}
	return out
}

// Rule returns the rule with id.
func (s *Set) Rule(id string) (Rule, bool) {
	if s != nil {
		for _, r := range s.Rules {
			if r.ID == id {
				return r, true
			}
		}
	}
	return Rule{}, false
}

// Principle returns the principle document at path.
func (s *Set) Principle(path string) (Doc, bool) {
	if s != nil {
		for _, d := range s.Principles {
			if d.Path == path {
				return d, true
			}
		}
	}
	return Doc{}, false
}

// Quotes reports whether doc contains quote, ignoring differences in
// whitespace and markdown emphasis: the finder may reflow a passage, not
// reword it. A quote under 12 characters counts only as the whole
// document, so a stray word can't pass for a passage.
func (d Doc) Quotes(quote string) bool {
	q, text := normalize(quote), normalize(d.Text)
	if q == "" {
		return false
	}
	return q == text || (len(q) >= 12 && strings.Contains(text, q))
}

func normalize(s string) string {
	s = strings.NewReplacer("*", "", "_", "", "`", "", "’", "'", "“", `"`, "”", `"`).Replace(s)
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// Fetcher reads a file at a ref; a missing file is nil, nil. An empty ref
// is the repository's default branch.
type Fetcher interface {
	FileAt(ctx context.Context, repo, ref, name string) ([]byte, error)
}

// RepoChecker is a Fetcher that can also tell whether a repository is
// readable. GitHub answers 404 both for a missing file and for a
// repository the token can't read; Load uses it to tell the two apart
// for the organisation's .github repository.
type RepoChecker interface {
	Readable(ctx context.Context, repo string) (bool, error)
}

// Load reads the organisation and repository layers and the repository's
// principles and playbook, all at the default branch tip. A layer that
// doesn't parse is skipped with a warning rather than failing the review;
// a fetch error fails it, since a review without its rules would pass
// what the rules forbid.
func Load(ctx context.Context, f Fetcher, repo string) (*Set, error) {
	owner, _, _ := strings.Cut(repo, "/")
	s := &Set{}
	var org, local Config
	data, err := f.FileAt(ctx, owner+"/"+OrgRepo, "", OrgFile)
	if err != nil {
		return nil, fmt.Errorf("reading %s/%s %s: %w", owner, OrgRepo, OrgFile, err)
	}
	if data == nil {
		// No file, or no access to the repository: only the first means
		// the organisation has no rules.
		if rc, ok := f.(RepoChecker); ok {
			readable, err := rc.Readable(ctx, owner+"/"+OrgRepo)
			if err != nil {
				return nil, fmt.Errorf("checking %s/%s: %w", owner, OrgRepo, err)
			}
			if !readable {
				s.Warnings = append(s.Warnings, fmt.Sprintf("organisation rules not applied: %s/%s does not exist or this installation can't read it", owner, OrgRepo))
			}
		}
	}
	if org, err = Parse(data, "org"); err != nil {
		s.Warnings = append(s.Warnings, fmt.Sprintf("ignoring %s/%s %s: %v", owner, OrgRepo, OrgFile, err))
		org = Config{}
	}
	data, err = f.FileAt(ctx, repo, "", route.ConfigFile)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", route.ConfigFile, err)
	}
	if local, err = Parse(data, "repo"); err != nil {
		s.Warnings = append(s.Warnings, fmt.Sprintf("ignoring the rules in %s: %v", route.ConfigFile, err))
		local = Config{}
	}
	var w []string
	s.Rules, w = Merge(org, local)
	s.Warnings = append(s.Warnings, w...)
	for _, p := range local.Principles {
		d, err := readDoc(ctx, f, repo, p)
		if err != nil {
			return nil, err
		}
		if d == nil {
			s.Warnings = append(s.Warnings, fmt.Sprintf("principles: %s does not exist on the default branch", p))
			continue
		}
		if !s.fit(d) {
			continue
		}
		s.Principles = append(s.Principles, *d)
	}
	if local.Playbook != "" {
		d, err := readDoc(ctx, f, repo, local.Playbook)
		if err != nil {
			return nil, err
		}
		switch {
		case d == nil:
			s.Warnings = append(s.Warnings, fmt.Sprintf("playbook: %s does not exist on the default branch", local.Playbook))
		case s.fit(d):
			s.Playbook = d
		}
	}
	return s, nil
}

// docPath reports whether p is a plain path inside the repository.
func docPath(p string) bool {
	p = strings.TrimPrefix(strings.TrimSpace(p), "./")
	if p == "" || strings.HasPrefix(p, "/") || strings.ContainsAny(p, "?#%\\\x00") {
		return false // a path, never a query or fragment smuggled into the URL
	}
	for _, el := range strings.Split(p, "/") {
		if el == ".." || el == "" {
			return false
		}
	}
	return true
}

// fit spends d's size from the documents' shared budget, cutting it to
// what is left; false (with a warning) when nothing is left.
func (s *Set) fit(d *Doc) bool {
	if d.cut {
		s.Warnings = append(s.Warnings, fmt.Sprintf("%s truncated: over %d KiB", d.Path, maxDocBytes>>10))
	}
	left := maxAllDocsBytes - s.docBytes
	if left <= 0 {
		s.Warnings = append(s.Warnings, fmt.Sprintf("%s left out: principles and playbook together are over %d KiB", d.Path, maxAllDocsBytes>>10))
		return false
	}
	if len(d.Text) > left {
		d.Text = d.Text[:left] + "\n[truncated]"
		s.Warnings = append(s.Warnings, fmt.Sprintf("%s truncated: principles and playbook together are over %d KiB", d.Path, maxAllDocsBytes>>10))
	}
	s.docBytes += len(d.Text)
	return true
}

func readDoc(ctx context.Context, f Fetcher, repo, path string) (*Doc, error) {
	path = strings.TrimPrefix(strings.TrimSpace(path), "./")
	data, err := f.FileAt(ctx, repo, "", path)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if data == nil {
		return nil, nil
	}
	d := &Doc{Path: path, Text: string(data)}
	if len(data) > maxDocBytes {
		d.Text, d.cut = string(data[:maxDocBytes])+"\n[truncated]", true
	}
	return d, nil
}
