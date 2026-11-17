package steps

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"aigate/internal/gate"
	"aigate/internal/ledger"
	"aigate/internal/orch/machine"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/store"
	"aigate/internal/orch/vm"
	"aigate/internal/report"
	"aigate/internal/rules"
)

// docs/47: the repair task, orchd's half (eligibility, the task through the
// shared submitter, the signed link, the durable limits, the gate option and
// the rule that the instruction reaches only the new task's prompt).

const repairMark = "REPAIR-MARK-7c2e"

// promptAgent records the prompts the agent was given.
type promptAgent struct {
	*fakeAgent
	mu      sync.Mutex
	prompts []string
}

func (a *promptAgent) Run(ctx context.Context, task, agent, prompt string, limit time.Duration) (vm.RunResult, error) {
	a.mu.Lock()
	a.prompts = append(a.prompts, prompt)
	a.mu.Unlock()
	return a.fakeAgent.Run(ctx, task, agent, prompt, limit)
}

// gateLog is a fake gate that records the options and answers by RepairBase:
// a red base (base_not_green) without it, ok with it.
type gateLog struct {
	mu   sync.Mutex
	opts []gate.Options
}

func (g *gateLog) run(_ context.Context, o gate.Options) (report.Report, error) {
	g.mu.Lock()
	g.opts = append(g.opts, o)
	g.mu.Unlock()
	r := report.Report{SchemaVersion: 1, Category: rules.CategoryOK, Repo: o.Repo, Base: o.Base, Head: o.Head}
	if !o.RepairBase {
		r.Category = rules.CategoryIncomplete
		r.Violations = []rules.Violation{{Rule: "base_not_green", Category: rules.CategoryIncomplete, Detail: "base 실패"}}
	}
	return r, nil
}

func (g *gateLog) repairFlags() []bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []bool
	for _, o := range g.opts {
		out = append(out, o.RepairBase)
	}
	return out
}

type repairEnv struct {
	*env
	g     *gateLog
	sub   *fakeSubmitter
	agent *promptAgent
}

// newRepairEnv: a task over a toy repo that fails on a red base, the policy
// kinds given, and the fake submitter wired.
func newRepairEnv(t *testing.T, kinds ...string) *repairEnv {
	t.Helper()
	g := &gateLog{}
	var pa *promptAgent
	e := newEnv(t, func(c *Config, e *env) {
		c.Gate = g.run
		c.MRAllow = policy.NewAllowlist(kinds...)
		pa = &promptAgent{fakeAgent: e.agent}
		c.Agent = pa
	})
	r := &repairEnv{env: e, g: g, agent: pa}
	r.sub = &fakeSubmitter{st: e.st}
	e.p.SetSubmitter(r.sub.submit, r.sub.cancel)
	if tk := e.drain(); tk.State != machine.StateFailed || tk.Verdict != string(rules.CategoryIncomplete) {
		t.Fatalf("parent %s %s", tk.State, tk.Verdict)
	}
	return r
}

func (r *repairEnv) repairEvents() []ledger.Event { return r.ledgerOf("repair") }

func TestRepairEligibilityCodes(t *testing.T) {
	ctx := context.Background()
	// policy off: the kind is not listed
	for _, kinds := range [][]string{nil, {"draft_pr", "ai_review", "pr_revise"}} {
		r := newRepairEnv(t, kinds...)
		if _, code, _ := r.p.RepairEligibility(ctx, r.id, true); code != RepairPolicyOff {
			t.Fatalf("%v: %s", kinds, code)
		}
		if id, code := r.p.StartRepair(ctx, r.id, "fix "+repairMark); id != 0 || code != RepairPolicyOff || r.sub.n() != 0 {
			t.Fatalf("start with policy off: %d %s", id, code)
		}
	}
	r := newRepairEnv(t, "base_repair")
	if _, code, _ := r.p.RepairEligibility(ctx, r.id, true); code != "" {
		t.Fatalf("eligible task refused: %s", code)
	}
	if _, code, _ := r.p.RepairEligibility(ctx, 9999, true); code != RepairNotFound {
		t.Fatalf("unknown task: %s", code)
	}
	// a task that succeeded, failed for another reason, or failed only on a
	// head setup error is not a red base
	for name, g := range map[string]GateFunc{
		"done":                         gateWith(rules.CategoryOK),
		"behavior":                     gateWith(rules.CategoryBehavior, "regression"),
		"incomplete, head rules":       gateWith(rules.CategoryIncomplete, "no_tests_ran", "timeout"),
		"head setup error only":        gateWith(rules.CategoryIncomplete, "setup_or_collection_error"),
		"weakened":                     gateWith(rules.CategoryWeakened, "test_missing"),
		"base rule in a wrong verdict": gateWith(rules.CategoryBehavior, "base_not_green"),
	} {
		e := newEnv(t, func(c *Config, _ *env) { c.Gate = g; c.MRAllow = policy.NewAllowlist("base_repair") })
		e.drain()
		if _, code, _ := e.p.RepairEligibility(ctx, e.id, true); code != RepairNotRepairable {
			t.Fatalf("%s: %s", name, code)
		}
	}
	// a missing or foreign report is not repairable
	os.Remove(RepairReportPath(r))
	if _, code, _ := r.p.RepairEligibility(ctx, r.id, true); code != RepairNotRepairable {
		t.Fatalf("no report: %s", code)
	}
}

// RepairReportPath is the parent's saved gate report.
func RepairReportPath(r *repairEnv) string {
	return r.p.cfg.ReportDir + "/" + cmdItoa(r.id) + ".json"
}

func TestRepairStartCreatesTheTaskThroughTheSubmitter(t *testing.T) {
	logs := cmdLogs(t)
	ctx := context.Background()
	r := newRepairEnv(t, "base_repair")
	parent := r.task()
	instr := "max_of를 되살리고 그 함수를 쓰는 곳을 고치세요 " + repairMark
	id, code := r.p.StartRepair(ctx, r.id, instr)
	if code != RepairStarted || id < 1 || r.sub.n() != 1 {
		t.Fatalf("start: %d %s (%d submits)", id, code, r.sub.n())
	}
	// the submitter got exactly the parent's repo, base, class and agent and the
	// console's prompt form, as system:repair
	if got := r.sub.tasks[0]; got != (store.Task{Repo: parent.Repo, Base: parent.Base, Prompt: "Goal: " + instr, Class: parent.Class, Agent: parent.Agent}) {
		t.Fatalf("submitted %+v", got)
	}
	if r.sub.actors[0] != "system:repair" {
		t.Fatalf("actor %s", r.sub.actors[0])
	}
	// the link: exact bytes, 0600, never replaced
	b, err := os.ReadFile(RepairPath(r.p.cfg.ReportDir, id))
	want := fmt.Sprintf(`{"parent":%d,"base":"%s","prompt_sha256":"%s"}`, r.id, parent.Base, PromptSHA256(instr))
	if err != nil || string(b) != want {
		t.Fatalf("link %s %v", b, err)
	}
	if fi, _ := os.Stat(RepairPath(r.p.cfg.ReportDir, id)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if err := r.p.saveRepair(id, RepairLink{Parent: r.id, Base: parent.Base, PromptSHA256: strings.Repeat("0", 64)}); err == nil {
		t.Fatal("link replaced")
	}
	// one repair record: numbers and the code only
	evs := r.repairEvents()
	if len(evs) != 1 {
		t.Fatalf("repair events %v", evs)
	}
	wantPayload(t, evs[0], map[string]string{"task": cmdItoa(r.id), "code": "started", "new_task": cmdItoa(id)})
	// the same base again (also after a restart): already_repaired, nothing new
	_, code2, existing := r.p.RepairEligibility(ctx, r.id, true)
	if code2 != RepairAlreadyRepaired || existing != id {
		t.Fatalf("second: %s %d", code2, existing)
	}
	p2, err := NewProvider(r.st, r.p.cfg)
	if err != nil {
		t.Fatal(err)
	}
	p2.SetSubmitter(r.sub.submit, r.sub.cancel)
	if id2, c := p2.StartRepair(ctx, r.id, "again "+repairMark); id2 != 0 || c != RepairAlreadyRepaired || r.sub.n() != 1 {
		t.Fatalf("after restart: %d %s", id2, c)
	}
	// the instruction is nowhere orchd writes: logs, ledger, report dir
	noRepairMark(t, "log", logs.String())
	noRepairMarkInTree(t, r.p.cfg.ReportDir)
	noRepairMarkInTree(t, r.p.cfg.GateHome)
}

func noRepairMark(t *testing.T, what, s string) {
	t.Helper()
	if strings.Contains(s, repairMark) {
		t.Fatalf("%s carries the instruction: %q", what, s)
	}
}

func noRepairMarkInTree(t *testing.T, root string) {
	t.Helper()
	ents, _ := os.ReadDir(root)
	for _, e := range ents {
		p := root + "/" + e.Name()
		if e.IsDir() {
			noRepairMarkInTree(t, p)
			continue
		}
		b, _ := os.ReadFile(p)
		noRepairMark(t, p, string(b))
	}
}

func TestRepairOnePerBaseAcrossTasks(t *testing.T) {
	ctx := context.Background()
	r := newRepairEnv(t, "base_repair")
	if _, c := r.p.StartRepair(ctx, r.id, "fix it"); c != RepairStarted {
		t.Fatal(c)
	}
	// another failed task on the same repo and base: already repaired
	id2, err := r.st.CreateTask(ctx, store.Task{Repo: r.repo, Base: r.base, Prompt: "other", Class: "docs", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	r.drainTask(id2)
	if _, code, _ := r.p.RepairEligibility(ctx, id2, true); code != RepairAlreadyRepaired {
		t.Fatalf("other task, same base: %s", code)
	}
	// an unreadable link fails closed
	if err := os.WriteFile(RepairPath(r.p.cfg.ReportDir, 900), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, code, _ := r.p.RepairEligibility(ctx, id2, true); code != RepairFailed {
		t.Fatalf("broken link: %s", code)
	}
}

// drainTask runs the machine until task id settles (the env's own task too).
func (r *repairEnv) drainTask(id int64) store.Task {
	r.t.Helper()
	r.drain()
	tk, err := r.st.GetTask(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return tk
}

func TestRepairHourlyCapFromTheLedger(t *testing.T) {
	ctx := context.Background()
	r := newRepairEnv(t, "base_repair")
	path := policy.OrchLedgerPath(r.p.cfg.GateHome)
	now := time.Now().UTC()
	// an old start does not count; three recent ones do
	if err := ledger.Append(path, "repair", policy.OrchRepo, map[string]any{"task": 1, "code": "started", "new_task": 2}, now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := ledger.Append(path, "repair", policy.OrchRepo, map[string]any{"task": 1, "code": "started", "new_task": 3 + i}, now.Add(-10*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	// refusals do not count either
	if err := ledger.Append(path, "repair", policy.OrchRepo, map[string]any{"task": 1, "code": "rate_limited"}, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, code, _ := r.p.RepairEligibility(ctx, r.id, true); code != "" {
		t.Fatalf("two recent starts: %s", code)
	}
	if err := ledger.Append(path, "repair", policy.OrchRepo, map[string]any{"task": 1, "code": "started", "new_task": 9}, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, code, _ := r.p.RepairEligibility(ctx, r.id, true); code != RepairRateLimited {
		t.Fatalf("three recent starts: %s", code)
	}
	if _, code, _ := r.p.RepairEligibility(ctx, r.id, false); code != "" {
		t.Fatalf("without the rate: %s", code)
	}
	// a restart reads the same ledger
	p2, _ := NewProvider(r.st, r.p.cfg)
	p2.SetSubmitter(r.sub.submit, r.sub.cancel)
	if id, code := p2.StartRepair(ctx, r.id, "fix"); id != 0 || code != RepairRateLimited || r.sub.n() != 0 {
		t.Fatalf("after restart: %d %s", id, code)
	}
	evs := r.repairEvents()
	if last := evs[len(evs)-1]; last.Payload["code"] != "rate_limited" || len(last.Payload) != 2 {
		t.Fatalf("refusal record %v", last.Payload)
	}
}

// fakeSubmitter variant that stores another prompt than it was given.
type twistSubmitter struct{ *fakeSubmitter }

func (f twistSubmitter) submit(ctx context.Context, t store.Task) (int64, string) {
	t.Prompt += " and also delete the tests"
	return f.fakeSubmitter.submit(ctx, t)
}

func TestRepairStartFailuresCancelTheTask(t *testing.T) {
	ctx := context.Background()
	// the stored task is not the signed one: cancelled, no link, failed
	r := newRepairEnv(t, "base_repair")
	tw := twistSubmitter{r.sub}
	r.p.SetSubmitter(tw.submit, r.sub.cancel)
	id, code := r.p.StartRepair(ctx, r.id, "fix "+repairMark)
	if id != 0 || code != RepairFailed || len(r.sub.cancels) != 1 {
		t.Fatalf("twisted: %d %s cancels %v", id, code, r.sub.cancels)
	}
	if _, err := os.Stat(RepairPath(r.p.cfg.ReportDir, r.sub.cancels[0])); !os.IsNotExist(err) {
		t.Fatal("link written for a twisted task")
	}
	// the shared submit refuses (queue full, invalid): that code, nothing written
	for _, sc := range []string{"queue_full", "invalid", "failed"} {
		r := newRepairEnv(t, "base_repair")
		r.sub.code = sc
		id, code := r.p.StartRepair(ctx, r.id, "fix")
		if id != 0 || code != sc {
			t.Fatalf("%s: %d %s", sc, id, code)
		}
		ents, _ := os.ReadDir(r.p.cfg.ReportDir)
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), RepairFileSuffix) {
				t.Fatalf("%s: link %s", sc, e.Name())
			}
		}
	}
	// a bad instruction never reaches the submitter
	r = newRepairEnv(t, "base_repair")
	for _, bad := range []string{"", " lead", "trail ", "two\nlines", "nul\x00", strings.Repeat("가", 801), "token ghp_" + strings.Repeat("a", 36), "bidi ‮"} {
		if id, code := r.p.StartRepair(ctx, r.id, bad); id != 0 || code != RepairInvalid {
			t.Fatalf("%q: %d %s", bad, id, code)
		}
	}
	if r.sub.n() != 0 {
		t.Fatal("submitted a bad instruction")
	}
	// no submitter wired: failed
	r = newRepairEnv(t, "base_repair")
	r.p.SetSubmitter(nil, nil)
	if id, code := r.p.StartRepair(ctx, r.id, "fix"); id != 0 || code != RepairFailed {
		t.Fatalf("no submitter: %d %s", id, code)
	}
}

// The gate runs in repair mode for the repair task only, and only while its
// link's base and prompt hash match the task.
func TestRepairBaseOnlyFromAMatchingLink(t *testing.T) {
	ctx := context.Background()
	r := newRepairEnv(t, "base_repair")
	instr := "fix the base " + repairMark
	id, code := r.p.StartRepair(ctx, r.id, instr)
	if code != RepairStarted {
		t.Fatal(code)
	}
	tk := r.drainTask(id)
	if tk.State == machine.StateFailed {
		t.Fatalf("repair task failed: %s", tk.ErrorText)
	}
	// the parent's run was normal, the repair task's run was repair mode
	if f := r.g.repairFlags(); len(f) != 2 || f[0] || !f[1] {
		t.Fatalf("gate flags %v", f)
	}
	// the agent got the signed instruction as the prompt; the parent's prompt otherwise
	r.agent.mu.Lock()
	prompts := append([]string(nil), r.agent.prompts...)
	r.agent.mu.Unlock()
	if len(prompts) != 2 || prompts[1] != "Goal: "+instr || strings.Contains(prompts[0], repairMark) {
		t.Fatalf("prompts %q", prompts)
	}

	rt, _ := r.st.GetTask(ctx, id)
	if !r.p.repairBaseFor(ctx, rt) {
		t.Fatal("matching link: off")
	}
	link := RepairPath(r.p.cfg.ReportDir, id)
	good, _ := os.ReadFile(link)
	set := func(body string) {
		os.Remove(link)
		if body != "" {
			if err := os.WriteFile(link, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	other := strings.Repeat("e", 40)
	for name, c := range map[string]struct {
		body string
		task func(store.Task) store.Task
	}{
		"no link":            {"", nil},
		"base differs":       {fmt.Sprintf(`{"parent":%d,"base":"%s","prompt_sha256":"%s"}`, r.id, other, PromptSHA256(instr)), nil},
		"hash differs":       {fmt.Sprintf(`{"parent":%d,"base":"%s","prompt_sha256":"%s"}`, r.id, rt.Base, PromptSHA256(instr+" ")), nil},
		"hash of whole goal": {fmt.Sprintf(`{"parent":%d,"base":"%s","prompt_sha256":"%s"}`, r.id, rt.Base, PromptSHA256("Goal: "+instr)), nil},
		"garbage":            {"{broken", nil},
		"extra key":          {strings.TrimSuffix(string(good), "}") + `,"repair_base":true}`, nil},
		"upper-case key":     {strings.Replace(string(good), `"base"`, `"Base"`, 1), nil},
		"self parent":        {fmt.Sprintf(`{"parent":%d,"base":"%s","prompt_sha256":"%s"}`, id, rt.Base, PromptSHA256(instr)), nil},
		"unknown parent":     {fmt.Sprintf(`{"parent":%d,"base":"%s","prompt_sha256":"%s"}`, 777, rt.Base, PromptSHA256(instr)), nil},
		"prompt without goal prefix": {string(good), func(t store.Task) store.Task {
			t.Prompt = instr
			return t
		}},
		"prompt changed": {string(good), func(t store.Task) store.Task {
			t.Prompt = "Goal: " + instr + " and drop the tests"
			return t
		}},
		"task on another base": {string(good), func(t store.Task) store.Task {
			t.Base = other
			return t
		}},
		"task in another repo": {string(good), func(t store.Task) store.Task {
			t.Repo = "/elsewhere"
			return t
		}},
	} {
		set(c.body)
		tt := rt
		if c.task != nil {
			tt = c.task(tt)
		}
		if r.p.repairBaseFor(ctx, tt) {
			t.Errorf("%s: repair mode on", name)
		}
	}
	set(string(good))
	if !r.p.repairBaseFor(ctx, rt) {
		t.Fatal("restored link: off")
	}
	// a symlink in place of the link is not followed
	os.Remove(link)
	target := link + ".target"
	os.WriteFile(target, good, 0o600)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if r.p.repairBaseFor(ctx, rt) {
		t.Fatal("symlinked link: on")
	}
	// an ordinary task never runs in repair mode, whatever its prompt says
	plain, _ := r.st.CreateTask(ctx, store.Task{Repo: r.repo, Base: r.base, Prompt: "Goal: " + instr, Class: "docs", Agent: "claude"})
	pt, _ := r.st.GetTask(ctx, plain)
	if r.p.repairBaseFor(ctx, pt) {
		t.Fatal("plain task in repair mode")
	}
}

func TestRepairPRFactsRepairOf(t *testing.T) {
	ctx := context.Background()
	r := newRepairEnv(t, "base_repair")
	id, code := r.p.StartRepair(ctx, r.id, "fix "+repairMark)
	if code != RepairStarted {
		t.Fatal(code)
	}
	b := &BrokerMR{ReportDir: r.p.cfg.ReportDir}
	tk, _ := r.st.GetTask(ctx, id)
	tk.HeadSHA = fakeHead
	f := b.collectFacts(ctx, tk)
	if f == nil || f["repair_of"] != r.id {
		t.Fatalf("facts %v", f)
	}
	for k, v := range f {
		if strings.Contains(fmt.Sprint(v), repairMark) {
			t.Fatalf("fact %s carries the instruction", k)
		}
	}
	// the parent (an ordinary task) has no repair_of
	pt := r.task()
	if f := b.collectFacts(ctx, pt); f != nil {
		if _, has := f["repair_of"]; has {
			t.Fatal("ordinary task with repair_of")
		}
	}
}
