package store

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
)

// approvedPlan creates an approved plan with two slices (s2 depends on s1).
func approvedPlan(t *testing.T, s *Store, id, project string) {
	t.Helper()
	p := newPlan(id, "u")
	p.Project, p.State = project, PlanApproved
	p.ApprovedHash = "h"
	if err := s.CreatePlan(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceSlices(context.Background(), "u", id, PlanApproved, []PlanSlice{
		{SliceID: "s1", Ord: 1, Title: "a", Instruction: "do a"},
		{SliceID: "s2", Ord: 2, Title: "b", Instruction: "do b", DependsOn: `["s1"]`},
	}); err != nil {
		t.Fatal(err)
	}
}

func sliceTask(project string) Task {
	return Task{Repo: project, Base: "main", Prompt: "p", Class: "registered", Agent: "claude"}
}

func TestStartPlanRequiresApprovedState(t *testing.T) {
	s, _ := planStore(t)
	p := newPlan("p_1", "u") // reviewing
	if err := s.CreatePlan(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := s.StartPlan(context.Background(), "u", "p_1"); !errors.Is(err, ErrPlanState) {
		t.Fatalf("StartPlan from reviewing = %v, want ErrPlanState", err)
	}
}

func TestStartPlanRefusesSecondRunningPlanOfSameProject(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	approvedPlan(t, s, "p_1", "/r/same")
	approvedPlan(t, s, "p_2", "/r/same")
	approvedPlan(t, s, "p_3", "/r/other")
	if err := s.StartPlan(ctx, "u", "p_1"); err != nil {
		t.Fatal(err)
	}
	if err := s.StartPlan(ctx, "u", "p_2"); !errors.Is(err, ErrPlanProjectBusy) {
		t.Fatalf("second start = %v, want ErrPlanProjectBusy", err)
	}
	if err := s.StartPlan(ctx, "u", "p_3"); err != nil {
		t.Fatalf("other project: %v", err)
	}
	p, _, _ := s.GetPlan(ctx, "u", "p_2")
	if p.State != PlanApproved {
		t.Fatalf("refused plan moved to %s", p.State)
	}
}

func TestStartPlanNeedsSliceRows(t *testing.T) {
	s, _ := planStore(t)
	p := newPlan("p_1", "u")
	p.State, p.ApprovedHash = PlanApproved, "h"
	if err := s.CreatePlan(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := s.StartPlan(context.Background(), "u", "p_1"); !errors.Is(err, ErrPlanState) {
		t.Fatalf("start without slices = %v", err)
	}
}

func startedPlan(t *testing.T, s *Store, id, project string) {
	t.Helper()
	approvedPlan(t, s, id, project)
	if err := s.StartPlan(context.Background(), "u", id); err != nil {
		t.Fatal(err)
	}
}

func TestSubmitSliceTaskIsOneTransaction(t *testing.T) {
	s, _ := planStore(t)
	ctx := WithActor(context.Background(), "system:plan")
	startedPlan(t, s, "p_1", "/r/p")
	// A full queue refuses; the slice stays waiting and attempts do not move.
	if _, err := s.SubmitSliceTask(ctx, "p_1", "s1", sliceTask("/r/p"), 0, 0+1); err != nil {
		t.Fatalf("first submit: %v", err) // total=1, queue empty: ok
	}
	_, sl, _ := s.GetPlan(ctx, "u", "p_1")
	if sl[0].State != SliceSubmitted || sl[0].Attempts != 1 || sl[0].TaskID == "" {
		t.Fatalf("slice after submit = %+v", sl[0])
	}
	id, _ := strconv.ParseInt(sl[0].TaskID, 10, 64)
	if tk, err := s.GetTask(ctx, id); err != nil || tk.Repo != "/r/p" {
		t.Fatalf("task row = %+v, %v", tk, err)
	}
	// queue is now full (total 1): s2 is refused and untouched.
	if err := s.SetSliceState(ctx, "p_1", "s1", SliceSubmitted, SliceMerged, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SubmitSliceTask(ctx, "p_1", "s2", sliceTask("/r/p"), 0, 1); !errors.Is(err, ErrQueueFullTotal) {
		t.Fatalf("full queue = %v, want ErrQueueFullTotal", err)
	}
	_, sl, _ = s.GetPlan(ctx, "u", "p_1")
	if sl[1].State != SliceWaiting || sl[1].Attempts != 0 || sl[1].TaskID != "" {
		t.Fatalf("refused slice changed: %+v", sl[1])
	}
	if n, _ := s.CountQueued(ctx); n != 1 {
		t.Fatalf("queued = %d, want 1", n)
	}
}

func TestSubmitSliceTaskTwiceCreatesOneTask(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	startedPlan(t, s, "p_1", "/r/p")
	if _, err := s.SubmitSliceTask(ctx, "p_1", "s1", sliceTask("/r/p"), 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SubmitSliceTask(ctx, "p_1", "s1", sliceTask("/r/p"), 0, 0); !errors.Is(err, ErrPlanState) {
		t.Fatalf("second submit = %v, want ErrPlanState", err)
	}
	if n, _ := s.CountQueued(ctx); n != 1 {
		t.Fatalf("queued = %d, want 1", n)
	}
}

func TestSubmitSliceTaskConcurrentCreatesOneTask(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	startedPlan(t, s, "p_1", "/r/p")
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.SubmitSliceTask(ctx, "p_1", "s1", sliceTask("/r/p"), 0, 0); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if n, _ := s.CountQueued(ctx); ok != 1 || n != 1 {
		t.Fatalf("successes=%d queued=%d, want 1 and 1", ok, n)
	}
}

func TestSubmitSliceTaskNeedsRunningPlan(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	approvedPlan(t, s, "p_1", "/r/p") // approved, not started
	if _, err := s.SubmitSliceTask(ctx, "p_1", "s1", sliceTask("/r/p"), 0, 0); !errors.Is(err, ErrPlanState) {
		t.Fatalf("submit for approved plan = %v", err)
	}
	if n, _ := s.CountQueued(ctx); n != 0 {
		t.Fatal("a task was created")
	}
}

func TestSetSliceStateIsConditional(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	startedPlan(t, s, "p_1", "/r/p")
	if err := s.SetSliceState(ctx, "p_1", "s1", SliceSubmitted, SliceWaitingMerge, nil); !errors.Is(err, ErrPlanState) {
		t.Fatalf("wrong from-state = %v", err)
	}
	if err := s.SetSliceState(ctx, "p_1", "s1", SliceWaiting, SliceFailed, func(x *PlanSlice) { x.Attempts = 3 }); err != nil {
		t.Fatal(err)
	}
	_, sl, _ := s.GetPlan(ctx, "u", "p_1")
	if sl[0].State != SliceFailed || sl[0].Attempts != 3 {
		t.Fatalf("slice = %+v", sl[0])
	}
}

func TestChainPlansListsOnlyRunning(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	approvedPlan(t, s, "p_1", "/r/a")
	startedPlan(t, s, "p_2", "/r/b")
	ps, err := s.ChainPlans(ctx)
	if err != nil || len(ps) != 1 || ps[0].ID != "p_2" {
		t.Fatalf("ChainPlans = %+v, %v", ps, err)
	}
}

func TestPauseResumeAndFinish(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	startedPlan(t, s, "p_1", "/r/p")
	if err := s.PausePlan(ctx, "u", "p_1", "pr_closed", PausedHumanWait); err != nil {
		t.Fatal(err)
	}
	p, _, _ := s.GetPlan(ctx, "u", "p_1")
	if p.State != PlanPaused || p.PausedReason != "pr_closed" || p.PausedKind != PausedHumanWait {
		t.Fatalf("paused plan = %+v", p)
	}
	if err := s.ResumePlan(ctx, "u", "p_1"); err != nil {
		t.Fatal(err)
	}
	p, _, _ = s.GetPlan(ctx, "u", "p_1")
	if p.State != PlanRunning || p.PausedReason != "" || p.PausedKind != "" || p.MergeWaitSince.IsZero() {
		t.Fatalf("resumed plan = %+v", p)
	}
}

func TestResumePlanRefusesWhenProjectBusy(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	startedPlan(t, s, "p_1", "/r/same")
	if err := s.PausePlan(ctx, "u", "p_1", "user", PausedUser); err != nil {
		t.Fatal(err)
	}
	startedPlan(t, s, "p_2", "/r/same") // allowed: p_1 is paused
	if err := s.ResumePlan(ctx, "u", "p_1"); !errors.Is(err, ErrPlanProjectBusy) {
		t.Fatalf("resume beside a running plan = %v, want ErrPlanProjectBusy", err)
	}
}

func TestFinishPlanNeedsOneMergedSlice(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	startedPlan(t, s, "p_1", "/r/p")
	for _, id := range []string{"s1", "s2"} {
		if err := s.SetSliceState(ctx, "p_1", id, SliceWaiting, SliceSkipped, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.FinishPlan(ctx, "u", "p_1"); !errors.Is(err, ErrPlanState) {
		t.Fatalf("finish with zero merged = %v, want ErrPlanState", err)
	}
	startedPlan(t, s, "p_2", "/r/q")
	_ = s.SetSliceState(ctx, "p_2", "s1", SliceWaiting, SliceMerged, nil)
	_ = s.SetSliceState(ctx, "p_2", "s2", SliceWaiting, SliceSkipped, nil)
	if err := s.FinishPlan(ctx, "u", "p_2"); err != nil {
		t.Fatalf("finish with one merged: %v", err)
	}
	// a plan with a live slice does not finish
	startedPlan(t, s, "p_3", "/r/r")
	_ = s.SetSliceState(ctx, "p_3", "s1", SliceWaiting, SliceMerged, nil)
	if err := s.FinishPlan(ctx, "u", "p_3"); !errors.Is(err, ErrPlanState) {
		t.Fatalf("finish with a waiting slice = %v", err)
	}
}
