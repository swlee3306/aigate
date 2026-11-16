package steps

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"aigate/internal/orch/broker"
	"aigate/internal/orch/machine"
	"aigate/internal/orch/store"
	"aigate/internal/orch/vm"
)

// docs/42: project switches, orchd's half. The broker refuses with
// switched_off; orchd records a PR as skipped with mr_code=switch (no new
// column), a review as one ledger line, and skips a CLI reviewer's agent VM
// run when the registry already says its switch is off.

func TestMRSwitchedOffIsSkippedWithCodeSwitch(t *testing.T) {
	mr := &fakeMR{err: &MRError{Code: "switched_off"}}
	r := &fakeReviewer{code: "posted"}
	e := newEnv(t, withReview(mr, r, "draft_pr", "ai_review"))
	tk := e.drain()
	if tk.State != machine.StateDone || tk.MRState != store.MRSkipped || tk.MRCode != store.MRCodeSwitch || tk.Branch != "" || tk.MRIID != 0 || mr.calls() != 1 {
		t.Fatalf("%+v calls %d", tk, mr.calls())
	}
	if l := e.ledgerMR(t); len(l) != 1 || l[0].Payload["state"] != "skipped" || l[0].Payload["code"] != "switch" {
		t.Fatalf("ledger %+v", l)
	}
	e.p.waitReviews()
	if r.calls() != 0 {
		t.Fatal("a review started without a PR")
	}
	// a retry asks the broker again (the switch may be on now); still off: still skipped, not failed
	if _, err := e.p.RetryMR(context.Background(), e.id); !errors.Is(err, ErrMRNotApplicable) || mr.calls() != 2 {
		t.Fatalf("retry: %v calls %d", err, mr.calls())
	}
	// switched on: the retry creates it
	mr.mu.Lock()
	mr.err, mr.res = nil, MRResult{IID: 7, URL: okURL, Created: true}
	mr.mu.Unlock()
	if cur, err := e.p.RetryMR(context.Background(), e.id); err != nil || cur.MRState != store.MRCreated {
		t.Fatalf("retry after on: %v %+v", err, cur)
	}
}

// Policy AND switch: with draft_pr not allowed nothing is asked, whatever the switch says.
func TestPolicyOffIgnoresTheSwitch(t *testing.T) {
	mr := &fakeMR{err: &MRError{Code: "switched_off"}}
	e := newEnv(t, withReview(mr, &fakeReviewer{code: "posted"}, "push_branch", "ai_review"))
	if tk := e.drain(); tk.MRState != store.MRSkipped || tk.MRCode != store.MRCodePolicy || mr.calls() != 0 {
		t.Fatalf("%+v calls %d", tk, mr.calls())
	}
}

func TestReviewSwitchedOffIsOneLedgerLine(t *testing.T) {
	r := &fakeReviewer{code: "posted", codes: map[string]string{"openai": "switched_off"}}
	e := newEnv(t, withReview(okMR(), r, "draft_pr", "ai_review"))
	if tk := e.drain(); tk.MRState != store.MRCreated {
		t.Fatalf("%+v", tk)
	}
	e.p.waitReviews()
	l := e.ledgerReview(t)
	if r.calls() != 1 || len(l) != 1 || l[0].Payload["code"] != "switched_off" || l[0].Payload["reviewer"] != "openai" {
		t.Fatalf("calls %d ledger %+v", r.calls(), l)
	}
	if tk, _ := e.p.st.GetTask(context.Background(), e.id); tk.MRState != store.MRCreated {
		t.Fatal("a review outcome changed the task")
	}
}

// switchBroker answers `projects` with rows and records every other op.
func switchBroker(t *testing.T, rows []map[string]any) (string, func() []string) {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "swb")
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
	var ops []string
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
					Op string `json:"op"`
				}
				json.Unmarshal(line, &req)
				mu.Lock()
				ops = append(ops, req.Op)
				mu.Unlock()
				if req.Op == "projects" {
					out, _ := json.Marshal(map[string]any{"ok": true, "result": map[string]any{"projects": rows, "providers": []any{},
						"auto_merge_global": map[string]any{"enabled": false, "max_per_day": 5}, "orphans": []any{}}})
					c.Write(append(out, '\n'))
					return
				}
				c.Write([]byte(reviewOK + "\n"))
			}()
		}
	}()
	return sock, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), ops...) }
}

func TestCLIReviewSwitchedOffSkipsTheAgent(t *testing.T) {
	g, _, _ := fakeGit(t, `printf 'diff --git a/x.go b/x.go\n--- a/x.go\n+++ b/x.go\n@@ -1 +1 @@\n-a\n+b\n'`)
	repo := t.TempDir()
	row := func(path string, provider any) map[string]any {
		return map[string]any{"id": "p", "path": path, "kind": "docs", "ai_context": false, "provider": provider,
			"remote": map[string]any{"path": "o/r", "id": 3}, "auto_merge": map[string]any{"enabled": false}, "review_claude": false}
	}
	sock, ops := switchBroker(t, []map[string]any{row(repo, "gh")})
	cli := &fakeCLI{res: vm.ReviewResult{Out: cliAnswer}}
	c := &BrokerMR{Client: &broker.Client{Socket: sock}, ReportDir: t.TempDir(), Git: g, Agent: cli}
	tk := store.Task{ID: 9, Repo: repo, Base: strings.Repeat("b", 40), HeadSHA: fakeHead, Verdict: "ok"}
	if code := c.ReviewMR(context.Background(), tk, 41, "claude"); code != "switched_off" {
		t.Fatalf("claude: %s", code)
	}
	if len(cli.calls) != 0 || strings.Join(ops(), ",") != "projects" {
		t.Fatalf("agent %v ops %v", cli.calls, ops())
	}
	// codex is on (absent): the agent runs and post_review goes out
	if code := c.ReviewMR(context.Background(), tk, 41, "codex"); code != "posted" {
		t.Fatalf("codex: %s", code)
	}
	if len(cli.calls) != 1 || strings.Join(ops(), ",") != "projects,projects,post_review" {
		t.Fatalf("agent %v ops %v", cli.calls, ops())
	}
	// a legacy row (no provider) is not skipped here: the broker decides
	sock2, ops2 := switchBroker(t, []map[string]any{row(repo, nil)})
	c2 := &BrokerMR{Client: &broker.Client{Socket: sock2}, ReportDir: t.TempDir(), Git: g, Agent: &fakeCLI{res: vm.ReviewResult{Out: cliAnswer}}}
	if code := c2.ReviewMR(context.Background(), tk, 41, "claude"); code != "posted" || !strings.HasSuffix(strings.Join(ops2(), ","), "post_review") {
		t.Fatalf("legacy row: %s %v", code, ops2())
	}
	// a failed registry read skips nothing (fail to the broker, which still refuses)
	c3 := &BrokerMR{Client: &broker.Client{Socket: filepath.Join(t.TempDir(), "none.sock")}, ReportDir: t.TempDir(), Git: g}
	if c3.cliReviewSwitchedOff(context.Background(), repo, "claude") {
		t.Fatal("an unreadable registry skipped the review")
	}
}
