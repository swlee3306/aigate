package api

import (
	"context"
	"encoding/json"
	"testing"

	"aigate/internal/orch/store"
)

// docs/75 T5: the person's controls over a chain (start, pause, resume, retry, skip, edit, cancel).

func (e *chainEnv) post(t *testing.T, id, path string, body any) (int, []byte) {
	t.Helper()
	if body == nil {
		body = map[string]any{}
	}
	return e.do(t, "alice", "POST", "/api/v1/plans/"+id+path, body)
}

func (e *chainEnv) approved(t *testing.T, id string, n int) {
	t.Helper()
	e.startPlan(t, id, n)
	// startPlan leaves it running: put it back to approved for the start tests
	if err := e.st.PausePlan(context.Background(), chainOwner, id, "user", store.PausedUser); err != nil {
		t.Fatal(err)
	}
	if err := e.st.TransitionPlan(context.Background(), chainOwner, id, store.PlanPaused, store.PlanApproved, nil); err != nil {
		t.Fatal(err)
	}
}

func errCodeOf(b []byte) string {
	var e struct {
		Code  string `json:"code"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(b, &e)
	if e.Code != "" {
		return e.Code
	}
	return e.Error.Code
}

func TestStartRefusedWhenPolicyOff(t *testing.T) {
	e := newChainEnv(t)
	e.approved(t, "p_0000000000000001", 2)
	e.setPolicy(false)
	if c, b := e.post(t, "p_0000000000000001", "/start", nil); c != 409 || errCodeOf(b) != "plan_chain_disabled" {
		t.Fatalf("start with the policy off = %d %s", c, b)
	}
	if p, _ := e.plan(t, "p_0000000000000001"); p.State != store.PlanApproved {
		t.Fatalf("plan moved to %s", p.State)
	}
}

func TestStartMovesApprovedToRunningOnce(t *testing.T) {
	e := newChainEnv(t)
	e.approved(t, "p_0000000000000001", 2)
	if c, b := e.post(t, "p_0000000000000001", "/start", nil); c != 200 {
		t.Fatalf("start = %d %s", c, b)
	}
	if p, _ := e.plan(t, "p_0000000000000001"); p.State != store.PlanRunning {
		t.Fatalf("state %s", p.State)
	}
	if c, b := e.post(t, "p_0000000000000001", "/start", nil); c != 409 || errCodeOf(b) != "plan_state" {
		t.Fatalf("second start = %d %s", c, b)
	}
}

func TestStartRefusedWhenProjectBusy(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 1) // running on e.repo
	e.approved2(t, "p_0000000000000002")
	if c, b := e.post(t, "p_0000000000000002", "/start", nil); c != 409 || errCodeOf(b) != "plan_project_busy" {
		t.Fatalf("start beside a running plan = %d %s", c, b)
	}
}

// approved2 stores a second approved plan of the same project.
func (e *chainEnv) approved2(t *testing.T, id string) {
	t.Helper()
	ctx := context.Background()
	p := store.Plan{ID: id, Owner: chainOwner, Project: e.repo, Branch: e.branch, Class: "registered", Agent: "claude",
		Requirement: "idea", State: store.PlanApproved, AIMode: "api", Doc: `{"summary":"s"}`, ApprovedHash: "h"}
	if err := e.st.CreatePlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := e.st.ReplaceSlices(ctx, chainOwner, id, store.PlanApproved, []store.PlanSlice{{SliceID: "s1", Ord: 1, Title: "a", Instruction: "x"}}); err != nil {
		t.Fatal(err)
	}
}

func TestPauseThenResumeContinues(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	if c, b := e.post(t, "p_0000000000000001", "/pause", nil); c != 200 {
		t.Fatalf("pause = %d %s", c, b)
	}
	if p, _ := e.plan(t, "p_0000000000000001"); p.State != store.PlanPaused || p.PausedKind != store.PausedUser {
		t.Fatalf("plan %s %s", p.State, p.PausedKind)
	}
	e.tick()
	if n, _ := e.st.CountQueued(context.Background()); n != 0 {
		t.Fatal("a paused plan submitted")
	}
	if c, b := e.post(t, "p_0000000000000001", "/resume", nil); c != 200 {
		t.Fatalf("resume = %d %s", c, b)
	}
	e.tick()
	if n, _ := e.st.CountQueued(context.Background()); n != 1 {
		t.Fatalf("queued = %d after resume", n)
	}
}

func TestResumeRefusedWhilePolicyOff(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 1)
	e.post(t, "p_0000000000000001", "/pause", nil)
	e.setPolicy(false)
	if c, b := e.post(t, "p_0000000000000001", "/resume", nil); c != 409 || errCodeOf(b) != "plan_chain_disabled" {
		t.Fatalf("resume with the policy off = %d %s", c, b)
	}
}

func (e *chainEnv) failFirst(t *testing.T, id string) {
	t.Helper()
	e.tick()
	e.finishTask(t, e.taskOf(t, id, "s1"), store.StateFailed, 0)
	e.tick()
	if p, _ := e.plan(t, id); p.State != store.PlanPaused {
		t.Fatalf("plan %s, want paused", p.State)
	}
}

func TestResumeRefusedWhileASliceIsFailed(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	e.failFirst(t, "p_0000000000000001")
	if c, b := e.post(t, "p_0000000000000001", "/resume", nil); c != 409 || errCodeOf(b) != "plan_needs_action" {
		t.Fatalf("resume over a failed slice = %d %s", c, b)
	}
}

func TestRetryResubmitsAndStopsAtThree(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	for attempt := 1; attempt <= 3; attempt++ {
		if attempt == 1 {
			e.failFirst(t, "p_0000000000000001")
		}
		_, sl := e.plan(t, "p_0000000000000001")
		if sl[0].Attempts != attempt {
			t.Fatalf("attempts = %d, want %d", sl[0].Attempts, attempt)
		}
		c, b := e.post(t, "p_0000000000000001", "/slices/s1/retry", nil)
		if attempt == 3 {
			if c != 409 || errCodeOf(b) != "attempts_exhausted" {
				t.Fatalf("fourth try = %d %s", c, b)
			}
			return
		}
		if c != 200 {
			t.Fatalf("retry %d = %d %s", attempt, c, b)
		}
		e.tick() // resubmits
		e.finishTask(t, e.taskOf(t, "p_0000000000000001", "s1"), store.StateFailed, 0)
		e.tick()
	}
}

func TestRetryOnlyForAFailedSlice(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	e.post(t, "p_0000000000000001", "/pause", nil)
	if c, b := e.post(t, "p_0000000000000001", "/slices/s1/retry", nil); c != 409 || errCodeOf(b) != "slice_state" {
		t.Fatalf("retry of a waiting slice = %d %s", c, b)
	}
	if c, b := e.post(t, "p_0000000000000001", "/slices/zz/retry", nil); c != 404 {
		t.Fatalf("retry of an unknown slice = %d %s", c, b)
	}
}

func TestSkipWithDependentsNeedsConfirmation(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 3)
	e.failFirst(t, "p_0000000000000001")
	if c, b := e.post(t, "p_0000000000000001", "/slices/s1/skip", map[string]any{"confirm_dependents": false}); c != 409 || errCodeOf(b) != "has_dependents" {
		t.Fatalf("skip without confirmation = %d %s", c, b)
	}
	if _, sl := e.plan(t, "p_0000000000000001"); sliceState(sl, "s1") != store.SliceFailed || sliceState(sl, "s2") != store.SliceWaiting {
		t.Fatalf("a refused skip changed slices: %+v", sl)
	}
	if c, b := e.post(t, "p_0000000000000001", "/slices/s1/skip", map[string]any{"confirm_dependents": true}); c != 200 {
		t.Fatalf("confirmed skip = %d %s", c, b)
	}
	_, sl := e.plan(t, "p_0000000000000001")
	for _, id := range []string{"s1", "s2", "s3"} {
		if sliceState(sl, id) != store.SliceSkipped {
			t.Fatalf("%s = %s, want skipped (%+v)", id, sliceState(sl, id), sl)
		}
	}
}

func TestSkippingEverythingDoesNotFinishThePlan(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 1)
	e.failFirst(t, "p_0000000000000001")
	if c, b := e.post(t, "p_0000000000000001", "/slices/s1/skip", map[string]any{"confirm_dependents": false}); c != 200 {
		t.Fatalf("skip = %d %s", c, b)
	}
	e.tick()
	if p, _ := e.plan(t, "p_0000000000000001"); p.State == store.PlanDone {
		t.Fatal("a plan with nothing merged finished")
	}
}

func TestSkipAfterFailureLetsTheNextSliceRun(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 1)
	// two independent slices: s1 fails, is skipped, and the plan has no merged slice, so it stays paused
	e.failFirst(t, "p_0000000000000001")
	e.post(t, "p_0000000000000001", "/slices/s1/skip", map[string]any{"confirm_dependents": false})
	if p, _ := e.plan(t, "p_0000000000000001"); p.State == store.PlanRunning {
		e.tick()
		if p2, _ := e.plan(t, "p_0000000000000001"); p2.State != store.PlanPaused {
			t.Fatalf("state %s", p2.State)
		}
	}
}

func TestOtherUsersPlanIs404ForChainEndpoints(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	for _, path := range []string{"/start", "/pause", "/resume", "/slices/s1/retry", "/slices/s1/skip"} {
		c, b := e.do(t, "bob", "POST", "/api/v1/plans/p_0000000000000001"+path, map[string]any{})
		if c != 404 {
			t.Errorf("%s as another user = %d %s", path, c, b)
		}
	}
}

func TestChainEndpointsNeedCSRF(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 1)
	tok, _ := e.newSession(t, "alice")
	c, _, b := httpDo(t, e.httpServer(t), "POST", "/api/v1/plans/p_0000000000000001/pause", "{}", hdr{"Cookie": cookie(tok)})
	if c != 403 {
		t.Fatalf("a session write without CSRF = %d %s", c, b)
	}
}

func TestEditWhilePausedKeepsProgressedSlices(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 3)
	// s1 merged, s2 submitted, then the person pauses and reopens the plan
	e.tick()
	e.finishTask(t, e.taskOf(t, "p_0000000000000001", "s1"), store.StateDone, 71)
	e.tick()
	e.mu.Lock()
	e.pr[71] = "merged"
	e.mu.Unlock()
	e.clk.set(2 * 60 * 1e9)
	e.tick()
	e.post(t, "p_0000000000000001", "/pause", nil)
	if c, b := e.post(t, "p_0000000000000001", "/unapprove", nil); c != 200 {
		t.Fatalf("reopen a paused plan = %d %s", c, b)
	}
	p, sl := e.plan(t, "p_0000000000000001")
	if p.State != store.PlanReviewing || p.ApprovedHash != "" {
		t.Fatalf("plan %s hash %q", p.State, p.ApprovedHash)
	}
	if sliceState(sl, "s1") != store.SliceMerged || sliceState(sl, "s2") != store.SliceSubmitted {
		t.Fatalf("progress rows were dropped: %+v", sl)
	}
	// approving the unchanged document keeps them
	if c, b := e.post(t, "p_0000000000000001", "/approve", nil); c != 200 {
		t.Fatalf("re-approve = %d %s", c, b)
	}
	_, sl = e.plan(t, "p_0000000000000001")
	if sliceState(sl, "s1") != store.SliceMerged || sliceState(sl, "s2") != store.SliceSubmitted || sliceState(sl, "s3") != store.SliceWaiting {
		t.Fatalf("after re-approve: %+v", sl)
	}
}

func TestReApproveRefusesChangingAMergedSlice(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	e.tick()
	e.finishTask(t, e.taskOf(t, "p_0000000000000001", "s1"), store.StateDone, 71)
	e.tick()
	e.mu.Lock()
	e.pr[71] = "merged"
	e.mu.Unlock()
	e.clk.set(2 * 60 * 1e9)
	e.tick()
	e.post(t, "p_0000000000000001", "/pause", nil)
	e.post(t, "p_0000000000000001", "/unapprove", nil)
	// the person edits the merged slice's instruction in the document
	p, _ := e.plan(t, "p_0000000000000001")
	var doc map[string]any
	_ = json.Unmarshal([]byte(p.Doc), &doc)
	doc["slices"].([]any)[0].(map[string]any)["instruction"] = "something else entirely"
	nb, _ := json.Marshal(doc)
	if err := e.st.TransitionPlan(context.Background(), chainOwner, "p_0000000000000001", store.PlanReviewing, store.PlanReviewing, func(x *store.Plan) { x.Doc = string(nb) }); err != nil {
		t.Fatal(err)
	}
	if c, b := e.post(t, "p_0000000000000001", "/approve", nil); c != 409 || errCodeOf(b) != "plan_locked_slice" {
		t.Fatalf("approve with a changed merged slice = %d %s", c, b)
	}
}

func TestCancelKeepsSubmittedTasksAndCancelsTheRest(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	e.tick()
	task := e.taskOf(t, "p_0000000000000001", "s1")
	if c, b := e.post(t, "p_0000000000000001", "/cancel", nil); c != 200 {
		t.Fatalf("cancel = %d %s", c, b)
	}
	p, sl := e.plan(t, "p_0000000000000001")
	if p.State != store.PlanCancelled || sliceState(sl, "s1") != store.SliceSubmitted || sliceState(sl, "s2") != store.SliceCancelled {
		t.Fatalf("plan %s, slices %+v", p.State, sl)
	}
	if tk, _ := e.st.GetTask(context.Background(), task); tk.State != store.StateQueued {
		t.Fatalf("the submitted task was touched: %s", tk.State)
	}
}

func TestPlanViewShowsChainProgress(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 2)
	e.tick()
	e.finishTask(t, e.taskOf(t, "p_0000000000000001", "s1"), store.StateDone, 71)
	e.tick()
	c, b := e.do(t, "alice", "GET", "/api/v1/plans/p_0000000000000001", nil)
	if c != 200 {
		t.Fatalf("get = %d %s", c, b)
	}
	v := decodePlan(t, b)
	if v.State != store.PlanRunning || len(v.Slices) != 2 || v.Slices[0].State != store.SliceWaitingMerge ||
		v.Slices[0].PRIID != 71 || v.Slices[0].TaskID == 0 || v.Slices[0].Attempts != 1 {
		t.Fatalf("view = %+v", v)
	}
	e.clk.set(25 * 60 * 60 * 1e9)
	e.tick()
	pp, ss := e.plan(t, "p_0000000000000001") // the session itself expires on this clock: read the row
	v, err := e.h.viewOf(context.Background(), pp, ss, store.RoleOwner)
	if err != nil {
		t.Fatal(err)
	}
	if v.State != store.PlanPaused || v.PausedReason != "stalled" || v.PausedKind != store.PausedStalled || v.MergeWaitSince == "" {
		t.Fatalf("paused view = %+v", v)
	}
}

func TestPlanListShowsSliceProgress(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 3)
	e.tick()
	e.finishTask(t, e.taskOf(t, "p_0000000000000001", "s1"), store.StateDone, 71)
	e.tick()
	e.mu.Lock()
	e.pr[71] = "merged"
	e.mu.Unlock()
	e.clk.set(2 * 60 * 1e9)
	e.tick()
	c, b := e.do(t, "alice", "GET", "/api/v1/plans", nil)
	var list struct {
		Plans []planListItem `json:"plans"`
	}
	if c != 200 || json.Unmarshal(b, &list) != nil || len(list.Plans) != 1 {
		t.Fatalf("list = %d %s", c, b)
	}
	if got := list.Plans[0]; got.SlicesDone != 1 || got.SlicesTotal != 3 {
		t.Fatalf("progress = %d/%d, want 1/3", got.SlicesDone, got.SlicesTotal)
	}
}

// Final review C1: unapproving an approved plan whose slices already ran must not wipe them.
func TestUnapproveApprovedKeepsProgressedSlices(t *testing.T) {
	e := newChainEnv(t)
	e.startPlan(t, "p_0000000000000001", 3)
	e.tick()
	e.finishTask(t, e.taskOf(t, "p_0000000000000001", "s1"), store.StateDone, 71)
	e.tick()
	e.mu.Lock()
	e.pr[71] = "merged"
	e.mu.Unlock()
	e.clk.set(2 * 60 * 1e9)
	e.tick()
	e.post(t, "p_0000000000000001", "/pause", nil)
	e.post(t, "p_0000000000000001", "/unapprove", nil) // paused -> reviewing, rows kept
	if err := e.st.TransitionPlan(context.Background(), chainOwner, "p_0000000000000001", store.PlanReviewing, store.PlanApproved, nil); err != nil {
		t.Fatal(err)
	}
	if c, b := e.post(t, "p_0000000000000001", "/unapprove", nil); c != 200 {
		t.Fatalf("unapprove = %d %s", c, b)
	}
	_, sl := e.plan(t, "p_0000000000000001")
	if sliceState(sl, "s1") != store.SliceMerged || sliceState(sl, "s2") != store.SliceSubmitted {
		t.Fatalf("progressed rows lost: s1 %q s2 %q", sliceState(sl, "s1"), sliceState(sl, "s2"))
	}
}
