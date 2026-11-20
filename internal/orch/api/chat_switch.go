package api

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"regexp"
	"time"
	"unicode/utf8"

	"aigate/internal/gate"
	"aigate/internal/ledger"
	"aigate/internal/orch/broker"
	"aigate/internal/orch/policy"
)

// POST /api/v1/chat/switch (docs/62, "갱신"): the console turns the dashboard
// chatbot on or off at runtime. Session + CSRF (the write tier), NO passkey
// signature: that is the user's decision (one click in a logged-in session;
// enabling only sends data to the AI service, nothing is changed in a
// project). The one broker op it uses is set_chat_switch. It lives here, not
// in the chat package, so the chat package keeps its two read-class ops.

const (
	// ChatSwitchPerUserHour is the per-user limit of switch changes.
	ChatSwitchPerUserHour = 10
	maxChatSwitchBody     = 1 << 10
)

var (
	chatActorRE = regexp.MustCompile(`^[A-Za-z0-9._@:-]{1,64}$`)

	errChatSwitchBadBody = apiErr(http.StatusBadRequest, "bad_request", "요청 본문이 올바르지 않습니다")
	errChatSwitchRate    = apiErr(http.StatusTooManyRequests, "rate_limited", "챗봇 스위치를 한 시간에 바꿀 수 있는 횟수를 넘었습니다(사용자당 10번)")
	errChatHardOff       = apiErr(http.StatusConflict, "chat_hard_off", "서버 설정 파일에서 챗봇을 꺼 두어 여기서는 켤 수 없습니다")
	errChatSwitchDown    = apiErr(http.StatusServiceUnavailable, "broker_unavailable", "AI 서비스(broker)에 연결할 수 없어 스위치를 바꾸지 못했습니다")
	errChatSwitchFailed  = apiErr(http.StatusServiceUnavailable, "chat_switch_failed", "스위치 상태를 저장하지 못해 바꾸지 않았습니다")
	errChatSwitchUnknown = apiErr(http.StatusGatewayTimeout, "outcome_unknown", "스위치가 바뀌었는지 알 수 없습니다. 상태를 다시 읽어 확인하세요")
	errChatSwitchBad     = apiErr(http.StatusBadGateway, "broker_error", "AI 서비스(broker)가 예상하지 못한 응답을 했습니다")
)

// ChatSwitchResult is the response body (and the shape the broker returns).
type ChatSwitchResult struct {
	Enabled      bool   `json:"enabled"`
	ConfigLocked bool   `json:"config_locked"`
	ChangedAt    string `json:"changed_at"`
}

// decodeChatSwitch reads the strict body: one object with exactly "enabled"
// (a JSON boolean).
func decodeChatSwitch(w http.ResponseWriter, r *http.Request) (bool, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxChatSwitchBody)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return false, errBodyTooLarge
		}
		return false, errChatSwitchBadBody
	}
	if !utf8.Valid(raw) {
		return false, errChatSwitchBadBody
	}
	top, ok := objectKeys(raw, "enabled")
	if !ok || len(top) != 1 {
		return false, errChatSwitchBadBody
	}
	var b bool
	switch string(top["enabled"]) {
	case "true":
		b = true
	case "false":
	default:
		return false, errChatSwitchBadBody
	}
	return b, nil
}

func chatSwitchBrokerError(e *broker.OpError) *httpError {
	if e.UnknownOutcome() {
		return errChatSwitchUnknown
	}
	switch e.Code {
	case "chat_hard_off":
		return errChatHardOff
	case "rate_limited":
		return errChatSwitchRate
	case "chat_switch_failed":
		return errChatSwitchFailed
	case "bad_request", broker.CodeTooLarge:
		return errChatSwitchBadBody
	case broker.CodeUnavailable, "forbidden", "busy", "unknown_op", "not_implemented":
		return errChatSwitchDown
	case broker.CodeTimeout:
		return errChatSwitchUnknown
	}
	return errChatSwitchBad
}

func (h *handler) chatSwitch(w http.ResponseWriter, r *http.Request) {
	actor, err := chatUser(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	enabled, err := decodeChatSwitch(w, r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !chatActorRE.MatchString(actor) {
		writeErr(w, errChatSwitchBadBody)
		return
	}
	if h.broker == nil || h.broker.Socket == "" {
		writeErr(w, errChatSwitchDown)
		return
	}
	at := h.clock()
	if !h.chatSwitchLimit.take(actor, at) {
		writeErr(w, errChatSwitchRate)
		return
	}
	// The write goes on if the browser goes away; one attempt, no retry.
	res, oerr := h.broker.Do(context.WithoutCancel(r.Context()), broker.OpSetChatSwitch, map[string]any{"enabled": enabled, "actor": actor})
	// whatever happened, the next status read must ask the broker again
	h.chat.InvalidateStatus()
	if oerr != nil {
		if oerr.Unsent {
			h.chatSwitchLimit.refund(actor, at)
		}
		herr := chatSwitchBrokerError(oerr)
		h.recordChatSwitch(actor, enabled, herr.v1Code)
		writeErr(w, herr)
		return
	}
	var out ChatSwitchResult
	if keys, ok := objectKeys(res, "enabled", "config_locked", "changed_at"); !ok || len(keys) != 3 || strictJSON(res, &out) != nil || out.Enabled != enabled || (out.ChangedAt != "" && !validRFC3339(out.ChangedAt)) {
		h.recordChatSwitch(actor, enabled, errChatSwitchUnknown.v1Code)
		writeErr(w, errChatSwitchUnknown)
		return
	}
	h.recordChatSwitch(actor, enabled, "ok")
	writeJSON(w, http.StatusOK, out)
}

func validRFC3339(s string) bool {
	_, err := time.Parse(time.RFC3339, s)
	return err == nil && len(s) <= 40
}

// recordChatSwitch appends the chat_switch ledger event: who, which way, the
// outcome. Nothing else.
func (h *handler) recordChatSwitch(actor string, enabled bool, result string) {
	home, err := gate.Home(h.grants.Home)
	if err != nil {
		log.Printf("orchd: chat switch change not recorded in the ledger: home unknown")
		return
	}
	err = ledger.Append(policy.OrchLedgerPath(home), "chat_switch", policy.OrchRepo, map[string]any{
		"actor": actor, "enabled": enabled, "result": result,
	}, h.clock().UTC())
	if err != nil {
		log.Printf("orchd: chat switch change not recorded in the ledger")
	}
}
