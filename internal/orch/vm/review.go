package vm

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ReviewOutMaxBytes is the wrapper's REVIEW_OUT_MAX: the most of the CLI's
// standard output a review reply carries.
const ReviewOutMaxBytes = 64 << 10

// ReviewResult is what the wrapper reports for one `review` (docs/39 V-D4).
// Out is the CLI's standard output: untrusted model text.
type ReviewResult struct {
	RC       int
	TimedOut bool
	Overflow bool // the output was over ReviewOutMaxBytes; Out is empty
	Out      string
}

// Review sends a review prompt to `agent-runner review <task> <agent>`. The
// wrapper runs the CLI in an empty temp dir with no tools (Claude) or a
// read-only sandbox (Codex), with arguments only from its own conf file, and
// kills it after its REVIEW_TIMEOUT. ctx bounds this call (no Grace is
// added: the caller budgets the whole review).
func (a *AgentVM) Review(ctx context.Context, task, agent, prompt string) (ReviewResult, error) {
	if err := checkTask(task); err != nil {
		return ReviewResult{}, err
	}
	if agent != "claude" && agent != "codex" {
		return ReviewResult{}, errors.New("vm: unknown review agent")
	}
	if len(prompt) == 0 || len(prompt) > PromptMaxBytes {
		return ReviewResult{}, fmt.Errorf("vm: review prompt must be 1..%d bytes", PromptMaxBytes)
	}
	if _, ok := ctx.Deadline(); !ok {
		return ReviewResult{}, errors.New("vm: review needs a deadline")
	}
	ex, err := a.ssh()
	if err != nil {
		return ReviewResult{}, err
	}
	out, err := ex.Call(ctx, "review "+task+" "+agent, strings.NewReader(prompt), ReviewOutMaxBytes+4096, 512)
	if err != nil {
		return ReviewResult{}, errors.New("agent review: call failed")
	}
	return parseReview(out)
}

// parseReview checks the frame:
//
//	AGENT-RUNNER-REVIEW1\nrc=N\ntimedout=0|1\noverflow=0|1\nout=N\n<N bytes>\nEND\n
func parseReview(b []byte) (ReviewResult, error) {
	var r ReviewResult
	bad := errors.New("agent review: malformed reply")
	line := func() (string, bool) {
		i := strings.IndexByte(string(b[:min(len(b), 64)]), '\n')
		if i < 0 {
			return "", false
		}
		s := string(b[:i])
		b = b[i+1:]
		return s, true
	}
	num := func(name string, lo, hi int) (int, bool) {
		s, ok := line()
		v, found := strings.CutPrefix(s, name+"=")
		if !ok || !found {
			return 0, false
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < lo || n > hi || strconv.Itoa(n) != v {
			return 0, false
		}
		return n, true
	}
	if s, ok := line(); !ok || s != "AGENT-RUNNER-REVIEW1" {
		return r, bad
	}
	rc, ok1 := num("rc", 0, 255)
	to, ok2 := num("timedout", 0, 1)
	ov, ok3 := num("overflow", 0, 1)
	n, ok4 := num("out", 0, ReviewOutMaxBytes)
	if !ok1 || !ok2 || !ok3 || !ok4 || (ov == 1 && n != 0) {
		return r, bad
	}
	if len(b) < n+1 || b[n] != '\n' {
		return r, bad
	}
	r.RC, r.TimedOut, r.Overflow, r.Out = rc, to == 1, ov == 1, string(b[:n])
	b = b[n+1:]
	if s, ok := line(); !ok || s != "END" || len(b) != 0 {
		return r, bad
	}
	return r, nil
}
