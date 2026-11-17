package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"aigate/internal/approval/signing"
	"aigate/internal/orch/refine"
	"aigate/internal/orch/steps"
	"aigate/internal/orch/store"
	"aigate/internal/registrymsg"
)

// The repair task endpoints (docs/47 R-D3). A failed task whose base is red
// may get one repair task, started by a person who signs the exact
// instruction:
//
//	GET  /api/v1/tasks/{id}/repair          whether the button can show (R-D1)
//	POST /api/v1/tasks/{id}/repair/propose  {prompt} -> the message to sign
//	POST /api/v1/tasks/{id}/repair/apply    {prompt, change, request, issued, signature}
//
// The signed change is repair_task (subject: the registry project id of the
// task's repository; fields: the task number, the red base and the SHA-256
// of the instruction). propose and apply recompute every field on the server
// from the task and the prompt they receive; apply refuses a request whose
// change is not that recomputed change, sends the hash (never the prompt) to
// the broker (authorize_repair: signature, signer, freshness, one-time
// request id) and only after the broker said ok asks the steps provider to
// create the task through the shared submit path. The prompt is never
// logged, recorded or echoed in an error: it goes into the new task's prompt
// and nowhere else.

// repairService is the steps provider's repair half (steps.Provider).
type repairService interface {
	RepairAllowed() bool
	RepairEligibility(ctx context.Context, id int64, withRate bool) (store.Task, string, int64)
	StartRepair(ctx context.Context, parentID int64, instruction string) (int64, string)
}

// The production provider is the repair service NewDaemon looks for.
var _ repairService = (*steps.Provider)(nil)

// Fixed refusals of the repair endpoints. No prompt, path or broker text.
var (
	errRepairPolicyOff     = apiErr(http.StatusForbidden, "policy_off", "정책에서 복구 작업을 허용하지 않습니다(허용 목록에 base_repair 없음)")
	errRepairNotRepairable = apiErr(http.StatusConflict, "not_repairable", "이 작업은 복구 작업 대상이 아닙니다(base가 빨개서 실패한 작업만)")
	errRepairNoDiagnosis   = apiErr(http.StatusConflict, "diagnosis_missing", "이 작업에는 실패 원인 진단이 없어 복구 작업을 만들 수 없습니다")
	errRepairAlready       = apiErr(http.StatusConflict, "already_repaired", "이 base에는 이미 복구 작업이 있습니다")
	errRepairRateLimited   = apiErr(http.StatusTooManyRequests, "rate_limited", "복구 작업은 한 시간에 3번까지 시작할 수 있습니다. 잠시 후 다시 시도하세요")
	errRepairBadPrompt     = apiErr(http.StatusBadRequest, "bad_prompt", "지시문은 한 줄, 1~800자여야 하고 제어 문자나 앞뒤 공백이 없어야 합니다")
	errRepairSecret        = apiErr(http.StatusBadRequest, "looks_like_secret", "지시문에 비밀 값처럼 보이는 내용이 있어 쓸 수 없습니다")
	errRepairSubmitRefused = apiErr(http.StatusBadRequest, "submit_refused", "작업 제출 검사에서 거부되어 복구 작업을 만들지 않았습니다")
	errRepairFailed        = apiErr(http.StatusInternalServerError, "repair_failed", "복구 작업을 만들지 못했습니다. 서명은 사용되었습니다. 다시 만들려면 처음부터 다시 서명하세요")
	errRepairNotFound      = &httpError{code: http.StatusNotFound, msg: "작업을 찾을 수 없습니다"}
)

// repairError maps a steps repair code to its refusal.
func repairError(code string) *httpError {
	switch code {
	case steps.RepairPolicyOff:
		return errRepairPolicyOff
	case steps.RepairNotFound:
		return errRepairNotFound
	case steps.RepairNotRepairable:
		return errRepairNotRepairable
	case steps.RepairAlreadyRepaired:
		return errRepairAlready
	case steps.RepairRateLimited:
		return errRepairRateLimited
	case steps.RepairQueueFull:
		return errQueueFull
	case steps.RepairInvalid:
		return errRepairSubmitRefused
	}
	return errRepairFailed
}

// repairTarget is a task that may be repaired, with the subject of its signed
// change.
type repairTarget struct {
	Task    store.Task
	Project string
	Cause   string
	Hint    string // the diagnosis' proposal (a suggestion; never trusted)
}

// repairCheck runs R-D1 for task id: the provider's checks (policy, state,
// verdict, report, one per base, and with withRate the hourly cap), then the
// diagnosis and the registry project of the task's repository.
func (h *handler) repairCheck(ctx context.Context, id int64, withRate bool) (repairTarget, *httpError, int64) {
	if h.repair == nil || !h.repair.RepairAllowed() {
		return repairTarget{}, errRepairPolicyOff, 0
	}
	t, code, existing := h.repair.RepairEligibility(ctx, id, withRate)
	if code != "" {
		return repairTarget{}, repairError(code), existing
	}
	d, ok := h.readDiagnosis(id)
	if !ok {
		return repairTarget{}, errRepairNoDiagnosis, 0
	}
	return repairTarget{Task: t, Cause: d.Cause, Hint: d.Proposal}, nil, 0
}

// repairProject is the registry project id whose path is the task's repository.
func (h *handler) repairProject(ctx context.Context, repo string) (string, error) {
	reg, err := h.registryList(ctx)
	if err != nil {
		return "", err
	}
	for _, p := range reg.Projects {
		if p.Path == repo {
			return p.ID, nil
		}
	}
	return "", errProjUnknown
}

// repairFields are the signed fields of task t's repair with instruction.
func repairFields(t store.Task, instruction string) map[string]any {
	return map[string]any{"task": strconv.FormatInt(t.ID, 10), "base": t.Base, "prompt_sha256": steps.PromptSHA256(instruction)}
}

// readRepairPrompt checks the instruction (R-D3).
func readRepairPrompt(raw json.RawMessage) (string, *httpError) {
	s, ok := rawString(raw)
	if !ok {
		return "", errProjBadBody
	}
	if refine.LooksLikeSecret(s) {
		return "", errRepairSecret
	}
	if !steps.ValidRepairInstruction(s) || hostileText(s) {
		return "", errRepairBadPrompt
	}
	return s, nil
}

// repairStatus is GET /api/v1/tasks/{id}/repair: {"available", "code"} and,
// for already_repaired, the repair task's number. The hourly cap is not
// looked at here (propose and apply check it).
func (h *handler) repairStatus(w http.ResponseWriter, r *http.Request) {
	id, err := taskID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, err := h.st.GetTask(r.Context(), id); err != nil {
		writeErr(w, errRepairNotFound)
		return
	}
	_, herr, existing := h.repairCheck(r.Context(), id, false)
	out := map[string]any{"available": herr == nil, "code": ""}
	if herr != nil {
		out["code"] = herr.v1Code
		if herr == errRepairNotFound {
			out["code"] = "not_found"
		}
		if herr == errRepairAlready && existing > 0 {
			out["repair_task"] = existing
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// repairPreview: the fixed sentences of the signing screen (numbers and the
// short base only).
func repairPreview(t store.Task, project string) []string {
	return []string{
		"작업 " + strconv.FormatInt(t.ID, 10) + "의 빨간 base(" + t.Base[:8] + ")를 고치는 복구 작업을 하나 만듭니다(프로젝트 '" + project + "')",
		"서명하면 이 base의 빨간 상태를 허용하고 결과가 초록일 때만 통과합니다(변경 5개 파일·150줄 이내)",
		"에이전트는 서명한 지시문만 받습니다. 지시문은 PR 본문에 들어가지 않습니다",
		"서명하면 복구 작업이 바로 만들어집니다. 이 서명은 5분 안에 한 번만 쓸 수 있습니다",
	}
}

// repairPropose is POST /api/v1/tasks/{id}/repair/propose. Read-only: nothing
// is stored and the broker is only read (the registry).
func (h *handler) repairPropose(w http.ResponseWriter, r *http.Request) {
	id, err := taskID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	raw, err := readProjectsBody(w, r)
	if err != nil {
		writeErr(w, err)
		return
	}
	top, ok := objectKeys(raw, "prompt")
	if !ok || len(top) != 1 {
		writeErr(w, errProjBadBody)
		return
	}
	prompt, herr := readRepairPrompt(top["prompt"])
	if herr != nil {
		writeErr(w, herr)
		return
	}
	if !h.proposeLimit.take(store.ActorFrom(r.Context()), h.clock()) {
		writeErr(w, errProjRateLimited)
		return
	}
	tg, herr, _ := h.repairCheck(r.Context(), id, true)
	if herr != nil {
		writeErr(w, herr)
		return
	}
	project, err := h.repairProject(r.Context(), tg.Task.Repo)
	if err != nil {
		writeErr(w, err)
		return
	}
	fields := repairFields(tg.Task, prompt)
	change, err := registrymsg.ChangeHash(registrymsg.ActionRepairTask, project, fields)
	if err != nil {
		writeErr(w, errProjBadBody)
		return
	}
	msg := signing.RegistryMessage{Action: registrymsg.ActionRepairTask, Subject: project, Change: change,
		Request: registrymsg.NewRequestID(), Issued: h.clock().UTC().Truncate(time.Second)}
	text := msg.Text()
	if text == "" {
		writeErr(w, errProjBadBody)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"action":           registrymsg.ActionRepairTask,
		"subject":          project,
		"fields":           fields,
		"message":          text,
		"change":           change,
		"request":          msg.Request,
		"issued":           msg.Issued.Format(registryTimeFormat),
		"preview":          repairPreview(tg.Task, project),
		"suggested_prompt": tg.Hint,
	})
}

// repairApply is POST /api/v1/tasks/{id}/repair/apply.
func (h *handler) repairApply(w http.ResponseWriter, r *http.Request) {
	id, err := taskID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	raw, err := readProjectsBody(w, r)
	if err != nil {
		writeErr(w, err)
		return
	}
	top, ok := objectKeys(raw, "prompt", "change", "request", "issued", "signature")
	if !ok {
		writeErr(w, errProjBadBody)
		return
	}
	if sg, has := top["signature"]; !has || bytes.Equal(bytes.TrimSpace(sg), []byte("null")) {
		writeErr(w, errProjNotSigned)
		return
	}
	for _, k := range []string{"prompt", "change", "request", "issued"} {
		if _, has := top[k]; !has {
			writeErr(w, errProjBadBody)
			return
		}
	}
	prompt, herr := readRepairPrompt(top["prompt"])
	if herr != nil {
		writeErr(w, herr)
		return
	}
	claimed, ok1 := rawString(top["change"])
	request, ok2 := rawString(top["request"])
	issuedText, ok3 := rawString(top["issued"])
	if !ok1 || !ok2 || !ok3 || !isLowerHex(claimed, 64) || !isLowerHex(request, 32) {
		writeErr(w, errProjBadBody)
		return
	}
	issued, perr := time.Parse(registryTimeFormat, issuedText)
	if perr != nil || issued.Location() != time.UTC || issued.Format(registryTimeFormat) != issuedText {
		writeErr(w, errProjBadBody)
		return
	}
	sig, err := parseSignature(top["signature"])
	if err != nil {
		writeErr(w, err)
		return
	}
	tg, herr, _ := h.repairCheck(r.Context(), id, true)
	if herr != nil {
		writeErr(w, herr)
		return
	}
	project, err := h.repairProject(r.Context(), tg.Task.Repo)
	if err != nil {
		writeErr(w, err)
		return
	}
	// Everything the signer saw is recomputed here from the task and the
	// prompt this request carries; the signature must cover exactly that.
	fields := repairFields(tg.Task, prompt)
	change, err := registrymsg.ChangeHash(registrymsg.ActionRepairTask, project, fields)
	if err != nil {
		writeErr(w, errProjBadBody)
		return
	}
	if (signing.RegistryMessage{Action: registrymsg.ActionRepairTask, Subject: project, Change: change, Request: request, Issued: issued}).Validate() != nil {
		writeErr(w, errProjBadBody)
		return
	}
	if claimed != change {
		writeErr(w, errProjChangeMismatch)
		return
	}
	if h.broker == nil || h.broker.Socket == "" {
		writeErr(w, errBrokerUnavailable)
		return
	}
	actor := store.ActorFrom(r.Context())
	slotAt := h.clock()
	if !h.applyLimit.take(actor, slotAt) {
		writeErr(w, errProjRateLimited)
		return
	}
	args := map[string]any{"id": project, "change": change, "request": request, "issued": issuedText, "signature": sig}
	for k, v := range fields {
		args[k] = v
	}
	// One attempt, never retried; it goes on if the browser goes away.
	wctx := context.WithoutCancel(r.Context())
	res, oerr := h.broker.Do(wctx, "authorize_repair", args)
	if oerr != nil {
		if oerr.Unsent || oerr.Code == "busy" || oerr.Code == "forbidden" {
			h.applyLimit.refund(actor, slotAt)
		}
		writeErr(w, projectsBrokerError(oerr, false))
		return
	}
	if !authorizedOK(res) {
		writeErr(w, errProjBrokerBad)
		return
	}
	newID, code := h.repair.StartRepair(wctx, id, prompt)
	if code != steps.RepairStarted || newID < 1 {
		writeErr(w, repairError(code))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"task": newID})
}

// authorizedOK: the broker's answer is exactly {"ok": true}.
func authorizedOK(raw json.RawMessage) bool {
	var v struct {
		OK *bool `json:"ok"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&v) != nil || v.OK == nil || !*v.OK {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF
}
