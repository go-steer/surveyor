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
	"encoding/json"
	"fmt"
	"time"
)

// Activity is a slim record of what happened to review comments on a pull
// request: reviews submitted (surveyor's, CodeRabbit's, people's), inline
// comments and replies, and threads resolved or unresolved. Shadow mode
// keeps these to measure which findings led to anything.
type Activity struct {
	Event     string    `json:"event"`
	Action    string    `json:"action"`
	Repo      string    `json:"repo"`
	Number    int       `json:"number"`
	Actor     string    `json:"actor"`
	ActorType string    `json:"actor_type,omitempty"` // User or Bot
	ReviewID  int64     `json:"review_id,omitempty"`
	State     string    `json:"state,omitempty"` // review state
	CommentID int64     `json:"comment_id,omitempty"`
	InReplyTo int64     `json:"in_reply_to,omitempty"`
	ThreadID  string    `json:"thread_id,omitempty"`
	Comments  []int64   `json:"comments,omitempty"` // a thread's comment IDs
	Path      string    `json:"path,omitempty"`
	Line      int       `json:"line,omitempty"`
	CommitID  string    `json:"commit_id,omitempty"`
	Body      string    `json:"body,omitempty"` // truncated
	At        time.Time `json:"at"`
	// App is the name of the App the event came through, when the
	// service serves several.
	App string `json:"app,omitempty"`
	// InstallationID is the App installation the event came through, for
	// acting on it (enforce mode); not recorded.
	InstallationID int64 `json:"-"`
}

const activityBodyMax = 4000

type user struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

type activityPayload struct {
	Action      string `json:"action"`
	PullRequest struct {
		Number int `json:"number"`
	} `json:"pull_request"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Sender       user `json:"sender"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	Review struct {
		ID       int64  `json:"id"`
		State    string `json:"state"`
		Body     string `json:"body"`
		CommitID string `json:"commit_id"`
		User     user   `json:"user"`
	} `json:"review"`
	Comment struct {
		ID        int64  `json:"id"`
		InReplyTo int64  `json:"in_reply_to_id"`
		Path      string `json:"path"`
		Line      int    `json:"line"`
		CommitID  string `json:"commit_id"`
		Body      string `json:"body"`
		User      user   `json:"user"`
	} `json:"comment"`
	Thread struct {
		NodeID   string `json:"node_id"`
		Comments []struct {
			ID   int64  `json:"id"`
			Path string `json:"path"`
		} `json:"comments"`
	} `json:"thread"`
}

// parseActivity returns the activity record for a review, review comment or
// review thread event, or nil for any other event.
func parseActivity(event string, body []byte, now time.Time) (*Activity, error) {
	switch event {
	case "pull_request_review", "pull_request_review_comment", "pull_request_review_thread":
	default:
		return nil, nil
	}
	var p activityPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("%s payload: %w", event, err)
	}
	a := &Activity{Event: event, Action: p.Action, Repo: p.Repository.FullName, Number: p.PullRequest.Number,
		Actor: p.Sender.Login, ActorType: p.Sender.Type, At: now.UTC(), InstallationID: p.Installation.ID}
	switch event {
	case "pull_request_review":
		a.ReviewID, a.State, a.CommitID, a.Body = p.Review.ID, p.Review.State, p.Review.CommitID, clip(p.Review.Body)
		if p.Review.User.Login != "" {
			a.Actor, a.ActorType = p.Review.User.Login, p.Review.User.Type
		}
	case "pull_request_review_comment":
		c := p.Comment
		a.CommentID, a.InReplyTo, a.Path, a.Line, a.CommitID, a.Body = c.ID, c.InReplyTo, c.Path, c.Line, c.CommitID, clip(c.Body)
		if c.User.Login != "" {
			a.Actor, a.ActorType = c.User.Login, c.User.Type
		}
	case "pull_request_review_thread":
		a.ThreadID = p.Thread.NodeID
		for _, c := range p.Thread.Comments {
			a.Comments = append(a.Comments, c.ID)
			if a.Path == "" {
				a.Path = c.Path
			}
		}
	}
	return a, nil
}

func clip(s string) string {
	if len(s) <= activityBodyMax {
		return s
	}
	cut := activityBodyMax
	for cut > 0 && s[cut]&0xC0 == 0x80 { // don't split a UTF-8 sequence
		cut--
	}
	return s[:cut] + "…"
}
