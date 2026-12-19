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
	"reflect"
	"strings"
	"testing"
)

const twoApps = `apps:
  - name: go-steer
    owner: go-steer
    app_id: 5971919
    slug: go-steer-surveyor
    key_secret: projects/p/secrets/surveyor-app-key
    webhook_secret: projects/p/secrets/surveyor-webhook-secret
    mode: enforce
    approve_repos: [go-steer/surveyor, Go-Steer/Core-Agent]
    legacy_path: true
  - name: gke-demos
    owner: gke-demos
    app_id: "+042"
    slug: gke-demos-surveyor
    key_secret: projects/p/secrets/surveyor-gke-demos-app-key
    webhook_secret: projects/p/secrets/surveyor-gke-demos-webhook-secret
    authors: [" Alice ", ""]
`

func TestParseApps(t *testing.T) {
	apps, err := parseApps([]byte(twoApps))
	if err != nil {
		t.Fatal(err)
	}
	want := []appConfig{
		{Name: "go-steer", Owner: "go-steer", AppID: "5971919", Slug: "go-steer-surveyor",
			KeySecret: "projects/p/secrets/surveyor-app-key", WebhookSecret: "projects/p/secrets/surveyor-webhook-secret",
			Mode: "enforce", ApproveRepos: []string{"go-steer/surveyor", "go-steer/core-agent"}, LegacyPath: true},
		{Name: "gke-demos", Owner: "gke-demos", AppID: "42", Slug: "gke-demos-surveyor",
			KeySecret: "projects/p/secrets/surveyor-gke-demos-app-key", WebhookSecret: "projects/p/secrets/surveyor-gke-demos-webhook-secret",
			Mode: "shadow", Authors: []string{"alice"}},
	}
	if !reflect.DeepEqual(apps, want) {
		t.Errorf("parseApps =\n%+v\nwant\n%+v", apps, want)
	}
}

func TestParseAppsRejects(t *testing.T) {
	one := func(extra string) string {
		return "apps:\n  - name: a\n    owner: o\n    app_id: 1\n    slug: s\n    key_secret: k\n    webhook_secret: w\n" + extra
	}
	second := "  - name: b\n    owner: p\n    app_id: 2\n    slug: s\n    key_secret: k\n    webhook_secret: w\n"
	for _, c := range []struct{ name, file, want string }{
		{"empty", "", "no apps"},
		{"unknown field", one("    colour: red\n"), "colour"},
		{"bad name", strings.Replace(one(""), "name: a", "name: A_b", 1), "name"},
		{"no owner", strings.Replace(one(""), "owner: o", "owner: ''", 1), "owner is required"},
		{"no secret", strings.Replace(one(""), "key_secret: k", "key_secret: ''", 1), "required"},
		{"bad app_id", strings.Replace(one(""), "app_id: 1", "app_id: x", 1), "not a number"},
		{"bad mode", one("    mode: loud\n"), "mode"},
		{"enforce without slug", strings.Replace(one("    mode: enforce\n"), "slug: s", "slug: ''", 1), "slug"},
		{"approve outside owner", one("    mode: enforce\n    approve_repos: [p/r]\n"), "outside o"},
		{"approve without enforce", one("    approve_repos: [o/r]\n"), "enforce"},
		{"approve not owner/name", one("    mode: enforce\n    approve_repos: [o/r/x]\n"), "not owner/name"},
		{"same name", one("") + strings.Replace(second, "name: b", "name: a", 1), "name \"a\" is used twice"},
		{"same owner", one("") + strings.Replace(second, "owner: p", "owner: O", 1), "owner \"o\" is used twice"},
		{"same app_id", one("") + strings.Replace(second, "app_id: 2", "app_id: 1", 1), "app_id \"1\" is used twice"},
		{"same app_id written differently", one("") + strings.Replace(second, "app_id: 2", "app_id: \"01\"", 1), "app_id \"1\" is used twice"},
		{"no slug", strings.Replace(one(""), "slug: s", "slug: ''", 1), "slug is required"},
		{"two legacy paths", one("    legacy_path: true\n") + second + "    legacy_path: true\n", "more than one"},
	} {
		if _, err := parseApps([]byte(c.file)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error containing %q", c.name, err, c.want)
		}
	}
}

// TestServeAppsRejectsStraySettings: with --apps, a single-App flag or
// environment variable would be silently ignored, so serve refuses it
// before reading any secret.
func TestServeAppsRejectsStraySettings(t *testing.T) {
	file := filepath.Join(t.TempDir(), "apps.yaml")
	if err := os.WriteFile(file, []byte(twoApps), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, env := range []string{"SURVEYOR_APP_ID", "SURVEYOR_APP_KEY_SECRET", "SURVEYOR_WEBHOOK_SECRET", "SURVEYOR_APP_SLUG", "SURVEYOR_MODE", "SURVEYOR_APPROVE_REPOS", "SURVEYOR_AUTHORS", "SURVEYOR_APPS"} {
		t.Setenv(env, "")
	}
	var out bytes.Buffer
	if code := serve(context.Background(), []string{"--apps", file, "--mode", "enforce"}, &out); code == 0 || !strings.Contains(out.String(), "remove --mode") {
		t.Errorf("--apps with --mode: exit %d, %q", code, out.String())
	}
	out.Reset()
	t.Setenv("SURVEYOR_APPROVE_REPOS", "go-steer/surveyor")
	if code := serve(context.Background(), []string{"--apps", file}, &out); code == 0 || !strings.Contains(out.String(), "remove SURVEYOR_APPROVE_REPOS") {
		t.Errorf("--apps with SURVEYOR_APPROVE_REPOS: exit %d, %q", code, out.String())
	}
}

// TestFlagAppCheck: the App the flags describe may run without a slug in
// shadow mode (the flag defaults it), but not in enforce mode.
func TestFlagAppCheck(t *testing.T) {
	a := appConfig{AppID: "7", KeySecret: "k", WebhookSecret: "w", LegacyPath: true}
	if err := a.check(); err != nil || a.Mode != "shadow" {
		t.Errorf("shadow without a slug: %v, mode %q", err, a.Mode)
	}
	a.Mode = "enforce"
	if err := a.check(); err == nil || !strings.Contains(err.Error(), "slug") {
		t.Errorf("enforce without a slug: %v, want an error", err)
	}
}
