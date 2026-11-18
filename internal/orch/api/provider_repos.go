package api

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"aigate/internal/orch/broker"
	"aigate/internal/orch/store"
	"aigate/internal/registrymsg"
)

// docs/54 R-D4: the repository picker of `프로젝트 추가`. One read, thin like
// the groups panel: orchd checks the query, spends one slot of the actor's
// repository-read bucket and returns the broker's list_provider_repos page
// (re-bounded, contract fields only). Picking a row opens the existing signed
// link_project flow; nothing here writes.
//
//	GET /api/v1/providers/{id}/repos?search=<s>&page=<n>   read tier
//
// The query is search and page only, each at most once: search "" or 1 to 100
// of [A-Za-z0-9 ._/-] (absent: ""), page 1 to 50 (absent: 1). Anything else
// is bad_request before the broker is asked.

// ListReposPerActorHour caps the picker's reads per actor (each reaches the
// provider: one GitLab request or up to five GitHub requests).
const ListReposPerActorHour = 120

var pageQueryRE = regexp.MustCompile(`^[1-9][0-9]?$`)

// ProviderRepoView is one row of GET .../repos.
type ProviderRepoView struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	ID       int64  `json:"id"`
	Private  *bool  `json:"private"`
	Archived *bool  `json:"archived"`
	Added    bool   `json:"added"`
	Project  string `json:"project"`
}

// ProviderReposView is GET .../repos.
type ProviderReposView struct {
	Provider  string             `json:"provider"`
	Repos     []ProviderRepoView `json:"repos"`
	Page      int                `json:"page"`
	HasMore   bool               `json:"has_more"`
	Truncated bool               `json:"truncated"`
}

// repoListQuery parses the raw query strictly: search and page only, each at
// most once, well formed.
func repoListQuery(raw string) (search string, page int, ok bool) {
	if raw != "" {
		for _, part := range strings.Split(raw, "&") {
			if !strings.Contains(part, "=") { // "search", "": not a key=value pair
				return "", 0, false
			}
		}
	}
	q, err := url.ParseQuery(raw)
	if err != nil {
		return "", 0, false
	}
	page = 1
	for k, v := range q {
		if len(v) != 1 {
			return "", 0, false
		}
		switch k {
		case "search":
			search = v[0]
			if !registrymsg.ValidRepoSearch(search) {
				return "", 0, false
			}
		case "page":
			n, err := strconv.Atoi(v[0])
			if err != nil || !pageQueryRE.MatchString(v[0]) || n < 1 || n > registrymsg.RepoListMaxPage {
				return "", 0, false
			}
			page = n
		default:
			return "", 0, false
		}
	}
	return search, page, true
}

// providerRepoView re-bounds one broker row; false when it is not a plausible one.
func providerRepoView(r broker.ProviderRepoRow) (ProviderRepoView, bool) {
	if !registrymsg.ValidRemotePath(r.Path) || !registrymsg.ValidRemoteID(strconv.FormatInt(r.ID, 10)) || r.Name == "" || len(r.Name) > maxNameBytes ||
		hostileText(r.Name) || (r.Private == nil) != (r.Archived == nil) || r.Added != (r.Project != "") ||
		(r.Added && !registrymsg.ValidSubject(r.Project)) {
		return ProviderRepoView{}, false
	}
	return ProviderRepoView(r), true
}

// providerRepos is GET /api/v1/providers/{id}/repos.
func (h *handler) providerRepos(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	search, page, ok := repoListQuery(r.URL.RawQuery)
	if !registrymsg.ValidProviderID(id) || !ok {
		writeErr(w, errProjBadBody)
		return
	}
	if h.broker == nil || h.broker.Socket == "" {
		writeErr(w, errBrokerUnavailable)
		return
	}
	actor := store.ActorFrom(r.Context())
	slotAt := h.clock()
	if !h.reposReadLimit.take(actor, slotAt) {
		writeErr(w, errProjRateLimited)
		return
	}
	l, oerr := h.broker.ProviderRepos(r.Context(), id, search, page)
	if oerr != nil {
		if oerr.Unsent || oerr.Code == "busy" || oerr.Code == "forbidden" {
			h.reposReadLimit.refund(actor, slotAt)
		}
		writeErr(w, w3cBrokerErrorKind("", "neutral", oerr, false))
		return
	}
	if l.Provider != id || l.Page != page || l.Repos == nil || len(l.Repos) > registrymsg.RepoListPerPage {
		writeErr(w, errProjBrokerBad)
		return
	}
	out := ProviderReposView{Provider: id, Repos: make([]ProviderRepoView, 0, len(l.Repos)), Page: page, HasMore: l.HasMore, Truncated: l.Truncated}
	for _, row := range l.Repos {
		v, ok := providerRepoView(row)
		if !ok {
			writeErr(w, errProjBrokerBad)
			return
		}
		out.Repos = append(out.Repos, v)
	}
	writeJSON(w, http.StatusOK, out)
}
