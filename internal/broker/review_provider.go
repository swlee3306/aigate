package broker

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// docs/38 (R-D4, R-D5): what review_mr needs from a provider. Kept out of the
// RepoProvider interface: both clients implement it and review_mr asserts it.
// Nothing here edits, deletes or resolves anything: one list read of the open
// pull/merge request (the same query create_mr uses), one paged read of its
// comments and one comment POST.

// PRState is the live state of the open pull/merge request of an orch branch.
type PRState struct {
	IID   int64
	Head  string // head commit sha as the provider reports it
	Draft bool
}

type reviewProvider interface {
	// OpenPRState finds the open MR/PR from branch (same repository) into base,
	// like FindOpenMR (web URL checked), with its head sha and draft flag.
	OpenPRState(ctx context.Context, repo RepoInfo, branch, base string) (PRState, bool, error)
	// CommentBodies reads every comment body of MR/PR iid (pages of 100, at
	// most apiMaxPages; more than that is an error: the list must be complete).
	CommentBodies(ctx context.Context, repo RepoInfo, iid int64) ([]string, error)
	// PostComment adds one comment to MR/PR iid.
	PostComment(ctx context.Context, repo RepoInfo, iid int64, body string) error
}

func validIID(n int64) bool { return n >= 1 && n <= maxTaskNumber }

// ---------- GitHub ----------

func (a *GitHubAPI) OpenPRState(ctx context.Context, repo RepoInfo, branch, base string) (PRState, bool, error) {
	owner, name, ok := splitGH(repo.Path)
	if !ok || !mrBranchRE.MatchString(branch) || !validBaseBranch(base) {
		return PRState{}, false, ErrBadInput
	}
	q := url.Values{"head": {owner + ":" + branch}, "base": {base}, "state": {"open"}}
	raw, err := a.do(ctx, http.MethodGet, "/repos/"+owner+"/"+name+"/pulls", q, nil, http.StatusOK)
	if err != nil {
		return PRState{}, false, err
	}
	var list []ghPRJSON
	if !decodeFields(raw, &list) {
		return PRState{}, false, ghBadResponse()
	}
	for _, p := range list {
		if !p.matches(repo.Path, branch, base) {
			continue
		}
		mr, err := a.prResult(p, repo.Path)
		if err != nil {
			return PRState{}, false, err
		}
		st := PRState{IID: mr.IID, Draft: p.Draft != nil && *p.Draft}
		if p.Head.SHA != nil && mrHeadRE.MatchString(*p.Head.SHA) {
			st.Head = *p.Head.SHA
		}
		return st, true, nil
	}
	return PRState{}, false, nil
}

func (a *GitHubAPI) CommentBodies(ctx context.Context, repo RepoInfo, iid int64) ([]string, error) {
	owner, name, ok := splitGH(repo.Path)
	if !ok || !validIID(iid) {
		return nil, ErrBadInput
	}
	path := "/repos/" + owner + "/" + name + "/issues/" + strconv.FormatInt(iid, 10) + "/comments"
	var out []string
	for page := 1; page <= apiMaxPages; page++ {
		q := url.Values{"per_page": {strconv.Itoa(apiPerPage)}, "page": {strconv.Itoa(page)}}
		raw, err := a.do(ctx, http.MethodGet, path, q, nil, http.StatusOK)
		if err != nil {
			return nil, err
		}
		var list []struct {
			Body *string `json:"body"`
		}
		if !decodeFields(raw, &list) {
			return nil, ghBadResponse()
		}
		for _, c := range list {
			if c.Body != nil {
				out = append(out, *c.Body)
			}
		}
		if len(list) < apiPerPage {
			return out, nil
		}
	}
	return nil, ghBadResponse() // not complete: cannot tell whether ours is there
}

func (a *GitHubAPI) PostComment(ctx context.Context, repo RepoInfo, iid int64, body string) error {
	owner, name, ok := splitGH(repo.Path)
	if !ok || !validIID(iid) || body == "" {
		return ErrBadInput
	}
	path := "/repos/" + owner + "/" + name + "/issues/" + strconv.FormatInt(iid, 10) + "/comments"
	raw, err := a.do(ctx, http.MethodPost, path, nil, postJSON(map[string]any{"body": body}), http.StatusCreated)
	if err != nil {
		return err
	}
	var r struct {
		ID *int64 `json:"id"`
	}
	if !decodeFields(raw, &r) || r.ID == nil || *r.ID <= 0 {
		return ghBadResponse()
	}
	return nil
}

// ---------- GitLab ----------

func (a *GitLabAPI) OpenPRState(ctx context.Context, repo RepoInfo, branch, base string) (PRState, bool, error) {
	ref, ok := mrProjectRef(repo)
	if !ok || repo.liveID <= 0 || !mrBranchRE.MatchString(branch) || !validBaseBranch(base) {
		return PRState{}, false, ErrBadInput
	}
	q := url.Values{"state": {"opened"}, "source_branch": {branch}, "target_branch": {base}}
	raw, err := a.do(ctx, http.MethodGet, "/api/v4/projects/"+ref+"/merge_requests", q, nil, http.StatusOK)
	if err != nil {
		return PRState{}, false, err
	}
	var list []glMRJSON
	if !decodeFields(raw, &list) {
		return PRState{}, false, badResponse()
	}
	for _, m := range list {
		if !m.matches(branch, base, repo.liveID) {
			continue
		}
		mr, err := a.mrResult(m, repo)
		if err != nil {
			return PRState{}, false, err
		}
		st := PRState{IID: mr.IID, Draft: m.Draft != nil && *m.Draft}
		if m.SHA != nil && mrHeadRE.MatchString(*m.SHA) {
			st.Head = *m.SHA
		}
		return st, true, nil
	}
	return PRState{}, false, nil
}

func (a *GitLabAPI) CommentBodies(ctx context.Context, repo RepoInfo, iid int64) ([]string, error) {
	ref, ok := mrProjectRef(repo)
	if !ok || repo.liveID <= 0 || !validIID(iid) {
		return nil, ErrBadInput
	}
	path := "/api/v4/projects/" + ref + "/merge_requests/" + strconv.FormatInt(iid, 10) + "/notes"
	var out []string
	for page := 1; page <= apiMaxPages; page++ {
		q := url.Values{"per_page": {strconv.Itoa(apiPerPage)}, "page": {strconv.Itoa(page)}}
		raw, err := a.do(ctx, http.MethodGet, path, q, nil, http.StatusOK)
		if err != nil {
			return nil, err
		}
		var list []struct {
			Body *string `json:"body"`
		}
		if !decodeFields(raw, &list) {
			return nil, badResponse()
		}
		for _, c := range list {
			if c.Body != nil {
				out = append(out, *c.Body)
			}
		}
		if len(list) < apiPerPage {
			return out, nil
		}
	}
	return nil, badResponse()
}

func (a *GitLabAPI) PostComment(ctx context.Context, repo RepoInfo, iid int64, body string) error {
	ref, ok := mrProjectRef(repo)
	if !ok || repo.liveID <= 0 || !validIID(iid) || body == "" {
		return ErrBadInput
	}
	path := "/api/v4/projects/" + ref + "/merge_requests/" + strconv.FormatInt(iid, 10) + "/notes"
	raw, err := a.do(ctx, http.MethodPost, path, nil, postJSON(map[string]any{"body": body}), http.StatusCreated)
	if err != nil {
		return err
	}
	var r struct {
		ID *int64 `json:"id"`
	}
	if !decodeFields(raw, &r) || r.ID == nil || *r.ID <= 0 {
		return badResponse()
	}
	return nil
}

func (g gitlabRepoProvider) OpenPRState(ctx context.Context, repo RepoInfo, branch, base string) (PRState, bool, error) {
	return g.api.OpenPRState(ctx, repo, branch, base)
}

func (g gitlabRepoProvider) CommentBodies(ctx context.Context, repo RepoInfo, iid int64) ([]string, error) {
	return g.api.CommentBodies(ctx, repo, iid)
}

func (g gitlabRepoProvider) PostComment(ctx context.Context, repo RepoInfo, iid int64, body string) error {
	return g.api.PostComment(ctx, repo, iid, body)
}
