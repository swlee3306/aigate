package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"aigate/internal/orch/store"
)

// defaultPlanReply is a valid broker reply for the plan op: one item, one
// question, two slices (s2 after s1). mod changes the document before encoding.
func defaultPlanReply(raw json.RawMessage, mod func(doc map[string]any)) string {
	var a struct {
		Files []struct {
			Path string `json:"path"`
		} `json:"files"`
	}
	_ = json.Unmarshal(raw, &a)
	files := []string{}
	if len(a.Files) > 0 {
		files = append(files, a.Files[0].Path)
	}
	doc := map[string]any{
		"summary":      "S",
		"items":        []map[string]any{{"id": "i1", "title": "T", "description": "D", "files": files, "checked": true, "edited": false, "comment": ""}},
		"questions":    []map[string]any{{"id": "q1", "text": "Which?", "answer": ""}},
		"out_of_scope": []string{"auth"},
		"slices": []map[string]any{
			{"id": "s1", "title": "First", "instruction": "do the first thing", "depends_on": []string{}, "est_files": 2, "est_lines": 30, "notes": "", "edited": false},
			{"id": "s2", "title": "Second", "instruction": "do the second thing", "depends_on": []string{"s1"}, "est_files": 1, "est_lines": 10, "notes": "", "edited": false},
		},
	}
	if mod != nil {
		mod(doc)
	}
	b, _ := json.Marshal(map[string]any{"ok": true, "result": map[string]any{"doc": doc, "usage": map[string]int{"input_tokens": 900, "output_tokens": 250}}})
	return string(b)
}

type planEnv struct {
	*refineEnv
	mu   sync.Mutex
	toks map[string]string
}

func newPlanEnv(t *testing.T, enabled bool) *planEnv {
	t.Helper()
	r := newRefineEnv(t, baseFiles)
	r.d.handler.refineLimit = newActorLimiter(1000, time.Hour)
	r.d.handler.previewLimit = newActorLimiter(1000, time.Hour)
	if enabled {
		r.d.handler.policy = func() PolicyView {
			return PolicyView{Hash: "h", Allowlist: []string{"push_branch", "plan"}, PlanAIMode: "api"}
		}
	}
	return &planEnv{refineEnv: r, toks: map[string]string{}}
}

// do sends a request as the socket peer (who == "") or as a token principal.
func (e *planEnv) do(t *testing.T, who, method, path string, body any) (int, []byte) {
	t.Helper()
	b := ""
	if body != nil {
		b = jsonBody(body)
	}
	if who == "" {
		c, _, rb := e.sockDo(t, method, path, b, nil)
		return c, rb
	}
	e.mu.Lock()
	tok, ok := e.toks[who]
	if !ok {
		tok = e.newToken(t, who)
		e.toks[who] = tok
	}
	e.mu.Unlock()
	c, _, rb := httpDo(t, e.httpServer(t), method, path, b, hdr{"Authorization": "Bearer " + tok})
	return c, rb
}

func decodePlan(t *testing.T, b []byte) planView {
	t.Helper()
	var v planView
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return v
}

// create previews then creates a plan as who; it returns the status and body.
func (e *planEnv) create(t *testing.T, who, text string) (int, []byte) {
	t.Helper()
	c, b := e.do(t, who, "POST", "/api/v1/refine/preview", map[string]string{"repo": e.repo, "text": text})
	var p previewOut
	if c != 200 || json.Unmarshal(b, &p) != nil || p.SelectionID == "" {
		t.Fatalf("preview %d %s", c, b)
	}
	return e.do(t, who, "POST", "/api/v1/plans", map[string]any{"project": e.repo, "text": text, "selection_id": p.SelectionID})
}

func (e *planEnv) mustCreate(t *testing.T, who string) planView {
	t.Helper()
	c, b := e.create(t, who, "add a health check")
	if c != 200 {
		t.Fatalf("create %d %s", c, b)
	}
	return decodePlan(t, b)
}

func (e *planEnv) round(t *testing.T, who string, pv planView, extra map[string]any) (int, []byte) {
	t.Helper()
	c, b := e.do(t, who, "POST", "/api/v1/refine/preview", map[string]string{"repo": e.repo, "text": pv.Requirement})
	var p previewOut
	if c != 200 || json.Unmarshal(b, &p) != nil || p.SelectionID == "" {
		t.Fatalf("preview %d %s", c, b)
	}
	body := map[string]any{"selection_id": p.SelectionID}
	for k, v := range extra {
		body[k] = v
	}
	return e.do(t, who, "POST", "/api/v1/plans/"+pv.ID+"/round", body)
}

func (e *planEnv) get(t *testing.T, who, id string) planView {
	t.Helper()
	c, b := e.do(t, who, "GET", "/api/v1/plans/"+id, nil)
	if c != 200 {
		t.Fatalf("get %d %s", c, b)
	}
	return decodePlan(t, b)
}

func (e *planEnv) planCalls() []json.RawMessage {
	e.fb.mu.Lock()
	defer e.fb.mu.Unlock()
	return append([]json.RawMessage{}, e.fb.plans...)
}

func TestPlansDisabledByPolicy(t *testing.T) {
	e := newPlanEnv(t, false)
	c, b := e.do(t, "", "GET", "/api/v1/plans", nil)
	var l struct {
		Enabled bool           `json:"enabled"`
		Plans   []planListItem `json:"plans"`
	}
	if c != 200 || json.Unmarshal(b, &l) != nil || l.Enabled || l.Plans == nil || len(l.Plans) != 0 {
		t.Fatalf("list while off: %d %s", c, b)
	}
	p := e.do
	_ = p
	c, b = e.create(t, "", "add a health check")
	if c != 403 || v1Code(b) != "plan_disabled" {
		t.Fatalf("create while off: %d %s", c, b)
	}
	if n := len(e.planCalls()); n != 0 {
		t.Fatalf("the broker was called %d times while the feature is off", n)
	}
}

func TestPlanCreateAndFirstDraft(t *testing.T) {
	e := newPlanEnv(t, true)
	pv := e.mustCreate(t, "")
	if pv.State != "reviewing" || pv.Round != 0 || pv.MaxRounds != 6 || pv.Doc == nil || pv.Doc.Summary != "S" || len(pv.Doc.Slices) != 2 {
		t.Fatalf("%+v", pv)
	}
	if pv.Requirement != "add a health check" || pv.Project != e.repo || pv.ID == "" {
		t.Fatalf("%+v", pv)
	}
	calls := e.planCalls()
	if len(calls) != 1 || !strings.Contains(string(calls[0]), `"prior":null`) {
		t.Fatalf("the first draft must go without a prior document: %s", calls)
	}
	var l struct {
		Plans []planListItem `json:"plans"`
	}
	_, b := e.do(t, "", "GET", "/api/v1/plans", nil)
	if json.Unmarshal(b, &l) != nil || len(l.Plans) != 1 || l.Plans[0].ID != pv.ID || l.Plans[0].State != "reviewing" {
		t.Fatalf("%s", b)
	}
}

func TestPlanFirstDraftFailureIsDraftFailed(t *testing.T) {
	e := newPlanEnv(t, true)
	e.fb.planReply = func(json.RawMessage) string { return brokerErrReply("upstream_error") }
	c, b := e.create(t, "", "add a health check")
	if c != 502 || v1Code(b) != "upstream_error" {
		t.Fatalf("%d %s", c, b)
	}
	if strings.Contains(string(b), "SECRET-BROKER-TEXT") {
		t.Fatal("the broker's own text reached the response")
	}
	_, lb := e.do(t, "", "GET", "/api/v1/plans", nil)
	var l struct {
		Plans []planListItem `json:"plans"`
	}
	if json.Unmarshal(lb, &l) != nil || len(l.Plans) != 1 || l.Plans[0].State != "draft_failed" {
		t.Fatalf("%s", lb)
	}
}

func TestPlanRoundAppliesUserEditsAndRestoresEdited(t *testing.T) {
	e := newPlanEnv(t, true)
	pv := e.mustCreate(t, "")
	e.fb.planReply = func(raw json.RawMessage) string {
		return defaultPlanReply(raw, func(doc map[string]any) {
			it := doc["items"].([]map[string]any)[0]
			it["title"] = "AI rewrote it"
			doc["summary"] = "S2"
		})
	}
	c, b := e.round(t, "", pv, map[string]any{
		"note": "keep it small",
		"edits": map[string]any{
			"items":     []map[string]any{{"id": "i1", "title": "mine"}},
			"questions": []map[string]any{{"id": "q1", "answer": "the first"}},
		},
	})
	if c != 200 {
		t.Fatalf("%d %s", c, b)
	}
	got := decodePlan(t, b)
	if got.State != "reviewing" || got.Round != 1 || got.Doc.Summary != "S2" {
		t.Fatalf("%+v", got)
	}
	if got.Doc.Items[0].Title != "mine" || !got.Doc.Items[0].Edited {
		t.Fatalf("the user's title was not kept: %+v", got.Doc.Items[0])
	}
	if got.Doc.Questions[0].Answer != "the first" {
		t.Fatalf("the answer was lost: %+v", got.Doc.Questions[0])
	}
	calls := e.planCalls()
	last := string(calls[len(calls)-1])
	if !strings.Contains(last, `"mine"`) || !strings.Contains(last, "the first") || !strings.Contains(last, "keep it small") {
		t.Fatalf("the edit, the answer and the note must reach the broker: %s", last)
	}
}

func TestPlanRoundSecondTabIsRefusedAndCostsOnce(t *testing.T) {
	e := newPlanEnv(t, true)
	pv := e.mustCreate(t, "")
	e.fb.planGate = make(chan struct{})
	e.fb.planStarted = make(chan struct{}, 4)
	done := make(chan int, 1)
	go func() {
		c, _ := e.round(t, "", pv, nil)
		done <- c
	}()
	select {
	case <-e.fb.planStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("the first round never reached the broker")
	}
	// the second tab: the plan is drafting, so the round is refused before any AI call
	c, b := e.round(t, "", pv, nil)
	if c != 409 || v1Code(b) != "plan_state" {
		t.Fatalf("second round: %d %s", c, b)
	}
	close(e.fb.planGate)
	if c := <-done; c != 200 {
		t.Fatalf("first round: %d", c)
	}
	if n := len(e.planCalls()); n != 2 { // the first draft and ONE round
		t.Fatalf("broker plan calls = %d, want 2", n)
	}
}

func TestPlanRoundFailureKeepsRoundAndReturnsToReviewing(t *testing.T) {
	e := newPlanEnv(t, true)
	pv := e.mustCreate(t, "")
	e.fb.planReply = func(json.RawMessage) string { return brokerErrReply("bad_plan") }
	c, b := e.round(t, "", pv, map[string]any{"edits": map[string]any{"items": []map[string]any{{"id": "i1", "title": "mine"}}}})
	if c != 502 || v1Code(b) != "bad_plan" {
		t.Fatalf("%d %s", c, b)
	}
	got := e.get(t, "", pv.ID)
	if got.State != "reviewing" || got.Round != 0 {
		t.Fatalf("state %s round %d, want reviewing and round 0", got.State, got.Round)
	}
	if got.Doc.Items[0].Title != "mine" {
		t.Fatalf("the user's edit must be saved even when the AI call fails: %+v", got.Doc.Items[0])
	}
}

func TestPlanRoundLimit(t *testing.T) {
	e := newPlanEnv(t, true)
	pv := e.mustCreate(t, "")
	for i := 1; i <= 6; i++ {
		if c, b := e.round(t, "", pv, nil); c != 200 {
			t.Fatalf("round %d: %d %s", i, c, b)
		}
	}
	c, b := e.round(t, "", pv, nil)
	if c != 409 || v1Code(b) != "plan_round_limit" {
		t.Fatalf("round 7: %d %s", c, b)
	}
	if n := len(e.planCalls()); n != 7 {
		t.Fatalf("broker calls = %d, want 7 (the draft and six rounds)", n)
	}
}

func TestPlanApproveFreezesHashAndRejectsLaterEdit(t *testing.T) {
	e := newPlanEnv(t, true)
	pv := e.mustCreate(t, "")
	c, b := e.do(t, "", "POST", "/api/v1/plans/"+pv.ID+"/approve", nil)
	if c != 200 {
		t.Fatalf("approve %d %s", c, b)
	}
	ap := decodePlan(t, b)
	if ap.State != "approved" || len(ap.ApprovedHash) != 64 || len(ap.Slices) != 2 || ap.Slices[0].ID != "s1" {
		t.Fatalf("%+v", ap)
	}
	edit := map[string]any{"edits": map[string]any{"slices": []map[string]any{{"id": "s1", "instruction": "changed"}}}}
	if c, b := e.do(t, "", "PUT", "/api/v1/plans/"+pv.ID+"/doc", edit); c != 409 || v1Code(b) != "plan_state" {
		t.Fatalf("edit while approved: %d %s", c, b)
	}
	if c, b := e.round(t, "", pv, nil); c != 409 || v1Code(b) != "plan_state" {
		t.Fatalf("round while approved: %d %s", c, b)
	}
	if c, b := e.do(t, "", "POST", "/api/v1/plans/"+pv.ID+"/unapprove", nil); c != 200 || decodePlan(t, b).State != "reviewing" {
		t.Fatalf("unapprove %d %s", c, b)
	}
	if c, b := e.do(t, "", "PUT", "/api/v1/plans/"+pv.ID+"/doc", edit); c != 200 {
		t.Fatalf("edit after unapprove: %d %s", c, b)
	}
	c, b = e.do(t, "", "POST", "/api/v1/plans/"+pv.ID+"/approve", nil)
	if c != 200 || decodePlan(t, b).ApprovedHash == ap.ApprovedHash {
		t.Fatalf("the hash must change with the instruction: %d %s", c, b)
	}
}

func TestPlanApproveRejectsCycleAndMarksLarge(t *testing.T) {
	e := newPlanEnv(t, true)
	e.fb.planReply = func(raw json.RawMessage) string {
		return defaultPlanReply(raw, func(doc map[string]any) { doc["slices"].([]map[string]any)[0]["est_files"] = 9 })
	}
	pv := e.mustCreate(t, "")
	// a dependency cycle cannot be saved
	cyc := map[string]any{"edits": map[string]any{"slices": []map[string]any{{"id": "s1", "depends_on": []string{"s2"}}}}}
	if c, b := e.do(t, "", "PUT", "/api/v1/plans/"+pv.ID+"/doc", cyc); c != 400 {
		t.Fatalf("cycle accepted: %d %s", c, b)
	}
	// a large slice is allowed, with the flag
	c, b := e.do(t, "", "POST", "/api/v1/plans/"+pv.ID+"/approve", nil)
	if c != 200 {
		t.Fatalf("approve %d %s", c, b)
	}
	ap := decodePlan(t, b)
	if !ap.Slices[0].Large || ap.Slices[1].Large {
		t.Fatalf("large flags: %+v", ap.Slices)
	}
}

func TestPlanOwnerIsolation404(t *testing.T) {
	e := newPlanEnv(t, true)
	pv := e.mustCreate(t, "alice")
	for _, rq := range []struct{ m, p string }{
		{"GET", "/api/v1/plans/" + pv.ID}, {"POST", "/api/v1/plans/" + pv.ID + "/approve"},
		{"POST", "/api/v1/plans/" + pv.ID + "/cancel"}, {"POST", "/api/v1/plans/" + pv.ID + "/unapprove"},
		{"PUT", "/api/v1/plans/" + pv.ID + "/doc"}, {"GET", "/api/v1/plans/" + pv.ID + "/slices/s1/instruction"},
	} {
		var body any
		if rq.m != "GET" {
			body = map[string]any{"edits": map[string]any{}}
		}
		if c, b := e.do(t, "bob", rq.m, rq.p, body); c != 404 || v1Code(b) != "plan_not_found" {
			t.Errorf("%s %s as another owner: %d %s", rq.m, rq.p, c, b)
		}
	}
	if c, b := e.round(t, "bob", pv, nil); c != 404 {
		t.Errorf("round as another owner: %d %s", c, b)
	}
	_, lb := e.do(t, "bob", "GET", "/api/v1/plans", nil)
	if strings.Contains(string(lb), pv.ID) {
		t.Fatalf("bob's list shows alice's plan: %s", lb)
	}
}

func TestPlanWriteRoutesNeedCSRFAndRateLimit(t *testing.T) {
	e := newPlanEnv(t, true)
	pv := e.mustCreate(t, "alice")
	tok, csrf := e.newSession(t, "alice")
	srv := e.httpServer(t)
	path := "/api/v1/plans/" + pv.ID + "/cancel"
	if c, _, _ := httpDo(t, srv, "POST", path, "", hdr{"Cookie": cookie(tok)}); c != 403 {
		t.Fatalf("a session write without the CSRF header: %d, want 403", c)
	}
	if g := e.get(t, "alice", pv.ID); g.State != "reviewing" {
		t.Fatalf("a refused write changed the plan: %s", g.State)
	}
	e.d.handler.planWriteLimit = newActorLimiter(2, time.Minute)
	for i := 0; i < 2; i++ {
		if c, b := e.do(t, "alice", "PUT", "/api/v1/plans/"+pv.ID+"/doc", map[string]any{"edits": map[string]any{}}); c != 200 {
			t.Fatalf("edit %d: %d %s", i, c, b)
		}
	}
	if c, b := e.do(t, "alice", "PUT", "/api/v1/plans/"+pv.ID+"/doc", map[string]any{"edits": map[string]any{}}); c != 429 {
		t.Fatalf("third edit: %d %s, want 429", c, b)
	}
	_ = csrf
}

func TestPlanStaleDraftingSweptOnGet(t *testing.T) {
	e := newPlanEnv(t, true)
	pv := e.mustCreate(t, "alice")
	owner := "token:alice"
	if err := e.st.TransitionPlan(context.Background(), owner, pv.ID, store.PlanReviewing, store.PlanDrafting, nil); err != nil {
		t.Fatal(err)
	}
	if g := e.get(t, "alice", pv.ID); g.State != "drafting" {
		t.Fatalf("a recent drafting plan must stay: %s", g.State)
	}
	e.st.SetClock(func() time.Time { return time.Now().Add(6 * time.Minute) })
	if g := e.get(t, "alice", pv.ID); g.State != "reviewing" {
		t.Fatalf("a stale drafting plan with a document must go back to reviewing: %s", g.State)
	}
}

func TestPlanInstructionEndpointIsDeterministic(t *testing.T) {
	e := newPlanEnv(t, true)
	pv := e.mustCreate(t, "")
	var first string
	for i := 0; i < 2; i++ {
		c, b := e.do(t, "", "GET", "/api/v1/plans/"+pv.ID+"/slices/s2/instruction", nil)
		if c != 200 {
			t.Fatalf("%d %s", c, b)
		}
		var out struct {
			Instruction string `json:"instruction"`
		}
		if json.Unmarshal(b, &out) != nil || !strings.Contains(out.Instruction, "do the second thing") || strings.Contains(out.Instruction, "do the first thing") {
			t.Fatalf("%s", b)
		}
		if i == 0 {
			first = out.Instruction
		} else if out.Instruction != first {
			t.Fatal("not deterministic")
		}
	}
	if c, _ := e.do(t, "", "GET", "/api/v1/plans/"+pv.ID+"/slices/s9/instruction", nil); c != 404 {
		t.Fatalf("unknown slice: %d, want 404", c)
	}
}

func TestPlanLedgerEventHasNoContent(t *testing.T) {
	e := newPlanEnv(t, true)
	pv := e.mustCreate(t, "")
	if c, b := e.round(t, "", pv, map[string]any{"note": "NOTE-SENTINEL-77"}); c != 200 {
		t.Fatalf("%d %s", c, b)
	}
	var all string
	_ = filepath.Walk(e.home, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() && strings.HasSuffix(p, ".jsonl") {
			b, _ := os.ReadFile(p)
			all += string(b)
		}
		return nil
	})
	if !strings.Contains(all, `"plan"`) || !strings.Contains(all, pv.ID) {
		t.Fatalf("no plan event in the ledger: %q", all)
	}
	for _, leak := range []string{"NOTE-SENTINEL-77", "add a health check", "do the first thing", "Which?"} {
		if strings.Contains(all, leak) {
			t.Fatalf("the ledger holds content: %q", leak)
		}
	}
}

// Review I1: the AI call is paid for; if the browser leaves (the console aborts the fetch on navigation) the
// result must still be saved, not dropped and left to the stale-drafting sweep.
func TestPlanRoundResultSurvivesBrowserLeaving(t *testing.T) {
	e := newPlanEnv(t, true)
	pv := e.mustCreate(t, "")
	c, b := e.do(t, "", "POST", "/api/v1/refine/preview", map[string]string{"repo": e.repo, "text": pv.Requirement})
	var p previewOut
	if c != 200 || json.Unmarshal(b, &p) != nil {
		t.Fatalf("preview %d %s", c, b)
	}
	e.fb.planGate = make(chan struct{})
	e.fb.planStarted = make(chan struct{}, 4)
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", "http://orchd/api/v1/plans/"+pv.ID+"/round", strings.NewReader(jsonBody(map[string]any{"selection_id": p.SelectionID})))
	errc := make(chan error, 1)
	go func() {
		resp, err := e.client.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		errc <- err
	}()
	select {
	case <-e.fb.planStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("the round never reached the broker")
	}
	cancel() // the browser leaves
	<-errc
	time.Sleep(50 * time.Millisecond) // let the server see the cancellation
	close(e.fb.planGate)
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := e.get(t, "", pv.ID)
		if got.State == "reviewing" && got.Round == 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("state %s round %d: the paid result was dropped", got.State, got.Round)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
