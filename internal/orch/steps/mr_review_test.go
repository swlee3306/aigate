package steps

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"aigate/internal/ledger"
	"aigate/internal/orch/broker"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/store"
)

// docs/38: the AI review comment, orchd's half.

// fakeReviewer records the review calls and answers code (or waits for
// release, then answers code).
type fakeReviewer struct {
	mu        sync.Mutex
	tasks     []store.Task
	iids      []int64
	reviewers []string
	code      string
	codes     map[string]string // per reviewer, else code
	release   chan struct{}
}

func (f *fakeReviewer) ReviewMR(ctx context.Context, t store.Task, iid int64, reviewer string) string {
	f.mu.Lock()
	f.tasks = append(f.tasks, t)
	f.iids = append(f.iids, iid)
	f.reviewers = append(f.reviewers, reviewer)
	code, rel := f.code, f.release
	if c, ok := f.codes[reviewer]; ok {
		code = c
	}
	f.mu.Unlock()
	if rel != nil {
		select {
		case <-rel:
		case <-ctx.Done():
			return "upstream_error"
		}
	}
	return code
}

func (f *fakeReviewer) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.tasks)
}

func withReview(m MRCreator, r MRReviewer, kinds ...string) func(*Config, *env) {
	return func(c *Config, _ *env) {
		c.MR = m
		c.Review = r
		c.Publisher = &fakePub{}
		c.MRAllow = policy.NewAllowlist(kinds...)
	}
}

func (e *env) ledgerReview(t *testing.T) []ledger.Event {
	t.Helper()
	evs, err := ledger.Events(policy.OrchLedgerPath(e.p.cfg.GateHome))
	if err != nil {
		t.Fatal(err)
	}
	var out []ledger.Event
	for _, ev := range evs {
		if ev.Type == "ai_review" {
			out = append(out, ev)
		}
	}
	return out
}

func TestAIReviewOnlyWhenAllowedAndCreated(t *testing.T) {
	// draft_pr only: the PR is made, no review
	r := &fakeReviewer{code: "posted"}
	e := newEnv(t, withReview(okMR(), r, "draft_pr"))
	if tk := e.drain(); tk.MRState != store.MRCreated {
		t.Fatalf("mr %+v", tk)
	}
	e.p.waitReviews()
	if r.calls() != 0 || len(e.ledgerReview(t)) != 0 {
		t.Fatalf("review without ai_review: calls %d", r.calls())
	}
	// ai_review without draft_pr: no PR, so no review
	r = &fakeReviewer{code: "posted"}
	mr := okMR()
	e = newEnv(t, withReview(mr, r, "ai_review"))
	if tk := e.drain(); tk.MRState != store.MRSkipped || mr.calls() != 0 {
		t.Fatalf("mr %+v calls %d", tk, mr.calls())
	}
	e.p.waitReviews()
	if r.calls() != 0 {
		t.Fatal("review without draft_pr")
	}
	// the PR failed: no review
	r = &fakeReviewer{code: "posted"}
	e = newEnv(t, withReview(&fakeMR{err: &MRError{Code: "upstream_error"}}, r, "draft_pr", "ai_review"))
	e.drain()
	e.p.waitReviews()
	if r.calls() != 0 {
		t.Fatal("review after a failed PR")
	}
	// both allowed and created: one review of the PR number, one ledger line
	r = &fakeReviewer{code: "posted"}
	e = newEnv(t, withReview(okMR(), r, "draft_pr", "ai_review"))
	e.drain()
	e.p.waitReviews()
	if r.calls() != 1 || r.iids[0] != 7 || r.tasks[0].ID != e.id || r.reviewers[0] != "openai" {
		t.Fatalf("review calls %d %v %v", r.calls(), r.iids, r.reviewers)
	}
	l := e.ledgerReview(t)
	if len(l) != 1 || fmt.Sprint(l[0].Payload["task"]) != fmt.Sprint(e.id) || l[0].Payload["code"] != "posted" ||
		l[0].Payload["reviewer"] != "openai" || len(l[0].Payload) != 3 {
		t.Fatalf("ledger %+v", l)
	}
	if _, err := ledger.Verify(policy.OrchLedgerPath(e.p.cfg.GateHome)); err != nil {
		t.Fatal(err)
	}
}

func TestAIReviewNeverChangesTheTaskOrWaits(t *testing.T) {
	r := &fakeReviewer{code: "upstream_error", release: make(chan struct{})}
	e := newEnv(t, withReview(okMR(), r, "draft_pr", "ai_review"))
	tk := e.drain() // returns while the review still waits
	if tk.MRState != store.MRCreated || tk.MRIID != 7 || tk.MRCode != "" {
		t.Fatalf("task %+v", tk)
	}
	before := e.events()
	close(r.release)
	e.p.waitReviews()
	after, err := e.st.GetTask(context.Background(), e.id)
	if err != nil {
		t.Fatal(err)
	}
	if after.MRState != tk.MRState || after.MRIID != tk.MRIID || after.MRURL != tk.MRURL || after.MRCode != tk.MRCode ||
		after.State != tk.State || len(e.events()) != len(before) {
		t.Fatalf("review changed the task: %+v", after)
	}
	if l := e.ledgerReview(t); len(l) != 1 || l[0].Payload["code"] != "upstream_error" {
		t.Fatalf("ledger %+v", l)
	}
	// a hung review ends at its own limit as timeout
	r2 := &fakeReviewer{code: "posted", release: make(chan struct{})}
	e2 := newEnv(t, withReview(okMR(), r2, "draft_pr", "ai_review"))
	e2.p.reviewTimeout = 50 * time.Millisecond
	e2.drain()
	e2.p.waitReviews()
	if l := e2.ledgerReview(t); len(l) != 1 || l[0].Payload["code"] != "timeout" {
		t.Fatalf("ledger %+v", l)
	}
}

// reviewBroker is a broker socket that records review_mr args and answers reply.
func reviewBroker(t *testing.T, reply string) (string, func() []map[string]any) {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "rvb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	sock := filepath.Join(d, "b.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var mu sync.Mutex
	var got []map[string]any
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadBytes('\n')
				var req struct {
					Op   string         `json:"op"`
					Args map[string]any `json:"args"`
				}
				json.Unmarshal(line, &req)
				mu.Lock()
				if req.Op == "review_mr" || req.Op == "post_review" {
					req.Args["__op"] = req.Op
					got = append(got, req.Args)
				}
				mu.Unlock()
				c.Write([]byte(reply + "\n"))
			}()
		}
	}()
	return sock, func() []map[string]any { mu.Lock(); defer mu.Unlock(); return append([]map[string]any(nil), got...) }
}

const reviewOK = `{"ok":true,"result":{"posted":true}}`

func TestBrokerReviewSendsOnlyTheDiff(t *testing.T) {
	g := realGit(t)
	repo, base, head := factsRepo(t)
	sock, got := reviewBroker(t, reviewOK)
	c := &BrokerMR{Client: &broker.Client{Socket: sock}, ReportDir: t.TempDir(), Git: g}
	tk := store.Task{ID: 9, Repo: repo, Base: base, HeadSHA: head, Prompt: "Add healthz SECRET-PROMPT-TEXT", Verdict: "ok"}
	ctx := store.WithActor(context.Background(), "session:mac-passkey")
	if code := c.ReviewMR(ctx, tk, 41, "openai"); code != "posted" {
		t.Fatalf("code %s", code)
	}
	a := got()[0]
	// four unusual names (space; tab, newline and Hangul are quoted by git) are
	// omitted and counted; the binary file is left out without counting
	if len(a) != 9 || a["__op"] != "review_mr" || a["repo"] != repo || a["task"] != float64(9) || a["iid"] != float64(41) || a["head"] != head ||
		a["truncated"] != true || a["omitted_files"] != float64(4) {
		t.Fatalf("args %v", a)
	}
	raw, _ := json.Marshal(a)
	for _, s := range []string{"SECRET-PROMPT-TEXT", "session:mac-passkey", "Add healthz", "binary"} {
		if strings.Contains(string(raw), s) {
			t.Fatalf("%q sent", s)
		}
	}
	diff := a["diff"].(string)
	if !strings.Contains(diff, "+func A() {}") || !strings.Contains(diff, "diff --git a/keep.txt b/keep.txt") || strings.Contains(diff, "img.bin") {
		t.Fatalf("diff %q", diff)
	}
	var paths []string
	for _, f := range a["files"].([]any) {
		m := f.(map[string]any)
		if len(m) != 1 {
			t.Fatalf("file entry %v", m)
		}
		paths = append(paths, m["path"].(string))
	}
	if strings.Join(paths, ",") != "keep.txt,src/a.go" {
		t.Fatalf("paths %v", paths)
	}
}

func TestBrokerReviewGitIsHardened(t *testing.T) {
	g, argsFile, envFile := fakeGit(t, `printf 'diff --git a/x.go b/x.go\n--- a/x.go\n+++ b/x.go\n@@ -1 +1 @@\n-a\n+b\n'`)
	sock, got := reviewBroker(t, reviewOK)
	repo := t.TempDir()
	base := strings.Repeat("b", 40)
	c := &BrokerMR{Client: &broker.Client{Socket: sock}, ReportDir: t.TempDir(), Git: g}
	if code := c.ReviewMR(context.Background(), store.Task{ID: 8, Repo: repo, Base: base, HeadSHA: fakeHead}, 3, "openai"); code != "posted" {
		t.Fatalf("code %s", code)
	}
	args, _ := os.ReadFile(argsFile)
	wantArgs := strings.Join([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-C", repo,
		"diff", "--no-ext-diff", "--no-textconv", "--no-color", "-U15", "--no-renames", base, fakeHead, "--"}, "\n") + "\n"
	if string(args) != wantArgs {
		t.Fatalf("args:\n%s\nwant:\n%s", args, wantArgs)
	}
	env, _ := os.ReadFile(envFile)
	for _, w := range []string{"GIT_CONFIG_NOSYSTEM=1\n", "GIT_CONFIG_GLOBAL=/dev/null\n", "GIT_TERMINAL_PROMPT=0\n", "GIT_OPTIONAL_LOCKS=0\n", "LC_ALL=C\n",
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(repo) + "\n"} {
		if !strings.Contains(string(env), w) {
			t.Fatalf("env lacks %q", w)
		}
	}
	home, _ := os.ReadFile(envFile + ".home")
	if !strings.Contains(string(home), factsHomePrefix) || string(home) == os.Getenv("HOME") {
		t.Fatalf("HOME %q", home)
	}
	a := got()[0]
	if a["diff"] != "diff --git a/x.go b/x.go\n--- a/x.go\n+++ b/x.go\n@@ -1 +1 @@\n-a\n+b\n" {
		t.Fatalf("diff %q", a["diff"])
	}
}

func fileChunk(name string, n int) string {
	return "diff --git a/" + name + " b/" + name + "\n--- a/" + name + "\n+++ b/" + name + "\n@@ -0,0 +1 @@\n+" + strings.Repeat("x", n) + "\n"
}

func TestSelectReviewDiff(t *testing.T) {
	bin := "diff --git a/img.png b/img.png\nnew file mode 100644\nindex 0000000..1111111\nBinary files /dev/null and b/img.png differ\n"
	del := "diff --git a/old.go b/old.go\ndeleted file mode 100644\n--- a/old.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n"
	quoted := "diff --git \"a/t\\tb.go\" \"b/t\\tb.go\"\n--- a\n+++ b\n@@ -0,0 +1 @@\n+q\n"
	a, b, c := fileChunk("a.go", 15_000), fileChunk("b.go", 15_000), fileChunk("c.go", 15_000)
	s := selectReviewDiff([]byte(bin + a + del + b + quoted + c + fileChunk("d.go", 10)))
	// a and b fit 40 KiB; c does not, and from then on every file is omitted (d
	// too); the quoted name is omitted; binary and deleted files are not counted
	if s.code != "" || strings.Join(s.files, ",") != "a.go,b.go" || s.diff != a+b || s.omitted != 3 {
		t.Fatalf("selection files %v omitted %d code %q", s.files, s.omitted, s.code)
	}
	if len(s.diff) > maxReviewDiffBytes {
		t.Fatal("over the cap")
	}
	for name, tc := range map[string]struct{ in, code string }{
		"empty":         {"", "no_diff"},
		"not a diff":    {"hello\n", "no_diff"},
		"only binary":   {bin + del, "no_diff"},
		"one huge file": {fileChunk("big.go", 41_000), "diff_too_large"},
		"secret text":   {fileChunk("k.go", 5) + "+key := \"AKIAABCDEFGHIJKLMNOP\"\n", "looks_like_secret"},
		"secret path":   {fileChunk("ghp_abcdefghijklmnopqrstuvwxyz0123.go", 5), "looks_like_secret"},
	} {
		if got := selectReviewDiff([]byte(tc.in)); got.code != tc.code {
			t.Errorf("%s: code %q want %q", name, got.code, tc.code)
		}
	}
	// a bad path is omitted, not sent
	s = selectReviewDiff([]byte(fileChunk("../evil.go", 5) + fileChunk("ok.go", 5)))
	if strings.Join(s.files, ",") != "ok.go" || s.omitted != 1 || strings.Contains(s.diff, "evil") {
		t.Fatalf("bad path: %+v", s)
	}
}

func TestBrokerReviewRefusesWithoutCalling(t *testing.T) {
	sock, got := reviewBroker(t, reviewOK)
	base := strings.Repeat("b", 40)
	for name, tc := range map[string]struct{ body, code string }{
		"secret":    {`printf 'diff --git a/x.go b/x.go\n+tok = "ghp_abcdefghijklmnopqrstuvwxyz0123"\n'`, "looks_like_secret"},
		"huge":      {`head -c 1100000 /dev/zero | tr '\0' 'x'`, "diff_too_large"},
		"git fails": {`exit 1`, "no_diff"},
		"empty":     {`true`, "no_diff"},
	} {
		g, _, _ := fakeGit(t, tc.body)
		c := &BrokerMR{Client: &broker.Client{Socket: sock}, ReportDir: t.TempDir(), Git: g}
		if code := c.ReviewMR(context.Background(), store.Task{ID: 8, Repo: t.TempDir(), Base: base, HeadSHA: fakeHead}, 3, "openai"); code != tc.code {
			t.Errorf("%s: code %q want %q", name, code, tc.code)
		}
	}
	c := &BrokerMR{Client: &broker.Client{Socket: sock}, ReportDir: t.TempDir(), Git: "/nonexistent/git"}
	if code := c.ReviewMR(context.Background(), store.Task{ID: 8, Repo: t.TempDir(), HeadSHA: fakeHead}, 3, "openai"); code != "no_diff" {
		t.Errorf("no base: %s", code)
	}
	if code := c.ReviewMR(context.Background(), store.Task{ID: 8, Repo: t.TempDir(), Base: base, HeadSHA: "abc"}, 3, "openai"); code != "bad_request" {
		t.Errorf("bad head: %s", code)
	}
	if n := len(got()); n != 0 {
		t.Fatalf("%d review_mr call(s) made", n)
	}
	// the broker's code is passed through; an odd reply is upstream_error
	for reply, want := range map[string]string{
		`{"ok":false,"code":"pr_mismatch"}`:              "pr_mismatch",
		`{"ok":true,"result":{"posted":true,"extra":1}}`: "upstream_error",
		`{"ok":true,"result":{"posted":false}}`:          "upstream_error",
	} {
		s2, _ := reviewBroker(t, reply)
		g, _, _ := fakeGit(t, `printf 'diff --git a/x.go b/x.go\n+b\n'`)
		c := &BrokerMR{Client: &broker.Client{Socket: s2}, ReportDir: t.TempDir(), Git: g}
		if code := c.ReviewMR(context.Background(), store.Task{ID: 8, Repo: t.TempDir(), Base: base, HeadSHA: fakeHead}, 3, "openai"); code != want {
			t.Errorf("reply %s: %s want %s", reply, code, want)
		}
	}
}

// docs/69: the warn count a docs/69 broker adds to its answer is kept once per
// automatic review; an older broker (no count), a bad count and a command review
// (request > 0) leave nothing, so auto merge treats them as unknown.
func TestBrokerReviewKeepsTheWarnCountOnce(t *testing.T) {
	g, _, _ := fakeGit(t, `printf 'diff --git a/x.go b/x.go\n--- a/x.go\n+++ b/x.go\n@@ -1 +1 @@\n-a\n+b\n'`)
	for _, tc := range []struct {
		name      string
		reply     string
		request   int64
		wantWarns int
		wantKnown bool
	}{
		{"zero", `{"ok":true,"result":{"posted":true,"warns":0}}`, 0, 0, true},
		{"two", `{"ok":true,"result":{"posted":true,"warns":2}}`, 0, 2, true},
		{"old broker", reviewOK, 0, 0, false},
		{"negative", `{"ok":true,"result":{"posted":true,"warns":-1}}`, 0, 0, false},
		{"huge", `{"ok":true,"result":{"posted":true,"warns":99999}}`, 0, 0, false},
		{"command review", `{"ok":true,"result":{"posted":true,"warns":0}}`, 77, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sock, _ := reviewBroker(t, tc.reply)
			c := &BrokerMR{Client: &broker.Client{Socket: sock}, ReportDir: t.TempDir(), Git: g}
			tk := store.Task{ID: 8, Repo: t.TempDir(), Base: strings.Repeat("b", 40), HeadSHA: fakeHead}
			var code string
			if tc.request > 0 {
				code = c.ReviewMRRequest(context.Background(), tk, 3, "openai", tc.request)
			} else {
				code = c.ReviewMR(context.Background(), tk, 3, "openai")
			}
			if code != "posted" {
				t.Fatalf("code %s", code)
			}
			w, known := c.ReviewWarns(8, "openai")
			if w != tc.wantWarns || known != tc.wantKnown {
				t.Fatalf("warns %d known %v, want %d %v", w, known, tc.wantWarns, tc.wantKnown)
			}
			if _, again := c.ReviewWarns(8, "openai"); again {
				t.Fatal("the count must be taken once")
			}
		})
	}
}
