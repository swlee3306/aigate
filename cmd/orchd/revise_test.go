package main

import (
	"context"
	"testing"

	"aigate/internal/orch/steps"
	"aigate/internal/orch/store"
)

// docs/46: api.NewDaemon hands its internal submitter to a provider with this
// exact method; the steps provider must have it, or no revise ever runs.
func TestStepsProviderTakesTheSubmitter(t *testing.T) {
	var p any = (*steps.Provider)(nil)
	if _, ok := p.(interface {
		SetSubmitter(func(context.Context, store.Task) (int64, string), func(context.Context, int64) error)
	}); !ok {
		t.Fatal("steps.Provider has no SetSubmitter of the shape api.NewDaemon looks for")
	}
	var n steps.Noticer = (*steps.BrokerMR)(nil)
	_ = n
}
