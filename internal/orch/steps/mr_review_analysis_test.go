package steps

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aigate/internal/orch/broker"
	"aigate/internal/orch/store"
	"aigate/internal/orch/vm"
)

// docs/41 A-D1: a CLI reviewer's "analysis" (optional since docs/35: the CLI
// prompt no longer asks for it, but a reviewer may still add one) is accepted
// and dropped right after extraction. Through the whole hook (startReview -> BrokerMR ->
// post_review -> ledger) it never reaches the post_review arguments, orchd's
// log or the orch ledger.
func TestCLIReviewAnalysisNeverLeaks(t *testing.T) {
	const marker = "ANALYSIS-MARKER-7f3c9e assert apply_discount(100, 0.5) == 50"
	var logs bytes.Buffer
	old, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(old); log.SetFlags(oldFlags) })

	g, _, _ := fakeGit(t, `printf 'diff --git a/x.go b/x.go\n--- a/x.go\n+++ b/x.go\n@@ -1 +1 @@\n-a\n+b\n'`)
	sock, got := reviewBroker(t, reviewOK)
	cli := &fakeCLI{res: vm.ReviewResult{Out: "결과:\n" +
		`{"analysis":"` + marker + `","summary":"작은 변경입니다.","findings":[{"severity":"warn","path":"x.go","note":"테스트가 없습니다.","evidence":"-a"}]}`}}
	c := &BrokerMR{Client: &broker.Client{Socket: sock}, ReportDir: t.TempDir(), Git: g, Agent: cli}
	e := reviewerEnv(t, c, "version: 1\nallowlist: [draft_pr, ai_review]\nai_review_reviewers: [claude, codex]\n")
	tk := store.Task{ID: 57, Repo: t.TempDir(), Base: strings.Repeat("b", 40), HeadSHA: fakeHead}
	e.p.startReview(context.Background(), tk, 41)
	e.p.waitReviews()

	// both reviewers posted, each with exactly the post_review keys and the
	// {summary, findings} opinion
	calls := got()
	if len(calls) != 2 {
		t.Fatalf("broker calls %d", len(calls))
	}
	var seen []string
	for _, a := range calls {
		op, _ := json.Marshal(a["opinion"])
		if len(a) != 11 || a["__op"] != "post_review" ||
			string(op) != `{"findings":[{"evidence":"-a","note":"테스트가 없습니다.","path":"x.go","severity":"warn"}],"summary":"작은 변경입니다."}` {
			t.Fatalf("args %v", a)
		}
		raw, _ := json.Marshal(a)
		seen = append(seen, string(raw))
	}
	evs := e.ledgerReview(t)
	if len(evs) != 2 || evs[0].Payload["code"] != "posted" || evs[1].Payload["code"] != "posted" {
		t.Fatalf("ledger %+v", evs)
	}
	// the whole gate home (the orch ledger and anything else written), the report dir and the log
	for _, dir := range []string{e.p.cfg.GateHome, c.ReportDir} {
		filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
			if err == nil && fi.Mode().IsRegular() {
				b, _ := os.ReadFile(p)
				seen = append(seen, string(b))
			}
			return nil
		})
	}
	seen = append(seen, logs.String())
	if !strings.Contains(logs.String(), "orchd: ai review posted task 57 reviewer claude") {
		t.Fatalf("log not captured: %q", logs.String())
	}
	all := strings.Join(seen, "\n")
	for _, s := range []string{"ANALYSIS-MARKER", "apply_discount", `"analysis"`} {
		if strings.Contains(all, s) {
			t.Fatalf("%q reached post_review, the ledger, a file or the log", s)
		}
	}
}
