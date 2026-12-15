package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Plan sharing (schema v12, docs/77). A plan belongs to one owner; the owner may share it with other console
// accounts as a viewer (read only) or an editor (read, edit the document, ask the AI to refine). Every write that
// changes state, runs, approves or cancels stays owner-only: the API passes the plan's real owner to the store's
// owner-scoped functions only after it has checked the caller's role.

const (
	// RoleOwner is the role of the plan's owner (never stored in plan_shares).
	RoleOwner = "owner"
	// ShareViewer reads. ShareEditor reads and edits. ShareApprover also approves and runs (start, pause, resume,
	// retry, skip); cancelling and sharing stay with the owner.
	ShareViewer   = "viewer"
	ShareEditor   = "editor"
	ShareApprover = "approver"

	// MaxSharesPerPlan caps how many accounts one plan is shared with.
	MaxSharesPerPlan = 10
)

var (
	ErrShareSelf = errors.New("store: a plan is not shared with its owner")
	ErrShareRole = errors.New("store: unknown share role")
	ErrShareCap  = errors.New("store: too many shares")
)

// PlanShare is one share row.
type PlanShare struct {
	PlanID    string
	Principal string
	Role      string
	GrantedBy string
	At        time.Time
}

// VisiblePlan is a plan with the caller's role on it.
type VisiblePlan struct {
	Plan
	Role string
}

// PlanAccess returns a plan with its slices and the principal's role on it: owner, editor or viewer. A plan that
// is missing or not visible to the principal is ErrNotFound (the same for both).
func (s *Store) PlanAccess(ctx context.Context, id, principal string) (Plan, []PlanSlice, string, error) {
	var owner string
	if err := s.db.QueryRowContext(ctx, `SELECT owner FROM plans WHERE id = ?`, id).Scan(&owner); errors.Is(err, sql.ErrNoRows) {
		return Plan{}, nil, "", ErrNotFound
	} else if err != nil {
		return Plan{}, nil, "", err
	}
	role := RoleOwner
	if owner != principal {
		err := s.db.QueryRowContext(ctx, `SELECT role FROM plan_shares WHERE plan_id = ? AND principal = ?`, id, principal).Scan(&role)
		if errors.Is(err, sql.ErrNoRows) {
			return Plan{}, nil, "", ErrNotFound
		}
		if err != nil {
			return Plan{}, nil, "", err
		}
	}
	p, sl, err := s.GetPlan(ctx, owner, id)
	return p, sl, role, err
}

// SetShare shares the owner's plan with principal under role (replacing an earlier role). A plan that is not the
// owner's is ErrNotFound.
func (s *Store) SetShare(ctx context.Context, owner, planID, principal, role, grantedBy string) error {
	if role != ShareViewer && role != ShareEditor && role != ShareApprover {
		return ErrShareRole
	}
	if principal == owner {
		return ErrShareSelf
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM plans WHERE id = ? AND owner = ?`, planID, owner).Scan(&one); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	var have int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM plan_shares WHERE plan_id = ? AND principal = ?`, planID, principal).Scan(&have); err != nil {
		return err
	}
	if have == 0 {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM plan_shares WHERE plan_id = ?`, planID).Scan(&n); err != nil {
			return err
		}
		if n >= MaxSharesPerPlan {
			return ErrShareCap
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO plan_shares(plan_id, principal, role, granted_by, at) VALUES (?,?,?,?,?)
		ON CONFLICT(plan_id, principal) DO UPDATE SET role = excluded.role, granted_by = excluded.granted_by, at = excluded.at`,
		planID, principal, role, grantedBy, s.nowNanos()); err != nil {
		return err
	}
	return tx.Commit()
}

// RemoveShare ends a share. A plan that is not the owner's is ErrNotFound; removing a share that is not there is not an error.
func (s *Store) RemoveShare(ctx context.Context, owner, planID, principal string) error {
	var one int
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM plans WHERE id = ? AND owner = ?`, planID, owner).Scan(&one); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM plan_shares WHERE plan_id = ? AND principal = ?`, planID, principal)
	return err
}

// ListShares returns the shares of the owner's plan, oldest first. A plan that is not the owner's is ErrNotFound.
func (s *Store) ListShares(ctx context.Context, owner, planID string) ([]PlanShare, error) {
	var one int
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM plans WHERE id = ? AND owner = ?`, planID, owner).Scan(&one); errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT plan_id, principal, role, granted_by, at FROM plan_shares WHERE plan_id = ? ORDER BY at, principal`, planID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlanShare
	for rows.Next() {
		var x PlanShare
		var at int64
		if err := rows.Scan(&x.PlanID, &x.Principal, &x.Role, &x.GrantedBy, &at); err != nil {
			return nil, err
		}
		x.At = ts(at)
		out = append(out, x)
	}
	return out, rows.Err()
}

// planColsQualified is planCols with the plans alias, for the join in ListVisiblePlans.
const planColsQualified = `p.id, p.owner, p.project, p.branch, p.class, p.agent, p.requirement, p.state, p.ai_mode, p.round, p.doc,
	p.approved_hash, p.approved_by, p.paused_reason, p.paused_kind, p.merge_wait_since, p.created_at, p.updated_at`

// roleScanner adds the role column after the plan columns.
type roleScanner struct {
	r    scanner
	role *string
}

func (x roleScanner) Scan(dest ...any) error { return x.r.Scan(append(dest, x.role)...) }

func scanPlanRole(r scanner, v *VisiblePlan) error {
	p, err := scanPlan(roleScanner{r: r, role: &v.Role})
	v.Plan = p
	return err
}

// ListVisiblePlans returns the principal's own plans and the plans shared with it, newest change first, each with
// the principal's role.
func (s *Store) ListVisiblePlans(ctx context.Context, principal string) ([]VisiblePlan, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+planColsQualified+`, CASE WHEN p.owner = ? THEN 'owner' ELSE sh.role END
		FROM plans p LEFT JOIN plan_shares sh ON sh.plan_id = p.id AND sh.principal = ?
		WHERE p.owner = ? OR sh.principal IS NOT NULL ORDER BY p.updated_at DESC, p.id`, principal, principal, principal)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VisiblePlan
	for rows.Next() {
		var v VisiblePlan
		if err := scanPlanRole(rows, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// SliceCountsVisible is SliceCounts over every plan the principal can see.
func (s *Store) SliceCountsVisible(ctx context.Context, principal string) (map[string][2]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.plan_id, COUNT(*), COALESCE(SUM(CASE WHEN s.state IN (?, ?) THEN 1 ELSE 0 END), 0)
		FROM plan_slices s JOIN plans p ON p.id = s.plan_id
		WHERE p.owner = ? OR s.plan_id IN (SELECT plan_id FROM plan_shares WHERE principal = ?) GROUP BY s.plan_id`,
		SliceMerged, SliceSkipped, principal, principal)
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
