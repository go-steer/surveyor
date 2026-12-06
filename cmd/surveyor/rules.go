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
	"os"
	"strings"

	"github.com/go-steer/surveyor/internal/route"
	"github.com/go-steer/surveyor/internal/rules"
)

// overlay serves local files in place of some default-branch files, to
// try rules before they land.
type overlay struct {
	rules.Fetcher
	files map[string][]byte // "owner/name:path" -> content
}

func (o overlay) FileAt(ctx context.Context, repo, ref, name string) ([]byte, error) {
	if data, ok := o.files[repo+":"+name]; ok && ref == "" {
		return data, nil
	}
	return o.Fetcher.FileAt(ctx, repo, ref, name)
}

// Readable passes the check through, so the CLI warns about an unreadable
// organisation repository as serve does.
func (o overlay) Readable(ctx context.Context, repo string) (bool, error) {
	if rc, ok := o.Fetcher.(rules.RepoChecker); ok {
		return rc.Readable(ctx, repo)
	}
	return true, nil
}

// loadRules reads the review rules as serve does, with rulesConfig and
// orgRules, when set, standing in for the repository's
// .github/surveyor.yaml and the organisation rules file.
func loadRules(ctx context.Context, f rules.Fetcher, repo, rulesConfig, orgRules string) (*rules.Set, error) {
	o := overlay{Fetcher: f, files: map[string][]byte{}}
	owner, _, _ := strings.Cut(repo, "/")
	for key, path := range map[string]string{
		repo + ":" + route.ConfigFile:                     rulesConfig,
		owner + "/" + rules.OrgRepo + ":" + rules.OrgFile: orgRules,
	} {
		if path == "" {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		o.files[key] = data
	}
	return rules.Load(ctx, o, repo)
}
