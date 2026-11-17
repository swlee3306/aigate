package steps

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"aigate/internal/ledger"
	"aigate/internal/orch/broker"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/store"
)

// docs/45: PR comment commands, orchd's half (the poller, the state file,
// the hourly cap, the ledger record and the broker call).

// fakeLister answers list_commands per task (commands, code) and counts calls.
type fakeLister struct {
	mu    sync.Mutex
	cmds  []PRCommand
	code  string
	calls []int64
}

func (f *fakeLister) ListCommands(_ context.Context, t store.Task) ([]PRCommand, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, t.ID)
	return append([]PRCommand(nil), f.cmds...), f.code
}

func (f *fakeLister) n() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

// reqReviewer is a fakeReviewer that also takes requests.
type reqReviewer struct {
	*fakeReviewer
	rmu  sync.Mutex
	reqs []string // "reviewer:request"
}

func (r *reqReviewer) ReviewMRRequest(ctx context.Context, t store.Task, iid int64, reviewer string, request int64) string {
	r.rmu.Lock()
	r.reqs = append(r.reqs, reviewer+":"+cmdItoa(request))
	r.rmu.Unlock()
	return r.ReviewMR(ctx, t, iid, reviewer)
}

func (r *reqReviewer) got() []string {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	return append([]string(nil), r.reqs...)
}

func cmdItoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func withCommands(l CommandLister, r MRReviewer, reportDir string, kinds ...string) func(*Config, *env) {
	return func(c *Config, _ *env) {
		c.Review = r
		c.Commands = l
		c.Publisher = &fakePub{}
		c.MRAllow = policy.NewAllowlist(kinds...)
		if reportDir != "" {
			c.ReportDir = reportDir
		}
	}
}

var allCmdKinds = []string{"draft_pr", "ai_review", "pr_commands"}

// createdPR gives the env's task a head and a created PR (iid 7).
func (e *env) createdPR() {
	e.t.Helper()
	ctx := context.Background()
	if tk := e.drain(); tk.State != "done" {
		e.t.Fatalf("task %s", tk.State)
	}
	if err := e.st.SetMR(ctx, e.id, "orch/"+cmdItoa(e.id), 7, "https://forge.invalid/x/pull/7", store.MRCreated, ""); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) cmdEvents() []ledger.Event {
	e.t.Helper()
	evs, err := ledger.Events(policy.OrchLedgerPath(e.p.cfg.GateHome))
	if err != nil {
		e.t.Fatal(err)
	}
	var out []ledger.Event
	for _, ev := range evs {
		if ev.Type == "pr_command" {
			out = append(out, ev)
		}
	}
	return out
}

func newReqReviewer() *reqReviewer { return &reqReviewer{fakeReviewer: &fakeReviewer{code: "posted"}} }

func TestPRCommandsNothingWithoutPolicyKinds(t *testing.T) {
	for name, kinds := range map[string][]string{
		"none":                 nil,
		"no pr_commands":       {"draft_pr", "ai_review"},
		"no ai_review":         {"draft_pr", "pr_commands"},
		"no draft_pr":          {"ai_review", "pr_commands"},
		"pr_commands only":     {"pr_commands"},
		"ai_review+draft only": {"ai_review", "draft_pr", "notify"},
	} {
		l := &fakeLister{cmds: []PRCommand{{CommentID: 5}}}
		r := newReqReviewer()
		e := newEnv(t, withCommands(l, r, "", kinds...))
		e.createdPR()
		e.p.pollCommands(context.Background())
		e.p.waitReviews()
		if l.n() != 0 || r.calls() != 0 {
			t.Fatalf("%s: list %d review %d", name, l.n(), r.calls())
		}
	}
	// no lister or no reviewer wired: the poller returns at once
	e := newEnv(t, withCommands(nil, newReqReviewer(), "", allCmdKinds...))
	done := make(chan struct{})
	go func() { e.p.RunCommandPoller(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("poller without a lister did not return")
	}
}

func TestPRCommandsTaskSelection(t *testing.T) {
	l := &fakeLister{}
	e := newEnv(t, withCommands(l, newReqReviewer(), "", allCmdKinds...))
	ctx := context.Background()
	// the env's task has no PR: never polled
	e.p.pollCommands(ctx)
	if l.n() != 0 {
		t.Fatalf("task without a PR polled")
	}
	// 12 tasks with a created PR (plus failed/skipped ones): the 10 newest
	var ids []int64
	for i := 0; i < 14; i++ {
		id, err := e.st.CreateTask(ctx, store.Task{Repo: e.repo, Base: e.base, Prompt: "p", Class: "docs", Agent: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		e.drain()
	}
	created := ids
	ids = nil
	for i, id := range created {
		state, iid, url, code := store.MRCreated, 7, "https://forge.invalid/x/pull/7", ""
		if i == 3 {
			state, iid, url = store.MRSkipped, 0, ""
		}
		if i == 9 {
			state, iid, url, code = store.MRFailed, 0, "", "upstream_error"
		}
		if err := e.st.SetMR(ctx, id, "orch/"+cmdItoa(id), iid, url, state, code); err != nil {
			t.Fatal(err)
		}
		if state == store.MRCreated {
			ids = append(ids, id)
		}
	}
	e.p.pollCommands(ctx)
	if l.n() != 10 {
		t.Fatalf("polled %d tasks, want 10", l.n())
	}
	for i, id := range l.calls {
		if id != ids[len(ids)-1-i] {
			t.Fatalf("polled %v, want the newest of %v", l.calls, ids)
		}
	}
	// older than 3 days: none
	e.p.now = func() time.Time { return time.Now().Add(73 * time.Hour) }
	n := l.n()
	e.p.pollCommands(ctx)
	if l.n() != n {
		t.Fatal("tasks older than 3 days polled")
	}
}

func TestPRCommandsRunTheReviewOnceAcrossRestart(t *testing.T) {
	reports := t.TempDir()
	l := &fakeLister{cmds: []PRCommand{{CommentID: 101}}}
	r := newReqReviewer()
	e := newEnv(t, withCommands(l, r, reports, allCmdKinds...))
	e.createdPR()
	ctx := context.Background()
	e.p.pollCommands(ctx)
	e.p.waitReviews()
	if got := r.got(); len(got) != 1 || got[0] != "openai:101" {
		t.Fatalf("requests %v", got)
	}
	if r.iids[0] != 7 || r.tasks[0].HeadSHA != fakeHead || r.tasks[0].ID != e.id {
		t.Fatalf("review of %+v iid %d", r.tasks[0], r.iids[0])
	}
	e.p.pollCommands(ctx)
	e.p.waitReviews()
	// a restart: a new provider over the same report dir and gate home
	gateHome := e.p.cfg.GateHome
	p2, err := NewProvider(e.st, func() Config { c := e.p.cfg; c.GateHome = gateHome; return c }())
	if err != nil {
		t.Fatal(err)
	}
	p2.pollCommands(ctx)
	p2.waitReviews()
	if len(r.got()) != 1 || r.calls() != 1 {
		t.Fatalf("handled again: %v", r.got())
	}
	fi, err := os.Stat(CommandsPath(reports, e.id))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state file: %v %v", fi, err)
	}
	b, _ := os.ReadFile(CommandsPath(reports, e.id))
	if string(b) != `{"processed":[101],"closed":false}` {
		t.Fatalf("state %s", b)
	}
	evs := e.cmdEvents()
	if len(evs) != 1 {
		t.Fatalf("pr_command events %d", len(evs))
	}
	want := map[string]string{"task": cmdItoa(e.id), "command": "review", "reviewer": "", "comment_id": "101", "code": "accepted"}
	if len(evs[0].Payload) != len(want) {
		t.Fatalf("payload %v", evs[0].Payload)
	}
	for k, v := range want {
		if fmt.Sprint(evs[0].Payload[k]) != v {
			t.Fatalf("payload %v", evs[0].Payload)
		}
	}
	// the review itself is the usual ai_review record
	if n := len(e.ledgerReview(t)); n != 1 {
		t.Fatalf("ai_review events %d", n)
	}
	if _, err := ledger.Verify(policy.OrchLedgerPath(gateHome)); err != nil {
		t.Fatal(err)
	}
	if tk := e.task(); tk.MRState != store.MRCreated || tk.MRIID != 7 || tk.State != e.task().State {
		t.Fatalf("task changed: %+v", tk)
	}
}

func TestPRCommandsClosedStopsPolling(t *testing.T) {
	l := &fakeLister{code: "pr_closed"}
	e := newEnv(t, withCommands(l, newReqReviewer(), "", allCmdKinds...))
	e.createdPR()
	e.p.pollCommands(context.Background())
	e.p.pollCommands(context.Background())
	if l.n() != 1 {
		t.Fatalf("polled %d times after pr_closed", l.n())
	}
	b, _ := os.ReadFile(CommandsPath(e.p.cfg.ReportDir, e.id))
	if string(b) != `{"processed":[],"closed":true}` {
		t.Fatalf("state %s", b)
	}
}

// cmdLogs captures the log for one test.
func cmdLogs(t *testing.T) *lockedBuf {
	t.Helper()
	b := &lockedBuf{}
	old, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(b)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(old); log.SetFlags(oldFlags) })
	return b
}

type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// Live: a task whose repository was removed from the registry was polled
// every minute ("list repo_not_mapped"). repo_not_mapped now stops the
// polling like pr_closed, also across a restart; nothing is recorded.
func TestPRCommandsRepoNotMappedStopsPolling(t *testing.T) {
	logs := cmdLogs(t)
	reports := t.TempDir()
	l := &fakeLister{code: "repo_not_mapped", cmds: []PRCommand{{CommentID: 77, Reviewer: "codex"}}}
	r := newReqReviewer()
	e := newEnv(t, withCommands(l, r, reports, allCmdKinds...))
	e.createdPR()
	ctx := context.Background()
	e.p.pollCommands(ctx)
	e.p.pollCommands(ctx)
	if l.n() != 1 || r.calls() != 0 {
		t.Fatalf("polled %d times, reviews %d after repo_not_mapped", l.n(), r.calls())
	}
	b, _ := os.ReadFile(CommandsPath(reports, e.id))
	if string(b) != `{"processed":[],"closed":true,"reason":"repo_not_mapped"}` {
		t.Fatalf("state %s", b)
	}
	// a restart: a new provider over the same report dir does not poll it
	p2, err := NewProvider(e.st, e.p.cfg)
	if err != nil {
		t.Fatal(err)
	}
	p2.pollCommands(ctx)
	if l.n() != 1 {
		t.Fatalf("polled again after a restart: %d", l.n())
	}
	want := "orchd: pr commands: task " + cmdItoa(e.id) + " repo not mapped, polling stopped\n"
	if got := logs.String(); got != want {
		t.Fatalf("log %q want %q", got, want)
	}
	if len(e.cmdEvents()) != 0 {
		t.Fatalf("pr_command events %v", e.cmdEvents())
	}
	// a state with an unknown reason, or a reason without closed, is unreadable
	for _, bad := range []string{`{"processed":[],"closed":true,"reason":"pr_closed"}`, `{"processed":[],"closed":false,"reason":"repo_not_mapped"}`} {
		if err := os.WriteFile(CommandsPath(reports, e.id), []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := e.p.loadCommands(e.id); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

// Every other list failure is transient: polled again next round, nothing
// written or recorded, one log line per round with the code only.
func TestPRCommandsTransientListCodesKeepPolling(t *testing.T) {
	for _, code := range []string{"timeout", "upstream_error", "switched_off", "bad_request", "registry_unavailable", "rate_limited"} {
		logs := cmdLogs(t)
		l := &fakeLister{code: code, cmds: []PRCommand{{CommentID: 5, Reviewer: "claude"}}}
		r := newReqReviewer()
		e := newEnv(t, withCommands(l, r, "", allCmdKinds...))
		e.createdPR()
		for i := 0; i < 3; i++ {
			e.p.pollCommands(context.Background())
		}
		if l.n() != 3 || r.calls() != 0 || len(e.cmdEvents()) != 0 {
			t.Fatalf("%s: polled %d reviews %d events %d", code, l.n(), r.calls(), len(e.cmdEvents()))
		}
		if _, err := os.Stat(CommandsPath(e.p.cfg.ReportDir, e.id)); !os.IsNotExist(err) {
			t.Fatalf("%s: state written", code)
		}
		line := "orchd: pr commands: task " + cmdItoa(e.id) + " list " + code + "\n"
		if got := logs.String(); got != strings.Repeat(line, 3) {
			t.Fatalf("%s: log %q", code, got)
		}
	}
}

func TestPRCommandsHourlyCapPerPR(t *testing.T) {
	l := &fakeLister{cmds: []PRCommand{{CommentID: 14}, {CommentID: 12}, {CommentID: 11}, {CommentID: 13}}}
	r := newReqReviewer()
	e := newEnv(t, withCommands(l, r, "", allCmdKinds...))
	e.createdPR()
	e.p.pollCommands(context.Background())
	e.p.waitReviews()
	if got := strings.Join(r.got(), ","); got != "openai:11,openai:12,openai:13" {
		t.Fatalf("requests %s", got)
	}
	var codes []string
	for _, ev := range e.cmdEvents() {
		codes = append(codes, fmt.Sprint(ev.Payload["comment_id"])+"="+fmt.Sprint(ev.Payload["code"]))
	}
	if strings.Join(codes, ",") != "11=accepted,12=accepted,13=accepted,14=rate_limited" {
		t.Fatalf("codes %v", codes)
	}
	// the rate-limited id is handled too: it never runs later
	l.mu.Lock()
	l.cmds = []PRCommand{{CommentID: 14}}
	l.mu.Unlock()
	e.p.pollCommands(context.Background())
	e.p.waitReviews()
	if len(r.got()) != 3 || len(e.cmdEvents()) != 4 {
		t.Fatal("rate-limited command ran later")
	}
	// an hour later the window has room again (the ledger times are read)
	e.p.now = func() time.Time { return time.Now().Add(61 * time.Minute) }
	l.mu.Lock()
	l.cmds = []PRCommand{{CommentID: 15}}
	l.mu.Unlock()
	e.p.pollCommands(context.Background())
	e.p.waitReviews()
	evs := e.cmdEvents()
	if len(r.got()) != 4 || r.got()[3] != "openai:15" || fmt.Sprint(evs[len(evs)-1].Payload["code"]) != "accepted" {
		t.Fatalf("after an hour: %v", r.got())
	}
}

func TestPRCommandsReviewerArgument(t *testing.T) {
	l := &fakeLister{cmds: []PRCommand{{CommentID: 21, Reviewer: "codex"}, {CommentID: 22, Reviewer: "openai"}}}
	r := newReqReviewer()
	e := newEnv(t, withCommands(l, r, "", allCmdKinds...)) // no policy: reviewers = openai
	e.createdPR()
	e.p.pollCommands(context.Background())
	e.p.waitReviews()
	if got := strings.Join(r.got(), ","); got != "openai:22" {
		t.Fatalf("requests %s", got)
	}
	evs := e.cmdEvents()
	if len(evs) != 2 || evs[0].Payload["code"] != "switched_off" || evs[0].Payload["reviewer"] != "codex" || evs[1].Payload["code"] != "accepted" {
		t.Fatalf("events %v", evs)
	}
	// the policy's list: claude and codex, no reviewer named -> both
	dir := t.TempDir()
	pp := filepath.Join(dir, "policy.yml")
	if err := os.WriteFile(pp, []byte("version: 1\nallowlist: [draft_pr, ai_review, pr_commands]\nai_review_reviewers: [claude, codex]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	live, err := policy.NewLive(pp, filepath.Join(dir, "l.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	l2 := &fakeLister{cmds: []PRCommand{{CommentID: 31}}}
	r2 := newReqReviewer()
	e2 := newEnv(t, func(c *Config, e *env) {
		withCommands(l2, r2, "")(c, e)
		c.Policy = live
		c.Publisher = LocalOnlyPublisher{}
	})
	e2.createdPR()
	e2.p.pollCommands(context.Background())
	e2.p.waitReviews()
	got := r2.got()
	if len(got) != 2 || !(got[0] == "claude:31" && got[1] == "codex:31" || got[0] == "codex:31" && got[1] == "claude:31") {
		t.Fatalf("policy reviewers %v", got)
	}
	// the policy without pr_commands: nothing
	if err := os.WriteFile(pp, []byte("version: 1\nallowlist: [draft_pr, ai_review]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := live.Reload(); err != nil {
		t.Fatal(err)
	}
	n := l2.n()
	e2.p.pollCommands(context.Background())
	if l2.n() != n {
		t.Fatal("polled without pr_commands in the policy")
	}
}

func TestPRCommandsFailuresLeaveTaskAlone(t *testing.T) {
	// a failed list: nothing written, retried next round
	l := &fakeLister{code: "upstream_error"}
	r := newReqReviewer()
	e := newEnv(t, withCommands(l, r, "", allCmdKinds...))
	e.createdPR()
	before := e.task()
	e.p.pollCommands(context.Background())
	e.p.pollCommands(context.Background())
	if l.n() != 2 || r.calls() != 0 || len(e.cmdEvents()) != 0 {
		t.Fatalf("list %d review %d", l.n(), r.calls())
	}
	if _, err := os.Stat(CommandsPath(e.p.cfg.ReportDir, e.id)); !os.IsNotExist(err) {
		t.Fatal("state written after a failed list")
	}
	// an unreadable state file: the task is skipped, nothing runs
	l.mu.Lock()
	l.code, l.cmds = "", []PRCommand{{CommentID: 9}}
	l.mu.Unlock()
	if err := os.MkdirAll(e.p.cfg.ReportDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`{"processed":[9`, `{"processed":[9],"closed":false,"x":1}`, `{"processed":[0]}`, `[]`} {
		if err := os.WriteFile(CommandsPath(e.p.cfg.ReportDir, e.id), []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		e.p.pollCommands(context.Background())
		e.p.waitReviews()
		if r.calls() != 0 {
			t.Fatalf("ran with state %s", bad)
		}
	}
	// a failed review does not change the task or its PR
	if err := os.Remove(CommandsPath(e.p.cfg.ReportDir, e.id)); err != nil {
		t.Fatal(err)
	}
	r.fakeReviewer.code = "upstream_error"
	e.p.pollCommands(context.Background())
	e.p.waitReviews()
	after := e.task()
	if r.calls() != 1 || after.State != before.State || after.MRState != before.MRState || after.MRIID != before.MRIID || after.HeadSHA != before.HeadSHA {
		t.Fatalf("task changed: %+v", after)
	}
	// a reviewer that cannot take requests: failed, nothing runs
	l3 := &fakeLister{cmds: []PRCommand{{CommentID: 3}}}
	fr := &fakeReviewer{code: "posted"}
	e3 := newEnv(t, withCommands(l3, fr, "", allCmdKinds...))
	e3.createdPR()
	e3.p.pollCommands(context.Background())
	e3.p.waitReviews()
	if fr.calls() != 0 || len(e3.cmdEvents()) != 1 || e3.cmdEvents()[0].Payload["code"] != "failed" {
		t.Fatalf("plain reviewer: calls %d events %v", fr.calls(), e3.cmdEvents())
	}
}

func TestPRCommandsPollerStopsWithContext(t *testing.T) {
	l := &fakeLister{}
	e := newEnv(t, withCommands(l, newReqReviewer(), "", allCmdKinds...))
	e.createdPR()
	e.p.cmdInterval = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.p.RunCommandPoller(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for l.n() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("poller did not stop")
	}
	if l.n() < 2 {
		t.Fatalf("poller ran %d rounds", l.n())
	}
}

// ---------- the broker call ----------

// opBroker is a fake broker that answers every request with reply and
// records each request's op and args.
func opBroker(t *testing.T, reply string) (string, func() []map[string]any) {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "cmdb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	sock := filepath.Join(d, "b.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var mu sync.Mutex
	var got []map[string]any
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadBytes('\n')
				var req struct {
					Op   string         `json:"op"`
					Args map[string]any `json:"args"`
				}
				json.Unmarshal(line, &req)
				mu.Lock()
				req.Args["__op"] = req.Op
				got = append(got, req.Args)
				mu.Unlock()
				c.Write([]byte(reply + "\n"))
			}()
		}
	}()
	return sock, func() []map[string]any { mu.Lock(); defer mu.Unlock(); return append([]map[string]any(nil), got...) }
}

func TestBrokerMRListCommands(t *testing.T) {
	repo := t.TempDir()
	task := store.Task{ID: 8, Repo: repo, HeadSHA: fakeHead, MRIID: 3, MRState: store.MRCreated, Prompt: "secret request text"}
	sock, got := opBroker(t, `{"ok":true,"result":{"commands":[{"comment_id":12,"author":"alice","reviewer":"codex"},{"comment_id":9,"author":"bob","reviewer":""}]}}`)
	c := &BrokerMR{Client: &broker.Client{Socket: sock}}
	cmds, code := c.ListCommands(context.Background(), task)
	if code != "" || len(cmds) != 2 || cmds[0] != (PRCommand{CommentID: 12, Reviewer: "codex", Command: "review"}) ||
		cmds[1] != (PRCommand{CommentID: 9, Reviewer: "", Command: "review"}) {
		t.Fatalf("%v %q", cmds, code)
	}
	b, _ := json.Marshal(got()[0])
	if string(b) != `{"__op":"list_commands","head":"`+fakeHead+`","iid":3,"repo":"`+repo+`","task":8}` {
		t.Fatalf("args %s", b)
	}
	// refused locally: nothing sent
	for _, bad := range []store.Task{{ID: 8, Repo: repo, HeadSHA: "abc", MRIID: 3}, {ID: 8, Repo: repo, HeadSHA: fakeHead}, {ID: 0, Repo: repo, HeadSHA: fakeHead, MRIID: 3}, {ID: 8, Repo: "rel", HeadSHA: fakeHead, MRIID: 3}} {
		if _, code := c.ListCommands(context.Background(), bad); code != "bad_request" {
			t.Fatalf("%+v: %s", bad, code)
		}
	}
	if len(got()) != 1 {
		t.Fatal("a refused call was sent")
	}
	for reply, want := range map[string]string{
		`{"ok":false,"code":"pr_closed"}`:                                                                                             "pr_closed",
		`{"ok":false,"code":"unknown_op"}`:                                                                                            "unknown_op",
		`{"ok":true,"result":{"commands":[]}}`:                                                                                        "",
		`{"ok":true,"result":{}}`:                                                                                                     "upstream_error",
		`{"ok":true,"result":{"commands":null}}`:                                                                                      "upstream_error",
		`{"ok":true,"result":{"commands":[],"text":"x"}}`:                                                                             "upstream_error",
		`{"ok":true,"result":{"commands":[{"comment_id":1}]}}`:                                                                        "upstream_error",
		`{"ok":true,"result":{"commands":[{"comment_id":1,"author":"a","reviewer":"gpt"}]}}`:                                          "upstream_error",
		`{"ok":true,"result":{"commands":[{"comment_id":0,"author":"a","reviewer":""}]}}`:                                             "upstream_error",
		`{"ok":true,"result":{"commands":[{"comment_id":1,"author":"a b","reviewer":""}]}}`:                                           "upstream_error",
		`{"ok":true,"result":{"commands":[{"comment_id":1,"author":"a","reviewer":"","body":"x"}]}}`:                                  "upstream_error",
		`{"ok":true,"result":{"commands":[{"comment_id":1,"author":"a","reviewer":""},{"comment_id":1,"author":"a","reviewer":""}]}}`: "upstream_error",
		`{"ok":true,"result":{"commands":[` + strings.Repeat(`{"comment_id":1,"author":"a","reviewer":""},`, 5) + `{"comment_id":2,"author":"a","reviewer":""}]}}`: "upstream_error",
	} {
		s2, _ := opBroker(t, reply)
		c2 := &BrokerMR{Client: &broker.Client{Socket: s2}}
		if cmds, code := c2.ListCommands(context.Background(), task); code != want || (want != "" && cmds != nil) {
			t.Errorf("reply %s: %v %q want %q", reply, cmds, code, want)
		}
	}
}

func TestBrokerMRReviewRequestSendsTheRequest(t *testing.T) {
	g := realGit(t)
	repo, base, head := factsRepo(t)
	sock, got := reviewBroker(t, reviewOK)
	c := &BrokerMR{Client: &broker.Client{Socket: sock}, ReportDir: t.TempDir(), Git: g}
	tk := store.Task{ID: 8, Repo: repo, Base: base, HeadSHA: head}
	if code := c.ReviewMR(context.Background(), tk, 3, "openai"); code != "posted" {
		t.Fatal(code)
	}
	if code := c.ReviewMRRequest(context.Background(), tk, 3, "openai", 4242); code != "posted" {
		t.Fatal(code)
	}
	for _, bad := range []int64{0, -1} {
		if code := c.ReviewMRRequest(context.Background(), tk, 3, "openai", bad); code != "bad_request" {
			t.Fatal(code)
		}
	}
	calls := got()
	if len(calls) != 2 {
		t.Fatalf("calls %d", len(calls))
	}
	if _, has := calls[0]["request"]; has {
		t.Fatal("the automatic review carries a request")
	}
	if calls[1]["request"] != float64(4242) || calls[1]["head"] != head {
		t.Fatalf("request call %v", calls[1])
	}
}
