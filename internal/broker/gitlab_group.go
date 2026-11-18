package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"

	"aigate/internal/registrymsg"
)

// docs/52: GitLab groups this tool created (create_group records them in the
// registry) may be listed with their contents counted and, when empty,
// deleted (broker op delete_group, signed). The rows below are the whole reach
// of that feature:
//
//	GET    /groups/{id}/projects   ?per_page&page&include_subgroups&archived  count the projects (one page)
//	GET    /groups/{id}/subgroups  ?per_page&page                             count the subgroups (one page)
//	DELETE /groups/{id}            no query                                   delete ONE group (202)
//
// The group is named by its numeric id only, never by its full path. There
// is no group update (PUT/PATCH), transfer, member, token or sub path row,
// and the GitHub client has no group (organization) delete at all.
//
// Counting: GitLab's `archived` filter of the project list keeps archived
// projects only (true) or active ones only (false); both lists are read, so a
// project of either kind makes the group not empty. A list that fills its one
// page (100) is "capped": never read as complete.

// gitlabGroupRows are the docs/52 rows, kept apart like gitlabSharedKeyRows;
// allowed consults them too. TestGitLabGroupRowsExact pins the exact set.
var gitlabGroupRows = []allowEntry{
	al("GET", `groups/`+reID+`/projects`, "per_page", "page", "include_subgroups", "archived"),
	al("GET", `groups/`+reID+`/subgroups`, "per_page", "page"),
	al("DELETE", `groups/`+reID),
}

// groupLiveKey keys the provenance handle of a group read (apart from the
// repository handles of delete_clients.go).
func groupLiveKey(path string) string { return "group|" + path }

// LiveGroup reads the group at path (ErrNotFound when GitLab has none) and
// reports it as GitLab wrote it: the caller compares id and full path with its
// record. Only an answer whose full path is the asked one leaves the handle
// that DeleteGroup of this same client instance needs.
func (a *GitLabAPI) LiveGroup(ctx context.Context, path string) (Group, error) {
	if !registrymsg.ValidGroupPath(path) {
		return Group{}, ErrBadInput
	}
	raw, err := a.do(ctx, http.MethodGet, "/api/v4/groups/"+esc(path), nil, nil, http.StatusOK)
	if err != nil {
		return Group{}, err
	}
	var j groupJSON
	if !decodeFields(raw, &j) || j.ID == nil || *j.ID <= 0 || j.FullPath == nil {
		return Group{}, badResponse()
	}
	g := Group{ID: *j.ID, FullPath: *j.FullPath}
	if j.Name != nil && printable(*j.Name) {
		g.Name = *j.Name
	}
	if j.Path != nil {
		g.Path = *j.Path
	}
	if g.FullPath == path {
		a.del.setLive(groupLiveKey(path), g.ID)
	}
	return g, nil
}

// GroupInventory is what GroupCounts read of one group: the number of its
// projects (active and archived, subgroups included) and direct subgroups and,
// when not capped, their full paths (docs/55 X-D3).
type GroupInventory struct {
	Projects, Subgroups int
	// Capped: a list filled its page, or the projects of the two lists are
	// 100 or more (docs/55: such a group is never signed nor deleted). The
	// paths are then nil.
	Capped bool
	// Incomplete: an entry was counted but its path was skipped (absent, not
	// a string, or outside our path rules).
	Incomplete bool
	// ProjectPaths are path_with_namespace values (registrymsg
	// ValidRemotePathForKind "gitlab"), SubgroupPaths full_path values
	// (ValidGroupPath), in GitLab's order; non-nil when not capped.
	ProjectPaths, SubgroupPaths []string
}

// GroupCounts counts the projects (active and archived, subgroups included)
// and the direct subgroups of group id from ONE page of each list, and keeps
// from each entry only its path (a project's path_with_namespace, a
// subgroup's full_path) when it passes our path rules. The requests are the
// same three as ever: no other request, no other query key.
func (a *GitLabAPI) GroupCounts(ctx context.Context, id int64) (GroupInventory, error) {
	ids, ok := idPath(id)
	if !ok {
		return GroupInventory{}, ErrBadInput
	}
	var inv GroupInventory
	inv.ProjectPaths, inv.SubgroupPaths = []string{}, []string{}
	list := func(path string, q url.Values, key string, valid func(string) bool, into *[]string) (int, error) {
		raw, err := a.do(ctx, http.MethodGet, path, q, nil, http.StatusOK)
		if err != nil {
			return 0, err
		}
		var list []json.RawMessage
		if !decodeFields(raw, &list) {
			return 0, badResponse()
		}
		for _, e := range list {
			if len(e) == 0 || e[0] != '{' {
				return 0, badResponse()
			}
			var m map[string]json.RawMessage
			var p string
			if json.Unmarshal(e, &m) != nil || json.Unmarshal(m[key], &p) != nil || !valid(p) {
				inv.Incomplete = true
				continue
			}
			*into = append(*into, p)
		}
		if len(list) >= apiPerPage {
			inv.Capped = true
		}
		return len(list), nil
	}
	project := func(p string) bool { return registrymsg.ValidRemotePathForKind("gitlab", p) }
	per := strconv.Itoa(apiPerPage)
	for _, archived := range []string{"true", "false"} {
		n, err := list("/api/v4/groups/"+ids+"/projects", url.Values{"per_page": {per}, "include_subgroups": {"true"}, "archived": {archived}},
			"path_with_namespace", project, &inv.ProjectPaths)
		if err != nil {
			return GroupInventory{}, err
		}
		inv.Projects += n
	}
	n, err := list("/api/v4/groups/"+ids+"/subgroups", url.Values{"per_page": {per}}, "full_path", registrymsg.ValidGroupPath, &inv.SubgroupPaths)
	if err != nil {
		return GroupInventory{}, err
	}
	inv.Subgroups = n
	if inv.Projects >= apiPerPage {
		inv.Capped = true
	}
	if inv.Capped {
		inv.ProjectPaths, inv.SubgroupPaths = nil, nil
	}
	return inv, nil
}

// DeleteGroup sends DELETE /groups/{id} once for the group LiveGroup of this
// instance just read (the handle is consumed: a second delete needs a second
// read). 202 (accepted: GitLab deletes the group later) is the only success;
// any other answer is an error the caller classifies (deleteGroupFailure). A
// 429 is GitLab's rate limit: nothing was deleted (provider_rate_limited).
func (a *GitLabAPI) DeleteGroup(ctx context.Context, g Group) error {
	ids, ok := idPath(g.ID)
	if !ok || !registrymsg.ValidGroupPath(g.FullPath) || !a.del.takeLive(groupLiveKey(g.FullPath), g.ID) {
		return ErrBadInput
	}
	_, err := a.do(ctx, http.MethodDelete, "/api/v4/groups/"+ids, nil, nil, http.StatusAccepted)
	if ErrStatus(err) == http.StatusTooManyRequests {
		return &CodeError{Code: CodeProviderRateLimited, Status: http.StatusTooManyRequests}
	}
	return err
}
