package steps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"aigate/internal/gate"
	"aigate/internal/ledger"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/publish"
	"aigate/internal/orch/refine"
	"aigate/internal/orch/store"
	"aigate/internal/reviewprompt"
)

// AI review comment (docs/38). Right after orchd recorded a created Draft
// MR/PR, and only when the allowlist names draft_pr AND ai_review, one
// goroutine collects the task's diff and asks the broker (review_mr) to post a
// reference opinion of another company's model as a PR comment. Best effort:
// no retry, no new column, no task or MR state change. The outcome is one
// ledger record (ai_review: task, code) and one log line with the fixed code.
// Only the diff, its paths, the task number, the PR number and the head go to
// the broker: never the request text, the actor or a summary. No error, path,
// git output or diff text is ever logged or returned.

const (
	// reviewHookTimeout bounds one review (git, the broker's 85 s, margins).
	reviewHookTimeout = 90 * time.Second
	// cliReviewHookTimeout bounds one CLI reviewer (docs/39 V-D2): git (10 s),
	// the agent VM call (cliReviewCallTimeout) and post_review (33 s).
	cliReviewHookTimeout = 120 * time.Second
	maxReviewDiffBytes   = reviewprompt.MaxDiffBytes // docs/40 Q-D3: the broker accepts the same constant
	maxDiffReadBytes     = 1 << 20                   // git output cap: more is diff_too_large
	reviewPosted         = "posted"
)

// MRReviewer asks one reviewer (openai, claude or codex; docs/39) for the AI
// review comment of a task's created Draft MR/PR and returns a fixed
// lowercase code ("posted" on success).
type MRReviewer interface {
	ReviewMR(ctx context.Context, t store.Task, iid int64, reviewer string) string
}

// reviewers is the policy's ai_review_reviewers (default openai only;
// without a policy file openai only).
func (p *Provider) reviewers() []string {
	if p.cfg.Policy != nil {
		return p.cfg.Policy.Current().Reviewers()
	}
	return append([]string(nil), policy.DefaultReviewers...)
}

// aiReviewAllowed: draft_pr and ai_review both pass the floor and the
// allowlist (the policy's when set, else MRAllow).
func (p *Provider) aiReviewAllowed() bool {
	allow := p.cfg.MRAllow
	if p.cfg.Policy != nil {
		allow = p.cfg.Policy.Current().AllowList()
	}
	return allow.Permit(publish.KindDraftPR) == nil && allow.Permit(publish.KindAIReview) == nil
}

// ReviewRequester is an MRReviewer that can also run a review a PR comment
// command asked for (docs/45): request is the command's comment id, which
// the broker puts in the marker (one comment per request). BrokerMR is one.
type ReviewRequester interface {
	ReviewMRRequest(ctx context.Context, t store.Task, iid int64, reviewer string, request int64) string
}

// startReview runs each reviewer of the policy in its own goroutine (they
// never delay or fail the MR step, and one reviewer's failure does not stop
// another) when a reviewer is wired in and the allowlist allows it.
func (p *Provider) startReview(ctx context.Context, t store.Task, iid int64) {
	if p.cfg.Review == nil || !p.aiReviewAllowed() {
		return
	}
	p.runReviews(context.WithoutCancel(ctx), t, iid, p.reviewers(), 0)
}

// runReviews starts one goroutine per reviewer (request 0: the automatic
// review; else the review a command asked for, docs/45).
func (p *Provider) runReviews(wctx context.Context, t store.Task, iid int64, reviewers []string, request int64) {
	// docs/69: the automatic review (request 0) also gathers what each reviewer
	// ended with, and when all are done asks auto merge to decide. Only when the
	// feature is wired in; otherwise nothing changes.
	collect := request == 0 && p.cfg.AutoMergeOn != nil
	var (
		resMu   sync.Mutex
		results []reviewResult
		batch   sync.WaitGroup
	)
	for _, rv := range reviewers {
		limit := p.reviewTimeout
		if limit <= 0 {
			limit = reviewHookTimeout
		}
		if rv != reviewerOpenAI {
			limit = p.cliReviewTimeout
			if limit <= 0 {
				limit = cliReviewHookTimeout
			}
		}
		p.reviews.Add(1)
		if collect {
			batch.Add(1)
		}
		go func(rv string, limit time.Duration) {
			defer p.reviews.Done()
			code := mrCodeInternal
			defer func() {
				if recover() != nil {
					code = mrCodeInternal
				}
				log.Printf("orchd: ai review %s task %d reviewer %s", code, t.ID, rv)
				p.recordReview(wctx, t.ID, rv, code)
				if collect {
					r := reviewResult{Reviewer: rv, Code: code}
					if w, ok := p.cfg.Review.(ReviewWarner); ok && code == reviewPosted {
						r.Warns, r.Known = w.ReviewWarns(t.ID, rv)
					}
					resMu.Lock()
					results = append(results, r)
					resMu.Unlock()
					batch.Done()
				}
			}()
			cctx, cancel := context.WithTimeout(wctx, limit)
			defer cancel()
			if rr, ok := p.cfg.Review.(ReviewRequester); ok && request > 0 {
				code = rr.ReviewMRRequest(cctx, t, iid, rv, request)
			} else if request == 0 {
				code = p.cfg.Review.ReviewMR(cctx, t, iid, rv)
			}
			if !mrCodeRe.MatchString(code) {
				code = mrCodeInternal
			}
			if code != reviewPosted && errors.Is(cctx.Err(), context.DeadlineExceeded) {
				code = mrCodeTimeout
			}
		}(rv, limit)
	}
	if collect && len(reviewers) > 0 {
		n := len(reviewers)
		p.reviews.Add(1)
		go func() {
			defer p.reviews.Done()
			batch.Wait()
			defer func() { _ = recover() }() // never takes orchd down; maybeAutoMerge records its own outcome
			resMu.Lock()
			rs := append([]reviewResult(nil), results...)
			resMu.Unlock()
			p.maybeAutoMerge(wctx, t, iid, rs, n)
		}()
	}
}

// waitReviews waits for the review goroutines (tests).
func (p *Provider) waitReviews() { p.reviews.Wait() }

// recordReview appends the ai_review ledger event (best effort).
func (p *Provider) recordReview(ctx context.Context, id int64, reviewer, code string) {
	home, err := gate.Home(p.cfg.GateHome)
	if err != nil {
		log.Printf("orchd: ledger: ai review of task %d not recorded", id)
		return
	}
	err = ledger.Append(policy.OrchLedgerPath(home), "ai_review", policy.OrchRepo, map[string]any{
		"task": int(id), "reviewer": reviewer, "code": code,
	}, time.Now().UTC())
	if err != nil {
		log.Printf("orchd: ledger: ai review of task %d not recorded", id)
	}
}

// reviewBase is the commit the review diff starts from: the base of the task's
// report, else the task's own; "" when neither is a commit id.
func (b *BrokerMR) reviewBase(t store.Task) string {
	if r, ok := b.readTaskReport(t); ok && factSHARE.MatchString(r.Base) {
		return r.Base
	}
	if factSHARE.MatchString(t.Base) {
		return t.Base
	}
	return ""
}

// ReviewMR collects the diff of the task (base..head, from the task's report
// base or the task's own base) and calls review_mr (openai) or has the CLI
// reviewer read it on the agent VM and calls post_review (claude, codex).
func (b *BrokerMR) ReviewMR(ctx context.Context, t store.Task, iid int64, reviewer string) string {
	return b.reviewMR(ctx, t, iid, reviewer, 0)
}

// ReviewMRRequest is ReviewMR for a PR comment command (docs/45): the
// broker gets "request" (the comment id) and marks the comment with it.
func (b *BrokerMR) ReviewMRRequest(ctx context.Context, t store.Task, iid int64, reviewer string, request int64) string {
	if request < 1 {
		return mrCodeBadRequest
	}
	return b.reviewMR(ctx, t, iid, reviewer, request)
}

func (b *BrokerMR) reviewMR(ctx context.Context, t store.Task, iid int64, reviewer string, request int64) string {
	if !headRe.MatchString(t.HeadSHA) || t.ID < 1 || t.ID > 999999999 || iid < 1 || iid > 999999999 {
		return mrCodeBadRequest
	}
	if reviewer != reviewerOpenAI && reviewer != reviewerClaude && reviewer != reviewerCodex {
		return mrCodeBadRequest
	}
	if reviewer != reviewerOpenAI && b.cliReviewSwitchedOff(ctx, t.Repo, reviewer) { // docs/42: skip the agent VM run
		return mrCodeSwitchedOff
	}
	base := b.reviewBase(t)
	if base == "" {
		return "no_diff"
	}
	raw, code := b.unifiedDiff(ctx, t.Repo, base, t.HeadSHA)
	if code != "" {
		return code
	}
	sel := selectReviewDiff(raw)
	if sel.code != "" {
		return sel.code
	}
	files := make([]map[string]any, 0, len(sel.files))
	for _, f := range sel.files {
		files = append(files, map[string]any{"path": f})
	}
	if reviewer != reviewerOpenAI {
		return b.cliReview(ctx, t, iid, reviewer, sel, files, request)
	}
	args := map[string]any{
		"repo": t.Repo, "task": t.ID, "iid": iid, "head": t.HeadSHA,
		"diff": sel.diff, "truncated": sel.omitted > 0, "omitted_files": sel.omitted, "files": files,
	}
	if request > 0 {
		args["request"] = request // docs/45
	}
	return b.callPosted(ctx, "review_mr", args, t.ID, reviewer, request)
}

// ReviewWarns takes (once) the number of "주의" remarks of the automatic review
// reviewer posted for task (docs/69). known is false when there is none: the
// review did not post, or an older broker did not say.
func (b *BrokerMR) ReviewWarns(taskID int64, reviewer string) (warns int, known bool) {
	v, ok := b.warns.LoadAndDelete(warnKey(taskID, reviewer))
	if !ok {
		return 0, false
	}
	n, ok := v.(int)
	return n, ok
}

func warnKey(taskID int64, reviewer string) string {
	return strconv.FormatInt(taskID, 10) + "/" + reviewer
}

// ReviewWarner is a reviewer that also reports the warn remarks of the review it
// posted (BrokerMR is one). Auto merge needs it: a reviewer without it never
// lets a pull request merge.
type ReviewWarner interface {
	ReviewWarns(taskID int64, reviewer string) (warns int, known bool)
}

// callPosted calls op and expects {"posted":true} and, from a broker of docs/69,
// "warns" (a count). For an automatic review (request 0) the count is kept for
// ReviewWarns.
func (b *BrokerMR) callPosted(ctx context.Context, op string, args map[string]any, taskID int64, reviewer string, request int64) string {
	raw2, oerr := b.Client.Do(ctx, op, args)
	if oerr != nil {
		if oerr.TimedOut {
			return mrCodeTimeout
		}
		return oerr.Code
	}
	var r struct {
		Posted *bool `json:"posted"`
		Warns  *int  `json:"warns"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw2))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil || r.Posted == nil || !*r.Posted {
		return mrCodeUpstream
	}
	if request == 0 && r.Warns != nil && *r.Warns >= 0 && *r.Warns <= 1000 {
		b.warns.Store(warnKey(taskID, reviewer), *r.Warns)
	}
	return reviewPosted
}

// unifiedDiff runs `git diff` between base and head of repo with the same
// hardened, read-only setup as numstat (fresh empty HOME, no system or global
// config, no hooks, no fsmonitor, no external diff or textconv, no color, no
// renames, no optional locks, no discovery above repo, a time limit) and a
// 1 MiB output cap. code is "" on success.
func (b *BrokerMR) unifiedDiff(ctx context.Context, repo, base, head string) ([]byte, string) {
	if b.Git == "" || !filepath.IsAbs(b.Git) || !filepath.IsAbs(repo) || !factSHARE.MatchString(base) || !factSHARE.MatchString(head) {
		return nil, "no_diff"
	}
	limit := b.factsTimeout
	if limit <= 0 {
		limit = factsGitTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	home, err := os.MkdirTemp("", factsHomePrefix)
	if err != nil {
		return nil, "no_diff"
	}
	defer os.RemoveAll(home)
	cmd := exec.CommandContext(cctx, b.Git,
		"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
		"-C", repo, "diff", "--no-ext-diff", "--no-textconv", "--no-color", "-U"+strconv.Itoa(reviewprompt.ContextLines), "--no-renames", base, head, "--")
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0", "GIT_CEILING_DIRECTORIES=" + filepath.Dir(repo),
	}
	out := &capWriter{max: maxDiffReadBytes}
	cmd.Stdout, cmd.Stderr, cmd.Stdin = out, io.Discard, nil
	cmd.WaitDelay = factsWaitDelaySec * time.Second
	err = cmd.Run()
	if out.buf.Len() >= maxDiffReadBytes || errors.Is(err, errNumstatTooBig) {
		return nil, "diff_too_large"
	}
	if err != nil || cctx.Err() != nil {
		return nil, "no_diff"
	}
	return out.buf.Bytes(), ""
}

// reviewSelection is what goes to the broker.
type reviewSelection struct {
	diff    string
	files   []string
	omitted int
	code    string // "" when there is something to send
}

// selectReviewDiff splits the diff into files and keeps whole files from the
// front while they fit 40 KiB (docs/40 Q-D3); the rest are omitted (counted). Binary files and
// deleted files are left out entirely. A file whose path or text cannot be
// sent safely is omitted. The selection is refused (looks_like_secret) when
// the diff or a path has the shape of a credential.
func selectReviewDiff(raw []byte) reviewSelection {
	if len(raw) == 0 {
		return reviewSelection{code: "no_diff"}
	}
	const hdr = "diff --git "
	s := string(raw)
	if !strings.HasPrefix(s, hdr) {
		return reviewSelection{code: "no_diff"}
	}
	var chunks []string
	for {
		i := strings.Index(s[1:], "\n"+hdr)
		if i < 0 {
			chunks = append(chunks, s)
			break
		}
		chunks = append(chunks, s[:i+2])
		s = s[i+2:]
	}
	var sel reviewSelection
	var b strings.Builder
	full, tooBig := false, false
	for _, c := range chunks {
		if strings.Contains(c, "\nBinary files ") || strings.Contains(c, "\nGIT binary patch") || strings.Contains(c, "\ndeleted file mode ") {
			continue
		}
		p, ok := diffPath(c[:strings.IndexByte(c+"\n", '\n')])
		if ok && refine.LooksLikeSecret(p) {
			return reviewSelection{code: mrCodeSecret} // a credential-shaped name: send nothing
		}
		if !ok || !factPathOK(p) || path.Clean(p) != p || !utf8.ValidString(c) || strings.IndexByte(c, 0) >= 0 {
			sel.omitted++
			continue
		}
		if full || b.Len()+len(c) > maxReviewDiffBytes {
			full = true
			sel.omitted++
			tooBig = true
			continue
		}
		b.WriteString(c)
		sel.files = append(sel.files, p)
	}
	if len(sel.files) == 0 {
		if tooBig {
			return reviewSelection{code: "diff_too_large"}
		}
		return reviewSelection{code: "no_diff"}
	}
	sel.diff = b.String()
	if refine.LooksLikeSecret(sel.diff) {
		return reviewSelection{code: mrCodeSecret}
	}
	for _, f := range sel.files {
		if refine.LooksLikeSecret(f) {
			return reviewSelection{code: mrCodeSecret}
		}
	}
	return sel
}

// diffPath reads X from "diff --git a/X b/X" (with --no-renames both sides
// are the same path). A quoted (unusual) name is not read.
func diffPath(line string) (string, bool) {
	rest, ok := strings.CutPrefix(line, "diff --git a/")
	if !ok || strings.HasPrefix(rest, `"`) || (len(rest)-3)%2 != 0 || len(rest) < 5 {
		return "", false
	}
	n := (len(rest) - 3) / 2
	x := rest[:n]
	if rest[n:] != " b/"+x {
		return "", false
	}
	return x, true
}
