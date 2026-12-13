package store

import (
	"context"
	"testing"
)

// docs/69: a task that ever went to needs_approval stays marked, also after it
// was approved and moved on; a task that never did is not.
func TestApprovalEverRequested(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	a, b, c := newTask(t, s), newTask(t, s), newTask(t, s)
	if err := s.Transition(ctx, a, StateQueued, StateNeedsApproval, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Transition(ctx, a, StateNeedsApproval, StateQueued, "approved"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		ids  []int64
		want bool
	}{{nil, false}, {[]int64{b}, false}, {[]int64{b, c}, false}, {[]int64{a}, true}, {[]int64{b, a, c}, true}} {
		got, err := s.ApprovalEverRequested(ctx, tc.ids)
		if err != nil || got != tc.want {
			t.Fatalf("%v: got %v err %v, want %v", tc.ids, got, err, tc.want)
		}
	}
	if _, err := s.ApprovalEverRequested(ctx, make([]int64, 17)); err == nil {
		t.Fatal("a long list must be refused")
	}
}
