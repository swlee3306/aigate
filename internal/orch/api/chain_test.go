package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"aigate/internal/orch/policy"
	"aigate/internal/orch/store"
	"aigate/internal/plandoc"
)

// docs/75 T4: the chain executor, driven tick by tick with fake pr_state / sync / successor and a real SQLite store.

// chainOwner is the actor of token principal "alice" (so the API tests can use it).
const chainOwner = "token:alice"

type chainEnv struct {
	*planEnv
	mu      sync.Mutex
	pr      map[int64]string // pr number → pr_state answer
	sync    string           // sync status the fake repository sync answers
	syncs   int
	succ    map[int64]int64
	branch  string
	h       *handler
	slicesN int
}

func newChainEnv(t *testing.T) *chainEnv {
	t.Helper()
	pe := newPlanEnv(t, true)
	e := &chainEnv{planEnv: pe, pr: map[int64]string{}, sync: "up_to_date", succ: map[int64]int64{}, h: pe.d.handler}
	e.branch = strings.TrimSpace(git(t, e.repo, "rev-parse", "--abbrev-ref", "HEAD"))
	e.setPolicy(true)
	e.h.chain.grace = -1
	e.h.chain.prState = func(_ context.Context, _ string, pr int64) (string, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if s, ok := e.pr[pr]; ok {
			return s, nil
		}
		return "open", nil
	}
	e.h.chain.syncRepo = func(context.Context, string) string {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.syncs++
		return e.sync
	}
	e.h.chain.successor = func(id int64) (int64, bool) {
		e.mu.Lock()
		defer e.mu.Unlock()
		c, ok := e.succ[id]
		return c, ok
	}
	e.st.SetClock(pe.clk.now)
	return e
}

func (e *chainEnv) setPolicy(on bool) {
	al := []string{"push_branch", "plan"}
	if on {
		al = append(al, "plan_chain")
	}
	e.h.policy = func() PolicyView { return PolicyView{Hash: "h", Allowlist: al, PlanAIMode: "api"} }
}

// startPlan stores an approved-and-started plan of n slices in a chain (s2 after s1, s3 after s2).
func (e *chainEnv) startPlan(t *testing.T, id string, n int) {
	t.Helper()
	ctx := context.Background()
	doc := plandoc.Doc{Summary: "the goal"}
	var rows []store.PlanSlice
	for i := 1; i <= n; i++ {
		sid := "s" + string(rune('0'+i))
		var deps []string
		depJSON := "[]"
		if i > 1 {
			deps = []string{"s" + string(rune('0'+i-1))}
			depJSON = `["` + deps[0] + `"]`
		}
		title := "Slice " + sid
		doc.Slices = append(doc.Slices, plandoc.Slice{ID: sid, Title: title, Instruction: "do " + sid + " now", DependsOn: deps})
		rows = append(rows, store.PlanSlice{SliceID: sid, Ord: i, Title: title, Instruction: "do " + sid + " now",
			InstructionHash: hashText("do " + sid + " now"), DependsOn: depJSON})
	}
	b, _ := json.Marshal(doc)
	p := store.Plan{ID: id, Owner: chainOwner, Project: e.repo, Branch: e.branch, Class: "registered", Agent: "claude",
		Requirement: "idea", State: store.PlanApproved, AIMode: "api", Doc: string(b), ApprovedHash: "h"}
	if err := e.st.CreatePlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := e.st.ReplaceSlices(ctx, chainOwner, id, store.PlanApproved, rows); err != nil {
		t.Fatal(err)
	}
	if err := e.st.StartPlan(ctx, chainOwner, id); err != nil {
		t.Fatal(err)
	}
}

func (e *chainEnv) tick() { e.h.chainTick(context.Background()) }

func (e *chainEnv) plan(t *testing.T, id string) (store.Plan, []store.PlanSlice) {
	t.Helper()
	p, sl, err := e.st.GetPlan(context.Background(), chainOwner, id)
	if err != nil {
		t.Fatal(err)
	}
	return p, sl
}

// taskOf returns the task number of slice sid.
func (e *chainEnv) taskOf(t *testing.T, id, sid string) int64 {
	t.Helper()
	_, sl := e.plan(t, id)
	for _, s := range sl {
		if s.SliceID == sid {
			var n int64
			for _, c := range s.TaskID {
				n = n*10 + int64(c-'0')
			}
			return n
		}
	}
	t.Fatalf("no slice %s", sid)
	return 0
}

// finishTask drives a queued task to state, with a created PR number when pr > 0.
func (e *chainEnv) finishTask(t *testing.T, task int64, state store.State, pr int) {
	t.Helper()
	ctx := context.Background()
	tk, err := e.st.GetTask(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.Transition(ctx, task, tk.State, state, "test"); err != nil {
		t.Fatal(err)
	}
	if pr > 0 {
		if err := e.st.SetMR(ctx, task, "orch/x", pr, "https://example.test/pull/1", store.MRCreated, ""); err != nil {
			t.Fatal(err)
		}
	}
}

func sliceState(sl []store.PlanSlice, sid string) string {
	for _, s := range sl {
		if s.SliceID == sid {
			return s.State
		}
	}
	return ""
}

func TestChainSubmitsFirstSliceAfterSync(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	e.tick()
	p, sl := e.plan(t, "p_0000000000000001")
	if p.State != store.PlanRunning || sliceState(sl, "s1") != store.SliceSubmitted || sliceState(sl, "s2") != store.SliceWaiting {
		t.Fatalf("after one tick: plan %s, slices %+v", p.State, sl)
	}
	if e.syncs != 1 {
		t.Fatalf("syncs = %d, want 1", e.syncs)
	}
	tk, err := e.st.GetTask(context.Background(), e.taskOf(t, "p_0000000000000001", "s1"))
	if err != nil || !strings.Contains(tk.Prompt, "do s1 now") || tk.Repo != e.repo || tk.Class != "registered" || tk.Agent != "claude" {
		t.Fatalf("task = %+v, %v", tk, err)
	}
	if tk.LastActor != "system:plan" {
		t.Fatalf("actor = %q, want system:plan", tk.LastActor)
	}
	e.tick() // the task is still queued: nothing new
	if n, _ := e.st.CountQueued(context.Background()); n != 1 {
		t.Fatalf("queued = %d, want 1", n)
	}
}

func TestChainRunsSlicesInOrderAndFinishes(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 3)
	for i, sid := range []string{"s1", "s2", "s3"} {
		e.tick()
		_, sl := e.plan(t, "p_0000000000000001")
		if sliceState(sl, sid) != store.SliceSubmitted {
			t.Fatalf("round %d: %s = %s, want submitted (%+v)", i, sid, sliceState(sl, sid), sl)
		}
		for _, later := range []string{"s2", "s3"}[min(i, 1):] {
			if later > sid && sliceState(sl, later) != store.SliceWaiting {
				t.Fatalf("round %d: %s started early", i, later)
			}
		}
		task := e.taskOf(t, "p_0000000000000001", sid)
		e.finishTask(t, task, store.StateDone, 70+i)
		e.tick() // records the PR
		_, sl = e.plan(t, "p_0000000000000001")
		if sliceState(sl, sid) != store.SliceWaitingMerge {
			t.Fatalf("%s = %s, want waiting_merge", sid, sliceState(sl, sid))
		}
		e.mu.Lock()
		e.pr[int64(70+i)] = "merged"
		e.mu.Unlock()
		e.h.chain.mu.Lock()
		e.h.chain.mu.Unlock()
		// the PR check is due only after the interval: move the clock so the next tick reads it
		e.clk.set(e.clk.off + 2*time.Minute)
	}
	e.tick()
	p, sl := e.plan(t, "p_0000000000000001")
	if p.State != store.PlanDone {
		t.Fatalf("plan = %s, slices %+v", p.State, sl)
	}
}

func TestChainPausesWhenSyncIsNotClean(t *testing.T) {
	for _, st := range []string{"diverged", "dirty", "failed", "ahead", "detached", "unsupported"} {
		e := newChainEnv(t)
		e.sync = st
		e.startPlan(t, "p_0000000000000001", 2)
		e.tick()
		p, sl := e.plan(t, "p_0000000000000001")
		if p.State != store.PlanPaused || p.PausedReason != "sync_"+st || p.PausedKind != store.PausedFailure {
			t.Fatalf("%s: plan %s %q %q", st, p.State, p.PausedReason, p.PausedKind)
		}
		if n, _ := e.st.CountQueued(context.Background()); n != 0 || sliceState(sl, "s1") != store.SliceWaiting {
			t.Fatalf("%s: a task was created (%d) or the slice moved (%s)", st, n, sliceState(sl, "s1"))
		}
	}
}

func TestChainWaitsWhenRepositoryIsBusy(t *testing.T) {
	e := newChainEnv(t)
	e.sync = "busy"
	e.startPlan(t, "p_0000000000000001", 1)
	e.tick()
	p, _ := e.plan(t, "p_0000000000000001")
	if p.State != store.PlanRunning {
		t.Fatalf("a busy repository paused the plan: %s", p.State)
	}
	if n, _ := e.st.CountQueued(context.Background()); n != 0 {
		t.Fatal("submitted while busy")
	}
	e.sync = "up_to_date"
	e.tick()
	if n, _ := e.st.CountQueued(context.Background()); n != 1 {
		t.Fatalf("queued = %d after the repository freed up", n)
	}
}

func TestChainPausesOnTaskFailedWithoutSuccessor(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	e.tick()
	e.finishTask(t, e.taskOf(t, "p_0000000000000001", "s1"), store.StateFailed, 0)
	e.tick()
	p, sl := e.plan(t, "p_0000000000000001")
	if p.State != store.PlanPaused || p.PausedReason != "failed" || sliceState(sl, "s1") != store.SliceFailed {
		t.Fatalf("plan %s %q, s1 %s", p.State, p.PausedReason, sliceState(sl, "s1"))
	}
}

func TestChainFollowsAutoReviseSuccessor(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	e.tick()
	first := e.taskOf(t, "p_0000000000000001", "s1")
	e.finishTask(t, first, store.StateFailed, 0)
	second, err := e.st.CreateTask(context.Background(), store.Task{Repo: e.repo, Base: e.branch, Prompt: "fix", Class: "registered", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.succ[first] = second
	e.mu.Unlock()
	e.tick() // follows the successor, which is still queued
	p, sl := e.plan(t, "p_0000000000000001")
	if p.State != store.PlanRunning || sliceState(sl, "s1") != store.SliceSubmitted || e.taskOf(t, "p_0000000000000001", "s1") != second {
		t.Fatalf("plan %s, s1 %s, task %d (want %d)", p.State, sliceState(sl, "s1"), e.taskOf(t, "p_0000000000000001", "s1"), second)
	}
	e.finishTask(t, second, store.StateDone, 88)
	e.tick()
	_, sl = e.plan(t, "p_0000000000000001")
	if sliceState(sl, "s1") != store.SliceWaitingMerge {
		t.Fatalf("s1 = %s, want waiting_merge", sliceState(sl, "s1"))
	}
}

func TestChainFailedTaskIsGivenAGraceForItsSuccessor(t *testing.T) {
	e := newChainEnv(t)
	e.h.chain.grace = time.Hour
	e.startPlan(t, "p_0000000000000001", 1)
	e.tick()
	e.finishTask(t, e.taskOf(t, "p_0000000000000001", "s1"), store.StateFailed, 0)
	e.tick()
	if p, _ := e.plan(t, "p_0000000000000001"); p.State != store.PlanRunning {
		t.Fatalf("paused inside the grace window: %s", p.State)
	}
	e.clk.set(2 * time.Hour)
	e.tick()
	if p, _ := e.plan(t, "p_0000000000000001"); p.State != store.PlanPaused {
		t.Fatalf("still running after the grace window: %s", p.State)
	}
}

func TestChainPausesWhenPRClosedUnmerged(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	e.tick()
	e.finishTask(t, e.taskOf(t, "p_0000000000000001", "s1"), store.StateDone, 71)
	e.tick() // records the PR
	e.mu.Lock()
	e.pr[71] = "closed"
	e.mu.Unlock()
	e.clk.set(2 * time.Minute)
	e.tick()
	p, sl := e.plan(t, "p_0000000000000001")
	if p.State != store.PlanPaused || p.PausedReason != "pr_closed" || p.PausedKind != store.PausedHumanWait || sliceState(sl, "s1") != store.SliceFailed {
		t.Fatalf("plan %s %q %q, s1 %s", p.State, p.PausedReason, p.PausedKind, sliceState(sl, "s1"))
	}
}

func TestChainPausesAsStalledAfterADayOfWaiting(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 1)
	e.tick()
	e.finishTask(t, e.taskOf(t, "p_0000000000000001", "s1"), store.StateDone, 71)
	e.tick()
	e.clk.set(25 * time.Hour)
	e.tick()
	p, _ := e.plan(t, "p_0000000000000001")
	if p.State != store.PlanPaused || p.PausedReason != "stalled" || p.PausedKind != store.PausedStalled {
		t.Fatalf("plan %s %q %q", p.State, p.PausedReason, p.PausedKind)
	}
}

func TestChainQueueFullRetriesThenPausesAfter30m(t *testing.T) {
	e := newChainEnv(t)
	e.h.queueLimitTotal = 1
	if _, err := e.st.CreateTask(context.Background(), store.Task{Repo: e.repo, Base: e.branch, Prompt: "filler", Class: "registered", Agent: "claude"}); err != nil {
		t.Fatal(err)
	}
	e.startPlan(t, "p_0000000000000001", 1)
	e.tick()
	p, sl := e.plan(t, "p_0000000000000001")
	if p.State != store.PlanRunning || sliceState(sl, "s1") != store.SliceWaiting {
		t.Fatalf("full queue: plan %s, s1 %s", p.State, sliceState(sl, "s1"))
	}
	e.clk.set(20 * time.Minute)
	e.tick()
	if p, _ := e.plan(t, "p_0000000000000001"); p.State != store.PlanRunning {
		t.Fatalf("paused after 20 minutes: %s", p.State)
	}
	e.clk.set(31 * time.Minute)
	e.tick()
	p, _ = e.plan(t, "p_0000000000000001")
	if p.State != store.PlanPaused || p.PausedReason != "queue_blocked" || p.PausedKind != store.PausedQueueBlocked {
		t.Fatalf("after 31 minutes: %s %q %q", p.State, p.PausedReason, p.PausedKind)
	}
}

func TestChainPolicyOffPausesAndLeavesSubmittedTaskAlone(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	e.tick()
	task := e.taskOf(t, "p_0000000000000001", "s1")
	e.setPolicy(false)
	e.tick()
	p, sl := e.plan(t, "p_0000000000000001")
	if p.State != store.PlanPaused || p.PausedReason != "policy_off" || p.PausedKind != store.PausedPolicyOff {
		t.Fatalf("plan %s %q %q", p.State, p.PausedReason, p.PausedKind)
	}
	tk, _ := e.st.GetTask(context.Background(), task)
	if tk.State != store.StateQueued || sliceState(sl, "s1") != store.SliceSubmitted {
		t.Fatalf("the submitted task or slice was touched: %s / %s", tk.State, sliceState(sl, "s1"))
	}
}

func TestChainStateSurvivesLosingMemory(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	e.tick()
	e.finishTask(t, e.taskOf(t, "p_0000000000000001", "s1"), store.StateDone, 71)
	e.tick()
	// a restart keeps nothing in memory but the database
	e.h.chain.mu.Lock()
	e.h.chain.blocked = nil
	e.h.chain.mu.Unlock()
	e.mu.Lock()
	e.pr[71] = "merged"
	e.mu.Unlock()
	e.clk.set(2 * time.Minute)
	e.tick()
	_, sl := e.plan(t, "p_0000000000000001")
	if sliceState(sl, "s1") != store.SliceMerged || sliceState(sl, "s2") != store.SliceSubmitted {
		t.Fatalf("slices after a restart: %+v", sl)
	}
}

func TestChainTicksInParallelCreateOneTask(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); e.tick() }()
	}
	wg.Wait()
	if n, _ := e.st.CountQueued(context.Background()); n != 1 {
		t.Fatalf("queued = %d, want 1", n)
	}
}

func TestChainWritesLedgerWithoutContent(t *testing.T) {
	e := newChainEnv(t)
	e.sync = "diverged"
	e.startPlan(t, "p_0000000000000001", 1)
	e.tick()
	b, err := os.ReadFile(policy.OrchLedgerPath(e.home))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.Contains(s, `"plan_chain"`) || !strings.Contains(s, `"paused"`) || !strings.Contains(s, "sync_diverged") {
		t.Fatalf("ledger lacks the pause: %s", s)
	}
	for _, secret := range []string{"do s1 now", "Slice s1", "the goal"} {
		if strings.Contains(s, secret) {
			t.Fatalf("ledger holds plan content %q: %s", secret, s)
		}
	}
}

func TestChainDoesNotTouchPlansThatAreNotRunning(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 1)
	if err := e.st.PausePlan(context.Background(), chainOwner, "p_0000000000000001", "user", store.PausedUser); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if n, _ := e.st.CountQueued(context.Background()); n != 0 {
		t.Fatal("a paused plan submitted a task")
	}
}

// Final review C2: a task that just became done has no PR recorded for a moment; that is not "no_pr".
func TestChainWaitsWhilePRIsBeingCreated(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	e.tick()
	task := e.taskOf(t, "p_0000000000000001", "s1")
	e.finishTask(t, task, store.StateDone, 0) // done, MRState still empty
	e.tick()
	p, sl := e.plan(t, "p_0000000000000001")
	if p.State != store.PlanRunning || sliceState(sl, "s1") != store.SliceSubmitted {
		t.Fatalf("paused too early: plan %s %q, s1 %s", p.State, p.PausedReason, sliceState(sl, "s1"))
	}
	// the PR shows up: the chain records it
	if err := e.st.SetMR(context.Background(), task, "orch/x", 71, "https://example.test/pull/1", store.MRCreated, ""); err != nil {
		t.Fatal(err)
	}
	e.tick()
	_, sl = e.plan(t, "p_0000000000000001")
	if sliceState(sl, "s1") != store.SliceWaitingMerge {
		t.Fatalf("s1 %s, want waiting_merge", sliceState(sl, "s1"))
	}
}

func TestChainPausesNoPRAfterSettleWindow(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	e.tick()
	e.finishTask(t, e.taskOf(t, "p_0000000000000001", "s1"), store.StateDone, 0)
	e.clk.set(10 * 60 * 1e9)
	e.tick()
	p, _ := e.plan(t, "p_0000000000000001")
	if p.State != store.PlanPaused || p.PausedReason != "no_pr" {
		t.Fatalf("plan %s %q, want paused no_pr", p.State, p.PausedReason)
	}
}

func TestChainUnreadableTaskDoesNotPauseOrBurnAnAttempt(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 1)
	e.tick()
	e.h.chain.getTask = func(context.Context, int64) (store.Task, error) {
		return store.Task{}, errors.New("database is locked")
	}
	e.tick()
	p, sl := e.plan(t, "p_0000000000000001")
	if p.State != store.PlanRunning || sliceState(sl, "s1") != store.SliceSubmitted {
		t.Fatalf("a transient read error: plan %s %q, s1 %s", p.State, p.PausedReason, sliceState(sl, "s1"))
	}
	e.h.chain.getTask = nil
	e.finishTask(t, e.taskOf(t, "p_0000000000000001", "s1"), store.StateDone, 81)
	e.tick()
	if _, sl := e.plan(t, "p_0000000000000001"); sliceState(sl, "s1") != store.SliceWaitingMerge {
		t.Fatalf("after the read works again: %s", sliceState(sl, "s1"))
	}
}

func TestChainBusyRepositoryPausesAfter30m(t *testing.T) {
	e := newChainEnv(t)
	e.sync = "busy"
	e.startPlan(t, "p_0000000000000001", 1)
	e.tick()
	e.clk.set(20 * time.Minute)
	e.tick()
	if p, _ := e.plan(t, "p_0000000000000001"); p.State != store.PlanRunning {
		t.Fatalf("paused after 20 minutes busy: %s", p.State)
	}
	e.clk.set(31 * time.Minute)
	e.tick()
	p, _ := e.plan(t, "p_0000000000000001")
	if p.State != store.PlanPaused || p.PausedReason != "queue_blocked" {
		t.Fatalf("after 31 minutes busy: %s %q", p.State, p.PausedReason)
	}
}

func TestChainPermanentPRStateErrorPausesAtOnce(t *testing.T) {
	for _, tc := range []struct {
		code  string
		pause bool
	}{{"not_github", true}, {"not_found", true}, {"unavailable", false}} {
		e := newChainEnv(t)
		e.startPlan(t, "p_0000000000000001", 2)
		e.tick()
		e.finishTask(t, e.taskOf(t, "p_0000000000000001", "s1"), store.StateDone, 71)
		e.tick() // records the PR
		e.h.chain.prState = func(context.Context, string, int64) (string, error) { return "", errors.New(tc.code) }
		e.clk.set(2 * time.Minute)
		e.tick()
		p, sl := e.plan(t, "p_0000000000000001")
		if tc.pause {
			if p.State != store.PlanPaused || p.PausedReason != "pr_unreadable" || p.PausedKind != store.PausedHumanWait || sliceState(sl, "s1") != store.SliceFailed {
				t.Errorf("%s: plan %s %q %q, s1 %s", tc.code, p.State, p.PausedReason, p.PausedKind, sliceState(sl, "s1"))
			}
		} else if p.State != store.PlanRunning {
			t.Errorf("%s (transient) paused the plan: %q", tc.code, p.PausedReason)
		}
	}
}

func TestPlanViewCarriesTheAutoMergeCodeOfASlicesTask(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	e.tick()
	task := e.taskOf(t, "p_0000000000000001", "s1")
	e.finishTask(t, task, store.StateDone, 71)
	e.tick()
	if err := e.st.SetAutoMerge(context.Background(), task, "cap_reached"); err != nil {
		t.Fatal(err)
	}
	var got planView
	if c, b := e.do(t, "alice", "GET", "/api/v1/plans/p_0000000000000001", nil); c != 200 || json.Unmarshal([]byte(b), &got) != nil {
		t.Fatalf("get: %d %s", c, b)
	}
	codes := map[string]string{}
	for _, s := range got.Slices {
		codes[s.ID] = s.AutoMerge
	}
	if codes["s1"] != "cap_reached" || codes["s2"] != "" {
		t.Fatalf("auto_merge per slice = %v", codes)
	}
}
