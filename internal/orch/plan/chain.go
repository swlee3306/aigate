package plan

import (
	"time"

	"aigate/internal/orch/store"
)

// The chain executor's pure decision (docs/71 5.5, docs/75 T3): given what is true now, say the ONE next action.
// No I/O and no clock but Facts.Now, so the whole table is testable.

const (
	// EvalInterval is how often the executor looks at running plans.
	EvalInterval = 20 * time.Second
	// PRCheckInterval is the least time between two pr_state reads of one slice.
	PRCheckInterval = 60 * time.Second
	// MergeWaitMax is how long a slice may wait for its merge before the plan pauses as stalled.
	MergeWaitMax = 24 * time.Hour
	// QueueBlockedMax is how long a refused (full queue) submit is retried before the plan pauses.
	QueueBlockedMax = 30 * time.Minute
	// TaskStuckGrace is how long a task may sit in needs_approval or error before the plan pauses on it; both can
	// clear by themselves (a person approves, the error was transient), a failed or cancelled task cannot.
	TaskStuckGrace = 10 * time.Minute
	// SliceAttemptsMax is the submits one slice gets (the first and two retries).
	SliceAttemptsMax = 3
)

// ActionKind is what the executor must do next.
type ActionKind string

const (
	Noop        ActionKind = "noop"
	Submit      ActionKind = "submit"        // create the slice's task
	RecordPR    ActionKind = "record_pr"     // the task made PR PRIID: store it, wait for its merge
	NeedPRCheck ActionKind = "need_pr_check" // read the PR's state (broker pr_state), then decide again
	MarkMerged  ActionKind = "mark_merged"
	Pause       ActionKind = "pause"
	Finish      ActionKind = "finish"
)

// SliceView is a slice as the decision sees it.
type SliceView struct {
	ID, State   string
	TaskID      int64
	PRIID       int64
	DependsOn   []string
	LastPRCheck time.Time
}

// TaskView is the current state of a slice's task (after following any auto-revise successor).
type TaskView struct {
	Exists bool
	// Unknown: the task could not be read just now (a transient store error), which says nothing about it.
	Unknown bool
	// Since is when the task last changed state (zero when unknown).
	Since   time.Time
	State   store.State
	MRState string
	MRIID   int64
	// Settling: the task became done a moment ago and its PR is not recorded yet (the PR is made after the
	// transition); wait instead of calling it no_pr.
	Settling bool
}

// Facts is everything Decide reads.
type Facts struct {
	Now            time.Time
	PolicyOn       bool
	MergeWaitSince time.Time
	Slices         []SliceView        // in plan order
	Task           map[int64]TaskView // task number → view
	PRState        map[int64]string   // PR number → open|merged|closed, present only when just read
	BlockedSince   time.Time          // when a refused submit started (zero when none)
}

// Action is the one thing to do. Slice/PRIID name its target; Reason/PausedKind fill a Pause.
type Action struct {
	Kind       ActionKind
	Slice      string
	PRIID      int64
	Reason     string
	PausedKind string
}

func pause(slice, reason, kind string) Action {
	return Action{Kind: Pause, Slice: slice, Reason: reason, PausedKind: kind}
}

// Decide returns the next action for one running plan.
func Decide(f Facts) Action {
	if !f.PolicyOn {
		return pause("", "policy_off", store.PausedPolicyOff)
	}
	for _, s := range f.Slices {
		switch s.State {
		case store.SliceFailed:
			return pause(s.ID, "failed", store.PausedFailure)
		case store.SliceSubmitted:
			return decideSubmitted(f, s)
		case store.SliceWaitingMerge:
			return decideWaitingMerge(f, s)
		}
	}
	return decideNext(f)
}

func decideSubmitted(f Facts, s SliceView) Action {
	t, ok := f.Task[s.TaskID]
	if ok && t.Unknown {
		return Action{Kind: Noop}
	}
	if !ok || !t.Exists {
		return pause(s.ID, "task_missing", store.PausedFailure)
	}
	switch t.State {
	case store.StateDone:
		if t.MRState == store.MRCreated && t.MRIID > 0 {
			return Action{Kind: RecordPR, Slice: s.ID, PRIID: t.MRIID}
		}
		if t.Settling && t.MRState == "" {
			return Action{Kind: Noop}
		}
		return pause(s.ID, "no_pr", store.PausedFailure)
	case store.StateNeedsApproval, store.StateError:
		if !t.Since.IsZero() && f.Now.Sub(t.Since) < TaskStuckGrace {
			return Action{Kind: Noop}
		}
		return pause(s.ID, string(t.State), store.PausedFailure)
	case store.StateFailed, store.StateCancelled:
		return pause(s.ID, string(t.State), store.PausedFailure)
	}
	return Action{Kind: Noop}
}

func decideWaitingMerge(f Facts, s SliceView) Action {
	if st, ok := f.PRState[s.PRIID]; ok {
		switch st {
		case "merged":
			return Action{Kind: MarkMerged, Slice: s.ID, PRIID: s.PRIID}
		case "closed":
			return pause(s.ID, "pr_closed", store.PausedHumanWait)
		}
	} else if f.Now.Sub(s.LastPRCheck) >= PRCheckInterval {
		return Action{Kind: NeedPRCheck, Slice: s.ID, PRIID: s.PRIID}
	}
	if !f.MergeWaitSince.IsZero() && f.Now.Sub(f.MergeWaitSince) > MergeWaitMax {
		return pause(s.ID, "stalled", store.PausedStalled)
	}
	return Action{Kind: Noop}
}

// decideNext runs when no slice is in flight: submit the first waiting slice whose dependencies are all merged,
// finish when nothing is left, or pause when what is left can never run.
func decideNext(f Facts) Action {
	merged := map[string]bool{}
	waiting := 0
	nMerged := 0
	for _, s := range f.Slices {
		if s.State == store.SliceMerged {
			merged[s.ID] = true
			nMerged++
		}
		if s.State == store.SliceWaiting {
			waiting++
		}
	}
	for _, s := range f.Slices {
		if s.State != store.SliceWaiting {
			continue
		}
		ready := true
		for _, d := range s.DependsOn {
			if !merged[d] {
				ready = false
				break
			}
		}
		if !ready {
			continue
		}
		if !f.BlockedSince.IsZero() && f.Now.Sub(f.BlockedSince) >= QueueBlockedMax {
			return pause(s.ID, "queue_blocked", store.PausedQueueBlocked)
		}
		return Action{Kind: Submit, Slice: s.ID}
	}
	switch {
	case waiting > 0:
		return pause("", "blocked_dependency", store.PausedFailure)
	case nMerged == 0:
		return pause("", "nothing_merged", store.PausedFailure)
	}
	return Action{Kind: Finish}
}
