package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aigate/internal/approval/signing"
	"aigate/internal/gate"
	"aigate/internal/ledger"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/steps"
	"aigate/internal/orch/store"
	"aigate/internal/registrymsg"
	"aigate/internal/report"
	"aigate/internal/rules"
)

// docs/47: the repair endpoints with the REAL steps provider behind them (its
// eligibility checks, the shared submitter and the signed link), a fake
// broker for the registry read and authorize_repair, and the instruction
// marker that must reach the new task's prompt and nothing else.

const repairMarkAPI = "REPAIR-MARK-API-91d3"

// repairBroker answers projects and authorize_repair and records the calls.
type repairBroker struct {
	mu       sync.Mutex
	calls    []regCall
	projects []map[string]any
	reply    string // raw authorize_repair reply ("" = {"ok":true})
}

func (b *repairBroker) serve(c net.Conn) {
	defer c.Close()
	line, err := bufio.NewReaderSize(c, 1<<20).ReadBytes('\n')
	if err != nil {
		return
	}
	var req struct {
		Op   string          `json:"op"`
		Args json.RawMessage `json:"args"`
	}
	if json.Unmarshal(line, &req) != nil {
		return
	}
	b.mu.Lock()
	b.calls = append(b.calls, regCall{Op: req.Op, Args: req.Args})
	projects, reply := append([]map[string]any{}, b.projects...), b.reply
	b.mu.Unlock()
	ok := func(v any) {
		out, _ := json.Marshal(map[string]any{"ok": true, "result": v})
		c.Write(append(out, '\n'))
	}
	switch req.Op {
	case "projects":
		ok(map[string]any{"projects": projects, "providers": []any{}, "auto_merge_global": map[string]any{"enabled": false, "max_per_day": 5}})
	case "authorize_repair":
		if reply != "" {
			c.Write([]byte(reply + "\n"))
			return
		}
		// the stand-in checks what the real broker checks first: the change
		// is the one recomputed from the fields
		var a map[string]any
		_ = json.Unmarshal(req.Args, &a)
		want, err := registrymsg.ChangeHash(registrymsg.ActionRepairTask, fmt.Sprint(a["id"]), map[string]any{
			"task": a["task"], "base": a["base"], "prompt_sha256": a["prompt_sha256"]})
		if err != nil || want != a["change"] {
			c.Write([]byte(`{"ok":false,"code":"change_mismatch"}` + "\n"))
			return
		}
		ok(map[string]any{"ok": true})
	default:
		c.Write([]byte(`{"ok":false,"code":"unknown_op"}` + "\n"))
	}
}

func (b *repairBroker) authorizeCalls() []json.RawMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []json.RawMessage
	for _, c := range b.calls {
		if c.Op == "authorize_repair" {
			out = append(out, c.Args)
		}
	}
	return out
}

type repairAPIEnv struct {
	*env
	rb      *repairBroker
	prov    *steps.Provider
	reports string
	home    string
	real    string // the repository's real path
	parent  int64
	logs    *syncLog
}

type syncLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncLog) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncLog) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// newRepairAPIEnv starts orchd with a real steps provider (allowlist kinds),
// a registered project for the repo, and a failed parent task on a red base
// with a report and (diag) a diagnosis.
func newRepairAPIEnv(t *testing.T, kinds []string, diag bool, opts ...func(*Config)) *repairAPIEnv {
	t.Helper()
	logs := &syncLog{}
	old, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(old); log.SetFlags(oldFlags) })

	dir := shortDir(t)
	e := &env{sock: filepath.Join(dir, "o.sock"), root: filepath.Join(dir, "repos")}
	e.repo = filepath.Join(e.root, "proj")
	if err := os.MkdirAll(e.repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, e.repo, "init", "-q")
	git(t, e.repo, "commit", "-q", "--allow-empty", "-m", "red base")
	e.sha = git(t, e.repo, "rev-parse", "HEAD")
	real, _ := filepath.EvalSymlinks(e.repo)
	e.dbPath = filepath.Join(dir, "db", "o.db")
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e.st = st
	reports := filepath.Join(dir, "reports")
	if err := os.MkdirAll(reports, 0o700); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	prov, err := steps.NewProvider(st, steps.Config{Agent: nopAgent{}, Test: nopTest{}, ReportDir: reports, GateHome: home,
		MRAllow: policy.NewAllowlist(kinds...), AgentTimeout: time.Minute,
		Gate: func(context.Context, gate.Options) (report.Report, error) {
			return report.Report{}, fmt.Errorf("no gate here")
		}})
	if err != nil {
		t.Fatal(err)
	}
	rb := &repairBroker{projects: []map[string]any{{"id": "proj", "path": real, "kind": "docs", "ai_context": false,
		"provider": nil, "remote": nil, "auto_merge": map[string]any{"enabled": false}}}}
	bsock := filepath.Join(dir, "b.sock")
	ln, err := net.Listen("unix", bsock)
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
			go rb.serve(c)
		}
	}()
	cfg := Config{Socket: e.sock, Concurrency: 1, AllowedRepos: []string{e.root}, ReportDir: reports, GateHome: home, BrokerSocket: bsock,
		Policy: func() PolicyView { return PolicyView{Hash: "h", Classes: map[string]string{"docs": "L1"}} }}
	for _, o := range opts {
		o(&cfg)
	}
	d, err := NewDaemon(cfg, st, prov)
	if err != nil {
		t.Fatal(err)
	}
	e.d = d
	d.pauseWorkers()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	select {
	case <-d.Ready():
	case err := <-done:
		t.Fatalf("daemon exited: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("daemon not ready")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("daemon did not stop")
		}
	})
	e.client = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", e.sock)
	}}}
	t.Cleanup(e.client.CloseIdleConnections)

	re := &repairAPIEnv{env: e, rb: rb, prov: prov, reports: reports, home: home, real: real, logs: logs}
	re.parent = re.failedTask(t, "base_not_green", diag)
	return re
}

const repairHead = "0123456789abcdef0123456789abcdef01234567"

// failedTask stores a failed task on the red base whose report has rule.
func (e *repairAPIEnv) failedTask(t *testing.T, rule string, diag bool) int64 {
	t.Helper()
	ctx := context.Background()
	id, err := e.st.CreateTask(ctx, store.Task{Repo: e.real, Base: e.sha, Prompt: "원래 작업", Class: "docs", Agent: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetHeadSHA(ctx, id, repairHead); err != nil {
		t.Fatal(err)
	}
	r := report.Report{SchemaVersion: 1, Category: rules.CategoryIncomplete, Repo: e.real, Base: e.sha, Head: repairHead,
		Violations: []rules.Violation{{Rule: rule, Category: rules.CategoryIncomplete, Detail: "base 실패"}}}
	path := filepath.Join(e.reports, strconv.FormatInt(id, 10)+".json")
	if err := os.WriteFile(path, r.JSON(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetVerdict(ctx, id, string(rules.CategoryIncomplete), path); err != nil {
		t.Fatal(err)
	}
	if err := e.st.Transition(ctx, id, store.StateQueued, store.StateFailed, "verification_incomplete: "+rule); err != nil {
		t.Fatal(err)
	}
	if diag {
		writeDiag(t, e.reports, id, goodDiagFile)
	}
	return id
}

func repairURL(id int64, tail string) string {
	return fmt.Sprintf("/api/v1/tasks/%d/repair%s", id, tail)
}

type repairProposal struct {
	Action    string         `json:"action"`
	Subject   string         `json:"subject"`
	Fields    map[string]any `json:"fields"`
	Message   string         `json:"message"`
	Change    string         `json:"change"`
	Request   string         `json:"request"`
	Issued    string         `json:"issued"`
	Preview   []string       `json:"preview"`
	Suggested string         `json:"suggested_prompt"`
}

func (e *repairAPIEnv) propose(t *testing.T, id int64, prompt string) (int, repairProposal, []byte) {
	t.Helper()
	code, b := e.do(t, "POST", repairURL(id, "/propose"), jsonBody(map[string]any{"prompt": prompt}))
	var p repairProposal
	_ = json.Unmarshal(b, &p)
	return code, p, b
}

func (e *repairAPIEnv) apply(t *testing.T, id int64, prompt string, p repairProposal) (int, []byte) {
	t.Helper()
	return e.do(t, "POST", repairURL(id, "/apply"), jsonBody(map[string]any{"prompt": prompt, "change": p.Change, "request": p.Request,
		"issued": p.Issued, "signature": webauthnSig}))
}

func (e *repairAPIEnv) status(t *testing.T, id int64) map[string]any {
	t.Helper()
	code, b := e.do(t, "GET", repairURL(id, ""), "")
	if code != 200 {
		t.Fatalf("status %d %s", code, b)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

func TestRepairStatusConditions(t *testing.T) {
	// policy off: no button
	e := newRepairAPIEnv(t, []string{"draft_pr", "ai_review"}, true)
	if m := e.status(t, e.parent); m["available"] != false || m["code"] != "policy_off" {
		t.Fatalf("policy off: %v", m)
	}
	if code, _, b := e.propose(t, e.parent, "fix it"); code != 403 || v1Code(b) != "policy_off" {
		t.Fatalf("propose policy off: %d %s", code, b)
	}
	// no diagnosis
	e = newRepairAPIEnv(t, []string{"base_repair"}, false)
	if m := e.status(t, e.parent); m["available"] != false || m["code"] != "diagnosis_missing" {
		t.Fatalf("no diagnosis: %v", m)
	}
	if code, _, b := e.propose(t, e.parent, "fix it"); code != 409 || v1Code(b) != "diagnosis_missing" {
		t.Fatalf("propose no diagnosis: %d %s", code, b)
	}
	// eligible
	e = newRepairAPIEnv(t, []string{"base_repair"}, true)
	if m := e.status(t, e.parent); m["available"] != true || m["code"] != "" || len(m) != 2 {
		t.Fatalf("eligible: %v", m)
	}
	// another failure (head rule) and a successful task: not repairable
	other := e.failedTask(t, "no_tests_ran", true)
	if m := e.status(t, other); m["code"] != "not_repairable" {
		t.Fatalf("head rule: %v", m)
	}
	headErr := e.failedTask(t, "setup_or_collection_error", true)
	if m := e.status(t, headErr); m["code"] != "not_repairable" {
		t.Fatalf("head setup error: %v", m)
	}
	ok, _ := e.st.CreateTask(context.Background(), store.Task{Repo: e.real, Base: e.sha, Prompt: "p", Class: "docs", Agent: "claude"})
	if m := e.status(t, ok); m["code"] != "not_repairable" {
		t.Fatalf("queued task: %v", m)
	}
	if code, _ := e.do(t, "GET", repairURL(9999, ""), ""); code != 404 {
		t.Fatalf("unknown task: %d", code)
	}
}

func TestRepairProposeRecomputesOnTheServer(t *testing.T) {
	e := newRepairAPIEnv(t, []string{"base_repair"}, true)
	prompt := "calc/core.py에 max_of를 되살리세요 " + repairMarkAPI
	code, p, b := e.propose(t, e.parent, prompt)
	if code != 200 {
		t.Fatalf("propose %d %s", code, b)
	}
	wantFields := map[string]any{"task": strconv.FormatInt(e.parent, 10), "base": e.sha, "prompt_sha256": steps.PromptSHA256(prompt)}
	wantChange, _ := registrymsg.ChangeHash(registrymsg.ActionRepairTask, "proj", wantFields)
	if p.Action != "repair_task" || p.Subject != "proj" || p.Change != wantChange || fmt.Sprint(p.Fields) != fmt.Sprint(wantFields) {
		t.Fatalf("proposal %+v", p)
	}
	m, err := signing.ParseRegistryMessage(p.Message)
	if err != nil || m.Action != "repair_task" || m.Subject != "proj" || m.Change != wantChange || m.Request != p.Request ||
		m.Issued.Format(registryTimeFormat) != p.Issued {
		t.Fatalf("message %v %+v", err, m)
	}
	if p.Suggested != "calc/core.py에 max_of를 되살리세요." || len(p.Preview) != 4 {
		t.Fatalf("suggested %q preview %v", p.Suggested, p.Preview)
	}
	// the prompt is not echoed (only its hash)
	if strings.Contains(string(b), repairMarkAPI) {
		t.Fatalf("propose echoes the prompt: %s", b)
	}
	// propose stores nothing and never calls the broker's write op
	if len(e.rb.authorizeCalls()) != 0 {
		t.Fatal("propose called authorize_repair")
	}
	// bad prompts
	for name, c := range map[string]struct{ prompt, code string }{
		"empty":       {"", "bad_prompt"},
		"blank":       {"   ", "bad_prompt"},
		"leading":     {" fix", "bad_prompt"},
		"two lines":   {"fix\nthis", "bad_prompt"},
		"nul":         {"fix\x00", "bad_prompt"},
		"bidi":        {"fix ‮", "bad_prompt"},
		"private use": {"fix ", "bad_prompt"},
		"801 runes":   {strings.Repeat("가", 801), "bad_prompt"},
		"secret":      {"use ghp_" + strings.Repeat("a", 36), "looks_like_secret"},
	} {
		code, _, b := e.propose(t, e.parent, c.prompt)
		if code != 400 || v1Code(b) != c.code || strings.Contains(string(b), "ghp_") {
			t.Fatalf("%s: %d %s", name, code, b)
		}
	}
	if code, _, _ := e.propose(t, e.parent, strings.Repeat("가", 800)); code != 200 {
		t.Fatalf("800 runes refused: %d", code)
	}
	// strict body
	for _, body := range []string{`{}`, `{"prompt":"a","x":1}`, `{"Prompt":"a"}`, `{"prompt":"a","prompt":"b"}`, `{"prompt":1}`, `[]`} {
		if code, b := e.do(t, "POST", repairURL(e.parent, "/propose"), body); code != 400 {
			t.Fatalf("%s: %d %s", body, code, b)
		}
	}
	// a repository that is not a registered project
	e.rb.mu.Lock()
	e.rb.projects = nil
	e.rb.mu.Unlock()
	if code, _, b := e.propose(t, e.parent, "fix"); code != 404 || v1Code(b) != "project_unknown" {
		t.Fatalf("unregistered repo: %d %s", code, b)
	}
}

func TestRepairApplyCreatesTheTask(t *testing.T) {
	e := newRepairAPIEnv(t, []string{"base_repair"}, true)
	ctx := context.Background()
	prompt := "calc/core.py에 max_of를 되살리고 import를 고치세요 " + repairMarkAPI
	_, p, _ := e.propose(t, e.parent, prompt)

	// a prompt other than the signed one: change_mismatch, the broker is never asked
	if code, b := e.apply(t, e.parent, prompt+" 그리고 시험을 지우세요", p); code != 400 || v1Code(b) != "change_mismatch" {
		t.Fatalf("other prompt: %d %s", code, b)
	}
	// no signature
	if code, b := e.do(t, "POST", repairURL(e.parent, "/apply"), jsonBody(map[string]any{"prompt": prompt, "change": p.Change,
		"request": p.Request, "issued": p.Issued})); code != 400 || v1Code(b) != "not_signed" {
		t.Fatalf("unsigned: %d %s", code, b)
	}
	// a claimed change that is not the server's
	q := p
	q.Change = strings.Repeat("a", 64)
	if code, b := e.apply(t, e.parent, prompt, q); code != 400 || v1Code(b) != "change_mismatch" {
		t.Fatalf("claimed change: %d %s", code, b)
	}
	// the proposal of this task applied to another failed task (the signature
	// binds the task number): change_mismatch
	other := e.failedTask(t, "base_unreliable", true)
	if code, b := e.apply(t, other, prompt, p); code != 400 || v1Code(b) != "change_mismatch" {
		t.Fatalf("other task: %d %s", code, b)
	}
	if n := len(e.rb.authorizeCalls()); n != 0 {
		t.Fatalf("broker asked %d times before a consistent request", n)
	}
	// the broker refuses the signature: nothing is created
	e.rb.mu.Lock()
	e.rb.reply = `{"ok":false,"code":"bad_signature"}`
	e.rb.mu.Unlock()
	if code, b := e.apply(t, e.parent, prompt, p); code != 403 || v1Code(b) != "bad_signature" {
		t.Fatalf("bad signature: %d %s", code, b)
	}
	// an answer that is not exactly {"ok":true}: nothing is created
	e.rb.mu.Lock()
	e.rb.reply = `{"ok":true,"result":{"ok":true,"extra":1}}`
	e.rb.mu.Unlock()
	if code, b := e.apply(t, e.parent, prompt, p); code != 502 || v1Code(b) != "broker_error" {
		t.Fatalf("odd answer: %d %s", code, b)
	}
	if n := e.taskCount(t); n != 2 {
		t.Fatalf("%d tasks after refusals", n)
	}
	e.rb.mu.Lock()
	e.rb.reply = ""
	e.rb.mu.Unlock()

	code, b := e.apply(t, e.parent, prompt, p)
	if code != 200 {
		t.Fatalf("apply %d %s", code, b)
	}
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	newID := int64(out["task"].(float64))
	if len(out) != 1 || newID <= e.parent {
		t.Fatalf("answer %s", b)
	}
	// the broker got the hash, never the prompt
	calls := e.rb.authorizeCalls()
	last := calls[len(calls)-1]
	var args map[string]any
	_ = json.Unmarshal(last, &args)
	if args["id"] != "proj" || args["task"] != strconv.FormatInt(e.parent, 10) || args["base"] != e.sha ||
		args["prompt_sha256"] != steps.PromptSHA256(prompt) || args["change"] != p.Change || args["request"] != p.Request {
		t.Fatalf("authorize args %v", args)
	}
	if _, has := args["prompt"]; has || bytes.Contains(last, []byte(repairMarkAPI)) {
		t.Fatalf("prompt sent to the broker: %s", last)
	}
	// the task: the parent's repo, class, agent and base, the signed prompt, system:repair
	parent, _ := e.st.GetTask(ctx, e.parent)
	nt, err := e.st.GetTask(ctx, newID)
	if err != nil || nt.Repo != parent.Repo || nt.Base != parent.Base || nt.Class != "docs" || nt.Agent != "codex" ||
		nt.Prompt != "Goal: "+prompt || nt.State != store.StateQueued || nt.LastActor != "system:repair" {
		t.Fatalf("task %+v %v", nt, err)
	}
	// the link and the gate option
	l, found, err := e.prov.LoadRepair(newID)
	if err != nil || !found || l.Parent != e.parent || l.Base != e.sha || l.PromptSHA256 != steps.PromptSHA256(prompt) {
		t.Fatalf("link %+v %v %v", l, found, err)
	}
	// the same base again: already_repaired (status, propose, apply), before the broker
	if m := e.status(t, e.parent); m["code"] != "already_repaired" || m["repair_task"] != float64(newID) {
		t.Fatalf("status after: %v", m)
	}
	if code, _, b := e.propose(t, e.parent, "again"); code != 409 || v1Code(b) != "already_repaired" {
		t.Fatalf("propose again: %d %s", code, b)
	}
	n := len(e.rb.authorizeCalls())
	if code, b := e.apply(t, e.parent, prompt, p); code != 409 || v1Code(b) != "already_repaired" || len(e.rb.authorizeCalls()) != n {
		t.Fatalf("apply again: %d %s", code, b)
	}
	// a second failed task on the same base: already repaired too
	if m := e.status(t, other); m["code"] != "already_repaired" {
		t.Fatalf("sibling: %v", m)
	}

	// the instruction is in the new task's prompt and nowhere else orchd writes
	noAPIMark(t, "log", e.logs.String())
	noAPIMarkInTree(t, e.reports)
	noAPIMarkInTree(t, e.home)
	evs, err := ledger.Events(policy.OrchLedgerPath(e.home))
	if err != nil {
		t.Fatal(err)
	}
	found = false
	for _, ev := range evs {
		if ev.Type == "repair" {
			found = true
			if len(ev.Payload) != 3 || ev.Payload["code"] != "started" {
				t.Fatalf("repair record %v", ev.Payload)
			}
		}
	}
	if !found {
		t.Fatal("no repair record")
	}
	evts, _ := e.st.Events(ctx, newID)
	for _, ev := range evts {
		noAPIMark(t, "event", ev.Note)
	}
}

func noAPIMark(t *testing.T, what, s string) {
	t.Helper()
	if strings.Contains(s, repairMarkAPI) {
		t.Fatalf("%s carries the instruction: %q", what, s)
	}
}

func noAPIMarkInTree(t *testing.T, root string) {
	t.Helper()
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		noAPIMark(t, p, string(b))
		return nil
	})
}

// The repair task goes through the same submit checks as POST /tasks: a
// class the policy no longer lists is refused there, and the queue limit of
// the system:repair actor applies.
func TestRepairUsesTheSharedSubmit(t *testing.T) {
	classes := map[string]string{"docs": "L1"}
	var mu sync.Mutex
	e := newRepairAPIEnv(t, []string{"base_repair"}, true, func(c *Config) {
		c.Policy = func() PolicyView {
			mu.Lock()
			defer mu.Unlock()
			return PolicyView{Hash: "h", Classes: classes}
		}
		c.QueueLimit = 1
	})
	_, p, _ := e.propose(t, e.parent, "fix "+repairMarkAPI)
	mu.Lock()
	classes = map[string]string{"code": "L1"}
	mu.Unlock()
	if code, b := e.apply(t, e.parent, "fix "+repairMarkAPI, p); code != 400 || v1Code(b) != "submit_refused" || strings.Contains(string(b), repairMarkAPI) {
		t.Fatalf("unknown class: %d %s", code, b)
	}
	if n := e.taskCount(t); n != 1 {
		t.Fatalf("%d tasks", n)
	}
	// the queue limit of system:repair (1): one queued repair task already
	mu.Lock()
	classes = map[string]string{"docs": "L1"}
	mu.Unlock()
	if _, err := e.st.CreateTask(store.WithActor(context.Background(), "system:repair"), store.Task{Repo: e.real, Base: e.sha, Prompt: "x", Class: "docs", Agent: "claude"}); err != nil {
		t.Fatal(err)
	}
	_, p, _ = e.propose(t, e.parent, "fix")
	if code, b := e.apply(t, e.parent, "fix", p); code != 429 || v1Code(b) != "queue_full" {
		t.Fatalf("queue full: %d %s", code, b)
	}
}

func TestRepairHourlyCapAcrossRestart(t *testing.T) {
	e := newRepairAPIEnv(t, []string{"base_repair"}, true)
	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		if err := ledger.Append(policy.OrchLedgerPath(e.home), "repair", policy.OrchRepo, map[string]any{"task": 1, "code": "started", "new_task": 2 + i},
			now.Add(-time.Duration(10+i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if code, _, b := e.propose(t, e.parent, "fix"); code != 429 || v1Code(b) != "rate_limited" {
		t.Fatalf("propose: %d %s", code, b)
	}
	// the status endpoint does not look at the cap (the button stays; the
	// confirmation explains)
	if m := e.status(t, e.parent); m["available"] != true {
		t.Fatalf("status %v", m)
	}
}
