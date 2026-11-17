package steps

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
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

// docs/46: `/orch revise`, orchd's half (policy, the new task through the
// submitter, the parent link and depth, the hourly cap, the notices, and the
// rule that the instruction reaches only the new task's prompt).

// reviseMark is a recognisable string inside an instruction.
const reviseMark = "REVISE-MARK-5e0d"

// fakeSubmitter stands in for the API's internal submitter: it creates the
// task in the store (with the ctx's actor) unless code is set.
type fakeSubmitter struct {
	mu       sync.Mutex
	st       *store.Store
	code     string
	tasks    []store.Task
	actors   []string
	cancels  []int64
	fixedID  int64 // when set, answered instead of creating a task
	panicked bool
}

func (f *fakeSubmitter) submit(ctx context.Context, t store.Task) (int64, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tasks = append(f.tasks, t)
	f.actors = append(f.actors, store.ActorFrom(ctx))
	if f.panicked {
		panic("boom " + t.Prompt)
	}
	if f.code != "" {
		return 0, f.code
	}
	if f.fixedID > 0 {
		return f.fixedID, ""
	}
	id, err := f.st.CreateTask(ctx, t)
	if err != nil {
		return 0, "failed"
	}
	return id, ""
}

func (f *fakeSubmitter) cancel(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancels = append(f.cancels, id)
	return nil
}

func (f *fakeSubmitter) n() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.tasks) }

// fakeNoticer records every notice (the whole parent task, so a leak check
// can look at everything a notice could carry).
type fakeNoticer struct {
	mu    sync.Mutex
	code  string
	calls []string // "parent:iid:head:kind:ref"
	seen  []store.Task
}

func (f *fakeNoticer) PostNotice(_ context.Context, parent store.Task, kind string, ref int64) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("%d:%d:%s:%s:%d", parent.ID, parent.MRIID, parent.HeadSHA, kind, ref))
	f.seen = append(f.seen, parent)
	return f.code
}

func (f *fakeNoticer) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

var allReviseKinds = []string{"draft_pr", "pr_commands", "pr_revise"}

func withRevise(l CommandLister, n Noticer, reportDir string, kinds ...string) func(*Config, *env) {
	return func(c *Config, _ *env) {
		c.Commands = l
		c.Notice = n
		c.Publisher = &fakePub{}
		c.MRAllow = policy.NewAllowlist(kinds...)
		if reportDir != "" {
			c.ReportDir = reportDir
		}
	}
}

// taskLister answers list_commands per task (no entry: no commands).
type taskLister map[int64][]PRCommand

func (l taskLister) ListCommands(_ context.Context, t store.Task) ([]PRCommand, string) {
	return append([]PRCommand(nil), l[t.ID]...), ""
}

func reviseCmd(id int64, instr string) PRCommand {
	return PRCommand{CommentID: id, Command: cmdRevise, Instruction: instr, Head: fakeHead}
}

func (e *env) reviseSetup() *fakeSubmitter {
	e.t.Helper()
	sub := &fakeSubmitter{st: e.st}
	e.p.SetSubmitter(sub.submit, sub.cancel)
	e.createdPR()
	return sub
}

func (e *env) ledgerOf(typ string) []ledger.Event {
	e.t.Helper()
	evs, err := ledger.Events(policy.OrchLedgerPath(e.p.cfg.GateHome))
	if err != nil {
		e.t.Fatal(err)
	}
	var out []ledger.Event
	for _, ev := range evs {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

func wantPayload(t *testing.T, ev ledger.Event, want map[string]string) {
	t.Helper()
	if len(ev.Payload) != len(want) {
		t.Fatalf("payload %v want %v", ev.Payload, want)
	}
	for k, v := range want {
		if fmt.Sprint(ev.Payload[k]) != v {
			t.Fatalf("payload %v want %v", ev.Payload, want)
		}
	}
}

func TestPRReviseNothingWithoutPolicyKinds(t *testing.T) {
	for name, kinds := range map[string][]string{
		"none":                 nil,
		"no pr_revise":         {"draft_pr", "pr_commands"},
		"no pr_commands":       {"draft_pr", "pr_revise"},
		"no draft_pr":          {"pr_commands", "pr_revise"},
		"review kinds only":    {"draft_pr", "ai_review", "pr_commands"},
		"pr_revise+ai_review":  {"pr_revise", "ai_review", "draft_pr"},
		"everything but draft": {"ai_review", "pr_commands", "pr_revise", "notify"},
	} {
		logs := cmdLogs(t)
		reports := t.TempDir()
		l := &fakeLister{cmds: []PRCommand{reviseCmd(5, "do "+reviseMark)}}
		n := &fakeNoticer{}
		r := newReqReviewer()
		e := newEnv(t, withRevise(l, n, reports, kinds...))
		e.p.cfg.Review = r // a review command could run where the policy allows it
		sub := e.reviseSetup()
		e.p.pollCommands(context.Background())
		e.p.waitReviews()
		if sub.n() != 0 || len(n.got()) != 0 || r.calls() != 0 {
			t.Fatalf("%s: submit %d notices %v reviews %d", name, sub.n(), n.got(), r.calls())
		}
		if len(e.cmdEvents()) != 0 || logs.String() != "" {
			t.Fatalf("%s: recorded %v / log %q", name, e.cmdEvents(), logs.String())
		}
		if b, err := os.ReadFile(CommandsPath(reports, e.id)); err == nil && string(b) != `{"processed":[],"closed":false}` {
			t.Fatalf("%s: state %s", name, b)
		}
	}
	// all kinds, but no submitter wired: nothing either
	l := &fakeLister{cmds: []PRCommand{reviseCmd(5, "x")}}
	e := newEnv(t, withRevise(l, &fakeNoticer{}, "", allReviseKinds...))
	e.createdPR()
	e.p.pollCommands(context.Background())
	if l.n() != 0 || len(e.cmdEvents()) != 0 {
		t.Fatal("revise ran without a submitter")
	}
}

func TestPRReviseCreatesTheFollowUpTask(t *testing.T) {
	logs := cmdLogs(t)
	reports := t.TempDir()
	instr := "README에 설치 방법을 추가해 주세요 " + reviseMark
	l := &fakeLister{cmds: []PRCommand{reviseCmd(301, instr)}}
	n := &fakeNoticer{}
	e := newEnv(t, withRevise(l, n, reports, allReviseKinds...))
	sub := e.reviseSetup()
	ctx := context.Background()
	e.p.pollCommands(ctx)
	if sub.n() != 1 {
		t.Fatalf("submits %d", sub.n())
	}
	parent := e.task()
	got := sub.tasks[0]
	if got != (store.Task{Repo: parent.Repo, Base: fakeHead, Prompt: "Goal: " + instr, Class: parent.Class, Agent: parent.Agent}) {
		t.Fatalf("new task %+v", got)
	}
	if sub.actors[0] != "system:pr_comment" {
		t.Fatalf("actor %s", sub.actors[0])
	}
	list, _ := e.st.ListTasks(ctx, 10)
	child := list[0]
	if child.ID == e.id || child.Prompt != "Goal: "+instr || child.LastActor != "system:pr_comment" {
		t.Fatalf("child %+v", child)
	}
	// the parent link: exact, 0600
	b, err := os.ReadFile(RevisePath(reports, child.ID))
	if err != nil || string(b) != fmt.Sprintf(`{"parent":%d,"depth":1}`, e.id) {
		t.Fatalf("link %s %v", b, err)
	}
	if fi, _ := os.Stat(RevisePath(reports, child.ID)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("link mode %v", fi.Mode())
	}
	if b, _ := os.ReadFile(CommandsPath(reports, e.id)); string(b) != `{"processed":[301],"closed":false}` {
		t.Fatalf("state %s", b)
	}
	evs := e.cmdEvents()
	if len(evs) != 1 {
		t.Fatalf("pr_command events %v", evs)
	}
	wantPayload(t, evs[0], map[string]string{"task": cmdItoa(e.id), "command": "revise", "comment_id": "301", "code": "accepted", "new_task": cmdItoa(child.ID)})
	// the started notice, on the parent's PR, with the new task's number
	if g := n.got(); len(g) != 1 || g[0] != fmt.Sprintf("%d:7:%s:started:%d", e.id, fakeHead, child.ID) {
		t.Fatalf("notices %v", g)
	}
	nevs := e.ledgerOf("pr_notice")
	if len(nevs) != 1 {
		t.Fatalf("pr_notice events %v", nevs)
	}
	wantPayload(t, nevs[0], map[string]string{"task": cmdItoa(e.id), "kind": "started", "ref": cmdItoa(child.ID), "code": "posted"})
	// the same comment again, and after a restart: nothing
	e.p.pollCommands(ctx)
	p2, err := NewProvider(e.st, e.p.cfg)
	if err != nil {
		t.Fatal(err)
	}
	p2.SetSubmitter(sub.submit, sub.cancel)
	p2.pollCommands(ctx)
	if sub.n() != 1 || len(e.cmdEvents()) != 1 || len(n.got()) != 1 {
		t.Fatalf("handled again: %d %v", sub.n(), e.cmdEvents())
	}
	if _, err := ledger.Verify(policy.OrchLedgerPath(e.p.cfg.GateHome)); err != nil {
		t.Fatal(err)
	}
	if tk := e.task(); tk.MRState != store.MRCreated || tk.MRIID != 7 || tk.State != parent.State {
		t.Fatalf("parent changed: %+v", tk)
	}
	// the instruction is in the new task's prompt and nowhere else orchd writes
	noMark(t, "log", logs.String())
	noMarkInTree(t, reports)
	noMarkInTree(t, e.p.cfg.GateHome)
	for _, s := range n.seen {
		if s.ID != e.id || strings.Contains(s.Prompt, reviseMark) {
			t.Fatalf("notice for %+v", s)
		}
	}
}

func noMark(t *testing.T, what, s string) {
	t.Helper()
	if strings.Contains(s, reviseMark) {
		t.Fatalf("%s carries the instruction: %q", what, s)
	}
}

func noMarkInTree(t *testing.T, root string) {
	t.Helper()
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		noMark(t, p, string(b))
		return nil
	})
}

func TestPRReviseRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		cmd     PRCommand
		subCode string
		link    string // the parent's link file ("" = none)
		want    string
	}{
		"head moved":       {cmd: PRCommand{CommentID: 9, Command: cmdRevise, Instruction: "x " + reviseMark, Head: strings.Repeat("c", 40)}, want: "head_changed"},
		"no head":          {cmd: PRCommand{CommentID: 9, Command: cmdRevise, Instruction: "x " + reviseMark}, want: "head_changed"},
		"secret":           {cmd: reviseCmd(9, "use ghp_"+strings.Repeat("A1b2", 6)+" "+reviseMark), want: "invalid"},
		"newline":          {cmd: reviseCmd(9, "a\nb "+reviseMark), want: "invalid"},
		"too long":         {cmd: reviseCmd(9, strings.Repeat("가", 801)+reviseMark), want: "invalid"},
		"queue full":       {cmd: reviseCmd(9, "x "+reviseMark), subCode: "queue_full", want: "queue_full"},
		"invalid":          {cmd: reviseCmd(9, "x "+reviseMark), subCode: "invalid", want: "invalid"},
		"failed":           {cmd: reviseCmd(9, "x "+reviseMark), subCode: "failed", want: "failed"},
		"odd code":         {cmd: reviseCmd(9, "x "+reviseMark), subCode: "teapot", want: "failed"},
		"depth 3":          {cmd: reviseCmd(9, "x "+reviseMark), link: `{"parent":99,"depth":3}`, want: "depth"},
		"unreadable link":  {cmd: reviseCmd(9, "x "+reviseMark), link: `{"parent":99}`, want: "failed"},
		"link extra field": {cmd: reviseCmd(9, "x "+reviseMark), link: `{"parent":99,"depth":1,"text":"x"}`, want: "failed"},
	} {
		logs := cmdLogs(t)
		reports := t.TempDir()
		l := &fakeLister{cmds: []PRCommand{tc.cmd}}
		n := &fakeNoticer{}
		e := newEnv(t, withRevise(l, n, reports, allReviseKinds...))
		sub := e.reviseSetup()
		sub.code = tc.subCode
		if tc.link != "" {
			if err := os.WriteFile(RevisePath(reports, e.id), []byte(tc.link), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		e.p.pollCommands(context.Background())
		evs := e.cmdEvents()
		if len(evs) != 1 {
			t.Fatalf("%s: events %v", name, evs)
		}
		wantPayload(t, evs[0], map[string]string{"task": cmdItoa(e.id), "command": "revise", "comment_id": "9", "code": tc.want})
		if tc.subCode == "" && sub.n() != 0 {
			t.Fatalf("%s: submitted", name)
		}
		if len(n.got()) != 0 {
			t.Fatalf("%s: notice %v", name, n.got())
		}
		list, _ := e.st.ListTasks(context.Background(), 10)
		if len(list) != 1 {
			t.Fatalf("%s: %d tasks", name, len(list))
		}
		noMark(t, name+" log", logs.String())
		noMarkInTree(t, reports)
		noMarkInTree(t, e.p.cfg.GateHome)
	}
}

func TestPRReviseDepthChain(t *testing.T) {
	reports := t.TempDir()
	l := &fakeLister{}
	n := &fakeNoticer{}
	e := newEnv(t, withRevise(l, n, reports, allReviseKinds...))
	sub := e.reviseSetup()
	// the parent is itself depth 2: the new task is depth 3 (the last allowed)
	if err := os.WriteFile(RevisePath(reports, e.id), []byte(`{"parent":99,"depth":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	l.cmds = []PRCommand{reviseCmd(1, "third")}
	e.p.pollCommands(context.Background())
	if sub.n() != 1 {
		t.Fatalf("submits %d", sub.n())
	}
	list, _ := e.st.ListTasks(context.Background(), 1)
	b, _ := os.ReadFile(RevisePath(reports, list[0].ID))
	if string(b) != fmt.Sprintf(`{"parent":%d,"depth":3}`, e.id) {
		t.Fatalf("link %s", b)
	}
	// a revise of that depth-3 task is refused (depth 4)
	e.p.cfg.Commands = taskLister{list[0].ID: {reviseCmd(2, "fourth")}}
	e.sql(`UPDATE tasks SET head_sha = ?, mr_state = 'created', mr_iid = 8 WHERE id = ?`, fakeHead, list[0].ID)
	e.p.pollCommands(context.Background())
	if sub.n() != 1 {
		t.Fatalf("depth 4 submitted")
	}
	evs := e.cmdEvents()
	if c := evs[len(evs)-1].Payload["code"]; c != "depth" {
		t.Fatalf("code %v", c)
	}
}

func TestPRReviseHourlyLimitPerPR(t *testing.T) {
	reports := t.TempDir()
	l := &fakeLister{cmds: []PRCommand{reviseCmd(1, "a"), reviseCmd(2, "b"), reviseCmd(3, "c")}}
	n := &fakeNoticer{}
	e := newEnv(t, withRevise(l, n, reports, allReviseKinds...))
	sub := e.reviseSetup()
	// three accepted reviews of this PR do not count toward the revise cap
	for i := int64(0); i < 3; i++ {
		if err := e.p.recordCommand(e.id, PRCommand{CommentID: 900 + i}, CommandAccepted); err != nil {
			t.Fatal(err)
		}
	}
	e.p.pollCommands(context.Background())
	if sub.n() != 2 {
		t.Fatalf("submits %d", sub.n())
	}
	var codes []string
	for _, ev := range e.cmdEvents() {
		if ev.Payload["command"] == "revise" {
			codes = append(codes, fmt.Sprint(ev.Payload["comment_id"], ":", ev.Payload["code"]))
		}
	}
	if strings.Join(codes, ",") != "1:accepted,2:accepted,3:rate_limited" {
		t.Fatalf("codes %v", codes)
	}
	// revises do not count toward the review cap either
	if k, _ := e.p.acceptedLastHour(e.id, cmdReview); k != 3 {
		t.Fatalf("review count %d", k)
	}
	// a restart does not reset the count (it is in the ledger)
	p2, err := NewProvider(e.st, e.p.cfg)
	if err != nil {
		t.Fatal(err)
	}
	p2.SetSubmitter(sub.submit, sub.cancel)
	l.cmds = []PRCommand{reviseCmd(4, "d")}
	p2.pollCommands(context.Background())
	if sub.n() != 2 {
		t.Fatalf("restart reset the cap: %d", sub.n())
	}
	// an hour later it is allowed again
	p2.now = func() time.Time { return time.Now().Add(61 * time.Minute) }
	l.cmds = []PRCommand{reviseCmd(5, "e")}
	p2.pollCommands(context.Background())
	if sub.n() != 3 {
		t.Fatalf("after an hour: %d", sub.n())
	}
}

func TestPRReviseLinkFailureCancelsTheTask(t *testing.T) {
	reports := t.TempDir()
	l := &fakeLister{cmds: []PRCommand{reviseCmd(1, "x")}}
	n := &fakeNoticer{}
	e := newEnv(t, withRevise(l, n, reports, allReviseKinds...))
	sub := e.reviseSetup()
	// the submitter answers an id whose link already exists: never replaced
	sub.fixedID = 4242
	if err := os.WriteFile(RevisePath(reports, 4242), []byte(`{"parent":1,"depth":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	e.p.pollCommands(context.Background())
	if len(sub.cancels) != 1 || sub.cancels[0] != 4242 {
		t.Fatalf("cancels %v", sub.cancels)
	}
	if b, _ := os.ReadFile(RevisePath(reports, 4242)); string(b) != `{"parent":1,"depth":1}` {
		t.Fatalf("existing link touched: %s", b)
	}
	evs := e.cmdEvents()
	if len(evs) != 1 || evs[0].Payload["code"] != "failed" || len(n.got()) != 0 {
		t.Fatalf("events %v notices %v", evs, n.got())
	}
	// a panicking submitter is a failure too, and its value is not logged
	logs := cmdLogs(t)
	sub.fixedID, sub.panicked = 0, true
	l.cmds = []PRCommand{reviseCmd(2, "x "+reviseMark)}
	e.p.pollCommands(context.Background())
	if evs := e.cmdEvents(); evs[len(evs)-1].Payload["code"] != "failed" {
		t.Fatalf("events %v", evs)
	}
	noMark(t, "log", logs.String())
}

// The follow-up task's Draft PR: the parent's PR gets the pr notice with the
// new PR number; a failing notice changes nothing.
func TestPRNoticeWhenTheFollowUpPRIsCreated(t *testing.T) {
	for _, noticeCode := range []string{"", "upstream_error"} {
		reports := t.TempDir()
		n := &fakeNoticer{code: noticeCode}
		mr := &fakeMR{res: MRResult{IID: 45, URL: "https://forge.invalid/x/pull/45", Created: true}}
		e := newEnv(t, func(c *Config, e *env) {
			withRevise(&fakeLister{}, n, reports, allReviseKinds...)(c, e)
			c.MR = mr
		})
		ctx := context.Background()
		// the parent: a done task with a created PR (iid 7, head fakeHead)
		if tk := e.drain(); tk.State != "done" || tk.MRState != store.MRCreated {
			t.Fatalf("parent %+v", tk)
		}
		e.sql(`UPDATE tasks SET mr_iid = 7 WHERE id = ?`, e.id)
		if len(n.got()) != 0 {
			t.Fatalf("an ordinary task's PR sent a notice: %v", n.got())
		}
		// the child, linked to the parent
		child, err := e.st.CreateTask(ctx, store.Task{Repo: e.repo, Base: e.base, Prompt: "Goal: " + reviseMark, Class: "docs", Agent: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.p.saveRevise(child, reviseLink{Parent: e.id, Depth: 1}); err != nil {
			t.Fatal(err)
		}
		logs := cmdLogs(t)
		if tk := e.drain(); tk.ID != e.id {
			t.Fatal("drain")
		}
		e.p.waitReviews()
		e.p.waitNotices()
		ct, _ := e.st.GetTask(ctx, child)
		if ct.State != "done" || ct.MRState != store.MRCreated || ct.MRIID != 45 {
			t.Fatalf("child %+v", ct)
		}
		if g := n.got(); len(g) != 1 || g[0] != fmt.Sprintf("%d:7:%s:pr:45", e.id, fakeHead) {
			t.Fatalf("notices %v", g)
		}
		want := "posted"
		if noticeCode != "" {
			want = noticeCode
		}
		nevs := e.ledgerOf("pr_notice")
		if len(nevs) != 1 {
			t.Fatalf("pr_notice %v", nevs)
		}
		wantPayload(t, nevs[0], map[string]string{"task": cmdItoa(e.id), "kind": "pr", "ref": "45", "code": want})
		if !strings.Contains(logs.String(), fmt.Sprintf("orchd: pr notice pr task %d ref 45: %s", e.id, want)) {
			t.Fatalf("log %q", logs.String())
		}
		noMark(t, "log", logs.String())
		noMarkInTree(t, reports)
		noMarkInTree(t, e.p.cfg.GateHome)
		// what reached the PR creator is the normal create_mr input (the broker
		// keeps the prompt out of the title and description, W3d-1)
		if mr.calls() != 2 {
			t.Fatalf("create_mr calls %d", mr.calls())
		}
	}
}

// ---------- the broker calls ----------

func TestBrokerMRListCommandsRevise(t *testing.T) {
	repo := t.TempDir()
	task := store.Task{ID: 8, Repo: repo, HeadSHA: fakeHead, MRIID: 3, MRState: store.MRCreated}
	sock, _ := opBroker(t, `{"ok":true,"result":{"commands":[`+
		`{"comment_id":12,"author":"rob","reviewer":"","command":"revise","instruction":"고쳐 주세요"},`+
		`{"comment_id":9,"author":"bob","reviewer":"codex","command":"review"}],"head":"`+fakeHead+`"}}`)
	c := &BrokerMR{Client: &broker.Client{Socket: sock}}
	cmds, code := c.ListCommands(context.Background(), task)
	if code != "" || len(cmds) != 2 ||
		cmds[0] != (PRCommand{CommentID: 12, Command: "revise", Instruction: "고쳐 주세요", Head: fakeHead}) ||
		cmds[1] != (PRCommand{CommentID: 9, Reviewer: "codex", Command: "review", Head: fakeHead}) {
		t.Fatalf("%+v %q", cmds, code)
	}
	cmdOf := func(extra string) string {
		return `{"ok":true,"result":{"commands":[{"comment_id":1,"author":"a",` + extra + `}],"head":"` + fakeHead + `"}}`
	}
	for reply, want := range map[string]string{
		cmdOf(`"reviewer":"","command":"review","instruction":"x"`):                       "upstream_error",
		cmdOf(`"reviewer":"","command":"revise"`):                                         "upstream_error",
		cmdOf(`"reviewer":"codex","command":"revise","instruction":"x"`):                  "upstream_error",
		cmdOf(`"reviewer":"","command":"merge"`):                                          "upstream_error",
		cmdOf(`"reviewer":"","command":"revise","instruction":""`):                        "upstream_error",
		cmdOf(`"reviewer":"","command":"revise","instruction":"a\nb"`):                    "upstream_error",
		cmdOf(`"reviewer":"","command":"revise","instruction":" x"`):                      "upstream_error",
		cmdOf(`"reviewer":"","command":"revise","instruction":"a​b"`):                     "upstream_error",
		cmdOf(`"reviewer":"","command":"revise","instruction":"ok","x":1`):                "upstream_error",
		cmdOf(`"reviewer":"","command":"revise","instruction":"ok"`):                      "",
		`{"ok":true,"result":{"commands":[],"head":"abc"}}`:                               "upstream_error",
		`{"ok":true,"result":{"commands":[],"head":null}}`:                                "",
		`{"ok":true,"result":{"commands":[{"comment_id":1,"author":"a","reviewer":""}]}}`: "",
	} {
		s2, _ := opBroker(t, reply)
		c2 := &BrokerMR{Client: &broker.Client{Socket: s2}}
		if cmds, code := c2.ListCommands(context.Background(), task); code != want || (want != "" && cmds != nil) {
			t.Errorf("reply %s: %v %q want %q", reply, cmds, code, want)
		}
	}
}

func TestBrokerMRPostNotice(t *testing.T) {
	repo := t.TempDir()
	parent := store.Task{ID: 8, Repo: repo, HeadSHA: fakeHead, MRIID: 3, MRState: store.MRCreated, Prompt: "parent prompt " + reviseMark}
	sock, got := opBroker(t, `{"ok":true,"result":{"posted":true}}`)
	c := &BrokerMR{Client: &broker.Client{Socket: sock}}
	if code := c.PostNotice(context.Background(), parent, NoticeStarted, 130); code != "" {
		t.Fatal(code)
	}
	b, _ := json.Marshal(got()[0])
	if string(b) != `{"__op":"post_notice","head":"`+fakeHead+`","iid":3,"kind":"started","ref":130,"repo":"`+repo+`","task":8}` {
		t.Fatalf("args %s", b)
	}
	for _, bad := range []struct {
		t    store.Task
		kind string
		ref  int64
	}{
		{store.Task{ID: 8, Repo: repo, HeadSHA: "abc", MRIID: 3}, "pr", 4},
		{store.Task{ID: 8, Repo: repo, HeadSHA: fakeHead}, "pr", 4},
		{store.Task{ID: 8, Repo: "rel", HeadSHA: fakeHead, MRIID: 3}, "pr", 4},
		{parent, "done", 4},
		{parent, "pr", 0},
	} {
		if code := c.PostNotice(context.Background(), bad.t, bad.kind, bad.ref); code != "bad_request" {
			t.Fatalf("%+v: %s", bad, code)
		}
	}
	if len(got()) != 1 {
		t.Fatal("a refused call was sent")
	}
	for reply, want := range map[string]string{
		`{"ok":false,"code":"already_posted"}`:       "already_posted",
		`{"ok":false,"code":"unknown_op"}`:           "unknown_op",
		`{"ok":true,"result":{"posted":false}}`:      "upstream_error",
		`{"ok":true,"result":{}}`:                    "upstream_error",
		`{"ok":true,"result":{"posted":true,"x":1}}`: "upstream_error",
		`{"ok":true,"result":{"posted":true}}`:       "",
	} {
		s2, _ := opBroker(t, reply)
		c2 := &BrokerMR{Client: &broker.Client{Socket: s2}}
		if code := c2.PostNotice(context.Background(), parent, NoticePR, 45); code != want {
			t.Errorf("reply %s: %q want %q", reply, code, want)
		}
	}
}
