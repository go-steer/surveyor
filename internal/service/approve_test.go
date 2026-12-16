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
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-steer/surveyor/internal/ghapp"
)

func prJSON(head, association, userType, headRepo string, draft bool) string {
	repo := "null"
	if headRepo != "" {
		repo = fmt.Sprintf(`{"full_name":%q}`, headRepo)
	}
	return fmt.Sprintf(`{"draft":%t,"author_association":%q,"user":{"login":"author","type":%q},"head":{"sha":%q,"repo":%s},"base":{"ref":"main"}}`,
		draft, association, userType, head, repo)
}

func approvalJSON(id int, commit string) string {
	return fmt.Sprintf(`{"id":%d,"user":{"login":"surveyor-app[bot]"},"state":"APPROVED","commit_id":%q,"body":"ok\n%s"}`, id, commit, approvalMarker)
}

func (es *enforceServer) approvals() []string {
	es.mu.Lock()
	defer es.mu.Unlock()
	var out []string
	for _, r := range es.reviews {
		if strings.Contains(r, `"event":"APPROVE"`) {
			out = append(out, r)
		}
	}
	return out
}

func approvingReviewer(t *testing.T, url string) *Reviewer {
	rv := enforcingReviewer(t, url)
	rv.ApproveRepos = map[string]bool{"o/r": true}
	return rv
}

func TestSyncApproval(t *testing.T) {
	member := prJSON(headNew, "MEMBER", "User", "o/r", false)
	files := `[{"filename":"pkg/a.go"},{"filename":"docs/b.md","previous_filename":"docs/old.md"}]`
	owners := "/.github/workflows/ @maintainer\n/internal/verdict/ @maintainer\n"
	cases := []struct {
		name          string
		pass          bool
		pr, reviews   string
		files, owners string
		permission    string
		permStatus    int
		repos         map[string]bool
		mode          string
		wantApprove   bool
		wantDismissed int
	}{
		{name: "a passed check by a member approves", pass: true, pr: member, files: files, owners: owners, wantApprove: true},
		{name: "no CODEOWNERS file approves", pass: true, pr: member, files: files, wantApprove: true},
		{name: "already approved at the head: nothing more", pass: true, pr: member, files: files, reviews: "[" + approvalJSON(5, headNew) + "]"},
		{name: "an owned path withdraws an older approval", pass: true, pr: member, owners: owners,
			files: `[{"filename":"internal/verdict/verdict.go"}]`, reviews: "[" + approvalJSON(5, "old") + "]", wantDismissed: 1},
		{name: "a rename out of an owned path counts", pass: true, pr: member, owners: owners,
			files: `[{"filename":"pkg/v.go","previous_filename":"internal/verdict/v.go"}]`},
		{name: "a failed check withdraws approval", pass: false, pr: member, reviews: "[" + approvalJSON(5, headNew) + "]", wantDismissed: 1},
		{name: "a fork", pass: true, pr: prJSON(headNew, "MEMBER", "User", "someone/r", false), files: files},
		{name: "a deleted fork", pass: true, pr: prJSON(headNew, "MEMBER", "User", "", false), files: files},
		{name: "a first-time contributor", pass: true, pr: prJSON(headNew, "FIRST_TIME_CONTRIBUTOR", "User", "o/r", false), files: files, permission: "read"},
		{name: "an outside contributor", pass: true, pr: prJSON(headNew, "CONTRIBUTOR", "User", "o/r", false), files: files, permission: "read"},
		{name: "a deleted author has no access", pass: true, pr: prJSON(headNew, "CONTRIBUTOR", "User", "o/r", false), files: files,
			reviews: "[" + approvalJSON(5, headNew) + "]", wantDismissed: 1},
		{name: "a failed access lookup withdraws approval", pass: true, pr: prJSON(headNew, "CONTRIBUTOR", "User", "o/r", false), files: files,
			permStatus: http.StatusBadGateway, reviews: "[" + approvalJSON(5, headNew) + "]", wantDismissed: 1},
		// A private organization member shows as CONTRIBUTOR to an App.
		{name: "a contributor with write access approves", pass: true, pr: prJSON(headNew, "CONTRIBUTOR", "User", "o/r", false), files: files,
			permission: "write", wantApprove: true},
		{name: "a contributor with admin access approves", pass: true, pr: prJSON(headNew, "CONTRIBUTOR", "User", "o/r", false), files: files,
			permission: "admin", wantApprove: true},
		{name: "a bot", pass: true, pr: prJSON(headNew, "MEMBER", "Bot", "o/r", false), files: files},
		{name: "a draft", pass: true, pr: prJSON(headNew, "OWNER", "User", "o/r", true), files: files},
		{name: "a newer head", pass: true, pr: prJSON("newer", "OWNER", "User", "o/r", false), files: files},
		{name: "a stale job leaves the newer head's approval", pass: false, pr: prJSON("newer", "OWNER", "User", "o/r", false),
			reviews: "[" + approvalJSON(5, "newer") + "]"},
		{name: "approving the head withdraws an older push's approval", pass: true, pr: member, files: files,
			reviews: "[" + approvalJSON(5, "old") + "]", wantApprove: true, wantDismissed: 1},
		{name: "an approved head turned draft loses its approval", pass: true, pr: prJSON(headNew, "OWNER", "User", "o/r", true), files: files,
			reviews: "[" + approvalJSON(5, headNew) + "]", wantDismissed: 1},
		{name: "a repository not listed", pass: true, pr: member, files: files, repos: map[string]bool{"o/other": true}},
		{name: "shadow mode", pass: true, pr: member, files: files, mode: ModeShadow},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			es := newEnforceServer(t)
			es.pr, es.files, es.codeowners, es.permission, es.permissionStatus = c.pr, c.files, c.owners, c.permission, c.permStatus
			es.reviewList = c.reviews
			if es.reviewList == "" {
				es.reviewList = "[]"
			}
			rv := approvingReviewer(t, es.URL)
			if c.repos != nil {
				rv.ApproveRepos = c.repos
			}
			if c.mode != "" {
				rv.Mode = c.mode
			}
			rv.syncApproval(context.Background(), slog.New(slog.DiscardHandler), &gh{token: "t", baseURL: es.URL}, "o/r", 7, headNew, c.pass)
			got := es.approvals()
			if c.wantApprove != (len(got) == 1) || len(got) > 1 {
				t.Fatalf("approvals posted: %v, want approve=%v", got, c.wantApprove)
			}
			if c.wantApprove {
				var req map[string]any
				_ = json.Unmarshal([]byte(got[0]), &req)
				if req["commit_id"] != headNew || !strings.Contains(fmt.Sprint(req["body"]), approvalMarker) {
					t.Errorf("approval = %s; want the head commit and the approval marker", got[0])
				}
			}
			if len(es.dismissed) != c.wantDismissed {
				t.Errorf("dismissed %v, want %d", es.dismissed, c.wantDismissed)
			}
		})
	}
}

// An unreadable CODEOWNERS file never counts as none.
func TestSyncApprovalFailsClosed(t *testing.T) {
	es := newEnforceServer(t)
	es.pr, es.reviewList, es.files = prJSON(headNew, "MEMBER", "User", "o/r", false), "[]", `[{"filename":"a.go"}]`
	g := &gh{token: "t", baseURL: es.URL}
	// All three CODEOWNERS paths 404: no file.
	if _, err := g.codeowners(context.Background(), "o/r", "main"); err != nil {
		t.Fatalf("missing files are no CODEOWNERS: %v", err)
	}
	// Every other call works; reading CODEOWNERS fails.
	es.codeownersStatus = http.StatusInternalServerError
	rv := approvingReviewer(t, es.URL)
	rv.syncApproval(context.Background(), slog.New(slog.DiscardHandler), g, "o/r", 7, headNew, true)
	if got := es.approvals(); len(got) != 0 {
		t.Errorf("approved with CODEOWNERS unreadable: %v", got)
	}
}

// A push landing while surveyor approves leaves the approval on a commit
// that is no longer the head: surveyor withdraws it.
func TestSyncApprovalWithdrawsWhenHeadMoves(t *testing.T) {
	es := newEnforceServer(t)
	es.pr, es.reviewList, es.files = prJSON(headNew, "MEMBER", "User", "o/r", false), "[]", `[{"filename":"a.go"}]`
	es.onReview = func() { es.pr = prJSON("pushed", "MEMBER", "User", "o/r", false) } // runs under es.mu
	approvingReviewer(t, es.URL).syncApproval(context.Background(), slog.New(slog.DiscardHandler), &gh{token: "t", baseURL: es.URL}, "o/r", 7, headNew, true)
	if len(es.approvals()) != 1 || len(es.dismissed) != 1 {
		t.Errorf("approvals %v, dismissed %v; want the approval posted, then withdrawn", es.approvals(), es.dismissed)
	}
}

// Revoked access is seen on the next pass, not after the cache expires.
func TestSyncApprovalSeesRevokedAccess(t *testing.T) {
	es := newEnforceServer(t)
	es.pr, es.reviewList, es.files = prJSON(headNew, "CONTRIBUTOR", "User", "o/r", false), "[]", `[{"filename":"a.go"}]`
	es.permission = "write"
	rv := approvingReviewer(t, es.URL)
	g := &gh{token: "t", baseURL: es.URL}
	rv.syncApproval(context.Background(), slog.New(slog.DiscardHandler), g, "o/r", 7, headNew, true)
	if len(es.approvals()) != 1 {
		t.Fatalf("approvals = %v, want one", es.approvals())
	}
	es.mu.Lock()
	es.permission, es.reviewList = "read", "["+approvalJSON(5, headNew)+"]"
	es.mu.Unlock()
	rv.syncApproval(context.Background(), slog.New(slog.DiscardHandler), g, "o/r", 7, headNew, true)
	if len(es.dismissed) != 1 {
		t.Errorf("dismissed %v; revoked access should withdraw the approval", es.dismissed)
	}
}

// Re-checking a passing head that can't be approved, as every reconcile
// pass does, reads its files and CODEOWNERS once.
func TestSyncApprovalCachesOwnedPaths(t *testing.T) {
	es := newEnforceServer(t)
	es.pr, es.reviewList = prJSON(headNew, "MEMBER", "User", "o/r", false), "[]"
	es.files, es.codeowners = `[{"filename":"deploy/x.yaml"}]`, "/deploy/ @maintainer\n"
	rv := approvingReviewer(t, es.URL)
	for range 3 {
		rv.syncApproval(context.Background(), slog.New(slog.DiscardHandler), &gh{token: "t", baseURL: es.URL}, "o/r", 7, headNew, true)
	}
	if got := es.approvals(); len(got) != 0 || es.filesGets != 1 {
		t.Errorf("approvals %v, files read %d times; want none, and one read", got, es.filesGets)
	}
}

// Resolving the last blocking thread passes the check and approves the
// head; the approval isn't taken for a review of the change.
func TestRegateApproves(t *testing.T) {
	es := newEnforceServer(t)
	_, out := gate(1, checkOutput{Summary: "1 blocking.\n" + marker(KindFull, headNew)})
	b, _ := json.Marshal(map[string]any{"id": 9, "status": "completed", "conclusion": "failure", "started_at": "2026-12-04T10:00:00Z", "output": out})
	es.runs[headNew] = "[" + string(b) + "]"
	es.threads[0] = []string{threadNode(true, "surveyor-app", "**bug**\n"+blockingMarker)}
	es.pr, es.reviewList, es.files = prJSON(headNew, "OWNER", "User", "o/r", false), "[]", `[{"filename":"a.go"}]`
	resolve := Activity{Event: "pull_request_review_thread", Action: "resolved", Repo: "o/r", Number: 7, InstallationID: 42}
	if err := approvingReviewer(t, es.URL).Regate(context.Background(), resolve); err != nil {
		t.Fatal(err)
	}
	if got := es.approvals(); len(got) != 1 {
		t.Fatalf("approvals = %v, want one", got)
	}
	es.reviewList = "[" + approvalJSON(5, headNew) + "]"
	prior, err := (&gh{token: "t", baseURL: es.URL}).appReviews(context.Background(), "o/r", 7, "surveyor-app")
	if err != nil || len(prior) != 0 {
		t.Errorf("appReviews = %+v, %v; an approval is not a review of the change", prior, err)
	}
}

func TestCodeowners(t *testing.T) {
	c := parseCodeowners(`# comment
*.secret          @sec
/.github/workflows/ @maintainer
/deploy/          @maintainer
/app-manifest.yaml @maintainer
docs/*            @docs
**/testdata/**    @qa
/dev/tools/.golangci.yml @maintainer
/deploy/README.md
/build\#x         @b
docs/*.txt
[Docs] @team
`)
	for path, want := range map[string]bool{
		".github/workflows/ci.yml":      true,
		".github/workflows":             false, // a file named like the directory isn't under it
		"deploy/surveyor.yaml":          true,
		"deploy/README.md":              false, // a later rule with no owner un-owns it
		"app-manifest.yaml":             true,
		"sub/app-manifest.yaml":         false, // anchored
		"x/y/key.secret":                true,
		"docs/a.md":                     true,
		"docs/nested/a.md":              true, // read wider than GitHub: errs towards owned
		"docs/nested/README.txt":        true, // the un-owning docs/*.txt below reads as narrowly as GitHub's
		"docs/notes.txt":                false,
		"pkg/docs/a.md":                 false,
		"pkg/a/testdata/f.json":         true,
		"dev/tools/.golangci.yml":       true,
		"dev/tools/.golangci.yml.bak":   false,
		"internal/review/engine.go":     false,
		"build#x":                       true,
		"build":                         false,
		"cmd/surveyor/deploy/notes.txt": false,
	} {
		if got := c.owned(path); got != want {
			t.Errorf("owned(%q) = %v, want %v", path, got, want)
		}
	}
	if !parseCodeowners("* @everyone").owned("any/path.go") {
		t.Error("* should own every path")
	}
	if parseCodeowners("").owned("a.go") {
		t.Error("an empty file owns nothing")
	}
}

// A review starting at the head puts its check in progress, so an
// approval standing there is withdrawn; a review that then fails doesn't
// bring it back.
func TestRunWithdrawsApprovalWhileReviewing(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var dismissed, approved int
	var finished string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		diff := r.Header.Get("Accept") == "application/vnd.github.diff"
		switch {
		case r.URL.Path == "/app/installations/42/access_tokens":
			_, _ = fmt.Fprintf(w, `{"token":"t","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/check-runs":
			_, _ = io.WriteString(w, `{"id":9}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/o/r/check-runs/9":
			finished = string(body)
			_, _ = io.WriteString(w, `{}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/7/reviews":
			if dismissed > 0 {
				_, _ = io.WriteString(w, `[]`)
				return
			}
			_, _ = io.WriteString(w, "["+approvalJSON(5, headNew)+"]")
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/dismissals"):
			dismissed++
			_, _ = io.WriteString(w, `{}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/pulls/7/reviews":
			approved++
			_, _ = io.WriteString(w, `{}`)
		case r.URL.Path == "/repos/o/r/pulls/7" && !diff:
			_, _ = io.WriteString(w, prJSON(headNew, "OWNER", "User", "o/r", false))
		default:
			http.Error(w, "down", http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	rv := &Reviewer{App: &ghapp.Client{AppID: "1", Key: key, BaseURL: srv.URL}, GitHubAPI: srv.URL, AppSlug: "surveyor-app",
		Store: NewStore(""), RetryDelays: []time.Duration{}, Mode: ModeEnforce, ApproveRepos: map[string]bool{"o/r": true}}
	if err := rv.Run(context.Background(), Job{InstallationID: 42, Repo: "o/r", Number: 7, HeadSHA: headNew}); err == nil {
		t.Fatal("Run succeeded; the test wants a failed review")
	}
	if dismissed != 1 || approved != 0 || !strings.Contains(finished, `"conclusion":"failure"`) {
		t.Errorf("dismissed %d, approved %d, check %s; want the approval withdrawn and the check failed", dismissed, approved, finished)
	}
}
