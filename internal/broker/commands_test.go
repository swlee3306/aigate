package broker

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// docs/45: list_commands (PR comment commands, `/orch review`), the optional
// `request` of review_mr/post_review and the C-D6 rule that orch never writes
// a command line. Fakes: review_test.go's (revEnv) with an override that
// serves comments WITH their id and author.

// cmdCanary is a recognisable string inside a comment's non-command text: it
// must never appear in a response or a log line.
const cmdCanary = "CANARY-CMD-TEXT-7f3a"

// revHeadJSON is the "head" field of a list_commands answer (docs/46).
const revHeadJSON = `"head":"` + revHead + `"`

type cmdComment struct {
	id     int64
	author string
	body   string
	system bool
}

type cmdEnv struct {
	*revEnv
	ghC, glC []cmdComment
	glIDs    map[string]int64 // docs/50: GitLab note author -> author.id (absent: no id in the note)
}

// newCmd: revEnv with pr_commands.authors (nil: no section at all).
func newCmd(t *testing.T, authors []string, more map[string]any) *cmdEnv {
	t.Helper()
	e := newRev(t, func(te *testEnv, t *testing.T) {
		if authors != nil {
			sec := map[string]any{"authors": authors}
			for k, v := range more {
				sec[k] = v
			}
			te.set(t, []string{"pr_commands"}, sec)
		}
	})
	c := &cmdEnv{revEnv: e}
	e.gh.mu.Lock()
	e.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/repos/alice/webapp/issues/") && strings.HasSuffix(r.URL.Path, "/comments") {
			c.serve(w, r, false)
			return true
		}
		return e.serveGH(w, r)
	}
	e.gh.mu.Unlock()
	e.gl.mu.Lock()
	e.gl.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "GET" && strings.HasPrefix(r.URL.EscapedPath(), "/api/v4/projects/21/merge_requests/") && strings.HasSuffix(r.URL.Path, "/notes") {
			c.serve(w, r, true)
			return true
		}
		return e.serveGL(w, r)
	}
	e.gl.mu.Unlock()
	return c
}

func (c *cmdEnv) serve(w http.ResponseWriter, r *http.Request, gitlab bool) {
	if r.URL.Query().Get("page") != "1" {
		io.WriteString(w, `[]`)
		return
	}
	c.mu.Lock()
	list, ids := c.ghC, c.glIDs
	if gitlab {
		list = c.glC
	}
	c.mu.Unlock()
	var parts []string
	for _, cm := range list {
		var m map[string]any
		if gitlab {
			au := map[string]any{"username": cm.author}
			if id, ok := ids[cm.author]; ok {
				au["id"] = id
			}
			m = map[string]any{"id": cm.id, "body": cm.body, "system": cm.system, "author": au}
		} else {
			m = map[string]any{"id": cm.id, "body": cm.body, "user": map[string]any{"login": cm.author, "type": "User"}}
		}
		b, _ := json.Marshal(m)
		parts = append(parts, string(b))
	}
	io.WriteString(w, "["+strings.Join(parts, ",")+"]")
}

func (c *cmdEnv) listArgs(id string, iid int64) map[string]any {
	return map[string]any{"repo": c.root + "/" + id, "task": 12, "iid": iid, "head": revHead}
}

// list calls list_commands through the socket and returns the raw reply.
func (c *cmdEnv) list(args map[string]any) (reply, string) {
	c.t.Helper()
	b, _ := json.Marshal(map[string]any{"v": 1, "op": "list_commands", "args": args})
	r, raw := call(c.t, c.sock, string(b))
	return r, string(raw)
}

func (c *cmdEnv) wantList(args map[string]any, want string) {
	c.t.Helper()
	r, raw := c.list(args)
	if !r.OK || string(r.Result) != want {
		c.t.Fatalf("list_commands: %s\nwant result %s", raw, want)
	}
}

func TestCommandGrammar(t *testing.T) {
	cases := []struct {
		body     string
		reviewer string
		found    bool
	}{
		{"/orch review", "", true},
		{"/orch review openai", "openai", true},
		{"/orch review claude", "claude", true},
		{"/orch review codex", "codex", true},
		{"  /orch review  ", "", true},
		{"/orch review codex\t", "codex", true},
		{"   /orch review", "", true},       // up to three spaces is still a paragraph line
		{"    /orch review", "", false},     // four spaces: an indented code block
		{"\t/orch review codex", "", false}, // a tab: an indented code block
		{"text\n\n    /orch review\n\n/orch review claude", "claude", true},
		{"/orch review\r\n", "", true},
		{"고쳐 주세요\n/orch review\n감사합니다", "", true},
		{"/orch review claude\n/orch review codex", "claude", true}, // first line only
		{"/orch review gpt\n/orch review codex", "codex", true},     // the first line that IS a command
		{"/Orch review", "", false},
		{"/orch Review", "", false},
		{"/ORCH REVIEW", "", false},
		{"/orch review Claude", "", false},
		{"/orch  review", "", false},
		{"/orch review  claude", "", false},
		{"/orch review claude codex", "", false},
		{"/orch review please", "", false},
		{"/orch reviewclaude", "", false},
		{"/orch review!", "", false},
		{"please /orch review", "", false},
		{"/orch review, thanks", "", false},
		{"/orch revise fix it", "", false}, // a revise (docs/46), not a review: findCommand is review-only
		{"/orch merge", "", false},
		{"`/orch review`", "", false},
		{"> /orch review", "", false},
		{">/orch review", "", false},
		{"```\n/orch review\n```", "", false},
		{"~~~\n/orch review\n~~~", "", false},
		{"```sh\n/orch review\n```", "", false},
		{"````\n```\n/orch review\n````", "", false}, // a shorter fence does not close
		{"```\n/orch review", "", false},             // unclosed fence runs to the end
		{"```\nx\n```\n/orch review codex", "codex", true},
		{"/orch review\u00a0", "", false},
		{"/orch\treview", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		r, ok := findCommand(c.body)
		if ok != c.found || r != c.reviewer {
			t.Errorf("%q: got (%q, %v) want (%q, %v)", c.body, r, ok, c.reviewer, c.found)
		}
	}
}

func TestListCommandsGitHubReturnsOnlyStructuredValues(t *testing.T) {
	c := newCmd(t, []string{"alice", "bob"}, nil)
	marker := reviewMarker(12, revHead, reviewerOpenAI)
	c.ghC = []cmdComment{
		{1, "alice", "이 부분 다시 봐 주세요 " + cmdCanary + "\n/orch review\n" + cmdCanary, false},
		{2, "mallory", "/orch review codex\n" + cmdCanary, false},                  // not an author
		{3, "alice", marker + "\n/orch review\n" + cmdCanary, false},               // an orch comment
		{4, "alice", "```\n/orch review\n```\n" + cmdCanary, false},                // code block
		{5, "bob", "> /orch review\n" + cmdCanary, false},                          // quote
		{6, "bob", cmdCanary + "\n/orch review claude\n/orch review codex", false}, // first line only
		{7, "ALICE", "  /orch review codex  \r\n" + cmdCanary, false},              // login case, spaces
		{8, "alice", "/orch review gpt " + cmdCanary, false},                       // not the grammar
	}
	c.wantList(c.listArgs("webapp-local", 41),
		`{"commands":[{"comment_id":7,"author":"ALICE","reviewer":"codex","command":"review"},{"comment_id":6,"author":"bob","reviewer":"claude","command":"review"},{"comment_id":1,"author":"alice","reviewer":"","command":"review"}],`+revHeadJSON+`}`)
	_, raw := c.list(c.listArgs("webapp-local", 41))
	if strings.Contains(raw, cmdCanary) || strings.Contains(raw, "mallory") {
		t.Fatalf("reply carries comment text: %s", raw)
	}
	if strings.Contains(c.logs.String(), cmdCanary) || strings.Contains(c.logs.String(), "/orch") {
		t.Fatalf("log carries comment text: %s", c.logs.String())
	}
	wantShapes(t, "github", c.ghSeen(),
		"GET /repos/alice/webapp", "GET /repos/alice/webapp/pulls", "GET /repos/alice/webapp/issues/41/comments",
		"GET /repos/alice/webapp", "GET /repos/alice/webapp/pulls", "GET /repos/alice/webapp/issues/41/comments")
	for _, r := range c.ghSeen() {
		if !githubAllowed(r.Method, r.Path, r.Query) {
			t.Fatalf("off-list request %s %s?%s", r.Method, r.Path, r.RawQuery)
		}
	}
	if c.posts() != 0 || c.aiHits() != 0 {
		t.Fatal("list_commands posted or called the model")
	}
}

func TestListCommandsAtMostFiveNewestFirst(t *testing.T) {
	c := newCmd(t, []string{"alice"}, nil)
	for i := int64(1); i <= 8; i++ {
		c.ghC = append(c.ghC, cmdComment{i * 10, "alice", "/orch review", false})
	}
	c.ghC = append(c.ghC, cmdComment{10, "alice", "/orch review codex", false}) // a repeated id counts once
	c.wantList(c.listArgs("webapp-local", 41), `{"commands":[`+
		`{"comment_id":80,"author":"alice","reviewer":"","command":"review"},{"comment_id":70,"author":"alice","reviewer":"","command":"review"},`+
		`{"comment_id":60,"author":"alice","reviewer":"","command":"review"},{"comment_id":50,"author":"alice","reviewer":"","command":"review"},`+
		`{"comment_id":40,"author":"alice","reviewer":"","command":"review"}],`+revHeadJSON+`}`)
}

func TestListCommandsInertWithoutAuthors(t *testing.T) {
	for name, authors := range map[string][]string{"no section": nil, "empty list": {}} {
		c := newCmd(t, authors, nil)
		c.ghC = []cmdComment{{1, "alice", "/orch review", false}}
		c.wantList(c.listArgs("webapp-local", 41), `{"commands":[]}`)
		if len(c.ghSeen()) != 0 || c.revEnv.gl.hits() != 0 {
			t.Fatalf("%s: provider was called: %v", name, c.ghSeen())
		}
	}
}

func TestListCommandsPRChecks(t *testing.T) {
	for name, tc := range map[string]struct {
		mod  func(e *revEnv)
		code string
	}{
		"closed or merged": {func(e *revEnv) { e.sGH.none = true }, "pr_closed"},
		"new head":         {func(e *revEnv) { e.sGH.sha = strings.Repeat("c", 40) }, "pr_mismatch"},
		"undrafted":        {func(e *revEnv) { e.sGH.draft = false }, "pr_mismatch"},
		"other number":     {func(e *revEnv) { e.sGH.num = 40 }, "pr_mismatch"},
	} {
		c := newCmd(t, []string{"alice"}, nil)
		c.ghC = []cmdComment{{1, "alice", "/orch review", false}}
		c.mu.Lock()
		tc.mod(c.revEnv)
		c.mu.Unlock()
		r, raw := c.list(c.listArgs("webapp-local", 41))
		if r.OK || r.Code != tc.code {
			t.Fatalf("%s: %s", name, raw)
		}
		for _, s := range c.ghSeen() {
			if strings.HasSuffix(s.Path, "/comments") {
				t.Fatalf("%s: comments read although the PR check failed", name)
			}
		}
	}
	if _, ok := fixedMessages["pr_closed"]; !ok {
		t.Fatal("pr_closed has no fixed message")
	}
}

func TestListCommandsGitLab(t *testing.T) {
	c := newCmd(t, []string{"carol"}, nil)
	c.glC = []cmdComment{
		{11, "carol", "/orch review openai\n" + cmdCanary, false},
		{12, "carol", "/orch review", true}, // a system note
		{13, "dave", "/orch review", false},
	}
	c.wantList(c.listArgs("glproj", 7), `{"commands":[{"comment_id":11,"author":"carol","reviewer":"openai","command":"review"}],`+revHeadJSON+`}`)
}

func TestListCommandsStrictArgsAndLimit(t *testing.T) {
	c := newCmd(t, []string{"alice"}, map[string]any{"list_per_hour": 2})
	for name, mod := range map[string]func(a map[string]any){
		"body key":     func(a map[string]any) { a["body"] = "x" },
		"reviewer key": func(a map[string]any) { a["reviewer"] = "codex" },
		"no head":      func(a map[string]any) { delete(a, "head") },
		"short head":   func(a map[string]any) { a["head"] = "abc" },
		"task 0":       func(a map[string]any) { a["task"] = 0 },
		"iid 0":        func(a map[string]any) { a["iid"] = 0 },
		"task string":  func(a map[string]any) { a["task"] = "12" },
		"Repo case":    func(a map[string]any) { a["Repo"] = a["repo"]; delete(a, "repo") },
	} {
		a := c.listArgs("webapp-local", 41)
		mod(a)
		if r, raw := c.list(a); r.Code != "bad_request" {
			t.Fatalf("%s: %s", name, raw)
		}
	}
	if r, raw := c.list(c.listArgs("nowhere", 41)); r.Code != "repo_not_mapped" {
		t.Fatalf("unmapped: %s", raw)
	}
	if len(c.ghSeen()) != 0 {
		t.Fatal("a refused request reached GitHub")
	}
	c.wantList(c.listArgs("webapp-local", 41), `{"commands":[],`+revHeadJSON+`}`)
	c.wantList(c.listArgs("webapp-local", 41), `{"commands":[],`+revHeadJSON+`}`)
	if r, raw := c.list(c.listArgs("webapp-local", 41)); r.Code != "rate_limited" {
		t.Fatalf("third call: %s", raw)
	}
}

func TestPRCommandsConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		sec any
		ok  bool
	}{
		"absent":             {nil, true},
		"authors":            {map[string]any{"authors": []string{"alice", "Bob-2", "team.user_x"}}, true},
		"empty authors":      {map[string]any{"authors": []string{}}, true},
		"limit":              {map[string]any{"authors": []string{"alice"}, "list_per_hour": 60}, true},
		"limit 0":            {map[string]any{"authors": []string{"alice"}, "list_per_hour": 0}, false},
		"negative limit":     {map[string]any{"authors": []string{"alice"}, "list_per_hour": -1}, false},
		"space in login":     {map[string]any{"authors": []string{"a b"}}, false},
		"empty login":        {map[string]any{"authors": []string{""}}, false},
		"leading hyphen":     {map[string]any{"authors": []string{"-x"}}, false},
		"email":              {map[string]any{"authors": []string{"a@example.com"}}, false},
		"duplicate":          {map[string]any{"authors": []string{"alice", "Alice"}}, false},
		"unknown key":        {map[string]any{"authors": []string{"alice"}, "admins": []string{"x"}}, false},
		"authors not a list": {map[string]any{"authors": "alice"}, false},
	} {
		te := newTestEnv(t)
		if tc.sec != nil {
			te.set(t, []string{"pr_commands"}, tc.sec)
		}
		cfg, err := LoadConfigOpts(te.CfgPath, te.loadOpts())
		if (err == nil) != tc.ok {
			t.Fatalf("%s: err %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "alice") {
			t.Fatalf("%s: error echoes a value: %v", name, err)
		}
		if name == "authors" && (cfg.PRCommands == nil || cfg.PRCommands.ListPerHour != defaultListCommandsPerHour || !cfg.commandAuthorAllowed("bob-2")) {
			t.Fatalf("authors: %+v", cfg.PRCommands)
		}
		if name == "absent" && (cfg.PRCommands != nil || cfg.commandAuthorAllowed("alice") || cfg.listCommandsLimit() != defaultListCommandsPerHour) {
			t.Fatal("absent section is not inert")
		}
	}
}

// ---------- C-D3: the review a command asks for ----------

func reqMarker(reviewer string, req int64) string {
	return "<!-- orch-ai-review task:12 head:" + revHead + " reviewer:" + reviewer + " req:" + fmt.Sprint(req) + " -->"
}

func TestReviewRequestMarker(t *testing.T) {
	e := newRev(t, nil)
	e.setAI(modelAnswer(revOpinion))
	// the automatic review's marker and comment are unchanged
	e.wantReview(e.args("webapp-local", 41), "")
	if len(e.sGH.posted) != 1 || e.sGH.posted[0] != revWantBody(2, "") {
		t.Fatalf("automatic comment changed: %q", e.sGH.posted)
	}
	e.wantReview(e.args("webapp-local", 41), "already_posted")
	// a requested review on the same head is its own comment, once per request
	a := e.args("webapp-local", 41)
	a["request"] = 501
	e.wantReview(a, "")
	want := strings.Replace(revWantBody(2, ""), reviewMarker(12, revHead, reviewerOpenAI), reqMarker("openai", 501), 1)
	if len(e.sGH.posted) != 2 || e.sGH.posted[1] != want {
		t.Fatalf("requested comment\n%q\nwant\n%q", e.sGH.posted, want)
	}
	hits := e.aiHits()
	e.wantReview(a, "already_posted")
	if e.aiHits() != hits {
		t.Fatal("model called for a request already posted")
	}
	a["request"] = 502
	e.wantReview(a, "")
	// post_review (claude): the same rule
	p := e.postArgs("webapp-local", 41, "claude", revOpinion)
	p["request"] = 501
	e.wantPost(p, "")
	e.wantPost(p, "already_posted")
	if got := e.sGH.posted[len(e.sGH.posted)-1]; !strings.HasPrefix(got, reqMarker("claude", 501)+"\n") {
		t.Fatalf("claude request comment %q", got)
	}
	// an automatic claude review is still possible (its marker is not req's)
	e.wantPost(e.postArgs("webapp-local", 41, "claude", revOpinion), "")
	// a bad request value is refused before anything
	n := e.posts()
	for _, v := range []any{0, -1, "501", 1.5, nil, true} {
		a := e.args("webapp-local", 41)
		a["request"] = v
		e.wantReview(a, "bad_request")
		p := e.postArgs("webapp-local", 41, "codex", revOpinion)
		p["request"] = v
		e.wantPost(p, "bad_request")
	}
	if e.posts() != n {
		t.Fatal("a refused request posted")
	}
}

// ---------- C-D6 ----------

func TestNoCommandLines(t *testing.T) {
	for in, want := range map[string]string{
		"/orch review":              "review",
		"  /orch review codex":      "review codex",
		"a\n/ORCH review\nb":        "a\nreview\nb",
		"/orch/orch review":         "review",
		"\u00a0/Orch review":        "review",
		"x /orch review":            "x /orch review",
		"- 참고 `a.go`: /orch review": "- 참고 `a.go`: /orch review",
	} {
		if got := noCommandLines(in); got != want {
			t.Errorf("%q: %q want %q", in, got, want)
		}
	}
}

func TestReviewCommentNeverHasACommandLine(t *testing.T) {
	e := newRev(t, nil)
	e.setAI(modelAnswer(`{"summary":"/orch review codex","findings":[]}`))
	e.wantReview(e.args("webapp-local", 41), "")
	p := e.postArgs("webapp-local", 41, "claude", `{"summary":"  /orch review","findings":[]}`)
	e.wantPost(p, "")
	if len(e.sGH.posted) != 2 {
		t.Fatalf("posted %d", len(e.sGH.posted))
	}
	for _, body := range e.sGH.posted {
		if _, found := findPRCommand(body); found {
			t.Fatalf("orch wrote a command line:\n%s", body)
		}
		for _, l := range strings.Split(body, "\n") {
			if strings.HasPrefix(strings.ToLower(strings.TrimLeft(l, " \t")), "/orch") {
				t.Fatalf("line starts with /orch: %q", l)
			}
		}
	}
}
