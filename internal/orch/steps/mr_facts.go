package steps

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"aigate/internal/orch/refine"
	"aigate/internal/orch/store"
	"aigate/internal/report"
)

// PR body facts (docs/37 K-D4): orchd gathers only numbers, file paths and
// check ids for the broker's fixed Korean body. Each source is optional: a
// report that cannot be read drops the check counts and the approval, a git
// call that fails drops the change statistics, and with both gone no facts
// are sent. Nothing here ever fails the merge request, and no error, path or
// git output is logged or returned.

const (
	factsGitTimeout   = 10 * time.Second
	maxNumstatBytes   = 64 << 10
	maxReportBytes    = 4 << 20
	maxFactFiles      = 20
	maxFactChecks     = 12
	maxFactNumber     = 10_000_000
	factsHomePrefix   = "orch-facts-"
	factsWaitDelaySec = 1
)

// The broker's rules (internal/broker/mr_facts.go), applied here first so
// that one unusual name only loses its own line (or the check counts), not
// every fact.
var (
	factPathRE    = regexp.MustCompile(`^[A-Za-z0-9._/@+-]{1,160}$`)
	factCheckIDRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	factSHARE     = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func factPathOK(p string) bool {
	if !factPathRE.MatchString(p) || strings.HasPrefix(p, "/") || refine.LooksLikeSecret(p) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return false
		}
	}
	return true
}

func factNumberOK(n int64) bool { return n >= 0 && n <= maxFactNumber }

// numstatEntry is one file of `git diff --numstat -z`.
type numstatEntry struct {
	Path           string
	Added, Deleted int64
	Binary         bool
}

// parseNumstatZ parses `git diff --numstat -z --no-renames` output: records
// "added TAB deleted TAB path NUL", "-" counts for a binary file. Any record
// that does not have this shape fails the whole parse.
func parseNumstatZ(out []byte) ([]numstatEntry, bool) {
	var list []numstatEntry
	recs := bytes.Split(out, []byte{0})
	if len(recs) == 0 || len(recs[len(recs)-1]) != 0 {
		return nil, false // output must end with NUL (or be empty)
	}
	for _, rec := range recs[:len(recs)-1] {
		parts := strings.SplitN(string(rec), "\t", 3)
		if len(parts) != 3 || parts[2] == "" {
			return nil, false
		}
		e := numstatEntry{Path: parts[2]}
		if parts[0] == "-" && parts[1] == "-" {
			e.Binary = true
		} else {
			a, err1 := strconv.ParseInt(parts[0], 10, 64)
			d, err2 := strconv.ParseInt(parts[1], 10, 64)
			if err1 != nil || err2 != nil || a < 0 || d < 0 {
				return nil, false
			}
			e.Added, e.Deleted = a, d
		}
		list = append(list, e)
	}
	return list, true
}

// capWriter keeps at most max bytes and fails the write that would exceed it
// (the copy stops and git gets a broken pipe).
type capWriter struct {
	buf bytes.Buffer
	max int
}

var errNumstatTooBig = errors.New("numstat output over limit")

func (w *capWriter) Write(p []byte) (int, error) {
	if w.buf.Len()+len(p) > w.max {
		return 0, errNumstatTooBig
	}
	return w.buf.Write(p)
}

// numstat runs the read-only diff between base and head of repo with a
// hardened environment: a fresh empty HOME, no system or global config, no
// hooks, no fsmonitor, no external diff or textconv, no optional locks, no
// discovery above repo, a 64 KiB output cap and a time limit.
func (b *BrokerMR) numstat(ctx context.Context, repo, base, head string) ([]numstatEntry, bool) {
	if b.Git == "" || !filepath.IsAbs(b.Git) || !filepath.IsAbs(repo) || !factSHARE.MatchString(base) || !factSHARE.MatchString(head) {
		return nil, false
	}
	limit := b.factsTimeout
	if limit <= 0 {
		limit = factsGitTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	home, err := os.MkdirTemp("", factsHomePrefix)
	if err != nil {
		return nil, false
	}
	defer os.RemoveAll(home)
	cmd := exec.CommandContext(cctx, b.Git,
		"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
		"-C", repo, "diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", base, head, "--")
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0", "GIT_CEILING_DIRECTORIES=" + filepath.Dir(repo),
	}
	out := &capWriter{max: maxNumstatBytes}
	cmd.Stdout, cmd.Stderr, cmd.Stdin = out, io.Discard, nil
	cmd.WaitDelay = factsWaitDelaySec * time.Second
	if err := cmd.Run(); err != nil || cctx.Err() != nil {
		return nil, false
	}
	return parseNumstatZ(out.buf.Bytes())
}

// readTaskReport loads <ReportDir>/<task>.json, the report of the task's last
// verification, when it is for the task's head.
func (b *BrokerMR) readTaskReport(t store.Task) (report.Report, bool) {
	if b.ReportDir == "" {
		return report.Report{}, false
	}
	f, err := os.Open(filepath.Join(b.ReportDir, taskID(t)+".json"))
	if err != nil {
		return report.Report{}, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxReportBytes+1))
	if err != nil || len(data) > maxReportBytes {
		return report.Report{}, false
	}
	r, err := report.Decode(data, "report")
	if err != nil || r.Head != t.HeadSHA {
		return report.Report{}, false
	}
	return r, true
}

// collectFacts builds the create_mr "facts" argument (docs/37 K-D2), or nil
// when there is nothing to send.
func (b *BrokerMR) collectFacts(ctx context.Context, t store.Task) map[string]any {
	facts := map[string]any{}
	r, haveReport := b.readTaskReport(t)
	if haveReport {
		approved := false
		for _, a := range r.Approvals {
			// A valid approval is a human's approval of this task's
			// protected-file diff (the gate checked it against the store).
			if a.Valid {
				approved = true
			}
		}
		facts["approved"] = approved
		if checks, ok := factChecks(r.Checks); ok {
			facts["checks"] = checks
		}
	}
	base := ""
	switch {
	case haveReport && factSHARE.MatchString(r.Base):
		base = r.Base
	case factSHARE.MatchString(t.Base):
		base = t.Base
	}
	if base != "" {
		if list, ok := b.numstat(ctx, t.Repo, base, t.HeadSHA); ok {
			if fs, ok := factFiles(list); ok {
				for k, v := range fs {
					facts[k] = v
				}
			}
		}
	}
	// docs/47 R-D7: a repair task's PR names the task whose base it repairs.
	if b.ReportDir != "" {
		if l, found, err := readRepairLink(RepairPath(b.ReportDir, t.ID), t.ID); err == nil && found {
			facts["repair_of"] = l.Parent
		}
	}
	if len(facts) == 0 {
		return nil
	}
	return facts
}

// factChecks is the head side counts of every check, or false when any id or
// number breaks the rules (then no check counts are sent).
func factChecks(cs []report.CheckResult) ([]map[string]any, bool) {
	if len(cs) > maxFactChecks {
		return nil, false
	}
	out := []map[string]any{}
	for _, c := range cs {
		n := c.Head.Counts
		if !factCheckIDRE.MatchString(c.ID) || refine.LooksLikeSecret(c.ID) ||
			!factNumberOK(int64(n.Passed)) || !factNumberOK(int64(n.Failed)) || !factNumberOK(int64(n.Error)) || !factNumberOK(int64(n.Skipped)) {
			return nil, false
		}
		out = append(out, map[string]any{"id": c.ID, "passed": n.Passed, "failed": n.Failed, "errored": n.Error, "skipped": n.Skipped})
	}
	return out, true
}

// factFiles is the change statistics: the totals cover every file, the list
// names at most 20 files whose path passes the rules (the rest are counted
// in "외 k개" by the broker). False when a number is over the cap.
func factFiles(list []numstatEntry) (map[string]any, bool) {
	var added, deleted int64
	files := []map[string]any{}
	for _, e := range list {
		if !factNumberOK(e.Added) || !factNumberOK(e.Deleted) {
			return nil, false
		}
		added += e.Added
		deleted += e.Deleted
		if len(files) < maxFactFiles && factPathOK(e.Path) {
			files = append(files, map[string]any{"path": e.Path, "added": e.Added, "deleted": e.Deleted, "binary": e.Binary})
		}
	}
	total := int64(len(list))
	if !factNumberOK(added) || !factNumberOK(deleted) || !factNumberOK(total) {
		return nil, false
	}
	return map[string]any{"files": files, "files_total": total, "added_total": added, "deleted_total": deleted}, true
}
