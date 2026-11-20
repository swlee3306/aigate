package steps

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"aigate/internal/orch/machine"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/store"
	"aigate/internal/orch/vm"
)

func fakeToken() string { return "ghp_" + strings.Repeat("Ab1", 12) }

func TestAgentTailMasksSecretLines(t *testing.T) {
	tok := fakeToken()
	got := AgentTail("작업 시작\nexport GITHUB=" + tok + "\nAPI_KEY=Abcd1234Abcd1234Abcd1234\n끝\n")
	if strings.Contains(got, tok) || strings.Contains(got, "Abcd1234Abcd") {
		t.Fatalf("secret survived: %q", got)
	}
	if !strings.Contains(got, "작업 시작") || !strings.Contains(got, "끝") || strings.Count(got, "[가림]") != 2 {
		t.Fatalf("unexpected: %q", got)
	}
}

func TestAgentTailMasksAPrivateKeyThatStartsAboveTheCut(t *testing.T) {
	body := strings.Repeat("MIIEvQIBADANBgkqhkiG9w0BAQEFAASC\n", 200) // far more than 2 KB of key body
	raw := "-----BEGIN RSA PRIVATE KEY-----\n" + body + "-----END RSA PRIVATE KEY-----\n마지막 줄\n"
	got := AgentTail(raw)
	if strings.Contains(got, "MIIEvQ") || strings.Contains(got, "PRIVATE KEY") {
		t.Fatalf("key material survived: %q", got)
	}
	if !strings.HasSuffix(got, "마지막 줄") {
		t.Fatalf("tail lost: %q", got)
	}
}

func TestAgentTailSizeCapAndRuneBoundary(t *testing.T) {
	raw := strings.Repeat("가나다라마바사", 2000) // 3 bytes per rune, no newline
	got := AgentTail(raw)
	if len(got) > AgentTailMax || len(got) < AgentTailMax-3 {
		t.Fatalf("len %d", len(got))
	}
	if !utf8.ValidString(got) || strings.ContainsRune(got, utf8.RuneError) {
		t.Fatalf("cut inside a rune: %q", got[:12])
	}
	if !strings.HasSuffix(raw, got) {
		t.Fatal("it must be the END of the output")
	}
	// ASCII: exactly the cap
	if g := AgentTail(strings.Repeat("x", 5000)); len(g) != AgentTailMax {
		t.Fatalf("ascii len %d", len(g))
	}
}

func TestAgentTailNormalises(t *testing.T) {
	raw := "a\r\nb\x00\x07c\x1b[31mred\x1b[0m\n\n\n\n\n  \n\nd\tx  \n\xff\xfe e\n\n\n"
	got := AgentTail(raw)
	want := "a\nbcred\n\nd\tx\n e"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if AgentTail("") != "" || AgentTail("\n\n \x00") != "" {
		t.Fatal("empty input must stay empty")
	}
}

func agentTailEnv(t *testing.T, run vm.RunResult, collectErr error) *env {
	return newEnv(t, func(c *Config, e *env) {
		e.agent.run = run
		e.agent.collectErr = collectErr
	})
}

// scanTaskOutputs fails when needle is in any event note, the task's error text, the ledger or a report.
func scanTaskOutputs(t *testing.T, e *env, needles ...string) {
	t.Helper()
	var all []string
	for _, ev := range e.events() {
		all = append(all, ev.Note)
	}
	all = append(all, e.task().ErrorText)
	cfgHome := e.p.cfg.GateHome
	files := []string{policy.OrchLedgerPath(cfgHome)}
	if m, _ := filepath.Glob(filepath.Join(e.p.cfg.ReportDir, "*")); m != nil {
		files = append(files, m...)
	}
	sawLedger := false
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if f == files[0] {
			sawLedger = true
		}
		all = append(all, string(b))
	}
	if !sawLedger {
		t.Fatal("the ledger was not written, so the scan proves nothing")
	}
	for _, s := range all {
		for _, n := range needles {
			if strings.Contains(s, n) {
				t.Fatalf("%q leaked into %q", n, s)
			}
		}
	}
}

func TestAgentTailKeptForNoCommitMaskedAndNotLeaked(t *testing.T) {
	tok := fakeToken()
	tail := "질문이 모호해서 커밋하지 않았습니다 TAILMARK\ntoken=" + tok + "\n" + strings.Repeat("긴 줄 ", 2000) + "\n마지막 메시지 TAILEND\n"
	e := agentTailEnv(t, vm.RunResult{RC: 0, Tail: tail}, vm.ErrNoCommit)
	tk := e.drain()
	if tk.State != machine.StateFailed || e.noteFor(machine.StateFailed) != "agent made no commit" {
		t.Fatalf("state %s note %q", tk.State, e.noteFor(machine.StateFailed))
	}
	if n := e.noteFor(machine.StateCollecting); n != "agent finished (rc=0)" {
		t.Fatalf("note %q", n)
	}
	got, err := e.st.AgentTail(context.Background(), e.id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "TAILEND") || len(got) > store.MaxAgentTail || strings.Contains(got, tok) {
		t.Fatalf("tail %d bytes %q", len(got), got)
	}
	scanTaskOutputs(t, e, "TAILEND", "마지막 메시지", tok)

	// a fresh store instance (orchd restart) reads the same value
	path := e.st.Path()
	st2, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	got2, err := st2.AgentTail(context.Background(), e.id)
	if err != nil || got2 != got {
		t.Fatalf("after reopen %q %v", got2, err)
	}
}

func TestAgentTailKeptForTimeoutNonZeroExitAndSuccess(t *testing.T) {
	for name, run := range map[string]vm.RunResult{
		"timeout": {TimedOut: true, RC: 124, Tail: "시간 초과 직전 출력"},
		"rc3":     {RC: 3, Tail: "에러 종료 출력"},
		"success": {RC: 0, Tail: "작업을 끝냈습니다. 마지막 메시지"},
	} {
		t.Run(name, func(t *testing.T) {
			e := agentTailEnv(t, run, nil)
			e.drain()
			got, _ := e.st.AgentTail(context.Background(), e.id)
			if got != run.Tail {
				t.Fatalf("got %q want %q", got, run.Tail)
			}
			if name == "success" {
				scanTaskOutputs(t, e, run.Tail)
			}
		})
	}
	e := agentTailEnv(t, vm.RunResult{RC: 0, Tail: "x"}, fmt.Errorf("%w: 101 commits", vm.ErrOverLimit))
	e.drain()
	if got, _ := e.st.AgentTail(context.Background(), e.id); got != "x" {
		t.Fatalf("over limit: %q", got)
	}
}

func TestAgentTailReplacedWhenTheAgentRunsAgain(t *testing.T) {
	e := agentTailEnv(t, vm.RunResult{Tail: "first"}, nil)
	e.drain()
	ctx := context.Background()
	if err := e.st.SetAgentTail(ctx, e.id, "stale"); err != nil {
		t.Fatal(err)
	}
	e.agent.run = vm.RunResult{Tail: ""}
	if _, err := e.p.runAgent(ctx, e.task()); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.st.AgentTail(ctx, e.id); got != "" {
		t.Fatalf("an empty new output must replace the old tail, got %q", got)
	}
}
