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
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/go-steer/surveyor/internal/route"
)

// verifySignature checks GitHub's X-Hub-Signature-256 header against the
// body: an HMAC-SHA256 of the raw body under the webhook secret.
func verifySignature(secret, body []byte, header string) bool {
	sig, ok := strings.CutPrefix(header, "sha256=")
	if !ok || len(secret) == 0 {
		return false
	}
	got, err := hex.DecodeString(sig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

// Job is one review to run: a pull request at one head commit.
type Job struct {
	// App is the name of the App the job came through (HookApp.Name);
	// empty with a single unnamed App.
	App            string
	InstallationID int64
	Repo           string // owner/name
	Number         int
	HeadSHA        string
	Author         string
	// UpdatedAt is the pull request's updated_at in the delivery, which
	// orders deliveries however late they arrive. Zero for a check re-run.
	UpdatedAt time.Time
	// Kind is "" to review incrementally when an earlier review allows,
	// KindFull to review the whole change (a check re-run, the deep
	// label), or KindFinal (the reconciler, for a quiet pull request).
	Kind string
	// Settle waits Server.Settle before starting, so a burst of pushes
	// gets one review: set for pushes, not for explicit requests.
	Settle bool
}

// Key identifies the pull request; a newer job for the same key replaces
// an older one.
func (j Job) Key() string { return fmt.Sprintf("%s#%d", j.Repo, j.Number) }

// deliveryRepo is the repository (owner/name) a delivery is about, or ""
// when it names none.
func deliveryRepo(body []byte) string {
	var p struct {
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
	}
	if json.Unmarshal(body, &p) != nil {
		return ""
	}
	return p.Repository.FullName
}

// ownedBy reports whether repo (owner/name) belongs to owner, ignoring
// case as GitHub does.
func ownedBy(repo, owner string) bool {
	o, _, ok := strings.Cut(repo, "/")
	return ok && strings.EqualFold(o, owner)
}

type prEvent struct {
	Action string `json:"action"`
	// Label is the label added or removed, for labeled and unlabeled.
	Label struct {
		Name string `json:"name"`
	} `json:"label"`
	PullRequest struct {
		Number    int       `json:"number"`
		Draft     bool      `json:"draft"`
		State     string    `json:"state"`
		UpdatedAt time.Time `json:"updated_at"`
		Head      struct {
			SHA string `json:"sha"`
		} `json:"head"`
		User struct {
			Login string `json:"login"`
		} `json:"user"`
	} `json:"pull_request"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
}

type checkRunEvent struct {
	Action   string `json:"action"`
	CheckRun struct {
		Name         string `json:"name"`
		HeadSHA      string `json:"head_sha"`
		ExternalID   string `json:"external_id"`
		PullRequests []struct {
			Number int `json:"number"`
		} `json:"pull_requests"`
	} `json:"check_run"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
}

// reviewActions are the pull_request actions that mean "there is a head to
// review".
var reviewActions = map[string]bool{"opened": true, "synchronize": true, "reopened": true, "ready_for_review": true}

// settleActions are pushes, which often come in bursts; marking a pull
// request ready for review is a request, and starts at once.
var settleActions = map[string]bool{"opened": true, "synchronize": true, "reopened": true}

// reviewLabels re-review the head when added: they change the lane.
var reviewLabels = map[string]bool{route.DeepLabel: true}

// parseEvent turns a webhook delivery into a job, or nil when the event
// asks for no review. Malformed payloads are errors.
func parseEvent(event string, body []byte) (*Job, error) {
	switch event {
	case "pull_request":
		var e prEvent
		if err := json.Unmarshal(body, &e); err != nil {
			return nil, fmt.Errorf("pull_request payload: %w", err)
		}
		relabel := e.Action == "labeled" && reviewLabels[strings.ToLower(e.Label.Name)]
		if (!reviewActions[e.Action] && !relabel) || e.PullRequest.Draft || e.PullRequest.State == "closed" {
			return nil, nil
		}
		j := &Job{InstallationID: e.Installation.ID, Repo: e.Repository.FullName, Number: e.PullRequest.Number,
			HeadSHA: e.PullRequest.Head.SHA, Author: e.PullRequest.User.Login, UpdatedAt: e.PullRequest.UpdatedAt}
		switch {
		case relabel:
			j.Kind = KindFull // asking for a deep review asks for the whole change
		case settleActions[e.Action]:
			j.Settle = true
		}
		return j, nil
	case "check_run":
		var e checkRunEvent
		if err := json.Unmarshal(body, &e); err != nil {
			return nil, fmt.Errorf("check_run payload: %w", err)
		}
		if e.Action != "rerequested" || e.CheckRun.Name != CheckName {
			return nil, nil
		}
		// startCheck stored the pull request's number in external_id, so
		// it wins: a commit can belong to several pull requests, and a
		// fork's check run lists none. pull_requests is the fallback for
		// checks made before external_id was set.
		number, _ := strconv.Atoi(e.CheckRun.ExternalID)
		if number <= 0 && len(e.CheckRun.PullRequests) > 0 {
			number = e.CheckRun.PullRequests[0].Number
		}
		if number <= 0 {
			return nil, nil
		}
		// Re-running the check asks for a fresh look at the whole change.
		return &Job{InstallationID: e.Installation.ID, Repo: e.Repository.FullName,
			Number: number, HeadSHA: e.CheckRun.HeadSHA, Kind: KindFull}, nil
	}
	return nil, nil
}
