// Package reposync brings a server clone's current branch up to date with its
// provider remote (docs/36-PLAN-repo-sync.md, S-D3). It is built to change as
// little as possible and never anything it cannot undo by hand:
//
//   - only one state-changing command runs on the work tree: `git merge
//     --ff-only <fetched sha>`, and only when HEAD is an ancestor of what was
//     fetched. There is never a reset, a forced checkout, a merge commit or a
//     rebase; ahead, diverged, dirty, busy and detached clones are left alone;
//   - the fetch names exactly one ref (+refs/heads/<branch> into
//     refs/remotes/origin/<branch>) of a validated ssh:// remote whose host is
//     pinned, after "--", with tags and submodules off;
//   - git is started with os/exec directly, the environment is rebuilt from
//     scratch (temporary HOME, no system or global config, no prompt), hooks,
//     fsmonitor, credential helpers and every transport but ssh are off, and
//     ssh may use only the given key and the pinned host keys;
//   - a clone whose own configuration could run a program (a filter) or send
//     the fetch elsewhere (url.*, include) is refused;
//   - git's output is discarded: the result is a fixed status word and commit
//     ids, never git text, a path or the remote.
package reposync

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"aigate/internal/orch/clone"
	"aigate/internal/orch/knownhosts"
)

// The statuses of a sync (S-D4). unsupported is decided by the caller.
const (
	StatusUpToDate    = "up_to_date"
	StatusUpdated     = "updated"
	StatusAhead       = "ahead"
	StatusDiverged    = "diverged"
	StatusDirty       = "dirty"
	StatusBusy        = "busy"
	StatusDetached    = "detached"
	StatusUnsupported = "unsupported"
	StatusFailed      = "failed"
)

// DefaultTimeout bounds the fetch (S-D3: 30 s). Each local git query has its
// own shorter bound (localTimeout).
const (
	DefaultTimeout = 30 * time.Second
	localTimeout   = 10 * time.Second
)

// Options describes one sync.
type Options struct {
	// Git and SSH are the binaries' absolute paths ("" = "git" / "ssh").
	Git, SSH string
	// Repo is the clone's absolute work tree (the caller has already checked
	// it is its own repository under an allowed root).
	Repo string
	// Remote is ssh://git@host[:port]/path.git, host pinned in KnownHosts.
	Remote string
	// SSHKey is the private key's path (only named in the ssh command) and
	// KnownHosts the pinning file.
	SSHKey, KnownHosts string
	// Timeout bounds the fetch (0 = DefaultTimeout).
	Timeout time.Duration
	// KeepBranch, when set, must also accept the current branch's name.
	KeepBranch func(string) bool
	// Busy, when set, is asked once, after HEAD was found on a branch and
	// before anything else runs: true ends the sync with StatusBusy.
	Busy func() bool
}

// Result is the outcome. Head is the full commit id of HEAD after the sync
// ("" when unknown); Previous is set only for StatusUpdated.
type Result struct {
	Status, Head, Previous string
}

// seams are the test-only replacements of the remote and of extra git
// configuration (a local fixture cannot use the ssh transport). Production
// never builds one: Sync passes nil (TestProductionCannotEnableSyncSeams).
type seams struct {
	rewriteRemote func(remote string) string
	extraConfig   []string
}

// Sync runs one sync of o.Repo. See the package comment.
func Sync(ctx context.Context, o Options) Result {
	return run(ctx, o, nil)
}

func run(ctx context.Context, o Options, sm *seams) Result {
	failed := Result{Status: StatusFailed}
	if !filepath.IsAbs(o.Repo) || filepath.Clean(o.Repo) != o.Repo || !clone.SSHSafe(o.SSHKey) || !clone.SSHSafe(o.KnownHosts) ||
		(o.SSH != "" && !clone.SSHSafe(o.SSH)) || (o.Git != "" && !filepath.IsAbs(o.Git)) {
		return failed
	}
	host, port, ok := knownhosts.SplitSSHRemote(o.Remote)
	if !ok {
		host, port, ok = knownhosts.SplitSSHRemoteOwnerRepo(o.Remote)
	}
	if !ok || !knownhosts.Pinned(o.KnownHosts, host, port) {
		return failed
	}
	home, err := os.MkdirTemp("", "orch-sync-")
	if err != nil {
		return failed
	}
	defer os.RemoveAll(home)
	g := &gitRunner{o: o, sm: sm, home: home}

	// (1) HEAD must be on a branch git and we both accept. Exit 1: detached.
	out, code, err := g.run(ctx, localTimeout, "symbolic-ref", "-q", "HEAD")
	if err != nil {
		if code == 1 {
			return Result{Status: StatusDetached, Head: g.head(ctx)}
		}
		return failed
	}
	branch, isBranch := strings.CutPrefix(strings.TrimSpace(string(out)), "refs/heads/")
	if !isBranch || !validBranch(branch) || (o.KeepBranch != nil && !o.KeepBranch(branch)) {
		return Result{Status: StatusDetached, Head: g.head(ctx)}
	}
	local := g.head(ctx)
	if local == "" {
		return failed // unborn branch (or unreadable): nothing to compare
	}
	// (2) Busy, risky configuration, dirty work tree. The gate's own report
	// folder .aigate/ is not a change (a task's gate run leaves it in the clone).
	if o.Busy != nil && o.Busy() {
		return Result{Status: StatusBusy, Head: local}
	}
	if g.riskyConfig(ctx) {
		return Result{Status: StatusFailed, Head: local}
	}
	out, _, err = g.run(ctx, localTimeout, "status", "--porcelain=v1", "-z", "--untracked-files=normal",
		"--no-renames", "--ignore-submodules=all", "--", ".", ":(exclude).aigate")
	if err != nil {
		return Result{Status: StatusFailed, Head: local}
	}
	if len(out) > 0 {
		return Result{Status: StatusDirty, Head: local}
	}
	// (3) Fetch exactly this branch.
	remote := o.Remote
	if sm != nil && sm.rewriteRemote != nil {
		remote = sm.rewriteRemote(remote)
	}
	tracking := "refs/remotes/origin/" + branch
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if _, _, err := g.run(ctx, timeout, "fetch", "--no-tags", "--no-recurse-submodules",
		"--", remote, "+refs/heads/"+branch+":"+tracking); err != nil {
		return Result{Status: StatusFailed, Head: local}
	}
	fetched := g.commit(ctx, tracking)
	if fetched == "" {
		return Result{Status: StatusFailed, Head: local}
	}
	// (4) Compare.
	if fetched == local {
		return Result{Status: StatusUpToDate, Head: local}
	}
	behind, err := g.isAncestor(ctx, local, fetched)
	if err != nil {
		return Result{Status: StatusFailed, Head: local}
	}
	if !behind {
		ahead, err := g.isAncestor(ctx, fetched, local)
		switch {
		case err != nil:
			return Result{Status: StatusFailed, Head: local}
		case ahead:
			return Result{Status: StatusAhead, Head: local}
		}
		return Result{Status: StatusDiverged, Head: local}
	}
	// HEAD must still be where it was compared (nothing moved it meanwhile).
	if g.head(ctx) != local {
		return Result{Status: StatusFailed, Head: g.head(ctx)}
	}
	if _, _, err := g.run(ctx, localTimeout, "merge", "--ff-only", "--no-stat", "--no-autostash", "--no-edit", fetched); err != nil {
		return Result{Status: StatusFailed, Head: g.head(ctx)}
	}
	if now := g.head(ctx); now != fetched {
		return Result{Status: StatusFailed, Head: now}
	}
	return Result{Status: StatusUpdated, Head: fetched, Previous: local}
}

type gitRunner struct {
	o    Options
	sm   *seams
	home string
}

// run runs one git command in the repository with the hardened environment.
// stdout is capped at 1 MiB, stderr is discarded; the error never carries
// git's text. code is git's exit code (-1 when it did not exit on its own).
func (g *gitRunner) run(ctx context.Context, timeout time.Duration, args ...string) ([]byte, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, -1, err
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	bin := g.o.Git
	if bin == "" {
		bin = "git"
	}
	full := []string{"-C", g.o.Repo,
		"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "credential.helper=",
		"-c", "protocol.allow=never", "-c", "protocol.ssh.allow=always", "-c", "protocol.ext.allow=never",
		"-c", "submodule.recurse=false", "-c", "fetch.recurseSubmodules=false", "-c", "gc.auto=0",
		"-c", "maintenance.auto=false", "-c", "http.followRedirects=false", "-c", "merge.autoStash=false"}
	if g.sm != nil {
		for _, kv := range g.sm.extraConfig {
			full = append(full, "-c", kv)
		}
	}
	full = append(full, args...)
	cmd := exec.CommandContext(cctx, bin, full...)
	cmd.Env = []string{
		"PATH=/usr/local/bin:/usr/bin:/bin:/opt/homebrew/bin", "HOME=" + g.home, "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_CEILING_DIRECTORIES=" + filepath.Dir(g.o.Repo),
		"GIT_SSH_COMMAND=" + clone.SSHCommand(g.o.SSH, g.o.SSHKey, g.o.KnownHosts),
	}
	var stdout capBuf
	stdout.max = 1 << 20
	cmd.Stdout, cmd.Stderr, cmd.Stdin = &stdout, io.Discard, nil
	setProcessGroup(cmd)
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && cctx.Err() == nil {
			return nil, ee.ExitCode(), errors.New("reposync: git failed")
		}
		return nil, -1, errors.New("reposync: git did not finish")
	}
	if stdout.over {
		return nil, -1, errors.New("reposync: git output too large")
	}
	return stdout.b.Bytes(), 0, nil
}

// commit is the full commit id ref names, or "" (missing, not a commit).
func (g *gitRunner) commit(ctx context.Context, ref string) string {
	out, _, err := g.run(ctx, localTimeout, "rev-parse", "-q", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(string(out))
	if !isObjectID(id) {
		return ""
	}
	return id
}

func (g *gitRunner) head(ctx context.Context) string { return g.commit(ctx, "HEAD") }

// isAncestor: exit 0 yes, 1 no, anything else an error.
func (g *gitRunner) isAncestor(ctx context.Context, anc, desc string) (bool, error) {
	_, code, err := g.run(ctx, localTimeout, "merge-base", "--is-ancestor", anc, desc)
	switch {
	case err == nil:
		return true, nil
	case code == 1:
		return false, nil
	}
	return false, err
}

// riskyConfig reports configuration (any scope git reads here) that could run
// a program during the merge's checkout (a filter), pull in other files
// (include) or rewrite the fetch URL (url.*). A failure to ask counts as risky.
func (g *gitRunner) riskyConfig(ctx context.Context) bool {
	out, code, err := g.run(ctx, localTimeout, "config", "-z", "--get-regexp", `^(filter|include|includeif|url)\.`)
	if err == nil {
		return len(out) > 0
	}
	return code != 1 // 1: no such key (the normal case)
}

func isObjectID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// validBranch admits branch names git can hold whose refspec cannot mean more
// than one ref or an option: no leading "-", no whitespace or control
// characters, none of ~^:?*[\ , no "..", "@{", "//", no component starting
// with "." or ending in ".lock", not "@", at most 200 bytes of valid UTF-8.
func validBranch(b string) bool {
	if b == "" || len(b) > 200 || !utf8.ValidString(b) || b == "@" || strings.HasPrefix(b, "-") ||
		strings.HasPrefix(b, "/") || strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".") ||
		strings.Contains(b, "..") || strings.Contains(b, "@{") || strings.Contains(b, "//") {
		return false
	}
	for _, r := range b {
		if r <= 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || strings.ContainsRune(`~^:?*[\`, r) {
			return false
		}
	}
	for _, comp := range strings.Split(b, "/") {
		if strings.HasPrefix(comp, ".") || strings.HasSuffix(comp, ".lock") {
			return false
		}
	}
	return true
}

type capBuf struct {
	b    bytes.Buffer
	max  int
	over bool
}

func (c *capBuf) Write(p []byte) (int, error) {
	n := len(p)
	room := c.max - c.b.Len()
	if n > room {
		c.over = true
		p = p[:max(room, 0)]
	}
	c.b.Write(p)
	return n, nil
}
