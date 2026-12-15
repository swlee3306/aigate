package steps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"strconv"
	"time"

	"aigate/internal/gate"
	"aigate/internal/ledger"
	"aigate/internal/orch/broker"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/store"
)

// docs/69-70 (B3): merge the pull request of a task by itself, only when every
// condition holds, evaluated here after all reviewers finished. The broker
// checks its own part again (switch, live pull request, pinned head, daily cap).
// Any doubt means no merge: a person merges. Nothing here reads or sends the
// task's prompt, the paths or the diff beyond what the reviews already used.
const (
	autoMergeMaxFiles = 5
	autoMergeMaxLines = 150
	// autoChainMax bounds the walk up an auto-revise chain (a chain has at most
	// autoMaxAttempts fixes, so this is generous and stops a cycle).
	autoChainMax = 10
	// autoMergeCallTimeout bounds the merge call (the client's own limit is 43 s).
	autoMergeCallTimeout = 50 * time.Second

	// Codes orchd itself records (the broker's merge_pr codes are the others).
	amNotOK          = "not_ok"            // the gate verdict is not ok
	amApprovalHist   = "approval_history"  // the task or an ancestor needed a human approval once
	amReviewIncomp   = "review_incomplete" // a reviewer did not post, or its warn count is unknown, or none ran
	amNothingReview  = "nothing_to_review" // every reviewer found no diff to read (a deletion, rename or the like): a person looks
	amReviewWarn     = "review_warn"       // a reviewer posted a warn
	amTooLarge       = "too_large"         // over 5 files or 150 lines
	amSizeUnknown    = "size_unknown"      // the change size could not be read (binary file included)
	amCheckFailed    = "check_failed"      // a local check could not be done
	amUnsupported    = "unsupported"       // no merger wired in
	amLinked         = "linked_task"       // a revise or repair task: built on another task\'s change
	amInternal       = "internal_error"
	autoMergeLedger  = "auto_merge"
	autoMergeMerged  = "merged"
	autoMergeUnknown = "unknown"
)

// reviewResult is what one automatic reviewer ended with.
type reviewResult struct {
	Reviewer string
	Code     string // reviewPosted or the fixed failure code
	Warns    int    // the "주의" remarks of the posted comment
	Known    bool   // Warns was reported (an older broker does not)
}

// PRMerger asks the broker to merge the pull request iid of task t (*BrokerMR).
// The answer is one fixed code; "merged" is the only success.
type PRMerger interface {
	MergePR(ctx context.Context, t store.Task, iid int64) string
}

// ChangeSizer reports the size of a task's change, the same diff the review read.
// ok is false when it could not be counted (or a binary file is in it).
type ChangeSizer interface {
	ChangeSize(ctx context.Context, t store.Task) (files int, lines int64, ok bool)
}

// ChangeSize counts the files and changed lines between the review base and the
// task's head (renames count as a delete and an add, binary files make it unknown).
func (b *BrokerMR) ChangeSize(ctx context.Context, t store.Task) (int, int64, bool) {
	base := b.reviewBase(t)
	if base == "" || !headRe.MatchString(t.HeadSHA) {
		return 0, 0, false
	}
	list, ok := b.numstat(ctx, t.Repo, base, t.HeadSHA)
	if !ok {
		return 0, 0, false
	}
	var lines int64
	for _, e := range list {
		if e.Binary {
			return len(list), 0, false
		}
		lines += e.Added + e.Deleted
	}
	// The reviewers must have seen EVERY changed file: a deleted file, a binary
	// patch, an odd path or one over the size budget is left out of what they read
	// (selectReviewDiff), and then "no warn" says nothing about it.
	raw, code := b.unifiedDiff(ctx, t.Repo, base, t.HeadSHA)
	if code != "" {
		return len(list), lines, false
	}
	sel := selectReviewDiff(raw)
	if sel.code != "" || sel.omitted != 0 || len(sel.files) != len(list) {
		return len(list), lines, false
	}
	return len(list), lines, true
}

var mergeCodes = map[string]bool{
	"merged": true, "too_large": true, "switch_off": true, "cap_reached": true, "not_open": true, "draft": true,
	"sha_mismatch": true, "not_mergeable": true, "forbidden": true, "api_error": true, "unknown": true,
}

// MergePR sends merge_pr with exactly the repository, the pull request number,
// the head the gate passed and the task. A call whose answer did not arrive after
// the request was written may have merged: it is "unknown", never retried.
func (b *BrokerMR) MergePR(ctx context.Context, t store.Task, iid int64) string {
	if !headRe.MatchString(t.HeadSHA) || t.ID < 1 || t.ID > 999999999 || iid < 1 || iid > 999999999 {
		return mrCodeBadRequest
	}
	raw, oerr := b.Client.Do(ctx, "merge_pr", map[string]any{"repo": t.Repo, "pr": iid, "sha": t.HeadSHA, "task": t.ID})
	if oerr != nil {
		switch {
		case oerr.Unsent:
			return oerr.Code // nothing was sent: the broker did nothing
		case oerr.TimedOut, oerr.Code == broker.CodeUnavailable:
			return autoMergeUnknown
		}
		if mrCodeRe.MatchString(oerr.Code) {
			return oerr.Code
		}
		return autoMergeUnknown
	}
	var r struct {
		Code string `json:"code"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil || !mergeCodes[r.Code] {
		return autoMergeUnknown
	}
	return r.Code
}

// autoChain is the task and every ancestor of its auto-revise chain (the failed
// tasks it was made from). ok is false when a link is unreadable or loops.
func (p *Provider) autoChain(id int64) ([]int64, bool) {
	walked := []int64{id} // the parent links followed (a repeat is a loop)
	ids := []int64{id}    // everything whose approval history counts (parents and roots)
	has := func(list []int64, v int64) bool {
		for _, x := range list {
			if x == v {
				return true
			}
		}
		return false
	}
	cur := id
	for i := 0; i < autoChainMax; i++ {
		l, found, err := p.loadAuto(cur)
		if err != nil {
			return nil, false
		}
		if !found {
			return ids, true
		}
		if has(walked, l.Parent) {
			return nil, false
		}
		walked = append(walked, l.Parent)
		for _, v := range []int64{l.Parent, l.Root} { // a missing middle link must not hide the root's history
			if !has(ids, v) {
				ids = append(ids, v)
			}
		}
		cur = l.Parent
	}
	return nil, false
}

// maybeAutoMerge runs after the automatic reviewers of task t finished (rs holds
// one result per reviewer that was started, n of them). It does nothing when the
// project's switch is off; otherwise it merges or records why not.
func (p *Provider) maybeAutoMerge(ctx context.Context, t store.Task, iid int64, rs []reviewResult, n int) {
	if p.cfg.AutoMergeOn == nil || !p.cfg.AutoMergeOn(ctx, t.Repo) {
		return
	}
	code := amInternal
	defer func() {
		if recover() != nil {
			code = amInternal
		}
		log.Printf("orchd: auto merge %s task %d", code, t.ID)
		p.recordAutoMerge(ctx, t.ID, code)
		// kept with the task too (best effort) so the console can say why it was not merged
		if err := p.st.SetAutoMerge(ctx, t.ID, code); err != nil {
			log.Printf("orchd: auto merge result of task %d not stored", t.ID)
		}
	}()
	code = p.autoMergeDecide(ctx, t, iid, rs, n)
	if code != "" {
		return
	}
	mg, ok := p.cfg.MR.(PRMerger)
	if !ok {
		code = amUnsupported
		return
	}
	mctx, cancel := context.WithTimeout(ctx, autoMergeCallTimeout)
	defer cancel()
	code = mg.MergePR(mctx, t, iid)
	if !mrCodeRe.MatchString(code) {
		code = autoMergeUnknown
	}
}

// autoMergeDecide returns "" when every orchd-side condition holds, else the
// fixed code of the first one that does not (cheapest and clearest first).
func (p *Provider) autoMergeDecide(ctx context.Context, t store.Task, iid int64, rs []reviewResult, n int) string {
	if t.Verdict != "ok" || !headRe.MatchString(t.HeadSHA) || iid < 1 {
		return amNotOK
	}
	if n < 1 || len(rs) != n {
		return amReviewIncomp
	}
	// Nothing for the reviewers to read (a pure deletion, a rename, only binary
	// files): their silence is not a failure, but nobody saw the change, so it goes
	// to a person with a code that says so.
	noDiff := true
	for _, r := range rs {
		if r.Code != "no_diff" {
			noDiff = false
		}
	}
	if noDiff {
		return amNothingReview
	}
	warns := 0
	for _, r := range rs {
		if r.Code != reviewPosted || !r.Known || r.Warns < 0 {
			return amReviewIncomp
		}
		warns += r.Warns
	}
	if warns > 0 {
		return amReviewWarn
	}
	chain, ok := p.autoChain(t.ID)
	if !ok {
		return amCheckFailed
	}
	// A revise or repair task is built on another task's head or branch: its
	// review and size cover only its own step, while its pull request carries the
	// parent's whole change. Those go to a person.
	for _, id := range chain {
		for _, path := range []string{RevisePath(p.cfg.ReportDir, id), RepairPath(p.cfg.ReportDir, id)} {
			if _, err := os.Stat(path); err == nil {
				return amLinked
			} else if !errors.Is(err, os.ErrNotExist) {
				return amCheckFailed
			}
		}
	}
	asked, err := p.st.ApprovalEverRequested(ctx, chain)
	if err != nil {
		return amCheckFailed
	}
	if asked {
		return amApprovalHist
	}
	sz, ok := p.cfg.MR.(ChangeSizer)
	if !ok {
		return amUnsupported
	}
	files, lines, ok := sz.ChangeSize(ctx, t)
	if !ok {
		return amSizeUnknown
	}
	if files > autoMergeMaxFiles || lines > autoMergeMaxLines {
		return amTooLarge
	}
	return ""
}

// recordAutoMerge appends the auto_merge ledger event: the task and a fixed code,
// nothing else (best effort).
func (p *Provider) recordAutoMerge(ctx context.Context, id int64, code string) {
	home, err := gate.Home(p.cfg.GateHome)
	if err == nil {
		err = ledger.Append(policy.OrchLedgerPath(home), autoMergeLedger, policy.OrchRepo, map[string]any{"task": int(id), "code": code}, time.Now().UTC())
	}
	if err != nil {
		log.Printf("orchd: ledger: auto merge of task %s not recorded", strconv.FormatInt(id, 10))
	}
}
