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
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/go-steer/surveyor/internal/service"
)

// appConfig is one GitHub App that serve receives webhooks for: one
// private App per organisation (docs/surveyor-app.md, "More than one
// organisation"). The file passed to --apps lists them under `apps:`.
type appConfig struct {
	// Name identifies the App in its webhook path (/webhook/<name>), logs
	// and records. Empty only for the single App the flags describe.
	Name string `yaml:"name"`
	// Owner is the organisation (or user) the App belongs to; serve
	// refuses deliveries and reviews for repositories of anyone else.
	Owner         string `yaml:"owner"`
	AppID         string `yaml:"app_id"`
	Slug          string `yaml:"slug"`
	KeySecret     string `yaml:"key_secret"`
	WebhookSecret string `yaml:"webhook_secret"`
	// Mode is shadow (the default) or enforce.
	Mode         string   `yaml:"mode"`
	ApproveRepos []string `yaml:"approve_repos"`
	Authors      []string `yaml:"authors"`
	// LegacyPath also serves the App on POST /webhook, so an App set up
	// before --apps keeps its webhook URL.
	LegacyPath bool `yaml:"legacy_path"`
}

var appName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// parseApps reads and checks an Apps file.
func parseApps(data []byte) ([]appConfig, error) {
	var f struct {
		Apps []appConfig `yaml:"apps"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("apps file: %w", err)
	}
	if len(f.Apps) == 0 {
		return nil, errors.New("apps file: no apps")
	}
	names, owners, ids := map[string]bool{}, map[string]bool{}, map[string]bool{}
	legacy := 0
	for i := range f.Apps {
		a := &f.Apps[i]
		if !appName.MatchString(a.Name) {
			return nil, fmt.Errorf("apps file: app %d: name %q: want lower-case letters, digits and hyphens", i+1, a.Name)
		}
		if a.Owner == "" {
			return nil, fmt.Errorf("apps file: %s: owner is required", a.Name)
		}
		// The flags default the slug; here a missing one would quietly
		// turn off incremental re-reviews, so it is required.
		if a.Slug == "" {
			return nil, fmt.Errorf("apps file: %s: slug is required (the App's bot login without [bot])", a.Name)
		}
		if err := a.check(); err != nil {
			return nil, fmt.Errorf("apps file: %s: %w", a.Name, err)
		}
		for _, d := range []struct {
			seen map[string]bool
			key  string
			what string
		}{{names, a.Name, "name"}, {owners, strings.ToLower(a.Owner), "owner"}, {ids, a.AppID, "app_id"}} {
			if d.seen[d.key] {
				return nil, fmt.Errorf("apps file: %s: %s %q is used twice", a.Name, d.what, d.key)
			}
			d.seen[d.key] = true
		}
		if a.LegacyPath {
			legacy++
		}
	}
	if legacy > 1 {
		return nil, errors.New("apps file: legacy_path is set on more than one app")
	}
	return f.Apps, nil
}

// check fills in defaults and checks one App's settings, whether from the
// Apps file or the flags.
func (a *appConfig) check() error {
	if a.AppID == "" || a.KeySecret == "" || a.WebhookSecret == "" {
		return errors.New("app_id, key_secret and webhook_secret are required")
	}
	n, err := strconv.ParseInt(a.AppID, 10, 64)
	if err != nil || n <= 0 {
		return fmt.Errorf("app_id %q is not a number", a.AppID)
	}
	// Canonical, as GitHub writes it in the target-ID header: "042" or
	// "+42" would refuse every delivery and escape the duplicate check.
	a.AppID = strconv.FormatInt(n, 10)
	if a.Mode == "" {
		a.Mode = service.ModeShadow
	}
	if a.Mode != service.ModeShadow && a.Mode != service.ModeEnforce {
		return fmt.Errorf("mode %q: want %s or %s", a.Mode, service.ModeShadow, service.ModeEnforce)
	}
	if a.Mode == service.ModeEnforce && a.Slug == "" {
		return errors.New("enforce mode needs the App's slug to find surveyor's threads")
	}
	for i, r := range a.ApproveRepos {
		r = strings.ToLower(strings.TrimSpace(r))
		owner, name, ok := strings.Cut(r, "/")
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			return fmt.Errorf("approve repository %q is not owner/name", r)
		}
		if a.Owner != "" && !strings.EqualFold(owner, a.Owner) {
			return fmt.Errorf("approve repository %q is outside %s", r, a.Owner)
		}
		a.ApproveRepos[i] = r
	}
	if len(a.ApproveRepos) > 0 && a.Mode != service.ModeEnforce {
		return errors.New("approving needs enforce mode: approval follows the enforce-mode check")
	}
	var authors []string
	for _, l := range a.Authors {
		if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
			authors = append(authors, l)
		}
	}
	a.Authors = authors
	return nil
}

// label names the App in errors.
func (a appConfig) label() string {
	if a.Name == "" {
		return "app " + a.AppID
	}
	return a.Name
}

// splitList splits a comma-separated flag value.
func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// set returns the list as a set, for the reviewer.
func set(list []string) map[string]bool {
	m := map[string]bool{}
	for _, v := range list {
		m[v] = true
	}
	return m
}
