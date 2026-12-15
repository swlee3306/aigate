package plan

import (
	"testing"
	"time"

	"aigate/internal/orch/store"
)

var t0 = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func sv(id, state string, deps ...string) SliceView {
	return SliceView{ID: id, State: state, DependsOn: deps}
}

func base() Facts {
	return Facts{Now: t0, PolicyOn: true, MergeWaitSince: t0, Task: map[int64]TaskView{}, PRState: map[int64]string{}}
}

func TestDecideTable(t *testing.T) {
	doneWithPR := TaskView{Exists: true, State: store.StateDone, MRState: "created", MRIID: 7}
	cases := []struct {
		name string
		f    func() Facts
		want Action
	}{
		{"first slice is submitted", func() Facts {
			f := base()
			f.Slices = []SliceView{sv("s1", "waiting"), sv("s2", "waiting", "s1")}
			return f
		}, Action{Kind: Submit, Slice: "s1"}},
		{"second waits for first to merge", func() Facts {
			f := base()
			f.Slices = []SliceView{sv("s1", "merged"), sv("s2", "waiting", "s1")}
			return f
		}, Action{Kind: Submit, Slice: "s2"}},
		{"submitted task still running", func() Facts {
			f := base()
			f.Slices = []SliceView{{ID: "s1", State: "submitted", TaskID: 5}, sv("s2", "waiting")}
			f.Task[5] = TaskView{Exists: true, State: store.StateVerifying}
			return f
		}, Action{Kind: Noop}},
		{"task done with PR records it", func() Facts {
			f := base()
			f.Slices = []SliceView{{ID: "s1", State: "submitted", TaskID: 5}}
			f.Task[5] = doneWithPR
			return f
		}, Action{Kind: RecordPR, Slice: "s1", PRIID: 7}},
		{"task done without PR pauses", func() Facts {
			f := base()
			f.Slices = []SliceView{{ID: "s1", State: "submitted", TaskID: 5}}
			f.Task[5] = TaskView{Exists: true, State: store.StateDone, MRState: "failed"}
			return f
		}, Action{Kind: Pause, Slice: "s1", Reason: "no_pr", PausedKind: store.PausedFailure}},
		{"task failed pauses", func() Facts {
			f := base()
			f.Slices = []SliceView{{ID: "s1", State: "submitted", TaskID: 5}}
			f.Task[5] = TaskView{Exists: true, State: store.StateFailed}
			return f
		}, Action{Kind: Pause, Slice: "s1", Reason: "failed", PausedKind: store.PausedFailure}},
		{"task needs approval pauses", func() Facts {
			f := base()
			f.Slices = []SliceView{{ID: "s1", State: "submitted", TaskID: 5}}
			f.Task[5] = TaskView{Exists: true, State: store.StateNeedsApproval}
			return f
		}, Action{Kind: Pause, Slice: "s1", Reason: "needs_approval", PausedKind: store.PausedFailure}},
		{"task missing pauses", func() Facts {
			f := base()
			f.Slices = []SliceView{{ID: "s1", State: "submitted", TaskID: 5}}
			return f
		}, Action{Kind: Pause, Slice: "s1", Reason: "task_missing", PausedKind: store.PausedFailure}},
		{"merge wait asks for a PR check when due", func() Facts {
			f := base()
			f.Slices = []SliceView{{ID: "s1", State: "waiting_merge", PRIID: 7, LastPRCheck: t0.Add(-2 * time.Minute)}}
			return f
		}, Action{Kind: NeedPRCheck, Slice: "s1", PRIID: 7}},
		{"merge wait does not ask again within 60s", func() Facts {
			f := base()
			f.Slices = []SliceView{{ID: "s1", State: "waiting_merge", PRIID: 7, LastPRCheck: t0.Add(-30 * time.Second)}}
			return f
		}, Action{Kind: Noop}},
		{"merged PR marks the slice", func() Facts {
			f := base()
			f.Slices = []SliceView{{ID: "s1", State: "waiting_merge", PRIID: 7}}
			f.PRState[7] = "merged"
			return f
		}, Action{Kind: MarkMerged, Slice: "s1", PRIID: 7}},
		{"closed PR pauses", func() Facts {
			f := base()
			f.Slices = []SliceView{{ID: "s1", State: "waiting_merge", PRIID: 7}}
			f.PRState[7] = "closed"
			return f
		}, Action{Kind: Pause, Slice: "s1", Reason: "pr_closed", PausedKind: store.PausedHumanWait}},
		{"open PR keeps waiting", func() Facts {
			f := base()
			f.Slices = []SliceView{{ID: "s1", State: "waiting_merge", PRIID: 7}}
			f.PRState[7] = "open"
			return f
		}, Action{Kind: Noop}},
		{"all merged finishes", func() Facts {
			f := base()
			f.Slices = []SliceView{sv("s1", "merged"), sv("s2", "merged", "s1")}
			return f
		}, Action{Kind: Finish}},
		{"merged plus skipped finishes", func() Facts {
			f := base()
			f.Slices = []SliceView{sv("s1", "merged"), sv("s2", "skipped", "s1")}
			return f
		}, Action{Kind: Finish}},
		{"dependency skipped blocks the dependent", func() Facts {
			f := base()
			f.Slices = []SliceView{sv("s1", "skipped"), sv("s2", "waiting", "s1")}
			return f
		}, Action{Kind: Pause, Reason: "blocked_dependency", PausedKind: store.PausedFailure}},
	}
	for _, c := range cases {
		if got := Decide(c.f()); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestDecideSubmitsOnlyOneSliceAtATime(t *testing.T) {
	f := base()
	f.Slices = []SliceView{{ID: "s1", State: "submitted", TaskID: 5}, sv("s2", "waiting"), sv("s3", "waiting")}
	f.Task[5] = TaskView{Exists: true, State: store.StateAgentRunning}
	if a := Decide(f); a.Kind != Noop {
		t.Fatalf("an independent slice was submitted beside a running one: %+v", a)
	}
	f.Slices = []SliceView{sv("s1", "waiting_merge"), sv("s2", "waiting")}
	f.Slices[0].PRIID = 7
	f.PRState[7] = "open"
	if a := Decide(f); a.Kind != Noop {
		t.Fatalf("a slice was submitted while the previous one waits for its merge: %+v", a)
	}
}

func TestDecideNeverFinishesWithZeroMerged(t *testing.T) {
	f := base()
	f.Slices = []SliceView{sv("s1", "skipped"), sv("s2", "skipped")}
	if a := Decide(f); a.Kind == Finish {
		t.Fatal("finished with no merged slice")
	}
}

func TestDecidePolicyOffBeatsEverything(t *testing.T) {
	f := base()
	f.PolicyOn = false
	f.Slices = []SliceView{{ID: "s1", State: "waiting_merge", PRIID: 7}}
	f.PRState[7] = "merged"
	if a := Decide(f); a.Kind != Pause || a.Reason != "policy_off" || a.PausedKind != store.PausedPolicyOff {
		t.Fatalf("policy off: %+v", a)
	}
}

func TestDecideStalledAfterMergeWaitMax(t *testing.T) {
	f := base()
	f.Slices = []SliceView{{ID: "s1", State: "waiting_merge", PRIID: 7, LastPRCheck: t0.Add(-10 * time.Second)}}
	f.PRState[7] = "open"
	f.MergeWaitSince = t0.Add(-MergeWaitMax - time.Minute)
	if a := Decide(f); a.Kind != Pause || a.Reason != "stalled" || a.PausedKind != store.PausedStalled {
		t.Fatalf("stalled: %+v", a)
	}
	f.MergeWaitSince = t0.Add(-MergeWaitMax + time.Minute)
	if a := Decide(f); a.Kind != Noop {
		t.Fatalf("not yet stalled: %+v", a)
	}
}

func TestDecideMergedWinsOverStalled(t *testing.T) {
	f := base()
	f.Slices = []SliceView{{ID: "s1", State: "waiting_merge", PRIID: 7}}
	f.PRState[7] = "merged"
	f.MergeWaitSince = t0.Add(-MergeWaitMax - time.Hour)
	if a := Decide(f); a.Kind != MarkMerged {
		t.Fatalf("a merged PR was reported stalled: %+v", a)
	}
}

func TestDecideQueueBlockedPausesAfterLimit(t *testing.T) {
	f := base()
	f.Slices = []SliceView{sv("s1", "waiting")}
	f.BlockedSince = t0.Add(-QueueBlockedMax + time.Minute)
	if a := Decide(f); a.Kind != Submit {
		t.Fatalf("within the limit: %+v", a)
	}
	f.BlockedSince = t0.Add(-QueueBlockedMax)
	if a := Decide(f); a.Kind != Pause || a.Reason != "queue_blocked" || a.PausedKind != store.PausedQueueBlocked {
		t.Fatalf("past the limit: %+v", a)
	}
}

func TestDecideFailedSliceInRunningPlanPauses(t *testing.T) {
	f := base()
	f.Slices = []SliceView{sv("s1", "failed")}
	if a := Decide(f); a.Kind != Pause || a.PausedKind != store.PausedFailure {
		t.Fatalf("failed slice: %+v", a)
	}
}

func TestDecideTransientTaskStatesWaitBeforePausing(t *testing.T) {
	for _, st := range []store.State{store.StateNeedsApproval, store.StateError} {
		f := base()
		f.Slices = []SliceView{{ID: "s1", State: "submitted", TaskID: 5}}
		f.Task[5] = TaskView{Exists: true, State: st, Since: t0.Add(-time.Minute)}
		if a := Decide(f); a.Kind != Noop {
			t.Errorf("%s one minute ago: %+v, want noop", st, a)
		}
		f.Task[5] = TaskView{Exists: true, State: st, Since: t0.Add(-TaskStuckGrace - time.Second)}
		if a := Decide(f); a.Kind != Pause || a.Reason != string(st) {
			t.Errorf("%s past the grace: %+v, want pause", st, a)
		}
	}
	// a task that failed or was cancelled is a real stop at once, however recent
	f := base()
	f.Slices = []SliceView{{ID: "s1", State: "submitted", TaskID: 5}}
	f.Task[5] = TaskView{Exists: true, State: store.StateFailed, Since: t0.Add(-time.Second)}
	if a := Decide(f); a.Kind != Pause || a.Reason != "failed" {
		t.Errorf("failed: %+v", a)
	}
}

func TestDecideUnreadableTaskIsNotMissing(t *testing.T) {
	f := base()
	f.Slices = []SliceView{{ID: "s1", State: "submitted", TaskID: 5}}
	f.Task[5] = TaskView{Unknown: true}
	if a := Decide(f); a.Kind != Noop {
		t.Fatalf("a task that could not be read: %+v, want noop", a)
	}
}
