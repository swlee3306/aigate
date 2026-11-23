package steps

// Tests of the dependency staging path of the prepare step (docs/63 M2) with fake agent and test VMs.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"aigate/internal/gate"
	"aigate/internal/orch/machine"
	"aigate/internal/orch/store"
	"aigate/internal/orch/vm"
	"aigate/internal/remote"
	"aigate/internal/report"
	"aigate/internal/rules"
)

const lockV1 = "{\n  \"lockfileVersion\": 3,\n  \"packages\": {}\n}\n"
const pkgOnly = "<package.json only>"
const lockV2 = "{\n  \"lockfileVersion\": 3,\n  \"packages\": {\"x\": {}}\n}\n"

func sum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// stageAgent is an agent VM that also has the staging calls. Every call is logged in order.
type stageAgent struct {
	*fakeAgent
	smu                        sync.Mutex
	calls                      []string
	have                       map[string]bool
	stored                     map[string][]byte
	haveErr, storeErr, depsErr error
	storeFailAfter             int    // with storeErr: read this many bytes first
	depsRes                    string // default "ok"
	depsBlock                  bool   // block until the context is done
	haveHashes                 []string
	storeReadErr               error
}

func newStageAgent() *stageAgent {
	return &stageAgent{fakeAgent: &fakeAgent{head: fakeHead}, have: map[string]bool{}, stored: map[string][]byte{}}
}

func (a *stageAgent) log(s string) { a.smu.Lock(); a.calls = append(a.calls, s); a.smu.Unlock() }
func (a *stageAgent) count(prefix string) int {
	a.smu.Lock()
	defer a.smu.Unlock()
	n := 0
	for _, c := range a.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (a *stageAgent) StageHave(_ context.Context, hash string) (bool, error) {
	a.log("have")
	a.smu.Lock()
	defer a.smu.Unlock()
	a.haveHashes = append(a.haveHashes, hash)
	return a.have[hash], a.haveErr
}

func (a *stageAgent) StageStore(ctx context.Context, hash string, r io.Reader) error {
	a.log("store")
	var buf bytes.Buffer
	if a.storeErr != nil {
		_, _ = io.CopyN(&buf, r, int64(a.storeFailAfter))
		return a.storeErr
	}
	_, err := io.Copy(&buf, r)
	if err != nil {
		a.smu.Lock()
		a.storeReadErr = err
		a.smu.Unlock()
		return err
	}
	a.smu.Lock()
	a.stored[hash] = buf.Bytes()
	a.have[hash] = true
	a.smu.Unlock()
	return nil
}

func (a *stageAgent) PrepareDeps(ctx context.Context, task, repo, base, hash string) (string, error) {
	a.log("deps " + hash)
	if a.depsBlock {
		<-ctx.Done()
		return "", ctx.Err()
	}
	if a.depsErr != nil {
		return "", a.depsErr
	}
	if a.depsRes != "" {
		return a.depsRes, nil
	}
	return "ok", nil
}

// stageExec is the test VM's executor with stage-build.
type stageExec struct {
	mu          sync.Mutex
	prepared    [][]string
	built       []string // wanted locks
	data        []byte
	buildErr    error // returned (after failAfter bytes) instead of success
	failAfter   int
	lock        string // the lock the VM "computes" (default: the wanted one)
	block       bool   // block until the context is done, after writing failAfter bytes
	writeErr    error  // what a Write to the pipe returned
	returned    chan struct{}
	prepareErr  error
	closeCalls  int
	started     chan struct{}
	startedOnce sync.Once
}

func newStageExec(n int) *stageExec {
	d := make([]byte, n)
	for i := range d {
		d[i] = byte(i*31 + i/251)
	}
	return &stageExec{data: d, returned: make(chan struct{}), started: make(chan struct{})}
}

func (x *stageExec) Prepare(_ context.Context, _ string, shas []string) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.prepared = append(x.prepared, shas)
	return x.prepareErr
}
func (x *stageExec) RunCheck(context.Context, gate.CheckRequest) (gate.CheckOutput, error) {
	return gate.CheckOutput{}, errors.New("unused")
}
func (x *stageExec) Close() error { x.mu.Lock(); x.closeCalls++; x.mu.Unlock(); return nil }

func (x *stageExec) StageBuildFor(ctx context.Context, sha, want string, w io.Writer) (string, int64, error) {
	x.mu.Lock()
	x.built = append(x.built, want)
	x.mu.Unlock()
	defer close(x.returned)
	lock := x.lock
	if lock == "" {
		lock = want
	}
	if want != "" && lock != want {
		return "", 0, remote.ErrStageLockMismatch
	}
	if x.buildErr != nil && x.failAfter == 0 && !x.block {
		return "", 0, x.buildErr
	}
	const chunk = 64 << 10
	for off := 0; off < len(x.data); off += chunk {
		if x.failAfter > 0 && off >= x.failAfter {
			if x.block {
				x.startedOnce.Do(func() { close(x.started) })
				<-ctx.Done()
				return "", 0, ctx.Err()
			}
			return "", 0, x.buildErr
		}
		end := min(off+chunk, len(x.data))
		if _, err := w.Write(x.data[off:end]); err != nil {
			x.mu.Lock()
			x.writeErr = err
			x.mu.Unlock()
			return "", 0, fmt.Errorf("stage payload: %w", err)
		}
		select {
		case <-ctx.Done():
			return "", 0, ctx.Err()
		default:
		}
	}
	return lock, int64(len(x.data)), nil
}

type stageEnvT struct {
	*env
	sa *stageAgent
	sx *stageExec
}

// newStaged builds a task over a repo whose base commit has package.json and (lock != "") package-lock.json.
func newStaged(t *testing.T, mode, lock string, mod func(*Config, *stageEnvT)) *stageEnvT {
	t.Helper()
	repo, base := toyRepo(t)
	switch lock {
	case "": // not an npm project
	case pkgOnly: // package.json but no lockfile
		writeFile(t, repo, "package.json", "{\"name\":\"app\"}\n")
		base = commitAll(t, repo, "package.json")
	default:
		writeFile(t, repo, "package.json", "{\"name\":\"app\"}\n")
		writeFile(t, repo, "package-lock.json", lock)
		base = commitAll(t, repo, "npm files")
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "o.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	se := &stageEnvT{sa: newStageAgent(), sx: newStageExec(3<<20 + 123)}
	test := &fakeTest{exec: func() gate.Executor { return se.sx }}
	e := &env{t: t, st: st, repo: repo, base: base, agent: se.sa.fakeAgent, test: test}
	se.env = e
	cfg := DefaultConfig()
	cfg.Agent, cfg.Test = se.sa, test
	cfg.AgentStage = mode
	cfg.ReportDir = filepath.Join(t.TempDir(), "reports")
	cfg.GateHome = t.TempDir()
	cfg.Gate = func(_ context.Context, o gate.Options) (report.Report, error) {
		return report.Report{SchemaVersion: 1, Category: rules.CategoryOK, Repo: o.Repo, Base: o.Base, Head: o.Head}, nil
	}
	if mod != nil {
		mod(&cfg, se)
	}
	e.p, err = NewProvider(st, cfg)
	if err != nil {
		t.Fatal(err)
	}
	e.m = machine.New(st, e.p.Steps(), e.p.MachineOptions()...)
	e.id, err = st.CreateTask(context.Background(), store.Task{Repo: repo, Base: base, Prompt: "do it", Class: "docs", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	return se
}

var depsNoteRE = regexp.MustCompile(`^agent vm prepared \| deps: (ok|(skipped|failed)\((no_lockfile|unsupported|disk|build_failed|transfer_failed|install_failed|integrity|optional_missing|no_cache|hash_mismatch|no_node|old_wrapper|too_large|stage_error)\))$`)

// prepNote is the note of the transition out of preparing; it must be in the fixed form.
func (s *stageEnvT) prepNote() string {
	s.t.Helper()
	n := s.noteFor(machine.StateAgentRunning)
	if !depsNoteRE.MatchString(n) {
		s.t.Fatalf("note %q is not in the fixed deps form", n)
	}
	return strings.TrimPrefix(n, "agent vm prepared | ")
}

func mustDone(t *testing.T, e *env) {
	t.Helper()
	if tk := e.drain(); tk.State != machine.StateDone {
		t.Fatalf("state %s, error %q, events %+v", tk.State, tk.ErrorText, e.events())
	}
}

// ---- off: nothing changes ----

func TestStageOffCallsNothingAndKeepsTheNote(t *testing.T) {
	for _, mode := range []string{"", StageOff} {
		t.Run("mode="+mode, func(t *testing.T) {
			s := newStaged(t, mode, lockV1, nil)
			mustDone(t, s.env)
			if len(s.sa.calls) != 0 {
				t.Fatalf("stage calls with staging off: %v", s.sa.calls)
			}
			if len(s.sx.prepared) != 0 || len(s.sx.built) != 0 {
				t.Fatalf("the test VM was used by prepare: %v %v", s.sx.prepared, s.sx.built)
			}
			if s.agent.prepares != 1 || s.agent.lastBase != s.base {
				t.Fatalf("plain prepare: %d (base %q)", s.agent.prepares, s.agent.lastBase)
			}
			if got := s.noteFor(machine.StateAgentRunning); got != "agent vm prepared" {
				t.Fatalf("note %q", got)
			}
			if s.test.restores != 1 { // the verification's only
				t.Fatalf("restores %d", s.test.restores)
			}
		})
	}
}

func TestStageOffWorksWithAnAgentWithoutStagingCalls(t *testing.T) {
	e := newEnv(t, nil) // the plain fakeAgent
	mustDone(t, e)
	if got := e.noteFor(machine.StateAgentRunning); got != "agent vm prepared" {
		t.Fatalf("note %q", got)
	}
}

func TestNewProviderChecksTheStageMode(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "o.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mk := func(mode string, a AgentDriver) error {
		cfg := DefaultConfig()
		cfg.Agent, cfg.Test, cfg.ReportDir, cfg.AgentStage = a, &fakeTest{}, t.TempDir(), mode
		_, err := NewProvider(st, cfg)
		return err
	}
	if err := mk("on", newStageAgent()); err == nil {
		t.Error("an unknown mode was accepted")
	}
	if err := mk(StageAuto, &fakeAgent{}); err == nil {
		t.Error("auto without the staging calls was accepted")
	}
	for _, mode := range []string{"", StageOff, StageAuto} {
		if err := mk(mode, newStageAgent()); err != nil {
			t.Errorf("%q: %v", mode, err)
		}
	}
	if err := mk(StageOff, &fakeAgent{}); err != nil {
		t.Errorf("off with a plain agent: %v", err)
	}
}

// ---- auto ----

func TestAutoCachePresentOnlyDepsPrepare(t *testing.T) {
	s := newStaged(t, StageAuto, lockV1, func(_ *Config, s *stageEnvT) { s.sa.have[sum(lockV1)] = true })
	mustDone(t, s.env)
	if got := s.prepNote(); got != "deps: ok" {
		t.Fatalf("deps note %q", got)
	}
	if got := strings.Join(s.sa.calls, ","); got != "have,deps "+sum(lockV1) {
		t.Fatalf("calls %q", got)
	}
	if s.agent.prepares != 0 {
		t.Fatalf("a plain prepare ran as well (%d)", s.agent.prepares)
	}
	if s.test.restores != 1 || len(s.sx.prepared) != 0 || len(s.sx.built) != 0 {
		t.Fatalf("the test VM was used: restores %d prepared %v built %v", s.test.restores, s.sx.prepared, s.sx.built)
	}
}

func TestAutoCacheMissingBuildsStoresThenDepsPrepare(t *testing.T) {
	s := newStaged(t, StageAuto, lockV1, nil)
	mustDone(t, s.env)
	h := sum(lockV1)
	if got := s.prepNote(); got != "deps: ok" {
		t.Fatalf("deps note %q", got)
	}
	// order: have (miss), have again under the VM lock, store, deps
	if got := strings.Join(s.sa.calls, ","); got != "have,have,store,deps "+h {
		t.Fatalf("calls %q", got)
	}
	// the bytes that were streamed arrived intact
	got := s.sa.stored[h]
	if len(got) != len(s.sx.data) || sha256.Sum256(got) != sha256.Sum256(s.sx.data) {
		t.Fatalf("stored %d bytes (want %d), sha differs: %v", len(got), len(s.sx.data), sha256.Sum256(got) != sha256.Sum256(s.sx.data))
	}
	if s.test.restores != 2 { // staging's and the verification's
		t.Fatalf("restores %d", s.test.restores)
	}
	if len(s.sx.prepared) != 1 || len(s.sx.prepared[0]) != 1 || s.sx.prepared[0][0] != s.base {
		t.Fatalf("test VM prepare: %v", s.sx.prepared)
	}
	if len(s.sx.built) != 1 || s.sx.built[0] != h {
		t.Fatalf("stage-build was asked for lock %v", s.sx.built)
	}
	if s.sx.closeCalls == 0 {
		t.Fatal("the executor was not closed")
	}
	if s.agent.prepares != 0 {
		t.Fatalf("plain prepare ran %d times", s.agent.prepares)
	}
}

func TestAutoNonNpmRepoPreparesPlainly(t *testing.T) {
	for _, lock := range []string{"", pkgOnly} {
		t.Run("lock="+lock, func(t *testing.T) {
			s := newStaged(t, StageAuto, lock, nil)
			mustDone(t, s.env)
			if got := s.prepNote(); got != "deps: skipped(no_lockfile)" {
				t.Fatalf("note %q", got)
			}
			if len(s.sa.calls) != 0 || len(s.sx.built) != 0 || len(s.sx.prepared) != 0 {
				t.Fatalf("staging calls for a non-npm repo: %v", s.sa.calls)
			}
			if s.agent.prepares != 1 {
				t.Fatalf("plain prepares %d", s.agent.prepares)
			}
		})
	}
}

func TestAutoLockfileHashComesFromTheBaseCommit(t *testing.T) {
	s := newStaged(t, StageAuto, lockV1, func(_ *Config, s *stageEnvT) {})
	// later work on main (HEAD) and an uncommitted edit change the lockfile; the task's base does not
	writeFile(t, s.repo, "package-lock.json", lockV2)
	commitAll(t, s.repo, "lock moved on")
	writeFile(t, s.repo, "package-lock.json", lockV2+"\n")
	mustDone(t, s.env)
	if len(s.sa.haveHashes) == 0 {
		t.Fatal("stage-have never asked")
	}
	for _, h := range s.sa.haveHashes {
		if h != sum(lockV1) || h == sum(lockV2) {
			t.Fatalf("stage-have asked for %s, want the base's %s", h, sum(lockV1))
		}
	}
	if got := s.sx.built[0]; got != sum(lockV1) {
		t.Fatalf("stage-build wanted %s", got)
	}
}

func TestAutoBuildErrorsMapToFixedCodes(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		failAfter int
		lock      string
		want      string
	}{
		{"no_lockfile", &remote.StageError{Code: "no_lockfile"}, 0, "", "deps: skipped(no_lockfile)"},
		{"unsupported", &remote.StageError{Code: "unsupported"}, 0, "", "deps: skipped(unsupported)"},
		{"too_large", &remote.StageError{Code: "too_large"}, 0, "", "deps: skipped(too_large)"},
		{"build_failed", &remote.StageError{Code: "build_failed"}, 0, "", "deps: failed(build_failed)"},
		{"unknown frame code", &remote.StageError{Code: "weird <b>"}, 0, "", "deps: failed(stage_error)"},
		{"ssh failure before any data", errors.New("ssh connection failed (exit 255): secret-token-from-stderr"), 0, "", "deps: failed(build_failed)"},
		{"stream failure after data", errors.New("malformed stage reply: truncated payload secret-token"), 512 << 10, "", "deps: failed(transfer_failed)"},
		{"lock mismatch", nil, 0, strings.Repeat("a", 64), "deps: skipped(hash_mismatch)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newStaged(t, StageAuto, lockV1, func(_ *Config, s *stageEnvT) {
				s.sx.buildErr, s.sx.failAfter, s.sx.lock = c.err, c.failAfter, c.lock
			})
			mustDone(t, s.env)
			if got := s.prepNote(); got != c.want {
				t.Fatalf("note %q, want %q", got, c.want)
			}
			if s.agent.prepares != 1 {
				t.Fatalf("plain prepares %d (the task must go on prepared plainly)", s.agent.prepares)
			}
			if s.sa.count("deps") != 0 {
				t.Fatalf("a deps prepare ran after a failed build: %v", s.sa.calls)
			}
			for _, ev := range s.events() {
				if strings.Contains(ev.Note, "secret-token") {
					t.Fatalf("raw error text in an event: %q", ev.Note)
				}
			}
			select {
			case <-s.sx.returned:
			default:
				t.Fatal("the producer was still running when prepare returned")
			}
		})
	}
}

func TestAutoUnsupportedLockfileIsNotAskedTwice(t *testing.T) {
	s := newStaged(t, StageAuto, lockV1, func(_ *Config, s *stageEnvT) { s.sx.buildErr = &remote.StageError{Code: "unsupported"} })
	mustDone(t, s.env)
	if len(s.sx.built) != 1 {
		t.Fatalf("built %d times", len(s.sx.built))
	}
	// a second task on the same lockfile does not restore the test VM again for the same answer
	restores := s.test.restores
	id2, err := s.st.CreateTask(context.Background(), store.Task{Repo: s.repo, Base: s.base, Prompt: "again", Class: "docs", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	s.id = id2
	mustDone(t, s.env)
	if len(s.sx.built) != 1 {
		t.Fatalf("an unsupported lockfile was built for again: %d", len(s.sx.built))
	}
	if got := s.prepNote(); got != "deps: skipped(unsupported)" {
		t.Fatalf("second note %q", got)
	}
	if s.test.restores != restores+1 { // only the second task's verification
		t.Fatalf("restores %d -> %d", restores, s.test.restores)
	}
}

func TestAutoStoreErrorsMapToFixedCodes(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"disk", fmt.Errorf("agent stage-store: %w", vm.ErrStageDisk), "deps: skipped(disk)"},
		{"old wrapper", fmt.Errorf("agent stage-store: %w", vm.ErrOldWrapper), "deps: skipped(old_wrapper)"},
		{"too large", fmt.Errorf("agent stage-store: %w", vm.ErrStageTooLarge), "deps: skipped(too_large)"},
		{"tar refused", errors.New("remote command failed (exit 3): agent-runner: tar refused: secret-token"), "deps: failed(transfer_failed)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newStaged(t, StageAuto, lockV1, func(_ *Config, s *stageEnvT) {
				s.sa.storeErr, s.sa.storeFailAfter = c.err, 700<<10
			})
			mustDone(t, s.env)
			if got := s.prepNote(); got != c.want {
				t.Fatalf("note %q, want %q", got, c.want)
			}
			if s.agent.prepares != 1 || s.sa.count("deps") != 0 {
				t.Fatalf("plain prepares %d, calls %v", s.agent.prepares, s.sa.calls)
			}
			// the producer was stopped by the failing consumer: its write failed and it has returned
			select {
			case <-s.sx.returned:
			default:
				t.Fatal("the stage-build producer is still running after prepare returned")
			}
			s.sx.mu.Lock()
			werr := s.sx.writeErr
			s.sx.mu.Unlock()
			if !errors.Is(werr, errStageAborted) {
				t.Fatalf("the producer's write error was %v, want the abort", werr)
			}
			for _, ev := range s.events() {
				if strings.Contains(ev.Note, "secret-token") {
					t.Fatalf("raw error text in an event: %q", ev.Note)
				}
			}
		})
	}
}

func TestAutoProducerFailureMidStreamStopsTheConsumer(t *testing.T) {
	s := newStaged(t, StageAuto, lockV1, func(_ *Config, s *stageEnvT) {
		s.sx.buildErr, s.sx.failAfter = errors.New("ssh: the stream broke"), 900<<10
	})
	mustDone(t, s.env)
	if got := s.prepNote(); got != "deps: failed(transfer_failed)" {
		t.Fatalf("note %q", got)
	}
	s.sa.smu.Lock()
	rerr := s.sa.storeReadErr
	s.sa.smu.Unlock()
	if rerr == nil {
		t.Fatal("the consumer saw a clean end of stream from a failed producer")
	}
	if len(s.sa.stored) != 0 || s.sa.have[sum(lockV1)] {
		t.Fatal("a partial cache was recorded as stored")
	}
	if s.agent.prepares != 1 {
		t.Fatalf("plain prepares %d", s.agent.prepares)
	}
}

func TestAutoContextCancelReapsTheStream(t *testing.T) {
	s := newStaged(t, StageAuto, lockV1, func(_ *Config, s *stageEnvT) {
		s.sx.buildErr, s.sx.failAfter, s.sx.block = errors.New("unused"), 300<<10, true
	})
	ctx, cancel := context.WithCancel(context.Background())
	tk := s.task()
	done := make(chan error, 1)
	go func() { _, err := s.p.prepare(ctx, tk); done <- err }()
	select {
	case <-s.sx.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the build never started")
	}
	cancel() // orchd shutting down
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("prepare returned %v, want the cancellation", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("prepare did not return after the cancellation")
	}
	select {
	case <-s.sx.returned:
	default:
		t.Fatal("the producer outlived prepare")
	}
	if s.agent.prepares != 0 {
		t.Fatalf("a plain prepare ran on a cancelled context (%d)", s.agent.prepares)
	}
	if !s.p.vmMu.TryLock() {
		t.Fatal("the test VM lock was not released")
	}
	s.p.vmMu.Unlock()
}

func TestAutoOldWrapper(t *testing.T) {
	// the driver's retry already prepared plainly and says so
	s := newStaged(t, StageAuto, lockV1, func(_ *Config, s *stageEnvT) {
		s.sa.have[sum(lockV1)] = true
		s.sa.depsRes = "skipped:old_wrapper"
	})
	mustDone(t, s.env)
	if got := s.prepNote(); got != "deps: skipped(old_wrapper)" {
		t.Fatalf("note %q", got)
	}
	if s.agent.prepares != 0 {
		t.Fatalf("a second plain prepare ran (%d)", s.agent.prepares)
	}
	// an old wrapper that does not know stage-have: no staging at all, a plain prepare
	s2 := newStaged(t, StageAuto, lockV1, func(_ *Config, s *stageEnvT) {
		s.sa.haveErr = fmt.Errorf("agent stage-have: %w", vm.ErrOldWrapper)
	})
	mustDone(t, s2.env)
	if got := s2.prepNote(); got != "deps: skipped(old_wrapper)" {
		t.Fatalf("note %q", got)
	}
	if s2.agent.prepares != 1 || s2.sa.count("store") != 0 || len(s2.sx.built) != 0 {
		t.Fatalf("prepares %d calls %v", s2.agent.prepares, s2.sa.calls)
	}
}

func TestAutoDepsPrepareFailuresDegrade(t *testing.T) {
	cases := []struct {
		name  string
		res   string
		err   error
		want  string
		plain int
	}{
		{"timeout", "", fmt.Errorf("agent prepare: %w", vm.ErrDepsTimeout), "deps: failed(install_failed)", 1},
		{"other error", "", errors.New("ssh connection failed (exit 255): secret-token"), "deps: failed(stage_error)", 1},
		{"wrapper: install failed", "failed:install_failed", nil, "deps: failed(install_failed)", 0},
		{"wrapper: integrity", "failed:integrity", nil, "deps: failed(integrity)", 0},
		{"wrapper: optional missing", "failed:optional_missing", nil, "deps: failed(optional_missing)", 0},
		{"wrapper: skipped no_cache", "skipped:no_cache", nil, "deps: skipped(no_cache)", 0},
		{"wrapper: skipped no_node", "skipped:no_node", nil, "deps: skipped(no_node)", 0},
		{"wrapper: skipped hash_mismatch", "skipped:hash_mismatch", nil, "deps: skipped(hash_mismatch)", 0},
		{"wrapper: skipped disk", "skipped:disk", nil, "deps: skipped(disk)", 0},
		{"wrapper: skipped unsupported", "skipped:unsupported", nil, "deps: skipped(unsupported)", 0},
		{"a result outside the fixed set", "failed:<script>", nil, "deps: failed(stage_error)", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newStaged(t, StageAuto, lockV1, func(_ *Config, s *stageEnvT) {
				s.sa.have[sum(lockV1)] = true
				s.sa.depsRes, s.sa.depsErr = c.res, c.err
			})
			mustDone(t, s.env)
			if got := s.prepNote(); got != c.want {
				t.Fatalf("note %q, want %q", got, c.want)
			}
			if s.agent.prepares != c.plain {
				t.Fatalf("plain prepares %d, want %d", s.agent.prepares, c.plain)
			}
			for _, ev := range s.events() {
				if strings.Contains(ev.Note, "secret-token") || strings.Contains(ev.Note, "<script>") {
					t.Fatalf("raw text in an event: %q", ev.Note)
				}
			}
		})
	}
}

// A prepare that fails for real (plain prepare fails too) is an infrastructure error and is retried by the
// machine as before; the retry stages again (cheaply: the cache is there by then).
func TestAutoPrepareRetryKeepsWorking(t *testing.T) {
	s := newStaged(t, StageAuto, lockV1, func(_ *Config, s *stageEnvT) {
		s.sa.depsErr = errors.New("ssh connection failed (exit 255)")
		s.sa.prepareErr = errors.New("ssh connection failed (exit 255)")
	})
	if err := s.m.Tick(context.Background()); err != nil { // queued -> preparing
		t.Fatal(err)
	}
	if err := s.m.Tick(context.Background()); err != nil { // prepare fails
		t.Fatal(err)
	}
	tk := s.task()
	if tk.State != machine.StateError || tk.Attempts != 1 {
		t.Fatalf("state %s attempts %d", tk.State, tk.Attempts)
	}
	s.sa.depsErr, s.sa.prepareErr = nil, nil
	mustDone(t, s.env)
	if got := s.prepNote(); got != "deps: ok" {
		t.Fatalf("note after the retry %q", got)
	}
	if s.sa.count("store") != 1 {
		t.Fatalf("the cache was stored %d times", s.sa.count("store"))
	}
}

func TestAutoRespectsTheTestVMLock(t *testing.T) {
	s := newStaged(t, StageAuto, lockV1, func(_ *Config, s *stageEnvT) {})
	s.p.stageLockWait = 50 * time.Millisecond
	s.p.vmMu.Lock() // a verification is using the test VM
	tk := s.task()
	start := time.Now()
	out, err := func() (machine.Outcome, error) {
		defer s.p.vmMu.Unlock()
		return s.p.prepare(context.Background(), tk)
	}()
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("waited far too long for the busy test VM")
	}
	if out.Note != "agent vm prepared | deps: failed(stage_error)" {
		t.Fatalf("note %q", out.Note)
	}
	if s.test.restores != 0 || len(s.sx.prepared) != 0 || len(s.sx.built) != 0 {
		t.Fatalf("staging used the test VM while it was busy: restores %d", s.test.restores)
	}
	if s.agent.prepares != 1 {
		t.Fatalf("plain prepares %d", s.agent.prepares)
	}
	// with the cache present the test VM is not needed at all, busy or not
	s.sa.have[sum(lockV1)] = true
	s.p.vmMu.Lock()
	out, err = s.p.prepare(context.Background(), tk)
	s.p.vmMu.Unlock()
	if err != nil || out.Note != "agent vm prepared | deps: ok" {
		t.Fatalf("cache hit while the VM is busy: %q %v", out.Note, err)
	}
}

func TestStagingWaitsForARunningVerification(t *testing.T) {
	s := newStaged(t, StageAuto, lockV1, func(_ *Config, s *stageEnvT) {})
	s.p.stageLockWait = 10 * time.Second
	s.p.vmMu.Lock()
	tk := s.task()
	done := make(chan machine.Outcome, 1)
	go func() { o, _ := s.p.prepare(context.Background(), tk); done <- o }()
	time.Sleep(100 * time.Millisecond)
	if len(s.sx.built) != 0 {
		t.Fatal("staging started while the VM was held")
	}
	s.p.vmMu.Unlock() // the verification ends
	select {
	case o := <-done:
		if o.Note != "agent vm prepared | deps: ok" {
			t.Fatalf("note %q", o.Note)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("staging never ran after the VM was released")
	}
}

func TestDepsNoteIsAlwaysInTheFixedSet(t *testing.T) {
	for _, in := range []string{"", "ok", "skipped:", "skipped:x", "failed:<b>", "weird:stage_error", "skipped:no_lockfile\nfailed:disk",
		"failed:stage_error", "skipped:old_wrapper", "failed:" + strings.Repeat("a", 500)} {
		out := "agent vm prepared | " + depsNote(in)
		if !depsNoteRE.MatchString(out) {
			t.Errorf("%q -> %q", in, out)
		}
	}
	if depsNote("skipped:no_cache") != "deps: skipped(no_cache)" || depsNote("ok") != "deps: ok" {
		t.Error("a valid result was changed")
	}
	if len(depsCodes) != 14 {
		t.Errorf("%d codes in the fixed set", len(depsCodes))
	}
}
