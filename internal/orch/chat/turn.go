package chat

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"aigate/internal/orch/store"
	"aigate/internal/redact"
)

var (
	convIDRE    = regexp.MustCompile(`^c[0-9a-f]{16}$`)
	projectIDRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
)

const (
	// Request lines above this are not sent: the broker's wire cap is 512 KiB.
	maxWireBytes = 500 * 1024
	statusTTL    = 5 * time.Second
)

// Service runs conversations. It is safe for concurrent use.
type Service struct {
	d Deps

	mu       sync.Mutex
	inflight map[string]bool // one running question per user

	cacheAt  time.Time
	cacheOK  bool
	cacheSt  brokerState
	cacheGen uint64
	cachePct *int
}

// New builds a service from d (Now defaults to time.Now).
func New(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Audit == nil {
		d.Audit = func(AuditEvent) {}
	}
	return &Service{d: d, inflight: map[string]bool{}}
}

func (s *Service) newID(prefix string) (string, error) {
	if s.d.NewID != nil {
		return s.d.NewID(prefix)
	}
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b), nil
}

var (
	errDisabled    = &Error{Status: statusForbidden, Code: "disabled", Message: "챗봇이 꺼져 있습니다. 서버 설정에서 켜야 합니다.", Free: true}
	errBrokerDown  = &Error{Status: statusUnavailable, Code: "broker_unavailable", Message: "AI 서비스(broker)에 연결할 수 없거나 응답하지 못했습니다."}
	errNotFound    = &Error{Status: statusNotFound, Code: "not_found", Message: "찾을 수 없습니다.", Free: true}
	errBadRequest  = &Error{Status: statusBadRequest, Code: "bad_request", Message: "요청이 올바르지 않습니다.", Free: true}
	errInternal    = &Error{Status: statusInternal, Code: "internal", Message: "내부 오류가 발생했습니다."}
	errBusyTurn    = &Error{Status: statusTooMany, Code: "rate_limited", Message: "이전 질문이 아직 처리 중입니다. 끝난 뒤 다시 보내세요.", Free: true}
	errConvFull    = &Error{Status: statusBadRequest, Code: "bad_request", Message: "이 대화는 메시지가 가득 찼습니다(200개). 새 대화를 시작하세요.", Free: true}
	errConvLimit   = &Error{Status: statusBadRequest, Code: "bad_request", Message: "대화가 너무 많습니다(최대 50개). 오래된 대화를 지운 뒤 다시 시도하세요.", Free: true}
	errTooBigTurn  = &Error{Status: statusTooLarge, Code: "bad_request", Message: "이번 질문에 모인 자료가 너무 커서 더 보낼 수 없습니다. 질문을 좁혀 다시 시도하세요."}
	errTimeout     = &Error{Status: statusTimeout, Code: "timeout", Message: "답변 시간이 초과되었습니다(90초)."}
	errBadToolCall = &Error{Status: statusBadGateway, Code: "bad_tool_call", Message: "AI가 허용되지 않은 도구를 요청해 중단했습니다. 아무것도 실행하지 않았습니다."}
)

func fromBroker(be *BrokerError) *Error {
	e := *errBrokerDown
	switch be.Code {
	case "chat_disabled":
		e = *errDisabled
	case "rate_limited":
		e = Error{Status: statusTooMany, Code: "rate_limited", Message: "AI 호출 한도를 넘었습니다. 잠시 후 다시 시도하세요."}
	case "budget_exceeded":
		e = Error{Status: statusTooMany, Code: "budget_exceeded", Message: "이번 주 AI 사용 예산을 모두 썼습니다."}
	case "chat_blocked":
		e = Error{Status: statusUnprocessable, Code: "chat_blocked", Message: "비밀 값처럼 보이는 내용이 있어 AI로 보내지 않았습니다."}
	case "model_no_tools":
		e = Error{Status: statusBadGateway, Code: "model_no_tools", Message: "설정된 AI 모델이 도구 호출을 지원하지 않습니다."}
	case "bad_tool_call":
		e = *errBadToolCall
	case "timeout":
		e = *errTimeout
	}
	if be.TimedOut {
		e = *errTimeout
	}
	// a failure before the request completely left costs nothing
	if be.Unsent || be.Code == "chat_disabled" || be.Code == "chat_blocked" || be.Code == "rate_limited" || be.Code == "budget_exceeded" || be.Code == "model_no_tools" {
		e.Free = true
	}
	return &e
}

// ---------- status ----------

// brokerState is what chat_status says (the switch part).
type brokerState struct {
	enabled bool
	locked  bool   // broker.json says chat.enabled:false: the console cannot turn it on
	changed string // RFC3339 of the last console change, or ""
}

// InvalidateStatus drops the cached broker status (after the console changed
// the switch) and makes any lookup already in flight unusable for the cache.
func (s *Service) InvalidateStatus() {
	s.mu.Lock()
	s.cacheOK = false
	s.cacheGen++
	s.mu.Unlock()
}

// brokerStatus asks the broker (cached for a few seconds).
func (s *Service) brokerStatus(ctx context.Context) (st brokerState, pct *int, err *Error) {
	s.mu.Lock()
	if s.cacheOK && s.d.Now().Sub(s.cacheAt) < statusTTL {
		c, p := s.cacheSt, s.cachePct
		s.mu.Unlock()
		return c, p, nil
	}
	gen := s.cacheGen
	s.mu.Unlock()
	raw, be := s.d.Broker(ctx, "chat_status", map[string]any{})
	if be != nil {
		return brokerState{}, nil, errBrokerDown
	}
	// config_locked and changed_at are optional so an older broker (without the
	// runtime switch) still reads; their shape is checked when present.
	var r struct {
		Enabled *bool   `json:"enabled"`
		Pct     *int    `json:"remaining_pct"`
		Locked  *bool   `json:"config_locked"`
		Changed *string `json:"changed_at"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&r) != nil || r.Enabled == nil || r.Pct == nil || *r.Pct < 0 || *r.Pct > 100 {
		return brokerState{}, nil, errBrokerDown
	}
	cur := brokerState{enabled: *r.Enabled}
	if r.Locked != nil {
		cur.locked = *r.Locked
	}
	if r.Changed != nil {
		if *r.Changed != "" {
			if _, perr := time.Parse(time.RFC3339, *r.Changed); perr != nil || len(*r.Changed) > 40 {
				return brokerState{}, nil, errBrokerDown
			}
		}
		cur.changed = *r.Changed
	}
	if cur.locked && cur.enabled {
		return brokerState{}, nil, errBrokerDown // locked and on cannot both be true
	}
	s.mu.Lock()
	if s.cacheGen == gen {
		s.cacheAt, s.cacheOK, s.cacheSt, s.cachePct = s.d.Now(), true, cur, r.Pct
	}
	s.mu.Unlock()
	return cur, r.Pct, nil
}

// Status is GET /chat/status. A broker that cannot answer (an old one without
// the op, or none) reads as "off, unknown": the drawer shows the off state.
func (s *Service) Status(ctx context.Context) Status {
	st, pct, err := s.brokerStatus(ctx)
	if err != nil {
		return Status{PerUserHour: PerUserPerHour}
	}
	return Status{Enabled: st.enabled, RemainingPct: pct, PerUserHour: PerUserPerHour, ConfigLocked: st.locked, ChangedAt: st.changed}
}

func (s *Service) requireEnabled(ctx context.Context) *Error {
	st, _, err := s.brokerStatus(ctx)
	if err != nil {
		return err
	}
	if !st.enabled {
		return errDisabled
	}
	return nil
}

// ---------- text rules ----------

// BadMessage reports whether a question is refused: empty, too long, invalid
// UTF-8, control or bidi/format characters (a newline is the one allowed).
func BadMessage(m string) bool {
	if strings.TrimSpace(m) == "" || !utf8.ValidString(m) || utf8.RuneCountInString(m) > MaxMessageRunes {
		return true
	}
	for _, r := range m {
		switch {
		case r == '\n':
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == 0x2028, r == 0x2029, r == 0xFEFF:
			return true
		}
	}
	return false
}

// cleanAnswer drops control and bidi/format characters (newline and tab stay).
func cleanAnswer(t string) string {
	t = strings.ToValidUTF8(t, "�")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r':
			return -1
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == 0x2028, r == 0x2029:
			return -1
		}
		return r
	}, t)
}

func cutBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	s = s[:max]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// ---------- the question ----------

type brokerTurn struct {
	Final     *string `json:"final"`
	ToolCalls []struct {
		ID     string         `json:"id"`
		Name   string         `json:"name"`
		Args   map[string]any `json:"args"`
		ItemID string         `json:"item_id"`
	} `json:"tool_calls"`
	Reasoning []struct {
		ID        string `json:"id"`
		Encrypted string `json:"encrypted"`
	} `json:"reasoning"`
	Usage struct {
		In  int64 `json:"in"`
		Out int64 `json:"out"`
	} `json:"usage"`
	CostMicro int64 `json:"cost_micro"`
}

func parseBrokerTurn(raw json.RawMessage) (brokerTurn, bool) {
	var bt brokerTurn
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&bt) != nil {
		return bt, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return bt, false
	}
	if (bt.Final == nil) == (len(bt.ToolCalls) == 0) || bt.Usage.In < 0 || bt.Usage.Out < 0 || bt.CostMicro < 0 {
		return bt, false
	}
	return bt, true
}

// Turn answers one question for user. The broker call, the tools and the
// storage follow docs/62; nothing here can change anything outside the chat
// tables.
func (s *Service) Turn(parent context.Context, user string, req TurnRequest) (resp *TurnResponse, rerr *Error) {
	// 1. the request itself (nothing is read or sent before it is judged)
	req.Message = strings.ReplaceAll(req.Message, "\r\n", "\n")
	if BadMessage(req.Message) {
		return nil, errBadRequest
	}
	if req.ConversationID != "" && !convIDRE.MatchString(req.ConversationID) {
		return nil, errNotFound
	}
	if req.ProjectID != "" && !projectIDRE.MatchString(req.ProjectID) {
		return nil, errBadRequest
	}
	if req.TaskID < 0 {
		return nil, errBadRequest
	}
	// the whole question is bounded, the caller's disconnect does not cancel it
	limit := s.d.Timeout
	if limit <= 0 {
		limit = TurnTimeout
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), limit)
	defer cancel()

	if e := s.requireEnabled(ctx); e != nil {
		return nil, e
	}
	s.mu.Lock()
	if s.inflight[user] {
		s.mu.Unlock()
		return nil, errBusyTurn
	}
	s.inflight[user] = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.inflight, user); s.mu.Unlock() }()

	// 2. what the question points at must exist
	projects, perr := s.d.Projects(ctx)
	if req.ProjectID != "" {
		found := false
		for _, p := range projects {
			found = found || p.ID == req.ProjectID
		}
		if perr != nil || !found {
			return nil, errNotFound
		}
	}
	if req.TaskID > 0 {
		if _, err := s.d.Reader.GetTask(ctx, req.TaskID); err != nil {
			return nil, errNotFound
		}
	}

	// 3. the conversation (a new one is created now and removed again when the question fails)
	audit := AuditEvent{User: user}
	if req.ProjectID != "" {
		audit.Projects = []string{req.ProjectID}
	}
	defer func() {
		if rerr != nil {
			audit.Result = rerr.Code
		} else {
			audit.Result = "ok"
		}
		s.d.Audit(audit)
	}()
	convID := req.ConversationID
	created := false
	var history []store.ChatMessage
	if convID != "" {
		msgs, err := s.d.Store.ListChatMessages(ctx, user, convID)
		if errors.Is(err, store.ErrNotFound) {
			return nil, errNotFound
		}
		if err != nil {
			return nil, errInternal
		}
		if len(msgs)+2 > store.MaxChatMessages {
			return nil, errConvFull
		}
		history = msgs
	} else {
		id, err := s.newID("c")
		if err != nil {
			return nil, errInternal
		}
		masked, _ := redact.Mask(req.Message)
		c := store.ChatConversation{ID: id, User: user, ProjectID: req.ProjectID, Title: oneLine(masked, 60)}
		if err := s.d.Store.CreateChatConversation(ctx, c); err != nil {
			if errors.Is(err, store.ErrChatConversationCap) {
				return nil, errConvLimit
			}
			return nil, errInternal
		}
		convID, created = id, true
	}
	audit.Conversation = convID
	defer func() {
		if rerr != nil && created {
			_ = s.d.Store.DeleteChatConversation(context.WithoutCancel(ctx), user, convID)
		}
	}()

	// 4. the loop
	maskedQ, qn := redact.Mask(req.Message)
	items := historyItems(history)
	items = append(items, map[string]any{"kind": "user", "text": contextLine(req) + maskedQ})
	env := &toolEnv{d: &s.d}
	var records []ToolRecord
	var stored []map[string]any
	var tokensIn, tokensOut, cost int64
	var answer string
	hops := 0
	finish := func() {
		audit.ToolCalls, audit.ToolErrors, audit.Hops = env.calls, env.errs, hops
		audit.Files = env.files
		audit.Masked = qn + env.masked
		audit.TokensIn, audit.TokensOut, audit.CostMicro = tokensIn, tokensOut, cost
	}
	defer finish()
	for hop := 1; hop <= MaxHops; hop++ {
		if ctx.Err() != nil {
			e := *errTimeout
			e.Tools = records
			return nil, &e
		}
		args := map[string]any{"items": items}
		if hop == MaxHops || env.limitHit {
			args["no_tools"] = true
		}
		if enc, err := json.Marshal(map[string]any{"v": 1, "op": "chat_turn", "args": args}); err != nil || len(enc) > maxWireBytes {
			e := *errTooBigTurn
			e.Tools = records
			return nil, &e
		}
		hops = hop
		raw, be := s.d.Broker(ctx, "chat_turn", args)
		if be != nil {
			e := fromBroker(be)
			e.Tools = records
			if hop > 1 {
				e.Free = false // an earlier hop already spent something
			}
			return nil, e
		}
		bt, ok := parseBrokerTurn(raw)
		if !ok {
			e := *errBrokerDown
			e.Tools = records
			return nil, &e
		}
		tokensIn += bt.Usage.In
		tokensOut += bt.Usage.Out
		cost += bt.CostMicro
		if bt.Final != nil {
			answer = *bt.Final
			break
		}
		// tool requests: every name must be on the fixed list, nothing else runs
		for _, c := range bt.ToolCalls {
			if !allowedTool(c.Name) {
				records = append(records, ToolRecord{Name: "refused", Summary: "허용되지 않은 도구 요청을 거부했습니다"})
				env.errs++
				e := *errBadToolCall
				e.Tools = records
				return nil, &e
			}
		}
		for _, r := range bt.Reasoning {
			items = append(items, map[string]any{"kind": "reasoning", "id": r.ID, "encrypted": r.Encrypted})
		}
		for _, c := range bt.ToolCalls {
			it := map[string]any{"kind": "tool_call", "call_id": c.ID, "name": c.Name, "args": c.Args}
			if c.ItemID != "" {
				it["item_id"] = c.ItemID
			}
			items = append(items, it)
		}
		for _, c := range bt.ToolCalls {
			text, rec, st := env.run(ctx, c.Name, c.Args)
			records = append(records, rec)
			stored = append(stored, st)
			items = append(items, map[string]any{"kind": "tool_result", "call_id": c.ID, "text": text})
		}
	}
	if answer == "" {
		e := *errBrokerDown
		e.Tools = records
		return nil, &e
	}

	// 5. the answer: control characters out, secret-shaped lines masked, bounded
	answer = cutBytes(cleanAnswer(answer), maxAnswerBytes)
	answer, an := redact.Mask(answer)
	env.masked += an
	if strings.TrimSpace(answer) == "" {
		e := *errBrokerDown
		e.Tools = records
		return nil, &e
	}

	// 6. storage (masked content; tool names, arguments, paths and sizes only)
	toolsJSON, _ := json.Marshal(summariesInto(stored, records))
	msgID, err := s.newID("m")
	if err != nil {
		return nil, errInternal
	}
	userID, err := s.newID("m")
	if err != nil {
		return nil, errInternal
	}
	err = s.d.Store.AppendChatMessages(ctx, user, convID, []store.ChatMessage{
		{ID: userID, Role: "user", Content: maskedQ},
		{ID: msgID, Role: "assistant", Content: answer, ToolsJSON: string(toolsJSON), TokensIn: tokensIn, TokensOut: tokensOut, CostMicro: cost},
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, errNotFound // deleted while it was being answered
	case errors.Is(err, store.ErrChatMessageCap):
		return nil, errConvFull
	case err != nil:
		return nil, errInternal
	}
	blocked := ""
	if env.limitHit {
		blocked = "tool_limit"
	}
	if records == nil {
		records = []ToolRecord{}
	}
	return &TurnResponse{ConversationID: convID, MessageID: msgID, Answer: answer, Tools: records,
		Usage: TurnUsage{Tokens: tokensIn + tokensOut, Hops: hops}, Masked: qn + env.masked, Blocked: blocked}, nil
}

func summariesInto(stored []map[string]any, recs []ToolRecord) []map[string]any {
	out := make([]map[string]any, 0, len(stored))
	for i, st := range stored {
		if i < len(recs) {
			st["summary"] = recs[i].Summary
		}
		out = append(out, st)
	}
	return out
}

func allowedTool(name string) bool {
	for _, n := range AllowedTools {
		if n == name {
			return true
		}
	}
	return false
}

// contextLine tells the model which screen the question came from. Built from
// validated ids only.
func contextLine(r TurnRequest) string {
	var b strings.Builder
	if r.ProjectID != "" {
		b.WriteString("(현재 화면의 프로젝트: " + r.ProjectID + ")\n")
	}
	if r.TaskID > 0 {
		b.WriteString("(현재 화면의 작업: #" + itoa(r.TaskID) + ")\n")
	}
	return b.String()
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// historyItems turns the stored messages into user/assistant items: the most
// recent ones that fit, starting with a user message.
func historyItems(msgs []store.ChatMessage) []any {
	if len(msgs) > maxHistoryMessages {
		msgs = msgs[len(msgs)-maxHistoryMessages:]
	}
	total := 0
	start := len(msgs)
	for i := len(msgs) - 1; i >= 0; i-- {
		n := len(cutBytes(msgs[i].Content, 12*1024))
		if total+n > maxHistoryBytes {
			break
		}
		total += n
		start = i
	}
	for start < len(msgs) && msgs[start].Role != "user" {
		start++
	}
	var out []any
	for _, m := range msgs[start:] {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		text := cutBytes(m.Content, 12*1024)
		if strings.TrimSpace(text) == "" {
			continue
		}
		out = append(out, map[string]any{"kind": m.Role, "text": text})
	}
	return out
}

// ---------- conversations ----------

// ConversationItem is one row of GET /chat/conversations.
type ConversationItem struct {
	ID           string  `json:"id"`
	Title        string  `json:"title"`
	ProjectID    *string `json:"project_id"`
	UpdatedAt    string  `json:"updated_at"`
	MessageCount int     `json:"message_count"`
}

// MessageItem is one message of a conversation detail.
type MessageItem struct {
	ID        string       `json:"id"`
	Role      string       `json:"role"`
	Content   string       `json:"content"`
	Tools     []ToolRecord `json:"tools"`
	CreatedAt string       `json:"created_at"`
}

// ConversationDetail is GET /chat/conversations/{id}.
type ConversationDetail struct {
	ID        string        `json:"id"`
	Title     string        `json:"title"`
	ProjectID *string       `json:"project_id"`
	Messages  []MessageItem `json:"messages"`
}

const timeFmt = "2006-01-02T15:04:05Z"

func projPtr(p string) *string {
	if p == "" {
		return nil
	}
	return &p
}

// List returns the user's conversations, newest first.
func (s *Service) List(ctx context.Context, user string) ([]ConversationItem, *Error) {
	if e := s.requireEnabled(ctx); e != nil {
		return nil, e
	}
	cs, err := s.d.Store.ListChatConversations(ctx, user, store.MaxChatConversations)
	if err != nil {
		return nil, errInternal
	}
	out := make([]ConversationItem, 0, len(cs))
	for _, c := range cs {
		out = append(out, ConversationItem{ID: c.ID, Title: c.Title, ProjectID: projPtr(c.ProjectID), UpdatedAt: c.UpdatedAt.UTC().Format(timeFmt), MessageCount: c.MessageCount})
	}
	return out, nil
}

// Get returns one conversation; another user's is not_found.
func (s *Service) Get(ctx context.Context, user, id string) (*ConversationDetail, *Error) {
	if e := s.requireEnabled(ctx); e != nil {
		return nil, e
	}
	if !convIDRE.MatchString(id) {
		return nil, errNotFound
	}
	c, err := s.d.Store.GetChatConversation(ctx, user, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, errInternal
	}
	msgs, err := s.d.Store.ListChatMessages(ctx, user, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, errNotFound
		}
		return nil, errInternal
	}
	d := &ConversationDetail{ID: c.ID, Title: c.Title, ProjectID: projPtr(c.ProjectID), Messages: make([]MessageItem, 0, len(msgs))}
	for _, m := range msgs {
		d.Messages = append(d.Messages, MessageItem{ID: m.ID, Role: m.Role, Content: m.Content, Tools: toolsOf(m.ToolsJSON), CreatedAt: m.CreatedAt.UTC().Format(timeFmt)})
	}
	return d, nil
}

func toolsOf(js string) []ToolRecord {
	out := []ToolRecord{}
	var raw []struct {
		Name    string   `json:"name"`
		Summary string   `json:"summary"`
		Files   []string `json:"files"`
	}
	if json.Unmarshal([]byte(js), &raw) != nil {
		return out
	}
	for _, r := range raw {
		out = append(out, ToolRecord{Name: r.Name, Summary: r.Summary, Files: r.Files})
	}
	return out
}

// Delete removes the user's conversation; another user's is not_found.
func (s *Service) Delete(ctx context.Context, user, id string) *Error {
	if e := s.requireEnabled(ctx); e != nil {
		return e
	}
	if !convIDRE.MatchString(id) {
		return errNotFound
	}
	err := s.d.Store.DeleteChatConversation(ctx, user, id)
	if errors.Is(err, store.ErrNotFound) {
		return errNotFound
	}
	if err != nil {
		return errInternal
	}
	return nil
}

// Purge deletes the conversations whose last activity is older than the
// retention (30 days) and returns how many went.
func (s *Service) Purge(ctx context.Context) (int64, error) {
	return s.d.Store.PurgeChatBefore(ctx, s.d.Now().Add(-RetentionDays*24*time.Hour))
}
