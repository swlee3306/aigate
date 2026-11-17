package api

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"

	"aigate/internal/orch/store"
)

// docs/46 V-D4: the internal submitter a `/orch revise` comment uses goes
// through the same admission (validate + removal guard) and queue limits as
// POST /tasks, with the actor of its context.

type submitterSteps struct {
	noSteps
	mu        sync.Mutex
	submit    func(context.Context, store.Task) (int64, string)
	cancel    func(context.Context, int64) error
	submitted []string // "task:actor"
}

func (s *submitterSteps) SetSubmitter(submit func(context.Context, store.Task) (int64, string), cancel func(context.Context, int64) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.submit, s.cancel = submit, cancel
}

func (s *submitterSteps) RecordSubmitted(ctx context.Context, t store.Task) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.submitted = append(s.submitted, strconv.FormatInt(t.ID, 10)+":"+store.ActorFrom(ctx))
}

func TestInternalSubmitUsesTheSubmitChecks(t *testing.T) {
	sp := &submitterSteps{}
	e := newEnv(t, sp, 1, withQueueLimit(2), withPolicyClasses(map[string]string{"docs": "L2"}))
	e.d.pauseWorkers()
	if sp.submit == nil || sp.cancel == nil {
		t.Fatal("NewDaemon did not wire the submitter")
	}
	ctx := store.WithActor(context.Background(), "system:pr_comment")
	good := store.Task{Repo: e.repo, Base: e.sha, Prompt: "Goal: 문서를 고쳐 주세요", Class: "docs", Agent: "claude"}
	for name, mod := range map[string]func(t *store.Task){
		"unknown class":   func(t *store.Task) { t.Class = "deploy" },
		"bad class":       func(t *store.Task) { t.Class = "BAD CLASS" },
		"unknown agent":   func(t *store.Task) { t.Agent = "gpt" },
		"empty prompt":    func(t *store.Task) { t.Prompt = "  " },
		"NUL in prompt":   func(t *store.Task) { t.Prompt = "Goal: a\x00b" },
		"long prompt":     func(t *store.Task) { t.Prompt = strings.Repeat("x", MaxPromptBytes+1) },
		"outside roots":   func(t *store.Task) { t.Repo = "/tmp" },
		"relative repo":   func(t *store.Task) { t.Repo = "proj" },
		"unresolved base": func(t *store.Task) { t.Base = strings.Repeat("f", 40) },
		"bad base":        func(t *store.Task) { t.Base = "-x" },
	} {
		tk := good
		mod(&tk)
		if id, code := sp.submit(ctx, tk); id != 0 || code != "invalid" {
			t.Fatalf("%s: %d %q", name, id, code)
		}
	}
	if n := e.taskCount(t); n != 0 {
		t.Fatalf("%d tasks created by refused submits", n)
	}
	id, code := sp.submit(ctx, good)
	if code != "" || id < 1 {
		t.Fatalf("submit: %d %q", id, code)
	}
	got, err := e.st.GetTask(context.Background(), id)
	if err != nil || got.Base != e.sha || got.Prompt != good.Prompt || got.Class != "docs" || got.Agent != "claude" ||
		got.State != store.StateQueued || got.LastActor != "system:pr_comment" {
		t.Fatalf("task %+v %v", got, err)
	}
	if id2, code := sp.submit(ctx, good); code != "" || id2 <= id {
		t.Fatalf("second: %d %q", id2, code)
	}
	// the per-actor queue limit (2) applies to the comment's actor ...
	if id3, code := sp.submit(ctx, good); id3 != 0 || code != "queue_full" {
		t.Fatalf("third: %d %q", id3, code)
	}
	// ... and not to another principal (its own bucket)
	if code, b := e.submitV1(t, "docs"); code != 201 {
		t.Fatalf("http submit: %d %s", code, b)
	}
	sp.mu.Lock()
	recs := append([]string(nil), sp.submitted...)
	sp.mu.Unlock()
	if len(recs) != 3 || recs[0] != strconv.FormatInt(id, 10)+":system:pr_comment" {
		t.Fatalf("submitted records %v", recs)
	}
	if err := sp.cancel(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.st.GetTask(context.Background(), id); got.State != store.StateCancelled {
		t.Fatalf("cancel: %s", got.State)
	}
}

func TestInternalCodeMapping(t *testing.T) {
	for err, want := range map[error]string{
		errQueueFull:        "queue_full",
		errQueueFullTotal:   "queue_full",
		bad("x"):            "invalid",
		errRepoBeingRemoved: "invalid",
		context.Canceled:    "failed",
	} {
		if got := internalCode(err); got != want {
			t.Errorf("%v: %q want %q", err, got, want)
		}
	}
}
