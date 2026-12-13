package broker

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"time"
)

// merge_pr (docs/69-70): merge ONE pull request of a GitHub-linked project, and
// only when everything the broker can check itself holds. It is the only place
// in the broker that merges. The conditions orchd evaluates (gate verdict, no
// approval history, AI review without warn, change size) are trusted from
// orchd; the broker does not know them. What the broker checks:
//
//   - the project row has merge_on_pass explicitly true (a signed set_flag put
//     it there) and is linked to a GitHub provider,
//   - the live pull request is open, not a draft, from the branch
//     orch/<task> of this repository into the repository's default branch,
//     and its head is exactly the sha orchd names (the gate's commit),
//   - fewer than auto_merge_global.max_per_day merge attempts for this project
//     in the trailing 24 hours (every PUT sent counts, merged or not),
//   - the merge request pins that sha, so GitHub itself refuses (409) when the
//     head moved in between.
//
// The answer is {"code": <one fixed code>}; no text, status or error from
// GitHub goes out. An unclear outcome (network, 5xx) is never retried: one read
// of the pull request settles it (merged or "unknown").

const (
	mergeCodeMerged       = "merged"
	mergeCodeSwitchOff    = "switch_off"
	mergeCodeCapReached   = "cap_reached"
	mergeCodeNotOpen      = "not_open"
	mergeCodeTooLarge     = "too_large"
	mergeCodeDraft        = "draft"
	mergeCodeShaMismatch  = "sha_mismatch"
	mergeCodeNotMergeable = "not_mergeable"
	mergeCodeForbidden    = "forbidden"
	mergeCodeAPIError     = "api_error"
	mergeCodeUnknown      = "unknown"
)

const (
	maxMergeFiles = 5 // docs/69: the same caps orchd applies to the reviewed diff
	maxMergeLines = 150
)

var mergePRKeys = []string{"repo", "pr", "sha", "task"}

type mergePRArgs struct {
	Repo string `json:"repo"`
	PR   int64  `json:"pr"`
	SHA  string `json:"sha"`
	Task int64  `json:"task"`
}

func mergeResult(code string) (any, *OpError) { return map[string]any{"code": code}, nil }

// mergeCounter counts merge attempts per project over a trailing window. In
// memory: a broker restart resets it (the same trade-off as the delete caps).
type mergeCounter struct {
	mu    sync.Mutex
	clock func() time.Time
	hits  map[string][]time.Time
}

func newMergeCounter(clock func() time.Time) *mergeCounter {
	if clock == nil {
		clock = time.Now
	}
	return &mergeCounter{clock: clock, hits: map[string][]time.Time{}}
}

// Allow records an attempt of project and reports whether it fits limit.
func (c *mergeCounter) Allow(project string, limit int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	cut := now.Add(-24 * time.Hour)
	var keep []time.Time
	for _, t := range c.hits[project] {
		if t.After(cut) {
			keep = append(keep, t)
		}
	}
	if len(keep) >= limit {
		c.hits[project] = keep
		return false
	}
	c.hits[project] = append(keep, now)
	return true
}

func (s *Server) mergePRHandler(ctx context.Context, raw json.RawMessage) (any, *OpError) {
	var a mergePRArgs
	if !decodeStrict(raw, &a, mergePRKeys) {
		return fail("bad_request")
	}
	if a.Repo == "" || len(a.Repo) > maxPathBytes || !validIID(a.PR) || a.Task < 1 || a.Task > maxTaskNumber || !mrHeadRE.MatchString(a.SHA) {
		return fail("bad_request")
	}
	if s.Registry.Err() != nil {
		return fail("registry_unavailable")
	}
	row, linked := s.providerLinkedRow(a.Repo)
	if !linked || row.MergeOnPass == nil || !*row.MergeOnPass || s.providerKindOfRow(row) != "github" {
		return mergeResult(mergeCodeSwitchOff)
	}
	// One merge (or create) at a time, like create_mr.
	select {
	case s.mrLock <- struct{}{}:
		defer func() { <-s.mrLock }()
	case <-ctx.Done():
		return mergeResult(mergeCodeAPIError)
	}
	prov, ok := s.Registry.ProviderByID(*row.Provider)
	if !ok {
		return mergeResult(mergeCodeAPIError)
	}
	rp, err := s.repoProviderForEntry(prov)
	api, isGH := rp.(*GitHubAPI)
	if err != nil || !isGH {
		return mergeResult(mergeCodeAPIError)
	}
	repo := RepoInfo{Path: row.Remote.Path}
	if row.Remote.ID != nil {
		repo.ID = *row.Remote.ID
	}
	info, err := api.GetRepo(ctx, repo.Path)
	if err != nil || (repo.ID != 0 && info.ID != repo.ID) || !validBaseBranch(info.DefaultBranch) {
		return mergeResult(mergeCodeAPIError)
	}
	repo.liveID = info.ID
	st, found, err := api.OpenPRState(ctx, repo, "orch/"+strconv.FormatInt(a.Task, 10), info.DefaultBranch)
	switch {
	case err != nil:
		return mergeResult(mergeCodeAPIError)
	case !found || st.IID != a.PR:
		return mergeResult(mergeCodeNotOpen)
	case st.Draft:
		return mergeResult(mergeCodeDraft)
	case st.Head != a.SHA:
		return mergeResult(mergeCodeShaMismatch)
	}
	// The size is GitHub's own count of the whole pull request against the base
	// (not the diff orchd reviewed): more than the reviewed change means no merge.
	if files, lines, serr := api.PRSize(ctx, repo, a.PR); serr != nil {
		return mergeResult(mergeCodeAPIError)
	} else if files > maxMergeFiles || lines > maxMergeLines {
		return mergeResult(mergeCodeTooLarge)
	}
	// The switch may have been turned off while this call waited for the lock and
	// for GitHub: read the row again right before the merge.
	if again, ok := s.providerLinkedRow(a.Repo); !ok || again.MergeOnPass == nil || !*again.MergeOnPass {
		return mergeResult(mergeCodeSwitchOff)
	}
	limit := s.Registry.Snapshot().AutoMergeGlobal.MaxPerDay
	if limit < 1 || !s.State.MergePR.Allow(row.ID, limit) {
		return mergeResult(mergeCodeCapReached)
	}
	err = api.MergePR(ctx, repo, a.PR, a.SHA)
	if err == nil {
		return mergeResult(mergeCodeMerged)
	}
	if code, definite := mergeRefusal(err); definite {
		return mergeResult(code)
	}
	// Unclear: no retry. One read settles whether it went through.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	if merged, rerr := api.PRMerged(rctx, repo, a.PR); rerr == nil && merged {
		return mergeResult(mergeCodeMerged)
	}
	return mergeResult(mergeCodeUnknown)
}

// mergeRefusal maps GitHub's definite refusals of the merge request to a fixed
// code; anything else (network, 5xx, rate limit, a malformed answer) is unclear.
func mergeRefusal(err error) (string, bool) {
	if ErrCode(err) != CodeGitHubRefused {
		return "", false
	}
	switch ErrStatus(err) {
	case 409:
		return mergeCodeShaMismatch, true
	case 405, 422:
		return mergeCodeNotMergeable, true
	case 401, 403:
		return mergeCodeForbidden, true
	case 404:
		return mergeCodeNotOpen, true
	}
	return "", false
}
