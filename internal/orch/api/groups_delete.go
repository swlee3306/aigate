package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"aigate/internal/approval/signing"
	"aigate/internal/orch/broker"
	"aigate/internal/orch/store"
	"aigate/internal/registrymsg"
)

// docs/52 (G-D7): the GitLab groups this tool created. Three endpoints, thin
// like the others: orchd reads the broker, builds the signing message (propose
// stores nothing), recomputes every signed value at apply and forwards the
// signed change to the broker, which verifies the signature and does the
// GitLab and registry work. Nothing the broker or GitLab said is shown: fixed
// sentences only.
//
//	GET  /api/v1/providers/{id}/created-groups                 the broker's list_created_groups (read tier)
//	POST /api/v1/providers/{id}/created-groups/delete/propose  {path, confirm_name}
//	POST /api/v1/providers/{id}/created-groups/delete/apply    {path, confirm_name, change, request, issued, signature}
//
// docs/53 (the groups panel) adds two reads and generalizes the delete to any
// empty group; the created-groups/delete/* routes stay as aliases of the same
// handlers:
//
//	GET  /api/v1/providers/{id}/groups/overview         the broker's list_provider_groups (read tier)
//	GET  /api/v1/providers/{id}/groups/describe?path=   the broker's describe_group (read tier)
//	POST /api/v1/providers/{id}/groups/delete/propose   {path, confirm_name}
//	POST /api/v1/providers/{id}/groups/delete/apply     {path, confirm_name, change, request, issued, signature}
//
// The signed fields are recomputed by the server from the broker's live read
// of the group (describe_group: group_path, group_id, and docs/55: the LIVE
// counts expected_projects / expected_subgroups) and the typed name: a group
// that is not ok, too large (capped, 100 or more), or holds a registered
// project, and a typed name that is not the record's last segment (an empty
// group this tool created) or the full path (any other group, and every group
// with contents), are refused before anything is signed (and again at apply,
// before anything is sent). The client never sends counts; counts that
// changed since the proposal give another change (change_mismatch).
//
// docs/56 (Y-D4): the registered projects of the provider inside the group no
// longer refuse the delete: describe_group lists them, orchd checks the list
// against its own registry read, refuses a busy one (projectBusy) or one whose
// local files removeLocal would not take (localPlan) before anything is
// signed, and signs their count and hash. After the broker's ok with exactly
// those ids (it removed their rows with the group record), orchd removes each
// one's clone and key folder through removeLocal. No local file is touched on
// a refusal, a failure or an unknown outcome.

// DeleteGroupPerActorHour caps delete_group applies per actor (G-D7; the
// broker has its own broker-wide cap).
const DeleteGroupPerActorHour = 5

const maxCreatedGroupRows = 200

var (
	errGroupNotTracked = apiErr(http.StatusConflict, "not_created_by_tool", "이 도구가 만든 그룹의 기록이 없어 지울 수 없습니다. 기록이 없는 그룹은 GitLab에서 직접 지우세요. 변경 없음")
	errGroupChanged    = apiErr(http.StatusConflict, "remote_changed", "GitLab의 그룹이 기록과 다릅니다(이미 지워짐, 경로 변경, 다시 만듦 등). 아무것도 지우지 않았습니다. 목록을 다시 읽으세요")
	errGroupNotEmpty   = apiErr(http.StatusConflict, "group_not_empty", "그룹 안에 프로젝트나 하위 그룹이 있어 지울 수 없습니다. 이 도구는 비어 있는 그룹만 지웁니다. 변경 없음")
	// an older broker (describe_group without the registered list): the
	// docs/53 rule, any registered project inside refuses
	errGroupInUse           = apiErr(http.StatusConflict, "group_in_use", "등록된 프로젝트의 원격 저장소가 이 그룹 안에 있어 지울 수 없습니다. 변경 없음")
	errGroupConfirmMismatch = apiErr(http.StatusBadRequest, "confirm_mismatch", "입력한 그룹 이름이 그룹 경로의 마지막 이름과 글자 그대로 같지 않습니다. 변경 없음")
	errGroupStateUnknown    = apiErr(http.StatusBadGateway, "provider_unreachable", "GitLab에서 그룹의 현재 상태를 읽지 못했습니다. 잠시 후 다시 시도하세요. 변경 없음")
	errGroupDeletePartial   = apiErr(http.StatusGatewayTimeout, "delete_group_partial", "그룹 삭제 요청의 결과를 알 수 없거나, 삭제가 받아들여진 뒤 기록을 지우지 못했습니다. 자동으로 다시 시도하지 않았습니다. GitLab 화면과 목록을 확인한 뒤 판단하세요")
	errGroupDeleteUnknown   = apiErr(http.StatusGatewayTimeout, "outcome_unknown", "그룹이 지워졌는지 알 수 없습니다. 자동으로 다시 시도하지 않았습니다. GitLab 화면과 목록을 다시 읽어 확인하세요")
	errGroupDeleteLimited   = apiErr(http.StatusTooManyRequests, "delete_rate_limited", "서버 전체의 그룹 삭제 횟수 한도(시간당)에 도달했습니다. 나중에 다시 시도하세요. 변경 없음")
	errGroupBusy            = apiErr(http.StatusConflict, "busy", "같은 그룹에 대한 다른 변경이 진행 중입니다. 잠시 후 다시 시도하세요. 변경 없음")
	errGroupRefused         = apiErr(http.StatusBadGateway, "remove_refused", "GitLab이 그룹 삭제 요청을 받아들이지 않아 아무것도 지우지 않았습니다. 토큰 권한과 GitLab 설정을 확인하세요")
	errGroupNotGitLab       = apiErr(http.StatusBadRequest, "not_supported_for_provider", "GitLab 제공자에서만 그룹을 보고 관리할 수 있습니다. 변경 없음")
	// docs/53: a group this tool did not create
	errGroupConfirmPath = apiErr(http.StatusBadRequest, "confirm_mismatch", "입력한 값이 그룹의 전체 경로와 글자 그대로 같지 않습니다. 이 도구가 만들지 않은 그룹은 전체 경로(예: team/sub)를 입력해야 합니다. 변경 없음")
	errGroupNotFound    = apiErr(http.StatusNotFound, "not_found", "GitLab에 그 경로의 그룹이 없습니다(이미 지워졌거나 경로가 바뀌었을 수 있음). 아무것도 지우지 않았습니다. 목록을 다시 읽으세요")
	// docs/55: a group with its contents
	errGroupConfirmFull     = apiErr(http.StatusBadRequest, "confirm_mismatch", "입력한 값이 그룹의 전체 경로와 글자 그대로 같지 않습니다. 안의 프로젝트나 하위 그룹까지 지울 때는 전체 경로(예: team/sub)를 입력해야 합니다. 변경 없음")
	errGroupTooLarge        = apiErr(http.StatusConflict, "group_too_large", "그룹 안의 프로젝트나 하위 그룹이 100개 이상이라 이 도구로는 지울 수 없습니다. 변경 없음")
	errGroupContentsChanged = apiErr(http.StatusConflict, "group_changed", "승인한 뒤 그룹 안의 프로젝트나 하위 그룹 수, 또는 이 서버에 등록된 그룹 안의 프로젝트가 바뀌어 아무것도 지우지 않았습니다. 목록을 다시 읽은 뒤 다시 승인하세요")
	// docs/56: registered projects inside the group
	errGroupInUseForeign = apiErr(http.StatusConflict, "group_in_use", "다른 제공자에 등록된 프로젝트가 같은 경로에 있어 지울 수 없습니다. 변경 없음")
	errGroupRegChanged   = apiErr(http.StatusConflict, "group_changed", "이 서버에 등록된 그룹 안의 프로젝트가 GitLab의 그룹 내용과 맞지 않거나 읽는 사이에 바뀌었습니다(GitLab에서 이미 지워진 프로젝트가 등록돼 있을 수 있습니다). 아무것도 지우지 않았습니다. 목록을 다시 읽으세요")
	errGroupProjectBusy  = apiErr(http.StatusConflict, "busy", "그룹 안의 등록된 프로젝트에 대기 중이거나 실행 중인 작업, 복제 또는 제출이 있어 지울 수 없습니다. 작업이 끝나거나 취소된 뒤 다시 시도하세요. 변경 없음")
)

// maxGroupContents is the most projects (or subgroups) a deletable group
// holds: the signed counts are 0..99 (registrymsg.ValidExpectedCount).
const maxGroupContents = 99

// docs/53: bounds of the panel's broker replies (five pages of 100 groups; a
// count of registered projects no registry can exceed).
const (
	maxProviderGroupRows = 500
	maxRegisteredInGroup = 100000
)

// CreatedGroupView is one record of a group this tool created, with its live
// state (ok, missing, changed, unknown). Counts and capped mean something only
// for ok; capped: a list filled its page (the group is then treated as not
// empty).
type CreatedGroupView struct {
	Path          string `json:"path"`
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	CreatedAt     string `json:"created_at"`
	State         string `json:"state"`
	ProjectCount  int    `json:"project_count"`
	SubgroupCount int    `json:"subgroup_count"`
	Capped        bool   `json:"capped"`
}

// createdGroupView re-bounds a broker row; false when it is not a plausible one.
func createdGroupView(g broker.CreatedGroupRow) (CreatedGroupView, bool) {
	switch g.State {
	case "ok", "missing", "changed", "unknown":
	default:
		return CreatedGroupView{}, false
	}
	if !registrymsg.ValidGroupPath(g.Path) || !registrymsg.ValidRemoteID(strconv.FormatInt(g.ID, 10)) || len(g.Name) > maxNameBytes ||
		hostileText(g.Name) || g.ProjectCount < 0 || g.SubgroupCount < 0 || g.ProjectCount > 1000 || g.SubgroupCount > 1000 {
		return CreatedGroupView{}, false
	}
	if t, err := time.Parse(registryTimeFormat, g.CreatedAt); err != nil || t.Format(registryTimeFormat) != g.CreatedAt {
		return CreatedGroupView{}, false
	}
	return CreatedGroupView(g), true
}

// readCreatedGroups asks the broker for the provider's records (each read
// live at GitLab: one slot of the actor's group-read bucket, given back when
// the broker provably did nothing).
func (h *handler) readCreatedGroups(ctx context.Context, actor, provider string) ([]CreatedGroupView, error) {
	if h.broker == nil || h.broker.Socket == "" {
		return nil, errBrokerUnavailable
	}
	slotAt := h.clock()
	if !h.groupsReadLimit.take(actor, slotAt) {
		return nil, errProjRateLimited
	}
	l, oerr := h.broker.CreatedGroups(ctx, provider)
	if oerr != nil {
		if oerr.Unsent || oerr.Code == "busy" || oerr.Code == "forbidden" {
			h.groupsReadLimit.refund(actor, slotAt)
		}
		if oerr.Code == "not_supported_for_provider" {
			return nil, errGroupNotGitLab
		}
		return nil, w3cBrokerError("", oerr, false)
	}
	if l.Provider != provider || len(l.Groups) > maxCreatedGroupRows {
		return nil, errProjBrokerBad
	}
	out := make([]CreatedGroupView, 0, len(l.Groups))
	for _, g := range l.Groups {
		v, ok := createdGroupView(g)
		if !ok {
			return nil, errProjBrokerBad
		}
		out = append(out, v)
	}
	return out, nil
}

// createdGroups is GET /api/v1/providers/{id}/created-groups.
func (h *handler) createdGroups(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !registrymsg.ValidProviderID(id) {
		writeErr(w, errProjBadBody)
		return
	}
	groups, err := h.readCreatedGroups(r.Context(), store.ActorFrom(r.Context()), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"provider": id, "groups": groups})
}

// ProviderGroupView is one row of GET .../groups/overview (docs/53).
type ProviderGroupView struct {
	Path               string `json:"path"`
	Name               string `json:"name"`
	ID                 int64  `json:"id"`
	ToolCreated        bool   `json:"tool_created"`
	RegisteredProjects int    `json:"registered_projects"`
}

// GroupDescView is GET .../groups/describe and the `group` of a delete
// proposal (docs/53). name and the counts mean something only for ok.
// docs/55: projects, subgroups and inventory_incomplete are present only for
// an ok group that is not capped (when the broker sends them).
type GroupDescView struct {
	Path                string    `json:"path"`
	Name                string    `json:"name"`
	ID                  int64     `json:"id"`
	State               string    `json:"state"`
	ToolCreated         bool      `json:"tool_created"`
	RegisteredProjects  int       `json:"registered_projects"`
	ProjectCount        int       `json:"project_count"`
	SubgroupCount       int       `json:"subgroup_count"`
	Capped              bool      `json:"capped"`
	Projects            *[]string `json:"projects,omitempty"`
	Subgroups           *[]string `json:"subgroups,omitempty"`
	InventoryIncomplete *bool     `json:"inventory_incomplete,omitempty"`
	// docs/56 (Y-D3): only for an ok group (when the broker sends them)
	Registered        *[]broker.GroupRegistered `json:"registered,omitempty"`
	RegisteredForeign *bool                     `json:"registered_foreign,omitempty"`
}

// groupDescView re-bounds a describe_group reply for path; false when it is
// not a plausible one.
func groupDescView(d broker.GroupDescription, path string) (GroupDescView, bool) {
	switch d.State {
	case "ok", "missing", "changed", "unknown":
	default:
		return GroupDescView{}, false
	}
	idOK := registrymsg.ValidRemoteID(strconv.FormatInt(d.ID, 10))
	if d.Path != path || (!idOK && (d.ID != 0 || d.State == "ok")) || len(d.Name) > maxNameBytes || hostileText(d.Name) ||
		d.ProjectCount < 0 || d.SubgroupCount < 0 || d.ProjectCount > 1000 || d.SubgroupCount > 1000 ||
		d.RegisteredProjects < 0 || d.RegisteredProjects > maxRegisteredInGroup {
		return GroupDescView{}, false
	}
	if !groupInventoryOK(d, path) || !groupRegisteredOK(d, path) {
		return GroupDescView{}, false
	}
	return GroupDescView(d), true
}

// groupRegisteredOK re-bounds the docs/56 list of a describe_group reply: both
// or none; only for an ok group; each a project id with a remote path inside
// the group (case folded, as the broker reads it); strictly ascending ids; at
// most 99; as many as registered_projects (capped at 99) without a foreign
// row, fewer with one.
func groupRegisteredOK(d broker.GroupDescription, path string) bool {
	if d.Registered == nil && d.RegisteredForeign == nil {
		return true
	}
	if d.Registered == nil || d.RegisteredForeign == nil || d.State != "ok" {
		return false
	}
	rows := *d.Registered
	if len(rows) > maxGroupContents || len(rows) > d.RegisteredProjects {
		return false
	}
	if !*d.RegisteredForeign && len(rows) != min(d.RegisteredProjects, maxGroupContents) {
		return false
	}
	if *d.RegisteredForeign && len(rows) == d.RegisteredProjects {
		return false
	}
	prefix := strings.ToLower(path) + "/"
	for i, r := range rows {
		if !registrymsg.ValidSubject(r.ID) || !registrymsg.ValidRemotePath(r.RemotePath) || !strings.HasPrefix(strings.ToLower(r.RemotePath), prefix) ||
			(i > 0 && rows[i-1].ID >= r.ID) {
			return false
		}
	}
	return true
}

// groupInventoryOK re-bounds the docs/55 lists of a describe_group reply:
// all three or none; only for an ok group that is not capped; each path
// inside the group and of our path rules (a project: a GitLab remote path, a
// subgroup: a group path), at most 99 and no more than the count; as many as
// the count unless inventory_incomplete.
func groupInventoryOK(d broker.GroupDescription, path string) bool {
	if d.Projects == nil && d.Subgroups == nil && d.InventoryIncomplete == nil {
		return true
	}
	if d.Projects == nil || d.Subgroups == nil || d.InventoryIncomplete == nil || d.State != "ok" || d.Capped {
		return false
	}
	list := func(paths []string, count int, valid func(string) bool) bool {
		if len(paths) > maxGroupContents || len(paths) > count || (!*d.InventoryIncomplete && len(paths) != count) {
			return false
		}
		for _, p := range paths {
			if !strings.HasPrefix(p, path+"/") || !valid(p) {
				return false
			}
		}
		return true
	}
	return list(*d.Projects, d.ProjectCount, func(p string) bool { return registrymsg.ValidRemotePathForKind("gitlab", p) }) &&
		list(*d.Subgroups, d.SubgroupCount, registrymsg.ValidGroupPath)
}

// groupReadError maps a broker failure of the panel's reads (one slot of the
// actor's group-read bucket, given back when the broker provably did nothing).
func (h *handler) groupReadError(actor string, slotAt time.Time, oerr *broker.OpError) error {
	if oerr.Unsent || oerr.Code == "busy" || oerr.Code == "forbidden" {
		h.groupsReadLimit.refund(actor, slotAt)
	}
	if oerr.Code == "not_supported_for_provider" {
		return errGroupNotGitLab
	}
	return w3cBrokerError("", oerr, false)
}

// readGroupDescription asks the broker to read one group live.
func (h *handler) readGroupDescription(ctx context.Context, actor, provider, path string) (GroupDescView, error) {
	if h.broker == nil || h.broker.Socket == "" {
		return GroupDescView{}, errBrokerUnavailable
	}
	slotAt := h.clock()
	if !h.groupsReadLimit.take(actor, slotAt) {
		return GroupDescView{}, errProjRateLimited
	}
	d, oerr := h.broker.DescribeGroup(ctx, provider, path)
	if oerr != nil {
		return GroupDescView{}, h.groupReadError(actor, slotAt, oerr)
	}
	v, ok := groupDescView(*d, path)
	if !ok {
		return GroupDescView{}, errProjBrokerBad
	}
	return v, nil
}

// groupsOverview is GET /api/v1/providers/{id}/groups/overview: every group
// the provider's token can see (docs/53).
func (h *handler) groupsOverview(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !registrymsg.ValidProviderID(id) {
		writeErr(w, errProjBadBody)
		return
	}
	if h.broker == nil || h.broker.Socket == "" {
		writeErr(w, errBrokerUnavailable)
		return
	}
	actor := store.ActorFrom(r.Context())
	slotAt := h.clock()
	if !h.groupsReadLimit.take(actor, slotAt) {
		writeErr(w, errProjRateLimited)
		return
	}
	l, oerr := h.broker.ProviderGroups(r.Context(), id)
	if oerr != nil {
		writeErr(w, h.groupReadError(actor, slotAt, oerr))
		return
	}
	if l.Provider != id || len(l.Groups) > maxProviderGroupRows {
		writeErr(w, errProjBrokerBad)
		return
	}
	out := make([]ProviderGroupView, 0, len(l.Groups))
	for _, g := range l.Groups {
		if !registrymsg.ValidGroupPath(g.Path) || !registrymsg.ValidRemoteID(strconv.FormatInt(g.ID, 10)) || g.Name == "" || len(g.Name) > maxNameBytes ||
			hostileText(g.Name) || g.RegisteredProjects < 0 || g.RegisteredProjects > maxRegisteredInGroup {
			writeErr(w, errProjBrokerBad)
			return
		}
		out = append(out, ProviderGroupView(g))
	}
	writeJSON(w, http.StatusOK, map[string]any{"provider": id, "groups": out, "truncated": l.Truncated})
}

// groupsDescribe is GET /api/v1/providers/{id}/groups/describe?path=: one
// group read live (docs/53). The query is exactly one path, a group path.
func (h *handler) groupsDescribe(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	q := r.URL.Query()
	if !registrymsg.ValidProviderID(id) || len(q) != 1 || len(q["path"]) != 1 || !registrymsg.ValidGroupPath(q.Get("path")) {
		writeErr(w, errProjBadBody)
		return
	}
	v, err := h.readGroupDescription(r.Context(), store.ActorFrom(r.Context()), id, q.Get("path"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// groupDelRequest is the body of propose (no signature members) and apply.
type groupDelRequest struct {
	path, confirm string
	top           map[string]json.RawMessage
}

func readGroupDelBody(w http.ResponseWriter, r *http.Request, apply bool) (groupDelRequest, error) {
	raw, err := readProjectsBody(w, r)
	if err != nil {
		return groupDelRequest{}, err
	}
	keys := []string{"path", "confirm_name"}
	if apply {
		keys = append(keys, "change", "request", "issued", "signature")
	}
	top, ok := objectKeys(raw, keys...)
	if !ok {
		return groupDelRequest{}, errProjBadBody
	}
	if apply {
		if sg, has := top["signature"]; !has || bytes.Equal(bytes.TrimSpace(sg), []byte("null")) {
			return groupDelRequest{}, errProjNotSigned
		}
	}
	for _, k := range keys {
		if _, has := top[k]; !has {
			return groupDelRequest{}, errProjBadBody
		}
	}
	path, ok1 := rawString(top["path"])
	confirm, ok2 := rawString(top["confirm_name"])
	if !ok1 || !ok2 || !registrymsg.ValidGroupPath(path) || hostileText(confirm) || len(confirm) > maxNameBytes {
		return groupDelRequest{}, errProjBadBody
	}
	if !registrymsg.ValidGroupPath(confirm) { // one segment or a full path (docs/53)
		return groupDelRequest{}, errGroupConfirmMismatch
	}
	return groupDelRequest{path: path, confirm: confirm, top: top}, nil
}

// groupRegLocal is a registered project a group delete takes: its id and the
// registry path of its clone (read before the broker call, never from a reply).
type groupRegLocal struct{ id, path string }

// groupDelChecks is everything orchd can check before anything is signed or
// sent: the group read live (state ok, not capped, under 100 projects and
// subgroups), the typed name (the last segment of an empty group this tool
// created, else the full path: docs/53, docs/55), and no registered project
// inside the group (the broker's rules; it still decides). It returns the
// group and the signed fields, with the LIVE counts as expected_projects /
// expected_subgroups (docs/55 X-D4). docs/56: with a broker that lists the
// registered projects, those of this provider are taken along (returned with
// their registry paths, and signed as expected_registered /
// registered_sha256) unless busy or not removable; another provider's row
// refuses.
func (h *handler) groupDelChecks(ctx context.Context, actor, provider string, q groupDelRequest) (GroupDescView, map[string]any, []groupRegLocal, error) {
	none := func(err error) (GroupDescView, map[string]any, []groupRegLocal, error) {
		return GroupDescView{}, nil, nil, err
	}
	g, err := h.readGroupDescription(ctx, actor, provider, q.path)
	if err != nil {
		return none(err)
	}
	switch {
	case g.State == "missing" && !g.ToolCreated:
		return none(errGroupNotFound)
	case g.State == "missing" || g.State == "changed":
		return none(errGroupChanged)
	case g.State != "ok":
		return none(errGroupStateUnknown)
	case g.Capped || g.ProjectCount > maxGroupContents || g.SubgroupCount > maxGroupContents:
		return none(errGroupTooLarge)
	}
	contents := g.ProjectCount > 0 || g.SubgroupCount > 0
	switch {
	case contents && q.confirm != g.Path:
		return none(errGroupConfirmFull)
	case !contents && g.ToolCreated && q.confirm != g.Path[strings.LastIndexByte(g.Path, '/')+1:]:
		return none(errGroupConfirmMismatch)
	case !contents && !g.ToolCreated && q.confirm != g.Path:
		return none(errGroupConfirmPath)
	}
	if g.Registered == nil && g.RegisteredProjects > 0 {
		return none(errGroupInUse) // an older broker: the docs/53 rule
	}
	rv, err := h.readRegistry(ctx)
	if err != nil {
		return none(err)
	}
	prefix := strings.ToLower(g.Path) + "/"
	var regs []groupRegLocal
	var remotes []string
	for _, p := range rv.Projects {
		if p.Remote == nil || !strings.HasPrefix(strings.ToLower(p.Remote.Path), prefix) {
			continue
		}
		switch {
		case g.Registered == nil:
			return none(errGroupInUse) // an older broker: the docs/53 rule
		case p.Provider == nil || *p.Provider != provider:
			return none(errGroupInUseForeign)
		}
		regs = append(regs, groupRegLocal{id: p.ID, path: p.Path})
		remotes = append(remotes, p.Remote.Path)
	}
	if g.RegisteredForeign != nil && *g.RegisteredForeign {
		return none(errGroupInUseForeign)
	}
	if len(regs) > maxGroupContents {
		return none(errGroupTooLarge)
	}
	// orchd's registry read must list exactly what the broker listed (and the
	// signer is shown), and no more registered projects than GitLab holds
	sort.Sort(byRegID{regs, remotes})
	listed := []broker.GroupRegistered{}
	if g.Registered != nil {
		listed = *g.Registered
	}
	if len(listed) != len(regs) || len(regs) > g.ProjectCount {
		return none(errGroupRegChanged)
	}
	ids := make([]string, 0, len(regs))
	for i, r := range regs {
		if listed[i].ID != r.id || listed[i].RemotePath != remotes[i] {
			return none(errGroupRegChanged)
		}
		ids = append(ids, r.id)
	}
	// the delete-project rules of each one's local files (docs/56: the same
	// busy check and the same safety checks as remove_project)
	for _, r := range regs {
		if err := h.projectBusy(ctx, r.path); err != nil {
			if err == errProjectBusy {
				return none(errGroupProjectBusy)
			}
			return none(err)
		}
		if err := h.localPlan(r.id, r.path, rv.Projects); err != nil {
			return none(err)
		}
	}
	fields := map[string]any{"group_path": g.Path, "group_id": strconv.FormatInt(g.ID, 10), "confirm_name": q.confirm,
		"expected_projects": strconv.Itoa(g.ProjectCount), "expected_subgroups": strconv.Itoa(g.SubgroupCount),
		"expected_registered": strconv.Itoa(len(regs)), "registered_sha256": registrymsg.RegisteredSHA256(ids)}
	return g, fields, regs, nil
}

// byRegID sorts the registered projects (and their remote paths) by id.
type byRegID struct {
	regs    []groupRegLocal
	remotes []string
}

func (b byRegID) Len() int           { return len(b.regs) }
func (b byRegID) Less(i, j int) bool { return b.regs[i].id < b.regs[j].id }
func (b byRegID) Swap(i, j int) {
	b.regs[i], b.regs[j] = b.regs[j], b.regs[i]
	b.remotes[i], b.remotes[j] = b.remotes[j], b.remotes[i]
}

func groupDelPreview(provider string, g GroupDescView, regs []groupRegLocal) []string {
	what := "이 도구가 만든 그룹이고, 지금 프로젝트 0개·하위 그룹 0개로 비어 있습니다. 그룹 이름 '" + g.Path[strings.LastIndexByte(g.Path, '/')+1:] + "'을 직접 입력해 확인했습니다"
	after := "GitLab이 삭제를 받아들이면 이 도구의 그룹 기록도 지웁니다. 결과를 알 수 없으면 아무것도 더 하지 않고 자동으로 다시 시도하지 않습니다"
	if !g.ToolCreated {
		what = "이 도구가 만들지 않은 그룹입니다. 다른 사람이 만든 그룹일 수 있고 삭제하면 되돌릴 수 없습니다. 지금 프로젝트 0개·하위 그룹 0개로 비어 있습니다. 전체 경로 '" + g.Path + "'를 직접 입력해 확인했습니다"
		after = "이 도구에는 이 그룹의 기록이 없어 등록부는 바뀌지 않습니다. 결과를 알 수 없으면 아무것도 더 하지 않고 자동으로 다시 시도하지 않습니다"
	}
	if g.ProjectCount > 0 || g.SubgroupCount > 0 {
		// docs/55: the contents go with the group
		what = "이 그룹과 안의 프로젝트 " + strconv.Itoa(g.ProjectCount) + "개, 하위 그룹 " + strconv.Itoa(g.SubgroupCount) +
			"개가 모두 삭제됩니다. 저장소의 코드와 기록이 사라지며 되돌릴 수 없습니다. 서명한 뒤 그 수가 바뀌면 아무것도 지우지 않습니다. 전체 경로 '" + g.Path + "'를 직접 입력해 확인했습니다"
		if !g.ToolCreated {
			what = "이 도구가 만들지 않은 그룹입니다. 다른 사람이 만든 그룹일 수 있습니다. " + what
		}
	}
	out := []string{
		"[중요] 제공자 '" + provider + "'의 GitLab 그룹 '" + g.Path + "'(id " + strconv.FormatInt(g.ID, 10) + ")를 삭제합니다. 되돌릴 수 없습니다(GitLab 설정에 따라 복구 가능 기간이 있을 수 있으나 이 도구는 복구하지 않습니다)",
		what,
		after,
	}
	if len(regs) > 0 {
		// docs/56: the registered projects go too (ids only, at most 20 named)
		names := []string{}
		for i, r := range regs {
			if i == 20 {
				names = append(names, "외 "+strconv.Itoa(len(regs)-20)+"개")
				break
			}
			names = append(names, r.id)
		}
		out = append(out, "이 서버에 등록된 프로젝트 "+strconv.Itoa(len(regs))+"개("+strings.Join(names, ", ")+
			")의 등록 정보와 서버의 클론·키 폴더도 함께 지웁니다. GitLab이 삭제를 받아들인 뒤에만 지우며, 작업 기록은 남습니다")
	}
	return append(out, deleteStamp)
}

// groupDeletePropose is POST .../groups/delete/propose (and its alias
// .../created-groups/delete/propose). Nothing is stored; the broker is only
// read.
func (h *handler) groupDeletePropose(w http.ResponseWriter, r *http.Request) {
	provider := r.PathValue("id")
	if !registrymsg.ValidProviderID(provider) {
		writeErr(w, errProjBadBody)
		return
	}
	q, err := readGroupDelBody(w, r, false)
	if err != nil {
		writeErr(w, err)
		return
	}
	actor := store.ActorFrom(r.Context())
	if !h.w3cProposeLimit.take(actor, h.clock()) {
		writeErr(w, errProjRateLimited)
		return
	}
	g, fields, regs, err := h.groupDelChecks(r.Context(), actor, provider, q)
	if err != nil {
		writeErr(w, err)
		return
	}
	change, err := registrymsg.ChangeHash(registrymsg.ActionDeleteGroup, provider, fields)
	if err != nil {
		writeErr(w, errProjBadBody)
		return
	}
	msg := signing.RegistryMessage{Action: registrymsg.ActionDeleteGroup, Subject: provider, Change: change,
		Request: registrymsg.NewRequestID(), Issued: h.clock().UTC().Truncate(time.Second)}
	text := msg.Text()
	if text == "" {
		writeErr(w, errProjBadBody)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"action":       registrymsg.ActionDeleteGroup,
		"subject":      provider,
		"fields":       fields,
		"message":      text,
		"change":       change,
		"request":      msg.Request,
		"issued":       msg.Issued.Format(registryTimeFormat),
		"preview":      groupDelPreview(provider, g, regs),
		"group":        g,
		"tool_created": g.ToolCreated,
	})
}

// groupDeleteBrokerError maps a broker failure of delete_group to a fixed
// sentence. Only the code is looked at. A failure that may have happened, and
// any code orchd does not know, is an unknown outcome.
func groupDeleteBrokerError(e *broker.OpError) *httpError {
	if e.UnknownOutcome() {
		return errGroupDeleteUnknown
	}
	switch e.Code {
	case "unknown_op", "not_implemented":
		return errDeleteBrokerOld
	case "not_created_by_tool":
		return errGroupNotTracked
	case "confirm_mismatch":
		return errGroupConfirmMismatch
	case "group_in_use": // docs/56: a row of another provider under the path
		return errGroupInUseForeign
	case "group_not_empty": // an older broker
		return errGroupNotEmpty
	case "group_changed":
		return errGroupContentsChanged
	case "group_too_large":
		return errGroupTooLarge
	case "remote_changed":
		return errGroupChanged
	case broker.CodeDeleteGroupPartial:
		return errGroupDeletePartial
	case "remove_refused", "gitlab_refused":
		return errGroupRefused
	case "provider_rate_limited":
		return errProviderRateLimited
	case "rate_limited":
		return errGroupDeleteLimited
	case "busy":
		return errGroupBusy
	case "provider_unknown":
		return errProvUnknown
	case "not_supported_for_provider":
		return errGroupNotGitLab
	case "token_ref_unknown":
		return errTokenRefGone
	case "provider_unreachable":
		return errGLUnreachable
	case "bad_url":
		return errDeleteNeutralBad
	}
	he := projectsBrokerError(e, true)
	if he == errProjUnknownResult {
		return errGroupDeleteUnknown
	}
	return he
}

// groupDeleteApply is POST .../groups/delete/apply (and its alias
// .../created-groups/delete/apply). The server
// recomputes the signed fields as propose did; the signature must cover
// exactly them. One attempt, never retried.
func (h *handler) groupDeleteApply(w http.ResponseWriter, r *http.Request) {
	provider := r.PathValue("id")
	if !registrymsg.ValidProviderID(provider) {
		writeErr(w, errProjBadBody)
		return
	}
	q, err := readGroupDelBody(w, r, true)
	if err != nil {
		writeErr(w, err)
		return
	}
	claimed, ok1 := rawString(q.top["change"])
	request, ok2 := rawString(q.top["request"])
	issuedText, ok3 := rawString(q.top["issued"])
	if !ok1 || !ok2 || !ok3 || !isLowerHex(claimed, 64) || !isLowerHex(request, 32) {
		writeErr(w, errProjBadBody)
		return
	}
	issued, perr := time.Parse(registryTimeFormat, issuedText)
	if perr != nil || issued.Location() != time.UTC || issued.Format(registryTimeFormat) != issuedText {
		writeErr(w, errProjBadBody)
		return
	}
	sig, err := parseSignature(q.top["signature"])
	if err != nil {
		writeErr(w, err)
		return
	}
	actor := store.ActorFrom(r.Context())
	_, fields, regs, err := h.groupDelChecks(r.Context(), actor, provider, q)
	if err != nil {
		writeErr(w, err)
		return
	}
	change, err := registrymsg.ChangeHash(registrymsg.ActionDeleteGroup, provider, fields)
	if err != nil {
		writeErr(w, errProjBadBody)
		return
	}
	if (signing.RegistryMessage{Action: registrymsg.ActionDeleteGroup, Subject: provider, Change: change, Request: request, Issued: issued}).Validate() != nil {
		writeErr(w, errProjBadBody)
		return
	}
	// The change the signer saw must be the change of the values the server
	// holds now (another path, id or name: refused before anything is sent).
	if claimed != change {
		writeErr(w, errProjChangeMismatch)
		return
	}
	started := h.clock()
	if !h.deleteGroupLimit.take(actor, started) {
		writeErr(w, errProjRateLimited)
		return
	}
	args := map[string]any{"id": provider, "change": change, "request": request, "issued": issuedText, "signature": sig}
	for k, v := range fields {
		args[k] = v
	}
	// The write goes on even if the browser goes away. One attempt.
	res, oerr := h.broker.Do(context.WithoutCancel(r.Context()), broker.OpDeleteGroup, args)
	if oerr != nil {
		if oerr.Unsent || oerr.Code == "busy" || oerr.Code == "forbidden" {
			h.deleteGroupLimit.refund(actor, started)
		}
		he := groupDeleteBrokerError(oerr)
		if he == errGroupDeleteUnknown || he == errGroupDeletePartial {
			h.registryChanged()
		}
		code := he.v1Code
		if he == errGroupDeleteUnknown && (oerr.TimedOut || oerr.Code == broker.CodeTimeout) {
			code = "timeout"
		}
		h.recordW3c(actor, registrymsg.ActionDeleteGroup, provider, false, code)
		writeErr(w, he)
		return
	}
	h.registryChanged()
	var d struct {
		Group    string `json:"group"`
		State    string `json:"state"`
		Projects *int   `json:"deleted_projects"`
		Subs     *int   `json:"deleted_subgroups"`
		// docs/56: the registered ids whose rows the broker removed (absent
		// when none)
		Removed *[]string `json:"removed_registered"`
	}
	// docs/55: the broker answers the signed counts it deleted with; docs/56:
	// and exactly the signed registered ids. Checked BEFORE any local file is
	// touched; anything else is an unknown outcome and nothing local happens.
	if json.Unmarshal(res, &d) != nil || d.Group != q.path || d.State != "requested" || d.Projects == nil || d.Subs == nil ||
		strconv.Itoa(*d.Projects) != fields["expected_projects"] || strconv.Itoa(*d.Subs) != fields["expected_subgroups"] || !sameRegIDs(d.Removed, regs) {
		h.recordW3c(actor, registrymsg.ActionDeleteGroup, provider, false, errGroupDeleteUnknown.v1Code)
		writeErr(w, errGroupDeleteUnknown)
		return
	}
	body := map[string]any{"provider": provider, "group": q.path, "state": "requested", "deleted_projects": *d.Projects, "deleted_subgroups": *d.Subs}
	var extra map[string]any
	if len(regs) > 0 {
		local, remaining := h.removeGroupLocals(r.Context(), regs)
		body["removed_registered"], body["local"] = *d.Removed, local
		if len(remaining) > 0 {
			// the group is gone already: not an error, what remains is said
			body["local_partial"], body["remaining"] = true, remaining
		}
		extra = map[string]any{"removed_registered": len(regs)}
	}
	h.recordW3cWith(actor, registrymsg.ActionDeleteGroup, provider, true, "ok", extra)
	writeJSON(w, http.StatusOK, body)
}

// sameRegIDs reports whether the broker's removed_registered is exactly the
// signed list of ids (same order); none signed: absent or empty.
func sameRegIDs(got *[]string, regs []groupRegLocal) bool {
	if got == nil {
		return len(regs) == 0
	}
	if len(*got) != len(regs) {
		return false
	}
	for i, id := range *got {
		if id != regs[i].id {
			return false
		}
	}
	return true
}

// removeGroupLocals removes the clone and the key folder of each registered
// project a group delete took, one after the other, through removeLocal (its
// busy re-check, path guard and safety checks). It runs only after the
// broker's ok with exactly the signed ids, and the paths are the registry's
// from before the broker call. A failure of one never skips the next; each is
// reported with its items' states, and those left are in remaining.
func (h *handler) removeGroupLocals(ctx context.Context, regs []groupRegLocal) (map[string]map[string]string, []map[string]any) {
	local := map[string]map[string]string{}
	remaining := []map[string]any{}
	for _, p := range regs {
		out, err := h.removeLocal(ctx, p.id, p.path, true, true)
		if err == nil {
			local[p.id] = out
			continue
		}
		clone, key, items := itemKept, itemKept, []string{"clone", "key"}
		if he, ok := err.(*httpError); ok {
			if det, ok := he.detail.(map[string]any); ok {
				if v, ok := det["clone"].(string); ok {
					clone = v
				}
				if v, ok := det["key"].(string); ok {
					key = v
				}
				if v, ok := det["remaining"].([]string); ok {
					items = v
				}
			}
		}
		local[p.id] = map[string]string{"clone": clone, "key": key}
		remaining = append(remaining, map[string]any{"id": p.id, "items": items})
	}
	return local, remaining
}
