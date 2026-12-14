// Package plan holds the orchd-side plan logic: the state transition table, the
// assembly of a slice's final instruction, and the Planner interface (docs/71
// sections 5.1, 5.2 and 5.4).
package plan

import "aigate/internal/orch/store"

// transitions is the table of docs/71 section 5.1; a pair not listed is refused.
// done, cancelled and draft_failed are end states with no way out.
var transitions = map[string]map[string]bool{
	store.PlanDrafting:  {store.PlanReviewing: true, store.PlanDraftFailed: true, store.PlanCancelled: true},
	store.PlanReviewing: {store.PlanDrafting: true, store.PlanApproved: true, store.PlanCancelled: true},
	store.PlanApproved:  {store.PlanReviewing: true, store.PlanRunning: true, store.PlanCancelled: true},
	store.PlanRunning:   {store.PlanPaused: true, store.PlanDone: true, store.PlanCancelled: true},
	store.PlanPaused:    {store.PlanRunning: true, store.PlanReviewing: true, store.PlanCancelled: true},
}

// CanTransition reports whether a plan may move from state `from` to `to`.
func CanTransition(from, to string) bool { return transitions[from][to] }
