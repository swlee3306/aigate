package broker

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// docs/39: post_review (a CLI reviewer's opinion, no model call here). Same
// fakes as review_mr's (review_test.go).

func (e *revEnv) postArgs(id string, iid int64, reviewer string, opinion string) map[string]any {
	return map[string]any{
		"repo": e.root + "/" + id, "task": 12, "iid": iid, "head": revHead, "reviewer": reviewer, "diff": revDiff,
		"files": []map[string]any{{"path": "main.go"}, {"path": "README.md"}}, "omitted_files": 0, "truncated": false,
		"opinion": json.RawMessage(opinion),
	}
}

func (e *revEnv) wantPost(args map[string]any, code string) {
	e.t.Helper()
	res, oe := e.do("post_review", args)
	if codeOf(oe) != code {
		e.t.Fatalf("post_review: code %q, want %q", codeOf(oe), code)
	}
	if code == "" {
		b, _ := json.Marshal(res)
		// docs/69: the answer also carries how many "주의" remarks the comment holds
		var resp struct {
			Posted bool `json:"posted"`
			Warns  *int `json:"warns"`
		}
		if json.Unmarshal(b, &resp) != nil || !resp.Posted || resp.Warns == nil || *resp.Warns < 0 || *resp.Warns > 5 {
			e.t.Fatalf("response %s", b)
		}
		return
	}
	if _, ok := fixedMessages[code]; !ok {
		e.t.Fatalf("code %s is not registered", code)
	}
}

func cliWantBody(reviewer, name string, truncated string) string {
	return "<!-- orch-ai-review task:12 head:" + revHead + " reviewer:" + reviewer + " -->\n" +
		"### AI 리뷰 의견 — " + name + " (참고용)\n" +
		name + "가 변경 내용만 보고 쓴 의견입니다. 틀릴 수 있고 게이트 판정과는 무관합니다.\n\n" +
		"헬스 체크 함수를 추가한 작은 변경입니다.\n\n" +
		"- 참고 `main.go`: 함수가 아직 어디서도 호출되지 않습니다.\n" +
		"  - 근거: `+func healthz() {}`\n" +
		"- 주의 `README.md`: 문서에 새 경로 설명이 없습니다.\n" +
		"  - 근거: `GET /healthz returns ok_status`\n" + truncated
}

func TestPostReviewPostsExactCommentPerReviewer(t *testing.T) {
	// no OpenAI key and no budget: post_review needs neither
	e := newRev(t, func(te *testEnv, t *testing.T) { te.set(t, []string{"limits", "weekly_budget_usd"}, 0.000001) })
	if err := os.Remove(e.e.KeyFile); err != nil {
		t.Fatal(err)
	}
	e.wantPost(e.postArgs("webapp-local", 41, "claude", revOpinion), "")
	if len(e.sGH.posted) != 1 || e.sGH.posted[0] != cliWantBody("claude", "Claude", "") {
		t.Fatalf("comment\n%q\nwant\n%q", e.sGH.posted, cliWantBody("claude", "Claude", ""))
	}
	wantShapes(t, "github", e.ghSeen(),
		"GET /repos/alice/webapp", "GET /repos/alice/webapp/pulls", "GET /repos/alice/webapp/issues/41/comments",
		"GET /repos/alice/webapp/pulls", "GET /repos/alice/webapp/issues/41/comments", "POST /repos/alice/webapp/issues/41/comments")
	for _, r := range e.ghSeen() {
		if !githubAllowed(r.Method, r.Path, r.Query) {
			t.Fatalf("off-list request %s %s?%s", r.Method, r.Path, r.RawQuery)
		}
	}
	// codex on the same PR is its own comment; claude again is a duplicate
	e.wantPost(e.postArgs("webapp-local", 41, "codex", revOpinion), "")
	e.wantPost(e.postArgs("webapp-local", 41, "claude", revOpinion), "already_posted")
	if len(e.sGH.posted) != 2 || e.sGH.posted[1] != cliWantBody("codex", "Codex", "") {
		t.Fatalf("codex comment %q", e.sGH.posted)
	}
	// GitLab, truncated
	a := e.postArgs("glproj", 7, "codex", revOpinion)
	a["truncated"], a["omitted_files"] = true, 3
	e.wantPost(a, "")
	want := cliWantBody("codex", "Codex", "\n변경이 커서 2개 파일만 검토했고 3개는 보지 않았습니다.\n")
	if len(e.sGL.posted) != 1 || e.sGL.posted[0] != want {
		t.Fatalf("note\n%q\nwant\n%q", e.sGL.posted, want)
	}
	if e.aiHits() != 0 {
		t.Fatalf("post_review called the model %d times", e.aiHits())
	}
}

func TestPostReviewMarkersPerReviewer(t *testing.T) {
	legacy := "<!-- orch-ai-review task:12 head:" + revHead + " -->"
	// the docs/38 marker is OpenAI's: it does not stop claude or codex ...
	e := newRev(t, nil)
	e.sGH.comments = []string{legacy, reviewMarker(12, revHead, reviewerOpenAI)}
	e.wantPost(e.postArgs("webapp-local", 41, "claude", revOpinion), "")
	e.wantPost(e.postArgs("webapp-local", 41, "codex", revOpinion), "")
	// ... and claude's or codex's marker does not stop OpenAI
	r := newRev(t, nil)
	r.sGH.comments = []string{reviewMarker(12, revHead, reviewerClaude), reviewMarker(12, revHead, reviewerCodex)}
	r.wantReview(r.args("webapp-local", 41), "")
	if r.aiHits() != 1 || len(r.sGH.posted) != 1 {
		t.Fatalf("openai after cli markers: ai %d posted %d", r.aiHits(), len(r.sGH.posted))
	}
	// a legacy marker alone stops OpenAI (before the model)
	o := newRev(t, nil)
	o.sGH.comments = []string{legacy + "\nold"}
	o.wantReview(o.args("webapp-local", 41), "already_posted")
	if o.aiHits() != 0 {
		t.Fatal("model called despite the legacy marker")
	}
}

func TestPostReviewRefusalsPostNothing(t *testing.T) {
	e := newRev(t, nil)
	// unknown reviewers, openai included (openai is review_mr's)
	for _, r := range []string{"openai", "OpenAI", "Claude", "gpt", "", "claude ", "codex\n", "claude,codex"} {
		e.wantPost(e.postArgs("webapp-local", 41, r, revOpinion), "bad_request")
	}
	// strict args: no request text, no unknown key; the diff (docs/40) is
	// required and checked like review_mr's
	for name, mod := range map[string]func(a map[string]any){
		"prompt key":       func(a map[string]any) { a["prompt"] = "Add healthz" },
		"summary key":      func(a map[string]any) { a["summary"] = "x" },
		"missing diff":     func(a map[string]any) { delete(a, "diff") },
		"empty diff":       func(a map[string]any) { a["diff"] = "" },
		"NUL in diff":      func(a map[string]any) { a["diff"] = revDiff + "\x00" },
		"diff case":        func(a map[string]any) { a["Diff"] = a["diff"]; delete(a, "diff") },
		"actor key":        func(a map[string]any) { a["actor"] = "user:alice" },
		"missing reviewer": func(a map[string]any) { delete(a, "reviewer") },
		"missing opinion":  func(a map[string]any) { delete(a, "opinion") },
		"truncated":        func(a map[string]any) { a["truncated"] = true },
		"no files":         func(a map[string]any) { a["files"] = []map[string]any{} },
		"file extra key":   func(a map[string]any) { a["files"] = []map[string]any{{"path": "a.go", "x": 1}} },
		"short head":       func(a map[string]any) { a["head"] = "abc" },
	} {
		a := e.postArgs("webapp-local", 41, "claude", revOpinion)
		mod(a)
		if _, oe := e.do("post_review", a); codeOf(oe) != "bad_request" {
			t.Fatalf("%s: %v", name, codeOf(oe))
		}
	}
	// wrong shape of the opinion
	for _, bad := range []string{
		`{"summary":"s","findings":[],"extra":1}`, `{"summary":"","findings":[]}`, `{"findings":[]}`, `[]`, `"text"`, `null`,
		`{"summary":"s","findings":[{"severity":"error","path":"main.go","note":"n","evidence":"package main"}]}`,
		`{"summary":"s","findings":[{"severity":"info","path":"main.go","note":"n"}]}`, // docs/40: no evidence
		`{"summary":"` + strings.Repeat("가", maxReviewSummary+1) + `","findings":[]}`,
	} {
		e.wantPost(e.postArgs("webapp-local", 41, "claude", bad), "bad_review")
	}
	// the diff: too large, secret-shaped
	a := e.postArgs("webapp-local", 41, "claude", revOpinion)
	a["diff"] = strings.Repeat("x", maxReviewDiffBytes+1)
	e.wantPost(a, "too_large")
	a = e.postArgs("webapp-local", 41, "claude", revOpinion)
	a["diff"] = revDiff + "+key := \"AKIAABCDEFGHIJKLMNOP\"\n"
	e.wantPost(a, "looks_like_secret")
	// a secret-shaped opinion or path is never posted
	e.wantPost(e.postArgs("webapp-local", 41, "codex", `{"summary":"키는 AKIAABCDEFGHIJKLMNOP 입니다.","findings":[]}`), "looks_like_secret")
	a = e.postArgs("webapp-local", 41, "codex", revOpinion)
	a["files"] = []map[string]any{{"path": "ghp_abcdefghijklmnopqrstuvwxyz0123.txt"}}
	e.wantPost(a, "looks_like_secret")
	a = e.postArgs("webapp-local", 41, "codex", revOpinion)
	a["files"] = []map[string]any{{"path": "../x.go"}}
	e.wantPost(a, "bad_file")
	e.row("plain", "", &RemoteLink{Path: "grp/x"})
	e.wantPost(e.postArgs("plain", 41, "claude", revOpinion), "repo_not_mapped")
	if e.posts() != 0 || e.aiHits() != 0 {
		t.Fatalf("posts %d ai %d", e.posts(), e.aiHits())
	}
	// the PR is not ours / moved on
	for name, mod := range map[string]func(s *revSide){
		"other number": func(s *revSide) { s.num = 42 },
		"other head":   func(s *revSide) { s.sha = strings.Repeat("b", 40) },
		"not draft":    func(s *revSide) { s.draft = false },
		"no open PR":   func(s *revSide) { s.none = true },
	} {
		p := newRev(t, nil)
		mod(p.sGL)
		p.wantPost(p.postArgs("glproj", 7, "claude", revOpinion), "pr_mismatch")
		if p.posts() != 0 {
			t.Fatalf("%s: posted", name)
		}
	}
}

func TestPostReviewSanitizesTheOpinion(t *testing.T) {
	e := newRev(t, nil)
	op := `{"summary":"요약 https://evil.example @alice #12 <b>x</b> rate > 1 &lt;i&gt; ` + "`c`" + ` [l](javascript:x)","findings":[` +
		`{"severity":"warn","path":"main.go","note":"주의 www.evil.example @org/team GH-3","evidence":"package main"},` +
		`{"severity":"info","path":"other.go","note":"보내지 않은 파일","evidence":"package main"}]}`
	e.wantPost(e.postArgs("webapp-local", 41, "claude", op), "")
	body := e.sGH.posted[0]
	rest := body[strings.Index(body, "\n")+1:]
	rest = strings.Replace(rest, "### AI 리뷰 의견 — Claude (참고용)\n", "", 1)
	rest = strings.ReplaceAll(rest, "`main.go`", "")
	rest = strings.Replace(rest, "  - 근거: `package main`\n", "", 1) // the evidence code span
	for _, bad := range []string{"://", "www.", "@", "#", "<", ">", "`", "](", "other.go", "GH-3"} {
		if strings.Contains(rest, bad) {
			t.Fatalf("%q survived in %q", bad, body)
		}
	}
	// "<" and ">" reach the comment as our two entities only: the model's own
	// "&lt;i&gt;" lost its "&" (it is plain "lt;igt;" text now)
	if !strings.Contains(rest, "요약 https evil.example alice 12 &lt;b&gt;x&lt;/b&gt; rate &gt; 1 lt;igt; c l(javascript:x)\n") ||
		strings.Count(rest, "&") != 5 || strings.Count(rest, "&lt;") != 2 || strings.Count(rest, "&gt;") != 3 {
		t.Fatalf("summary entities wrong in %q", body)
	}
}

func TestPostReviewSharesTheHourlyLimit(t *testing.T) {
	e := newRev(t, func(te *testEnv, t *testing.T) { te.set(t, []string{"limits", "review_mr_per_hour"}, 2) })
	e.wantPost(e.postArgs("webapp-local", 41, "claude", revOpinion), "")
	e.wantPost(e.postArgs("webapp-local", 41, "codex", revOpinion), "")
	e.sGH.comments = nil
	e.wantPost(e.postArgs("webapp-local", 41, "claude", revOpinion), "rate_limited")
	e.wantReview(e.args("webapp-local", 41), "rate_limited")
	if e.aiHits() != 0 || len(e.sGH.posted) != 2 {
		t.Fatalf("ai %d posted %d", e.aiHits(), len(e.sGH.posted))
	}
}

// A CLI reviewer's post_review does not wait for review_mr's model call:
// the check+post lock is per reviewer (the markers differ by reviewer).
func TestPostReviewDoesNotWaitForTheOpenAIModel(t *testing.T) {
	e := newRev(t, nil)
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release) // a failure below must not leave the model handler blocked
	e.mu.Lock()
	e.aiGate = gate
	e.mu.Unlock()
	done := make(chan *OpError, 1)
	go func() {
		_, oe := e.do("review_mr", e.args("webapp-local", 41))
		done <- oe
	}()
	for i := 0; e.aiHits() == 0 && i < 500; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if e.aiHits() != 1 {
		t.Fatal("the model was not called")
	}
	start := time.Now()
	e.wantPost(e.postArgs("webapp-local", 41, "claude", revOpinion), "")
	if time.Since(start) > 5*time.Second {
		t.Fatalf("post_review waited %v", time.Since(start))
	}
	release()
	if oe := <-done; oe != nil {
		t.Fatalf("review_mr: %s", oe.Code)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.sGH.posted) != 2 || !strings.Contains(e.sGH.posted[0], "reviewer:claude") || !strings.Contains(e.sGH.posted[1], "reviewer:openai") {
		t.Fatalf("posted %q", e.sGH.posted)
	}
}
