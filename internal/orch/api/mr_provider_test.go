package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"aigate/internal/orch/steps"
	"aigate/internal/orch/store"
)

// W3d-1 (M2a): a GitHub PR recorded for a provider-linked project shows in
// the task view and the task list unchanged (mr_url, mr_iid, mr_state), and
// the retry endpoint records a GitHub PR answer like a GitLab one.
func TestTaskViewExposesProviderMRURL(t *testing.T) {
	const pr = "https://github.com/alice/webapp/pull/41"
	e := newMREnv(t, true)
	id := e.doneTask(t, "", "")
	if err := e.st.SetMR(context.Background(), id, fmt.Sprintf("orch/%d", id), 41, pr, store.MRCreated, ""); err != nil {
		t.Fatal(err)
	}
	c, _, b := e.sockDo(t, "GET", fmt.Sprintf("/api/v1/tasks/%d", id), "", nil)
	var m map[string]any
	if c != 200 || json.Unmarshal(b, &m) != nil {
		t.Fatalf("get %d %s", c, b)
	}
	if m["mr_url"] != pr || m["mr_iid"] != float64(41) || m["mr_state"] != "created" || m["branch"] != fmt.Sprintf("orch/%d", id) {
		t.Fatalf("view %v", m)
	}
	if _, ok := m["mr_code"]; ok {
		t.Fatalf("mr_code on a created PR: %v", m)
	}
	c, _, b = e.sockDo(t, "GET", "/api/v1/tasks", "", nil)
	if c != 200 || !strings.Contains(string(b), `"mr_url":"`+pr+`"`) {
		t.Fatalf("list %d %s", c, b)
	}

	// retry of a failed MR: a GitHub Enterprise PR answer is recorded as created
	const ghe = "https://ghe.example.com/team/svc/pull/3"
	failed := e.doneTask(t, "failed", "upstream_error")
	e.fake.set(steps.MRResult{IID: 3, URL: ghe, Created: true}, nil)
	c, _, b = e.sockDo(t, "POST", mrPath(failed), "", nil)
	var v TaskView
	if c != 200 || json.Unmarshal(b, &v) != nil || v.MRState != "created" || v.MRURL != ghe || v.MRIID != 3 || v.MRCode != "" {
		t.Fatalf("retry %d %s", c, b)
	}
}
