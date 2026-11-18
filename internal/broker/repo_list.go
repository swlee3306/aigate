package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"aigate/internal/registrymsg"
)

// docs/54: the repository picker. The broker op list_provider_repos (read only,
// unsigned) lists the repositories a provider's token can see, one page of at
// most registrymsg.RepoListPerPage at a time, so a person can pick one to link
// (the link itself is link_project, unchanged). Two read rows are the whole
// reach of the feature, kept apart like gitlabSharedKeyRows:
//
//	GitLab GET /api/v4/projects  ?simple=true&order_by=path&sort=asc&per_page=50&page=N[&search=S]
//	GitHub GET /user/repos       ?per_page=100&sort=full_name&affiliation=owner,collaborator,organization_member&page=N (N <= 5)
//
// Both rows pin every VALUE, not only the keys: a bare list, a membership,
// owned, archived, statistics or with_* filter and any other value are
// refused before the token is read. GitLab searches and pages on its side;
// GitHub has no search on /user/repos, so the broker reads at most five pages
// and filters and pages them itself. Only id, the path, name and (GitHub)
// private and archived are read from an entry; an entry without them, of
// another shape, with a hostile name or a path outside our rules is skipped
// and the answer says truncated. Nothing a provider says is logged or
// returned beyond those fields.

// gitlabRepoListRows: TestRepoListRowsExact pins the exact set.
var gitlabRepoListRows = []allowEntry{
	al("GET", `projects`, "simple", "order_by", "sort", "per_page", "page", "search"),
}

// githubRepoListRows: TestRepoListRowsExact pins the exact set. The existing
// POST user/repos row (create) is unchanged and separate.
var githubRepoListRows = []allowEntry{
	gal("GET", `user/repos`, "per_page", "sort", "affiliation", "page"),
}

const ghRepoAffiliation = "owner,collaborator,organization_member"

// one reports whether q has exactly one value for key and returns it.
func one(q url.Values, key string) (string, bool) {
	v, ok := q[key]
	if !ok || len(v) != 1 {
		return "", false
	}
	return v[0], true
}

// pageIn reports whether s is a canonical decimal page number in 1..max.
func pageIn(s string, max int) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= max && strconv.Itoa(n) == s
}

// glRepoListQueryOK checks the VALUES of the GitLab project list query.
func glRepoListQueryOK(q url.Values) bool {
	want := map[string]string{"simple": "true", "order_by": "path", "sort": "asc", "per_page": strconv.Itoa(registrymsg.RepoListPerPage)}
	for k, v := range want {
		if got, ok := one(q, k); !ok || got != v {
			return false
		}
	}
	page, ok := one(q, "page")
	if !ok || !pageIn(page, registrymsg.RepoListMaxPage) {
		return false
	}
	n := len(want) + 1
	if _, has := q["search"]; has {
		s, ok := one(q, "search")
		if !ok || s == "" || !registrymsg.ValidRepoSearch(s) {
			return false
		}
		n++
	}
	return len(q) == n
}

// ghRepoListQueryOK checks the VALUES of the GitHub repository list query.
func ghRepoListQueryOK(q url.Values) bool {
	want := map[string]string{"per_page": strconv.Itoa(apiPerPage), "sort": "full_name", "affiliation": ghRepoAffiliation}
	for k, v := range want {
		if got, ok := one(q, k); !ok || got != v {
			return false
		}
	}
	page, ok := one(q, "page")
	return ok && pageIn(page, apiMaxPages) && len(q) == len(want)+1
}

// RepoListing is one repository of the picker. Private and Archived are nil
// for GitLab (the simple list carries neither).
type RepoListing struct {
	Path     string
	Name     string
	ID       int64
	Private  *bool
	Archived *bool
}

// repoListName: a display name that is safe to show (printable, at most 200
// bytes, no bidi, zero-width, private-use or noncharacter code points).
func repoListName(s string) bool {
	if !printable(s) || len(s) > 200 || badText(s, false) {
		return false
	}
	for _, r := range s {
		if unicode.Is(unicode.Co, r) || (r >= 0xfdd0 && r <= 0xfdef) || r&0xfffe == 0xfffe {
			return false
		}
	}
	return true
}

// rawList decodes a JSON array into its raw elements (false: not an array).
func rawList(raw []byte) ([]json.RawMessage, bool) {
	var list []json.RawMessage
	if !decodeFields(raw, &list) {
		return nil, false
	}
	return list, true
}

// ListRepos reads one page of the projects the token can see (no membership
// or owned filter), ordered by path, searched by GitLab when search is not
// "". hasMore: the page was full. truncated: an entry was skipped.
func (a *GitLabAPI) ListRepos(ctx context.Context, search string, page int) (out []RepoListing, hasMore, truncated bool, err error) {
	if !registrymsg.ValidRepoSearch(search) || page < 1 || page > registrymsg.RepoListMaxPage {
		return nil, false, false, ErrBadInput
	}
	q := url.Values{"simple": {"true"}, "order_by": {"path"}, "sort": {"asc"},
		"per_page": {strconv.Itoa(registrymsg.RepoListPerPage)}, "page": {strconv.Itoa(page)}}
	if search != "" {
		q.Set("search", search)
	}
	raw, err := a.do(ctx, http.MethodGet, "/api/v4/projects", q, nil, http.StatusOK)
	if err != nil {
		return nil, false, false, err
	}
	list, ok := rawList(raw)
	if !ok || len(list) > registrymsg.RepoListPerPage {
		return nil, false, false, badResponse()
	}
	for _, e := range list {
		var j struct {
			ID   *int64  `json:"id"`
			Path *string `json:"path_with_namespace"`
			Name *string `json:"name"`
		}
		if !decodeFields(e, &j) || j.ID == nil || *j.ID <= 0 || j.Path == nil || j.Name == nil ||
			!registrymsg.ValidRemotePathForKind("gitlab", *j.Path) || !repoListName(*j.Name) {
			truncated = true
			continue
		}
		out = append(out, RepoListing{Path: *j.Path, Name: *j.Name, ID: *j.ID})
	}
	return out, len(list) == registrymsg.RepoListPerPage, truncated, nil
}

// ListRepos reads the token's repositories (owned, collaborator and
// organization member; at most apiMaxPages pages of apiPerPage, by page number
// only: Link headers are never followed), keeps those whose full_name contains
// search case-insensitively and returns page `page` of them. The search is
// never sent to GitHub. truncated: the page cap was reached with a full last
// page, or an entry was skipped.
func (a *GitHubAPI) ListRepos(ctx context.Context, search string, page int) (out []RepoListing, hasMore, truncated bool, err error) {
	if !registrymsg.ValidRepoSearch(search) || page < 1 || page > registrymsg.RepoListMaxPage {
		return nil, false, false, ErrBadInput
	}
	needle := strings.ToLower(search)
	var all []RepoListing
	for p := 1; p <= apiMaxPages; p++ {
		q := url.Values{"per_page": {strconv.Itoa(apiPerPage)}, "sort": {"full_name"}, "affiliation": {ghRepoAffiliation}, "page": {strconv.Itoa(p)}}
		raw, err := a.do(ctx, http.MethodGet, "/user/repos", q, nil, http.StatusOK)
		if err != nil {
			return nil, false, false, err
		}
		list, ok := rawList(raw)
		if !ok || len(list) > apiPerPage {
			return nil, false, false, ghBadResponse()
		}
		for _, e := range list {
			var j struct {
				ID       *int64  `json:"id"`
				FullName *string `json:"full_name"`
				Name     *string `json:"name"`
				Private  *bool   `json:"private"`
				Archived *bool   `json:"archived"`
			}
			if !decodeFields(e, &j) || j.ID == nil || *j.ID <= 0 || j.FullName == nil || j.Name == nil || j.Private == nil || j.Archived == nil ||
				!registrymsg.ValidRemotePathForKind("github", *j.FullName) || !repoListName(*j.Name) {
				truncated = true
				continue
			}
			if strings.Contains(strings.ToLower(*j.FullName), needle) {
				all = append(all, RepoListing{Path: *j.FullName, Name: *j.Name, ID: *j.ID, Private: j.Private, Archived: j.Archived})
			}
		}
		if len(list) < apiPerPage {
			break
		}
		if p == apiMaxPages {
			truncated = true
		}
	}
	per := registrymsg.RepoListPerPage
	lo, hi := min((page-1)*per, len(all)), min(page*per, len(all))
	return all[lo:hi], len(all) > page*per, truncated, nil
}

// ---------- list_provider_repos ----------

var listProviderReposKeys = []string{"provider", "search", "page"}

type listProviderReposArgs struct {
	Provider string  `json:"provider"`
	Search   *string `json:"search"`
	Page     int     `json:"page"`
}

// repoListRow is one row of the answer, the contract fields only, in the
// order of docs/54 R-D2.
type repoListRow struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	ID       int64  `json:"id"`
	Private  *bool  `json:"private"`
	Archived *bool  `json:"archived"`
	Added    bool   `json:"added"`
	Project  string `json:"project"`
}

// repoLister is the one method list_provider_repos needs of either client.
type repoLister interface {
	ListRepos(ctx context.Context, search string, page int) ([]RepoListing, bool, bool, error)
}

// listProviderReposHandler answers one page of the provider's repositories.
// added/project: a registry project of THIS provider whose remote path is the
// repository's (GitLab exactly, GitHub case-insensitively: SameRepoPath, the
// rule link_project's already_linked uses). Reads only; a provider failure
// fails the whole page.
func (s *Server) listProviderReposHandler(ctx context.Context, raw json.RawMessage) (any, *OpError) {
	var a listProviderReposArgs
	if !decodeStrict(raw, &a, listProviderReposKeys) || !registrymsg.ValidProviderID(a.Provider) || a.Search == nil ||
		!registrymsg.ValidRepoSearch(*a.Search) || a.Page < 1 || a.Page > registrymsg.RepoListMaxPage {
		return fail("bad_request")
	}
	if s.Registry.Err() != nil {
		return fail("registry_unavailable")
	}
	p, ok := s.Registry.ProviderByID(a.Provider)
	if !ok {
		return fail("provider_unknown")
	}
	var api repoLister
	switch p.Kind {
	case "gitlab":
		gl, err := s.gitLabAPIForEntry(p)
		if err != nil {
			return nil, apiFailKind(p.Kind, err)
		}
		api = gl
	case "github":
		gh, err := newGitHubAPI(p, s.Tokens, s.apiSeams)
		if err != nil {
			return nil, apiFailKind(p.Kind, err)
		}
		api = gh
	default:
		return fail("not_supported_for_provider")
	}
	repos, hasMore, truncated, err := api.ListRepos(ctx, *a.Search, a.Page)
	if err != nil {
		return nil, apiFailKind(p.Kind, err)
	}
	snap := s.Registry.Snapshot()
	rows := make([]repoListRow, 0, len(repos))
	for _, r := range repos {
		row := repoListRow{Path: r.Path, Name: r.Name, ID: r.ID, Private: r.Private, Archived: r.Archived}
		for _, pr := range snap.Projects {
			if pr.Provider != nil && *pr.Provider == p.ID && pr.Remote != nil && SameRepoPath(p.Kind, pr.Remote.Path, r.Path) {
				row.Added, row.Project = true, pr.ID
				break
			}
		}
		rows = append(rows, row)
	}
	return map[string]any{"provider": a.Provider, "repos": rows, "page": a.Page, "has_more": hasMore, "truncated": truncated}, nil
}
