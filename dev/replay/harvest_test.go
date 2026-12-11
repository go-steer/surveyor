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

package main

import (
	"context"
	"fmt"
	"gopkg.in/yaml.v3"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-steer/surveyor/internal/rules"
)

func TestHeadline(t *testing.T) {
	for body, want := range map[string]string{
		"**Nil map write on first use** (confirmed)\n\nThe map...":                        "Nil map write on first use",
		"<!-- surveyor blocking -->\n**Leak** (plausible; should fix, not blocking)\n\nx": "Leak",
		"plain text": "plain text",
	} {
		if got := headline(body); got != want {
			t.Errorf("headline(%q) = %q, want %q", body, got, want)
		}
	}
}

// Only threads with a sign someone acted on them are evidence: a thread
// that was only resolved may have been overridden.
func TestThreadEvidence(t *testing.T) {
	ev := threadEvidence([]Thread{
		{Repo: "o/r", PR: 1, Summary: "fixed", Outdated: true, Resolved: true, Body: "<!-- surveyor blocking -->\n**fixed** (confirmed)"},
		{Repo: "o/r", PR: 2, Summary: "replied", Replies: []Reply{{Author: "dev", Body: "Good catch,\nfixed in abc."}}},
		{Repo: "o/r", PR: 3, Summary: "only resolved", Resolved: true},
		{Repo: "o/r", PR: 4, Summary: "ignored"},
		{Repo: "o/r", PR: 5, Summary: "truncated", Outdated: true, Truncated: true},
		{Repo: "o/r", PR: 6, Summary: "long reply", Replies: []Reply{{Author: "dev", Body: strings.Repeat("context ", 600) + "This finding is incorrect."}}},
	})
	if len(ev) != 2 || ev[0].Summary != "fixed" || ev[1].Summary != "replied" {
		t.Fatalf("evidence = %+v", ev)
	}
	if !strings.Contains(ev[0].Signal, "changed after the comment") || strings.Contains(ev[0].Detail, "<!--") {
		t.Errorf("first = %+v", ev[0])
	}
	if !strings.Contains(ev[1].Signal, "reply from dev: Good catch, fixed in abc.") {
		t.Errorf("second signal = %q", ev[1].Signal)
	}
}

func TestCheckCandidate(t *testing.T) {
	byID := map[string]Evidence{
		"E1": {ID: "E1", Repo: "o/a", PR: 1, URL: "https://github.com/o/a/pull/1#r1"},
		"E2": {ID: "E2", Repo: "o/a", PR: 2, URL: "https://github.com/o/a/pull/2#r2"},
		"E3": {ID: "E3", Repo: "o/a", PR: 2, URL: "https://github.com/o/a/pull/2#r3"},
		"E4": {ID: "E4", Repo: "o/b", PR: 9, URL: "https://github.com/o/b/pull/9#r4"},
		"E5": {ID: "E5", Repo: "p/c", PR: 3, URL: "https://github.com/p/c/pull/3#r5"},
		"E6": {ID: "E6", Repo: "o/b", PR: 10, URL: "https://github.com/o/b/pull/10#r6"},
	}
	// o/a has a repo rule "existing"; nothing is in force for o/b.
	force := &inForce{
		ids:   map[string]map[string]bool{"repo:o/a": {"existing": true}, "org:o": {"existing": true}},
		layer: map[string][]rules.Rule{},
	}
	base := proposeArgs{ID: "ctx-first", Scope: "repo", Repo: "o/a", Severity: "should_fix", Rule: "Pass ctx first.", Evidence: []string{"E1", "E2"}}
	c, err := checkCandidate(base, byID, force, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Origin) != 2 || c.Origin[0] != "https://github.com/o/a/pull/1#r1" {
		t.Errorf("origins = %v", c.Origin)
	}
	org := base
	org.Scope, org.Repo, org.Evidence = "org", "", []string{"E1", "E4"}
	if c, err := checkCandidate(org, byID, force, nil); err != nil || c.Owner != "o" || dest(c) != "org:o" {
		t.Errorf("an org rule with evidence from two of o's repos: %+v, %v", c, err)
	}
	// An id in force for o/a doesn't block the same id for o/b.
	other := base
	other.ID, other.Repo, other.Evidence = "existing", "o/b", []string{"E4", "E6"}
	if _, err := checkCandidate(other, byID, force, nil); err != nil {
		t.Errorf("an id in force elsewhere: %v", err)
	}

	for name, mod := range map[string]func(a *proposeArgs){
		"one pull request":      func(a *proposeArgs) { a.Evidence = []string{"E2", "E3"} },
		"unknown evidence":      func(a *proposeArgs) { a.Evidence = []string{"E1", "E99"} },
		"other repo's":          func(a *proposeArgs) { a.Evidence = []string{"E1", "E4"} },
		"org from one repo":     func(a *proposeArgs) { a.Scope, a.Repo = "org", "" },
		"org across owners":     func(a *proposeArgs) { a.Scope, a.Repo, a.Evidence = "org", "", []string{"E1", "E5"} },
		"org clashes in a repo": func(a *proposeArgs) { a.Scope, a.Repo, a.ID, a.Evidence = "org", "", "existing", []string{"E1", "E4"} },
		"bad scope":             func(a *proposeArgs) { a.Scope = "global" },
		"bad id":                func(a *proposeArgs) { a.ID = "Ctx First" },
		"bad severity":          func(a *proposeArgs) { a.Severity = "blocker" },
		"already in force":      func(a *proposeArgs) { a.ID = "existing" },
		"bad paths":             func(a *proposeArgs) { a.Paths = []string{""} },
		"rule text missing":     func(a *proposeArgs) { a.Rule = " " },
	} {
		a := base
		mod(&a)
		if _, err := checkCandidate(a, byID, force, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := checkCandidate(base, byID, force, []Candidate{c}); err == nil {
		t.Error("the same id twice for one destination: accepted")
	}
}

// A candidate is checked with the rules its destination already holds and
// the ones accepted before it, against the layer's size limit.
func TestCheckCandidateLayerLimit(t *testing.T) {
	byID := map[string]Evidence{
		"E1": {ID: "E1", Repo: "o/a", PR: 1, URL: "https://x/1"},
		"E2": {ID: "E2", Repo: "o/a", PR: 2, URL: "https://x/2"},
	}
	big := strings.Repeat("x", 3900)
	var accepted []Candidate
	var err error
	for i := 0; i < 20 && err == nil; i++ {
		var c Candidate
		c, err = checkCandidate(proposeArgs{ID: fmt.Sprintf("rule-%d", i), Scope: "repo", Repo: "o/a", Severity: "nit", Rule: big, Evidence: []string{"E1", "E2"}}, byID, nil, accepted)
		if err == nil {
			accepted = append(accepted, c)
		}
	}
	if err == nil || !strings.Contains(err.Error(), "would not load") || len(accepted) < 10 || len(accepted) > 13 {
		t.Errorf("accepted %d before %v", len(accepted), err)
	}
}

func TestLoadInForce(t *testing.T) {
	f := harvestFetcher{
		"o/.github:surveyor.yaml":   "rules: [{id: org-rule, rule: x}]",
		"o/a:.github/surveyor.yaml": "rules: [{id: a-rule, rule: y}]",
	}
	in, warnings, err := loadInForce(context.Background(), f, []string{"o/a", "o/b"})
	if err != nil || len(warnings) != 0 {
		t.Fatal(err, warnings)
	}
	if !in.ids["repo:o/a"]["a-rule"] || in.ids["repo:o/b"]["a-rule"] || !in.ids["repo:o/b"]["org-rule"] || !in.ids["org:o"]["a-rule"] {
		t.Errorf("ids = %v", in.ids)
	}
	if len(in.layer["org:o"]) != 1 || len(in.layer["repo:o/a"]) != 1 || len(in.list) != 2 {
		t.Errorf("layers = %v, list = %v", in.layer, in.list)
	}
}

type harvestFetcher map[string]string

func (m harvestFetcher) FileAt(_ context.Context, repo, _, name string) ([]byte, error) {
	if s, ok := m[repo+":"+name]; ok {
		return []byte(s), nil
	}
	return nil, nil
}

// The YAML parses as the rules package will read it when it lands, and
// both files carry the run's id.
func TestRenderCandidates(t *testing.T) {
	byID := map[string]Evidence{"E1": {ID: "E1", Repo: "o/a", PR: 1, URL: "https://x/1", File: "a.go", Summary: "s1"}, "E2": {ID: "E2", Repo: "o/a", PR: 2, URL: "https://x/2", File: "b.go", Summary: "s2"}}
	c, err := checkCandidate(proposeArgs{ID: "ctx-first", Scope: "repo", Repo: "o/a", Severity: "nit", Rule: "Pass ctx first.", Why: "cancellation", Evidence: []string{"E1", "E2"}}, byID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	y, md := renderCandidates("RUN1", []Candidate{c}, byID, true)
	cfg, err := rules.Parse(y, "repo")
	if err != nil || len(cfg.Rules) != 1 || cfg.Rules[0].ID != "ctx-first" || len(cfg.Rules[0].Origin) != 2 {
		t.Errorf("YAML doesn't round-trip: %v\n%s", err, y)
	}
	if strings.Contains(string(y), "overridable") || strings.Contains(string(y), "bad:") {
		t.Errorf("empty fields should be left out:\n%s", y)
	}
	for _, out := range []string{string(y), string(md)} {
		if !strings.Contains(out, "run RUN1") || !strings.Contains(out, "INCOMPLETE") {
			t.Errorf("output lacks the run id or the incomplete note:\n%s", out)
		}
	}
	if !strings.Contains(string(y), "# o/a: .github/surveyor.yaml") || !strings.Contains(string(md), "[o/a#1 `a.go`](https://x/1): s1") {
		t.Errorf("output:\n%s\n%s", y, md)
	}
}

// Output is private: the files quote review threads.
func TestWritePairPrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "out")
	if err := writePair(dir, map[string][]byte{"a": []byte("1"), "b": []byte("2")}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, filepath.Join(dir, "a"), filepath.Join(dir, "b")} {
		st, err := os.Stat(p)
		if err != nil || st.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: %v, %v", p, st.Mode(), err)
		}
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(m) != 0 {
		t.Errorf("temporary files left: %v", m)
	}
}

// mergedSince stops paging once pull requests were last updated before
// the cut-off, and keeps only merged ones.
func TestMergedSince(t *testing.T) {
	pages := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		_, _ = io.WriteString(w, `[{"number":3,"merged_at":"2026-11-20T00:00:00Z","updated_at":"2026-11-21T00:00:00Z"},
			{"number":2,"merged_at":null,"updated_at":"2026-11-15T00:00:00Z"},
			{"number":1,"merged_at":"2026-10-01T00:00:00Z","updated_at":"2026-10-02T00:00:00Z"}]`)
	}))
	defer srv.Close()
	g := &ghClient{base: srv.URL}
	from, _ := timeParse("2026-11-01")
	got, err := g.mergedSince(context.Background(), "o/r", from)
	if err != nil || len(got) != 1 || got[0] != 3 || pages != 1 {
		t.Errorf("merged = %v, %v after %d pages", got, err, pages)
	}
}

func timeParse(s string) (time.Time, error) { return time.Parse("2006-01-02", s) }

// A disabled organisation rule is gone from the merged rules but still in
// the file, so its id is taken; and an org candidate and a repo candidate
// of the same owner can't share an id.
func TestInForceRawLayersAndOverlaps(t *testing.T) {
	f := harvestFetcher{
		"o/.github:surveyor.yaml":   "rules: [{id: soft, rule: x, overridable: true}]",
		"o/a:.github/surveyor.yaml": "disable_rules: [soft]",
		"o/b:.github/surveyor.yaml": "disable_rules: [soft]",
	}
	in, _, err := loadInForce(context.Background(), f, []string{"o/a", "o/b"})
	if err != nil {
		t.Fatal(err)
	}
	if !in.ids["org:o"]["soft"] || !in.ids["repo:o/a"]["soft"] || len(in.layer["org:o"]) != 1 {
		t.Errorf("a disabled org rule should still count: ids %v, layer %v", in.ids, in.layer)
	}
	byID := map[string]Evidence{
		"E1": {ID: "E1", Repo: "o/a", PR: 1, URL: "https://x/1"},
		"E2": {ID: "E2", Repo: "o/a", PR: 2, URL: "https://x/2"},
		"E3": {ID: "E3", Repo: "o/b", PR: 3, URL: "https://x/3"},
		"E4": {ID: "E4", Repo: "p/c", PR: 4, URL: "https://x/4"},
		"E5": {ID: "E5", Repo: "p/c", PR: 5, URL: "https://x/5"},
	}
	org := proposeArgs{ID: "ctx-first", Scope: "org", Severity: "nit", Rule: "x", Evidence: []string{"E1", "E3"}}
	repo := proposeArgs{ID: "ctx-first", Scope: "repo", Repo: "o/a", Severity: "nit", Rule: "x", Evidence: []string{"E1", "E2"}}
	unrelated := proposeArgs{ID: "ctx-first", Scope: "repo", Repo: "p/c", Severity: "nit", Rule: "x", Evidence: []string{"E4", "E5"}}
	oc, err := checkCandidate(org, byID, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := checkCandidate(repo, byID, in, []Candidate{oc}); err == nil {
		t.Error("a repo rule sharing an id with its organisation's new rule: accepted")
	}
	rc, err := checkCandidate(repo, byID, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := checkCandidate(org, byID, in, []Candidate{rc}); err == nil {
		t.Error("an org rule sharing an id with a new rule of one of its repos: accepted")
	}
	if _, err := checkCandidate(unrelated, byID, in, []Candidate{oc, rc}); err != nil {
		t.Errorf("the same id for an unrelated repository: %v", err)
	}
}

type unreadableFetcher struct{ harvestFetcher }

func (unreadableFetcher) Readable(_ context.Context, repo string) (bool, error) {
	return repo != "o/hidden", nil
}

// A repository whose file is missing because the token can't see it is a
// warning, not an empty layer.
func TestLoadInForceUnreadableRepo(t *testing.T) {
	_, warnings, err := loadInForce(context.Background(), unreadableFetcher{harvestFetcher{}}, []string{"o/hidden", "o/visible"})
	if err != nil || len(warnings) != 1 || !strings.Contains(warnings[0], "o/hidden does not exist or this token can't read it") {
		t.Errorf("warnings = %v, %v", warnings, err)
	}
}

// With candidates for several destinations, candidates.yaml is one YAML
// document per destination, each loading as the rules package reads it.
func TestRenderCandidatesSeveralDestinations(t *testing.T) {
	byID := map[string]Evidence{
		"E1": {ID: "E1", Repo: "o/a", PR: 1, URL: "https://x/1"},
		"E2": {ID: "E2", Repo: "o/a", PR: 2, URL: "https://x/2"},
		"E3": {ID: "E3", Repo: "o/b", PR: 3, URL: "https://x/3"},
	}
	repo, err := checkCandidate(proposeArgs{ID: "repo-rule", Scope: "repo", Repo: "o/a", Rule: "x", Evidence: []string{"E1", "E2"}}, byID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	org, err := checkCandidate(proposeArgs{ID: "org-rule", Scope: "org", Rule: "y", Evidence: []string{"E1", "E3"}}, byID, nil, []Candidate{repo})
	if err != nil {
		t.Fatal(err)
	}
	y, _ := renderCandidates("RUN", []Candidate{repo, org}, byID, false)
	// The header comment of each document names its destination; read
	// it from the text, since yaml.v3 may attach it to any node.
	got := map[string]string{}
	docs := strings.Split(string(y), "\n---\n")
	for _, doc := range docs[1:] { // docs[0] is the run's header
		var v any
		if err := yaml.Unmarshal([]byte(doc), &v); err != nil {
			t.Fatalf("not valid YAML: %v\n%s", err, doc)
		}
		header, _, _ := strings.Cut(doc, "\n")
		layer := "repo"
		if strings.Contains(header, "(organisation rules)") {
			layer = "org"
		}
		c, err := rules.Parse([]byte(doc), layer)
		if err != nil || len(c.Rules) != 1 {
			t.Fatalf("document doesn't load (%v):\n%s", err, doc)
		}
		got[c.Rules[0].ID] = layer
	}
	if want := map[string]string{"repo-rule": "repo", "org-rule": "org"}; !maps.Equal(got, want) {
		t.Errorf("rule layers = %v, want %v\n%s", got, want, y)
	}
}

// Small inputs a model or a flag can get wrong.
func TestHarvestEdgeInputs(t *testing.T) {
	if got := clip("ab“cd", 3); got != "ab…" {
		t.Errorf("clip split a character: %q", got)
	}
	byID := map[string]Evidence{
		"E1": {ID: "E1", Repo: "o/a", PR: 1, URL: "https://x/1"},
		"E2": {ID: "E2", Repo: "o/a", PR: 2, URL: "https://x/2"},
	}
	c, err := checkCandidate(proposeArgs{ID: "dup", Scope: "repo", Repo: "o/a", Severity: " ", Rule: "x", Evidence: []string{"E1", "E1", "E2"}}, byID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Evidence) != 2 || len(c.Origin) != 2 {
		t.Errorf("evidence cited twice should be listed once: %v %v", c.Evidence, c.Origin)
	}
	if c.Severity != rules.ShouldFix {
		t.Errorf("an empty severity should default to should_fix, got %q", c.Severity)
	}
	if _, err := checkCandidate(proposeArgs{ID: "one", Scope: "repo", Repo: "o/a", Rule: "x", Evidence: []string{"E1", "E1"}}, byID, nil, nil); err == nil {
		t.Error("one item cited twice is still one pull request")
	}
}

// Each run is its own directory, published whole, never replacing an
// earlier run's; an incomplete one says so in its name.
func TestPublishRun(t *testing.T) {
	out := filepath.Join(t.TempDir(), "c")
	files := func(id string) map[string][]byte {
		return map[string][]byte{"candidates.yaml": []byte("# " + id), "candidates.md": []byte(id)}
	}
	d1, id1, err := publishRun(out, false, files)
	if err != nil {
		t.Fatal(err)
	}
	d2, id2, err := publishRun(out, true, files)
	if err != nil {
		t.Fatal(err)
	}
	if id1 == id2 || d1 == d2 || !strings.HasSuffix(d2, "-incomplete") || strings.HasSuffix(d1, "-incomplete") {
		t.Errorf("runs %s (%s) and %s (%s)", d1, id1, d2, id2)
	}
	for _, d := range []string{d1, d2} {
		st, err := os.Stat(d)
		if err != nil || st.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: %v, %v", d, st, err)
		}
		if b, err := os.ReadFile(filepath.Join(d, "candidates.md")); err != nil || !strings.HasPrefix(filepath.Base(d), "run-"+string(b)) {
			t.Errorf("%s holds run %q, %v", d, b, err)
		}
	}
	if m, _ := filepath.Glob(filepath.Join(out, ".run-*")); len(m) != 0 {
		t.Errorf("temporary directories left: %v", m)
	}
}

// Output goes only to a directory others can't change.
func TestPrivateDir(t *testing.T) {
	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o777); err != nil { // past the umask
		t.Fatal(err)
	}
	if _, _, err := publishRun(shared, false, func(string) map[string][]byte { return nil }); err == nil {
		t.Error("a world-writable output directory was accepted")
	}
	if err := checkPrivate(filepath.Join(t.TempDir(), "new", "dir")); err != nil {
		t.Errorf("a new private directory: %v", err)
	}
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(t.TempDir(), "target"), filepath.Join(dir, "f")); err != nil {
		t.Fatal(err)
	}
	root, err := openPrivate(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := createFile(root, "f", []byte("x")); err == nil {
		t.Error("createFile followed a symlink")
	}

	// Once open, the output stays where it was checked, even if the
	// path is moved and replaced by a link elsewhere.
	parent := t.TempDir()
	out := filepath.Join(parent, "out")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(parent, "moved")
	elsewhere := t.TempDir()
	got, _, err := publishRun(out, false, func(string) map[string][]byte {
		if err := os.Rename(out, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, out); err != nil {
			t.Fatal(err)
		}
		return map[string][]byte{"a": []byte("x")}
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(moved, filepath.Base(got), "a")); err != nil {
		t.Errorf("the run left the checked directory: %v", err)
	}
	if ents, _ := os.ReadDir(elsewhere); len(ents) != 0 {
		t.Errorf("the run wrote through the swapped path: %v", ents)
	}
}
