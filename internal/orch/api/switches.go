package api

import (
	"context"
	"log"
	"net/http"

	"aigate/internal/gate"
	"aigate/internal/ledger"
	"aigate/internal/orch/broker"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/store"
	"aigate/internal/registrymsg"
)

// Project switches (docs/42). The policy file is the limit (orchd never
// writes it); a switch is the project's current state. Turning one ON is the
// signed set_flag through propose/apply; turning one OFF is
// POST /api/v1/projects/disable {id, flag}: write tier (CSRF for sessions),
// the apply rate limit, no signature, one broker disable_flag call. Every
// attempt is one project_change ledger record with the flag name.

// SwitchesView is a project's switches as the console reads them: a switch
// the registry row does not carry is on, except auto_revise (docs/66), which is off, and merge_on_pass (docs/69), which is off.
type SwitchesView struct {
	PR           bool `json:"pr"`
	ReviewOpenAI bool `json:"review_openai"`
	ReviewClaude bool `json:"review_claude"`
	ReviewCodex  bool `json:"review_codex"`
	AutoRevise   bool `json:"auto_revise"`
	MergeOnPass  bool `json:"merge_on_pass"`
}

func switchesOf(p broker.Project) *SwitchesView {
	return &SwitchesView{PR: broker.SwitchOn(p.PR), ReviewOpenAI: broker.SwitchOn(p.ReviewOpenAI),
		ReviewClaude: broker.SwitchOn(p.ReviewClaude), ReviewCodex: broker.SwitchOn(p.ReviewCodex),
		AutoRevise: broker.SwitchExplicitOn(p.AutoRevise), MergeOnPass: broker.SwitchExplicitOn(p.MergeOnPass)}
}

// switchLabels are the human names of the switches on a signing screen (the
// browser carries a copy: TestConstantsAgreeWithWeb).
var switchLabels = map[string]string{
	registrymsg.FlagPR:           "PR 만들기",
	registrymsg.FlagReviewOpenAI: "AI 리뷰: OpenAI",
	registrymsg.FlagReviewClaude: "AI 리뷰: Claude",
	registrymsg.FlagReviewCodex:  "AI 리뷰: Codex",
	registrymsg.FlagAutoRevise:   "실패 자동 수정",
	registrymsg.FlagMergeOnPass:  "자동 병합",
}

// Marks of the server's switch sentences: the browser checks that the preview
// says exactly one of them, for the label it shows.
const (
	switchOnMark  = "스위치를 켭니다"
	switchOffMark = "스위치를 끕니다"
)

// switchPreview is the signing screen's text of a set_flag on a switch.
func switchPreview(c registryChange) []string {
	flag, _ := c.Fields["flag"].(string)
	v, _ := c.Fields["value"].(bool)
	label := switchLabels[flag]
	out := []string{}
	switch {
	case v && flag == registrymsg.FlagAutoRevise:
		out = append(out, "프로젝트 '"+c.Subject+"'의 '"+label+"' "+switchOnMark,
			"정책이 허용하는 범위에서만 동작합니다. 켜면 게이트에서 실패한 작업을 AI가 고쳐 새 작업으로 자동 제출합니다(작업당 2번까지). 에이전트 실행 시간과 구독 한도를 씁니다")
	case !v && flag == registrymsg.FlagAutoRevise:
		out = append(out, "프로젝트 '"+c.Subject+"'의 '"+label+"' "+switchOffMark,
			"끄면 이 프로젝트에서 실패한 작업을 자동으로 다시 제출하지 않습니다")
	case v && flag == registrymsg.FlagMergeOnPass:
		out = append(out, "프로젝트 '"+c.Subject+"'의 '"+label+"' "+switchOnMark,
			"게이트와 AI 리뷰를 모두 통과한 이 프로젝트의 PR이 사람 검토 없이 기본 브랜치에 병합됩니다(하루 상한까지). 병합된 것은 되돌릴 수 없습니다")
	case !v && flag == registrymsg.FlagMergeOnPass:
		out = append(out, "프로젝트 '"+c.Subject+"'의 '"+label+"' "+switchOffMark,
			"끄면 이 프로젝트의 PR을 자동으로 병합하지 않습니다(이미 병합된 것은 그대로입니다)")
	case v:
		out = append(out, "프로젝트 '"+c.Subject+"'의 '"+label+"' "+switchOnMark,
			"정책이 허용하는 범위에서만 동작합니다. 켜면 이 프로젝트의 초안 PR이나 리뷰 의견이 GitHub·GitLab에 올라갈 수 있습니다")
	default:
		out = append(out, "프로젝트 '"+c.Subject+"'의 '"+label+"' "+switchOffMark,
			"끄면 이 프로젝트에서 이 기능이 동작하지 않습니다")
	}
	return append(out, "경로와 종류, AI 전송 허용, 원격 연결은 바뀌지 않습니다",
		"서명하면 이 변경이 바로 적용됩니다. 이 서명은 5분 안에 한 번만 쓸 수 있습니다")
}

// projectsDisable is POST /api/v1/projects/disable: one switch of one project
// off, now. Strict body {id, flag}; flag is one of the six switches.
func (h *handler) projectsDisable(w http.ResponseWriter, r *http.Request) {
	raw, err := readProjectsBody(w, r)
	if err != nil {
		writeErr(w, err)
		return
	}
	top, ok := objectKeys(raw, "id", "flag")
	if !ok || len(top) != 2 {
		writeErr(w, errProjBadBody)
		return
	}
	id, ok1 := rawString(top["id"])
	flag, ok2 := rawString(top["flag"])
	if !ok1 || !ok2 || !registrymsg.ValidSubject(id) || !registrymsg.ValidSwitchFlag(flag) {
		writeErr(w, errProjBadBody)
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
	// Like apply: the write goes on if the browser goes away; one attempt.
	p, oerr := h.broker.Write(context.WithoutCancel(r.Context()), broker.OpDisableFlag, map[string]any{"id": id, "flag": flag})
	if oerr != nil {
		if oerr.Unsent || oerr.Code == "busy" || oerr.Code == "forbidden" {
			h.applyLimit.refund(actor, slotAt)
		}
		herr := projectsBrokerError(oerr, true)
		h.recordSwitchOff(actor, id, flag, false, herr.v1Code)
		writeErr(w, herr)
		return
	}
	v, ok := projectView(*p)
	if ok {
		v.Cloned = h.isCloned(v.Path)
	}
	if !ok || v.ID != id || v.Switches == nil || switchValue(*v.Switches, flag) {
		h.recordSwitchOff(actor, id, flag, false, errProjUnknownResult.v1Code)
		writeErr(w, errProjUnknownResult)
		return
	}
	h.recordSwitchOff(actor, id, flag, true, "ok")
	writeJSON(w, http.StatusOK, v)
}

// switchValue is the named switch of a view (false for an unknown name).
func switchValue(s SwitchesView, flag string) bool {
	switch flag {
	case registrymsg.FlagPR:
		return s.PR
	case registrymsg.FlagReviewOpenAI:
		return s.ReviewOpenAI
	case registrymsg.FlagReviewClaude:
		return s.ReviewClaude
	case registrymsg.FlagReviewCodex:
		return s.ReviewCodex
	case registrymsg.FlagAutoRevise:
		return s.AutoRevise
	case registrymsg.FlagMergeOnPass:
		return s.MergeOnPass
	}
	return false
}

// recordSwitchOff appends the project_change ledger event of a disable: who,
// which project, which switch, off, the outcome and its code.
func (h *handler) recordSwitchOff(actor, subject, flag string, ok bool, code string) {
	home, err := gate.Home(h.grants.Home)
	if err != nil {
		log.Printf("orchd: project switch change not recorded in the ledger: home unknown")
		return
	}
	err = ledger.Append(policy.OrchLedgerPath(home), "project_change", policy.OrchRepo, map[string]any{
		"actor": actor, "action": broker.OpDisableFlag, "subject": subject, "flag": flag, "value": false, "ok": ok, "code": code,
	}, h.clock().UTC())
	if err != nil {
		log.Printf("orchd: project switch change not recorded in the ledger")
	}
}
