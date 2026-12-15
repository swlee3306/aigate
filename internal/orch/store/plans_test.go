package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func planStore(t *testing.T) (*Store, *time.Time) {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "o.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	return s, &now
}

func newPlan(id, owner string) Plan {
	return Plan{ID: id, Owner: owner, Project: "/r/p", Branch: "main", Class: "registered", Agent: "claude",
		Requirement: "idea", State: PlanReviewing, AIMode: "api", Doc: `{"summary":"s"}`}
}

func TestPlansMigrationIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "o.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var v int
	if err := s.db.QueryRow(`SELECT version FROM schema_version`).Scan(&v); err != nil || v != 13 {
		t.Fatalf("schema version = %d, %v; want 13", v, err)
	}
	// A rollback that only lowers schema_version leaves the tables in place: the migration runs again.
	if _, err := s.db.Exec(`UPDATE schema_version SET version = 10`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatalf("reopen after a lowered version: %v", err)
	}
	defer s.Close()
	for _, tbl := range []string{"plans", "plan_slices", "plan_events"} {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&n); err != nil {
			t.Fatalf("%s: %v", tbl, err)
		}
	}
}

func TestPlanOwnerIsolation(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	if err := s.CreatePlan(ctx, newPlan("p1", "alice")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.GetPlan(ctx, "bob", "p1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another owner's plan: %v, want ErrNotFound", err)
	}
	if err := s.TransitionPlan(ctx, "bob", "p1", PlanReviewing, PlanCancelled, nil); !errors.Is(err, ErrPlanState) {
		t.Fatalf("another owner's transition: %v, want ErrPlanState", err)
	}
	if ps, err := s.ListPlans(ctx, "bob"); err != nil || len(ps) != 0 {
		t.Fatalf("bob's list = %v, %v; want empty", ps, err)
	}
	if ps, _ := s.ListPlans(ctx, "alice"); len(ps) != 1 {
		t.Fatalf("alice's list = %d, want 1", len(ps))
	}
}

func TestPlanTransitionIsConditional(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	if err := s.CreatePlan(ctx, newPlan("p1", "alice")); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionPlan(ctx, "alice", "p1", PlanApproved, PlanReviewing, nil); !errors.Is(err, ErrPlanState) {
		t.Fatalf("wrong from-state: %v, want ErrPlanState", err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, refused := 0, 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.TransitionPlan(ctx, "alice", "p1", PlanReviewing, PlanDrafting, func(p *Plan) { p.Round++ })
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, ErrPlanState):
				refused++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok != 1 || refused != 7 {
		t.Fatalf("ok=%d refused=%d, want exactly one winner", ok, refused)
	}
	p, _, _ := s.GetPlan(ctx, "alice", "p1")
	if p.State != PlanDrafting || p.Round != 1 {
		t.Fatalf("plan = %s round %d, want drafting round 1 (the mutation ran once)", p.State, p.Round)
	}
}

func TestPlanCap(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	for i := 0; i < MaxPlansPerOwner; i++ {
		if err := s.CreatePlan(ctx, newPlan(fmt.Sprintf("p%d", i), "alice")); err != nil {
			t.Fatalf("plan %d: %v", i, err)
		}
	}
	if err := s.CreatePlan(ctx, newPlan("extra", "alice")); !errors.Is(err, ErrPlanCap) {
		t.Fatalf("over the cap: %v, want ErrPlanCap", err)
	}
	if err := s.CreatePlan(ctx, newPlan("other", "bob")); err != nil {
		t.Fatalf("another owner is not affected: %v", err)
	}
}

func TestReplaceSlicesRequiresState(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	if err := s.CreatePlan(ctx, newPlan("p1", "alice")); err != nil {
		t.Fatal(err)
	}
	sl := []PlanSlice{
		{SliceID: "s1", Ord: 0, Title: "a", Instruction: "do a", DependsOn: "[]", State: "waiting"},
		{SliceID: "s2", Ord: 1, Title: "b", Instruction: "do b", DependsOn: `["s1"]`, Large: true, State: "waiting"},
	}
	if err := s.ReplaceSlices(ctx, "alice", "p1", PlanApproved, sl); !errors.Is(err, ErrPlanState) {
		t.Fatalf("replace in the wrong state: %v, want ErrPlanState", err)
	}
	if err := s.ReplaceSlices(ctx, "alice", "p1", PlanReviewing, sl); err != nil {
		t.Fatal(err)
	}
	_, got, err := s.GetPlan(ctx, "alice", "p1")
	if err != nil || len(got) != 2 || got[0].SliceID != "s1" || got[1].SliceID != "s2" || !got[1].Large {
		t.Fatalf("slices = %+v, %v", got, err)
	}
	// Replacing again drops the old rows.
	if err := s.ReplaceSlices(ctx, "alice", "p1", PlanReviewing, sl[:1]); err != nil {
		t.Fatal(err)
	}
	if _, got, _ := s.GetPlan(ctx, "alice", "p1"); len(got) != 1 {
		t.Fatalf("slices after a second replace = %d, want 1", len(got))
	}
}

func TestSweepStaleDrafting(t *testing.T) {
	s, now := planStore(t)
	ctx := context.Background()
	withDoc := newPlan("withdoc", "alice")
	withDoc.State = PlanDrafting
	noDoc := newPlan("nodoc", "alice")
	noDoc.State, noDoc.Doc = PlanDrafting, ""
	for _, p := range []Plan{withDoc, noDoc} {
		if err := s.CreatePlan(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	*now = now.Add(2 * time.Minute)
	recent := newPlan("recent", "alice")
	recent.State = PlanDrafting
	if err := s.CreatePlan(ctx, recent); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(4 * time.Minute) // withdoc, nodoc are 6 minutes old; recent is 4
	n, err := s.SweepStaleDrafting(ctx, 5*time.Minute)
	if err != nil || n != 2 {
		t.Fatalf("swept %d, %v; want 2", n, err)
	}
	for id, want := range map[string]string{"withdoc": PlanReviewing, "nodoc": PlanDraftFailed, "recent": PlanDrafting} {
		p, _, _ := s.GetPlan(ctx, "alice", id)
		if p.State != want {
			t.Errorf("%s = %s, want %s", id, p.State, want)
		}
	}
}

func TestPlanEventCap(t *testing.T) {
	s, now := planStore(t)
	ctx := context.Background()
	if err := s.CreatePlan(ctx, newPlan("p1", "alice")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxPlanEvents+5; i++ {
		*now = now.Add(time.Second)
		if err := s.AppendPlanEvent(ctx, PlanEvent{PlanID: "p1", Kind: "round", Actor: "alice", Detail: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	evs, err := s.PlanEvents(ctx, "alice", "p1")
	if err != nil || len(evs) != MaxPlanEvents {
		t.Fatalf("events = %d, %v; want %d", len(evs), err, MaxPlanEvents)
	}
	if evs[len(evs)-1].Detail != fmt.Sprint(MaxPlanEvents+4) {
		t.Fatalf("the newest event was dropped: last = %q", evs[len(evs)-1].Detail)
	}
	if evs[0].Detail != "5" {
		t.Fatalf("the oldest events were not the ones dropped: first = %q", evs[0].Detail)
	}
}

// Review I2: a change computed from one document must not land on another (a save from a second tab in between).
func TestTransitionPlanIfDocRefusesChangedDocument(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	p := newPlan("p1", "alice")
	p.Doc = `{"v":1}`
	if err := s.CreatePlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	// another tab saved a new document
	if err := s.TransitionPlan(ctx, "alice", "p1", PlanReviewing, PlanReviewing, func(x *Plan) { x.Doc = `{"v":2}` }); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionPlanIfDoc(ctx, "alice", "p1", PlanReviewing, PlanDrafting, `{"v":1}`, nil); !errors.Is(err, ErrPlanState) {
		t.Fatalf("stale document: %v, want ErrPlanState", err)
	}
	if err := s.TransitionPlanIfDoc(ctx, "alice", "p1", PlanReviewing, PlanDrafting, `{"v":2}`, nil); err != nil {
		t.Fatalf("current document: %v", err)
	}
}

func TestApprovePlanIsOneTransactionOnTheSeenDocument(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	p := newPlan("p1", "alice")
	p.Doc = `{"v":1}`
	if err := s.CreatePlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	rows := []PlanSlice{{PlanID: "p1", SliceID: "s1", Title: "t", Instruction: "i"}}
	// the document changed after the rows were made: nothing is written
	if err := s.ApprovePlan(ctx, "alice", "alice", "p1", `{"v":0}`, "h", rows); !errors.Is(err, ErrPlanState) {
		t.Fatalf("stale approve: %v", err)
	}
	got, sl, _ := s.GetPlan(ctx, "alice", "p1")
	if got.State != PlanReviewing || got.ApprovedHash != "" || len(sl) != 0 {
		t.Fatalf("a refused approve wrote something: %s %q %d rows", got.State, got.ApprovedHash, len(sl))
	}
	if err := s.ApprovePlan(ctx, "alice", "alice", "p1", `{"v":1}`, "h", rows); err != nil {
		t.Fatal(err)
	}
	got, sl, _ = s.GetPlan(ctx, "alice", "p1")
	if got.State != PlanApproved || got.ApprovedHash != "h" || len(sl) != 1 {
		t.Fatalf("approve: %s %q %d rows", got.State, got.ApprovedHash, len(sl))
	}
	if err := s.UnapprovePlan(ctx, "alice", "p1"); err != nil {
		t.Fatal(err)
	}
	got, sl, _ = s.GetPlan(ctx, "alice", "p1")
	if got.State != PlanReviewing || got.ApprovedHash != "" || len(sl) != 0 {
		t.Fatalf("unapprove: %s %q %d rows", got.State, got.ApprovedHash, len(sl))
	}
	if err := s.UnapprovePlan(ctx, "alice", "p1"); !errors.Is(err, ErrPlanState) {
		t.Fatalf("second unapprove: %v", err)
	}
}

func TestPausedPlanWithSliceInFlightKeepsTheProjectBusy(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	mk := func(id string) {
		if err := s.CreatePlan(ctx, newPlan(id, "alice")); err != nil {
			t.Fatal(err)
		}
		rows := []PlanSlice{{PlanID: id, SliceID: "s1", Ord: 1, Title: "t", Instruction: "i", DependsOn: "[]"}}
		if err := s.ApprovePlan(ctx, "alice", "alice", id, `{"summary":"s"}`, "h", rows); err != nil {
			t.Fatal(err)
		}
	}
	mk("pa")
	mk("pb")
	if err := s.StartPlan(ctx, "alice", "pa"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSliceState(ctx, "pa", "s1", SliceWaiting, SliceSubmitted, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.PausePlan(ctx, "alice", "pa", "user", PausedUser); err != nil {
		t.Fatal(err)
	}
	if err := s.StartPlan(ctx, "alice", "pb"); !errors.Is(err, ErrPlanProjectBusy) {
		t.Fatalf("another chain started on a repository whose paused chain has a task in flight: %v", err)
	}
	// once that slice is no longer in flight the repository is free again
	if err := s.SetSliceState(ctx, "pa", "s1", SliceSubmitted, SliceFailed, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.StartPlan(ctx, "alice", "pb"); err != nil {
		t.Fatalf("project should be free: %v", err)
	}
}

func TestAutoMergeCodeIsRecordedPerTask(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	if err := s.SetAutoMerge(ctx, 7, "cap_reached"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAutoMerge(ctx, 8, "review_warn"); err != nil {
		t.Fatal(err)
	}
	// the last answer wins (a task is decided once, but a retry of the step must not fail)
	if err := s.SetAutoMerge(ctx, 7, "merged"); err != nil {
		t.Fatal(err)
	}
	got, err := s.AutoMergeCodes(ctx, []int64{7, 8, 9})
	if err != nil || len(got) != 2 || got[7] != "merged" || got[8] != "review_warn" {
		t.Fatalf("codes = %v, %v", got, err)
	}
	if m, err := s.AutoMergeCodes(ctx, nil); err != nil || len(m) != 0 {
		t.Fatalf("no ids: %v %v", m, err)
	}
}
