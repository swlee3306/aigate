package broker

import (
	"encoding/json"
	"strings"
	"testing"
)

// docs/46: `/orch revise <instruction>` in list_commands (grammar, the
// separate revise_authors list, the secret scan, the "head" field) and the
// post_notice op (fixed sentences, marker de-duplication, live PR check).

// reviseMarker is a recognisable string inside an instruction: it may appear
// in list_commands' answer (the instruction itself) and nowhere else.
const reviseMarker = "REVISE-MARK-91c4"

func TestReviseGrammar(t *testing.T) {
	long := strings.Repeat("가", 800)
	cases := []struct {
		body string
		want prCmd
		ok   bool
	}{
		{"/orch revise fix the README", prCmd{kind: cmdKindRevise, instruction: "fix the README"}, true},
		{"  /orch revise   trim me   ", prCmd{kind: cmdKindRevise, instruction: "trim me"}, true},
		{"   /orch revise three spaces", prCmd{kind: cmdKindRevise, instruction: "three spaces"}, true},
		{"/orch revise 테스트를 추가해 주세요.\r\n", prCmd{kind: cmdKindRevise, instruction: "테스트를 추가해 주세요."}, true},
		{"/orch revise x", prCmd{kind: cmdKindRevise, instruction: "x"}, true},
		{"/orch revise " + long, prCmd{kind: cmdKindRevise, instruction: long}, true},
		{"/orch revise " + long + "가", prCmd{}, false},
		{"/orch revise " + long + "가\n/orch review codex", prCmd{kind: cmdKindReview, reviewer: "codex"}, true},
		{"    /orch revise indented", prCmd{}, false},
		{"\t/orch revise tab", prCmd{}, false},
		{"```\n/orch revise fenced\n```", prCmd{}, false},
		{"~~~\n/orch revise fenced\n~~~", prCmd{}, false},
		{"> /orch revise quoted", prCmd{}, false},
		{"/orch revise first\n/orch revise second", prCmd{kind: cmdKindRevise, instruction: "first"}, true},
		{"/orch review\n/orch revise later", prCmd{kind: cmdKindReview}, true},
		{"/orch revise sooner\n/orch review claude", prCmd{kind: cmdKindRevise, instruction: "sooner"}, true},
		{"/orch revise", prCmd{}, false},
		{"/orch revise ", prCmd{}, false},
		{"/orch revise    ", prCmd{}, false},
		{"/orch reviseX do it", prCmd{}, false},
		{"/orch revisefix", prCmd{}, false},
		{"/orch Revise x", prCmd{}, false},
		{"/ORCH revise x", prCmd{}, false},
		{"/orch  revise x", prCmd{}, false},
		{"/orch\trevise x", prCmd{}, false},
		{"/orch revise\tx", prCmd{}, false},
		{"/orch revise a\tb", prCmd{}, false},
		{"/orch revise a\x01b", prCmd{}, false},
		{"/orch revise a​b", prCmd{}, false},    // format character
		{"/orch revise a‮b", prCmd{}, false},    // bidi override
		{"/orch revise a b", prCmd{}, false},    // line separator
		{"/orch revise a b", prCmd{}, false},    // paragraph separator
		{"/orch revise a\x85b", prCmd{}, false}, // NEL
		{"/orch revise a\xffb", prCmd{}, false}, // invalid UTF-8
		{"please /orch revise x", prCmd{}, false},
	}
	for _, c := range cases {
		got, ok := findPRCommand(c.body)
		if ok != c.ok || got != c.want {
			t.Errorf("%q: got (%+v, %v) want (%+v, %v)", c.body, got, ok, c.want, c.ok)
		}
	}
	// the review-only view of the grammar never reports a revise
	if _, ok := findCommand("/orch revise x"); ok {
		t.Fatal("findCommand reported a revise")
	}
}

func TestListCommandsReviseAuthorsAreSeparate(t *testing.T) {
	c := newCmd(t, []string{"alice"}, map[string]any{"revise_authors": []string{"rob"}})
	c.ghC = []cmdComment{
		{1, "alice", "/orch revise from a review author " + reviseMarker, false}, // alice may only review
		{2, "rob", cmdCanary + "\n/orch revise 문서를 고쳐 주세요 " + reviseMarker + "\n" + cmdCanary, false},
		{3, "rob", "/orch review codex", false},               // rob may only revise
		{4, "alice", "/orch review claude", false},            // a review author's review
		{5, "mallory", "/orch revise " + reviseMarker, false}, // nobody
		{6, "ROB", "/orch revise nbsp is not a space here", false},
	}
	c.wantList(c.listArgs("webapp-local", 41), `{"commands":[`+
		`{"comment_id":4,"author":"alice","reviewer":"claude","command":"review"},`+
		`{"comment_id":2,"author":"rob","reviewer":"","command":"revise","instruction":"문서를 고쳐 주세요 `+reviseMarker+`"}],`+revHeadJSON+`}`)
	_, raw := c.list(c.listArgs("webapp-local", 41))
	if strings.Contains(raw, cmdCanary) || strings.Contains(raw, "mallory") || strings.Count(raw, reviseMarker) != 1 {
		t.Fatalf("reply carries other text: %s", raw)
	}
	if l := c.logs.String(); strings.Contains(l, reviseMarker) || strings.Contains(l, cmdCanary) || strings.Contains(l, "rob") {
		t.Fatalf("log carries comment text or an author: %s", l)
	}
	if c.posts() != 0 || c.aiHits() != 0 {
		t.Fatal("list_commands posted or called the model")
	}
}

func TestListCommandsReviseNeedsReviseAuthors(t *testing.T) {
	// authors only: a revise line is never a command (and is not passed on)
	c := newCmd(t, []string{"alice"}, nil)
	c.ghC = []cmdComment{{1, "alice", "/orch revise " + reviseMarker, false}, {2, "alice", "/orch review", false}}
	c.wantList(c.listArgs("webapp-local", 41), `{"commands":[{"comment_id":2,"author":"alice","reviewer":"","command":"review"}],`+revHeadJSON+`}`)
	// revise_authors only: the feature is on for revise, review stays off
	c = newCmd(t, []string{}, map[string]any{"revise_authors": []string{"alice"}})
	c.ghC = []cmdComment{{1, "alice", "/orch revise do it", false}, {2, "alice", "/orch review", false}}
	c.wantList(c.listArgs("webapp-local", 41), `{"commands":[{"comment_id":1,"author":"alice","reviewer":"","command":"revise","instruction":"do it"}],`+revHeadJSON+`}`)
	// both empty: inert, nothing read
	c = newCmd(t, []string{}, map[string]any{"revise_authors": []string{}})
	c.ghC = []cmdComment{{1, "alice", "/orch revise do it", false}}
	c.wantList(c.listArgs("webapp-local", 41), `{"commands":[]}`)
	if len(c.ghSeen()) != 0 {
		t.Fatal("inert list_commands read the provider")
	}
	// GitLab: the same rules
	c = newCmd(t, []string{"carol"}, map[string]any{"revise_authors": []string{"dave"}})
	c.glC = []cmdComment{{11, "carol", "/orch revise no", false}, {12, "dave", "/orch revise 네", false}, {13, "dave", "/orch revise 시스템", true}}
	c.wantList(c.listArgs("glproj", 7), `{"commands":[{"comment_id":12,"author":"dave","reviewer":"","command":"revise","instruction":"네"}],`+revHeadJSON+`}`)
}

func TestListCommandsReviseSecretSkipped(t *testing.T) {
	c := newCmd(t, []string{"alice"}, map[string]any{"revise_authors": []string{"alice"}})
	secret := "ghp_" + strings.Repeat("A1b2", 6)
	c.ghC = []cmdComment{
		{1, "alice", "/orch revise use token " + secret, false},
		{2, "alice", "/orch revise api_key=Abcdef0123456789xyz please", false},
		{3, "alice", "/orch revise 평범한 지시", false},
	}
	c.wantList(c.listArgs("webapp-local", 41), `{"commands":[{"comment_id":3,"author":"alice","reviewer":"","command":"revise","instruction":"평범한 지시"}],`+revHeadJSON+`}`)
	if l := c.logs.String(); strings.Contains(l, secret) || strings.Contains(l, "Abcdef0123456789xyz") {
		t.Fatalf("log carries the secret: %s", l)
	}
}

func TestPRCommandsReviseAuthorsConfig(t *testing.T) {
	many := make([]string, 51)
	for i := range many {
		many[i] = "u" + strings.Repeat("x", i+1)
	}
	for name, tc := range map[string]struct {
		sec any
		ok  bool
	}{
		"revise only":        {map[string]any{"revise_authors": []string{"rob"}}, true},
		"both":               {map[string]any{"authors": []string{"alice"}, "revise_authors": []string{"alice", "rob"}}, true},
		"empty":              {map[string]any{"revise_authors": []string{}}, true},
		"bad login":          {map[string]any{"revise_authors": []string{"a b"}}, false},
		"email":              {map[string]any{"revise_authors": []string{"a@example.com"}}, false},
		"duplicate":          {map[string]any{"revise_authors": []string{"rob", "ROB"}}, false},
		"too many":           {map[string]any{"revise_authors": many}, false},
		"fifty":              {map[string]any{"revise_authors": many[:50]}, true},
		"not a list":         {map[string]any{"revise_authors": "rob"}, false},
		"misspelled":         {map[string]any{"revise_author": []string{"rob"}}, false},
		"post notice limit":  {nil, true},
		"post notice zero":   {nil, false},
		"post notice custom": {nil, true},
	} {
		te := newTestEnv(t)
		switch name {
		case "post notice zero":
			te.set(t, []string{"limits", "post_notice_per_hour"}, 0)
		case "post notice custom":
			te.set(t, []string{"limits", "post_notice_per_hour"}, 7)
		case "post notice limit":
		default:
			te.set(t, []string{"pr_commands"}, tc.sec)
		}
		cfg, err := LoadConfigOpts(te.CfgPath, te.loadOpts())
		if (err == nil) != tc.ok {
			t.Fatalf("%s: err %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "rob") {
			t.Fatalf("%s: error echoes a value: %v", name, err)
		}
		switch name {
		case "revise only":
			if cfg.commandAuthorAllowed("rob") || !cfg.reviseAuthorAllowed("ROB") || cfg.commandsInert() {
				t.Fatalf("revise only: %+v", cfg.PRCommands)
			}
		case "both":
			if !cfg.reviseAuthorAllowed("alice") || cfg.commandAuthorAllowed("rob") || !cfg.commandAuthorAllowed("alice") {
				t.Fatalf("both: %+v", cfg.PRCommands)
			}
		case "post notice limit":
			if cfg.Limits.PostNoticePerHour != 120 || cfg.reviseAuthorAllowed("rob") {
				t.Fatalf("default post_notice_per_hour %d", cfg.Limits.PostNoticePerHour)
			}
		case "post notice custom":
			if cfg.Limits.PostNoticePerHour != 7 {
				t.Fatalf("post_notice_per_hour %d", cfg.Limits.PostNoticePerHour)
			}
		}
	}
}

// ---------- post_notice ----------

func noticeArgs(e *revEnv, id string, iid int64, kind string, ref int64) map[string]any {
	return map[string]any{"repo": e.root + "/" + id, "task": 12, "iid": iid, "head": revHead, "kind": kind, "ref": ref}
}

// notice calls post_notice through the socket (so the log is the server's).
func (e *revEnv) notice(args map[string]any) reply {
	e.t.Helper()
	b, _ := json.Marshal(map[string]any{"v": 1, "op": "post_notice", "args": args})
	r, _ := call(e.t, e.sock, string(b))
	return r
}

func (e *revEnv) wantNotice(args map[string]any, code string) {
	e.t.Helper()
	r := e.notice(args)
	if code == "" && !r.OK || code != "" && r.Code != code {
		e.t.Fatalf("post_notice: %+v, want %q", r, code)
	}
	if code != "" && r.Message != fixedMessages[code] {
		e.t.Fatalf("post_notice message %q", r.Message)
	}
}

const (
	wantStartedNotice = "<!-- orch-notice task:12 kind:started ref:130 -->\n후속 작업 130번이 시작되었습니다. 완료되면 새 PR이 만들어집니다."
	wantPRNotice      = "<!-- orch-notice task:12 kind:pr ref:45 -->\n후속 PR #45이 만들어졌습니다. 이 PR은 필요하면 직접 닫아 주세요."
	// GitLab names a merge request MR and links "!N" ("#N" would be an issue)
	wantStartedNoticeGL = "<!-- orch-notice task:12 kind:started ref:130 -->\n후속 작업 130번이 시작되었습니다. 완료되면 새 MR이 만들어집니다."
	wantPRNoticeGL      = "<!-- orch-notice task:12 kind:pr ref:45 -->\n후속 MR !45이 만들어졌습니다. 이 MR은 필요하면 직접 닫아 주세요."
)

func TestPostNoticeExactBodiesOnce(t *testing.T) {
	e := newRev(t, nil)
	e.wantNotice(noticeArgs(e, "webapp-local", 41, "started", 130), "")
	e.wantNotice(noticeArgs(e, "webapp-local", 41, "started", 130), "already_posted")
	e.wantNotice(noticeArgs(e, "webapp-local", 41, "pr", 45), "")
	e.wantNotice(noticeArgs(e, "webapp-local", 41, "pr", 45), "already_posted")
	// a different ref is its own notice
	e.wantNotice(noticeArgs(e, "webapp-local", 41, "started", 131), "")
	if got := e.sGH.posted; len(got) != 3 || got[0] != wantStartedNotice || got[1] != wantPRNotice ||
		got[2] != strings.ReplaceAll(wantStartedNotice, "130", "131") {
		t.Fatalf("posted %q", got)
	}
	for _, body := range e.sGH.posted {
		if _, found := findPRCommand(body); found {
			t.Fatalf("a notice has a command line: %q", body)
		}
		for _, l := range strings.Split(body, "\n") {
			if strings.HasPrefix(strings.ToLower(strings.TrimLeft(l, " \t")), "/orch") {
				t.Fatalf("line starts with /orch: %q", l)
			}
		}
		if !isOrchComment(body) {
			t.Fatalf("a notice is not recognised as orch's own comment: %q", body)
		}
	}
	for _, r := range e.ghSeen() {
		if !githubAllowed(r.Method, r.Path, r.Query) {
			t.Fatalf("off-list request %s %s?%s", r.Method, r.Path, r.RawQuery)
		}
	}
	if e.aiHits() != 0 {
		t.Fatal("post_notice called the model")
	}
	// GitLab: the same fixed body as a note
	e.wantNotice(noticeArgs(e, "glproj", 7, "pr", 45), "")
	e.wantNotice(noticeArgs(e, "glproj", 7, "pr", 45), "already_posted")
	if got := e.sGL.posted; len(got) != 1 || got[0] != wantPRNoticeGL {
		t.Fatalf("GitLab posted %q", got)
	}
}

func TestPostNoticePRChecks(t *testing.T) {
	for name, tc := range map[string]struct {
		mod  func(e *revEnv)
		code string
	}{
		"closed or merged": {func(e *revEnv) { e.sGH.none = true }, "pr_closed"},
		"new head":         {func(e *revEnv) { e.sGH.sha = strings.Repeat("c", 40) }, "pr_mismatch"},
		"other number":     {func(e *revEnv) { e.sGH.num = 40 }, "pr_mismatch"},
		"ready, not draft": {func(e *revEnv) { e.sGH.draft = false }, ""}, // a notice does not need a Draft
	} {
		e := newRev(t, nil)
		e.mu.Lock()
		tc.mod(e)
		e.mu.Unlock()
		e.wantNotice(noticeArgs(e, "webapp-local", 41, "pr", 45), tc.code)
		if n := e.posts(); (tc.code == "") != (n == 1) {
			t.Fatalf("%s: posted %d", name, n)
		}
	}
}

func TestPostNoticeStrictArgsAndLimit(t *testing.T) {
	e := newRev(t, func(te *testEnv, t *testing.T) { te.set(t, []string{"limits", "post_notice_per_hour"}, 2) })
	for name, mod := range map[string]func(a map[string]any){
		"text key":      func(a map[string]any) { a["text"] = "hello" },
		"body key":      func(a map[string]any) { a["body"] = "/orch revise x" },
		"no ref":        func(a map[string]any) { delete(a, "ref") },
		"no kind":       func(a map[string]any) { delete(a, "kind") },
		"kind other":    func(a map[string]any) { a["kind"] = "done" },
		"kind case":     func(a map[string]any) { a["kind"] = "PR" },
		"ref 0":         func(a map[string]any) { a["ref"] = 0 },
		"ref negative":  func(a map[string]any) { a["ref"] = -3 },
		"ref string":    func(a map[string]any) { a["ref"] = "45" },
		"ref float":     func(a map[string]any) { a["ref"] = 4.5 },
		"ref too large": func(a map[string]any) { a["ref"] = 1000000000 },
		"task 0":        func(a map[string]any) { a["task"] = 0 },
		"iid 0":         func(a map[string]any) { a["iid"] = 0 },
		"short head":    func(a map[string]any) { a["head"] = "abc" },
		"Kind case":     func(a map[string]any) { a["Kind"] = a["kind"]; delete(a, "kind") },
	} {
		a := noticeArgs(e, "webapp-local", 41, "pr", 45)
		mod(a)
		if r := e.notice(a); r.Code != "bad_request" {
			t.Fatalf("%s: %+v", name, r)
		}
	}
	if r := e.notice(noticeArgs(e, "nowhere", 41, "pr", 45)); r.Code != "repo_not_mapped" {
		t.Fatalf("unmapped: %+v", r)
	}
	if len(e.ghSeen()) != 0 {
		t.Fatal("a refused request reached GitHub")
	}
	e.wantNotice(noticeArgs(e, "webapp-local", 41, "pr", 45), "")
	e.wantNotice(noticeArgs(e, "webapp-local", 41, "pr", 46), "")
	e.wantNotice(noticeArgs(e, "webapp-local", 41, "pr", 47), "rate_limited")
	if e.posts() != 2 {
		t.Fatalf("posted %d", e.posts())
	}
	if l := e.logs.String(); strings.Contains(l, "orch-notice") || strings.Contains(l, "후속") {
		t.Fatalf("log carries the notice: %s", l)
	}
}
