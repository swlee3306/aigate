package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"
)

// Plan storage (schema v11, docs/71 and docs/72). Every read and write names the
// owner; a plan of another owner is ErrNotFound (or ErrPlanState for a
// transition), indistinguishable from a missing one. State changes are
// conditional updates (WHERE state = from), so two requests racing for the same
// transition have exactly one winner: that is what keeps a second browser tab
// from starting a second paid AI round.

// Plan states (docs/71 section 5.1). The transition table lives in
// internal/orch/plan; the store only enforces "from must match".
const (
	PlanDrafting    = "drafting"
	PlanReviewing   = "reviewing"
	PlanApproved    = "approved"
	PlanRunning     = "running"
	PlanPaused      = "paused"
	PlanDone        = "done"
	PlanCancelled   = "cancelled"
	PlanDraftFailed = "draft_failed"
)

const (
	// MaxPlansPerOwner caps the plans one owner keeps that are not finished.
	MaxPlansPerOwner = 30
	// MaxPlanEvents caps the events kept per plan (the oldest are dropped).
	MaxPlanEvents = 200
)

var (
	// ErrPlanState means the plan is not in the state the change needs (or is not the caller's).
	ErrPlanState = errors.New("store: plan is not in the expected state")
	// ErrPlanCap means the owner already has MaxPlansPerOwner unfinished plans.
	ErrPlanCap = errors.New("store: too many plans")
	// ErrPlanProjectBusy means another plan of the same project is running (docs/71 5.5: one chain per repository).
	ErrPlanProjectBusy = errors.New("store: another plan of this project is running")
)

// Why a plan is paused (Plan.PausedKind), and the states of a slice.
const (
	PausedFailure      = "failure"
	PausedHumanWait    = "human_wait"
	PausedCapWait      = "cap_wait"
	PausedStalled      = "stalled"
	PausedPolicyOff    = "policy_off"
	PausedQueueBlocked = "queue_blocked"
	PausedUser         = "user"

	SliceWaiting      = "waiting"
	SliceSubmitted    = "submitted"
	SliceWaitingMerge = "waiting_merge"
	SliceMerged       = "merged"
	SliceSkipped      = "skipped"
	SliceFailed       = "failed"
	SliceCancelled    = "cancelled"
)

// Plan is one plan row. Doc is the plan document JSON (internal/plandoc), never
// code or prompts.
type Plan struct {
	ID, Owner, Project, Branch, Class, Agent, Requirement string
	State, AIMode, PausedReason, PausedKind               string
	Round                                                 int
	Doc                                                   string
	ApprovedHash, ApprovedBy                              string
	MergeWaitSince, CreatedAt, UpdatedAt                  time.Time
}

// PlanSlice is one slice row (P1 only ever stores State "waiting").
type PlanSlice struct {
	PlanID, SliceID    string
	Ord                int
	Title, Instruction string
	InstructionHash    string
	DependsOn          string // JSON array of slice ids
	EstFiles, EstLines int
	Large, UserEdited  bool
	State, TaskID      string
	PRIID              int64
	Attempts           int
	LastPRCheckAt      time.Time
}

// PlanEvent is one plan event row: kind, actor and a short detail, never content.
type PlanEvent struct {
	PlanID string
	At     time.Time
	Kind   string
	Actor  string
	Detail string
}

const planCols = `id, owner, project, branch, class, agent, requirement, state, ai_mode, round, doc,
	approved_hash, approved_by, paused_reason, paused_kind, merge_wait_since, created_at, updated_at`

func scanPlan(r scanner) (Plan, error) {
	var p Plan
	var mws, cr, up int64
	err := r.Scan(&p.ID, &p.Owner, &p.Project, &p.Branch, &p.Class, &p.Agent, &p.Requirement, &p.State, &p.AIMode,
		&p.Round, &p.Doc, &p.ApprovedHash, &p.ApprovedBy, &p.PausedReason, &p.PausedKind, &mws, &cr, &up)
	if err != nil {
		return p, err
	}
	if mws != 0 {
		p.MergeWaitSince = ts(mws)
	}
	p.CreatedAt, p.UpdatedAt = ts(cr), ts(up)
	return p, nil
}

func nanosOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UTC().UnixNano()
}

// CreatePlan inserts p (ID, Owner and the descriptive fields set by the caller;
// times are the store's now) unless the owner already has MaxPlansPerOwner
// unfinished plans.
func (s *Store) CreatePlan(ctx context.Context, p Plan) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM plans WHERE owner = ? AND state NOT IN (?,?,?)`,
		p.Owner, PlanDone, PlanCancelled, PlanDraftFailed).Scan(&n); err != nil {
		return err
	}
	if n >= MaxPlansPerOwner {
		return ErrPlanCap
	}
	t := s.nowNanos()
	if _, err := tx.ExecContext(ctx, `INSERT INTO plans(`+planCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.ID, p.Owner, p.Project, p.Branch, p.Class, p.Agent, p.Requirement, p.State, p.AIMode, p.Round, p.Doc,
		p.ApprovedHash, p.ApprovedBy, p.PausedReason, p.PausedKind, nanosOrZero(p.MergeWaitSince), t, t); err != nil {
		return err
	}
	return tx.Commit()
}

// GetPlan returns the owner's plan with its slices (by order), or ErrNotFound.
func (s *Store) GetPlan(ctx context.Context, owner, id string) (Plan, []PlanSlice, error) {
	p, err := scanPlan(s.db.QueryRowContext(ctx, `SELECT `+planCols+` FROM plans WHERE id = ? AND owner = ?`, id, owner))
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil, ErrNotFound
	}
	if err != nil {
		return p, nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT plan_id, slice_id, ord, title, instruction, instruction_hash, depends_on,
		est_files, est_lines, large, user_edited, state, task_id, pr_iid, attempts, last_pr_check_at
		FROM plan_slices WHERE plan_id = ? ORDER BY ord, slice_id`, id)
	if err != nil {
		return p, nil, err
	}
	defer rows.Close()
	var out []PlanSlice
	for rows.Next() {
		var sl PlanSlice
		var large, edited int
		var chk int64
		if err := rows.Scan(&sl.PlanID, &sl.SliceID, &sl.Ord, &sl.Title, &sl.Instruction, &sl.InstructionHash, &sl.DependsOn,
			&sl.EstFiles, &sl.EstLines, &large, &edited, &sl.State, &sl.TaskID, &sl.PRIID, &sl.Attempts, &chk); err != nil {
			return p, nil, err
		}
		sl.Large, sl.UserEdited = large != 0, edited != 0
		if chk != 0 {
			sl.LastPRCheckAt = ts(chk)
		}
		out = append(out, sl)
	}
	return p, out, rows.Err()
}

// ListPlans returns the owner's plans, newest change first.
func (s *Store) ListPlans(ctx context.Context, owner string) ([]Plan, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+planCols+` FROM plans WHERE owner = ? ORDER BY updated_at DESC, id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Plan
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// TransitionPlan moves the owner's plan from state `from` to `to` in one
// conditional update. mut (may be nil) edits the plan fields (doc, round, ...)
// in the same update; it runs only when the plan really is in `from`. A plan
// that is missing, not the owner's, or in another state is ErrPlanState.
func (s *Store) TransitionPlan(ctx context.Context, owner, id, from, to string, mut func(*Plan)) error {
	return s.transitionPlan(ctx, owner, id, from, to, nil, mut)
}

// TransitionPlanIfDoc is TransitionPlan that also requires the stored document to be exactly expectDoc: the caller
// computed its change from that document, and a save from another tab in between must not be overwritten (or
// approved unseen). A different document is ErrPlanState.
func (s *Store) TransitionPlanIfDoc(ctx context.Context, owner, id, from, to, expectDoc string, mut func(*Plan)) error {
	return s.transitionPlan(ctx, owner, id, from, to, &expectDoc, mut)
}

func (s *Store) transitionPlan(ctx context.Context, owner, id, from, to string, expectDoc *string, mut func(*Plan)) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	p, err := scanPlan(tx.QueryRowContext(ctx, `SELECT `+planCols+` FROM plans WHERE id = ? AND owner = ? AND state = ?`, id, owner, from))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrPlanState
	}
	if err != nil {
		return err
	}
	if expectDoc != nil && p.Doc != *expectDoc {
		return ErrPlanState
	}
	p.State = to
	if mut != nil {
		mut(&p)
		p.State = to // a mutation never moves the state itself
	}
	res, err := tx.ExecContext(ctx, `UPDATE plans SET state = ?, round = ?, doc = ?, approved_hash = ?, approved_by = ?,
		paused_reason = ?, paused_kind = ?, merge_wait_since = ?, updated_at = ?
		WHERE id = ? AND owner = ? AND state = ?`,
		p.State, p.Round, p.Doc, p.ApprovedHash, p.ApprovedBy, p.PausedReason, p.PausedKind, nanosOrZero(p.MergeWaitSince), s.nowNanos(),
		id, owner, from)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrPlanState
	}
	return tx.Commit()
}

// ApprovePlan approves the owner's plan on behalf of `by` (the owner, or an approver it is shared with) in ONE transaction: it must be reviewing with exactly the document
// expectDoc (the one the slice rows and the hash were made from); the slice rows are replaced and the state and
// hash are set together. Another document or state is ErrPlanState and nothing is written.
func (s *Store) ApprovePlan(ctx context.Context, owner, by, id, expectDoc, hash string, sl []PlanSlice) error {
	if err := s.transitionPlanWithSlices(ctx, owner, id, PlanReviewing, PlanApproved, &expectDoc, sl, func(p *Plan) {
		p.ApprovedHash, p.ApprovedBy = hash, by
	}); err != nil {
		return err
	}
	return nil
}

// UnapprovePlan returns an approved plan to reviewing and drops the hash and slice rows in ONE transaction.
func (s *Store) UnapprovePlan(ctx context.Context, owner, id string) error {
	return s.transitionPlanWithSlices(ctx, owner, id, PlanApproved, PlanReviewing, nil, nil, func(p *Plan) {
		p.ApprovedHash, p.ApprovedBy = "", ""
	})
}

func (s *Store) transitionPlanWithSlices(ctx context.Context, owner, id, from, to string, expectDoc *string, sl []PlanSlice, mut func(*Plan)) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	p, err := scanPlan(tx.QueryRowContext(ctx, `SELECT `+planCols+` FROM plans WHERE id = ? AND owner = ? AND state = ?`, id, owner, from))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrPlanState
	}
	if err != nil {
		return err
	}
	if expectDoc != nil && p.Doc != *expectDoc {
		return ErrPlanState
	}
	mut(&p)
	if _, err := tx.ExecContext(ctx, `DELETE FROM plan_slices WHERE plan_id = ?`, id); err != nil {
		return err
	}
	if err := insertSlices(ctx, tx, id, sl); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE plans SET state = ?, approved_hash = ?, approved_by = ?, updated_at = ?
		WHERE id = ? AND owner = ? AND state = ?`, to, p.ApprovedHash, p.ApprovedBy, s.nowNanos(), id, owner, from)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrPlanState
	}
	return tx.Commit()
}

// ReplaceSlices replaces all slice rows of the owner's plan, only while the plan
// is in expectState. A missing or foreign plan is ErrNotFound.
func (s *Store) ReplaceSlices(ctx context.Context, owner, id, expectState string, sl []PlanSlice) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var st string
	if err := tx.QueryRowContext(ctx, `SELECT state FROM plans WHERE id = ? AND owner = ?`, id, owner).Scan(&st); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if st != expectState {
		return ErrPlanState
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM plan_slices WHERE plan_id = ?`, id); err != nil {
		return err
	}
	if err := insertSlices(ctx, tx, id, sl); err != nil {
		return err
	}
	return tx.Commit()
}

func insertSlices(ctx context.Context, tx *sql.Tx, id string, sl []PlanSlice) error {
	for _, x := range sl {
		state := x.State
		if state == "" {
			state = "waiting"
		}
		dep := x.DependsOn
		if dep == "" {
			dep = "[]"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO plan_slices(plan_id, slice_id, ord, title, instruction, instruction_hash, depends_on,
			est_files, est_lines, large, user_edited, state, task_id, pr_iid, attempts, last_pr_check_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, x.SliceID, x.Ord, x.Title, x.Instruction, x.InstructionHash, dep, x.EstFiles, x.EstLines,
			b2i(x.Large), b2i(x.UserEdited), state, x.TaskID, x.PRIID, x.Attempts, nanosOrZero(x.LastPRCheckAt)); err != nil {
			return err
		}
	}
	return nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// SweepStaleDrafting settles plans stuck in drafting (orchd died during an AI
// call) that have not changed for olderThan: a plan with a document goes back to
// reviewing, one without becomes draft_failed. It returns how many it changed.
func (s *Store) SweepStaleDrafting(ctx context.Context, olderThan time.Duration) (int, error) {
	now := s.nowNanos()
	cutoff := now - olderThan.Nanoseconds()
	res, err := s.db.ExecContext(ctx, `UPDATE plans SET state = CASE WHEN doc <> '' THEN ? ELSE ? END, updated_at = ?
		WHERE state = ? AND updated_at < ?`, PlanReviewing, PlanDraftFailed, now, PlanDrafting, cutoff)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// AppendPlanEvent adds an event and drops the oldest beyond MaxPlanEvents.
func (s *Store) AppendPlanEvent(ctx context.Context, e PlanEvent) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO plan_events(plan_id, at, kind, actor, detail) VALUES (?,?,?,?,?)`,
		e.PlanID, s.nowNanos(), e.Kind, e.Actor, e.Detail); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM plan_events WHERE plan_id = ? AND rowid NOT IN
		(SELECT rowid FROM plan_events WHERE plan_id = ? ORDER BY at DESC, rowid DESC LIMIT ?)`, e.PlanID, e.PlanID, MaxPlanEvents); err != nil {
		return err
	}
	return tx.Commit()
}

// PlanEvents returns the owner's plan events, oldest first; a foreign or missing plan is ErrNotFound.
func (s *Store) PlanEvents(ctx context.Context, owner, id string) ([]PlanEvent, error) {
	var one int
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM plans WHERE id = ? AND owner = ?`, id, owner).Scan(&one); errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT plan_id, at, kind, actor, detail FROM plan_events WHERE plan_id = ? ORDER BY at, rowid`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlanEvent
	for rows.Next() {
		var e PlanEvent
		var at int64
		if err := rows.Scan(&e.PlanID, &at, &e.Kind, &e.Actor, &e.Detail); err != nil {
			return nil, err
		}
		e.At = ts(at)
		out = append(out, e)
	}
	return out, rows.Err()
}

// StartPlan moves an approved plan (with its slice rows) to running in ONE transaction. A second running plan of the
// same project is ErrPlanProjectBusy; any other state mismatch is ErrPlanState.
func (s *Store) StartPlan(ctx context.Context, owner, id string) error {
	return s.toRunning(ctx, owner, id, PlanApproved, true)
}

// ResumePlan moves a paused plan back to running (same one-running-plan-per-project rule) and restarts its
// merge-wait clock.
func (s *Store) ResumePlan(ctx context.Context, owner, id string) error {
	return s.toRunning(ctx, owner, id, PlanPaused, false)
}

func (s *Store) toRunning(ctx context.Context, owner, id, from string, needSlices bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	p, err := scanPlan(tx.QueryRowContext(ctx, `SELECT `+planCols+` FROM plans WHERE id = ? AND owner = ? AND state = ?`, id, owner, from))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrPlanState
	}
	if err != nil {
		return err
	}
	if needSlices {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM plan_slices WHERE plan_id = ?`, id).Scan(&n); err != nil {
			return err
		}
		if n == 0 || p.ApprovedHash == "" {
			return ErrPlanState
		}
	}
	var busy int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM plans WHERE project = ? AND id <> ? AND (state = ? OR
		(state = ? AND EXISTS (SELECT 1 FROM plan_slices WHERE plan_id = plans.id AND state IN (?, ?))))`,
		p.Project, id, PlanRunning, PlanPaused, SliceSubmitted, SliceWaitingMerge).Scan(&busy); err != nil {
		return err
	}
	if busy > 0 {
		return ErrPlanProjectBusy
	}
	n := s.nowNanos()
	res, err := tx.ExecContext(ctx, `UPDATE plans SET state = ?, paused_reason = '', paused_kind = '', merge_wait_since = ?, updated_at = ?
		WHERE id = ? AND owner = ? AND state = ?`, PlanRunning, n, n, id, owner, from)
	if err != nil {
		return err
	}
	if c, _ := res.RowsAffected(); c != 1 {
		return ErrPlanState
	}
	return tx.Commit()
}

// PausePlan moves a running plan to paused with a fixed reason code and kind.
func (s *Store) PausePlan(ctx context.Context, owner, id, reason, kind string) error {
	return s.TransitionPlan(ctx, owner, id, PlanRunning, PlanPaused, func(p *Plan) {
		p.PausedReason, p.PausedKind = reason, kind
	})
}

// FinishPlan moves a running plan to done, only when no slice is still live and at least one was merged.
func (s *Store) FinishPlan(ctx context.Context, owner, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var live, merged int
	if err := tx.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN state NOT IN (?, ?, ?) THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN state = ? THEN 1 ELSE 0 END), 0)
		FROM plan_slices WHERE plan_id = ?`, SliceMerged, SliceSkipped, SliceCancelled, SliceMerged, id).Scan(&live, &merged); err != nil {
		return err
	}
	if live > 0 || merged == 0 {
		return ErrPlanState
	}
	res, err := tx.ExecContext(ctx, `UPDATE plans SET state = ?, updated_at = ? WHERE id = ? AND owner = ? AND state = ?`,
		PlanDone, s.nowNanos(), id, owner, PlanRunning)
	if err != nil {
		return err
	}
	if c, _ := res.RowsAffected(); c != 1 {
		return ErrPlanState
	}
	return tx.Commit()
}

// ChainPlans returns every running plan of every owner (the executor's work list).
func (s *Store) ChainPlans(ctx context.Context) ([]Plan, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+planCols+` FROM plans WHERE state = ? ORDER BY updated_at`, PlanRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Plan
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetSliceState changes one slice from state from to state to (conditional: a slice in another state is
// ErrPlanState). mut may adjust TaskID, PRIID, Attempts and LastPRCheckAt.
func (s *Store) SetSliceState(ctx context.Context, planID, sliceID, from, to string, mut func(*PlanSlice)) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := setSliceTx(ctx, tx, planID, sliceID, from, to, mut, s.nowNanos()); err != nil {
		return err
	}
	return tx.Commit()
}

func setSliceTx(ctx context.Context, tx *sql.Tx, planID, sliceID, from, to string, mut func(*PlanSlice), at int64) error {
	var sl PlanSlice
	var chk int64
	err := tx.QueryRowContext(ctx, `SELECT task_id, pr_iid, attempts, last_pr_check_at FROM plan_slices
		WHERE plan_id = ? AND slice_id = ? AND state = ?`, planID, sliceID, from).Scan(&sl.TaskID, &sl.PRIID, &sl.Attempts, &chk)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrPlanState
	}
	if err != nil {
		return err
	}
	if chk != 0 {
		sl.LastPRCheckAt = ts(chk)
	}
	if mut != nil {
		mut(&sl)
	}
	res, err := tx.ExecContext(ctx, `UPDATE plan_slices SET state = ?, task_id = ?, pr_iid = ?, attempts = ?, last_pr_check_at = ?
		WHERE plan_id = ? AND slice_id = ? AND state = ?`, to, sl.TaskID, sl.PRIID, sl.Attempts, nanosOrZero(sl.LastPRCheckAt),
		planID, sliceID, from)
	if err != nil {
		return err
	}
	if c, _ := res.RowsAffected(); c != 1 {
		return ErrPlanState
	}
	_, _ = tx.ExecContext(ctx, `UPDATE plans SET updated_at = ? WHERE id = ?`, at, planID)
	return nil
}

// SubmitSliceTask creates the task of a waiting slice and marks the slice submitted in ONE transaction, only while
// its plan is running: a slice in another state (another evaluation got there first) is ErrPlanState and creates
// nothing; a full queue is ErrQueueFull/ErrQueueFullTotal and leaves the slice untouched. The actor is ctx's.
func (s *Store) SubmitSliceTask(ctx context.Context, planID, sliceID string, t Task, perActor, total int) (int64, error) {
	if t.Repo == "" {
		return 0, errors.New("store: task needs a repo")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var ps string
	if err := tx.QueryRowContext(ctx, `SELECT state FROM plans WHERE id = ?`, planID).Scan(&ps); errors.Is(err, sql.ErrNoRows) {
		return 0, ErrPlanState
	} else if err != nil {
		return 0, err
	}
	if ps != PlanRunning {
		return 0, ErrPlanState
	}
	// Claim the slice first (conditional), then insert the task; a refusal rolls both back.
	if err := setSliceTx(ctx, tx, planID, sliceID, SliceWaiting, SliceSubmitted, func(x *PlanSlice) { x.Attempts++ }, s.nowNanos()); err != nil {
		return 0, err
	}
	id, err := createTaskTx(ctx, tx, t, perActor, total)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE plan_slices SET task_id = ? WHERE plan_id = ? AND slice_id = ?`,
		strconv.FormatInt(id, 10), planID, sliceID); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// IdleSlices lists the slices of a plan that are waiting or failed (nothing of them is running anywhere).
func (s *Store) IdleSlices(ctx context.Context, planID string) ([]PlanSlice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT slice_id, state FROM plan_slices WHERE plan_id = ? AND state IN (?, ?)`,
		planID, SliceWaiting, SliceFailed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlanSlice
	for rows.Next() {
		var x PlanSlice
		if err := rows.Scan(&x.SliceID, &x.State); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// SliceCounts returns, per plan of the owner, how many slices are done (merged or skipped) and how many there are.
func (s *Store) SliceCounts(ctx context.Context, owner string) (map[string][2]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.plan_id, COUNT(*), COALESCE(SUM(CASE WHEN s.state IN (?, ?) THEN 1 ELSE 0 END), 0)
		FROM plan_slices s JOIN plans p ON p.id = s.plan_id WHERE p.owner = ? GROUP BY s.plan_id`, SliceMerged, SliceSkipped, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][2]int{}
	for rows.Next() {
		var id string
		var total, done int
		if err := rows.Scan(&id, &total, &done); err != nil {
			return nil, err
		}
		out[id] = [2]int{done, total}
	}
	return out, rows.Err()
}
