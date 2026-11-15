package api

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"aigate/internal/orch/store"
)

func TestStagesStatic(t *testing.T) {
	e := newEnv(t, noSteps{}, 1)
	code, b := e.do(t, "GET", "/api/v1/stages", "")
	if code != 200 {
		t.Fatalf("stages %d %s", code, b)
	}
	var got []Stage
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	ids := []string{"design", "implement", "verify", "approve", "publish", "operate"}
	if len(got) != len(ids) {
		t.Fatalf("len %d: %s", len(got), b)
	}
	for i, s := range got {
		if s.ID != ids[i] || s.Name == "" || s.Next == "" || s.Components == nil {
			t.Fatalf("stage %d = %+v", i, s)
		}
		if s.Status != "✅" && s.Status != "🔄" && s.Status != "⬜" {
			t.Fatalf("stage %s status %q", s.ID, s.Status)
		}
	}
	if got[3].Next != "대기 중인 승인이 없습니다" {
		t.Fatalf("approve next %q", got[3].Next)
	}
	// the rail shows each Next as one short line, and it must be true today
	for _, s := range got {
		if n := utf8.RuneCountInString(s.Next); n > 28 {
			t.Fatalf("stage %s next is %d runes (max 28): %q", s.ID, n, s.Next)
		}
		if strings.Contains(s.Next, "W4") || strings.Contains(s.Next, "수동") {
			t.Fatalf("stage %s next is stale: %q", s.ID, s.Next)
		}
	}
	// publishing works with both providers, and a person still merges
	pub := got[4]
	comps := strings.Join(pub.Components, " ")
	for _, want := range []string{"push_branch", "GitLab", "GitHub"} {
		if !strings.Contains(comps, want) {
			t.Fatalf("publish components %v miss %q", pub.Components, want)
		}
	}
	for _, want := range []string{"GitLab", "GitHub", "사람"} {
		if !strings.Contains(pub.Next, want) {
			t.Fatalf("publish next %q misses %q", pub.Next, want)
		}
	}
	if !strings.Contains(got[0].Next, "Claude 세션") {
		t.Fatalf("design next %q no longer says where the design is written", got[0].Next)
	}
}

// TestDevServerStagesMatch keeps the mocked dev server's stage menu (looked at
// in a browser during UI work) equal to the real stageTable, except for the
// approve stage, whose Next the mock fills with a pending count.
func TestDevServerStagesMatch(t *testing.T) {
	src, err := os.ReadFile("../web/dev_test.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile("(?s)HandleFunc\\(\"/api/v1/stages\".*?json\\(w, `(.*?)`\\)").FindSubmatch(src)
	if m == nil {
		t.Fatal("stages mock not found in dev_test.go")
	}
	var mock []Stage
	if err := json.Unmarshal(m[1], &mock); err != nil {
		t.Fatal(err)
	}
	want := make([]Stage, len(stageTable))
	copy(want, stageTable)
	for i := range want {
		if want[i].ID == "approve" {
			want[i].Next = "승인 대기 1건"
		}
	}
	if !reflect.DeepEqual(mock, want) {
		t.Fatalf("dev_test.go stages mock differs from stageTable:\n got %+v\nwant %+v", mock, want)
	}
}

// mkTask stores a task and walks it through the given states by hand. It
// pauses the daemon's workers first (idempotent): otherwise the worker loop can
// claim a parked queued/preparing/error task and fail it (noSteps registers no
// step) before the test reads the counts, which made TestOverviewCounts flaky
// under -race load.
func mkTask(t *testing.T, e *env, to ...store.State) int64 {
	t.Helper()
	e.d.pauseWorkers()
	ctx := context.Background()
	id, err := e.st.CreateTask(ctx, store.Task{Repo: e.repo, Base: e.sha, Prompt: "p", Class: "버그수정", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	from := store.StateQueued
	for _, s := range to {
		if err := e.st.Transition(ctx, id, from, s, "n"); err != nil {
			t.Fatal(err)
		}
		from = s
	}
	return id
}

func getOverview(t *testing.T, e *env) Overview {
	t.Helper()
	code, b := e.do(t, "GET", "/api/v1/overview", "")
	if code != 200 {
		t.Fatalf("overview %d %s", code, b)
	}
	var o Overview
	if err := json.Unmarshal(b, &o); err != nil {
		t.Fatal(err)
	}
	return o
}

func TestOverviewCounts(t *testing.T) {
	e := newEnv(t, noSteps{}, 1)
	mkTask(t, e)
	mkTask(t, e, store.StatePreparing)
	mkTask(t, e, store.StatePreparing, store.StateAgentRunning)
	mkTask(t, e, store.StateVerifying, store.StateError)
	o := getOverview(t, e)
	if o.Total != 4 || o.ByState["queued"] != 1 || o.ByState["preparing"] != 1 ||
		o.ByState["agent_running"] != 1 || o.ByState["error"] != 1 || len(o.ByState) != 4 {
		t.Fatalf("overview %+v", o)
	}
	if o.PendingApprovals != 0 || o.Todo == nil || len(o.Todo) != 0 || len(o.StageAvg) != 0 {
		t.Fatalf("overview %+v", o)
	}
}

func TestOverviewTodoListsPendingApprovals(t *testing.T) {
	e := newEnv(t, noSteps{}, 1)
	id := mkTask(t, e)
	aid, err := e.st.AddApproval(context.Background(), store.Approval{
		TaskID: id, Kind: store.KindProtectedModified, Hash: "h1", Base: "b", Head: "h", Reason: "보호 파일 수정"})
	if err != nil {
		t.Fatal(err)
	}
	o := getOverview(t, e)
	if o.PendingApprovals != 1 || len(o.Todo) != 1 {
		t.Fatalf("overview %+v", o)
	}
	td := o.Todo[0]
	if td.Kind != "approval" || td.Task != id || td.Approval != aid || !strings.Contains(td.Text, "승인 대기") || !strings.Contains(td.Text, "보호 파일 수정") {
		t.Fatalf("todo %+v", td)
	}
	code, b := e.do(t, "GET", "/api/v1/stages", "")
	var ss []Stage
	if code != 200 || json.Unmarshal(b, &ss) != nil || ss[3].Next != "승인 대기 1건" {
		t.Fatalf("stages %d %s", code, b)
	}
}

func TestOverviewStageAvgFromEvents(t *testing.T) {
	e := newEnv(t, noSteps{}, 1)
	// no finished task: no keys
	mkTask(t, e, store.StatePreparing)
	if o := getOverview(t, e); o.StageAvg == nil || len(o.StageAvg) != 0 {
		t.Fatalf("avg %+v", o.StageAvg)
	}
	mkTask(t, e, store.StatePreparing, store.StateAgentRunning, store.StateCollecting,
		store.StateVerifying, store.StatePassed, store.StatePublishing, store.StateDone)
	o := getOverview(t, e)
	for _, k := range []string{"queued", "preparing", "agent_running", "collecting", "verifying", "publishing"} {
		if v, ok := o.StageAvg[k]; !ok || v < 0 {
			t.Fatalf("avg %+v missing %s", o.StageAvg, k)
		}
	}
	if len(o.StageAvg) != 6 {
		t.Fatalf("avg %+v", o.StageAvg)
	}
}

func TestStageAvgMath(t *testing.T) {
	t0 := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	ev := func(to store.State, sec int) store.Event {
		return store.Event{To: to, At: t0.Add(time.Duration(sec) * time.Second)}
	}
	a := []store.Event{ev(store.StateQueued, 0), ev(store.StatePreparing, 2), ev(store.StateAgentRunning, 12),
		ev(store.StateVerifying, 15), ev(store.StateDone, 20)}
	b := []store.Event{ev(store.StateQueued, 0), ev(store.StatePreparing, 4), ev(store.StateDone, 10)}
	got := stageAvg([][]store.Event{a, b})
	want := map[string]float64{"queued": 3, "preparing": 8, "agent_running": 3, "verifying": 5}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("avg[%s]=%v want %v", k, got[k], v)
		}
	}
	if g := stageAvg(nil); g == nil || len(g) != 0 {
		t.Fatalf("empty %+v", g)
	}
	// Task 5 minor: a state visited twice counts per visit (verify 2 s, then
	// 4 s after the approval: average 3 s, not the 6 s total).
	c := []store.Event{ev(store.StateQueued, 0), ev(store.StatePreparing, 0), ev(store.StateVerifying, 1),
		ev(store.StateNeedsApproval, 3), ev(store.StateVerifying, 10), ev(store.StateDone, 14)}
	got = stageAvg([][]store.Event{c})
	if got["verifying"] != 3 || got["preparing"] != 1 || got["queued"] != 0 {
		t.Fatalf("visited twice: %+v", got)
	}
	if _, ok := got["needs_approval"]; ok {
		t.Fatalf("waiting for a human is not a stage average: %+v", got)
	}
}
