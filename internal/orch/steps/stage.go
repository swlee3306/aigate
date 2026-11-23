package steps

// Dependency staging in the prepare step (docs/63, M2). Everything here runs only with Config.AgentStage ==
// StageAuto; with StageOff (the default) prepare is the plain call it always was and none of the agent
// wrapper's new commands is ever invoked.
//
// Best effort (D8): whatever goes wrong on the staging path, the task goes on with a PLAIN prepare, and the
// transition note of the prepare step records "deps: ok" or "deps: skipped(<code>)" / "deps: failed(<code>)" with
// a code from the fixed set below. Raw npm, ssh or wrapper output never reaches a note.
//
// Time: stage-have is bounded by vm.StageHaveTimeout (+Grace); a cache miss holds the test VM for at most
// stageBudget (restore, bundle, stage-build and stage-store run inside it); the deps prepare call is bounded by
// vm.DepsPrepareTimeout (20 min = the plain prepare's 10 + the wrapper's 600 s install limit, +Grace) and a
// timeout there degrades to the plain prepare. Typical: seconds with the cache present, a few minutes the first
// time for a lockfile.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync/atomic"
	"time"

	"aigate/internal/gitx"
	"aigate/internal/orch/machine"
	"aigate/internal/orch/store"
	"aigate/internal/orch/vm"
	"aigate/internal/remote"
)

// Values of Config.AgentStage.
const (
	StageOff  = "off"
	StageAuto = "auto"
)

// ValidStageMode reports whether s is "", "off" or "auto" ("" means off).
func ValidStageMode(s string) bool { return s == "" || s == StageOff || s == StageAuto }

const (
	// stageBudget bounds one cache miss while the test VM is held: restore (10 min) + bundle (10 min) +
	// stage-build/stage-store (15 min), with room.
	stageBudget = 40 * time.Minute
	// stageLockWait is how long a cache miss waits for the test VM when a verification holds it; then it gives up
	// (the task goes on without dependencies) rather than queue behind someone else's gate run.
	stageLockWait = 2 * time.Minute
	// lockfileMaxBytes bounds package-lock.json read from the repository.
	lockfileMaxBytes = 64 << 20
)

// depsCodes is the fixed set of reason codes an event may carry (docs/63 D8 and the wrapper's results).
var depsCodes = map[string]bool{
	"no_lockfile": true, "unsupported": true, "disk": true, "build_failed": true, "transfer_failed": true,
	"install_failed": true, "integrity": true, "optional_missing": true, "no_cache": true, "hash_mismatch": true,
	"no_node": true, "old_wrapper": true, "too_large": true, "stage_error": true,
}

// stageDriver is what the staging path needs from the agent VM (*vm.AgentVM). It is checked only in auto mode.
type stageDriver interface {
	StageHave(ctx context.Context, hash string) (bool, error)
	StageStore(ctx context.Context, hash string, r io.Reader) error
	PrepareDeps(ctx context.Context, task, repo, baseSHA, hash string) (string, error)
}

// stageBuilder is what it needs from the test VM's executor (*remote.SSH).
type stageBuilder interface {
	StageBuildFor(ctx context.Context, sha, wantLock string, w io.Writer) (lock string, size int64, err error)
}

var (
	_ stageDriver  = (*vm.AgentVM)(nil)
	_ stageBuilder = (*remote.SSH)(nil)
)

// errStageAborted is what the pipe's writer sees when the store side ended first.
var errStageAborted = errors.New("steps: dependency cache transfer aborted")

// depsResult is "ok", "skipped:<code>" or "failed:<code>".
func skipped(code string) string    { return "skipped:" + code }
func failedDeps(code string) string { return "failed:" + code }

// depsNote renders a result for the transition note, forcing it into the fixed set.
func depsNote(res string) string {
	if res == "ok" {
		return "deps: ok"
	}
	kind, code, ok := strings.Cut(res, ":")
	if !ok || (kind != "skipped" && kind != "failed") || !depsCodes[code] {
		return "deps: failed(stage_error)"
	}
	return "deps: " + kind + "(" + code + ")"
}

func (p *Provider) stageAuto() bool { return p.cfg.AgentStage == StageAuto }

// prepareStaged is the prepare step in auto mode.
func (p *Provider) prepareStaged(ctx context.Context, t store.Task, base string) (machine.Outcome, error) {
	res, prepared := p.stagedPrepare(ctx, t, base)
	if !prepared {
		if err := ctx.Err(); err != nil {
			return machine.Outcome{}, err
		}
		if err := p.cfg.Agent.Prepare(ctx, taskID(t), t.Repo, base); err != nil {
			return machine.Outcome{}, fmt.Errorf("prepare agent vm: %w", err)
		}
	}
	return machine.Outcome{Next: machine.StateAgentRunning, Note: "agent vm prepared | " + depsNote(res)}, nil
}

// stagedPrepare tries the dependency path. prepared reports that the workspace is already prepared (by the
// deps prepare); otherwise res says why not and the caller prepares plainly.
func (p *Provider) stagedPrepare(ctx context.Context, t store.Task, base string) (res string, prepared bool) {
	sd := p.cfg.Agent.(stageDriver) // NewProvider refused auto mode without it
	hash, ok := lockfileHash(t.Repo, base)
	if !ok {
		return skipped("no_lockfile"), false
	}
	if code, bad := p.knownBad(hash); bad {
		return skipped(code), false
	}
	have, err := sd.StageHave(ctx, hash)
	if err != nil {
		return p.stageFail("stage-have", err), false
	}
	if !have {
		if res := p.buildAndStore(ctx, sd, t, base, hash); res != "" {
			return res, false
		}
	}
	deps, err := sd.PrepareDeps(ctx, taskID(t), t.Repo, base, hash)
	if err != nil {
		if errors.Is(err, vm.ErrDepsTimeout) {
			log.Printf("orchd: task %d: prepare with dependencies timed out; preparing plainly", t.ID)
			return failedDeps("install_failed"), false
		}
		log.Printf("orchd: task %d: prepare with dependencies failed (%v); preparing plainly", t.ID, err)
		return failedDeps("stage_error"), false
	}
	if !vm.DepsResultOK(deps) {
		return failedDeps("stage_error"), true
	}
	return deps, true
}

// lockfileHash is the sha256 of package-lock.json AT THE BASE COMMIT (never the working tree or HEAD), and
// whether the base commit has both package.json and package-lock.json.
func lockfileHash(repo, base string) (string, bool) {
	if _, err := gitx.Show(repo, base, "package.json"); err != nil {
		return "", false
	}
	lock, err := gitx.Show(repo, base, "package-lock.json")
	if err != nil || len(lock) == 0 || len(lock) > lockfileMaxBytes {
		return "", false
	}
	h := sha256.Sum256(lock)
	return hex.EncodeToString(h[:]), true
}

// knownBad remembers, for the life of the process, lockfiles the test VM already reported as unusable for
// good (unsupported, too large): asking again would restore the test VM for the same answer on every task.
func (p *Provider) knownBad(hash string) (code string, bad bool) {
	p.stageMu.Lock()
	defer p.stageMu.Unlock()
	code, bad = p.stageBad[hash]
	return
}

func (p *Provider) markBad(hash, res string) {
	code := strings.TrimPrefix(res, "skipped:")
	if res != skipped(code) || (code != "unsupported" && code != "too_large") {
		return
	}
	p.stageMu.Lock()
	defer p.stageMu.Unlock()
	if p.stageBad == nil {
		p.stageBad = map[string]string{}
	}
	if len(p.stageBad) < 256 {
		p.stageBad[hash] = code
	}
}

// stageFail maps an error of an agent VM staging call to a result.
func (p *Provider) stageFail(what string, err error) string {
	switch {
	case errors.Is(err, vm.ErrOldWrapper):
		return skipped("old_wrapper")
	case errors.Is(err, vm.ErrStageDisk):
		return skipped("disk")
	case errors.Is(err, vm.ErrStageTooLarge):
		return skipped("too_large")
	}
	log.Printf("orchd: dependency staging: agent VM %s failed: %v", what, err)
	return failedDeps("stage_error")
}

// lockVM takes the test VM's mutex (the one verify holds from restore to the end of the gate run), waiting at
// most stageLockWait. false: someone else is using the VM; staging must not disturb that.
func (p *Provider) lockVM(ctx context.Context) bool {
	if p.vmMu.TryLock() {
		return true
	}
	wait := p.stageLockWait
	if wait <= 0 {
		wait = stageLockWait
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return false
		case <-tick.C:
			if p.vmMu.TryLock() {
				return true
			}
		}
	}
}

// buildAndStore makes the cache for hash exist on the agent VM: with the test VM held, restore it (as verify
// does), put the base commit there, run stage-build and stream it into stage-store. "" means the cache is
// stored (or turned out to be there already); otherwise the result to record.
func (p *Provider) buildAndStore(ctx context.Context, sd stageDriver, t store.Task, base, hash string) string {
	if !p.lockVM(ctx) {
		log.Printf("orchd: task %d: the test VM is busy; preparing without dependencies", t.ID)
		return failedDeps("stage_error")
	}
	defer p.vmMu.Unlock()
	// someone else (another task of the same lockfile) may have stored it while we waited
	if have, err := sd.StageHave(ctx, hash); err == nil && have {
		return ""
	}
	budget := p.stageBudget
	if budget <= 0 {
		budget = stageBudget
	}
	bctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if p.cfg.RestoreEachJob {
		if err := p.cfg.Test.Restore(bctx); err != nil {
			log.Printf("orchd: task %d: dependency staging: restore of the test VM failed: %v", t.ID, err)
			return failedDeps("stage_error")
		}
	}
	ex, err := p.cfg.Test.Executor()
	if err != nil {
		log.Printf("orchd: task %d: dependency staging: test VM executor: %v", t.ID, err)
		return failedDeps("stage_error")
	}
	defer ex.Close()
	sb, ok := ex.(stageBuilder)
	if !ok {
		log.Printf("orchd: task %d: dependency staging: the test VM executor cannot build a cache", t.ID)
		return failedDeps("stage_error")
	}
	if err := ex.Prepare(bctx, t.Repo, []string{base}); err != nil {
		log.Printf("orchd: task %d: dependency staging: sending the base commit to the test VM failed: %v", t.ID, err)
		return failedDeps("stage_error")
	}
	res := p.stream(bctx, sd, sb, base, hash)
	if res != "" {
		p.markBad(hash, res)
	}
	return res
}

// countWriter counts the bytes that went through.
type countWriter struct {
	w io.Writer
	n atomic.Int64
}

func (c *countWriter) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.n.Add(int64(n))
	return n, err
}

// stream runs stage-build on the test VM and stage-store on the agent VM, joined by a pipe: the tar is never
// held in memory or written to orchd's disk. Both ssh processes are always reaped before it returns: a failure
// on either side cancels the other (the producer's pending write fails when the pipe's reader is closed, the
// consumer's ssh is killed when the context is cancelled) and the producer goroutine is always waited for.
func (p *Provider) stream(ctx context.Context, sd stageDriver, sb stageBuilder, base, hash string) string {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	cw := &countWriter{w: pw}
	var berr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, berr = sb.StageBuildFor(sctx, base, hash, cw)
		if berr != nil {
			cancel() // stop the consumer's ssh, too
		}
		pw.CloseWithError(berr) // nil: a clean end of stream
	}()
	serr := sd.StageStore(sctx, hash, pr)
	pr.CloseWithError(errStageAborted) // unblocks a producer that is still writing
	cancel()
	<-done

	var se *remote.StageError
	switch {
	case berr != nil && !errors.Is(berr, errStageAborted):
		switch {
		case errors.As(berr, &se):
			if se.Code == "build_failed" {
				return failedDeps("build_failed")
			}
			if depsCodes[se.Code] {
				return skipped(se.Code)
			}
			return failedDeps("stage_error")
		case errors.Is(berr, remote.ErrStageLockMismatch):
			return skipped("hash_mismatch")
		case cw.n.Load() == 0:
			log.Printf("orchd: dependency staging: stage-build failed before any data: %v", berr)
			return failedDeps("build_failed")
		}
		log.Printf("orchd: dependency staging: stage-build stream failed: %v", berr)
		return failedDeps("transfer_failed")
	case serr != nil:
		switch {
		case errors.Is(serr, vm.ErrOldWrapper), errors.Is(serr, vm.ErrStageDisk), errors.Is(serr, vm.ErrStageTooLarge):
			return p.stageFail("stage-store", serr)
		}
		log.Printf("orchd: dependency staging: stage-store failed: %v", serr)
		return failedDeps("transfer_failed")
	case berr != nil:
		return failedDeps("stage_error")
	}
	return ""
}
