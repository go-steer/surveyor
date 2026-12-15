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
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
)

// A pull request's review history lives on the pull request itself: each
// surveyor review carries a hidden marker naming its kind and head, and
// the findings and replies are its review body and threads. Nothing else
// has to be stored, and a restart loses nothing.

// Review kinds.
const (
	// KindFull reviews the whole change.
	KindFull = "full"
	// KindIncremental reviews the commits since the last review.
	KindIncremental = "incremental"
	// KindFinal is the one full review of a quiet pull request after
	// incremental ones. It posts no check run, so it never holds up a
	// merge; its blocking findings are threads like any other.
	KindFinal = "final"
)

func marker(kind, head string) string {
	return fmt.Sprintf("<!-- surveyor kind=%s head=%s -->", kind, head)
}

var markerRE = regexp.MustCompile(`<!-- surveyor kind=([a-z]+) head=([0-9a-f]{7,40}) -->`)

// parseMarker reads a review body's marker. A surveyor review without one
// predates markers and was a full review.
func parseMarker(body string) (kind string, ok bool) {
	m := markerRE.FindStringSubmatch(body)
	if m == nil {
		return KindFull, false
	}
	return m[1], true
}

// priorReview is one surveyor review already on the pull request.
type priorReview struct {
	CommitID    string
	Kind        string
	Body        string
	SubmittedAt time.Time
}

// isApp reports whether login is the App's bot: REST spells it
// "<slug>[bot]", GraphQL "<slug>".
func isApp(login, slug string) bool {
	return slug != "" && (login == slug || login == slug+"[bot]")
}

// appReviews lists the App's reviews on a pull request, oldest first.
func (g *gh) appReviews(ctx context.Context, repo string, number int, slug string) ([]priorReview, error) {
	var out []priorReview
	for page := 1; ; page++ {
		var batch []struct {
			User struct {
				Login string `json:"login"`
			} `json:"user"`
			Body        string    `json:"body"`
			CommitID    string    `json:"commit_id"`
			SubmittedAt time.Time `json:"submitted_at"`
		}
		if err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d/reviews?per_page=100&page=%d", repo, number, page), nil, &batch); err != nil {
			return nil, err
		}
		for _, r := range batch {
			if isApp(r.User.Login, slug) && !strings.Contains(r.Body, approvalMarker) {
				kind, _ := parseMarker(r.Body)
				out = append(out, priorReview{CommitID: r.CommitID, Kind: kind, Body: r.Body, SubmittedAt: r.SubmittedAt})
			}
		}
		if len(batch) < 100 {
			break
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].SubmittedAt.Before(out[b].SubmittedAt) })
	return out, nil
}

// thread is a review thread the App started, with its replies.
type thread struct {
	Path     string
	Line     int
	Resolved bool
	Comments []threadComment
}

type threadComment struct {
	Author string
	Body   string
}

const threadsQuery = `query($owner:String!,$name:String!,$number:Int!,$after:String){repository(owner:$owner,name:$name){pullRequest(number:$number){reviewThreads(first:100,after:$after){pageInfo{hasNextPage endCursor} nodes{isResolved path line originalLine comments(first:30){nodes{author{login} body}}}}}}}`

// appThreads lists the review threads the App started on a pull request,
// with every reply.
func (g *gh) appThreads(ctx context.Context, repo string, number int, slug string) ([]thread, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var threads []thread
	var after *string
	for {
		var out struct {
			Data struct {
				Repository struct {
					PullRequest struct {
						ReviewThreads struct {
							PageInfo struct {
								HasNextPage bool   `json:"hasNextPage"`
								EndCursor   string `json:"endCursor"`
							} `json:"pageInfo"`
							Nodes []struct {
								IsResolved   bool   `json:"isResolved"`
								Path         string `json:"path"`
								Line         int    `json:"line"`
								OriginalLine int    `json:"originalLine"`
								Comments     struct {
									Nodes []struct {
										Author struct {
											Login string `json:"login"`
										} `json:"author"`
										Body string `json:"body"`
									} `json:"nodes"`
								} `json:"comments"`
							} `json:"nodes"`
						} `json:"reviewThreads"`
					} `json:"pullRequest"`
				} `json:"repository"`
			} `json:"data"`
			Errors []struct {
				Message string `json:"message"`
			} `json:"errors"`
		}
		err := g.do(ctx, http.MethodPost, "/graphql", map[string]any{
			"query": threadsQuery, "variables": map[string]any{"owner": owner, "name": name, "number": number, "after": after},
		}, &out)
		if err != nil {
			return nil, err
		}
		if len(out.Errors) > 0 {
			return nil, fmt.Errorf("github: review threads: %s", out.Errors[0].Message)
		}
		rt := out.Data.Repository.PullRequest.ReviewThreads
		for _, n := range rt.Nodes {
			cs := n.Comments.Nodes
			if len(cs) == 0 || !isApp(cs[0].Author.Login, slug) {
				continue
			}
			t := thread{Path: n.Path, Line: n.Line, Resolved: n.IsResolved}
			if t.Line == 0 {
				t.Line = n.OriginalLine // outdated: the line no longer exists
			}
			for _, c := range cs {
				t.Comments = append(t.Comments, threadComment{Author: c.Author.Login, Body: c.Body})
			}
			threads = append(threads, t)
		}
		if !rt.PageInfo.HasNextPage || rt.PageInfo.EndCursor == "" {
			return threads, nil
		}
		cur := rt.PageInfo.EndCursor
		after = &cur
	}
}

// maxPriorBytes caps the earlier-review text given to an incremental
// review.
const maxPriorBytes = 40 << 10

// renderPrior turns the App's earlier reviews and threads into the text an
// incremental review reads: each thread with its replies, then the
// findings listed in review bodies (outside the diff, pre-existing, nits),
// each once.
func renderPrior(reviews []priorReview, threads []thread) string {
	var b strings.Builder
	if len(threads) > 0 {
		b.WriteString("Inline findings and their threads:\n")
	}
	for _, t := range threads {
		state := "open"
		if t.Resolved {
			state = "resolved"
		}
		fmt.Fprintf(&b, "\n- %s:%d (%s) %s\n", t.Path, t.Line, state, clipTo(firstLine(t.Comments[0].Body), 400))
		for _, c := range t.Comments[1:] {
			fmt.Fprintf(&b, "  reply from %s: %s\n", c.Author, clipTo(oneLine(c.Body), 800))
		}
	}
	seen := map[string]bool{}
	var listed []string
	for _, r := range reviews {
		for _, l := range strings.Split(r.Body, "\n") {
			if strings.HasPrefix(l, "- `") && !seen[l] {
				seen[l] = true
				listed = append(listed, clipTo(l, 400))
			}
		}
	}
	if len(listed) > 0 {
		b.WriteString("\nFindings listed in earlier review bodies (outside the diff, pre-existing, or nits):\n")
		b.WriteString(strings.Join(listed, "\n"))
		b.WriteString("\n")
	}
	s := b.String()
	if len(s) > maxPriorBytes {
		s = s[:maxPriorBytes] + "\n[truncated]"
	}
	return s
}

// firstLine is a finding comment's headline: its first non-empty line,
// without the bold markers.
func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return strings.ReplaceAll(l, "**", "")
		}
	}
	return ""
}

func clipTo(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
