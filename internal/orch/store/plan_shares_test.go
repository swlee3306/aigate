package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

const (
	owA = "session:home-passkey"
	owB = "session:mac-passkey"
	owC = "session:third"
)

func TestPlanAccessRoles(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	if err := s.CreatePlan(ctx, newPlan("p_1", owA)); err != nil {
		t.Fatal(err)
	}
	// nobody else sees it before it is shared
	if _, _, _, err := s.PlanAccess(ctx, "p_1", owB); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stranger: %v, want ErrNotFound", err)
	}
	if _, _, role, err := s.PlanAccess(ctx, "p_1", owA); err != nil || role != RoleOwner {
		t.Fatalf("owner: %q %v", role, err)
	}
	if err := s.SetShare(ctx, owA, "p_1", owB, ShareViewer, owA); err != nil {
		t.Fatal(err)
	}
	if _, _, role, err := s.PlanAccess(ctx, "p_1", owB); err != nil || role != ShareViewer {
		t.Fatalf("viewer: %q %v", role, err)
	}
	// the role is replaced, not duplicated
	if err := s.SetShare(ctx, owA, "p_1", owB, ShareEditor, owA); err != nil {
		t.Fatal(err)
	}
	if _, _, role, _ := s.PlanAccess(ctx, "p_1", owB); role != ShareEditor {
		t.Fatalf("editor: %q", role)
	}
	sh, err := s.ListShares(ctx, owA, "p_1")
	if err != nil || len(sh) != 1 || sh[0].Principal != owB || sh[0].Role != ShareEditor || sh[0].GrantedBy != owA {
		t.Fatalf("shares: %+v %v", sh, err)
	}
	// still nothing for a third principal
	if _, _, _, err := s.PlanAccess(ctx, "p_1", owC); !errors.Is(err, ErrNotFound) {
		t.Fatalf("third: %v", err)
	}
	if err := s.RemoveShare(ctx, owA, "p_1", owB); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.PlanAccess(ctx, "p_1", owB); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after remove: %v", err)
	}
}

func TestPlanShareRules(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	if err := s.CreatePlan(ctx, newPlan("p_1", owA)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetShare(ctx, owB, "p_1", owC, ShareViewer, owB); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a non-owner cannot share: %v", err)
	}
	if err := s.SetShare(ctx, owA, "p_1", owA, ShareViewer, owA); !errors.Is(err, ErrShareSelf) {
		t.Fatalf("sharing with the owner: %v", err)
	}
	if err := s.SetShare(ctx, owA, "p_1", owB, "admin", owA); !errors.Is(err, ErrShareRole) {
		t.Fatalf("unknown role: %v", err)
	}
	if err := s.RemoveShare(ctx, owB, "p_1", owC); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a non-owner cannot unshare: %v", err)
	}
	if _, err := s.ListShares(ctx, owB, "p_1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a non-owner cannot list shares: %v", err)
	}
	for i := 0; i < MaxSharesPerPlan; i++ {
		if err := s.SetShare(ctx, owA, "p_1", fmt.Sprintf("session:u%d", i), ShareViewer, owA); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetShare(ctx, owA, "p_1", "session:one-more", ShareViewer, owA); !errors.Is(err, ErrShareCap) {
		t.Fatalf("over the cap: %v", err)
	}
	// changing an existing share at the cap still works
	if err := s.SetShare(ctx, owA, "p_1", "session:u0", ShareEditor, owA); err != nil {
		t.Fatalf("update at the cap: %v", err)
	}
}

func TestListVisiblePlansAndCounts(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	for _, p := range []Plan{newPlan("p_a", owA), newPlan("p_b", owB), newPlan("p_c", owA)} {
		if err := s.CreatePlan(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetShare(ctx, owA, "p_c", owB, ShareViewer, owA); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListVisiblePlans(ctx, owB)
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]string{}
	for _, v := range got {
		roles[v.ID] = v.Role
	}
	if len(roles) != 2 || roles["p_b"] != RoleOwner || roles["p_c"] != ShareViewer {
		t.Fatalf("visible to B: %v", roles)
	}
	counts, err := s.SliceCountsVisible(ctx, owB)
	if err != nil {
		t.Fatal(err)
	}
	_ = counts // keys only for visible plans; empty plans have no rows
	for id := range counts {
		if id == "p_a" {
			t.Fatalf("counts leak a plan B cannot see")
		}
	}
}

func TestDeletingAPlanDropsItsShares(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	if err := s.CreatePlan(ctx, newPlan("p_1", owA)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetShare(ctx, owA, "p_1", owB, ShareViewer, owA); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM plans WHERE id = 'p_1'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM plan_shares`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("orphan shares: %d %v", n, err)
	}
}

func TestApproverRoleAndWhoApproved(t *testing.T) {
	s, _ := planStore(t)
	ctx := context.Background()
	if err := s.CreatePlan(ctx, newPlan("p_1", owA)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetShare(ctx, owA, "p_1", owB, ShareApprover, owA); err != nil {
		t.Fatal(err)
	}
	if _, _, role, err := s.PlanAccess(ctx, "p_1", owB); err != nil || role != ShareApprover {
		t.Fatalf("approver: %q %v", role, err)
	}
	// approving records who approved, not whose plan it is
	rows := []PlanSlice{{PlanID: "p_1", SliceID: "s1", Ord: 1, Title: "t", Instruction: "i", DependsOn: "[]"}}
	if err := s.ApprovePlan(ctx, owA, owB, "p_1", `{"summary":"s"}`, "h", rows); err != nil {
		t.Fatal(err)
	}
	p, _, err := s.GetPlan(ctx, owA, "p_1")
	if err != nil || p.ApprovedBy != owB {
		t.Fatalf("approved_by %q %v", p.ApprovedBy, err)
	}
}
