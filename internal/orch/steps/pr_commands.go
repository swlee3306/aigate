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
	"regexp"
	"sort"
	"strconv"
	"time"

	"aigate/internal/gate"
	"aigate/internal/ledger"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/publish"
	"aigate/internal/orch/store"
)

// PR comment commands, step 1: `/orch review` (docs/45). Every minute orchd
// asks the broker (list_commands) for the commands on its recent Draft PRs.
// The broker reads the comments and answers only {comment_id, author,
// reviewer} for lines that match the grammar exactly, written by an author
// listed in broker.json: no comment text ever reaches orchd. For each new
// comment id orchd runs the existing review path again on the PR's current
// head (reviewer choice, switches, policy, diff collection all unchanged),
// with the comment id as the review's "request" (one comment per request).
//
// docs/46: `/orch revise <instruction>` (pr_revise.go) shares the poller, the
// state file and the ledger record; it needs pr_revise, pr_commands and
// draft_pr (not ai_review), and a review command needs what it needed before.
//
// Limits: only when the allowlist names pr_commands AND ai_review (and
// draft_pr, as for every AI review); the 10 newest tasks with a created PR
// updated in the last 3 days; 3 accepted commands per PR per hour (counted
// from the ledger); a comment id is handled once, also across restarts
// (<ReportDir>/<task>.commands.json, written before the review starts);
// pr_closed stops the polling of that task, and so does repo_not_mapped (the
// project was removed from the registry); every other code is retried next
// round. The outcome is one pr_command
// ledger record (task, command, reviewer, comment id, code) and one log line:
// never comment text and never the author.

const (
	cmdPollInterval = 60 * time.Second
	cmdMaxTasks     = 10
	cmdScanTasks    = 200
	cmdMaxAge       = 72 * time.Hour
	cmdPerHour      = 3
	cmdMaxProcessed = 50
	cmdMaxListed    = 5

	// The pr_command ledger codes (C-D5).
	CommandAccepted    = "accepted"
	CommandRateLimited = "rate_limited"
	CommandSwitchedOff = "switched_off"
	CommandFailed      = "failed"

	cmdCodeClosed    = "pr_closed"
	cmdCodeNotMapped = "repo_not_mapped"
)

// CommandsFileSuffix names a task's command state next to its report.
const CommandsFileSuffix = ".commands.json"

// PRCommand is one command the broker found. Command is "review" (Reviewer
// "" means the policy's whole reviewer list) or, docs/46, "revise" with the
// Instruction (the only comment text orchd ever receives; it goes into the new
// task's prompt and nowhere else) and Head, the PR's live head the broker
// answered ("" when it sent none).
type PRCommand struct {
	CommentID   int64
	Reviewer    string
	Command     string
	Instruction string
	Head        string
}

// The command kinds (docs/45, docs/46).
const (
	cmdReview = "review"
	cmdRevise = "revise"
)

// CommandLister asks the broker for the commands on a task's PR. code is ""
// on success, "pr_closed" when the PR is no longer open, else a fixed code.
type CommandLister interface {
	ListCommands(ctx context.Context, t store.Task) ([]PRCommand, string)
}

// prCommandsAllowed: pr_commands passes the floor and the allowlist, and so
// does every AI review (draft_pr and ai_review).
func (p *Provider) prCommandsAllowed() bool {
	allow := p.cfg.MRAllow
	if p.cfg.Policy != nil {
		allow = p.cfg.Policy.Current().AllowList()
	}
	return allow.Permit(publish.KindPRCommands) == nil && p.aiReviewAllowed()
}

// RunCommandPoller polls every cmdPollInterval until ctx ends (orchd runs it
// for the daemon's lifetime). Nothing happens without Commands and Review.
func (p *Provider) RunCommandPoller(ctx context.Context) {
	if p.cfg.Commands == nil {
		return
	}
	iv := p.cmdInterval
	if iv <= 0 {
		iv = cmdPollInterval
	}
	tk := time.NewTicker(iv)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			p.pollCommands(ctx)
		}
	}
}

// pollCommands is one round. A failure is logged and retried next round.
func (p *Provider) pollCommands(ctx context.Context) {
	defer func() {
		if recover() != nil {
			log.Printf("orchd: pr commands: round failed")
		}
	}()
	if p.cfg.Commands == nil || (!p.reviewCommandsOn() && !p.reviseCommandsOn()) {
		return
	}
	for _, t := range p.commandTasks(ctx) {
		if ctx.Err() != nil {
			return
		}
		p.pollTask(ctx, t)
	}
}

// commandTasks are the newest tasks (at most cmdMaxTasks) with a created PR,
// updated in the last cmdMaxAge, whose polling has not stopped.
func (p *Provider) commandTasks(ctx context.Context) []store.Task {
	list, err := p.st.ListTasks(ctx, cmdScanTasks)
	if err != nil {
		log.Printf("orchd: pr commands: task list unavailable")
		return nil
	}
	var out []store.Task
	now := p.now()
	for _, t := range list {
		if len(out) == cmdMaxTasks {
			break
		}
		if t.MRState != store.MRCreated || t.MRIID < 1 || !headRe.MatchString(t.HeadSHA) || now.Sub(t.UpdatedAt) > cmdMaxAge {
			continue
		}
		st, err := p.loadCommands(t.ID)
		if err != nil || st.Closed {
			continue
		}
		out = append(out, t)
	}
	return out
}

func (p *Provider) pollTask(ctx context.Context, t store.Task) {
	cmds, code := p.cfg.Commands.ListCommands(ctx, t)
	if code == cmdCodeClosed || code == cmdCodeNotMapped {
		st, err := p.loadCommands(t.ID)
		if err == nil {
			st.Closed = true
			if code == cmdCodeNotMapped {
				st.Reason = cmdCodeNotMapped
			}
			err = p.saveCommands(t.ID, st)
		}
		if err != nil {
			log.Printf("orchd: pr commands: task %d state not saved", t.ID)
			return
		}
		if code == cmdCodeNotMapped {
			log.Printf("orchd: pr commands: task %d repo not mapped, polling stopped", t.ID)
			return
		}
		log.Printf("orchd: pr commands: task %d PR closed, polling stopped", t.ID)
		return
	}
	if code != "" {
		if !mrCodeRe.MatchString(code) {
			code = mrCodeInternal
		}
		log.Printf("orchd: pr commands: task %d list %s", t.ID, code)
		return
	}
	sort.Slice(cmds, func(i, j int) bool { return cmds[i].CommentID < cmds[j].CommentID })
	for _, c := range cmds {
		if !p.handleCommand(ctx, t, c) {
			return
		}
	}
}

// handleCommand handles one command once. false stops this task's round
// (its state could not be read or saved: nothing runs then).
func (p *Provider) handleCommand(ctx context.Context, t store.Task, c PRCommand) bool {
	st, err := p.loadCommands(t.ID)
	if err != nil {
		log.Printf("orchd: pr commands: task %d state unreadable", t.ID)
		return false
	}
	for _, id := range st.Processed {
		if id == c.CommentID {
			return true // handled before (also before a restart)
		}
	}
	if c.Command == cmdRevise {
		if !p.reviseCommandsOn() {
			return true // docs/46 V-D3: policy off is silent (no record)
		}
		return p.handleRevise(ctx, t, c, st)
	}
	if !p.reviewCommandsOn() {
		return true // only revise is on: a review command is not acted on
	}
	code := CommandAccepted
	reviewers := p.reviewers()
	if c.Reviewer != "" {
		reviewers = nil
		for _, r := range p.reviewers() {
			if r == c.Reviewer {
				reviewers = []string{r}
			}
		}
		if reviewers == nil {
			code = CommandSwitchedOff // not a reviewer of the policy
		}
	}
	_, isReq := p.cfg.Review.(ReviewRequester)
	if code == CommandAccepted && !isReq {
		code = CommandFailed
	}
	if code == CommandAccepted {
		n, err := p.acceptedLastHour(t.ID, cmdReview)
		switch {
		case err != nil:
			code = CommandFailed
		case n >= cmdPerHour:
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
	if err := p.recordCommand(t.ID, c, code); err != nil && code == CommandAccepted {
		// The hourly count lives in the ledger: without the record, do not run.
		code = CommandFailed
	}
	log.Printf("orchd: pr command review task %d comment %d reviewer %s: %s", t.ID, c.CommentID, reviewerWord(c.Reviewer), code)
	if code == CommandAccepted {
		p.runReviews(ctx, t, t.MRIID, reviewers, c.CommentID)
	}
	return true
}

func reviewerWord(r string) string {
	if r == "" {
		return "all"
	}
	return r
}

// recordCommand appends the pr_command ledger event. No comment text and no
// author: the task, the command, the reviewer asked for, the comment id and
// the code.
func (p *Provider) recordCommand(id int64, c PRCommand, code string) error {
	home, err := gate.Home(p.cfg.GateHome)
	if err == nil {
		err = ledger.Append(policy.OrchLedgerPath(home), "pr_command", policy.OrchRepo, map[string]any{
			"task": int(id), "command": "review", "reviewer": c.Reviewer, "comment_id": c.CommentID, "code": code,
		}, time.Now().UTC())
	}
	if err != nil {
		log.Printf("orchd: ledger: pr command of task %d not recorded", id)
	}
	return err
}

// acceptedLastHour counts the task's accepted pr_command events of command
// (review or revise; a record without "command" is a review, docs/45) of the
// last hour in the ledger.
func (p *Provider) acceptedLastHour(id int64, command string) (int, error) {
	home, err := gate.Home(p.cfg.GateHome)
	if err != nil {
		return 0, err
	}
	evs, err := ledger.Events(policy.OrchLedgerPath(home))
	if err != nil {
		return 0, err
	}
	since := p.now().Add(-time.Hour)
	n := 0
	for _, e := range evs {
		if e.Type != "pr_command" || e.Payload["code"] != CommandAccepted {
			continue
		}
		if c, ok := e.Payload["command"].(string); (ok && c != command) || (!ok && command != cmdReview) {
			continue
		}
		if task, ok := e.Payload["task"].(json.Number); !ok || task.String() != strconv.FormatInt(id, 10) {
			continue // the ledger reads numbers as json.Number
		}
		ts, err := time.Parse(time.RFC3339Nano, e.TS)
		if err != nil || ts.After(since) {
			n++ // an unreadable time counts (fail closed)
		}
	}
	return n, nil
}

// ---------- the state file ----------

// commandsState is <ReportDir>/<task>.commands.json: the handled comment ids
// (at most cmdMaxProcessed, oldest dropped first), whether polling stopped
// and, only when the stop was not a closed PR, why ("repo_not_mapped"; absent
// for pr_closed, so those files are unchanged).
type commandsState struct {
	Processed []int64 `json:"processed"`
	Closed    bool    `json:"closed"`
	Reason    string  `json:"reason,omitempty"`
}

// CommandsPath is where task id's command state lives in reportDir.
func CommandsPath(reportDir string, id int64) string {
	return filepath.Join(reportDir, taskID(store.Task{ID: id})+CommandsFileSuffix)
}

var errCommandsState = errors.New("commands state unreadable")

// loadCommands reads the state strictly. A missing file is an empty state;
// anything else unreadable is an error (the task is then skipped: an unknown
// set of handled ids must not lead to handling one twice).
func (p *Provider) loadCommands(id int64) (commandsState, error) {
	var st commandsState
	b, err := os.ReadFile(CommandsPath(p.cfg.ReportDir, id))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil || len(b) > 64<<10 {
		return st, errCommandsState
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&st) != nil {
		return commandsState{}, errCommandsState
	}
	if _, err := dec.Token(); err != io.EOF || len(st.Processed) > cmdMaxProcessed ||
		(st.Reason != "" && (st.Reason != cmdCodeNotMapped || !st.Closed)) {
		return commandsState{}, errCommandsState
	}
	for _, c := range st.Processed {
		if c < 1 {
			return commandsState{}, errCommandsState
		}
	}
	return st, nil
}

// saveCommands writes the state atomically (a 0600 temporary file in the
// report dir, synced, then renamed over the old one).
func (p *Provider) saveCommands(id int64, st commandsState) error {
	if st.Processed == nil {
		st.Processed = []int64{}
	}
	body, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(p.cfg.ReportDir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(p.cfg.ReportDir, ".tmp-cmds-*")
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
	return os.Rename(tmp, CommandsPath(p.cfg.ReportDir, id))
}

// ---------- the broker call (BrokerMR) ----------

// cmdAuthorRE: the author shape the broker answers (a GitHub or GitLab
// login). It is checked and dropped here: orchd keeps no author.
var cmdAuthorRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,254}$`)

// ListCommands calls list_commands with the task's repository, PR number and
// head, and checks the answer strictly: {"commands":[{comment_id, author,
// reviewer}]} with at most 5 entries, positive distinct ids and a known
// reviewer ("" = the policy's list). Anything else is upstream_error.
func (b *BrokerMR) ListCommands(ctx context.Context, t store.Task) ([]PRCommand, string) {
	if t.ID < 1 || t.ID > 999999999 || t.MRIID < 1 || t.MRIID > 999999999 || !headRe.MatchString(t.HeadSHA) || !filepath.IsAbs(t.Repo) {
		return nil, mrCodeBadRequest
	}
	raw, oerr := b.Client.Do(ctx, "list_commands", map[string]any{"repo": t.Repo, "task": t.ID, "iid": t.MRIID, "head": t.HeadSHA})
	if oerr != nil {
		if oerr.TimedOut {
			return nil, mrCodeTimeout
		}
		return nil, oerr.Code
	}
	var r struct {
		Commands *[]struct {
			CommentID   *int64  `json:"comment_id"`
			Author      *string `json:"author"`
			Reviewer    *string `json:"reviewer"`
			Command     *string `json:"command"`     // docs/46; absent (an older broker): review
			Instruction *string `json:"instruction"` // docs/46: revise only
		} `json:"commands"`
		Head *string `json:"head"` // docs/46; absent from an older broker
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&r) != nil || r.Commands == nil || len(*r.Commands) > cmdMaxListed {
		return nil, mrCodeUpstream
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, mrCodeUpstream
	}
	head := ""
	if r.Head != nil {
		if !headRe.MatchString(*r.Head) {
			return nil, mrCodeUpstream
		}
		head = *r.Head
	}
	out := []PRCommand{}
	seen := map[int64]bool{}
	for _, c := range *r.Commands {
		if c.CommentID == nil || c.Author == nil || c.Reviewer == nil || *c.CommentID < 1 || seen[*c.CommentID] ||
			!cmdAuthorRE.MatchString(*c.Author) {
			return nil, mrCodeUpstream
		}
		switch *c.Reviewer {
		case "", reviewerOpenAI, reviewerClaude, reviewerCodex:
		default:
			return nil, mrCodeUpstream
		}
		pc := PRCommand{CommentID: *c.CommentID, Reviewer: *c.Reviewer, Command: cmdReview, Head: head}
		if c.Command != nil {
			pc.Command = *c.Command
		}
		switch {
		case pc.Command == cmdReview && c.Instruction == nil:
		case pc.Command == cmdRevise && c.Instruction != nil && *c.Reviewer == "" && validInstruction(*c.Instruction):
			pc.Instruction = *c.Instruction
		default:
			return nil, mrCodeUpstream
		}
		seen[*c.CommentID] = true
		out = append(out, pc)
	}
	return out, ""
}
