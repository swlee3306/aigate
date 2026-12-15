package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"aigate/internal/gate"
	"aigate/internal/ledger"
	"aigate/internal/orch/plan"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/reposync"
	"aigate/internal/orch/store"
)

// The plan chain executor (docs/71 5.5, docs/75 T4). It only submits tasks and reads state; it never merges.
// All state lives in SQLite (plans, plan_slices); the only thing kept in memory is when a refused submit began
// (a restart restarts that 30 minute clock).

const (
	// chainActor is the actor of the tasks the chain submits (its own per-actor queue limit).
	chainActor = "system:plan"
	// chainSuccessorHops bounds how many auto-revise successors one slice follows.
	chainSuccessorHops = 5
	// chainTaskGrace is how long a failed task with no auto-revise successor yet is still treated as running
	// (the automatic revise makes its task shortly after the failure).
	chainTaskGrace = 2 * time.Minute
	// chainRoundMax bounds the decisions one evaluation of one plan applies.
	chainRoundMax = 6
)

// chainState is the executor's injectable parts and its small memory.
type chainState struct {
	prState   func(ctx context.Context, repo string, pr int64) (string, error) // nil: the broker's pr_state
	syncRepo  func(ctx context.Context, repo string) string                    // nil: the repository sync
	successor func(id int64) (int64, bool)                                     // nil: none
	getTask   func(ctx context.Context, id int64) (store.Task, error)          // nil: the store
	grace     time.Duration                                                    // 0 means chainTaskGrace; negative means none

	mu      sync.Mutex
	blocked map[string]time.Time // plan id → when a refused submit began
}

func (h *handler) chainGetTask(ctx context.Context, id int64) (store.Task, error) {
	if h.chain.getTask != nil {
		return h.chain.getTask(ctx, id)
	}
	return h.st.GetTask(ctx, id)
}

// chainMarkBlocked starts the clock of a refused or deferred submit (a full queue, a busy repository, a server
// error); plan.Decide pauses the plan once it has run for plan.QueueBlockedMax.
func (h *handler) chainMarkBlocked(id string) {
	h.chain.mu.Lock()
	defer h.chain.mu.Unlock()
	if h.chain.blocked == nil {
		h.chain.blocked = map[string]time.Time{}
	}
	if _, ok := h.chain.blocked[id]; !ok {
		h.chain.blocked[id] = h.clock()
	}
}

func (h *handler) chainClearBlocked(id string) {
	h.chain.mu.Lock()
	delete(h.chain.blocked, id)
	h.chain.mu.Unlock()
}

// chainPRErrorPermanent: pr_state answers that will not change by asking again (the broker's fixed codes).
func chainPRErrorPermanent(err error) bool {
	return err != nil && (err.Error() == "not_github" || err.Error() == "not_found" || err.Error() == "bad_request")
}

func (h *handler) chainEnabled() bool {
	if h.policy == nil {
		return false
	}
	for _, k := range h.policy().Allowlist {
		if k == "plan_chain" {
			return true
		}
	}
	return false
}

func (h *handler) chainGrace() time.Duration {
	switch {
	case h.chain.grace < 0:
		return 0
	case h.chain.grace == 0:
		return chainTaskGrace
	}
	return h.chain.grace
}

// chainLoop evaluates the running plans every plan.EvalInterval until ctx ends.
func (d *Daemon) chainLoop(ctx context.Context) {
	every := d.chainEvery
	if every <= 0 {
		every = plan.EvalInterval
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		d.handler.chainTick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// chainTick evaluates every running plan once (each applies up to chainRoundMax decisions).
func (h *handler) chainTick(ctx context.Context) {
	plans, err := h.st.ChainPlans(ctx)
	if err != nil {
		log.Printf("orchd: plan chain: list failed")
		return
	}
	for _, p := range plans {
		if ctx.Err() != nil {
			return
		}
		h.chainPlan(ctx, p.Owner, p.ID)
	}
}

func (h *handler) chainPlan(ctx context.Context, owner, id string) {
	ctx = store.WithActor(ctx, chainActor)
	read := map[int64]string{} // pr_state answers read during this evaluation
	for i := 0; i < chainRoundMax; i++ {
		p, sl, err := h.st.GetPlan(ctx, owner, id)
		if err != nil || p.State != store.PlanRunning {
			return
		}
		facts := h.chainFacts(ctx, p, sl, read)
		a := plan.Decide(facts)
		if a.Kind == plan.NeedPRCheck {
			st, err := h.chainPRState(ctx, p.Project, a.PRIID)
			// Whatever the answer, the check time moves so a failing broker is not hammered every tick.
			_ = h.st.SetSliceState(ctx, id, a.Slice, store.SliceWaitingMerge, store.SliceWaitingMerge,
				func(x *store.PlanSlice) { x.LastPRCheckAt = h.clock() })
			if chainPRErrorPermanent(err) {
				h.chainApply(ctx, p, sl, plan.Action{Kind: plan.Pause, Slice: a.Slice, Reason: "pr_unreadable", PausedKind: store.PausedHumanWait})
				return
			}
			if err != nil {
				return
			}
			read[a.PRIID] = st
			continue
		}
		if !h.chainApply(ctx, p, sl, a) {
			return
		}
	}
}

func (h *handler) chainFacts(ctx context.Context, p store.Plan, sl []store.PlanSlice, read map[int64]string) plan.Facts {
	f := plan.Facts{Now: h.clock(), PolicyOn: h.chainEnabled(), MergeWaitSince: p.MergeWaitSince,
		Task: map[int64]plan.TaskView{}, PRState: read}
	h.chain.mu.Lock()
	f.BlockedSince = h.chain.blocked[p.ID]
	h.chain.mu.Unlock()
	for _, s := range sl {
		v := plan.SliceView{ID: s.SliceID, State: s.State, PRIID: s.PRIID, LastPRCheck: s.LastPRCheckAt}
		_ = json.Unmarshal([]byte(s.DependsOn), &v.DependsOn)
		if n, err := strconv.ParseInt(s.TaskID, 10, 64); err == nil {
			v.TaskID = n
		}
		if s.State == store.SliceSubmitted && v.TaskID > 0 {
			v.TaskID = h.chainFollow(ctx, p.ID, s.SliceID, v.TaskID)
			f.Task[v.TaskID] = h.chainTaskView(ctx, v.TaskID)
		}
		f.Slices = append(f.Slices, v)
	}
	return f
}

// chainFollow moves a slice to the auto-revise successor of its failed task (repeatedly) and returns the task now
// worth watching.
func (h *handler) chainFollow(ctx context.Context, planID, sliceID string, id int64) int64 {
	cur := id
	for hop := 0; hop < chainSuccessorHops && h.chain.successor != nil; hop++ {
		t, err := h.chainGetTask(ctx, cur)
		if err != nil || t.State != store.StateFailed {
			break
		}
		next, ok := h.chain.successor(cur)
		if !ok {
			break
		}
		cur = next
	}
	if cur != id {
		_ = h.st.SetSliceState(ctx, planID, sliceID, store.SliceSubmitted, store.SliceSubmitted,
			func(x *store.PlanSlice) { x.TaskID = strconv.FormatInt(cur, 10) })
	}
	return cur
}

// chainSettle is how long a done task may lack its PR record before the chain calls it no_pr.
const chainSettle = 2 * time.Minute

func (h *handler) chainTaskView(ctx context.Context, id int64) plan.TaskView {
	t, err := h.chainGetTask(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return plan.TaskView{}
	}
	if err != nil {
		return plan.TaskView{Unknown: true}
	}
	v := plan.TaskView{Exists: true, State: t.State, MRState: t.MRState, MRIID: t.MRIID, Since: t.UpdatedAt}
	// A done task whose PR is not recorded yet is still being finished (the PR is made after the transition).
	if t.State == store.StateDone && t.MRState == "" && h.clock().Sub(t.UpdatedAt) < chainSettle {
		v.Settling = true
	}
	// A failed task the automatic revise has not answered yet still counts as running for a short while.
	if t.State == store.StateFailed && h.chain.successor != nil && h.clock().Sub(t.UpdatedAt) < h.chainGrace() {
		v.State = store.StateVerifying
	}
	return v
}

func (h *handler) chainPRState(ctx context.Context, repo string, pr int64) (string, error) {
	if h.chain.prState != nil {
		return h.chain.prState(ctx, repo, pr)
	}
	if h.broker == nil {
		return "", errors.New("no broker")
	}
	st, oerr := h.broker.PRState(ctx, repo, pr)
	if oerr != nil {
		return "", errors.New(oerr.Code)
	}
	return st, nil
}

// chainSync brings the clone up to date before a slice is submitted and returns the sync status word.
func (h *handler) chainSync(ctx context.Context, repo string) string {
	if h.chain.syncRepo != nil {
		return h.chain.syncRepo(ctx, repo)
	}
	cctx, cancel := context.WithTimeout(ctx, repoSyncTimeout)
	defer cancel()
	real, err := h.syncRepoPath(cctx, repo)
	if err != nil {
		return reposync.StatusFailed
	}
	res := h.runSync(cctx, real)
	if !syncStatuses[res.Status] {
		return reposync.StatusFailed
	}
	return res.Status
}

// slice states a pause leaves failed (the person retries or skips) for these reasons; the others keep the slice
// where it is so a resume simply continues.
var chainFailsSlice = map[string]bool{"failed": true, "cancelled": true, "no_pr": true, "task_missing": true, "pr_closed": true, "pr_unreadable": true}

// chainApply performs one decision. It returns true when state moved and another decision should follow.
func (h *handler) chainApply(ctx context.Context, p store.Plan, sl []store.PlanSlice, a plan.Action) bool {
	switch a.Kind {
	case plan.Submit:
		return h.chainSubmit(ctx, p, sl, a.Slice)
	case plan.RecordPR:
		if err := h.st.SetSliceState(ctx, p.ID, a.Slice, store.SliceSubmitted, store.SliceWaitingMerge,
			func(x *store.PlanSlice) { x.PRIID, x.LastPRCheckAt = a.PRIID, time.Time{} }); err != nil {
			return false
		}
		h.chainResetWait(ctx, p)
		h.chainRecord(p, "waiting_merge", "", a.Slice, 0)
		return true
	case plan.MarkMerged:
		if err := h.st.SetSliceState(ctx, p.ID, a.Slice, store.SliceWaitingMerge, store.SliceMerged, nil); err != nil {
			return false
		}
		h.chainResetWait(ctx, p)
		h.planEvent(ctx, p.Owner, p.ID, "slice_merged", a.Slice)
		return true
	case plan.Pause:
		if chainFailsSlice[a.Reason] && a.Slice != "" {
			for _, from := range []string{store.SliceSubmitted, store.SliceWaitingMerge} {
				if h.st.SetSliceState(ctx, p.ID, a.Slice, from, store.SliceFailed, nil) == nil {
					break
				}
			}
		}
		if err := h.st.PausePlan(ctx, p.Owner, p.ID, a.Reason, a.PausedKind); err != nil {
			return false
		}
		h.chainClearBlocked(p.ID)
		h.planEvent(ctx, p.Owner, p.ID, "paused", a.Reason)
		h.chainRecord(p, "paused", a.Reason, a.Slice, 0)
		return false
	case plan.Finish:
		if err := h.st.FinishPlan(ctx, p.Owner, p.ID); err != nil {
			return false
		}
		h.planEvent(ctx, p.Owner, p.ID, "done", "")
		h.chainRecord(p, "done", "", "", 0)
		return false
	}
	return false
}

func (h *handler) chainResetWait(ctx context.Context, p store.Plan) {
	_ = h.st.TransitionPlan(ctx, p.Owner, p.ID, store.PlanRunning, store.PlanRunning, func(x *store.Plan) { x.MergeWaitSince = h.clock() })
}

func (h *handler) chainSubmit(ctx context.Context, p store.Plan, sl []store.PlanSlice, sliceID string) bool {
	pause := func(reason string) bool {
		if err := h.st.PausePlan(ctx, p.Owner, p.ID, reason, store.PausedFailure); err == nil {
			h.planEvent(ctx, p.Owner, p.ID, "paused", reason)
			h.chainRecord(p, "paused", reason, sliceID, 0)
		}
		return false
	}
	switch st := h.chainSync(ctx, p.Project); st {
	case reposync.StatusUpToDate, reposync.StatusUpdated:
	case reposync.StatusBusy:
		h.chainMarkBlocked(p.ID) // another task or sync holds the repository: try again next evaluation, for a while
		return false
	default:
		switch st {
		case reposync.StatusDiverged, reposync.StatusDirty, reposync.StatusAhead, reposync.StatusDetached, reposync.StatusUnsupported:
			return pause("sync_" + st)
		}
		return pause("sync_failed")
	}
	doc, err := decodeDoc(p)
	if err != nil || doc == nil {
		return pause("bad_instruction")
	}
	var merged []string
	for _, s := range sl {
		if s.State == store.SliceMerged {
			merged = append(merged, s.Title)
		}
	}
	text, err := plan.AssembleInstruction(*doc, sliceID, merged)
	if err != nil {
		return pause("bad_instruction")
	}
	task, release, err := h.admitSubmit(submitRequest{Repo: p.Project, Base: p.Branch, Prompt: text, Class: p.Class, Agent: p.Agent})
	if err != nil {
		var he *httpError
		if errors.As(err, &he) && he.code >= http.StatusBadRequest && he.code < http.StatusInternalServerError {
			return pause("submit_invalid")
		}
		h.chainMarkBlocked(p.ID)
		return false
	}
	defer release()
	id, err := h.st.SubmitSliceTask(ctx, p.ID, sliceID, task, h.queueLimit, h.queueLimitTotal)
	switch {
	case errors.Is(err, store.ErrQueueFull), errors.Is(err, store.ErrQueueFullTotal):
		h.chainMarkBlocked(p.ID)
		return false
	case err != nil: // includes another evaluation having submitted it first
		return false
	}
	h.chainClearBlocked(p.ID)
	task.ID = id
	if h.onSubmitted != nil {
		h.onSubmitted(ctx, task)
	}
	h.planEvent(ctx, p.Owner, p.ID, "slice_submitted", sliceID+" #"+strconv.FormatInt(id, 10))
	h.chainRecord(p, "submitted", "", sliceID, id)
	return true
}

// chainRecord appends the plan_chain ledger event: ids and fixed codes only (never a title or an instruction).
func (h *handler) chainRecord(p store.Plan, code, reason, slice string, task int64) {
	home, err := gate.Home(h.grants.Home)
	if err != nil {
		return
	}
	payload := map[string]any{"plan": p.ID, "code": code, "repo": filepath.Base(p.Project)}
	if reason != "" {
		payload["reason"] = reason
	}
	if slice != "" {
		payload["slice"] = slice
	}
	if task > 0 {
		payload["task"] = task
	}
	if err := ledger.Append(policy.OrchLedgerPath(home), "plan_chain", policy.OrchRepo, payload, h.clock().UTC()); err != nil {
		log.Printf("orchd: plan chain not recorded in the ledger")
	}
}
