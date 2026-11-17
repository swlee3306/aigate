package steps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"aigate/internal/gate"
	"aigate/internal/ledger"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/publish"
	"aigate/internal/orch/refine"
	"aigate/internal/orch/store"
)

// PR comment commands, step 2: `/orch revise <instruction>` (docs/46). The
// broker returns the instruction only for an author in revise_authors and only
// after its secret scan. orchd turns it into a NEW task: the parent task's
// repo, class and agent, base = the parent PR's head (the broker's live head,
// equal to the parent's HeadSHA), prompt "Goal: " + instruction, created
// through the API's own submit validation and queue limits (SetSubmitter; the
// same functions as POST /tasks) as the actor system:pr_comment.
//
// The instruction goes into that prompt and nowhere else: not the ledger
// (pr_command records the parent, the comment id, the code and the new task
// number), not a log line, not a state file, not a notice (fixed sentences
// with numbers, built by the broker). The new task's Draft PR is made by the
// normal path, whose title and description never carry the prompt (W3d-1).
//
// Limits (V-D5), all durable: the chain depth comes from
// <ReportDir>/<task>.revise.json ({"parent":N,"depth":D}, written atomically
// with mode 0600 right after the task is created; a task without one has depth
// 0), at most reviseMaxDepth; at most revisePerHour accepted revises per parent
// PR per hour, counted from the ledger; a comment id is handled once (the
// <task>.commands.json processed list, written before anything runs).

const (
	reviseMaxDepth = 3
	revisePerHour  = 2
	// reviseActor is the actor of a task a PR comment made (store.WithActor):
	// its own per-actor queue limit, and no author login anywhere.
	reviseActor = "system:pr_comment"
	// reviseGoalPrefix is the new task's prompt prefix (the console's form).
	reviseGoalPrefix = "Goal: "
	// maxInstructionRunes mirrors the broker's grammar (docs/46 V-D1).
	maxInstructionRunes = 800
	// noticeHookTimeout bounds one post_notice call (the broker client's
	// own limit is 33 s).
	noticeHookTimeout = 40 * time.Second

	// The revise codes of the pr_command ledger record (V-D4).
	ReviseQueueFull   = "queue_full"
	ReviseHeadChanged = "head_changed"
	ReviseInvalid     = "invalid"
	ReviseDepth       = "depth"

	// ReviseFileSuffix names a revise task's parent link next to its report.
	ReviseFileSuffix = ".revise.json"

	// The notice kinds (post_notice).
	NoticeStarted = "started"
	NoticePR      = "pr"
	noticePosted  = "posted"
)

// Noticer posts the fixed follow-up notice on a parent task's PR (BrokerMR in
// production). It returns "" when posted, else a fixed code.
type Noticer interface {
	PostNotice(ctx context.Context, parent store.Task, kind string, ref int64) string
}

// submitFuncs are the API's internal submit and cancel (api.NewDaemon calls
// SetSubmitter): submit returns the new task's id and "" or a fixed code
// (queue_full, invalid or failed).
type submitFuncs struct {
	submit func(context.Context, store.Task) (int64, string)
	cancel func(context.Context, int64) error
}

// SetSubmitter wires the API's internal submit path (the same validation and
// queue limits as POST /tasks) and its cancel. Without it no revise runs.
func (p *Provider) SetSubmitter(submit func(context.Context, store.Task) (int64, string), cancel func(context.Context, int64) error) {
	p.submitMu.Lock()
	defer p.submitMu.Unlock()
	p.submitter = submitFuncs{submit: submit, cancel: cancel}
}

func (p *Provider) submitFns() submitFuncs {
	p.submitMu.Lock()
	defer p.submitMu.Unlock()
	return p.submitter
}

// prReviseAllowed (V-D3): pr_revise, pr_commands and draft_pr all pass the
// floor and the allowlist (ai_review is not needed).
func (p *Provider) prReviseAllowed() bool {
	allow := p.cfg.MRAllow
	if p.cfg.Policy != nil {
		allow = p.cfg.Policy.Current().AllowList()
	}
	return allow.Permit(publish.KindPRRevise) == nil && allow.Permit(publish.KindPRCommands) == nil &&
		allow.Permit(publish.KindDraftPR) == nil
}

// reviseCommandsOn: a revise command can run now.
func (p *Provider) reviseCommandsOn() bool {
	f := p.submitFns()
	return f.submit != nil && f.cancel != nil && p.prReviseAllowed()
}

// reviewCommandsOn: a review command can run now (docs/45).
func (p *Provider) reviewCommandsOn() bool {
	return p.cfg.Review != nil && p.prCommandsAllowed()
}

// validInstruction is the broker's V-D1 check again: 1..800 runes of valid
// UTF-8, no control or format character, no line or paragraph separator, no
// leading or trailing white space (the broker trims it).
func validInstruction(s string) bool {
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > maxInstructionRunes {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == 0x2028 || r == 0x2029 {
			return false
		}
	}
	return strings.TrimSpace(s) == s
}

// handleRevise handles one revise command once (st is the task's state, the
// id not yet in it). false stops this task's round (the state could not be
// saved: nothing ran).
func (p *Provider) handleRevise(ctx context.Context, t store.Task, c PRCommand, st commandsState) bool {
	code := CommandAccepted
	depth := 0
	switch {
	case c.Head == "" || c.Head != t.HeadSHA:
		code = ReviseHeadChanged
	case !validInstruction(c.Instruction) || refine.LooksLikeSecret(c.Instruction):
		code = ReviseInvalid
	}
	if code == CommandAccepted {
		parent, err := p.reviseDepth(t.ID)
		switch {
		case err != nil:
			code = CommandFailed
		case parent+1 > reviseMaxDepth:
			code = ReviseDepth
		default:
			depth = parent + 1
		}
	}
	if code == CommandAccepted {
		n, err := p.acceptedLastHour(t.ID, cmdRevise)
		switch {
		case err != nil:
			code = CommandFailed
		case n >= revisePerHour:
			code = CommandRateLimited
		}
	}
	// The id is recorded BEFORE anything runs: at most once, also across a
	// crash or a restart.
	st.Processed = append(st.Processed, c.CommentID)
	if len(st.Processed) > cmdMaxProcessed {
		st.Processed = st.Processed[len(st.Processed)-cmdMaxProcessed:]
	}
	if err := p.saveCommands(t.ID, st); err != nil {
		log.Printf("orchd: pr commands: task %d state not saved", t.ID)
		return false
	}
	// From here the work finishes even when the poller is stopped: a
	// processed comment never leaves a task without its link and record.
	wctx := store.WithActor(context.WithoutCancel(ctx), reviseActor)
	var id int64
	if code == CommandAccepted {
		id, code = p.createRevise(wctx, t, c, depth)
	}
	if code != CommandAccepted {
		_ = p.recordRevise(t.ID, c.CommentID, code, 0)
		log.Printf("orchd: pr command revise task %d comment %d: %s", t.ID, c.CommentID, code)
		return true
	}
	log.Printf("orchd: pr command revise task %d comment %d: %s, task %d (depth %d)", t.ID, c.CommentID, code, id, depth)
	p.postNotice(wctx, t, NoticeStarted, id)
	return true
}

// createRevise creates the follow-up task through the API's submit path, then
// writes its parent link and the accepted ledger record. When either write
// fails the new task is cancelled (an unlinked task would restart the chain
// and escape the hourly count) and the code is failed.
func (p *Provider) createRevise(ctx context.Context, t store.Task, c PRCommand, depth int) (int64, string) {
	f := p.submitFns()
	id, code := callSubmit(ctx, f.submit, store.Task{Repo: t.Repo, Base: c.Head, Prompt: reviseGoalPrefix + c.Instruction,
		Class: t.Class, Agent: t.Agent})
	switch code {
	case "":
	case ReviseQueueFull, ReviseInvalid:
		return 0, code
	default:
		return 0, CommandFailed
	}
	if id < 1 {
		return 0, CommandFailed
	}
	err := p.saveRevise(id, reviseLink{Parent: t.ID, Depth: depth})
	if err == nil {
		if err = p.recordRevise(t.ID, c.CommentID, CommandAccepted, id); err != nil {
			_ = os.Remove(RevisePath(p.cfg.ReportDir, id)) // the link this call wrote
		}
	}
	if err != nil {
		if cerr := f.cancel(ctx, id); cerr != nil {
			log.Printf("orchd: pr command revise task %d: new task %d not cancelled", t.ID, id)
		}
		return 0, CommandFailed
	}
	return id, CommandAccepted
}

// callSubmit runs the submitter; a panic inside it is a failure (its value is
// never logged: it could hold the prompt).
func callSubmit(ctx context.Context, submit func(context.Context, store.Task) (int64, string), t store.Task) (id int64, code string) {
	defer func() {
		if recover() != nil {
			id, code = 0, CommandFailed
		}
	}()
	return submit(ctx, t)
}

// recordRevise appends the pr_command ledger event of a revise: the parent
// task, the command, the comment id, the code and (accepted) the new task.
// Never the instruction and never the author.
func (p *Provider) recordRevise(parent, comment int64, code string, newTask int64) error {
	payload := map[string]any{"task": int(parent), "command": cmdRevise, "comment_id": comment, "code": code}
	if newTask > 0 {
		payload["new_task"] = int(newTask)
	}
	home, err := gate.Home(p.cfg.GateHome)
	if err == nil {
		err = ledger.Append(policy.OrchLedgerPath(home), "pr_command", policy.OrchRepo, payload, time.Now().UTC())
	}
	if err != nil {
		log.Printf("orchd: ledger: pr command of task %d not recorded", parent)
	}
	return err
}

// ---------- the parent link ----------

// reviseLink is <ReportDir>/<task>.revise.json.
type reviseLink struct {
	Parent int64 `json:"parent"`
	Depth  int   `json:"depth"`
}

// RevisePath is where task id's parent link lives in reportDir.
func RevisePath(reportDir string, id int64) string {
	return filepath.Join(reportDir, taskID(store.Task{ID: id})+ReviseFileSuffix)
}

var errReviseLink = errors.New("revise link unreadable")

// loadRevise reads task id's link strictly. found is false when there is
// none; anything else unreadable is an error.
func (p *Provider) loadRevise(id int64) (reviseLink, bool, error) {
	var l reviseLink
	b, err := os.ReadFile(RevisePath(p.cfg.ReportDir, id))
	if errors.Is(err, os.ErrNotExist) {
		return l, false, nil
	}
	if err != nil || len(b) > 4<<10 {
		return l, false, errReviseLink
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&l) != nil {
		return reviseLink{}, false, errReviseLink
	}
	if _, err := dec.Token(); err != io.EOF || l.Parent < 1 || l.Parent == id || l.Depth < 1 || l.Depth > reviseMaxDepth {
		return reviseLink{}, false, errReviseLink
	}
	return l, true, nil
}

// reviseDepth is task id's chain depth: 0 without a link (an ordinary task).
// An unreadable link is an error (fail closed: never treated as depth 0).
func (p *Provider) reviseDepth(id int64) (int, error) {
	l, found, err := p.loadRevise(id)
	if err != nil || !found {
		return 0, err
	}
	return l.Depth, nil
}

// saveRevise writes the link atomically: a 0600 temporary file in the report
// dir, synced, then renamed. An existing link is never replaced.
func (p *Provider) saveRevise(id int64, l reviseLink) error {
	body, err := json.Marshal(l)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(p.cfg.ReportDir, 0o700); err != nil {
		return err
	}
	dst := RevisePath(p.cfg.ReportDir, id)
	if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
		return errReviseLink
	}
	f, err := os.CreateTemp(p.cfg.ReportDir, ".tmp-revise-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(body); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// ---------- the notices ----------

// postNotice sends one notice for parent (best effort): one log line and one
// pr_notice ledger record with the numbers and the code, nothing else. It
// never changes a task or a PR.
func (p *Provider) postNotice(ctx context.Context, parent store.Task, kind string, ref int64) {
	if p.cfg.Notice == nil {
		return
	}
	limit := p.noticeTimeout
	if limit <= 0 {
		limit = noticeHookTimeout
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	code := callNotice(cctx, p.cfg.Notice, parent, kind, ref)
	cancel()
	switch {
	case code == "":
		code = noticePosted
	case !mrCodeRe.MatchString(code):
		code = mrCodeInternal
	}
	log.Printf("orchd: pr notice %s task %d ref %d: %s", kind, parent.ID, ref, code)
	home, err := gate.Home(p.cfg.GateHome)
	if err == nil {
		err = ledger.Append(policy.OrchLedgerPath(home), "pr_notice", policy.OrchRepo, map[string]any{
			"task": int(parent.ID), "kind": kind, "ref": ref, "code": code,
		}, time.Now().UTC())
	}
	if err != nil {
		log.Printf("orchd: ledger: pr notice of task %d not recorded", parent.ID)
	}
}

func callNotice(ctx context.Context, n Noticer, parent store.Task, kind string, ref int64) (code string) {
	defer func() {
		if recover() != nil {
			code = mrCodeInternal
		}
	}()
	return n.PostNotice(ctx, parent, kind, ref)
}

// startPRNotice runs after task t's Draft PR was recorded as created: when t
// is a revise task (it has a parent link) the parent's PR gets the pr notice
// with the new PR number. In its own goroutine; it never changes t or its PR.
func (p *Provider) startPRNotice(ctx context.Context, t store.Task, iid int64) {
	if p.cfg.Notice == nil {
		return
	}
	l, found, err := p.loadRevise(t.ID)
	if err != nil {
		log.Printf("orchd: pr notice: task %d parent link unreadable", t.ID)
		return
	}
	if !found {
		return
	}
	wctx := context.WithoutCancel(ctx)
	p.notices.Add(1)
	go func() {
		defer p.notices.Done()
		defer func() {
			if recover() != nil {
				log.Printf("orchd: pr notice for task %d panicked", t.ID)
			}
		}()
		parent, err := p.st.GetTask(wctx, l.Parent)
		if err != nil || parent.MRState != store.MRCreated || parent.MRIID < 1 || !headRe.MatchString(parent.HeadSHA) {
			log.Printf("orchd: pr notice pr task %d ref %d: skipped (parent has no PR)", l.Parent, iid)
			return
		}
		p.postNotice(wctx, parent, NoticePR, iid)
	}()
}

// waitNotices waits for the PR notice goroutines (tests).
func (p *Provider) waitNotices() { p.notices.Wait() }

// ---------- the broker call (BrokerMR) ----------

// PostNotice calls post_notice with the parent's repository, task, PR number
// and head, the kind and the number (the new task or the new PR). The answer
// must be exactly {"posted": true}; anything else is upstream_error.
func (b *BrokerMR) PostNotice(ctx context.Context, parent store.Task, kind string, ref int64) string {
	if parent.ID < 1 || parent.ID > 999999999 || parent.MRIID < 1 || parent.MRIID > 999999999 || !headRe.MatchString(parent.HeadSHA) ||
		!filepath.IsAbs(parent.Repo) || (kind != NoticeStarted && kind != NoticePR) || ref < 1 || ref > 999999999 {
		return mrCodeBadRequest
	}
	raw, oerr := b.Client.Do(ctx, "post_notice", map[string]any{"repo": parent.Repo, "task": parent.ID, "iid": parent.MRIID,
		"head": parent.HeadSHA, "kind": kind, "ref": ref})
	if oerr != nil {
		if oerr.TimedOut {
			return mrCodeTimeout
		}
		return oerr.Code
	}
	var r struct {
		Posted *bool `json:"posted"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&r) != nil || r.Posted == nil || !*r.Posted {
		return mrCodeUpstream
	}
	if _, err := dec.Token(); err != io.EOF {
		return mrCodeUpstream
	}
	return ""
}
