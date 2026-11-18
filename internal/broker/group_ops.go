package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"aigate/internal/approval/signing"
	"aigate/internal/registrymsg"
)

// docs/52: the GitLab groups this tool created.
//
//	create_group         (providers_ops.go) records the group it made
//	list_created_groups  read: the records of one provider, each read live
//	delete_group         signed: deletes ONE recorded, EMPTY group
//
// delete_group follows delete_remote_repo exactly: strict args -> registry
// usable -> the shape stage (everything the request and the registry alone
// decide: provider, argument shapes, the record, the typed name, a registered
// project inside the group; a refusal here burns NO request ID) -> signature,
// signed change, request ID consumed -> lock (provider + group path,
// try-lock) -> the registry again -> live checks (the group at the recorded
// path has the recorded id; its project and subgroup lists are both empty and
// not capped) -> the hourly limit spent right before the write -> ONE DELETE
// /groups/{id}, never retried -> the record removed.
//
// An error after the DELETE may have left (timeout, 5xx, a status that is not
// 202, transport, a panic) or a record that cannot be removed afterwards is an
// UNCERTAIN outcome (delete_group_partial): the registry is not touched,
// nothing is retried. A refusal by GitLab (400/401/403/404/409/422, 429)
// deleted nothing (remove_refused / provider_rate_limited). The token is the
// provider's own token_ref token; the ops take no token argument. Nothing
// GitLab says is logged or returned.

// defaultDeleteGroupPerHour is limits.delete_group_per_hour when absent.
const defaultDeleteGroupPerHour = 5

// createGroupUntrackedLog is the one log line of a group that was created but
// whose record could not be written (no path, no id in it).
const createGroupUntrackedLog = "create_group: the group was created, its record could not be written (it cannot be deleted by this tool)"

var (
	listCreatedGroupsKeys = []string{"provider"}
	deleteGroupKeys       = []string{"id", "group_path", "group_id", "confirm_name", "change", "request", "issued", "signature"}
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
		np, ns, capped, err := api.GroupCounts(ctx, g.ID)
		if err != nil {
			continue
		}
		row["state"], row["name"], row["project_count"], row["subgroup_count"], row["capped"] = "ok", live.Name, np, ns, capped
	}
	return map[string]any{"provider": a.Provider, "groups": rows}, nil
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
	ID          string             `json:"id"` // the provider id (subject of the signed change)
	GroupPath   string             `json:"group_path"`
	GroupID     string             `json:"group_id"`
	ConfirmName string             `json:"confirm_name"`
	Change      string             `json:"change"`
	Request     string             `json:"request"`
	Issued      string             `json:"issued"`
	Signature   *signing.Signature `json:"signature"`
}

// deleteGroupCode applies every registry rule of delete_group. Pure: no I/O.
// The arguments have passed their shape rules. It returns the record and ""
// or the refusal code.
func deleteGroupCode(reg *Registry, a deleteGroupArgs) (CreatedGroup, string) {
	i := findProvider(reg, a.ID)
	if i < 0 {
		return CreatedGroup{}, "provider_unknown"
	}
	if reg.Providers[i].Kind != "gitlab" {
		return CreatedGroup{}, "not_supported_for_provider"
	}
	id, err := strconv.ParseInt(a.GroupID, 10, 64)
	if err != nil {
		return CreatedGroup{}, "bad_request"
	}
	j := groupRecordIndex(reg, a.ID, a.GroupPath, id)
	if j < 0 {
		return CreatedGroup{}, "not_created_by_tool"
	}
	rec := reg.Groups[j]
	// the typed name is compared with the RECORD's last segment, exactly
	if rec.Path[strings.LastIndexByte(rec.Path, '/')+1:] != a.ConfirmName {
		return rec, "confirm_mismatch"
	}
	// a registered project's remote inside the group (any provider, case
	// folded: the conservative reading)
	prefix := rec.Path + "/"
	for _, p := range reg.Projects {
		if p.Remote != nil && strings.HasPrefix(strings.ToLower(p.Remote.Path), prefix) {
			return rec, "group_in_use"
		}
	}
	return rec, ""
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
	fields := map[string]any{"group_path": a.GroupPath, "group_id": a.GroupID, "confirm_name": a.ConfirmName}
	shape := func() *OpError {
		if !registrymsg.ValidProviderID(a.ID) || !registrymsg.ValidGroupPath(a.GroupPath) || !registrymsg.ValidRemoteID(a.GroupID) ||
			!registrymsg.ValidName(a.ConfirmName) {
			return fail1("bad_request")
		}
		reg := s.Registry.Snapshot()
		if _, code := deleteGroupCode(&reg, a); code != "" {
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
	rec, code := deleteGroupCode(&snap, a)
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
	np, ns, capped, err := api.GroupCounts(ctx, g.ID)
	if err != nil {
		return nil, apiFail(err)
	}
	if np > 0 || ns > 0 || capped {
		return fail("group_not_empty")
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
	return map[string]any{"group": rec.Path, "state": "requested"}, nil
}
