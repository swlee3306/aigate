package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"aigate/internal/orch/plan"
	"aigate/internal/orch/store"
)

// docs/75 T5: the person's controls over a plan chain. Every one is a write (session + CSRF) and goes through the
// conditional store methods, so two tabs cannot both win.

var (
	errPlanChainDisabled = apiErr(http.StatusConflict, "plan_chain_disabled", "체인 실행이 꺼져 있습니다. 관리자가 정책에서 plan_chain을 허용해야 합니다")
	errPlanProjectBusy   = apiErr(http.StatusConflict, "plan_project_busy", "이 프로젝트에서 이미 다른 계획서가 실행 중입니다")
	errPlanNeedsAction   = apiErr(http.StatusConflict, "plan_needs_action", "실패한 조각이 있습니다. 먼저 재시도하거나 건너뛰세요")
	errSliceState        = apiErr(http.StatusConflict, "slice_state", "지금 상태의 조각에는 할 수 없는 동작입니다")
	errAttemptsExhausted = apiErr(http.StatusConflict, "attempts_exhausted", "조각 재시도는 최대 3번까지입니다. 건너뛰거나 계획서를 수정하세요")
	errHasDependents     = apiErr(http.StatusConflict, "has_dependents", "이 조각에 의존하는 조각이 있습니다. 함께 건너뛰려면 확인하세요")
)

// planStart is POST /api/v1/plans/{id}/start: approved -> running (the chain's first evaluation submits slice one).
func (h *handler) planStart(w http.ResponseWriter, r *http.Request) {
	p, _, actor, ok := h.loadPlanApprover(w, r)
	if !ok || !h.planWriteSlot(w, actor) {
		return
	}
	if !h.chainEnabled() {
		writeErr(w, errPlanChainDisabled)
		return
	}
	ctx := r.Context()
	switch err := h.st.StartPlan(ctx, p.Owner, p.ID); {
	case errors.Is(err, store.ErrPlanProjectBusy):
		writeErr(w, errPlanProjectBusy)
		return
	case errors.Is(err, store.ErrPlanState):
		writeErr(w, errPlanState)
		return
	case err != nil:
		writeErr(w, err)
		return
	}
	h.planEvent(ctx, actor, p.ID, "start", "approved->running")
	h.chainRecord(p, "started", "", "", 0)
	h.writeView(w, ctx, actor, p.ID)
}

// planPause is POST /api/v1/plans/{id}/pause: running -> paused(user). A task already submitted keeps going.
func (h *handler) planPause(w http.ResponseWriter, r *http.Request) {
	p, _, actor, ok := h.loadPlanApprover(w, r)
	if !ok || !h.planWriteSlot(w, actor) {
		return
	}
	ctx := r.Context()
	if err := h.st.PausePlan(ctx, p.Owner, p.ID, "user", store.PausedUser); err != nil {
		if errors.Is(err, store.ErrPlanState) {
			writeErr(w, errPlanState)
		} else {
			writeErr(w, err)
		}
		return
	}
	h.planEvent(ctx, actor, p.ID, "pause", "running->paused")
	h.chainRecord(p, "paused", "user", "", 0)
	h.writeView(w, ctx, actor, p.ID)
}

// planResume is POST /api/v1/plans/{id}/resume: paused -> running, once the policy allows and no slice waits for a
// decision (retry or skip it first).
func (h *handler) planResume(w http.ResponseWriter, r *http.Request) {
	p, sl, actor, ok := h.loadPlanApprover(w, r)
	if !ok || !h.planWriteSlot(w, actor) {
		return
	}
	if !h.chainEnabled() {
		writeErr(w, errPlanChainDisabled)
		return
	}
	if p.State != store.PlanPaused {
		writeErr(w, errPlanState)
		return
	}
	for _, s := range sl {
		if s.State == store.SliceFailed {
			writeErr(w, errPlanNeedsAction)
			return
		}
	}
	h.resumeAndWrite(w, r, p, actor, "resume")
}

func (h *handler) resumeAndWrite(w http.ResponseWriter, r *http.Request, p store.Plan, actor, kind string) {
	ctx := r.Context()
	switch err := h.st.ResumePlan(ctx, p.Owner, p.ID); {
	case errors.Is(err, store.ErrPlanProjectBusy):
		writeErr(w, errPlanProjectBusy)
		return
	case errors.Is(err, store.ErrPlanState):
		writeErr(w, errPlanState)
		return
	case err != nil:
		writeErr(w, err)
		return
	}
	h.chain.mu.Lock()
	delete(h.chain.blocked, p.ID)
	h.chain.mu.Unlock()
	h.planEvent(ctx, actor, p.ID, kind, "paused->running")
	h.chainRecord(p, "resumed", "", "", 0)
	h.writeView(w, ctx, actor, p.ID)
}

// sliceOf finds one slice row of the loaded plan.
func sliceOf(sl []store.PlanSlice, id string) (store.PlanSlice, bool) {
	for _, s := range sl {
		if s.SliceID == id {
			return s, true
		}
	}
	return store.PlanSlice{}, false
}

// planSliceRetry is POST /api/v1/plans/{id}/slices/{sid}/retry: a failed slice goes back to waiting (its task is
// made again, new attempt); the plan resumes when no other slice is failed.
func (h *handler) planSliceRetry(w http.ResponseWriter, r *http.Request) {
	p, sl, actor, ok := h.loadPlanApprover(w, r)
	if !ok || !h.planWriteSlot(w, actor) {
		return
	}
	s, found := sliceOf(sl, r.PathValue("sid"))
	switch {
	case !found:
		writeErr(w, errSliceNotFound)
		return
	case p.State != store.PlanPaused || s.State != store.SliceFailed:
		writeErr(w, errSliceState)
		return
	case s.Attempts >= plan.SliceAttemptsMax:
		writeErr(w, errAttemptsExhausted)
		return
	}
	ctx := r.Context()
	if err := h.st.SetSliceState(ctx, p.ID, s.SliceID, store.SliceFailed, store.SliceWaiting, nil); err != nil {
		writeErr(w, errSliceState)
		return
	}
	h.planEvent(ctx, actor, p.ID, "slice_retry", s.SliceID)
	h.afterSliceDecision(w, r, p, sl, actor, "resume")
}

type planSkipRequest struct {
	ConfirmDependents bool `json:"confirm_dependents"`
}

// planSliceSkip is POST /api/v1/plans/{id}/slices/{sid}/skip: a failed or waiting slice is left out. Slices that
// depend on it (directly or not) cannot run, so they are skipped with it, only when the person confirms.
func (h *handler) planSliceSkip(w http.ResponseWriter, r *http.Request) {
	p, sl, actor, ok := h.loadPlanApprover(w, r)
	if !ok || !h.planWriteSlot(w, actor) {
		return
	}
	var req planSkipRequest
	if err := decodeRefineBody(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	s, found := sliceOf(sl, r.PathValue("sid"))
	switch {
	case !found:
		writeErr(w, errSliceNotFound)
		return
	case (p.State != store.PlanPaused && p.State != store.PlanRunning) || (s.State != store.SliceFailed && s.State != store.SliceWaiting):
		writeErr(w, errSliceState)
		return
	}
	dependents := dependentsOf(sl, s.SliceID)
	if len(dependents) > 0 && !req.ConfirmDependents {
		writeErr(w, errHasDependents)
		return
	}
	ctx := r.Context()
	for _, id := range append([]string{s.SliceID}, dependents...) {
		cur, _ := sliceOf(sl, id)
		if err := h.st.SetSliceState(ctx, p.ID, id, cur.State, store.SliceSkipped, nil); err != nil {
			writeErr(w, errSliceState)
			return
		}
	}
	h.planEvent(ctx, actor, p.ID, "slice_skip", s.SliceID)
	h.afterSliceDecision(w, r, p, sl, actor, "resume")
}

// dependentsOf lists the not-yet-run slices that depend, directly or not, on id.
func dependentsOf(sl []store.PlanSlice, id string) []string {
	gone := map[string]bool{id: true}
	var out []string
	for changed := true; changed; {
		changed = false
		for _, s := range sl {
			if gone[s.SliceID] || (s.State != store.SliceWaiting && s.State != store.SliceFailed) {
				continue
			}
			var deps []string
			_ = json.Unmarshal([]byte(s.DependsOn), &deps)
			for _, d := range deps {
				if gone[d] {
					gone[s.SliceID] = true
					out = append(out, s.SliceID)
					changed = true
					break
				}
			}
		}
	}
	return out
}

// afterSliceDecision resumes a paused plan when no slice is failed any more; otherwise it just shows the plan.
func (h *handler) afterSliceDecision(w http.ResponseWriter, r *http.Request, p store.Plan, _ []store.PlanSlice, actor, kind string) {
	ctx := r.Context()
	if p.State == store.PlanPaused && h.chainEnabled() {
		if _, sl, err := h.st.GetPlan(ctx, p.Owner, p.ID); err == nil {
			failed := false
			for _, s := range sl {
				failed = failed || s.State == store.SliceFailed
			}
			if !failed {
				h.resumeAndWrite(w, r, p, actor, kind)
				return
			}
		}
	}
	h.writeView(w, ctx, actor, p.ID)
}

// cancelIdleSlices marks the slices that never started (or are waiting for a decision) cancelled. Submitted
// tasks and waiting pull requests are left alone: the chain never cancels work, it only stops asking for more.
func (h *handler) cancelIdleSlices(ctx context.Context, planID string) {
	// The cancelled plan is the owner's, but the slice rows are read through the first listing of its owner.
	rows, err := h.st.IdleSlices(ctx, planID)
	if err != nil {
		return
	}
	for _, r := range rows {
		_ = h.st.SetSliceState(ctx, planID, r.SliceID, r.State, store.SliceCancelled, nil)
	}
}

// keepProgressedSlices makes the slice rows of a re-approval: a row that already ran (submitted, waiting for its
// merge, merged) is kept exactly, and the new document must still hold that slice with the same instruction;
// everything else takes the new rows. ok is false when a progressed slice was changed or dropped.
func keepProgressedSlices(old, fresh []store.PlanSlice) ([]store.PlanSlice, bool) {
	progressed := map[string]store.PlanSlice{}
	for _, s := range old {
		switch s.State {
		case store.SliceSubmitted, store.SliceWaitingMerge, store.SliceMerged:
			progressed[s.SliceID] = s
		}
	}
	if len(progressed) == 0 {
		return fresh, true
	}
	out := make([]store.PlanSlice, 0, len(fresh))
	seen := 0
	for _, f := range fresh {
		if o, ok := progressed[f.SliceID]; ok {
			if o.InstructionHash != f.InstructionHash || o.Title != f.Title || !sameDeps(o.DependsOn, f.DependsOn) {
				return nil, false
			}
			o.Ord = f.Ord
			out = append(out, o)
			seen++
			continue
		}
		out = append(out, f)
	}
	return out, seen == len(progressed)
}

// sameDeps compares two JSON dependency lists as sets (null, [] and a missing list are the same: none).
func sameDeps(a, b string) bool {
	var x, y []string
	_ = json.Unmarshal([]byte(a), &x)
	_ = json.Unmarshal([]byte(b), &y)
	if len(x) != len(y) {
		return false
	}
	seen := map[string]bool{}
	for _, d := range x {
		seen[d] = true
	}
	for _, d := range y {
		if !seen[d] {
			return false
		}
	}
	return true
}
