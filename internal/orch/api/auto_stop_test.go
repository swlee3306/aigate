package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"aigate/internal/orch/steps"
	"aigate/internal/orch/store"
)

// docs/65: GET /tasks shows auto_stop for FAILED tasks only, from the stop record.
func TestTaskListShowsAutoStopForFailedTasksOnly(t *testing.T) {
	reports := shortDir(t)
	e := newEnv(t, noSteps{}, 1, func(c *Config) { c.ReportDir = reports })
	mk := func() int64 {
		code, b := e.submit(t, e.repo, "HEAD", "x", "버그수정", "claude")
		if code != 201 {
			t.Fatalf("submit %d %s", code, b)
		}
		var v TaskView
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		return v.ID
	}
	failedWith, failedPlain, queuedWith := mk(), mk(), mk()
	ctx := context.Background()
	for _, id := range []int64{failedWith, failedPlain} {
		if err := e.st.Transition(ctx, id, store.StateQueued, store.StateFailed, "behavior_failure: x"); err != nil {
			t.Fatal(err)
		}
	}
	rec := func(id int64) {
		body := fmt.Sprintf(`{"code":"attempts_exhausted","at":%q}`, time.Now().UTC().Format(time.RFC3339Nano))
		if err := os.WriteFile(steps.AutoStopPath(reports, id), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rec(failedWith)
	rec(queuedWith) // a record on a task that is not failed is not shown
	code, b := e.do(t, "GET", "/tasks", "")
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	var list []TaskView
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	got := map[int64]string{}
	for _, v := range list {
		got[v.ID] = v.AutoStop
	}
	if got[failedWith] != "attempts_exhausted" || got[failedPlain] != "" || got[queuedWith] != "" {
		t.Fatalf("auto_stop by task: %v", got)
	}
	// absent (not "") for the others: the key is omitted
	if strings.Count(string(b), `"auto_stop"`) != 1 {
		t.Fatalf("exactly one row carries the key: %s", b)
	}
	// the single-task read does not carry it (list only)
	code, b = e.do(t, "GET", fmt.Sprintf("/tasks/%d", failedWith), "")
	if code != 200 || strings.Contains(string(b), "auto_stop") {
		t.Fatalf("detail: %d %s", code, b)
	}
}
