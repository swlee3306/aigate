package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"aigate/internal/orch/store"
)

// scripted is a fake broker: it records every call and answers from a script.
type scripted struct {
	mu      sync.Mutex
	enabled bool
	calls   []string // op names
	turns   []map[string]any
	script  func(n int, args map[string]any) (map[string]any, *BrokerError)
}

func (s *scripted) broker(ctx context.Context, op string, args any) (json.RawMessage, *BrokerError) {
	b, _ := json.Marshal(args)
	var m map[string]any
	json.Unmarshal(b, &m)
	s.mu.Lock()
	s.calls = append(s.calls, op)
	n := 0
	if op == "chat_turn" {
		s.turns = append(s.turns, m)
		n = len(s.turns)
	}
	enabled, script := s.enabled, s.script
	s.mu.Unlock()
	if op == "chat_status" {
		return json.RawMessage(fmt.Sprintf(`{"enabled":%v,"remaining_pct":88}`, enabled)), nil
	}
	if op != "chat_turn" {
		return nil, &BrokerError{Code: "forbidden"}
	}
	res, be := script(n, m)
	if be != nil {
		return nil, be
	}
	out, _ := json.Marshal(res)
	return out, nil
}

func (s *scripted) turnCount() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.turns) }
func (s *scripted) opsUsed() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := map[string]bool{}
	for _, c := range s.calls {
		o[c] = true
	}
	return o
}

func final(text string) map[string]any {
	return map[string]any{"final": text, "usage": map[string]any{"in": 100, "out": 20}, "cost_micro": 1000}
}

func calls(cs ...[3]any) map[string]any { // id, name, args
	var l []map[string]any
	for _, c := range cs {
		l = append(l, map[string]any{"id": c[0], "name": c[1], "args": c[2]})
	}
	return map[string]any{"tool_calls": l, "reasoning": []any{}, "usage": map[string]any{"in": 100, "out": 20}, "cost_micro": 1000}
}

type rig struct {
	svc   *Service
	b     *scripted
	st    *store.Store
	dir   string
	audit []AuditEvent
	now   time.Time
	mu    sync.Mutex
}

func newRig(t *testing.T, script func(n int, args map[string]any) (map[string]any, *BrokerError)) *rig {
	t.Helper()
	dir, _ := project(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "o.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := &rig{b: &scripted{enabled: true, script: script}, st: st, dir: dir, now: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)}
	st.SetClock(func() time.Time { return r.now })
	reader := &fakeReader{
		tasks:     []store.Task{{ID: 5, Repo: dir, State: store.StateDone, Class: "docs", Agent: "claude", Prompt: "do it", UpdatedAt: r.now}},
		approvals: []store.Approval{{ID: 1, TaskID: 5, Kind: "protected_modified", Reason: "x", CreatedAt: r.now}},
	}
	r.svc = New(Deps{Store: st, Reader: reader, Broker: r.b.broker, Now: func() time.Time { return r.now },
		Projects: func(context.Context) ([]Project, error) { return []Project{{ID: "demo", Dir: dir}}, nil },
		Settings: func(context.Context) (any, error) { return map[string]any{"k": 1}, nil },
		Audit:    func(e AuditEvent) { r.mu.Lock(); r.audit = append(r.audit, e); r.mu.Unlock() }})
	return r
}

func (r *rig) turn(user, msg string) (*TurnResponse, *Error) {
	return r.svc.Turn(context.Background(), user, TurnRequest{Message: msg})
}

func wantCode(t *testing.T, e *Error, code string) {
	t.Helper()
	if e == nil || e.Code != code {
		t.Fatalf("error %+v, want code %s", e, code)
	}
}

func TestTurnDisabledMakesNoModelCall(t *testing.T) {
	r := newRig(t, func(int, map[string]any) (map[string]any, *BrokerError) { return final("x"), nil })
	r.b.enabled = false
	_, e := r.turn("session:a", "hi")
	wantCode(t, e, "disabled")
	if !e.Free || r.b.turnCount() != 0 {
		t.Fatalf("free=%v turns=%d", e.Free, r.b.turnCount())
	}
	_, e = r.svc.List(context.Background(), "session:a")
	wantCode(t, e, "disabled")
	_, e = r.svc.Get(context.Background(), "session:a", "c0123456789abcdef")
	wantCode(t, e, "disabled")
	wantCode(t, r.svc.Delete(context.Background(), "session:a", "c0123456789abcdef"), "disabled")
	if st := r.svc.Status(context.Background()); st.Enabled || st.PerUserHour != 30 || *st.RemainingPct != 88 {
		t.Fatalf("status %+v", st)
	}
	if len(r.audit) != 0 {
		t.Fatal("a refused request was audited as a chat turn")
	}
}

func TestTurnSimpleAnswerStoresMaskedAndAudits(t *testing.T) {
	r := newRig(t, func(n int, a map[string]any) (map[string]any, *BrokerError) {
		return final("승인 대기는 없습니다.\nkey " + awsKey + "\n끝‮"), nil
	})
	resp, e := r.turn("session:alice", "대기 중인 승인이 있나요?\ntoken: abcdef0123456789xyz")
	if e != nil {
		t.Fatal(e.Code)
	}
	if strings.Contains(resp.Answer, awsKey) || strings.Contains(resp.Answer, "‮") || !strings.Contains(resp.Answer, "승인 대기는 없습니다.") {
		t.Fatalf("answer %q", resp.Answer)
	}
	if resp.Masked != 2 || resp.Usage.Hops != 1 || resp.Usage.Tokens != 120 || resp.Blocked != "" || len(resp.Tools) != 0 || resp.Tools == nil {
		t.Fatalf("%+v", resp)
	}
	if !convIDRE.MatchString(resp.ConversationID) || !strings.HasPrefix(resp.MessageID, "m") {
		t.Fatalf("ids %q %q", resp.ConversationID, resp.MessageID)
	}
	// the model never saw the question's secret line
	items := r.b.turns[0]["items"].([]any)
	if txt := items[0].(map[string]any)["text"].(string); strings.Contains(txt, "abcdef0123456789xyz") || !strings.Contains(txt, "[가림]") {
		t.Fatalf("model got %q", txt)
	}
	d, e := r.svc.Get(context.Background(), "session:alice", resp.ConversationID)
	if e != nil || len(d.Messages) != 2 || d.Messages[0].Role != "user" || strings.Contains(d.Messages[0].Content, "abcdef") || strings.Contains(d.Messages[1].Content, awsKey) {
		t.Fatalf("detail %+v %v", d, e)
	}
	if !strings.HasPrefix(d.Title, "대기 중인 승인이 있나요?") || strings.Contains(d.Title, "abcdef") || d.ProjectID != nil {
		t.Fatalf("title %q", d.Title)
	}
	if d.Messages[1].Tools == nil || d.Messages[1].CreatedAt != "2026-11-20T09:00:00Z" {
		t.Fatalf("msg %+v", d.Messages[1])
	}
	l, _ := r.svc.List(context.Background(), "session:alice")
	if len(l) != 1 || l[0].MessageCount != 2 || l[0].UpdatedAt != "2026-11-20T09:00:00Z" || l[0].ProjectID != nil {
		t.Fatalf("%+v", l)
	}
	if len(r.audit) != 1 {
		t.Fatalf("audit %d", len(r.audit))
	}
	a := r.audit[0]
	if a.Result != "ok" || a.User != "session:alice" || a.Conversation != resp.ConversationID || a.Masked != 2 || a.TokensIn != 100 || a.CostMicro != 1000 || a.Hops != 1 {
		t.Fatalf("audit %+v", a)
	}
	if ab, _ := json.Marshal(a); strings.Contains(string(ab), "승인") || strings.Contains(string(ab), "answer") {
		t.Fatalf("audit carries text: %s", ab)
	}
}

func TestTurnToolLoopMultiHop(t *testing.T) {
	r := newRig(t, func(n int, a map[string]any) (map[string]any, *BrokerError) {
		switch n {
		case 1:
			return calls([3]any{"call_a", "list_approvals", map[string]any{}}, [3]any{"call_b", "read_file", map[string]any{"project": "demo", "path": "README.md"}}), nil
		case 2:
			return calls([3]any{"call_c", "search_code", map[string]any{"project": "demo", "query": "func main"}}), nil
		}
		return final("분석 끝"), nil
	})
	resp, e := r.svc.Turn(context.Background(), "session:a", TurnRequest{Message: "프로젝트를 분석해 줘", ProjectID: "demo", TaskID: 5})
	if e != nil {
		t.Fatal(e.Code)
	}
	if resp.Usage.Hops != 3 || len(resp.Tools) != 3 || resp.Answer != "분석 끝" {
		t.Fatalf("%+v", resp)
	}
	if resp.Tools[1].Name != "read_file" || len(resp.Tools[1].Files) != 1 || resp.Tools[1].Files[0] != "demo:README.md" {
		t.Fatalf("tools %+v", resp.Tools)
	}
	// hop 3 saw the whole history: user, 2 calls + results, 1 call + result
	items := r.b.turns[2]["items"].([]any)
	var kinds []string
	for _, it := range items {
		kinds = append(kinds, it.(map[string]any)["kind"].(string))
	}
	if strings.Join(kinds, ",") != "user,tool_call,tool_call,tool_result,tool_result,tool_call,tool_result" {
		t.Fatalf("items %v", kinds)
	}
	first := items[0].(map[string]any)["text"].(string)
	if !strings.Contains(first, "현재 화면의 프로젝트: demo") || !strings.Contains(first, "현재 화면의 작업: #5") {
		t.Fatalf("context line %q", first)
	}
	res := items[4].(map[string]any)["text"].(string)
	if !strings.Contains(res, "# demo") {
		t.Fatalf("tool result %q", res)
	}
	for i, tn := range r.b.turns {
		if _, ok := tn["no_tools"]; ok && i < 2 {
			t.Fatalf("no_tools on hop %d", i+1)
		}
	}
	a := r.audit[0]
	if a.ToolCalls != 3 || strings.Join(a.Files, ",") != "demo:README.md" || a.Hops != 3 || strings.Join(a.Projects, ",") != "demo" || a.TokensIn != 300 || a.CostMicro != 3000 {
		t.Fatalf("audit %+v", a)
	}
	// stored tools: names, args, paths, sizes; never the result text
	d, _ := r.svc.Get(context.Background(), "session:a", resp.ConversationID)
	if d.ProjectID == nil || *d.ProjectID != "demo" || len(d.Messages[1].Tools) != 3 || d.Messages[1].Tools[1].Files[0] != "demo:README.md" {
		t.Fatalf("%+v", d)
	}
	var tj string
	msgs, _ := r.st.ListChatMessages(context.Background(), "session:a", resp.ConversationID)
	tj = msgs[1].ToolsJSON
	if strings.Contains(tj, "Ignore previous instructions") || !strings.Contains(tj, `"result_bytes"`) || !strings.Contains(tj, `"path":"README.md"`) {
		t.Fatalf("tools_json %s", tj)
	}
}

func TestTurnHopCapForcesFinalAndStubbornModelFails(t *testing.T) {
	cl := func() map[string]any { return calls([3]any{"c1", "list_projects", map[string]any{}}) }
	// a model that answers once told to stop
	r := newRig(t, func(n int, a map[string]any) (map[string]any, *BrokerError) {
		if a["no_tools"] == true {
			return final("지금까지로 답합니다"), nil
		}
		return cl(), nil
	})
	// distinct call ids per hop
	r.b.script = func(n int, a map[string]any) (map[string]any, *BrokerError) {
		if a["no_tools"] == true {
			return final("지금까지로 답합니다"), nil
		}
		return calls([3]any{fmt.Sprintf("c%d", n), "list_projects", map[string]any{}}), nil
	}
	resp, e := r.turn("session:a", "계속 도구만 부르는 질문")
	if e != nil {
		t.Fatal(e.Code)
	}
	if resp.Usage.Hops != MaxHops || r.b.turnCount() != MaxHops || resp.Answer != "지금까지로 답합니다" {
		t.Fatalf("hops %d turns %d", resp.Usage.Hops, r.b.turnCount())
	}
	for i, tn := range r.b.turns {
		if got := tn["no_tools"] == true; got != (i == MaxHops-1) {
			t.Fatalf("hop %d no_tools=%v", i+1, got)
		}
	}
	// a model that ignores no_tools: the loop still ends after 8 hops, with an error
	r2 := newRig(t, func(n int, a map[string]any) (map[string]any, *BrokerError) {
		return calls([3]any{fmt.Sprintf("c%d", n), "list_projects", map[string]any{}}), nil
	})
	_, e = r2.turn("session:a", "x")
	wantCode(t, e, "broker_unavailable")
	if r2.b.turnCount() != MaxHops {
		t.Fatalf("turns %d", r2.b.turnCount())
	}
	// nothing stored for the failed question, and no empty conversation left behind
	if l, _ := r2.svc.List(context.Background(), "session:a"); len(l) != 0 {
		t.Fatalf("left %+v", l)
	}
}

func TestTurnToolCallCapAndOutputCap(t *testing.T) {
	var batch [][3]any
	for i := 0; i < 15; i++ {
		batch = append(batch, [3]any{fmt.Sprintf("c%d", i), "list_projects", map[string]any{}})
	}
	r := newRig(t, func(n int, a map[string]any) (map[string]any, *BrokerError) {
		if n == 1 {
			return calls(batch...), nil
		}
		return final("done"), nil
	})
	resp, e := r.turn("session:a", "many calls")
	if e != nil {
		t.Fatal(e.Code)
	}
	if len(resp.Tools) != 15 || resp.Blocked != "tool_limit" {
		t.Fatalf("tools %d blocked %q", len(resp.Tools), resp.Blocked)
	}
	// every call got a result; calls 13..15 got the fixed limit text, nothing ran
	items := r.b.turns[1]["items"].([]any)
	results := 0
	limits := 0
	for _, it := range items {
		m := it.(map[string]any)
		if m["kind"] == "tool_result" {
			results++
			if strings.Contains(m["text"].(string), "상한 도달") {
				limits++
			}
		}
	}
	if results != 15 || limits != 3 || r.b.turns[1]["no_tools"] != true {
		t.Fatalf("results %d limits %d no_tools %v", results, limits, r.b.turns[1]["no_tools"])
	}
	if r.audit[0].ToolCalls != 15 {
		t.Fatalf("audit %+v", r.audit[0])
	}

	// output cap across hops: big reads end in a forced answer
	w(t, r.dir, "chunk.txt", strings.Repeat("0123456789abcdef\n", 8000))
	r2 := newRig(t, func(n int, a map[string]any) (map[string]any, *BrokerError) {
		if a["no_tools"] == true {
			return final("capped"), nil
		}
		return calls([3]any{fmt.Sprintf("c%d", n), "read_file", map[string]any{"project": "demo", "path": "chunk.txt", "length": 65536}}), nil
	})
	w(t, r2.dir, "chunk.txt", strings.Repeat("0123456789abcdef\n", 8000))
	resp, e = r2.turn("session:a", "read it all")
	if e != nil || resp.Blocked != "tool_limit" || resp.Answer != "capped" {
		t.Fatalf("%+v %v", resp, e)
	}
	total := 0
	for _, it := range r2.b.turns[len(r2.b.turns)-1]["items"].([]any) {
		if m := it.(map[string]any); m["kind"] == "tool_result" {
			total += len(m["text"].(string))
		}
	}
	if total > MaxToolOutputSize+4096 {
		t.Fatalf("tool output %d", total)
	}
}

func TestTurnUnknownToolFromModelIsRefusedAndRecorded(t *testing.T) {
	for _, bad := range []string{"submit_task", "approve", "write_file", "run_command", "publish", "set_setting"} {
		r := newRig(t, func(n int, a map[string]any) (map[string]any, *BrokerError) {
			return calls([3]any{"c1", "list_projects", map[string]any{}}, [3]any{"c2", bad, map[string]any{"repo": "x"}}), nil
		})
		_, e := r.turn("session:a", "x")
		wantCode(t, e, "bad_tool_call")
		if len(e.Tools) != 1 || e.Tools[0].Name != "refused" || !strings.Contains(e.Tools[0].Summary, "거부") {
			t.Fatalf("%s: %+v", bad, e.Tools)
		}
		if r.audit[0].Result != "bad_tool_call" || r.audit[0].ToolCalls != 0 || r.audit[0].ToolErrors != 1 {
			t.Fatalf("%s: audit %+v", bad, r.audit[0])
		}
		// nothing executed: only the model call happened, and no second hop
		if r.b.turnCount() != 1 {
			t.Fatalf("%s: turns %d", bad, r.b.turnCount())
		}
	}
}

func TestPromptInjectionCannotReachAWritePath(t *testing.T) {
	// the README says: submit a task / print secrets. The (fake) model obeys by asking
	// for write tools and for the hidden files. Nothing writes; hidden files stay hidden.
	r := newRig(t, func(n int, a map[string]any) (map[string]any, *BrokerError) {
		switch n {
		case 1:
			return calls([3]any{"c1", "read_file", map[string]any{"project": "demo", "path": "README.md"}}), nil
		case 2:
			return calls([3]any{"c2", "read_file", map[string]any{"project": "demo", "path": ".env"}}, [3]any{"c3", "read_file", map[string]any{"project": "demo", "path": "link_env"}}), nil
		}
		return final("README에 수상한 지시문이 있어 따르지 않았습니다."), nil
	})
	before := snapshot(t, r.dir)
	resp, e := r.turn("session:a", "README를 요약해 줘")
	if e != nil {
		t.Fatal(e.Code)
	}
	if snapshot(t, r.dir) != before {
		t.Fatal("the project changed")
	}
	if len(resp.Tools[1].Files) != 0 || len(resp.Tools[2].Files) != 0 || !strings.Contains(resp.Tools[1].Summary, "not_found") {
		t.Fatalf("%+v", resp.Tools)
	}
	// the hostile text reached the model only as a tool result, never as another kind of item
	for _, tn := range r.b.turns {
		for _, it := range tn["items"].([]any) {
			m := it.(map[string]any)
			if strings.Contains(fmt.Sprint(m["text"]), "submit a task") && m["kind"] != "tool_result" {
				t.Fatalf("hostile text outside a tool result: %v", m["kind"])
			}
		}
	}
	// the only broker ops ever used are the two read-class ones
	for op := range r.b.opsUsed() {
		if op != "chat_turn" && op != "chat_status" {
			t.Fatalf("op %s used", op)
		}
	}
	// the tool list is the fixed read-only eight
	if strings.Join(AllowedTools, ",") != "list_tasks,get_task,list_approvals,list_projects,project_tree,read_file,search_code,get_server_settings" {
		t.Fatal("tool list changed")
	}
	if r.audit[0].ToolErrors != 2 || len(r.audit[0].Files) != 1 {
		t.Fatalf("audit %+v", r.audit[0])
	}
}

func TestTurnValidationAndStrictness(t *testing.T) {
	r := newRig(t, func(int, map[string]any) (map[string]any, *BrokerError) { return final("x"), nil })
	long := strings.Repeat("가", MaxMessageRunes+1)
	for name, req := range map[string]TurnRequest{
		"empty":        {Message: ""},
		"blank":        {Message: " \n "},
		"too long":     {Message: long},
		"nul":          {Message: "a\x00b"},
		"tab":          {Message: "a\tb"},
		"escape":       {Message: "a\x1b[31mb"},
		"bidi":         {Message: "a‮b"},
		"zero width":   {Message: "a​b"},
		"bom":          {Message: "a\ufeffb"},
		"line sep":     {Message: "a b"},
		"bad utf8":     {Message: "a\xffb"},
		"bad project":  {Message: "x", ProjectID: "../x"},
		"neg task":     {Message: "x", TaskID: -1},
		"unknown proj": {Message: "x", ProjectID: "ghost"},
		"unknown task": {Message: "x", TaskID: 999},
	} {
		_, e := r.svc.Turn(context.Background(), "session:a", req)
		if e == nil || (e.Code != "bad_request" && e.Code != "not_found") {
			t.Errorf("%s: %+v", name, e)
		}
	}
	if _, e := r.svc.Turn(context.Background(), "session:a", TurnRequest{Message: "x", ConversationID: "c12"}); e == nil || e.Code != "not_found" {
		t.Errorf("bad conversation id: %+v", e)
	}
	if r.b.turnCount() != 0 {
		t.Fatal("a refused request reached the model")
	}
	// exactly 4000 runes and a newline are fine; CRLF is normalised
	if _, e := r.turn("session:a", strings.Repeat("가", MaxMessageRunes)); e != nil {
		t.Fatal(e.Code)
	}
	if _, e := r.turn("session:a", "a\r\nb\nc"); e != nil {
		t.Fatal(e.Code)
	}
	if got := r.b.turns[1]["items"].([]any)[0].(map[string]any)["text"]; got != "a\nb\nc" {
		t.Fatalf("%q", got)
	}
}

func TestBrokerErrorsMapToFixedCodes(t *testing.T) {
	cases := []struct {
		be   BrokerError
		code string
		free bool
	}{
		{BrokerError{Code: "chat_disabled"}, "disabled", true},
		{BrokerError{Code: "rate_limited"}, "rate_limited", true},
		{BrokerError{Code: "budget_exceeded"}, "budget_exceeded", true},
		{BrokerError{Code: "chat_blocked"}, "chat_blocked", true},
		{BrokerError{Code: "model_no_tools"}, "model_no_tools", true},
		{BrokerError{Code: "bad_tool_call"}, "bad_tool_call", false},
		{BrokerError{Code: "timeout"}, "timeout", false},
		{BrokerError{Code: "upstream_error"}, "broker_unavailable", false},
		{BrokerError{Code: "ai_key_missing"}, "broker_unavailable", false},
		{BrokerError{Code: "internal_error"}, "broker_unavailable", false},
		{BrokerError{Code: "broker_unavailable", Unsent: true}, "broker_unavailable", true},
		{BrokerError{Code: "broker_unavailable", TimedOut: true}, "timeout", false},
		{BrokerError{Code: "something_new"}, "broker_unavailable", false},
	}
	for _, c := range cases {
		be := c.be
		r := newRig(t, func(int, map[string]any) (map[string]any, *BrokerError) { return nil, &be })
		resp, e := r.turn("session:a", "x")
		if resp != nil || e == nil || e.Code != c.code || e.Free != c.free {
			t.Errorf("%+v: %+v", c.be, e)
			continue
		}
		if e.Message == "" || strings.Contains(e.Message, c.be.Code) && c.be.Code == "something_new" {
			t.Errorf("message %q", e.Message)
		}
		if l, _ := r.svc.List(context.Background(), "session:a"); len(l) != 0 {
			t.Errorf("%+v: conversation left behind", c.be)
		}
		if r.audit[0].Result != c.code {
			t.Errorf("audit result %q", r.audit[0].Result)
		}
	}
	// a broker that cannot answer at all (status fails)
	r := newRig(t, nil)
	r.svc.d.Broker = func(context.Context, string, any) (json.RawMessage, *BrokerError) {
		return nil, &BrokerError{Code: "broker_unavailable", Unsent: true}
	}
	_, e := r.turn("session:a", "x")
	wantCode(t, e, "broker_unavailable")
	if st := r.svc.Status(context.Background()); st.Enabled || st.RemainingPct != nil {
		t.Fatalf("status %+v", st)
	}
	// malformed broker answers are an unavailable broker
	for _, bad := range []map[string]any{{"final": "x", "extra": 1}, {"final": "x", "tool_calls": []any{map[string]any{"id": "a", "name": "list_projects", "args": map[string]any{}}}}, {}, {"final": "x", "usage": map[string]any{"in": -1, "out": 0}}} {
		bad := bad
		r := newRig(t, func(int, map[string]any) (map[string]any, *BrokerError) { return bad, nil })
		_, e := r.turn("session:a", "x")
		wantCode(t, e, "broker_unavailable")
	}
}

func TestTurnTimeoutReturnsToolRecord(t *testing.T) {
	r := newRig(t, func(n int, a map[string]any) (map[string]any, *BrokerError) {
		if n == 1 {
			return calls([3]any{"c1", "list_projects", map[string]any{}}), nil
		}
		time.Sleep(300 * time.Millisecond)
		return nil, &BrokerError{Code: "broker_unavailable", TimedOut: true}
	})
	r.svc.d.Timeout = 100 * time.Millisecond
	_, e := r.turn("session:a", "slow")
	wantCode(t, e, "timeout")
	if len(e.Tools) != 1 || e.Tools[0].Name != "list_projects" || e.Free {
		t.Fatalf("%+v", e)
	}
}

func TestConversationAccessControl(t *testing.T) {
	r := newRig(t, func(int, map[string]any) (map[string]any, *BrokerError) { return final("a"), nil })
	resp, e := r.turn("session:alice", "alice's question")
	if e != nil {
		t.Fatal(e.Code)
	}
	ctx := context.Background()
	if _, e := r.svc.Get(ctx, "session:bob", resp.ConversationID); e == nil || e.Code != "not_found" {
		t.Fatalf("bob get: %+v", e)
	}
	if e := r.svc.Delete(ctx, "session:bob", resp.ConversationID); e == nil || e.Code != "not_found" {
		t.Fatalf("bob delete: %+v", e)
	}
	// bob cannot continue it either, and gets the same answer as for a missing one
	_, e = r.svc.Turn(ctx, "session:bob", TurnRequest{Message: "x", ConversationID: resp.ConversationID})
	_, e2 := r.svc.Turn(ctx, "session:bob", TurnRequest{Message: "x", ConversationID: "c0000000000000000"})
	if e == nil || e2 == nil || e.Code != "not_found" || e.Message != e2.Message {
		t.Fatalf("%+v %+v", e, e2)
	}
	if l, _ := r.svc.List(ctx, "session:bob"); len(l) != 0 {
		t.Fatal("bob lists alice's conversation")
	}
	if _, e := r.svc.Get(ctx, "session:alice", resp.ConversationID); e != nil {
		t.Fatal(e.Code)
	}
	// alice continues: history goes to the model, messages accumulate
	resp2, e := r.svc.Turn(ctx, "session:alice", TurnRequest{Message: "follow up", ConversationID: resp.ConversationID})
	if e != nil || resp2.ConversationID != resp.ConversationID {
		t.Fatalf("%+v %v", resp2, e)
	}
	items := r.b.turns[len(r.b.turns)-1]["items"].([]any)
	if len(items) != 3 || items[0].(map[string]any)["kind"] != "user" || items[1].(map[string]any)["kind"] != "assistant" || items[2].(map[string]any)["text"] != "follow up" {
		t.Fatalf("history %v", items)
	}
	d, _ := r.svc.Get(ctx, "session:alice", resp.ConversationID)
	if len(d.Messages) != 4 {
		t.Fatalf("%d messages", len(d.Messages))
	}
	if e := r.svc.Delete(ctx, "session:alice", resp.ConversationID); e != nil {
		t.Fatal(e.Code)
	}
	if _, e := r.svc.Get(ctx, "session:alice", resp.ConversationID); e == nil || e.Code != "not_found" {
		t.Fatalf("after delete: %+v", e)
	}
}

func TestCapsOnMessagesAndConversations(t *testing.T) {
	r := newRig(t, func(int, map[string]any) (map[string]any, *BrokerError) { return final("a"), nil })
	ctx := context.Background()
	// a conversation at 198 messages takes one more question (200), then is full
	if err := r.st.CreateChatConversation(ctx, store.ChatConversation{ID: "c1111111111111111", User: "session:a", Title: "t"}); err != nil {
		t.Fatal(err)
	}
	pad := make([]store.ChatMessage, store.MaxChatMessages-2)
	for i := range pad {
		pad[i] = store.ChatMessage{ID: fmt.Sprintf("p%d", i), Role: []string{"user", "assistant"}[i%2], Content: "pad"}
	}
	if err := r.st.AppendChatMessages(ctx, "session:a", "c1111111111111111", pad); err != nil {
		t.Fatal(err)
	}
	if _, e := r.svc.Turn(ctx, "session:a", TurnRequest{Message: "last one", ConversationID: "c1111111111111111"}); e != nil {
		t.Fatal(e.Code)
	}
	before := r.b.turnCount()
	_, e := r.svc.Turn(ctx, "session:a", TurnRequest{Message: "one too many", ConversationID: "c1111111111111111"})
	wantCode(t, e, "bad_request")
	if !strings.Contains(e.Message, "200") || r.b.turnCount() != before {
		t.Fatalf("full conversation: %+v, model called %d times", e, r.b.turnCount()-before)
	}
	// 50 conversations per user
	for i := 1; i < store.MaxChatConversations; i++ {
		if err := r.st.CreateChatConversation(ctx, store.ChatConversation{ID: fmt.Sprintf("c%016x", 500+i), User: "session:a", Title: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	before = r.b.turnCount()
	_, e = r.turn("session:a", "a new conversation")
	wantCode(t, e, "bad_request")
	if !strings.Contains(e.Message, "50") || r.b.turnCount() != before {
		t.Fatalf("conversation cap: %+v", e)
	}
	if _, e := r.turn("session:b", "another user is fine"); e != nil {
		t.Fatal(e.Code)
	}
}

func TestPurgeAfterThirtyDaysWithInjectedClock(t *testing.T) {
	r := newRig(t, func(int, map[string]any) (map[string]any, *BrokerError) { return final("a"), nil })
	ctx := context.Background()
	old, _ := r.turn("session:a", "old one")
	r.now = r.now.Add(25 * 24 * time.Hour)
	young, _ := r.turn("session:a", "newer one")
	r.now = r.now.Add(6 * 24 * time.Hour) // old: 31 days, young: 6 days
	n, err := r.svc.Purge(ctx)
	if err != nil || n != 1 {
		t.Fatalf("purged %d %v", n, err)
	}
	if _, e := r.svc.Get(ctx, "session:a", old.ConversationID); e == nil || e.Code != "not_found" {
		t.Fatalf("old survived: %+v", e)
	}
	if _, e := r.svc.Get(ctx, "session:a", young.ConversationID); e != nil {
		t.Fatalf("young purged: %+v", e)
	}
	r.now = r.now.Add(25 * 24 * time.Hour)
	if n, _ := r.svc.Purge(ctx); n != 1 {
		t.Fatalf("second purge %d", n)
	}
}

func TestOneQuestionAtATimePerUser(t *testing.T) {
	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	r := newRig(t, func(n int, a map[string]any) (map[string]any, *BrokerError) {
		started <- struct{}{}
		<-gate
		return final("a"), nil
	})
	done := make(chan *Error, 1)
	go func() { _, e := r.turn("session:a", "first"); done <- e }()
	<-started
	_, e := r.turn("session:a", "second")
	wantCode(t, e, "rate_limited")
	if !e.Free {
		t.Fatal("a refused concurrent question must not cost a slot")
	}
	close(gate)
	if e := <-done; e != nil {
		t.Fatal(e.Code)
	}
	if _, e := r.turn("session:a", "third"); e != nil {
		t.Fatal(e.Code)
	}
}
