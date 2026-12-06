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
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A bad --lane is a usage error, reported before anything is fetched.
func TestRunRejectsUnknownLane(t *testing.T) {
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"review", "--repo", "o/r", "--pr", "1", "--lane", "fast"}, &out, &errb)
	if code != 2 {
		t.Fatalf("exit %d, want 2 (stderr %q)", code, errb.String())
	}
	if !strings.Contains(errb.String(), `--lane "fast"`) {
		t.Errorf("stderr %q does not name the bad lane", errb.String())
	}
}

// --route-config is checked before anything is fetched: it needs --lane
// auto, and a file that doesn't parse is an error, not silently skipped.
func TestRunRouteConfig(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(bad, []byte("routing: ["), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"--lane", "deep", "--route-config", bad}, 2, "--route-config needs --lane auto"},
		{[]string{"--lane", "auto", "--route-config", bad}, 1, "--route-config"},
		{[]string{"--lane", "auto", "--route-config", bad + ".missing"}, 1, "no such file"},
	} {
		var out, errb bytes.Buffer
		args := append([]string{"review", "--repo", "o/r", "--pr", "1"}, tc.args...)
		if code := run(context.Background(), args, &out, &errb); code != tc.code || !strings.Contains(errb.String(), tc.want) {
			t.Errorf("%v: exit %d, stderr %q; want exit %d mentioning %q", tc.args, code, errb.String(), tc.code, tc.want)
		}
	}
}

type mapFetcher map[string]string

func (m mapFetcher) FileAt(_ context.Context, repo, ref, name string) ([]byte, error) {
	if s, ok := m[repo+":"+name]; ok && ref == "" {
		return []byte(s), nil
	}
	return nil, nil
}

// --rules-config and --org-rules stand in for the default branch's files;
// documents they name still come from the repository.
func TestLoadRulesOverlay(t *testing.T) {
	dir := t.TempDir()
	repoFile, orgFile := filepath.Join(dir, "surveyor.yaml"), filepath.Join(dir, "org.yaml")
	if err := os.WriteFile(repoFile, []byte("rules: [{id: local-try, rule: x}]\nplaybook: docs/review.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orgFile, []byte("rules: [{id: org-try, rule: y}]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := mapFetcher{
		"o/r:.github/surveyor.yaml": "rules: [{id: landed, rule: z}]",
		"o/.github:surveyor.yaml":   "rules: [{id: org-landed, rule: w}]",
		"o/r:docs/review.md":        "playbook text",
	}
	s, err := loadRules(context.Background(), f, "o/r", repoFile, orgFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Rules) != 2 || s.Rules[0].ID != "org-try" || s.Rules[1].ID != "local-try" || s.Playbook == nil {
		t.Errorf("overlaid set = %+v", s)
	}
	s, err = loadRules(context.Background(), f, "o/r", "", "")
	if err != nil || len(s.Rules) != 2 || s.Rules[0].ID != "org-landed" || s.Rules[1].ID != "landed" {
		t.Errorf("without overlays: %+v, %v", s, err)
	}
	if _, err := loadRules(context.Background(), f, "o/r", filepath.Join(dir, "missing.yaml"), ""); err == nil {
		t.Error("a missing --rules-config file should be an error")
	}
}
