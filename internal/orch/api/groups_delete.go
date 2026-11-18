package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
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
// The signed fields are recomputed by the server from the broker's records
// (group_path, group_id) and the typed name: a group that is not recorded,
// not ok, not empty, or holds a registered project, and a typed name that is
// not the path's last segment, are refused before anything is signed (and
// again at apply, before anything is sent).

// DeleteGroupPerActorHour caps delete_group applies per actor (G-D7; the
// broker has its own broker-wide cap).
const DeleteGroupPerActorHour = 5

const maxCreatedGroupRows = 200

var (
	errGroupNotTracked      = apiErr(http.StatusConflict, "not_created_by_tool", "이 도구가 만든 그룹의 기록이 없어 지울 수 없습니다. 기록이 없는 그룹은 GitLab에서 직접 지우세요. 변경 없음")
	errGroupChanged         = apiErr(http.StatusConflict, "remote_changed", "GitLab의 그룹이 기록과 다릅니다(이미 지워짐, 경로 변경, 다시 만듦 등). 아무것도 지우지 않았습니다. 목록을 다시 읽으세요")
	errGroupNotEmpty        = apiErr(http.StatusConflict, "group_not_empty", "그룹 안에 프로젝트나 하위 그룹이 있어 지울 수 없습니다. 이 도구는 비어 있는 그룹만 지웁니다. 변경 없음")
	errGroupInUse           = apiErr(http.StatusConflict, "group_in_use", "등록된 프로젝트의 원격 저장소가 이 그룹 안에 있어 지울 수 없습니다. 변경 없음")
	errGroupConfirmMismatch = apiErr(http.StatusBadRequest, "confirm_mismatch", "입력한 그룹 이름이 그룹 경로의 마지막 이름과 글자 그대로 같지 않습니다. 변경 없음")
	errGroupStateUnknown    = apiErr(http.StatusBadGateway, "provider_unreachable", "GitLab에서 그룹의 현재 상태를 읽지 못했습니다. 잠시 후 다시 시도하세요. 변경 없음")
	errGroupDeletePartial   = apiErr(http.StatusGatewayTimeout, "delete_group_partial", "그룹 삭제 요청의 결과를 알 수 없거나, 삭제가 받아들여진 뒤 기록을 지우지 못했습니다. 자동으로 다시 시도하지 않았습니다. GitLab 화면과 목록을 확인한 뒤 판단하세요")
	errGroupDeleteUnknown   = apiErr(http.StatusGatewayTimeout, "outcome_unknown", "그룹이 지워졌는지 알 수 없습니다. 자동으로 다시 시도하지 않았습니다. GitLab 화면과 목록을 다시 읽어 확인하세요")
	errGroupDeleteLimited   = apiErr(http.StatusTooManyRequests, "delete_rate_limited", "서버 전체의 그룹 삭제 횟수 한도(시간당)에 도달했습니다. 나중에 다시 시도하세요. 변경 없음")
	errGroupBusy            = apiErr(http.StatusConflict, "busy", "같은 그룹에 대한 다른 변경이 진행 중입니다. 잠시 후 다시 시도하세요. 변경 없음")
	errGroupRefused         = apiErr(http.StatusBadGateway, "remove_refused", "GitLab이 그룹 삭제 요청을 받아들이지 않아 아무것도 지우지 않았습니다. 토큰 권한과 GitLab 설정을 확인하세요")
	errGroupNotGitLab       = apiErr(http.StatusBadRequest, "not_supported_for_provider", "GitLab 제공자에서만 이 도구가 만든 그룹을 관리할 수 있습니다. 변경 없음")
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
	if !registrymsg.ValidName(confirm) {
		return groupDelRequest{}, errGroupConfirmMismatch
	}
	return groupDelRequest{path: path, confirm: confirm, top: top}, nil
}

// groupDelChecks is everything orchd can check before anything is signed or
// sent: the record (live state ok, empty, not capped), the typed name, and no
// registered project inside the group (the broker's rules; it still decides).
// It returns the record and the signed fields.
func (h *handler) groupDelChecks(ctx context.Context, actor, provider string, q groupDelRequest) (CreatedGroupView, map[string]any, error) {
	groups, err := h.readCreatedGroups(ctx, actor, provider)
	if err != nil {
		return CreatedGroupView{}, nil, err
	}
	var g *CreatedGroupView
	for i := range groups {
		if groups[i].Path == q.path {
			g = &groups[i]
		}
	}
	switch {
	case g == nil:
		return CreatedGroupView{}, nil, errGroupNotTracked
	case g.State == "missing" || g.State == "changed":
		return CreatedGroupView{}, nil, errGroupChanged
	case g.State != "ok":
		return CreatedGroupView{}, nil, errGroupStateUnknown
	case g.ProjectCount > 0 || g.SubgroupCount > 0 || g.Capped:
		return CreatedGroupView{}, nil, errGroupNotEmpty
	}
	if q.confirm != g.Path[strings.LastIndexByte(g.Path, '/')+1:] {
		return CreatedGroupView{}, nil, errGroupConfirmMismatch
	}
	rv, err := h.readRegistry(ctx)
	if err != nil {
		return CreatedGroupView{}, nil, err
	}
	for _, p := range rv.Projects {
		if p.Remote != nil && strings.HasPrefix(strings.ToLower(p.Remote.Path), g.Path+"/") {
			return CreatedGroupView{}, nil, errGroupInUse
		}
	}
	fields := map[string]any{"group_path": g.Path, "group_id": strconv.FormatInt(g.ID, 10), "confirm_name": q.confirm}
	return *g, fields, nil
}

func groupDelPreview(provider string, g CreatedGroupView) []string {
	return []string{
		"[중요] 제공자 '" + provider + "'의 GitLab 그룹 '" + g.Path + "'(id " + strconv.FormatInt(g.ID, 10) + ")를 삭제합니다. 되돌릴 수 없습니다(GitLab 설정에 따라 복구 가능 기간이 있을 수 있으나 이 도구는 복구하지 않습니다)",
		"이 도구가 만든 그룹이고, 지금 프로젝트 0개·하위 그룹 0개로 비어 있습니다. 그룹 이름 '" + g.Path[strings.LastIndexByte(g.Path, '/')+1:] + "'을 직접 입력해 확인했습니다",
		"GitLab이 삭제를 받아들이면 이 도구의 그룹 기록도 지웁니다. 결과를 알 수 없으면 아무것도 더 하지 않고 자동으로 다시 시도하지 않습니다",
		deleteStamp,
	}
}

// groupDeletePropose is POST .../created-groups/delete/propose. Nothing is
// stored; the broker is only read.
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
	g, fields, err := h.groupDelChecks(r.Context(), actor, provider, q)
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
		"action":  registrymsg.ActionDeleteGroup,
		"subject": provider,
		"fields":  fields,
		"message": text,
		"change":  change,
		"request": msg.Request,
		"issued":  msg.Issued.Format(registryTimeFormat),
		"preview": groupDelPreview(provider, g),
		"group":   g,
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
	case "group_in_use":
		return errGroupInUse
	case "group_not_empty":
		return errGroupNotEmpty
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

// groupDeleteApply is POST .../created-groups/delete/apply. The server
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
	_, fields, err := h.groupDelChecks(r.Context(), actor, provider, q)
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
		Group string `json:"group"`
		State string `json:"state"`
	}
	if json.Unmarshal(res, &d) != nil || d.Group != q.path || d.State != "requested" {
		h.recordW3c(actor, registrymsg.ActionDeleteGroup, provider, false, errGroupDeleteUnknown.v1Code)
		writeErr(w, errGroupDeleteUnknown)
		return
	}
	h.recordW3c(actor, registrymsg.ActionDeleteGroup, provider, true, "ok")
	writeJSON(w, http.StatusOK, map[string]any{"provider": provider, "group": q.path, "state": "requested"})
}
