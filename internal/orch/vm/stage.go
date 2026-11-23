package vm

// Agent VM side of dependency staging (docs/63). Nothing here runs unless the orchestrator is started with
// --agent-stage=auto: with it off no method of this file is ever called, and Prepare is the plain call it always was.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"aigate/internal/remote"
)

// Limits of the staging calls. StageStoreTimeout is docs/63 D4's 15 minutes; DepsPrepareTimeout is the plain
// prepare's 10 minutes plus the wrapper's own install limit (STAGE_INSTALL_TIMEOUT = 600 s): the wrapper's
// watchdog fires first in every normal case, so this one is only the backstop for a wedged wrapper. Grace
// (AgentVM.Grace, default 60 s) is added to both.
const (
	StageHaveTimeout   = 2 * time.Minute
	StageStoreMaxBytes = 1 << 30
	StageStoreTimeout  = 15 * time.Minute
	DepsPrepareTimeout = 10*time.Minute + 10*time.Minute
)

// stageStoreMax is StageStoreMaxBytes; a variable only so that a test can tighten it.
var stageStoreMax int64 = StageStoreMaxBytes

var (
	// ErrOldWrapper means the agent VM's agent-runner does not know the staging commands (it answered "command
	// not allowed", exit 2): it has not been reinstalled yet (docs/63 D10).
	ErrOldWrapper = errors.New("vm: the agent VM's agent-runner does not know the dependency commands (old wrapper)")
	// ErrStageTooLarge means the stream handed to StageStore is over StageStoreMaxBytes; nothing is stored.
	ErrStageTooLarge = errors.New("vm: the dependency cache stream is over the size limit")
	// ErrDepsTimeout means the `prepare <task> deps <h>` call did not answer in time. The workspace is in an
	// unknown state: the caller must run a plain Prepare, which resets it.
	ErrDepsTimeout = errors.New("vm: prepare with dependencies timed out")
	errStoreDone   = errors.New("vm: stage-store finished")
	// ErrStageDisk means the agent VM refused the cache for lack of disk space (wrapper exit 6).
	ErrStageDisk = errors.New("vm: the agent VM has not enough free disk for the dependency cache")

	hashRE = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// depsRE is the fixed result set of `deps=` (the wrapper's, plus stage_error and old_wrapper which only the
	// orchestrator side produces). Nothing else ever reaches an event.
	depsRE = regexp.MustCompile(`^(ok|skipped:(no_lockfile|unsupported|no_node|disk|hash_mismatch|no_cache|old_wrapper)|failed:(install_failed|optional_missing|integrity|stage_error))$`)
)

// DepsResultOK reports whether s is one of the fixed deps results.
func DepsResultOK(s string) bool { return depsRE.MatchString(s) }

func checkHash(h string) error {
	if !hashRE.MatchString(h) {
		return fmt.Errorf("vm: %q is not a lockfile hash", h)
	}
	return nil
}

// isNotAllowed reports whether err is the wrapper refusing the command line (exit 2, "command not allowed").
func isNotAllowed(err error) bool {
	var ee *remote.ExitError
	return errors.As(err, &ee) && ee.Code == 2 && strings.Contains(ee.Stderr, "command not allowed")
}

// StageHave asks whether the npm cache for lockfile hash is stored on the agent VM. An old wrapper gives an
// error wrapping ErrOldWrapper.
func (a *AgentVM) StageHave(ctx context.Context, hash string) (bool, error) {
	if err := checkHash(hash); err != nil {
		return false, err
	}
	ex, err := a.ssh()
	if err != nil {
		return false, err
	}
	cctx, cancel := context.WithTimeout(ctx, StageHaveTimeout+graceOf(a.Grace))
	defer cancel()
	out, err := ex.Call(cctx, "stage-have "+hash, nil, 64, 512)
	if err != nil {
		if isNotAllowed(err) {
			return false, fmt.Errorf("agent stage-have: %w", ErrOldWrapper)
		}
		return false, fmt.Errorf("agent stage-have: %w", err)
	}
	switch string(out) {
	case "AGENT-RUNNER-STAGE-HAVE\n":
		return true, nil
	case "AGENT-RUNNER-STAGE-MISSING\n":
		return false, nil
	}
	return false, fmt.Errorf("agent stage-have: unexpected reply %q", remote.Clip(out))
}

// capReader passes at most max bytes and then fails (and cancels the call, which kills ssh) instead of
// truncating: a stream that is too large must never reach the wrapper as a plausible shorter one.
type capReader struct {
	r      io.Reader
	max    int64
	cancel context.CancelFunc
	n      atomic.Int64 // bytes read (the over-limit byte included)
	over   atomic.Bool
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.over.Load() {
		return 0, ErrStageTooLarge
	}
	if room := c.max + 1 - c.n.Load(); int64(len(p)) > room {
		p = p[:room]
	}
	n, err := c.r.Read(p)
	if c.n.Add(int64(n)) > c.max {
		c.over.Store(true)
		c.cancel()
		return n - 1, ErrStageTooLarge // the one byte over the limit is not forwarded
	}
	return n, err
}

// StageStore streams r (a plain tar of an npm cache, see remote.SSH.StageBuild) to the agent VM's stage-store
// for lockfile hash. Nothing is buffered: ssh reads r as it goes. At most StageStoreMaxBytes are sent
// (ErrStageTooLarge otherwise) and the call has its own StageStoreTimeout (plus Grace). The wrapper
// validates every tar member and stores atomically; the reply's size must equal the bytes sent. A full disk is
// ErrStageDisk, an old wrapper ErrOldWrapper.
func (a *AgentVM) StageStore(ctx context.Context, hash string, r io.Reader) error {
	if err := checkHash(hash); err != nil {
		return err
	}
	ex, err := a.ssh()
	if err != nil {
		return err
	}
	tmo := a.StageStoreTimeout
	if tmo <= 0 {
		tmo = StageStoreTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, tmo+graceOf(a.Grace))
	defer cancel()
	cr := &capReader{r: r, max: stageStoreMax, cancel: cancel}
	// exec waits for a user stdin reader that is blocked in Read even after the process is gone, so the call
	// reads from a pipe of ours that Call's end can always close; the goroutine feeding it ends when r returns
	// (the caller closes its pipe after StageStore, see steps.stream).
	ipr, ipw := io.Pipe()
	stop := context.AfterFunc(cctx, func() { ipr.CloseWithError(cctx.Err()) }) // timeout or cancel: free exec's stdin goroutine
	defer stop()
	go func() {
		_, cerr := io.Copy(ipw, cr)
		ipw.CloseWithError(cerr) // nil: a clean end of stream
	}()
	out, err := ex.Call(cctx, "stage-store "+hash, ipr, 128, 512)
	ipr.CloseWithError(errStoreDone)
	if cr.over.Load() {
		return fmt.Errorf("agent stage-store: %w", ErrStageTooLarge)
	}
	if err != nil {
		var ee *remote.ExitError
		switch {
		case isNotAllowed(err):
			return fmt.Errorf("agent stage-store: %w", ErrOldWrapper)
		case errors.As(err, &ee) && ee.Code == 6:
			return fmt.Errorf("agent stage-store: %w", ErrStageDisk)
		case cctx.Err() == context.DeadlineExceeded && ctx.Err() == nil:
			return fmt.Errorf("agent stage-store: no reply within %v", tmo+graceOf(a.Grace))
		}
		return fmt.Errorf("agent stage-store: %w", err)
	}
	rest, ok := strings.CutPrefix(string(out), "AGENT-RUNNER-STAGE-STORED\nsize=")
	sz, perr := strconv.ParseInt(strings.TrimSuffix(rest, "\n"), 10, 64)
	if !ok || !strings.HasSuffix(rest, "\n") || perr != nil || strconv.FormatInt(sz, 10) != strings.TrimSuffix(rest, "\n") {
		return fmt.Errorf("agent stage-store: unexpected reply %q", remote.Clip(out))
	}
	if sent := cr.n.Load(); sz != sent {
		return fmt.Errorf("agent stage-store: the VM stored %d bytes but %d were sent", sz, sent)
	}
	return nil
}

// PrepareDeps is Prepare for a task whose lockfile hash is hash: the wrapper resets the workspace as usual and
// then, best effort, installs node_modules offline from the cache stored under hash. It returns the wrapper's
// `deps=` result, always one of the fixed set (DepsResultOK): ok, skipped:<code>, failed:<code>. A result the
// wrapper reports for the dependencies never makes the call fail; only the prepare itself does.
//
// An old wrapper rejects the command line (exit 2): PrepareDeps then calls the plain prepare once and returns
// "skipped:old_wrapper". When the call times out it returns ErrDepsTimeout: the caller must run a plain Prepare.
// The call is bounded by DepsPrepareTimeout (plus Grace; AgentVM.DepsTimeout overrides it for tests).
func (a *AgentVM) PrepareDeps(ctx context.Context, task, repo, baseSHA, hash string) (string, error) {
	if err := checkTask(task); err != nil {
		return "", err
	}
	if err := checkHash(hash); err != nil {
		return "", err
	}
	ex, err := a.ssh()
	if err != nil {
		return "", err
	}
	f, cleanup, err := openBundle(repo, baseSHA)
	if err != nil {
		return "", err
	}
	defer cleanup()
	tmo := a.DepsTimeout
	if tmo <= 0 {
		tmo = DepsPrepareTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, tmo+graceOf(a.Grace))
	defer cancel()
	out, err := ex.Call(cctx, "prepare "+task+" deps "+hash, f, 256, 512)
	if err != nil {
		switch {
		case isNotAllowed(err):
			// the old wrapper refused before reading anything: send the bundle again, plainly
			if _, serr := f.Seek(0, io.SeekStart); serr != nil {
				return "", fmt.Errorf("agent prepare: %w", serr)
			}
			if perr := a.prepareCall(ctx, ex, task, baseSHA, f); perr != nil {
				return "", perr
			}
			return "skipped:old_wrapper", nil
		case cctx.Err() == context.DeadlineExceeded && ctx.Err() == nil:
			return "", fmt.Errorf("agent prepare: %w (no reply within %v)", ErrDepsTimeout, tmo+graceOf(a.Grace))
		}
		return "", fmt.Errorf("agent prepare: %w", err)
	}
	head := "AGENT-RUNNER-PREPARE-OK\nbase=" + baseSHA + "\n"
	rest, ok := strings.CutPrefix(string(out), head)
	if !ok {
		return "", fmt.Errorf("agent prepare: unexpected reply %q", remote.Clip(out))
	}
	v, ok := strings.CutPrefix(rest, "deps=")
	v, ok2 := strings.CutSuffix(v, "\n")
	if !ok || !ok2 || !depsRE.MatchString(v) || strings.HasSuffix(v, "old_wrapper") {
		// the workspace is prepared; only the dependency answer is unusable (never shown)
		return "failed:stage_error", nil
	}
	return v, nil
}
