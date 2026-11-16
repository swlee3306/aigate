package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// docs/45: the PR command poller runs beside the daemon and stops with it.

type pollerProvider struct {
	placeholderSteps
	running atomic.Int32
	stopped atomic.Bool
}

func (p *pollerProvider) RunCommandPoller(ctx context.Context) {
	p.running.Add(1)
	<-ctx.Done()
	time.Sleep(10 * time.Millisecond)
	p.stopped.Store(true)
}

func TestStartCommandPoller(t *testing.T) {
	p := &pollerProvider{}
	stop := startCommandPoller(context.Background(), p)
	deadline := time.Now().Add(5 * time.Second)
	for p.running.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if p.running.Load() != 1 {
		t.Fatal("poller not started")
	}
	stop()
	if !p.stopped.Load() {
		t.Fatal("stop returned before the poller ended")
	}
	// a provider without a poller: nothing to start or stop
	startCommandPoller(context.Background(), placeholderSteps{})()
}
