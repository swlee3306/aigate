package broker

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

const goodPlanDoc = `{"summary":"Add a health endpoint.","items":[{"id":"","title":"Handler","description":"GET /healthz","files":["main.go"]}],"questions":[{"id":"","text":"Which path?"}],"out_of_scope":["auth"],"slices":[{"id":"","title":"Add handler","instruction":"Add GET /healthz returning 200 with a test.","depends_on":[],"est_files":2,"est_lines":40,"notes":""}]}`

func (r *refineEnv) planArgs() map[string]any {
	a := r.args()
	a["prior"] = nil
	a["answers"] = []map[string]string{}
	a["note"] = ""
	return a
}

func (r *refineEnv) planCall(t *testing.T, args any) (map[string]any, *OpError) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	h, ok := r.srv.Handlers["plan"]
	if !ok {
		t.Fatal("no plan handler registered")
	}
	res, oerr := h(context.Background(), raw)
	if oerr != nil {
		return nil, oerr
	}
	b, _ := json.Marshal(res)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m, nil
}

func TestPlanRefusesUnlistedRepo(t *testing.T) {
	fake := newFakeHTTP(t, okHandler(goodPlanDoc, 10, 10))
	r := newRefineEnv(t, fake, nil)
	a := r.planArgs()
	a["repo"] = "/etc"
	_, oerr := r.planCall(t, a)
	wantCode(t, oerr, "repo_not_allowed")
	if fake.Hits() != 0 {
		t.Fatalf("the model was called %d times for a repo that is not allowed", fake.Hits())
	}
	res, oerr := r.planCall(t, r.planArgs())
	if oerr != nil {
		t.Fatalf("allowed repo refused: %s", oerr.Code)
	}
	if _, ok := res["doc"]; !ok {
		t.Fatalf("no doc in %v", res)
	}
}

func TestPlanRefusesSecretInPriorOrAnswers(t *testing.T) {
	fake := newFakeHTTP(t, okHandler(goodPlanDoc, 10, 10))
	r := newRefineEnv(t, fake, nil)
	secret := "api_key = \"abcdef0123456789abcdef\""
	withPrior := r.planArgs()
	withPrior["prior"] = map[string]any{"summary": secret, "items": []any{}, "questions": []any{}, "out_of_scope": []any{}, "slices": []any{}}
	withAnswer := r.planArgs()
	withAnswer["answers"] = []map[string]string{{"id": "q1", "text": secret}}
	withNote := r.planArgs()
	withNote["note"] = secret
	for name, a := range map[string]map[string]any{"prior": withPrior, "answer": withAnswer, "note": withNote} {
		_, oerr := r.planCall(t, a)
		if oerr == nil || oerr.Code != "looks_like_secret" {
			t.Errorf("%s: got %v, want looks_like_secret", name, oerr)
		}
	}
	if fake.Hits() != 0 {
		t.Fatalf("the model saw %d requests that held something secret-looking", fake.Hits())
	}
}

func TestPlanSharesBudgetAndRateWithRefine(t *testing.T) {
	fake := newFakeHTTP(t, func(w http.ResponseWriter, req *http.Request) {
		io.Copy(io.Discard, req.Body)
		w.Header().Set("Content-Type", "application/json")
		// always the refine-shaped answer: valid for refine, not a plan document for plan
		io.WriteString(w, respBody(goodPlan, 1, 1))
	})
	r := newRefineEnv(t, fake, func(e *testEnv, t *testing.T) { e.set(t, []string{"limits", "refine_per_hour"}, 2) })
	if _, oerr := r.call(t, r.args()); oerr != nil { // one refine call uses one slot
		t.Fatalf("refine: %s", oerr.Code)
	}
	// the second slot goes to a plan call (its answer is not a valid plan document: that is
	// bad_plan, but the call happened and the slot is spent)
	_, oerr := r.planCall(t, r.planArgs())
	wantCode(t, oerr, "bad_plan")
	_, oerr = r.planCall(t, r.planArgs())
	wantCode(t, oerr, "rate_limited")
	_, oerr = r.call(t, r.args())
	wantCode(t, oerr, "rate_limited")
	if fake.Hits() != 2 {
		t.Fatalf("hits=%d, want 2", fake.Hits())
	}
}

func TestPlanBadAIOutputIsBadPlan(t *testing.T) {
	slice := func(id, deps string) string {
		return `{"id":"` + id + `","title":"t","instruction":"i","depends_on":[` + deps + `],"est_files":1,"est_lines":1,"notes":""}`
	}
	many := []string{}
	for i := 0; i < 13; i++ {
		many = append(many, slice("", ""))
	}
	pre := `{"summary":"s","items":[],"questions":[],"out_of_scope":[],"slices":[`
	bodies := map[string]string{
		"cycle":                          pre + slice("s1", `"s2"`) + "," + slice("s2", `"s1"`) + `]}`,
		"13 slices":                      pre + strings.Join(many, ",") + `]}`,
		"unknown field":                  `{"summary":"s","items":[],"questions":[],"out_of_scope":[],"slices":[],"extra":1}`,
		"no slices":                      `{"summary":"s","items":[],"questions":[],"out_of_scope":[],"slices":[]}`,
		"empty summary":                  `{"summary":"","items":[],"questions":[],"out_of_scope":[],"slices":[` + slice("", "") + `]}`,
		"malformed id":                   pre + slice("x9", "") + `]}`,
		"dependency on an unnamed slice": pre + slice("", `"s5"`) + `]}`,
		"not json":                       `plain words`,
		"unsafe file not sent":           `{"summary":"s","items":[{"id":"","title":"t","description":"","files":["../other.go"]}],"questions":[],"out_of_scope":[],"slices":[` + slice("", "") + `]}`,
	}
	for name, body := range bodies {
		fake := newFakeHTTP(t, okHandler(body, 10, 10))
		r := newRefineEnv(t, fake, nil)
		_, oerr := r.planCall(t, r.planArgs())
		if oerr == nil || oerr.Code != "bad_plan" {
			t.Errorf("%s: got %v, want bad_plan", name, oerr)
		}
	}
}

func TestPlanKeepsPriorIDs(t *testing.T) {
	prior := map[string]any{
		"summary": "old", "items": []map[string]any{{"id": "i1", "title": "Handler", "description": "d", "files": []string{"main.go"}, "checked": false, "edited": true, "comment": "mine"}},
		"questions": []any{}, "out_of_scope": []any{},
		"slices": []map[string]any{{"id": "s1", "title": "Add handler", "instruction": "x", "depends_on": []string{}, "est_files": 1, "est_lines": 1, "notes": "", "edited": false}},
	}
	reply := `{"summary":"new","items":[{"id":"i1","title":"Handler v2","description":"d","files":["main.go"]},{"id":"","title":"Docs","description":"","files":[]}],"questions":[],"out_of_scope":[],"slices":[{"id":"s1","title":"Add handler","instruction":"y","depends_on":[],"est_files":1,"est_lines":1,"notes":""},{"id":"","title":"Docs","instruction":"z","depends_on":["s1"],"est_files":1,"est_lines":5,"notes":""}]}`
	var sawPrior bool
	fake := newFakeHTTP(t, func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		sawPrior = strings.Contains(string(b), `Handler`) && strings.Contains(string(b), "mine")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, respBody(reply, 10, 10))
	})
	r := newRefineEnv(t, fake, nil)
	a := r.planArgs()
	a["prior"] = prior
	res, oerr := r.planCall(t, a)
	if oerr != nil {
		t.Fatalf("plan: %s", oerr.Code)
	}
	if !sawPrior {
		t.Error("the previous document did not reach the model")
	}
	doc := res["doc"].(map[string]any)
	items := doc["items"].([]any)
	if items[0].(map[string]any)["id"] != "i1" || items[1].(map[string]any)["id"] != "i2" {
		t.Errorf("item ids = %v, want i1 kept and i2 assigned", items)
	}
	sl := doc["slices"].([]any)
	if sl[1].(map[string]any)["id"] != "s2" {
		t.Errorf("slice ids = %v", sl)
	}
	if res["usage"].(map[string]any)["input_tokens"].(float64) != 10 {
		t.Errorf("usage = %v", res["usage"])
	}
}

func TestPlanOpIsInAllowlistAndTimeout(t *testing.T) {
	r := newRefineEnv(t, nil, nil)
	if _, ok := r.srv.Handlers["plan"]; !ok {
		t.Fatal("plan is not a registered op")
	}
	if d := defaultOpTimeouts["plan"]; d < defaultOpTimeouts["refine"] {
		t.Fatalf("plan timeout %v must be at least refine's %v (a plan answer is longer)", d, defaultOpTimeouts["refine"])
	}
}

func TestPlanArgumentBounds(t *testing.T) {
	fake := newFakeHTTP(t, okHandler(goodPlanDoc, 10, 10))
	r := newRefineEnv(t, fake, nil)
	cases := map[string]func(a map[string]any){
		"11 answers": func(a map[string]any) {
			x := []map[string]string{}
			for i := 0; i < 11; i++ {
				x = append(x, map[string]string{"id": "q1", "text": "a"})
			}
			a["answers"] = x
		},
		"long answer": func(a map[string]any) {
			a["answers"] = []map[string]string{{"id": "q1", "text": strings.Repeat("a", 501)}}
		},
		"bad answer id":       func(a map[string]any) { a["answers"] = []map[string]string{{"id": "../x", "text": "a"}} },
		"long note":           func(a map[string]any) { a["note"] = strings.Repeat("n", 501) },
		"control in note":     func(a map[string]any) { a["note"] = "a\x07b" },
		"prior unknown field": func(a map[string]any) { a["prior"] = map[string]any{"summary": "s", "nope": 1} },
	}
	for name, mut := range cases {
		a := r.planArgs()
		mut(a)
		if _, oerr := r.planCall(t, a); oerr == nil || (oerr.Code != "bad_request" && oerr.Code != "too_large") {
			t.Errorf("%s: got %v, want bad_request or too_large", name, oerr)
		}
	}
	if fake.Hits() != 0 {
		t.Fatalf("the model was called %d times for refused arguments", fake.Hits())
	}
}
