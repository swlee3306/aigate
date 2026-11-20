package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"aigate/internal/gate"
	"aigate/internal/ledger"
	"aigate/internal/orch/broker"
	"aigate/internal/orch/chat"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/store"
)

// The dashboard chatbot's HTTP surface (docs/62). Read-only by construction:
// the chat package gets values that can only read (see its package comment),
// and the only broker ops reachable from here are chat_turn and chat_status.

const (
	// ChatPerUserHour is the per-user question limit (docs/62 security 4).
	ChatPerUserHour = chat.PerUserPerHour
	maxChatBody     = 32 << 10
	// ChatPurgeEvery is how often old conversations are purged (and once at start).
	ChatPurgeEvery = 24 * time.Hour
)

// newChatService wires the chat package to this handler's store, broker and
// registry. Everything is a read except the chat tables.
func (h *handler) newChatService() *chat.Service {
	return chat.New(chat.Deps{
		Store:       h.st,
		Reader:      h.st,
		Projects:    h.chatProjects,
		Settings:    func(ctx context.Context) (any, error) { return h.settingsView(ctx), nil },
		GateSummary: h.chatGateSummary,
		Broker:      h.chatBroker,
		Now:         h.clock,
		Audit:       h.recordChat,
	})
}

// chatBroker is the one door to the broker: two read-class ops only.
func (h *handler) chatBroker(ctx context.Context, op string, args any) (json.RawMessage, *chat.BrokerError) {
	if op != broker.OpChatTurn && op != broker.OpChatStatus {
		return nil, &chat.BrokerError{Code: "forbidden", Unsent: true}
	}
	if h.broker == nil || h.broker.Socket == "" {
		return nil, &chat.BrokerError{Code: broker.CodeUnavailable, Unsent: true}
	}
	res, oe := h.broker.Do(ctx, op, args)
	if oe != nil {
		return nil, &chat.BrokerError{Code: oe.Code, Unsent: oe.Unsent, TimedOut: oe.TimedOut}
	}
	return res, nil
}

// chatProjects lists the registered projects with the clone folder the tools
// may read: a real clone (directory, .git entry) whose resolved path is under
// an allowed root. The broker's per-project AI switch is NOT consulted (C2).
func (h *handler) chatProjects(ctx context.Context) ([]chat.Project, error) {
	reg, err := h.registryList(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]chat.Project, 0, len(reg.Projects))
	for _, p := range reg.Projects {
		cp := chat.Project{ID: p.ID}
		if p.Provider != nil {
			cp.Provider = *p.Provider
		}
		if p.GitLab != nil {
			cp.Remote = p.GitLab.Project
		}
		if p.Cloned {
			if real, err := filepath.EvalSymlinks(p.Path); err == nil && h.underRoot(real) {
				cp.Dir = real
			}
		}
		out = append(out, cp)
	}
	return out, nil
}

// chatGateSummary reads the task's saved report the way GET /tasks/{id}/report
// does (only a regular file under the report dir) and says category, exit code
// and the check and violation counts.
func (h *handler) chatGateSummary(_ context.Context, t store.Task) string {
	if h.reportDir == "" || t.ReportPath == "" || !filepath.IsAbs(t.ReportPath) {
		return ""
	}
	root, err := filepath.EvalSymlinks(h.reportDir)
	if err != nil {
		return ""
	}
	real, err := filepath.EvalSymlinks(t.ReportPath)
	if err != nil || !strings.HasPrefix(real, filepath.Clean(root)+string(filepath.Separator)) {
		return ""
	}
	f, err := os.OpenFile(real, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(f, maxReportBytes+1))
	if err != nil || len(b) > maxReportBytes {
		return ""
	}
	var rep struct {
		Category   string     `json:"category"`
		ExitCode   int        `json:"exit_code"`
		Checks     []struct{} `json:"checks"`
		Violations []struct {
			Rule string `json:"rule"`
		} `json:"violations"`
	}
	if json.Unmarshal(b, &rep) != nil {
		return ""
	}
	rules := make([]string, 0, len(rep.Violations))
	for i, v := range rep.Violations {
		if i == 10 {
			break
		}
		rules = append(rules, v.Rule)
	}
	return "category=" + rep.Category + " exit_code=" + strconv.Itoa(rep.ExitCode) + " checks=" + strconv.Itoa(len(rep.Checks)) +
		" violations=" + strconv.Itoa(len(rep.Violations)) + " rules=[" + strings.Join(rules, ",") + "]"
}

// recordChat appends the chat_turn ledger event: who, which conversation and
// projects, the file paths read, the counts and the outcome. Never the
// question or the answer.
func (h *handler) recordChat(ev chat.AuditEvent) {
	home, err := gate.Home(h.grants.Home)
	if err != nil {
		log.Printf("orchd: chat turn not recorded in the ledger: home unknown")
		return
	}
	projects, files := ev.Projects, ev.Files
	if projects == nil {
		projects = []string{}
	}
	if files == nil {
		files = []string{}
	}
	err = ledger.Append(policy.OrchLedgerPath(home), "chat_turn", policy.OrchRepo, map[string]any{
		"actor": ev.User, "conversation": ev.Conversation, "projects": projects, "files": files,
		"tool_calls": ev.ToolCalls, "tool_errors": ev.ToolErrors, "hops": ev.Hops, "masked": ev.Masked,
		"tokens_in": ev.TokensIn, "tokens_out": ev.TokensOut, "cost_micro": ev.CostMicro, "result": ev.Result,
	}, h.clock().UTC())
	if err != nil {
		log.Printf("orchd: chat turn not recorded in the ledger")
	}
}

func chatUser(r *http.Request) (string, error) {
	p, ok := PrincipalFrom(r.Context())
	if !ok {
		return "", errUnauthenticated
	}
	return actorOf(p), nil
}

func chatErr(e *chat.Error) *httpError {
	he := &httpError{code: e.Status, msg: e.Message, v1Code: e.Code}
	if len(e.Tools) > 0 {
		he.detail = map[string]any{"tools": e.Tools}
	}
	return he
}

var errChatBadBody = apiErr(http.StatusBadRequest, "bad_request", "요청 본문이 올바르지 않습니다")

// decodeChatTurn reads the strict body: one object, exactly these keys
// (case-sensitive), right types, valid UTF-8.
func decodeChatTurn(w http.ResponseWriter, r *http.Request) (chat.TurnRequest, error) {
	var req chat.TurnRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxChatBody)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return req, errBodyTooLarge
		}
		return req, errChatBadBody
	}
	if !utf8.Valid(raw) {
		return req, errChatBadBody
	}
	var top map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(raw))
	if dec.Decode(&top) != nil || top == nil {
		return req, errChatBadBody
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return req, errChatBadBody
	}
	for k, v := range top {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			// null reads as "not given" for the three optional keys; the message is required
			if k == "conversation_id" || k == "project_id" || k == "task_id" {
				continue
			}
			return req, errChatBadBody
		}
		var err error
		switch k {
		case "conversation_id":
			err = json.Unmarshal(v, &req.ConversationID)
		case "project_id":
			err = json.Unmarshal(v, &req.ProjectID)
		case "message":
			err = json.Unmarshal(v, &req.Message)
		case "task_id":
			if t := bytes.TrimSpace(v); len(t) > 0 && t[0] == '"' {
				return req, errChatBadBody
			}
			err = json.Unmarshal(v, &req.TaskID)
		default:
			return req, errChatBadBody
		}
		if err != nil {
			return req, errChatBadBody
		}
	}
	if _, ok := top["message"]; !ok {
		return req, errChatBadBody
	}
	return req, nil
}

// chatStatus is GET /api/v1/chat/status.
func (h *handler) chatStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.chat.Status(r.Context()))
}

// chatTurn is POST /api/v1/chat/turn (write tier: session + CSRF).
func (h *handler) chatTurn(w http.ResponseWriter, r *http.Request) {
	user, err := chatUser(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	req, err := decodeChatTurn(w, r)
	if err != nil {
		writeErr(w, err)
		return
	}
	at := h.clock()
	if !h.chatLimit.take(user, at) {
		writeErr(w, apiErr(http.StatusTooManyRequests, "rate_limited", "한 시간에 보낼 수 있는 질문 수를 넘었습니다(사용자당 30개)"))
		return
	}
	resp, cerr := h.chat.Turn(r.Context(), user, req)
	if cerr != nil {
		if cerr.Free {
			h.chatLimit.refund(user, at)
		}
		writeErr(w, chatErr(cerr))
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *handler) chatList(w http.ResponseWriter, r *http.Request) {
	user, err := chatUser(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	items, cerr := h.chat.List(r.Context(), user)
	if cerr != nil {
		writeErr(w, chatErr(cerr))
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (h *handler) chatGet(w http.ResponseWriter, r *http.Request) {
	user, err := chatUser(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	d, cerr := h.chat.Get(r.Context(), user, r.PathValue("id"))
	if cerr != nil {
		writeErr(w, chatErr(cerr))
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (h *handler) chatDelete(w http.ResponseWriter, r *http.Request) {
	user, err := chatUser(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if cerr := h.chat.Delete(r.Context(), user, r.PathValue("id")); cerr != nil {
		writeErr(w, chatErr(cerr))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// chatPurge deletes conversations older than the retention once.
func (d *Daemon) chatPurge(ctx context.Context) {
	n, err := d.handler.chat.Purge(ctx)
	if err != nil && ctx.Err() == nil {
		log.Printf("orchd: purge old chat conversations: %v", err)
	}
	if n > 0 {
		log.Printf("orchd: purged %d chat conversations older than %d days", n, chat.RetentionDays)
	}
	if d.chatPurgeHook != nil {
		d.chatPurgeHook(n, err)
	}
}

// chatPurgeLoop purges every chatPurgeEvery (the first run is Run's own call).
func (d *Daemon) chatPurgeLoop(ctx context.Context) {
	t := time.NewTicker(d.chatPurgeEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.chatPurge(ctx)
		}
	}
}
