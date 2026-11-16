package api

import (
	"context"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"aigate/internal/gitx"
	"aigate/internal/orch/clone"
	"aigate/internal/orch/keys"
	"aigate/internal/orch/knownhosts"
	"aigate/internal/orch/reposync"
	"aigate/internal/orch/store"
)

// RepoSyncPerActorMinute caps POST /api/v1/repos/sync per actor (S-D1).
const RepoSyncPerActorMinute = 10

// repoSyncTimeout bounds the whole request; the fetch inside has its own
// reposync.DefaultTimeout.
const repoSyncTimeout = 60 * time.Second

// POST /repos/sync errors: fixed sentences, never a path, a remote or git text.
var (
	errSyncBadBody     = apiErr(http.StatusBadRequest, "bad_request", "요청 형식이 올바르지 않습니다")
	errSyncBadRepo     = apiErr(http.StatusBadRequest, "bad_repo", "저장소 경로가 올바르지 않거나 읽을 수 없습니다")
	errSyncNotAllowed  = apiErr(http.StatusForbidden, "repo_not_allowed", "허용된 저장소 루트 밖의 경로입니다")
	errSyncRateLimited = apiErr(http.StatusTooManyRequests, "sync_rate_limited", "저장소 동기화 요청이 너무 많습니다. 잠시 후 다시 시도하세요")
)

type repoSyncRequest struct {
	Repo string `json:"repo"`
}

type repoSyncResponse struct {
	Status   string `json:"status"`
	Head     string `json:"head"`
	Previous string `json:"previous,omitempty"`
}

var syncStatuses = map[string]bool{
	reposync.StatusUpToDate: true, reposync.StatusUpdated: true, reposync.StatusAhead: true,
	reposync.StatusDiverged: true, reposync.StatusDirty: true, reposync.StatusBusy: true,
	reposync.StatusDetached: true, reposync.StatusUnsupported: true, reposync.StatusFailed: true,
}

// repoSync is POST /api/v1/repos/sync (docs/36 S-D1..S-D7): bring the
// clone's current branch up to date with its provider remote by fast-forward
// only. Write tier (CSRF for sessions), per-actor limit, the same repository
// checks as submit and the AI plan path. Only provider-linked projects whose
// remote the publish resolver hands out (and whose host is pinned) are
// synced; everything else is "unsupported" and nothing runs. One sync per
// repository at a time; a second one is "busy" at once.
func (h *handler) repoSync(w http.ResponseWriter, r *http.Request) {
	var req repoSyncRequest
	if err := decodeRefineBody(w, r, &req); err != nil {
		if err == errBodyTooLarge {
			writeErr(w, err)
		} else {
			writeErr(w, errSyncBadBody)
		}
		return
	}
	if !h.syncLimit.take(store.ActorFrom(r.Context()), h.clock()) {
		writeErr(w, errSyncRateLimited)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), repoSyncTimeout)
	defer cancel()
	repo, err := h.syncRepoPath(ctx, req.Repo)
	if err != nil {
		writeErr(w, err)
		return
	}
	res := h.runSync(ctx, repo)
	if !syncStatuses[res.Status] {
		res = reposync.Result{Status: reposync.StatusFailed}
	}
	if res.Head == "" {
		res.Head, _ = gitx.ReadHeadCommit(ctx, repo)
	}
	out := repoSyncResponse{Status: res.Status, Head: short12(res.Head)}
	if res.Status == reposync.StatusUpdated {
		out.Previous = short12(res.Previous)
	}
	log.Printf("orchd: repo sync %s %s", res.Status, filepath.Base(repo))
	writeJSON(w, http.StatusOK, out)
}

// runSync decides support, takes the per-repository lock and the removal
// guard, then runs the sync.
func (h *handler) runSync(ctx context.Context, repo string) reposync.Result {
	remote, key, ok := h.syncTarget(repo)
	if !ok {
		return reposync.Result{Status: reposync.StatusUnsupported}
	}
	if key == "" {
		return reposync.Result{Status: reposync.StatusFailed}
	}
	// S-D5: one at a time per repository, never waiting.
	h.syncMu.Lock()
	if h.syncing[repo] {
		h.syncMu.Unlock()
		return reposync.Result{Status: reposync.StatusBusy}
	}
	h.syncing[repo] = true
	h.syncMu.Unlock()
	defer func() {
		h.syncMu.Lock()
		delete(h.syncing, repo)
		h.syncMu.Unlock()
	}()
	// A folder being removed is not touched, and no removal starts while the
	// sync runs (the same bracket a submit uses).
	if !h.guard.enterSubmit(repo) {
		return reposync.Result{Status: reposync.StatusBusy}
	}
	defer h.guard.leaveSubmit(repo)
	return h.syncFn(ctx, reposync.Options{
		Git: h.gitPath, SSH: h.sshPath, Repo: repo, Remote: remote, SSHKey: key, KnownHosts: h.knownHosts,
		Timeout: reposync.DefaultTimeout, KeepBranch: safeRefName,
		Busy: func() bool {
			n, err := h.st.CountActiveByRepo(ctx, repo)
			return err != nil || n > 0
		},
	})
}

// syncTarget is S-D2: the remote and key of a provider-linked project, the
// way publish resolves them (a static --git-remote-for entry wins and is not
// synced). ok=false: unsupported. key "" with ok: the project is supported
// but its per-project key is not usable now (the sync fails).
func (h *handler) syncTarget(repo string) (remote, key string, ok bool) {
	if h.remoteResolver == nil || h.knownHosts == "" || h.staticRepos[filepath.Clean(repo)] {
		return "", "", false
	}
	remote, key, linked := h.remoteResolver(repo)
	if !linked || remote == "" || !strings.HasPrefix(remote, "ssh://") || !knownhosts.RemotePinned(h.knownHosts, remote) {
		return "", "", false
	}
	if key == "" {
		key = h.sshKey
	}
	if key == "" {
		return "", "", false
	}
	if key != h.sshKey && (!clone.SSHSafe(key) || keys.UsableFile(key) != nil) {
		return remote, "", true
	}
	return remote, key, true
}

// syncRepoPath resolves repo the way submit and refine do (absolute and
// clean, real path under an allowed root, a work tree of its own whose git
// directories are under the roots). Fixed errors only.
func (h *handler) syncRepoPath(ctx context.Context, repo string) (string, error) {
	if !filepath.IsAbs(repo) || filepath.Clean(repo) != repo || !safePath(repo) {
		return "", errSyncBadRepo
	}
	real, err := filepath.EvalSymlinks(repo)
	if err != nil {
		if !h.underRoot(repo) {
			return "", errSyncNotAllowed
		}
		return "", errSyncBadRepo
	}
	if !h.underRoot(real) {
		return "", errSyncNotAllowed
	}
	if !safePath(real) {
		return "", errSyncBadRepo
	}
	if fi, err := os.Stat(real); err != nil || !fi.IsDir() {
		return "", errSyncBadRepo
	}
	if _, err := os.Lstat(filepath.Join(real, ".git")); err != nil {
		return "", errSyncBadRepo
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if !h.ownRepo(cctx, real) {
		return "", errSyncBadRepo
	}
	return real, nil
}
