package api

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"

	"aigate/internal/ledger"
	"aigate/internal/orch/broker"
	"aigate/internal/orch/policy"
)

// docs/42: project switches on the orchd side. Reads carry `switches`
// (absent = on); turning one on is the signed set_flag (propose/apply);
// turning one off is POST /projects/disable (write tier, apply rate limit, no
// signature, one ledger record with the flag).

func (e *projEnv) disable(t *testing.T, body string) (int, []byte) {
	t.Helper()
	return e.sock(t, "POST", "/api/v1/projects/disable", body)
}

func (b *regBroker) callsOf(op string) []regCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []regCall
	for _, c := range b.calls {
		if c.Op == op {
			out = append(out, c)
		}
	}
	return out
}

func TestProjectsReadCarriesSwitches(t *testing.T) {
	e := newProjEnv(t)
	e.rb.mu.Lock()
	e.rb.projects = []map[string]any{
		{"id": "reg", "path": e.reg, "kind": "docs", "ai_context": false, "provider": nil, "remote": nil, "auto_merge": map[string]any{"enabled": false}},
		{"id": "sw", "path": e.other, "kind": "docs", "ai_context": false, "provider": "gh", "remote": map[string]any{"path": "o/r", "id": 3},
			"auto_merge": map[string]any{"enabled": false}, "pr": false, "review_claude": false, "review_codex": true, "auto_revise": true, "merge_on_pass": true},
	}
	e.rb.mu.Unlock()
	code, b := e.sock(t, "GET", "/api/v1/projects/registry", "")
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	var out struct {
		Projects []struct {
			ID       string          `json:"id"`
			Switches map[string]bool `json:"switches"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(b, &out); err != nil || len(out.Projects) != 2 {
		t.Fatalf("%v %s", err, b)
	}
	want := map[string]map[string]bool{
		// a row without them: the four old switches are on, auto_revise (docs/66) and merge_on_pass (docs/69) are OFF
		"reg": {"pr": true, "review_openai": true, "review_claude": true, "review_codex": true, "auto_revise": false, "merge_on_pass": false},
		"sw":  {"pr": false, "review_openai": true, "review_claude": false, "review_codex": true, "auto_revise": true, "merge_on_pass": true},
	}
	for _, p := range out.Projects {
		if len(p.Switches) != 6 {
			t.Fatalf("%s: switches %v", p.ID, p.Switches)
		}
		for k, v := range want[p.ID] {
			if p.Switches[k] != v {
				t.Errorf("%s.%s = %v, want %v", p.ID, k, p.Switches[k], v)
			}
		}
	}
}

func TestDisableSwitchForwardsOneCallAndRecords(t *testing.T) {
	e := newProjEnv(t)
	for _, f := range []string{"pr", "review_openai", "review_claude", "review_codex", "auto_revise", "merge_on_pass"} {
		code, b := e.disable(t, jsonBody(map[string]any{"id": "reg", "flag": f}))
		if code != 200 {
			t.Fatalf("%s: %d %s", f, code, b)
		}
		var v struct {
			ID       string          `json:"id"`
			Switches map[string]bool `json:"switches"`
		}
		if json.Unmarshal(b, &v) != nil || v.ID != "reg" || v.Switches[f] {
			t.Fatalf("%s: reply %s", f, b)
		}
	}
	calls := e.rb.callsOf("disable_flag")
	if len(calls) != 6 {
		t.Fatalf("%d disable_flag calls", len(calls))
	}
	if string(calls[0].Args) != `{"flag":"pr","id":"reg"}` {
		t.Fatalf("args %s", calls[0].Args)
	}
	if n := len(e.rb.callsOf("set_flag")); n != 0 {
		t.Fatalf("a disable became %d set_flag calls", n)
	}
	// one ledger record per attempt: who, project, switch, off, outcome
	e.rb.mu.Lock()
	e.rb.reply = func(string, json.RawMessage) string { return brokerErrReply("project_unknown") }
	e.rb.mu.Unlock()
	if code, b := e.disable(t, jsonBody(map[string]any{"id": "nope", "flag": "pr"})); code != 404 || v1Code(b) != "project_unknown" {
		t.Fatalf("%d %s", code, b)
	}
	lp := policy.OrchLedgerPath(e.home)
	evs, err := ledger.Events(lp)
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	for _, ev := range evs {
		if ev.Type == "project_change" {
			got = append(got, ev.Payload)
		}
	}
	if len(got) != 7 {
		t.Fatalf("%d project_change events", len(got))
	}
	for i, pl := range got {
		keys := []string{}
		for k := range pl {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if strings.Join(keys, ",") != "action,actor,code,flag,ok,subject,value" || pl["action"] != "disable_flag" || pl["value"] != false ||
			pl["actor"] != socketActor() {
			t.Fatalf("event %d: %v", i, pl)
		}
	}
	if got[0]["flag"] != "pr" || got[0]["ok"] != true || got[4]["flag"] != "auto_revise" || got[4]["ok"] != true ||
		got[5]["flag"] != "merge_on_pass" || got[5]["ok"] != true ||
		got[6]["ok"] != false || got[6]["code"] != "project_unknown" || got[6]["subject"] != "nope" {
		t.Fatalf("%v", got)
	}
	raw, _ := os.ReadFile(lp)
	if strings.Contains(string(raw), "/srv/x/") {
		t.Fatal("a path reached the ledger")
	}
	if _, err := ledger.Verify(lp); err != nil {
		t.Fatal(err)
	}
}

func TestDisableSwitchRefusesBadBodiesBeforeTheBroker(t *testing.T) {
	e := newProjEnv(t)
	for name, body := range map[string]string{
		"value true":      `{"id":"reg","flag":"pr","value":true}`,
		"value false":     `{"id":"reg","flag":"pr","value":false}`,
		"signature":       `{"id":"reg","flag":"pr","signature":{}}`,
		"ai_context":      `{"id":"reg","flag":"ai_context"}`,
		"auto_merge":      `{"id":"reg","flag":"auto_merge"}`,
		"upper flag":      `{"id":"reg","flag":"PR"}`,
		"no flag":         `{"id":"reg"}`,
		"no id":           `{"flag":"pr"}`,
		"bad id":          `{"id":"Reg","flag":"pr"}`,
		"flag bool":       `{"id":"reg","flag":true}`,
		"duplicate key":   `{"id":"reg","flag":"pr","flag":"review_codex"}`,
		"case-folded key": `{"ID":"reg","flag":"pr"}`,
		"trailing":        `{"id":"reg","flag":"pr"} {}`,
		"array":           `[]`,
		"bidi id":         `{"id":"reg‮","flag":"pr"}`,
	} {
		code, b := e.disable(t, body)
		if code != 400 || strings.Contains(string(b), "‮") {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
	if n := len(e.rb.callsOf("disable_flag")); n != 0 {
		t.Fatalf("the broker was called %d times for refused bodies", n)
	}
	if code, _ := e.sock(t, "GET", "/api/v1/projects/disable", ""); code != 405 {
		t.Fatalf("GET: %d", code)
	}
}

func TestDisableSwitchNeedsWriteTierAndCSRF(t *testing.T) {
	e := newProjEnv(t)
	srv := e.httpServer(t)
	tok, csrf := e.newSession(t, "alice")
	body := jsonBody(map[string]any{"id": "reg", "flag": "pr"})
	for name, h := range map[string]hdr{
		"no credentials":     {},
		"session no csrf":    {"Cookie": cookie(tok)},
		"session wrong csrf": {"Cookie": cookie(tok), CSRFHeader: "csrf-wrong"},
		"bad bearer":         {"Authorization": "Bearer nope"},
	} {
		code, _, b := httpDo(t, srv, "POST", "/api/v1/projects/disable", body, h)
		want := 403
		if name == "no credentials" || name == "bad bearer" {
			want = 401
		}
		if code != want {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
	if n := len(e.rb.callsOf("disable_flag")); n != 0 {
		t.Fatal("the broker was called without authority")
	}
	if code, _, b := httpDo(t, srv, "POST", "/api/v1/projects/disable", body, hdr{"Cookie": cookie(tok), CSRFHeader: csrf}); code != 200 {
		t.Fatalf("session with csrf: %d %s", code, b)
	}
}

func TestDisableSwitchSharesTheApplyLimit(t *testing.T) {
	e := newProjEnv(t)
	clk := &testClock{}
	e.d.handler.now = clk.now
	body := jsonBody(map[string]any{"id": "reg", "flag": "review_codex"})
	for i := 0; i < ProjectApplyPerActorHour; i++ {
		if code, b := e.disable(t, body); code != 200 {
			t.Fatalf("disable %d: %d %s", i+1, code, b)
		}
	}
	before := len(e.rb.callsOf("disable_flag"))
	if code, b := e.disable(t, body); code != 429 || v1Code(b) != "project_rate_limited" || len(e.rb.callsOf("disable_flag")) != before {
		t.Fatalf("%d %s", code, b)
	}
}

func TestDisableSwitchUnknownOutcomes(t *testing.T) {
	for name, reply := range map[string]string{
		"timeout":              brokerErrReply("timeout"),
		"registry unavailable": brokerErrReply("registry_unavailable"),
		"internal error":       brokerErrReply("internal_error"),
		"still on":             `{"ok":true,"result":{"id":"reg","path":"/srv/x/reg","kind":"docs","ai_context":false,"provider":null,"remote":null,"auto_merge":{"enabled":false},"pr":true}}`,
		"another row":          `{"ok":true,"result":{"id":"other","path":"/srv/x/other","kind":"docs","ai_context":false,"provider":null,"remote":null,"auto_merge":{"enabled":false},"pr":false}}`,
		"dropped":              "DROP",
	} {
		e := newProjEnv(t)
		e.rb.mu.Lock()
		r := reply
		e.rb.reply = func(string, json.RawMessage) string { return r }
		e.rb.mu.Unlock()
		code, b := e.disable(t, jsonBody(map[string]any{"id": "reg", "flag": "pr"}))
		if code != 504 || v1Code(b) != "outcome_unknown" {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
}

func TestSwitchSetFlagProposeAndApply(t *testing.T) {
	e := newProjEnv(t)
	for _, f := range []string{"pr", "review_openai", "review_claude", "review_codex"} {
		p := e.propose(t, "set_flag", "reg", map[string]any{"flag": f, "value": true})
		joined := strings.Join(p.Preview, "\n")
		if !strings.Contains(joined, "'"+switchLabels[f]+"' "+switchOnMark) || strings.Contains(joined, "OpenAI)로 전송") {
			t.Fatalf("%s preview %q", f, p.Preview)
		}
		if !strings.HasPrefix(p.Message, "aigate-registry-v1\naction: set_flag\nsubject: reg\n") {
			t.Fatalf("message %q", p.Message)
		}
		if code, b := e.sock(t, "POST", "/api/v1/projects/apply", jsonBody(applyBodyOf(p, webauthnSig))); code != 200 {
			t.Fatalf("%s apply: %d %s", f, code, b)
		}
	}
	w := e.rb.writes()
	if len(w) != 4 || !strings.Contains(string(w[0].Args), `"flag":"pr"`) || !strings.Contains(string(w[0].Args), `"signature":`) {
		t.Fatalf("writes %v", w)
	}
	// unsigned apply of a switch: refused before the broker
	p := e.propose(t, "set_flag", "reg", map[string]any{"flag": "pr", "value": true})
	if code, b := e.sock(t, "POST", "/api/v1/projects/apply", jsonBody(applyBodyOf(p, nil))); code != 400 || v1Code(b) != "not_signed" {
		t.Fatalf("unsigned: %d %s", code, b)
	}
	// other flag names: not_supported (well formed) or bad_request
	for flag, want := range map[string]string{"auto_merge": "not_supported", "review_gemini": "not_supported", "Auto Merge": "bad_request"} {
		code, b := e.sock(t, "POST", "/api/v1/projects/propose", jsonBody(map[string]any{"action": "set_flag", "subject": "reg",
			"fields": map[string]any{"flag": flag, "value": true}}))
		if code != 400 || v1Code(b) != want {
			t.Errorf("%s: %d %s", flag, code, b)
		}
	}
	if len(e.rb.writes()) != 4 {
		t.Fatal("a refused change reached the broker")
	}
}

func TestPolicyViewCarriesReviewers(t *testing.T) {
	want := PolicyView{Hash: "h", Allowlist: []string{"draft_pr", "ai_review"}, Reviewers: []string{"openai", "codex"}}
	e := newEnv(t, noSteps{}, 1, func(c *Config) { c.Policy = func() PolicyView { return want } })
	code, b := e.do(t, "GET", "/api/v1/policy", "")
	if code != 200 || !strings.Contains(string(b), `"ai_review_reviewers":["openai","codex"]`) {
		t.Fatalf("%d %s", code, b)
	}
}

// docs/66: the signing screen says what auto_revise does (it spends agent time and
// the subscription limit), not the Draft PR sentence of the other switches.
func TestAutoRevisePreviewHasItsOwnSentences(t *testing.T) {
	prev := func(flag string, v bool) string {
		return strings.Join(switchPreview(registryChange{Action: "set_flag", Subject: "p1", Fields: map[string]any{"flag": flag, "value": v}}), "\n")
	}
	on, off := prev("auto_revise", true), prev("auto_revise", false)
	if !strings.Contains(on, "'실패 자동 수정' "+switchOnMark) || !strings.Contains(on, "작업당 2번까지") || !strings.Contains(on, "구독 한도") ||
		strings.Contains(on, "초안 PR") || strings.Contains(on, switchOffMark) {
		t.Fatalf("on: %s", on)
	}
	if !strings.Contains(off, "'실패 자동 수정' "+switchOffMark) || !strings.Contains(off, "자동으로 다시 제출하지 않습니다") || strings.Contains(off, switchOnMark) {
		t.Fatalf("off: %s", off)
	}
	// the other switches keep their sentences
	if p := prev("pr", true); !strings.Contains(p, "초안 PR이나 리뷰 의견") || !strings.Contains(p, "'PR 만들기' "+switchOnMark) {
		t.Fatalf("pr on: %s", p)
	}
	if p := prev("review_codex", false); !strings.Contains(p, "이 기능이 동작하지 않습니다") {
		t.Fatalf("review off: %s", p)
	}
}

func TestAutoReviseSwitchDefaultsOff(t *testing.T) {
	tr, fa := true, false
	if broker.SwitchExplicitOn(nil) || broker.SwitchExplicitOn(&fa) || !broker.SwitchExplicitOn(&tr) {
		t.Fatal("SwitchExplicitOn: only an explicit true is on")
	}
	if !broker.SwitchOn(nil) {
		t.Fatal("the other switches still read an absent field as on")
	}
	v := switchesOf(broker.Project{})
	if v.AutoRevise || !v.PR || !v.ReviewOpenAI || !v.ReviewClaude || !v.ReviewCodex {
		t.Fatalf("a bare row: %+v", v)
	}
	if !switchesOf(broker.Project{AutoRevise: &tr}).AutoRevise {
		t.Fatal("an explicit true must read as on")
	}
}

// docs/69: merge_on_pass has its own sentences (no human review, not undoable),
// reads OFF when absent, and is not the old auto_merge placeholder.
func TestMergeOnPassPreviewAndDefault(t *testing.T) {
	prev := func(v bool) string {
		return strings.Join(switchPreview(registryChange{Action: "set_flag", Subject: "p1", Fields: map[string]any{"flag": "merge_on_pass", "value": v}}), "\n")
	}
	on, off := prev(true), prev(false)
	if !strings.Contains(on, "'자동 병합' "+switchOnMark) || !strings.Contains(on, "사람 검토 없이") || !strings.Contains(on, "되돌릴 수 없습니다") ||
		strings.Contains(on, "초안 PR") || strings.Contains(on, switchOffMark) {
		t.Fatalf("on: %s", on)
	}
	if !strings.Contains(off, "'자동 병합' "+switchOffMark) || !strings.Contains(off, "자동으로 병합하지 않습니다") || strings.Contains(off, switchOnMark) {
		t.Fatalf("off: %s", off)
	}
	tr := true
	if switchesOf(broker.Project{}).MergeOnPass || !switchesOf(broker.Project{MergeOnPass: &tr}).MergeOnPass {
		t.Fatal("absent must read as off, an explicit true as on")
	}
}
