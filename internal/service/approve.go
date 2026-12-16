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
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-steer/surveyor/internal/source"
)

// approvalMarker tags surveyor's APPROVE reviews. appReviews leaves them
// out, so an approval is never taken for a review of the change.
const approvalMarker = "<!-- surveyor approval -->"

// maxApprovalFiles is GitHub's cap on a pull request's file list: a list
// that long may be cut, so owned paths can't be ruled out.
const maxApprovalFiles = 3000

// approving reports whether surveyor approves pull requests in repo:
// only in enforce mode, and only in the repositories listed.
func (r *Reviewer) approving(repo string) bool {
	return r.enforcing() && r.ApproveRepos[strings.ToLower(repo)]
}

// syncApproval keeps surveyor's approval in step with the head's
// thread-gated check (docs/DESIGN.md §6): an approval stands only on the
// pull request's current head, and only while that head's check passes.
// pass is whether the check just passed: a complete review of head with
// no open blocking thread. Then surveyor approves head, if the pull
// request may be approved by a bot at all; otherwise it dismisses any
// approval of its own still standing. The check alone decides, never the
// model's prose. A head that is no longer the pull request's is left to
// its successor's review. Errors are logged, not returned: an approval
// that fails to post leaves the pull request waiting for a person, which
// is safe, and must not fail the review.
func (r *Reviewer) syncApproval(ctx context.Context, log *slog.Logger, g *gh, repo string, number int, head string, pass bool) {
	if !r.approving(repo) || head == "" {
		return
	}
	if err := r.doSyncApproval(ctx, log, g, repo, number, head, pass); err != nil {
		// A lasting failure recurs on every reconcile pass: warn once.
		level := slog.LevelDebug
		if r.firstNotice(fmt.Sprintf("%s#%d@%s:error:%v", strings.ToLower(repo), number, head, err)) {
			level = slog.LevelWarn
		}
		log.Log(ctx, level, "syncing the approval failed", "repo", repo, "pr", number, "head", short(head), "err", err)
	}
}

func (r *Reviewer) doSyncApproval(ctx context.Context, log *slog.Logger, g *gh, repo string, number int, head string, pass bool) error {
	pr, err := g.pullState(ctx, repo, number)
	if err != nil {
		return err
	}
	if pr.Head.SHA != head {
		// A stale job (publication outlives a newer push): the newer
		// head's own review decides, and must not lose its approval to
		// this one.
		return nil
	}
	approvals, err := g.appApprovals(ctx, repo, number, r.AppSlug)
	if err != nil {
		return err
	}
	why := "the check didn't pass"
	var checkErr error
	if pass {
		if why, checkErr = r.notApprovable(ctx, g, repo, number, pr); checkErr != nil {
			// Failing closed: what couldn't be checked can't stay
			// approved either.
			why = "surveyor couldn't check whether it may approve"
		}
	}
	approved := false
	for _, a := range approvals {
		reason := why
		if a.CommitID != head {
			reason = "a newer push needs its own approval"
		}
		if reason == "" {
			approved = true
			continue
		}
		if err := g.dismissReview(ctx, repo, number, a.ID, fmt.Sprintf("surveyor withdraws its approval: %s.", reason)); err != nil {
			return err
		}
		log.Info("approval dismissed", "repo", repo, "pr", number, "commit", short(a.CommitID), "why", reason)
	}
	switch {
	case checkErr != nil:
		return checkErr
	case why != "":
		if pass {
			// Reconcile passes re-check a passing head every few minutes;
			// say why once.
			level := slog.LevelDebug
			if r.firstNotice(fmt.Sprintf("%s#%d@%s:%s", strings.ToLower(repo), number, head, why)) {
				level = slog.LevelInfo
			}
			log.Log(ctx, level, "not approving", "repo", repo, "pr", number, "head", short(head), "why", why)
		}
		return nil
	case approved:
		return nil
	}
	body := fmt.Sprintf("surveyor approves %s: its review of the change is complete and no blocking finding is open. A new push needs a new approval, and paths in CODEOWNERS still need their code owner.\n%s", short(head), approvalMarker)
	var posted struct {
		ID int64 `json:"id"`
	}
	if err := g.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/pulls/%d/reviews", repo, number),
		map[string]any{"commit_id": head, "event": "APPROVE", "body": body}, &posted); err != nil {
		return err
	}
	// A push between reading the head and approving leaves the approval
	// on a commit that is no longer the head: withdraw it.
	if now, err := g.prHead(ctx, repo, number); err != nil || now != head {
		if derr := g.dismissReview(ctx, repo, number, posted.ID, "surveyor withdraws its approval: the pull request moved on while it approved."); derr != nil {
			return errors.Join(err, derr)
		}
		log.Info("approval withdrawn: the head moved", "repo", repo, "pr", number, "head", short(head))
		return err
	}
	log.Info("approved", "repo", repo, "pr", number, "head", short(head))
	return nil
}

// pullState is what deciding an approval needs to know about a pull
// request.
type pullState struct {
	Draft             bool   `json:"draft"`
	AuthorAssociation string `json:"author_association"`
	User              struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
	Head struct {
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

func (g *gh) pullState(ctx context.Context, repo string, number int) (pullState, error) {
	var pr pullState
	err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), nil, &pr)
	return pr, err
}

// ownedTTL is how long a head's owned-path verdict is kept. The verdict
// depends on the head's files and on the base branch's CODEOWNERS, which
// can change; within the hour, a reconcile pass re-checking a passing pull
// request doesn't fetch both again.
const ownedTTL = time.Hour

type ownedVerdict struct {
	why string
	at  time.Time
}

// notApprovable returns why a bot may not approve pr at its head, or ""
// if it may. Only the change's own author approving matters here; the
// gate already decided the review passed. Following DESIGN.md §6.1,
// surveyor doesn't approve:
//   - a draft;
//   - a pull request from a fork, or by a bot, or by anyone who is
//     neither an owner, member or collaborator nor has write access to
//     the repository (first-time and outside contributors);
//   - one touching a path in CODEOWNERS, which needs its code owner.
func (r *Reviewer) notApprovable(ctx context.Context, g *gh, repo string, number int, pr pullState) (string, error) {
	switch {
	case pr.Draft:
		return "it is a draft", nil
	case pr.Head.Repo == nil || !strings.EqualFold(pr.Head.Repo.FullName, repo):
		return "it comes from a fork", nil
	case pr.User.Type == "Bot":
		return "its author is a bot", nil
	}
	if why, err := g.untrustedAuthor(ctx, repo, pr); why != "" || err != nil {
		return why, err
	}
	key := fmt.Sprintf("%s#%d@%s:%s", strings.ToLower(repo), number, pr.Head.SHA, pr.Base.Ref)
	now := time.Now()
	r.ownedMu.Lock()
	v, ok := r.owned[key]
	r.ownedMu.Unlock()
	if ok && now.Sub(v.at) < ownedTTL {
		return v.why, nil
	}
	why, err := g.ownedChange(ctx, repo, number, pr.Base.Ref)
	if err != nil {
		return "", err
	}
	r.ownedMu.Lock()
	defer r.ownedMu.Unlock()
	if r.owned == nil {
		r.owned = map[string]ownedVerdict{}
	}
	for k, v := range r.owned {
		if now.Sub(v.at) >= ownedTTL {
			delete(r.owned, k)
		}
	}
	r.owned[key] = ownedVerdict{why: why, at: now}
	return why, nil
}

// firstNotice reports whether key is new within ownedTTL, and records it.
func (r *Reviewer) firstNotice(key string) bool {
	now := time.Now()
	r.ownedMu.Lock()
	defer r.ownedMu.Unlock()
	if at, ok := r.noticed[key]; ok && now.Sub(at) < ownedTTL {
		return false
	}
	if r.noticed == nil {
		r.noticed = map[string]time.Time{}
	}
	for k, at := range r.noticed {
		if now.Sub(at) >= ownedTTL {
			delete(r.noticed, k)
		}
	}
	r.noticed[key] = now
	return true
}

// untrustedAuthor returns why the pull request's author keeps a bot from
// approving it, or "" if the author doesn't. It isn't cached: access can
// be granted or revoked at any time, and the check is one request.
func (g *gh) untrustedAuthor(ctx context.Context, repo string, pr pullState) (string, error) {
	switch pr.AuthorAssociation {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return "", nil
	}
	// An App sees private organization membership as CONTRIBUTOR, so the
	// author's access to the repository decides instead.
	perm, err := g.permission(ctx, repo, pr.User.Login)
	if err != nil {
		return "", err
	}
	if perm != "admin" && perm != "write" {
		return fmt.Sprintf("its author is a %s without write access, not an owner, member or collaborator",
			strings.ToLower(strings.ReplaceAll(pr.AuthorAssociation, "_", " "))), nil
	}
	return "", nil
}

// permission returns login's access to repo: admin, write (maintain
// included), read or none. An unknown user (a deleted account) has none.
func (g *gh) permission(ctx context.Context, repo, login string) (string, error) {
	if login == "" {
		return "none", nil
	}
	var out struct {
		Permission string `json:"permission"`
	}
	if err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/collaborators/%s/permission", repo, url.PathEscape(login)), nil, &out); err != nil {
		if ae, ok := errors.AsType[*apiError](err); ok && ae.Status == http.StatusNotFound {
			return "none", nil
		}
		return "", err
	}
	return out.Permission, nil
}

// ownedChange returns why the pull request's files need a code owner, or
// "" if none does.
func (g *gh) ownedChange(ctx context.Context, repo string, number int, base string) (string, error) {
	owners, err := g.codeowners(ctx, repo, base)
	if err != nil {
		return "", err
	}
	files, err := g.prFiles(ctx, repo, number)
	if err != nil {
		return "", err
	}
	if len(files) >= maxApprovalFiles {
		return fmt.Sprintf("it changes %d or more files, so its file list may be cut", maxApprovalFiles), nil
	}
	for _, f := range files {
		if owners.owned(f) {
			return fmt.Sprintf("it changes %s, which CODEOWNERS gives a code owner", f), nil
		}
	}
	return "", nil
}

// approval is one of surveyor's approvals still in force.
type approval struct {
	ID       int64
	CommitID string
}

// appApprovals lists surveyor's approvals on a pull request that are
// still in force (not dismissed).
func (g *gh) appApprovals(ctx context.Context, repo string, number int, slug string) ([]approval, error) {
	var out []approval
	for page := 1; ; page++ {
		var batch []struct {
			ID   int64 `json:"id"`
			User struct {
				Login string `json:"login"`
			} `json:"user"`
			State    string `json:"state"`
			CommitID string `json:"commit_id"`
		}
		if err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d/reviews?per_page=100&page=%d", repo, number, page), nil, &batch); err != nil {
			return nil, err
		}
		for _, r := range batch {
			if isApp(r.User.Login, slug) && r.State == "APPROVED" {
				out = append(out, approval{ID: r.ID, CommitID: r.CommitID})
			}
		}
		if len(batch) < 100 {
			return out, nil
		}
	}
}

// dismissReview dismisses one of surveyor's reviews.
func (g *gh) dismissReview(ctx context.Context, repo string, number int, id int64, message string) error {
	return g.do(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/reviews/%d/dismissals", repo, number, id),
		map[string]any{"message": message, "event": "DISMISS"}, nil)
}

// prFiles lists the paths a pull request changes, renamed files under
// both names.
func (g *gh) prFiles(ctx context.Context, repo string, number int) ([]string, error) {
	var out []string
	for page := 1; page <= maxApprovalFiles/100; page++ {
		var batch []struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
		}
		if err := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d/files?per_page=100&page=%d", repo, number, page), nil, &batch); err != nil {
			return nil, err
		}
		for _, f := range batch {
			out = append(out, f.Filename)
			if f.PreviousFilename != "" {
				out = append(out, f.PreviousFilename)
			}
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

// codeowners reads the CODEOWNERS file GitHub uses for the base branch:
// the first of .github/CODEOWNERS, CODEOWNERS and docs/CODEOWNERS. None
// means no owned paths; any other error is returned, so an unreadable
// file never counts as an empty one.
func (g *gh) codeowners(ctx context.Context, repo, ref string) (codeOwners, error) {
	src := &source.Client{Token: g.token, BaseURL: g.baseURL}
	for _, path := range []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"} {
		data, err := src.FileAt(ctx, repo, ref, path)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", path, err)
		}
		if data != nil {
			return parseCodeowners(string(data)), nil
		}
	}
	return nil, nil
}
