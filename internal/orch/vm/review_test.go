package vm

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// docs/39 V-D4: `agent-runner review <task> <claude|codex>` with the fake CLIs
// of vm_test.go. TMPDIR comes from the conf file so the temp dir is visible.

func newReviewFixture(t *testing.T, conf string) (*fixture, string) {
	t.Helper()
	tmp := ""
	f := newFixture(t, conf+"\nTMPDIR=__TMP__")
	tmp = filepath.Join(f.sandbox, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(f.conf)
	write(t, f.conf, strings.Replace(string(b), "__TMP__", tmp, 1))
	f.mode(t, "review")
	return f, tmp
}

func (f *fixture) review(t *testing.T, agent, prompt string) ReviewResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := f.vm.Review(ctx, task, agent, prompt)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReviewRunsTheCLIInAnEmptyTempDir(t *testing.T) {
	f, tmp := newReviewFixture(t, "")
	f.prepared(t)
	write(t, filepath.Join(f.ws(), "SECRET-NOTE.txt"), "workspace file")
	git(t, f.ws(), "add", "-A")
	git(t, f.ws(), "commit", "-q", "-m", "ws")
	head := git(t, f.ws(), "rev-parse", "HEAD")
	f.mode(t, "review")
	for _, agent := range []string{"claude", "codex"} {
		res := f.review(t, agent, "review prompt "+agent)
		if res.RC != 0 || res.TimedOut || res.Overflow || res.Out != `Here: {"summary":"ok","findings":[]} done` {
			t.Fatalf("%s: %+v", agent, res)
		}
		// stdin is the prompt, the cwd was an empty dir under TMPDIR, not the workspace
		if in := readFile(t, filepath.Join(f.sandbox, "agent.stdin")); in != "review prompt "+agent {
			t.Fatalf("stdin %q", in)
		}
		pwd := strings.TrimSpace(readFile(t, filepath.Join(f.sandbox, "agent.pwd")))
		realTmp, _ := filepath.EvalSymlinks(tmp)
		if !strings.HasPrefix(pwd, realTmp+"/") || strings.HasPrefix(pwd, f.root) {
			t.Fatalf("%s ran in %q", agent, pwd)
		}
		if ls := readFile(t, filepath.Join(f.sandbox, "agent.ls")); ls != "" {
			t.Fatalf("%s cwd was not empty: %q", agent, ls)
		}
		if _, err := os.Stat(pwd); err == nil {
			t.Fatalf("temp dir %s left behind", pwd)
		}
		if ents, _ := os.ReadDir(tmp); len(ents) != 0 {
			t.Fatalf("temp dir not removed: %v", ents)
		}
		// arguments only from the conf (the empty "" of --tools arrives as an argument)
		want := "[-p]\n[--tools]\n[]\n[--strict-mcp-config]\n[--permission-prompts]\n[none]\n[--no-session-persistence]\n"
		if agent == "codex" {
			want = "[exec]\n[--skip-git-repo-check]\n[--sandbox]\n[read-only]\n[--ephemeral]\n[--color]\n[never]\n[-]\n"
		}
		if argv := readFile(t, filepath.Join(f.sandbox, "agent.argv")); argv != want {
			t.Fatalf("%s argv\n%s\nwant\n%s", agent, argv, want)
		}
	}
	// the workspace is untouched: same head, clean, no run files
	if h := git(t, f.ws(), "rev-parse", "HEAD"); h != head {
		t.Fatalf("workspace head moved: %s", h)
	}
	if s := git(t, f.ws(), "status", "--porcelain"); s != "" {
		t.Fatalf("workspace changed: %q", s)
	}
	for _, n := range []string{"run.pid", "run.lock", "prompt", "tail"} {
		if _, err := os.Stat(filepath.Join(f.root, task, n)); err == nil {
			t.Fatalf("review left %s in the task dir", n)
		}
	}
}

func TestReviewNeedsNoWorkspaceAndCreatesNone(t *testing.T) {
	f, _ := newReviewFixture(t, "")
	if res := f.review(t, "claude", "p"); res.RC != 0 {
		t.Fatalf("%+v", res)
	}
	if _, err := os.Stat(f.root); err == nil {
		t.Fatal("review created the work root")
	}
}

func TestReviewRejectsBadCallsBeforeTheCLI(t *testing.T) {
	f, _ := newReviewFixture(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for name, call := range map[string]func() error{
		"other agent":  func() error { _, err := f.vm.Review(ctx, task, "bash", "p"); return err },
		"openai":       func() error { _, err := f.vm.Review(ctx, task, "openai", "p"); return err },
		"bad task":     func() error { _, err := f.vm.Review(ctx, "7; id", "claude", "p"); return err },
		"empty prompt": func() error { _, err := f.vm.Review(ctx, task, "claude", ""); return err },
		"big prompt": func() error {
			_, err := f.vm.Review(ctx, task, "claude", strings.Repeat("x", PromptMaxBytes+1))
			return err
		},
		"no deadline": func() error { _, err := f.vm.Review(context.Background(), task, "claude", "p"); return err },
	} {
		if call() == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	// the wrapper itself refuses a large input (the caller-side check bypassed)
	if rc, _ := f.wrapperRun("review 7 codex", strings.Repeat("x", 65537)); rc == 0 {
		t.Fatal("wrapper accepted an oversize prompt")
	}
	if rc, _ := f.wrapperRun("review 7 codex", ""); rc == 0 {
		t.Fatal("wrapper accepted an empty prompt")
	}
	if _, err := os.Stat(filepath.Join(f.sandbox, "agent.args")); err == nil {
		t.Fatal("a refused review started the CLI")
	}
}

func TestReviewTimeoutAndOutputCap(t *testing.T) {
	f, tmp := newReviewFixture(t, "REVIEW_TIMEOUT=1\nREVIEW_OUT_MAX=1000")
	f.mode(t, "sleep")
	start := time.Now()
	res := f.review(t, "codex", "p")
	if !res.TimedOut || res.RC != 124 || res.Out != "" {
		t.Fatalf("%+v", res)
	}
	if time.Since(start) > 15*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	for _, p := range strings.Fields(readFile(t, filepath.Join(f.sandbox, "agent.pids"))) {
		n, _ := strconv.Atoi(p)
		time.Sleep(50 * time.Millisecond)
		if err := syscall.Kill(n, 0); err == nil {
			t.Errorf("process %d is still alive after the timeout", n)
		}
	}
	if ents, _ := os.ReadDir(tmp); len(ents) != 0 {
		t.Fatalf("temp dir not removed after the timeout: %v", ents)
	}
	// more than REVIEW_OUT_MAX: overflow, no output at all
	f.mode(t, "bigout")
	if res := f.review(t, "claude", "p"); !res.Overflow || res.Out != "" || res.RC != 0 {
		t.Fatalf("%+v", res)
	}
	// a failing CLI reports its code and only its stdout
	f.mode(t, "fail")
	if res := f.review(t, "claude", "p"); res.RC != 3 || res.Out != "failing\n" {
		t.Fatalf("%+v", res)
	}
}

func TestParseReviewFrameStrict(t *testing.T) {
	good := "AGENT-RUNNER-REVIEW1\nrc=0\ntimedout=0\noverflow=0\nout=3\nabc\nEND\n"
	if r, err := parseReview([]byte(good)); err != nil || r.Out != "abc" {
		t.Fatalf("%+v %v", r, err)
	}
	for _, bad := range []string{
		"", "AGENT-RUNNER-RUN1\nrc=0\ntimedout=0\noverflow=0\nout=3\nabc\nEND\n",
		"AGENT-RUNNER-REVIEW1\nrc=0\ntimedout=0\nout=3\nabc\nEND\n",
		"AGENT-RUNNER-REVIEW1\nrc=0\ntimedout=0\noverflow=0\nout=4\nabc\nEND\n",
		"AGENT-RUNNER-REVIEW1\nrc=0\ntimedout=0\noverflow=0\nout=3\nabc\nEND\nx",
		"AGENT-RUNNER-REVIEW1\nrc=0\ntimedout=0\noverflow=1\nout=3\nabc\nEND\n",
		"AGENT-RUNNER-REVIEW1\nrc=256\ntimedout=0\noverflow=0\nout=3\nabc\nEND\n",
		"AGENT-RUNNER-REVIEW1\nrc=0\ntimedout=2\noverflow=0\nout=3\nabc\nEND\n",
		"AGENT-RUNNER-REVIEW1\nrc=00\ntimedout=0\noverflow=0\nout=3\nabc\nEND\n",
		"AGENT-RUNNER-REVIEW1\nrc=0\ntimedout=0\noverflow=0\nout=99999999\nabc\nEND\n",
	} {
		if _, err := parseReview([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
