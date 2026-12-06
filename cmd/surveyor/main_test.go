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
