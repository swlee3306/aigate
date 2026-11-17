package main

import (
	"context"
	"testing"

	"aigate/internal/orch/steps"
	"aigate/internal/orch/store"
)

// docs/47: api.NewDaemon wires the repair endpoints to a provider with these
// exact methods; the production steps provider must have them, or every
// repair endpoint answers policy_off.
func TestStepsProviderIsTheRepairService(t *testing.T) {
	var p any = (*steps.Provider)(nil)
	if _, ok := p.(interface {
		RepairAllowed() bool
		RepairEligibility(ctx context.Context, id int64, withRate bool) (store.Task, string, int64)
		StartRepair(ctx context.Context, parentID int64, instruction string) (int64, string)
	}); !ok {
		t.Fatal("steps.Provider is not the repair service api.NewDaemon looks for")
	}
}
