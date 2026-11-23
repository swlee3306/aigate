package remote

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// StageMaxBytes caps the npm cache tar a stage-build reply may carry (docs/63 D4); the wrapper enforces the
// same cap, and the stream is cut here the moment it would be exceeded.
const StageMaxBytes = 1 << 30

// StageBuildTimeout bounds one whole stage-build call (D4: 15 minutes) before Grace is added.
const StageBuildTimeout = 15 * time.Minute

// Limits passed to the wrapper, which only accepts values at or below its own fixed maxima (1 GiB, 600 s).
// Variables only so that a test can tighten them.
var (
	stageMax         int64 = StageMaxBytes
	stageTimeoutSecs       = 600
)

var (
	stageLockRE = regexp.MustCompile(`^[0-9a-f]{64}$`)
	stageCodeRE = regexp.MustCompile(`^(no_lockfile|unsupported|build_failed|too_large)$`)
)

// errStageEOF marks a reply that ended early: the process has usually died, and its exit status says why.
var errStageEOF = errors.New("reply ended early")

// StageError is a build the VM reported as failed, with one of the fixed codes
// no_lockfile, unsupported, build_failed, too_large.
type StageError struct{ Code string }

func (e *StageError) Error() string { return "stage-build failed: " + e.Code }

// StageBuild asks the VM to build the npm cache of the lockfile at commit sha (which must already be in the
// bare repository at RepoDir: call Prepare first) and streams the plain tar of that cache to w. It returns the
// sha256 of package-lock.json the VM computed and the tar size. The tar is never held in memory. On any error
// (including a *StageError) what was already written to w must be discarded by the caller.
//
// The reply frame is
//
//	AIGATE-STAGE1\nlock=<64 hex>\nsize=<N>\n<exactly N raw bytes>
//
// or AIGATE-STAGE1-FAIL\ncode=<fixed code>\n, and nothing after either.
func (e *SSH) StageBuild(ctx context.Context, sha string, w io.Writer) (lock string, size int64, err error) {
	return e.StageBuildFor(ctx, sha, "", w)
}

// ErrStageLockMismatch means the VM built the cache of a different package-lock.json than the caller expected.
var ErrStageLockMismatch = errors.New("stage-build: the VM's lockfile hash differs from the expected one")

// StageBuildFor is StageBuild that also checks the lock the VM reports against wantLock (when not empty) as
// soon as the header arrives, BEFORE any payload byte reaches w: a mismatch fails with ErrStageLockMismatch and
// nothing is written. The orchestrator uses it so that a cache is never stored under a hash it was not built for.
func (e *SSH) StageBuildFor(ctx context.Context, sha, wantLock string, w io.Writer) (lock string, size int64, err error) {
	if wantLock != "" && !stageLockRE.MatchString(wantLock) {
		return "", 0, fmt.Errorf("remote: %q is not a lockfile hash", wantLock)
	}
	if !shaRE.MatchString(sha) {
		return "", 0, fmt.Errorf("remote: %q is not a full commit id", sha)
	}
	var rb [8]byte
	if _, err := rand.Read(rb[:]); err != nil {
		return "", 0, err
	}
	rid := hex.EncodeToString(rb[:])
	cmd, err := remoteCmd("stage-build", []string{e.cfg.RepoDir, e.cfg.WorkDir, rid, sha, strconv.FormatInt(stageMax, 10), strconv.Itoa(stageTimeoutSecs)})
	if err != nil {
		return "", 0, err
	}
	cctx, cancel := context.WithTimeout(ctx, StageBuildTimeout+e.cfg.Grace)
	defer cancel()
	c := exec.CommandContext(cctx, e.bin, append(e.sshArgs(), "--", cmd)...)
	c.WaitDelay = 2 * time.Second
	stderr := &capBuf{max: 512}
	c.Stderr = stderr
	out, err := c.StdoutPipe()
	if err != nil {
		return "", 0, err
	}
	if err := c.Start(); err != nil {
		return "", 0, fmt.Errorf("ssh: %w", err)
	}
	lock, size, perr := parseStageStream(out, w, stageMax, wantLock)
	if perr != nil {
		if errors.Is(perr, errStageEOF) {
			// the stream ended: ssh has exited or is about to, and its status and stderr explain it better
			if werr := c.Wait(); werr != nil {
				return "", 0, e.exitError(cctx, werr, stderr)
			}
			return "", 0, perr
		}
		cancel() // stop the VM side, then reap
		_ = c.Wait()
		return "", 0, perr
	}
	if err := c.Wait(); err != nil {
		return "", 0, e.exitError(cctx, err, stderr)
	}
	return lock, size, nil
}

func (e *SSH) exitError(cctx context.Context, err error, stderr *capBuf) error {
	var ee *exec.ExitError
	if errors.As(err, &ee) && cctx.Err() == nil {
		return newExitError(ee.ExitCode(), stderr.b.Bytes())
	}
	return fmt.Errorf("ssh: %w", err)
}

// ParseStageStream reads one stage-build reply from r and copies the tar payload to w as it arrives. It
// fails (and stops reading) on a bad header, a lock that is not 64 lowercase hex chars, a declared size over
// max, fewer or more payload bytes than declared, or anything after the payload. A failure frame yields a
// *StageError. The payload goes to w only after the header validated.
func ParseStageStream(r io.Reader, w io.Writer, max int64) (lock string, size int64, err error) {
	return parseStageStream(r, w, max, "")
}

// parseStageStream is ParseStageStream with an optional expected lock, checked before the payload is copied.
func parseStageStream(r io.Reader, w io.Writer, max int64, wantLock string) (lock string, size int64, err error) {
	br := bufio.NewReaderSize(r, 4096)
	line := func() (string, error) {
		var sb strings.Builder
		for sb.Len() <= 128 {
			c, err := br.ReadByte()
			if err != nil {
				return "", fmt.Errorf("malformed stage reply: short header: %w", errStageEOF)
			}
			if c == '\n' {
				return sb.String(), nil
			}
			sb.WriteByte(c)
		}
		return "", errors.New("malformed stage reply: header line too long")
	}
	h, err := line()
	if err != nil {
		return "", 0, err
	}
	switch h {
	case "AIGATE-STAGE1-FAIL":
		cl, err := line()
		code, ok := strings.CutPrefix(cl, "code=")
		if err != nil || !ok || !stageCodeRE.MatchString(code) {
			return "", 0, errors.New("malformed stage reply: bad failure code")
		}
		if _, err := br.ReadByte(); err != io.EOF {
			return "", 0, errors.New("malformed stage reply: data after the failure frame")
		}
		return "", 0, &StageError{Code: code}
	case "AIGATE-STAGE1":
	default:
		return "", 0, errors.New("malformed stage reply: no header")
	}
	ll, err := line()
	if err != nil {
		return "", 0, err
	}
	lock, ok := strings.CutPrefix(ll, "lock=")
	if !ok || !stageLockRE.MatchString(lock) {
		return "", 0, errors.New("malformed stage reply: bad lock")
	}
	if wantLock != "" && lock != wantLock {
		return "", 0, ErrStageLockMismatch
	}
	sl, err := line()
	if err != nil {
		return "", 0, err
	}
	sv, ok := strings.CutPrefix(sl, "size=")
	n, perr := strconv.ParseInt(sv, 10, 64)
	if !ok || perr != nil || n < 1 || strconv.FormatInt(n, 10) != sv {
		return "", 0, errors.New("malformed stage reply: bad size")
	}
	if n > max {
		return "", 0, fmt.Errorf("stage tar of %d bytes exceeds the %d byte limit", n, max)
	}
	got, err := io.CopyN(w, br, n)
	if err != nil {
		if err == io.EOF {
			return "", 0, fmt.Errorf("malformed stage reply: truncated payload (%d of %d bytes): %w", got, n, errStageEOF)
		}
		return "", 0, fmt.Errorf("stage payload: %w", err)
	}
	if _, err := br.ReadByte(); err != io.EOF {
		return "", 0, errors.New("malformed stage reply: more payload than declared")
	}
	return lock, n, nil
}
