package vm

// Tests of AgentVM.StageHave / StageStore / PrepareDeps (docs/63 M2) against the REAL agent-runner (run locally
// through testdata/fakessh.sh, like vm_test.go), a fake npm and the real node/git, plus shims that play an old
// wrapper, a hanging one and a lying one.

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type agentStageEnv struct {
	*prepFixture
	vm     *AgentVM
	argLog string
}

// newAgentStage builds the prepFixture and an AgentVM whose "ssh" runs wrapperCmd (the real wrapper when empty,
// else a shim script body that may `exec "$REAL"`).
func newAgentStage(t *testing.T, conf, shim string) *agentStageEnv {
	t.Helper()
	f := newPrep(t, conf, lockText(), goodPkg, nil)
	e := &agentStageEnv{prepFixture: f, argLog: filepath.Join(f.sb, "args.log")}
	real, _ := filepath.Abs("../../../infra/agent-runner/agent-runner")
	runner := real
	if shim != "" {
		runner = filepath.Join(f.sb, "shim-runner")
		write(t, runner, "#!/bin/sh\nREAL="+real+"\n"+shim+"\n")
	}
	src, err := os.ReadFile("testdata/fakessh.sh")
	if err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(f.sb, "fakessh.sh")
	hdr := fmt.Sprintf("#!/bin/sh\nAGENT_RUNNER=%s\nAGENT_RUNNER_CONF=%s\nAIGATE_FAKE_ARGLOG=%s\nexport AGENT_RUNNER AGENT_RUNNER_CONF AIGATE_FAKE_ARGLOG\n",
		runner, f.conf, e.argLog)
	write(t, fake, hdr+strings.TrimPrefix(string(src), "#!/bin/sh\n"))
	write(t, filepath.Join(f.sb, "known_hosts"), "agent-vm ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAItest\n")
	e.vm = &AgentVM{Host: "agent-vm", KeyPath: filepath.Join(f.sb, "id"), KnownHosts: filepath.Join(f.sb, "known_hosts"),
		SSHBin: fake, ConnectTimeout: 5 * time.Second, Grace: 10 * time.Second}
	return e
}

// commands returns the remote command of every ssh call, in order.
func (e *agentStageEnv) commands(t *testing.T) []string {
	t.Helper()
	b, _ := os.ReadFile(e.argLog)
	var cmds []string
	for _, call := range strings.Split(string(b), "--call--\n") {
		lines := strings.Split(strings.TrimSpace(call), "\n")
		if len(lines) > 0 && lines[0] != "" {
			cmds = append(cmds, lines[len(lines)-1])
		}
	}
	return cmds
}

func (e *agentStageEnv) cacheTar(t *testing.T) []byte { return goodTar(t) }

func TestAgentStageRoundTrip(t *testing.T) {
	e := newAgentStage(t, "", "")
	ctx := context.Background()
	if have, err := e.vm.StageHave(ctx, e.hash); err != nil || have {
		t.Fatalf("before the store: %v %v", have, err)
	}
	tb := e.cacheTar(t)
	if err := e.vm.StageStore(ctx, e.hash, bytes.NewReader(tb)); err != nil {
		t.Fatal(err)
	}
	if have, err := e.vm.StageHave(ctx, e.hash); err != nil || !have {
		t.Fatalf("after the store: %v %v", have, err)
	}
	deps, err := e.vm.PrepareDeps(ctx, "8", e.repo, e.base, e.hash)
	if err != nil || deps != "ok" {
		t.Fatalf("PrepareDeps: %q %v", deps, err)
	}
	if _, err := os.Stat(filepath.Join(e.ws("8"), "node_modules", "lodash", "package.json")); err != nil {
		t.Fatalf("node_modules was not installed: %v", err)
	}
	want := []string{"stage-have " + e.hash, "stage-store " + e.hash, "stage-have " + e.hash, "prepare 8 deps " + e.hash}
	if got := e.commands(t); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("commands %q, want %q", got, want)
	}
}

func TestAgentPlainPrepareSendsOnlyThePlainCommand(t *testing.T) {
	e := newAgentStage(t, "", "")
	e.putCache(t, e.hash) // a cache that matches changes nothing for a plain prepare
	if err := e.vm.Prepare(context.Background(), "9", e.repo, e.base); err != nil {
		t.Fatal(err)
	}
	if got := e.commands(t); len(got) != 1 || got[0] != "prepare 9" {
		t.Fatalf("commands %q, want exactly [prepare 9]", got)
	}
	if e.npmLog() != "" {
		t.Fatal("npm ran for a plain prepare")
	}
	if _, err := os.Stat(filepath.Join(e.ws("9"), "node_modules")); err == nil {
		t.Fatal("a plain prepare installed node_modules")
	}
}

func TestPrepareDepsWithoutACacheIsSkipped(t *testing.T) {
	e := newAgentStage(t, "", "")
	deps, err := e.vm.PrepareDeps(context.Background(), "8", e.repo, e.base, e.hash)
	if err != nil || deps != "skipped:no_cache" {
		t.Fatalf("%q %v", deps, err)
	}
	if e.npmLog() != "" {
		t.Fatal("npm ran without a cache")
	}
}

func TestPrepareDepsReportsTheWrappersFixedResults(t *testing.T) {
	e := newAgentStage(t, "", "")
	e.putCache(t, e.hash)
	e.mode(t, "fail")
	deps, err := e.vm.PrepareDeps(context.Background(), "8", e.repo, e.base, e.hash)
	if err != nil || deps != "failed:install_failed" {
		t.Fatalf("%q %v", deps, err)
	}
	e.putCache(t, e.hash)
	e.mode(t, "integrity")
	deps, err = e.vm.PrepareDeps(context.Background(), "8", e.repo, e.base, e.hash)
	if err != nil || deps != "failed:integrity" {
		t.Fatalf("%q %v", deps, err)
	}
	if strings.Contains(deps, "secret-token") {
		t.Fatal("npm output leaked into the result")
	}
}

func TestStageStoreErrors(t *testing.T) {
	e := newAgentStage(t, "STAGE_MIN_FREE_KB=100\nSTAGE_FREE_KB_OVERRIDE=10\n", "")
	ctx := context.Background()
	// no disk: the wrapper's exit 6
	err := e.vm.StageStore(ctx, e.hash, bytes.NewReader(e.cacheTar(t)))
	if !errors.Is(err, ErrStageDisk) {
		t.Fatalf("no disk: %v", err)
	}
	// a refused tar is a plain error, not a disk or old-wrapper one
	e2 := newAgentStage(t, "", "")
	bad := mkTar(t, tm{name: "./l", typ: tar.TypeSymlink, link: "/etc"})
	err = e2.vm.StageStore(ctx, e2.hash, bytes.NewReader(bad))
	if err == nil || errors.Is(err, ErrStageDisk) || errors.Is(err, ErrOldWrapper) || !strings.Contains(err.Error(), "tar refused") {
		t.Fatalf("refused tar: %v", err)
	}
	if have, _ := e2.vm.StageHave(ctx, e2.hash); have {
		t.Fatal("a refused tar was stored")
	}
	// a stream that fails mid-way: the error reaches the caller and nothing is stored
	e3 := newAgentStage(t, "", "")
	pr, pw := io.Pipe()
	go func() { pw.Write(e3.cacheTar(t)[:700]); pw.CloseWithError(errors.New("producer died")) }()
	if err := e3.vm.StageStore(ctx, e3.hash, pr); err == nil {
		t.Fatal("a broken stream was stored")
	}
	if have, _ := e3.vm.StageHave(ctx, e3.hash); have {
		t.Fatal("a half stream was stored")
	}
}

func TestStageStoreChecksTheReply(t *testing.T) {
	for name, shim := range map[string]string{
		"size mismatch": `cat > /dev/null; printf 'AGENT-RUNNER-STAGE-STORED\nsize=1\n'`,
		"no header":     `cat > /dev/null; printf 'ok\n'`,
		"junk size":     `cat > /dev/null; printf 'AGENT-RUNNER-STAGE-STORED\nsize=0x10\n'`,
		"empty":         `cat > /dev/null`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newAgentStage(t, "", shim)
			if err := e.vm.StageStore(context.Background(), e.hash, bytes.NewReader(e.cacheTar(t))); err == nil {
				t.Fatal("a bad reply was accepted")
			}
		})
	}
	e := newAgentStage(t, "", `case "$SSH_ORIGINAL_COMMAND" in stage-have*) printf 'AGENT-RUNNER-STAGE-MAYBE\n';; esac`)
	if _, err := e.vm.StageHave(context.Background(), e.hash); err == nil {
		t.Fatal("a bad stage-have reply was accepted")
	}
}

func TestCapReaderNeverForwardsPastTheLimit(t *testing.T) {
	cancelled := 0
	c := &capReader{r: bytes.NewReader(bytes.Repeat([]byte("x"), 100)), max: 40, cancel: func() { cancelled++ }}
	var got int
	var err error
	buf := make([]byte, 16)
	for err == nil {
		var n int
		n, err = c.Read(buf)
		got += n
	}
	if !errors.Is(err, ErrStageTooLarge) || got != 40 || cancelled != 1 {
		t.Fatalf("forwarded %d bytes, err %v, cancelled %d", got, err, cancelled)
	}
	if _, err := c.Read(buf); !errors.Is(err, ErrStageTooLarge) {
		t.Fatalf("after the limit: %v", err)
	}
	// exactly the limit is fine
	c = &capReader{r: bytes.NewReader(bytes.Repeat([]byte("y"), 40)), max: 40, cancel: func() { t.Fatal("cancelled at exactly the limit") }}
	b, err := io.ReadAll(c)
	if err != nil || len(b) != 40 {
		t.Fatalf("at the limit: %d %v", len(b), err)
	}
}

func TestOldWrapper(t *testing.T) {
	shim := `case "$SSH_ORIGINAL_COMMAND" in
"prepare "*" deps "*|stage-have*|stage-store*) echo "agent-runner: command not allowed" >&2; exit 2 ;;
esac
exec "$REAL"`
	e := newAgentStage(t, "", shim)
	ctx := context.Background()
	if _, err := e.vm.StageHave(ctx, e.hash); !errors.Is(err, ErrOldWrapper) {
		t.Fatalf("stage-have: %v", err)
	}
	if err := e.vm.StageStore(ctx, e.hash, bytes.NewReader(e.cacheTar(t))); !errors.Is(err, ErrOldWrapper) {
		t.Fatalf("stage-store: %v", err)
	}
	deps, err := e.vm.PrepareDeps(ctx, "8", e.repo, e.base, e.hash)
	if err != nil || deps != "skipped:old_wrapper" {
		t.Fatalf("PrepareDeps: %q %v", deps, err)
	}
	// the retry was plain, once, and prepared the workspace
	var preps []string
	for _, c := range e.commands(t) {
		if strings.HasPrefix(c, "prepare ") {
			preps = append(preps, c)
		}
	}
	if strings.Join(preps, "|") != "prepare 8 deps "+e.hash+"|prepare 8" {
		t.Fatalf("prepare calls %q", preps)
	}
	if got := git(t, e.ws("8"), "rev-parse", "HEAD"); got != e.base {
		t.Fatalf("workspace HEAD %s", got)
	}
	if _, err := os.Stat(filepath.Join(e.ws("8"), "node_modules")); err == nil {
		t.Fatal("node_modules after an old-wrapper retry")
	}
	// an unrelated exit 2 (not "command not allowed") is not taken for an old wrapper
	e2 := newAgentStage(t, "", `case "$SSH_ORIGINAL_COMMAND" in "prepare "*" deps "*) echo "boom" >&2; exit 2 ;; esac
exec "$REAL"`)
	if _, err := e2.vm.PrepareDeps(ctx, "8", e2.repo, e2.base, e2.hash); err == nil || errors.Is(err, ErrOldWrapper) {
		t.Fatalf("exit 2 without the refusal text: %v", err)
	}
	if got := e2.commands(t); len(got) != 1 {
		t.Fatalf("retried although the wrapper did not refuse the command: %q", got)
	}
}

func TestPrepareDepsTimesOut(t *testing.T) {
	e := newAgentStage(t, "", `case "$SSH_ORIGINAL_COMMAND" in "prepare "*" deps "*) exec sleep 30 ;; esac
exec "$REAL"`)
	e.vm.DepsTimeout, e.vm.Grace = 300*time.Millisecond, 100*time.Millisecond
	start := time.Now()
	_, err := e.vm.PrepareDeps(context.Background(), "8", e.repo, e.base, e.hash)
	if !errors.Is(err, ErrDepsTimeout) {
		t.Fatalf("%v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	// the caller's own cancellation is not a deps timeout
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	e.vm.DepsTimeout = time.Minute
	if _, err := e.vm.PrepareDeps(ctx, "8", e.repo, e.base, e.hash); err == nil || errors.Is(err, ErrDepsTimeout) {
		t.Fatalf("a cancelled caller: %v", err)
	}
	// and a plain Prepare afterwards still works (the degrade path)
	e.vm.Grace = 10 * time.Second
	if err := e.vm.Prepare(context.Background(), "8", e.repo, e.base); err != nil {
		t.Fatal(err)
	}
}

func TestStageStoreHasItsOwnTimeout(t *testing.T) {
	e := newAgentStage(t, "", `case "$SSH_ORIGINAL_COMMAND" in stage-store*) exec sleep 30 ;; esac
exec "$REAL"`)
	e.vm.StageStoreTimeout, e.vm.Grace = 300*time.Millisecond, 100*time.Millisecond
	pr, pw := io.Pipe()
	defer pw.Close()
	go func() { pw.Write([]byte("x")) }()
	done := make(chan error, 1)
	go func() { done <- e.vm.StageStore(context.Background(), e.hash, pr) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "no reply within") {
			t.Fatalf("%v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("StageStore did not stop at its own timeout")
	}
}

func TestPrepareDepsUnusableDepsAnswerKeepsThePreparedWorkspace(t *testing.T) {
	for name, line := range map[string]string{
		"junk code":  "deps=failed:<script>",
		"no deps":    "",
		"our own":    "deps=skipped:old_wrapper", // only orchd may say that
		"two lines":  "deps=ok\ndeps=ok",
		"no newline": "NOEOL",
	} {
		t.Run(name, func(t *testing.T) {
			e := newAgentStage(t, "", "")
			// a shim that prepares plainly with the real wrapper, then lies about the dependencies
			shim := `case "$SSH_ORIGINAL_COMMAND" in "prepare "*" deps "*)
	t=${SSH_ORIGINAL_COMMAND#prepare }; t=${t%% *}
	SSH_ORIGINAL_COMMAND="prepare $t" "$REAL" || exit $?
	` + shimLine(line) + `
	exit 0 ;;
esac
exec "$REAL"`
			e = newAgentStage(t, "", shim)
			deps, err := e.vm.PrepareDeps(context.Background(), "8", e.repo, e.base, e.hash)
			if err != nil || deps != "failed:stage_error" {
				t.Fatalf("%q %v", deps, err)
			}
		})
	}
}

func shimLine(l string) string {
	if l == "NOEOL" {
		return `printf 'deps=ok'`
	}
	if l == "" {
		return `:`
	}
	return fmt.Sprintf("printf '%s\\n'", strings.ReplaceAll(l, "\n", `\n`))
}

func TestDepsResultOK(t *testing.T) {
	for _, s := range []string{"ok", "skipped:no_cache", "skipped:old_wrapper", "failed:integrity", "failed:stage_error"} {
		if !DepsResultOK(s) {
			t.Errorf("%q rejected", s)
		}
	}
	for _, s := range []string{"", "OK", "ok\n", "failed:", "skipped:other", "failed:no_cache", "skipped:integrity", " ok"} {
		if DepsResultOK(s) {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestStageStoreRefusesAStreamOverTheCap(t *testing.T) {
	old := stageStoreMax
	stageStoreMax = 2000
	defer func() { stageStoreMax = old }()
	e := newAgentStage(t, "", "")
	tb := e.cacheTar(t)
	if len(tb) <= 2000 {
		t.Fatalf("test tar is only %d bytes", len(tb))
	}
	err := e.vm.StageStore(context.Background(), e.hash, bytes.NewReader(tb))
	if !errors.Is(err, ErrStageTooLarge) {
		t.Fatalf("%v", err)
	}
	if have, _ := e.vm.StageHave(context.Background(), e.hash); have {
		t.Fatal("an over-limit stream was stored")
	}
}
