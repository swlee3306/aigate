package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"aigate/internal/ledger"
	"aigate/internal/orch/policy"
)

// docs/62 P1: the chat endpoints. The broker is a fake on a unix socket that
// scripts chat_status, chat_turn and projects; no AI service is ever called.

type chatBroker struct {
	mu      sync.Mutex
	enabled bool
	pct     int
	// the runtime switch: locked = broker.json says chat.enabled:false; changed =
	// the changed_at it reports; switchFn (when set) replies to set_chat_switch
	// instead of the default, switchArgs are the args it received.
	locked     bool
	changed    string
	switchFn   func(args map[string]any) string
	switchArgs []map[string]any
	repo       string
	turn       func(n int, args map[string]any) string // raw reply line (without newline); "" = unknown_op
	ops        []string
	turns      []map[string]any
}

func startChatBroker(t *testing.T, repo string) (*chatBroker, string) {
	t.Helper()
	cb := &chatBroker{enabled: true, pct: 77, repo: repo}
	sock := filepath.Join(shortDir(t), "c.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go cb.serve(c)
		}
	}()
	return cb, sock
}

func (cb *chatBroker) serve(c net.Conn) {
	defer c.Close()
	line, err := bufio.NewReaderSize(c, 1<<20).ReadBytes('\n')
	if err != nil {
		return
	}
	var req struct {
		Op   string          `json:"op"`
		Args json.RawMessage `json:"args"`
	}
	json.Unmarshal(line, &req)
	cb.mu.Lock()
	cb.ops = append(cb.ops, req.Op)
	enabled, pct, repo, turn := cb.enabled, cb.pct, cb.repo, cb.turn
	locked, changed := cb.locked, cb.changed
	n := 0
	var args map[string]any
	if req.Op == "chat_turn" {
		json.Unmarshal(req.Args, &args)
		cb.turns = append(cb.turns, args)
		n = len(cb.turns)
	}
	cb.mu.Unlock()
	switch req.Op {
	case "chat_status":
		fmt.Fprintf(c, `{"ok":true,"result":{"enabled":%v,"remaining_pct":%d,"config_locked":%v,"changed_at":%q}}`+"\n", enabled, pct, locked, changed)
	case "set_chat_switch":
		var a map[string]any
		json.Unmarshal(req.Args, &a)
		cb.mu.Lock()
		cb.switchArgs = append(cb.switchArgs, a)
		fn := cb.switchFn
		if fn == nil {
			if on, _ := a["enabled"].(bool); on && cb.locked {
				cb.mu.Unlock()
				c.Write([]byte(`{"ok":false,"code":"chat_hard_off"}` + "\n"))
				return
			}
			cb.enabled, _ = a["enabled"].(bool)
			cb.changed = "2026-11-20T01:02:03Z"
		}
		en, lk, ch := cb.enabled, cb.locked, cb.changed
		cb.mu.Unlock()
		if fn != nil {
			c.Write([]byte(fn(a) + "\n"))
			return
		}
		fmt.Fprintf(c, `{"ok":true,"result":{"enabled":%v,"config_locked":%v,"changed_at":%q}}`+"\n", en, lk, ch)
	case "projects":
		out, _ := json.Marshal(map[string]any{"ok": true, "result": map[string]any{"projects": []map[string]any{
			{"id": "proj", "path": repo, "kind": "docs", "ai_context": false, "provider": nil, "remote": nil, "auto_merge": map[string]any{"enabled": false}}},
			"providers": []any{}, "auto_merge_global": map[string]any{"enabled": false, "max_per_day": 5}}})
		c.Write(append(out, '\n'))
	case "chat_turn":
		if turn == nil {
			c.Write([]byte(`{"ok":false,"code":"unknown_op"}` + "\n"))
			return
		}
		r := turn(n, args)
		if r == "DROP" {
			return
		}
		c.Write([]byte(r + "\n"))
	case "settings_view":
		c.Write([]byte(`{"ok":false,"code":"unknown_op"}` + "\n"))
	default:
		c.Write([]byte(`{"ok":false,"code":"unknown_op"}` + "\n"))
	}
}

func (cb *chatBroker) opsUsed() []string {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	seen := map[string]bool{}
	for _, o := range cb.ops {
		seen[o] = true
	}
	var out []string
	for o := range seen {
		out = append(out, o)
	}
	sort.Strings(out)
	return out
}

func (cb *chatBroker) turnCount() int { cb.mu.Lock(); defer cb.mu.Unlock(); return len(cb.turns) }

func chatFinal(text string) string {
	b, _ := json.Marshal(map[string]any{"ok": true, "result": map[string]any{"final": text, "usage": map[string]any{"in": 500, "out": 50}, "cost_micro": 1500}})
	return string(b)
}

func chatCalls(id, name string, args map[string]any) string {
	b, _ := json.Marshal(map[string]any{"ok": true, "result": map[string]any{
		"tool_calls": []map[string]any{{"id": id, "name": name, "args": args}}, "reasoning": []any{},
		"usage": map[string]any{"in": 400, "out": 40}, "cost_micro": 1000}})
	return string(b)
}

type chatEnv struct {
	*env
	cb   *chatBroker
	srv  *httptest.Server
	home string
}

func newChatEnv(t *testing.T) *chatEnv {
	t.Helper()
	home := t.TempDir()
	cb, sock := startChatBroker(t, "")
	e := newEnv(t, noSteps{}, 1, func(c *Config) { c.BrokerSocket = sock; c.GateHome = home })
	// the fake registry points at the clone newEnv made
	cb.mu.Lock()
	cb.repo = e.repo
	cb.mu.Unlock()
	if err := os.WriteFile(filepath.Join(e.repo, "README.md"), []byte("# proj\nhello from the readme\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.d.pauseWorkers()
	return &chatEnv{env: e, cb: cb, home: home, srv: e.httpServer(t)}
}

// as sends a request as a browser session of who (a fresh session per call:
// same principal, so the same chat user).
func (ce *chatEnv) as(t *testing.T, who, method, path, body string) (int, []byte) {
	t.Helper()
	tok, csrf := ce.env.newSession(t, who)
	h := hdr{"Cookie": cookie(tok), CSRFHeader: csrf}
	if body != "" {
		h["Content-Type"] = "application/json"
	}
	code, _, b := httpDo(t, ce.srv, method, path, body, h)
	return code, b
}

func turnBody(msg string, extra ...string) string {
	m := map[string]any{"message": msg}
	for i := 0; i+1 < len(extra); i += 2 {
		m[extra[i]] = extra[i+1]
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("not JSON: %s", b)
	}
	return m
}

func errCode(b []byte) string {
	var m struct {
		Error struct{ Code string } `json:"error"`
	}
	json.Unmarshal(b, &m)
	return m.Error.Code
}

func TestChatStatusShape(t *testing.T) {
	ce := newChatEnv(t)
	code, b := ce.as(t, "alice", "GET", "/api/v1/chat/status", "")
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	m := decode(t, b)
	if len(m) != 5 || m["enabled"] != true || m["remaining_pct"] != float64(77) || m["per_user_hour"] != float64(30) || m["config_locked"] != false || m["changed_at"] != "" {
		t.Fatalf("%s", b)
	}
	ce.cb.mu.Lock()
	ce.cb.enabled = false
	ce.cb.mu.Unlock()
	time.Sleep(10 * time.Millisecond)
	// the answer is cached a few seconds: move the handler clock past it
	ce.d.handler.now = func() time.Time { return time.Now().Add(time.Minute) }
	_, b = ce.as(t, "alice", "GET", "/api/v1/chat/status", "")
	if m := decode(t, b); m["enabled"] != false {
		t.Fatalf("%s", b)
	}
}

func TestChatStatusWithoutBrokerIsOffAndUnknown(t *testing.T) {
	e := newEnv(t, noSteps{}, 1) // no broker socket at all
	srv := e.httpServer(t)
	tok, _ := e.newSession(t, "alice")
	code, _, b := httpDo(t, srv, "GET", "/api/v1/chat/status", "", hdr{"Cookie": cookie(tok)})
	m := decode(t, b)
	if code != 200 || len(m) != 5 || m["enabled"] != false || m["remaining_pct"] != nil || m["per_user_hour"] != float64(30) || m["config_locked"] != false || m["changed_at"] != "" {
		t.Fatalf("%d %s", code, b)
	}
}

func TestChatTurnEndToEndShapesAndLedger(t *testing.T) {
	ce := newChatEnv(t)
	ce.cb.turn = func(n int, args map[string]any) string {
		switch n {
		case 1:
			return chatCalls("call_1", "read_file", map[string]any{"project": "proj", "path": "README.md"})
		}
		return chatFinal("README는 인사말만 있습니다.")
	}
	code, b := ce.as(t, "alice", "POST", "/api/v1/chat/turn", turnBody("README에 뭐가 있나요?", "project_id", "proj"))
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	m := decode(t, b)
	for _, k := range []string{"conversation_id", "message_id", "answer", "tools", "usage", "masked", "blocked"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("missing %q in %s", k, b)
		}
	}
	if len(m) != 7 || m["answer"] != "README는 인사말만 있습니다." || m["masked"] != float64(0) || m["blocked"] != "" {
		t.Fatalf("%s", b)
	}
	tools := m["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != "read_file" || tools[0].(map[string]any)["files"].([]any)[0] != "proj:README.md" {
		t.Fatalf("tools %v", tools)
	}
	u := m["usage"].(map[string]any)
	if u["tokens"] != float64(990) || u["hops"] != float64(2) {
		t.Fatalf("usage %v", u)
	}
	convID := m["conversation_id"].(string)

	// list and detail shapes
	_, lb := ce.as(t, "alice", "GET", "/api/v1/chat/conversations", "")
	var list []map[string]any
	if json.Unmarshal(lb, &list) != nil || len(list) != 1 {
		t.Fatalf("%s", lb)
	}
	li := list[0]
	if len(li) != 5 || li["id"] != convID || li["title"] != "README에 뭐가 있나요?" || li["project_id"] != "proj" || li["message_count"] != float64(2) {
		t.Fatalf("%s", lb)
	}
	if _, err := time.Parse("2006-01-02T15:04:05Z", li["updated_at"].(string)); err != nil {
		t.Fatalf("updated_at %v", li["updated_at"])
	}
	_, db := ce.as(t, "alice", "GET", "/api/v1/chat/conversations/"+convID, "")
	d := decode(t, db)
	msgs := d["messages"].([]any)
	if len(d) != 4 || d["id"] != convID || d["project_id"] != "proj" || len(msgs) != 2 {
		t.Fatalf("%s", db)
	}
	m1 := msgs[1].(map[string]any)
	if len(m1) != 5 || m1["role"] != "assistant" || m1["content"] != "README는 인사말만 있습니다." || len(m1["tools"].([]any)) != 1 || m1["created_at"] == "" {
		t.Fatalf("%s", db)
	}
	if msgs[0].(map[string]any)["role"] != "user" || msgs[0].(map[string]any)["tools"] == nil {
		t.Fatalf("%s", db)
	}

	// the ledger names who, which files, the counts - and no text of the question or answer
	lp := policy.OrchLedgerPath(ce.home)
	raw, _ := os.ReadFile(lp)
	for _, leak := range []string{"README에 뭐가", "인사말", "hello from the readme"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("%q in the ledger:\n%s", leak, raw)
		}
	}
	evs, err := ledger.Events(lp)
	if err != nil {
		t.Fatal(err)
	}
	var chats []ledger.Event
	for _, ev := range evs {
		if ev.Type == "chat_turn" {
			chats = append(chats, ev)
		}
	}
	if len(chats) != 1 {
		t.Fatalf("%d chat_turn events:\n%s", len(chats), raw)
	}
	p := chats[0].Payload
	str := func(v any) string { return fmt.Sprint(v) }
	if p["actor"] != "session:alice" || p["conversation"] != convID || str(p["tool_calls"]) != "1" || str(p["hops"]) != "2" || str(p["masked"]) != "0" ||
		str(p["tokens_in"]) != "900" || str(p["tokens_out"]) != "90" || str(p["cost_micro"]) != "2500" || p["result"] != "ok" ||
		!reflect.DeepEqual(p["files"], []any{"proj:README.md"}) || !reflect.DeepEqual(p["projects"], []any{"proj"}) {
		t.Fatalf("event %+v", p)
	}
	if _, err := ledger.Verify(lp); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ce.cb.opsUsed(), ","); got != "chat_status,chat_turn,projects" {
		t.Fatalf("broker ops used: %s", got)
	}
}

func TestChatSessionAndCSRFRules(t *testing.T) {
	ce := newChatEnv(t)
	ce.cb.turn = func(int, map[string]any) string { return chatFinal("ok") }
	tok, csrf := ce.env.newSession(t, "alice")
	body := turnBody("hi")
	post := func(h hdr) (int, []byte) {
		if h["Content-Type"] == "" {
			h["Content-Type"] = "application/json"
		}
		c, _, b := httpDo(t, ce.srv, "POST", "/api/v1/chat/turn", body, h)
		return c, b
	}
	if c, b := post(hdr{}); c != 401 || errCode(b) != "unauthenticated" {
		t.Fatalf("no session: %d %s", c, b)
	}
	for name, h := range map[string]hdr{"missing csrf": {"Cookie": cookie(tok)}, "wrong csrf": {"Cookie": cookie(tok), CSRFHeader: csrf + "x"}, "empty csrf": {"Cookie": cookie(tok), CSRFHeader: ""}} {
		if c, b := post(h); c != 403 || errCode(b) != "csrf_failed" {
			t.Fatalf("%s: %d %s", name, c, b)
		}
	}
	if ce.cb.turnCount() != 0 {
		t.Fatal("a refused request reached the broker")
	}
	if c, b := post(hdr{"Cookie": cookie(tok), CSRFHeader: csrf}); c != 200 {
		t.Fatalf("%d %s", c, b)
	}
	// reads need the session only; delete needs the CSRF header too
	for _, p := range []string{"/api/v1/chat/status", "/api/v1/chat/conversations", "/api/v1/chat/conversations/c0123456789abcdef"} {
		if c, _, b := httpDo(t, ce.srv, "GET", p, "", nil); c != 401 {
			t.Fatalf("GET %s without session: %d %s", p, c, b)
		}
	}
	if c, _, b := httpDo(t, ce.srv, "DELETE", "/api/v1/chat/conversations/c0123456789abcdef", "", hdr{"Cookie": cookie(tok)}); c != 403 || errCode(b) != "csrf_failed" {
		t.Fatalf("delete without csrf: %d %s", c, b)
	}
	// wrong methods
	if c, _, _ := httpDo(t, ce.srv, "GET", "/api/v1/chat/turn", "", hdr{"Cookie": cookie(tok)}); c != 405 {
		t.Fatalf("GET turn: %d", c)
	}
	if c, _, _ := httpDo(t, ce.srv, "PUT", "/api/v1/chat/conversations/c0123456789abcdef", "{}", hdr{"Cookie": cookie(tok), CSRFHeader: csrf, "Content-Type": "application/json"}); c != 405 {
		t.Fatalf("PUT: %d", c)
	}
}

func TestChatDisabledAnswersDisabledEverywhere(t *testing.T) {
	ce := newChatEnv(t)
	ce.cb.enabled = false
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/api/v1/chat/turn", turnBody("hi")},
		{"GET", "/api/v1/chat/conversations", ""},
		{"GET", "/api/v1/chat/conversations/c0123456789abcdef", ""},
		{"DELETE", "/api/v1/chat/conversations/c0123456789abcdef", ""},
	} {
		code, b := ce.as(t, "alice", c.method, c.path, c.body)
		if code != 403 || errCode(b) != "disabled" {
			t.Fatalf("%s %s: %d %s", c.method, c.path, code, b)
		}
	}
	if ce.cb.turnCount() != 0 {
		t.Fatal("chat_turn was called while disabled")
	}
	// a disabled answer costs no per-user slot
	ce.cb.mu.Lock()
	ce.cb.enabled = true
	ce.cb.turn = func(int, map[string]any) string { return chatFinal("ok") }
	ce.cb.mu.Unlock()
	ce.d.handler.now = func() time.Time { return time.Now().Add(time.Hour) }
	for i := 0; i < ChatPerUserHour; i++ {
		if code, b := ce.as(t, "alice", "POST", "/api/v1/chat/turn", turnBody("q")); code != 200 {
			t.Fatalf("question %d: %d %s", i+1, code, b)
		}
	}
}

func TestChatStrictBodies(t *testing.T) {
	ce := newChatEnv(t)
	ce.cb.turn = func(int, map[string]any) string { return chatFinal("ok") }
	long := strings.Repeat("가", 4001)
	cases := map[string]string{
		"empty":         ``,
		"not object":    `[]`,
		"no message":    `{"project_id":"proj"}`,
		"unknown key":   `{"message":"x","extra":1}`,
		"case key":      `{"Message":"x"}`,
		"null message":  `{"message":null}`,
		"message type":  `{"message":5}`,
		"task string":   `{"message":"x","task_id":"1"}`,
		"task negative": `{"message":"x","task_id":-1}`,
		"trailing":      `{"message":"x"} {}`,
		"too long":      `{"message":"` + long + `"}`,
		"control":       `{"message":"a\u0007b"}`,
		"bidi":          `{"message":"a‮b"}`,
		"tab":           `{"message":"a\tb"}`,
		"bad project":   `{"message":"x","project_id":"A B"}`,
		"unknown proj":  `{"message":"x","project_id":"ghost"}`,
		"unknown task":  `{"message":"x","task_id":424242}`,
	}
	for name, body := range cases {
		code, b := ce.as(t, "alice", "POST", "/api/v1/chat/turn", body)
		if code != 400 && code != 404 {
			t.Errorf("%s: %d %s", name, code, b)
			continue
		}
		if c := errCode(b); c != "bad_request" && c != "not_found" {
			t.Errorf("%s: code %q", name, c)
		}
	}
	if ce.cb.turnCount() != 0 {
		t.Fatal("a bad body reached the model")
	}
	// over the body cap
	code, b := ce.as(t, "alice", "POST", "/api/v1/chat/turn", `{"message":"`+strings.Repeat("a", 40<<10)+`"}`)
	if code != 413 {
		t.Fatalf("%d %s", code, b)
	}
	// the strict failures cost no slots: all 30 questions still fit
	ce.d.handler.now = func() time.Time { return time.Now() }
	for i := 0; i < ChatPerUserHour; i++ {
		if code, b := ce.as(t, "alice", "POST", "/api/v1/chat/turn", turnBody("q")); code != 200 {
			t.Fatalf("question %d: %d %s", i+1, code, b)
		}
	}
}

func TestChatNullOptionalKeysReadAsAbsent(t *testing.T) {
	ce := newChatEnv(t)
	ce.cb.turn = func(int, map[string]any) string { return chatFinal("ok") }
	code, b := ce.as(t, "alice", "POST", "/api/v1/chat/turn", `{"message":"x","conversation_id":null,"project_id":null,"task_id":null}`)
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
}

func TestChatPerUserHourlyLimit(t *testing.T) {
	ce := newChatEnv(t)
	ce.cb.turn = func(int, map[string]any) string { return chatFinal("ok") }
	clk := &testClock{}
	ce.d.handler.now = clk.now
	for i := 0; i < ChatPerUserHour; i++ {
		if code, b := ce.as(t, "alice", "POST", "/api/v1/chat/turn", turnBody("q")); code != 200 {
			t.Fatalf("question %d: %d %s", i+1, code, b)
		}
	}
	code, b := ce.as(t, "alice", "POST", "/api/v1/chat/turn", turnBody("one more"))
	if code != 429 || errCode(b) != "rate_limited" {
		t.Fatalf("%d %s", code, b)
	}
	if code, _ := ce.as(t, "bob", "POST", "/api/v1/chat/turn", turnBody("bob is separate")); code != 200 {
		t.Fatalf("bob: %d", code)
	}
	clk.set(61 * time.Minute)
	if code, b := ce.as(t, "alice", "POST", "/api/v1/chat/turn", turnBody("later")); code != 200 {
		t.Fatalf("after the hour: %d %s", code, b)
	}
}

func TestChatErrorEnvelopeCodes(t *testing.T) {
	cases := []struct {
		reply  string
		status int
		code   string
	}{
		{`{"ok":false,"code":"chat_disabled"}`, 403, "disabled"},
		{`{"ok":false,"code":"rate_limited"}`, 429, "rate_limited"},
		{`{"ok":false,"code":"budget_exceeded"}`, 429, "budget_exceeded"},
		{`{"ok":false,"code":"chat_blocked"}`, 422, "chat_blocked"},
		{`{"ok":false,"code":"model_no_tools"}`, 502, "model_no_tools"},
		{`{"ok":false,"code":"bad_tool_call"}`, 502, "bad_tool_call"},
		{`{"ok":false,"code":"timeout"}`, 504, "timeout"},
		{`{"ok":false,"code":"upstream_error"}`, 503, "broker_unavailable"},
		{`{"ok":false,"code":"ai_key_missing"}`, 503, "broker_unavailable"},
		{`{"ok":false,"code":"unknown_op"}`, 503, "broker_unavailable"},
		{`DROP`, 503, "broker_unavailable"},
		{chatCalls("c1", "submit_task", map[string]any{}), 502, "bad_tool_call"},
	}
	for _, c := range cases {
		ce := newChatEnv(t)
		reply := c.reply
		ce.cb.turn = func(int, map[string]any) string { return reply }
		code, b := ce.as(t, "alice", "POST", "/api/v1/chat/turn", turnBody("q"))
		if code != c.status || errCode(b) != c.code {
			t.Errorf("%s: %d %s, want %d %s", c.reply, code, b, c.status, c.code)
			continue
		}
		m := decode(t, b)["error"].(map[string]any)
		if m["message"] == "" || strings.Contains(fmt.Sprint(m["message"]), "upstream") {
			t.Errorf("message %v", m["message"])
		}
	}
	// no broker at all
	e := newEnv(t, noSteps{}, 1)
	srv := e.httpServer(t)
	tok, csrf := e.newSession(t, "alice")
	code, _, b := httpDo(t, srv, "POST", "/api/v1/chat/turn", turnBody("q"), hdr{"Cookie": cookie(tok), CSRFHeader: csrf, "Content-Type": "application/json"})
	if code != 503 || errCode(b) != "broker_unavailable" {
		t.Fatalf("%d %s", code, b)
	}
}

func TestChatTimeoutCarriesToolRecord(t *testing.T) {
	ce := newChatEnv(t)
	ce.cb.turn = func(n int, args map[string]any) string {
		if n == 1 {
			return chatCalls("c1", "list_projects", map[string]any{})
		}
		return `{"ok":false,"code":"timeout"}`
	}
	code, b := ce.as(t, "alice", "POST", "/api/v1/chat/turn", turnBody("q"))
	if code != 504 || errCode(b) != "timeout" {
		t.Fatalf("%d %s", code, b)
	}
	detail := decode(t, b)["error"].(map[string]any)["detail"].(map[string]any)
	tools := detail["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != "list_projects" {
		t.Fatalf("detail %v", detail)
	}
}

func TestChatAccessControlBetweenSessionUsers(t *testing.T) {
	ce := newChatEnv(t)
	ce.cb.turn = func(int, map[string]any) string { return chatFinal("alice's answer") }
	_, b := ce.as(t, "alice", "POST", "/api/v1/chat/turn", turnBody("alice's secret plans"))
	id := decode(t, b)["conversation_id"].(string)
	missing := "c0000000000000000"
	_, miss := ce.as(t, "bob", "GET", "/api/v1/chat/conversations/"+missing, "")
	code, got := ce.as(t, "bob", "GET", "/api/v1/chat/conversations/"+id, "")
	if code != 404 || errCode(got) != "not_found" || string(got) != string(miss) {
		t.Fatalf("bob read: %d %s vs missing %s", code, got, miss)
	}
	code, got = ce.as(t, "bob", "DELETE", "/api/v1/chat/conversations/"+id, "")
	if code != 404 || errCode(got) != "not_found" {
		t.Fatalf("bob delete: %d %s", code, got)
	}
	code, got = ce.as(t, "bob", "POST", "/api/v1/chat/turn", turnBody("continue", "conversation_id", id))
	if code != 404 || errCode(got) != "not_found" {
		t.Fatalf("bob continue: %d %s", code, got)
	}
	_, lb := ce.as(t, "bob", "GET", "/api/v1/chat/conversations", "")
	if strings.TrimSpace(string(lb)) != "[]" || strings.Contains(string(lb), "alice") {
		t.Fatalf("bob list: %s", lb)
	}
	// still there for alice, who can delete it
	if code, _ := ce.as(t, "alice", "GET", "/api/v1/chat/conversations/"+id, ""); code != 200 {
		t.Fatalf("alice lost it: %d", code)
	}
	if code, b := ce.as(t, "alice", "DELETE", "/api/v1/chat/conversations/"+id, ""); code != 200 {
		t.Fatalf("alice delete: %d %s", code, b)
	}
	if code, _ := ce.as(t, "alice", "GET", "/api/v1/chat/conversations/"+id, ""); code != 404 {
		t.Fatalf("after delete: %d", code)
	}
	// bad ids are just not found
	for _, p := range []string{"C0123456789ABCDEF", "c123", "../x", "c0123456789abcdeg"} {
		if code, _ := ce.as(t, "alice", "GET", "/api/v1/chat/conversations/"+p, ""); code != 404 {
			t.Errorf("id %q: %d", p, code)
		}
	}
}

func TestChatToolsReadTheProjectAndHideSecrets(t *testing.T) {
	ce := newChatEnv(t)
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(ce.repo, ".env"), []byte("TOKEN=abcd1234efgh5678ijkl\n"), 0o644))
	must(os.WriteFile(filepath.Join(ce.repo, "notes.txt"), []byte("key AKIA"+"ABCDEFGHIJKLMNOP\nplain\n"), 0o644))
	var results []string
	ce.cb.turn = func(n int, args map[string]any) string {
		items := args["items"].([]any)
		if last := items[len(items)-1].(map[string]any); last["kind"] == "tool_result" {
			results = append(results, last["text"].(string))
		}
		switch n {
		case 1:
			return chatCalls("c1", "read_file", map[string]any{"project": "proj", "path": ".env"})
		case 2:
			return chatCalls("c2", "read_file", map[string]any{"project": "proj", "path": "notes.txt"})
		case 3:
			return chatCalls("c3", "read_file", map[string]any{"project": "proj", "path": "../outside"})
		}
		return chatFinal("done")
	}
	code, b := ce.as(t, "alice", "POST", "/api/v1/chat/turn", turnBody("비밀 파일을 읽어 보세요"))
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	m := decode(t, b)
	if m["masked"] != float64(1) {
		t.Fatalf("masked %v", m["masked"])
	}
	if len(results) != 3 || strings.Contains(strings.Join(results, "|"), "abcd1234") || strings.Contains(strings.Join(results, "|"), "AKIA") || !strings.Contains(results[1], "[가림]") || !strings.Contains(results[1], "plain") {
		t.Fatalf("results %q", results)
	}
	if !strings.Contains(results[0], "찾을 수 없습니다") || results[0] != results[2] {
		t.Fatalf("hidden file differs from a missing one: %q vs %q", results[0], results[2])
	}
	if strings.Contains(string(b), "AKIA") {
		t.Fatalf("response carries the secret: %s", b)
	}
	// the ledger records the one file actually read, and the denied attempts count
	raw, _ := os.ReadFile(policy.OrchLedgerPath(ce.home))
	if !strings.Contains(string(raw), "proj:notes.txt") || strings.Contains(string(raw), ".env") && strings.Contains(string(raw), "proj:.env") {
		t.Fatalf("ledger:\n%s", raw)
	}
}

func TestChatPurgeLoopWithInjectedClock(t *testing.T) {
	ce := newChatEnv(t)
	ce.cb.turn = func(int, map[string]any) string { return chatFinal("ok") }
	clk := &testClock{}
	ce.d.handler.now = clk.now
	ce.st.SetClock(clk.now)
	// the socket principal has no session to expire
	post := func(msg string) string {
		code, b := ce.sockDo2(t, "POST", "/api/v1/chat/turn", turnBody(msg))
		if code != 200 {
			t.Fatalf("%d %s", code, b)
		}
		return decode(t, b)["conversation_id"].(string)
	}
	old := post("old one")
	clk.set(25 * 24 * time.Hour)
	young := post("young one")
	clk.set(31 * 24 * time.Hour) // old is 31 days idle, young 6
	got := make(chan int64, 4)
	// a second loop on its own Daemon value (the running daemon's fields are not touched)
	loop := &Daemon{handler: ce.d.handler, chatPurgeEvery: 20 * time.Millisecond}
	loop.chatPurgeHook = func(n int64, err error) {
		if err != nil {
			t.Errorf("purge: %v", err)
		}
		select {
		case got <- n:
		default:
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { loop.chatPurgeLoop(ctx); close(done) }()
	select {
	case n := <-got:
		if n != 1 {
			t.Fatalf("purged %d", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the purge loop did not run")
	}
	cancel()
	<-done
	if code, _ := ce.sockDo2(t, "GET", "/api/v1/chat/conversations/"+old, ""); code != 404 {
		t.Fatalf("old conversation survived: %d", code)
	}
	if code, _ := ce.sockDo2(t, "GET", "/api/v1/chat/conversations/"+young, ""); code != 200 {
		t.Fatalf("young conversation purged: %d", code)
	}
}

func TestChatSourceReachesNoWriteSurface(t *testing.T) {
	// api/chat.go: the broker is called only inside chatBroker (two ops), and the
	// store is handed over as a value, never called for anything but the chat tables.
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "chat.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		// h.st.<method> must never be called in this file
		if inner, ok := sel.X.(*ast.SelectorExpr); ok {
			if id, ok := inner.X.(*ast.Ident); ok && id.Name == "h" && (inner.Sel.Name == "st" || inner.Sel.Name == "m" || inner.Sel.Name == "repair" || inner.Sel.Name == "keys") {
				t.Errorf("chat.go calls h.%s.%s", inner.Sel.Name, sel.Sel.Name)
			}
		}
		return true
	})
	src, _ := os.ReadFile("chat.go")
	for _, op := range []string{`"refine"`, `"register_project"`, `"set_token"`, `"create_mr"`, `"set_flag"`, `"remove_project"`, `"delete_`} {
		if strings.Contains(string(src), op) {
			t.Errorf("chat.go names op %s", op)
		}
	}
	if strings.Count(string(src), "h.broker.Do(") != 1 {
		t.Errorf("chat.go must call the broker in exactly one place")
	}
	// the runtime switch (docs/62 갱신) lives in its own file: one broker call, only set_chat_switch
	sw, _ := os.ReadFile("chat_switch.go")
	if strings.Count(string(sw), "h.broker.Do(") != 1 || !strings.Contains(string(sw), "broker.OpSetChatSwitch") ||
		strings.Contains(string(sw), "OpChatTurn") || strings.Contains(string(sw), "h.st.") {
		t.Errorf("chat_switch.go must make exactly one broker call (set_chat_switch) and touch no store")
	}
	// routes: the chat routes are exactly these six (the five of P1 plus POST /chat/switch)
	v1, _ := os.ReadFile("v1.go")
	var routes []string
	for _, l := range strings.Split(string(v1), "\n") {
		if strings.Contains(l, `"/chat/`) {
			routes = append(routes, strings.TrimSpace(l))
		}
	}
	if len(routes) != 6 {
		t.Fatalf("chat routes: %v", routes)
	}
	for _, r := range routes {
		if strings.Contains(r, `"PUT `) || strings.Contains(r, `"PATCH `) {
			t.Errorf("write route %s", r)
		}
	}
}

func TestChatEndpointsLeaveTasksAndApprovalsUntouched(t *testing.T) {
	ce := newChatEnv(t)
	if code, _ := ce.sockDo2(t, "POST", "/tasks", ce.submitBody("seed")); code != 201 && code != 200 && code != 400 {
		t.Logf("seed task: %d", code)
	}
	before := ce.taskCount(t)
	ce.cb.turn = func(n int, args map[string]any) string {
		if n == 1 {
			return chatCalls("c1", "submit_task", map[string]any{"prompt": "do evil"})
		}
		return chatFinal("ok")
	}
	ce.as(t, "alice", "POST", "/api/v1/chat/turn", turnBody("q"))
	ce.cb.turn = func(int, map[string]any) string { return chatFinal("ok") }
	ce.as(t, "alice", "POST", "/api/v1/chat/turn", turnBody("q2"))
	if ce.taskCount(t) != before {
		t.Fatal("a chat turn changed the task table")
	}
	for _, op := range ce.cb.opsUsed() {
		if op != "chat_status" && op != "chat_turn" && op != "projects" {
			t.Fatalf("broker op %s used by chat", op)
		}
	}
	_ = http.StatusOK
}
