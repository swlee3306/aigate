package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"aigate/internal/approval/signing"
	"aigate/internal/registrymsg"
)

// docs/52: the GitLab groups this tool created.
//
//	create_group          (providers_ops.go) records the group it made
//	list_created_groups   read: the records of one provider, each read live
//	list_provider_groups  read (docs/53): every group the token can see
//	describe_group        read (docs/53): one group, read live
//	delete_group          signed: deletes ONE group (docs/53: recorded or
//	                      not; an unrecorded group is confirmed by its full
//	                      path) with the projects and subgroups whose counts
//	                      were signed (docs/55)
//
// delete_group follows delete_remote_repo exactly: strict args -> registry
// usable -> the shape stage (everything the request and the registry alone
// decide: provider, argument shapes, the typed name (the record's last
// segment for a recorded group, the full path otherwise), a registered project
// inside the group; a refusal here burns NO request ID) -> signature, signed
// change, request ID consumed -> lock (provider + group path, try-lock) -> the
// registry again -> live checks (the group at the signed path has the signed
// id; its project and subgroup lists are not capped (group_too_large) and
// their counts equal the signed expected_projects / expected_subgroups
// exactly (group_changed), docs/55) -> the hourly limit spent right before the
// write -> ONE DELETE /groups/{id}, never retried (GitLab deletes the projects
// and subgroups with the group) -> the record removed (only when there is
// one). With contents (signed counts not both 0) the typed name is always the
// full path, recorded group or not.
//
// An error after the DELETE may have left (timeout, 5xx, a status that is not
// 202, transport, a panic) or a record that cannot be removed afterwards is an
// UNCERTAIN outcome (delete_group_partial): the registry is not touched,
// nothing is retried. A refusal by GitLab (400/401/403/404/409/422, 429)
// deleted nothing (remove_refused / provider_rate_limited). The token is the
// provider's own token_ref token; the ops take no token argument. Nothing
// GitLab says is logged or returned.

// maxGroupInventory bounds each list of describe_group (docs/55: a group of
// 100 or more projects or subgroups is capped and carries no list).
const maxGroupInventory = 99

// defaultDeleteGroupPerHour is limits.delete_group_per_hour when absent.
const defaultDeleteGroupPerHour = 5

// createGroupUntrackedLog is the one log line of a group that was created but
// whose record could not be written (no path, no id in it).
const createGroupUntrackedLog = "create_group: the group was created, its record could not be written (it cannot be deleted by this tool)"

var (
	listCreatedGroupsKeys = []string{"provider"}
	listProviderGrpKeys   = []string{"provider"}
	describeGroupKeys     = []string{"provider", "path"}
	deleteGroupKeys       = []string{"id", "group_path", "group_id", "confirm_name", "expected_projects", "expected_subgroups", "change", "request", "issued", "signature"}
)

func groupLockKey(provider, path string) string { return "group|" + provider + "|" + path }

// recordCreatedGroup adds the record of a group create_group made. A record
// of the same provider and path or id (left by a group deleted outside this
// tool: GitLab has just answered that the path was free) is replaced. It
// reports whether the record is in the registry.
func (s *Server) recordCreatedGroup(provider string, g Group) bool {
	rec := CreatedGroup{Provider: provider, Path: g.FullPath, ID: g.ID, CreatedAt: s.now().UTC().Format(orphanTimeLayout)}
	err := s.Registry.Update(func(r *Registry) error {
		kept := make([]CreatedGroup, 0, len(r.Groups)+1)
		for _, o := range r.Groups {
			if o.Provider != provider || (o.Path != rec.Path && o.ID != rec.ID) {
				kept = append(kept, o)
			}
		}
		r.Groups = append(kept, rec)
		return nil
	})
	if err != nil {
		now := s.Registry.Snapshot()
		if groupRecordIndex(&now, provider, rec.Path, rec.ID) >= 0 && s.Registry.Err() == nil {
			s.logf("create_group: the registry file was written but its directory fsync failed")
			return true
		}
		s.logf("%s", createGroupUntrackedLog)
		return false
	}
	return true
}

func groupRecordIndex(reg *Registry, provider, path string, id int64) int {
	for i, g := range reg.Groups {
		if g.Provider == provider && g.Path == path && g.ID == id { // exact: no case folding, no prefix
			return i
		}
	}
	return -1
}

// registeredInGroup counts the registry's projects (any provider) whose remote
// path lies inside the group at path: case folded on both sides, the
// conservative reading of group_in_use.
func registeredInGroup(reg *Registry, path string) int {
	prefix := strings.ToLower(path) + "/"
	n := 0
	for _, p := range reg.Projects {
		if p.Remote != nil && strings.HasPrefix(strings.ToLower(p.Remote.Path), prefix) {
			n++
		}
	}
	return n
}

// ---------- list_created_groups ----------

type listCreatedGroupsArgs struct {
	Provider string `json:"provider"`
}

// listCreatedGroupsHandler returns the group records of one GitLab provider,
// each read live: state ok (the group at the recorded path has the recorded
// id), missing (404), changed (another id, or the path moved), unknown (any
// other failure, also of a count). Counts are from one page of each list
// (capped: a full page). Reads only; nothing is written.
func (s *Server) listCreatedGroupsHandler(ctx context.Context, raw json.RawMessage) (any, *OpError) {
	var a listCreatedGroupsArgs
	if !decodeStrict(raw, &a, listCreatedGroupsKeys) || !registrymsg.ValidProviderID(a.Provider) {
		return fail("bad_request")
	}
	if s.Registry.Err() != nil {
		return fail("registry_unavailable")
	}
	if _, ok := s.Registry.ProviderByID(a.Provider); !ok {
		return fail("provider_unknown")
	}
	api, oe := s.apiFor(a.Provider) // not_supported_for_provider for a GitHub provider
	if oe != nil {
		return nil, oe
	}
	snap := s.Registry.Snapshot()
	rows := make([]map[string]any, 0, len(snap.Groups))
	for _, g := range snap.Groups {
		if g.Provider != a.Provider {
			continue
		}
		row := map[string]any{"path": g.Path, "id": g.ID, "name": "", "created_at": g.CreatedAt, "state": "unknown",
			"project_count": 0, "subgroup_count": 0, "capped": false}
		rows = append(rows, row)
		live, err := api.LiveGroup(ctx, g.Path)
		switch {
		case err == nil && (live.ID != g.ID || live.FullPath != g.Path):
			row["state"] = "changed"
			continue
		case errors.Is(err, ErrNotFound):
			row["state"] = "missing"
			continue
		case isRedirect(err):
			row["state"] = "changed"
			continue
		case err != nil:
			continue
		}
		inv, err := api.GroupCounts(ctx, g.ID)
		if err != nil {
			continue
		}
		row["state"], row["name"], row["project_count"], row["subgroup_count"], row["capped"] = "ok", live.Name, inv.Projects, inv.Subgroups, inv.Capped
	}
	return map[string]any{"provider": a.Provider, "groups": rows}, nil
}

// ---------- list_provider_groups (docs/53) ----------

type providerGroupArgs struct {
	Provider string `json:"provider"`
	Path     string `json:"path"`
}

// gitLabReadAPI checks a read op's provider: registry usable, known, GitLab.
func (s *Server) gitLabReadAPI(provider string) (*GitLabAPI, *OpError) {
	if s.Registry.Err() != nil {
		return nil, fail1("registry_unavailable")
	}
	if _, ok := s.Registry.ProviderByID(provider); !ok {
		return nil, fail1("provider_unknown")
	}
	return s.apiFor(provider) // not_supported_for_provider for a GitHub provider
}

// listProviderGroupsHandler lists every group the provider's token can see
// (no access level filter), ordered by full path, at most 5 pages of 100.
// Each row: path, name, id, tool_created (a record of exactly this provider,
// id and path), registered_projects (registry projects inside the group). An
// entry outside our path rules is skipped and the list says truncated. Reads
// only; a provider failure fails the whole list.
func (s *Server) listProviderGroupsHandler(ctx context.Context, raw json.RawMessage) (any, *OpError) {
	var a providerGroupArgs
	if !decodeStrict(raw, &a, listProviderGrpKeys) || !registrymsg.ValidProviderID(a.Provider) {
		return fail("bad_request")
	}
	api, oe := s.gitLabReadAPI(a.Provider)
	if oe != nil {
		return nil, oe
	}
	groups, truncated, err := api.AllGroups(ctx)
	if err != nil {
		return nil, apiFail(err)
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].FullPath < groups[j].FullPath })
	snap := s.Registry.Snapshot()
	rows := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		rows = append(rows, map[string]any{"path": g.FullPath, "name": g.Name, "id": g.ID,
			"tool_created": groupRecordIndex(&snap, a.Provider, g.FullPath, g.ID) >= 0, "registered_projects": registeredInGroup(&snap, g.FullPath)})
	}
	return map[string]any{"provider": a.Provider, "groups": rows, "truncated": truncated}, nil
}

// ---------- describe_group (docs/53) ----------

// describeGroupHandler reads one group live. state: ok (the group is at path;
// a recorded group also has the recorded id), missing (404, a redirect or
// another full path for a group without a record), changed (a record of this
// path or of the live id whose id or path differs), unknown (any other
// failure, also of a count). tool_created says a record of this group exists
// (the one the state was judged against). name and the counts mean something
// only for ok. The path is used in a URL only after ValidGroupPath (LiveGroup
// checks it again and escapes it). docs/55 (X-D3): an ok group that is not
// capped also carries projects and subgroups (full paths read from the same
// list requests, at most 99 each) and inventory_incomplete (a counted entry
// whose path was skipped); otherwise none of the three.
func (s *Server) describeGroupHandler(ctx context.Context, raw json.RawMessage) (any, *OpError) {
	var a providerGroupArgs
	if !decodeStrict(raw, &a, describeGroupKeys) || !registrymsg.ValidProviderID(a.Provider) || !registrymsg.ValidGroupPath(a.Path) {
		return fail("bad_request")
	}
	api, oe := s.gitLabReadAPI(a.Provider)
	if oe != nil {
		return nil, oe
	}
	snap := s.Registry.Snapshot()
	var rec *CreatedGroup
	for i, g := range snap.Groups {
		if g.Provider == a.Provider && g.Path == a.Path { // exact
			rec = &snap.Groups[i]
		}
	}
	row := map[string]any{"path": a.Path, "name": "", "id": int64(0), "state": "unknown", "tool_created": false,
		"registered_projects": registeredInGroup(&snap, a.Path), "project_count": 0, "subgroup_count": 0, "capped": false}
	live, err := api.LiveGroup(ctx, a.Path)
	if err == nil && rec == nil {
		for i, g := range snap.Groups {
			if g.Provider == a.Provider && g.ID == live.ID {
				rec = &snap.Groups[i]
			}
		}
	}
	if rec != nil {
		row["tool_created"], row["id"] = true, rec.ID
	}
	switch {
	case errors.Is(err, ErrNotFound) || (isRedirect(err) && rec == nil):
		row["state"] = "missing"
		return row, nil
	case isRedirect(err):
		row["state"] = "changed"
		return row, nil
	case err != nil:
		return row, nil
	}
	row["id"] = live.ID
	switch {
	case rec != nil && (live.ID != rec.ID || live.FullPath != rec.Path || rec.Path != a.Path):
		row["state"] = "changed"
		return row, nil
	case live.FullPath != a.Path:
		// GitLab answered with another full path (case): not a group at
		// exactly this path
		row["state"], row["id"] = "missing", int64(0)
		return row, nil
	}
	inv, err := api.GroupCounts(ctx, live.ID)
	if err != nil {
		return row, nil
	}
	row["state"], row["name"], row["project_count"], row["subgroup_count"], row["capped"] = "ok", live.Name, inv.Projects, inv.Subgroups, inv.Capped
	if !inv.Capped {
		// docs/55 (X-D3): what a delete takes with the group, only paths
		// inside it (GroupCounts has applied our path rules)
		projects, pOK := pathsInside(inv.ProjectPaths, a.Path)
		subgroups, sOK := pathsInside(inv.SubgroupPaths, a.Path)
		row["projects"], row["subgroups"], row["inventory_incomplete"] = projects, subgroups, inv.Incomplete || !pOK || !sOK
	}
	return row, nil
}

// pathsInside keeps the paths that lie inside the group at path (exact
// prefix, as GitLab wrote them; at most maxGroupInventory) and reports whether
// it kept them all.
func pathsInside(paths []string, path string) ([]string, bool) {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if strings.HasPrefix(p, path+"/") && len(out) < maxGroupInventory {
			out = append(out, p)
		}
	}
	return out, len(out) == len(paths)
}

func isRedirect(err error) bool {
	switch ErrStatus(err) {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// ---------- delete_group ----------

type deleteGroupArgs struct {
	ID          string `json:"id"` // the provider id (subject of the signed change)
	GroupPath   string `json:"group_path"`
	GroupID     string `json:"group_id"`
	ConfirmName string `json:"confirm_name"`
	// docs/55: the counts the signer saw (registrymsg.ValidExpectedCount)
	ExpectedProjects  string             `json:"expected_projects"`
	ExpectedSubgroups string             `json:"expected_subgroups"`
	Change            string             `json:"change"`
	Request           string             `json:"request"`
	Issued            string             `json:"issued"`
	Signature         *signing.Signature `json:"signature"`
}

// deleteGroupCode applies every registry rule of delete_group. Pure: no I/O.
// The arguments have passed their shape rules. It returns the target group
// (the record when there is one of exactly this provider, path and id; else
// the signed path and id), whether it is recorded, and "" or the refusal code.
// docs/53: a group without a record may be deleted too; its typed name must
// then be the FULL path (a recorded group: its last segment, as before).
// docs/55: with contents (signed counts not both 0) the typed name is the
// FULL path in every case.
func deleteGroupCode(reg *Registry, a deleteGroupArgs) (CreatedGroup, bool, string) {
	i := findProvider(reg, a.ID)
	if i < 0 {
		return CreatedGroup{}, false, "provider_unknown"
	}
	if reg.Providers[i].Kind != "gitlab" {
		return CreatedGroup{}, false, "not_supported_for_provider"
	}
	id, err := strconv.ParseInt(a.GroupID, 10, 64)
	if err != nil || id <= 0 {
		return CreatedGroup{}, false, "bad_request"
	}
	np, ns, ok := expectedCounts(a)
	if !ok {
		return CreatedGroup{}, false, "bad_request"
	}
	target, recorded := CreatedGroup{Provider: a.ID, Path: a.GroupPath, ID: id}, false
	want := a.GroupPath // the full path, exactly
	if j := groupRecordIndex(reg, a.ID, a.GroupPath, id); j >= 0 {
		target, recorded = reg.Groups[j], true
		if np+ns == 0 {
			want = target.Path[strings.LastIndexByte(target.Path, '/')+1:] // the record's last segment, exactly
		}
	}
	if a.ConfirmName != want {
		return target, recorded, "confirm_mismatch"
	}
	// a registered project's remote inside the group (any provider, case
	// folded: the conservative reading)
	if registeredInGroup(reg, target.Path) > 0 {
		return target, recorded, "group_in_use"
	}
	return target, recorded, ""
}

// expectedCounts parses the signed counts of delete_group (0..99 each).
func expectedCounts(a deleteGroupArgs) (projects, subgroups int, ok bool) {
	if !registrymsg.ValidExpectedCount(a.ExpectedProjects) || !registrymsg.ValidExpectedCount(a.ExpectedSubgroups) {
		return 0, 0, false
	}
	p, err1 := strconv.Atoi(a.ExpectedProjects)
	s, err2 := strconv.Atoi(a.ExpectedSubgroups)
	return p, s, err1 == nil && err2 == nil
}

// allowDeleteGroup spends one slot of the hourly cap (fail closed without one).
func (s *Server) allowDeleteGroup() bool {
	return s.State.DeleteGroup != nil && s.State.DeleteGroup.Allow()
}

// deleteGroupFailure maps the error of the DELETE that was attempted: not
// sent / refused: nothing changed; anything else: UNCERTAIN.
func (s *Server) deleteGroupFailure(err error) *OpError {
	switch {
	case deleteNotSent(err):
		return apiFail(err)
	case refusedDelete(err):
		if ErrCode(err) == CodeProviderRateLimited {
			return fail1("provider_rate_limited")
		}
		s.logf("delete_group: the provider refused the request")
		return fail1("remove_refused")
	}
	s.logf("delete_group: outcome unknown (nothing is retried)")
	return fail1("delete_group_partial")
}

func (s *Server) deleteGroupHandler(ctx context.Context, raw json.RawMessage) (res any, oe *OpError) {
	var a deleteGroupArgs
	if !decodeStrict(raw, &a, deleteGroupKeys) {
		return fail("bad_request")
	}
	if s.Registry.Err() != nil {
		return fail("registry_unavailable")
	}
	fields := map[string]any{"group_path": a.GroupPath, "group_id": a.GroupID, "confirm_name": a.ConfirmName,
		"expected_projects": a.ExpectedProjects, "expected_subgroups": a.ExpectedSubgroups}
	shape := func() *OpError {
		if !registrymsg.ValidProviderID(a.ID) || !registrymsg.ValidGroupPath(a.GroupPath) || !registrymsg.ValidRemoteID(a.GroupID) ||
			!registrymsg.ValidGroupPath(a.ConfirmName) || !registrymsg.ValidExpectedCount(a.ExpectedProjects) ||
			!registrymsg.ValidExpectedCount(a.ExpectedSubgroups) {
			return fail1("bad_request")
		}
		reg := s.Registry.Snapshot()
		if _, _, code := deleteGroupCode(&reg, a); code != "" {
			return fail1(code)
		}
		return nil
	}
	if oe := s.verifySignedShape(registrymsg.ActionDeleteGroup, a.ID, fields, a.Change, a.Request, a.Issued, a.Signature, shape); oe != nil {
		return nil, oe
	}
	// From here on the request ID is consumed.
	lk := groupLockKey(a.ID, a.GroupPath)
	if !s.lockName(lk) {
		return fail("busy")
	}
	defer s.unlockName(lk)
	snap := s.Registry.Snapshot()
	rec, recorded, code := deleteGroupCode(&snap, a)
	if code != "" {
		return fail(code)
	}
	api, oe := s.apiFor(a.ID) // ONE instance: the live handle belongs to it
	if oe != nil {
		return nil, oe
	}
	g, err := api.LiveGroup(ctx, rec.Path)
	if err != nil {
		if errors.Is(err, ErrNotFound) || isRedirect(err) {
			return fail("remote_changed")
		}
		return nil, apiFail(err)
	}
	if g.ID != rec.ID || g.FullPath != rec.Path {
		return fail("remote_changed")
	}
	inv, err := api.GroupCounts(ctx, g.ID)
	if err != nil {
		return nil, apiFail(err)
	}
	// docs/55: only what the signer saw is deleted. A capped list (or 100
	// projects or more) cannot be bounded exactly; any other count than the
	// signed one means the group changed since. Nothing is sent then.
	np, ns, _ := expectedCounts(a) // valid: the shape stage passed
	if inv.Capped || inv.Projects >= apiPerPage || inv.Subgroups >= apiPerPage {
		return fail("group_too_large")
	}
	if inv.Projects != np || inv.Subgroups != ns {
		return fail("group_changed")
	}
	// The quota is spent only now, right before the first (and only) write.
	if !s.allowDeleteGroup() {
		return fail("rate_limited")
	}
	sent := false
	defer func() {
		if rec := recover(); rec != nil {
			s.logf("delete_group: panic type=%T", rec) // never the value
			if sent {
				res, oe = nil, fail1("delete_group_partial")
			} else {
				res, oe = nil, fail1("internal_error")
			}
		}
	}()
	sent = true
	if err := api.DeleteGroup(ctx, g); err != nil {
		return nil, s.deleteGroupFailure(err)
	}
	if !recorded {
		// docs/53: no record of this group, the registry is not written
		s.logf("delete_group: GitLab accepted the deletion of one group without a record")
		return map[string]any{"group": rec.Path, "state": "requested", "deleted_projects": np, "deleted_subgroups": ns}, nil
	}
	err = s.Registry.Update(func(r *Registry) error {
		i := groupRecordIndex(r, rec.Provider, rec.Path, rec.ID)
		if i < 0 {
			return opCodeErr("not_created_by_tool")
		}
		r.Groups = append(append([]CreatedGroup(nil), r.Groups[:i]...), r.Groups[i+1:]...)
		return nil
	})
	if err != nil {
		now := s.Registry.Snapshot()
		if groupRecordIndex(&now, rec.Provider, rec.Path, rec.ID) < 0 && s.Registry.Err() == nil {
			s.logf("delete_group: the registry file was written but its directory fsync failed")
		} else {
			s.logf("delete_group: the delete was accepted by the provider, the record could not be removed")
			return nil, fail1("delete_group_partial")
		}
	}
	s.logf("delete_group: GitLab accepted the deletion of one recorded group")
	return map[string]any{"group": rec.Path, "state": "requested", "deleted_projects": np, "deleted_subgroups": ns}, nil
}
