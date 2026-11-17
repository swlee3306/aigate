package steps

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"aigate/internal/gate"
	"aigate/internal/ledger"
	"aigate/internal/orch/machine"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/publish"
	"aigate/internal/orch/refine"
	"aigate/internal/orch/store"
	"aigate/internal/report"
	"aigate/internal/rules"
)

// Auto recovery stage 2: the repair task (docs/47). A task that failed with
// verification_incomplete because its base is red (base_not_green or
// base_unreliable), and that has a stage 1 diagnosis, may get ONE repair
// task per (repository, base), started by a person who signed the exact
// instruction (repair_task: the failed task, the red base and the
// instruction's SHA-256; the API and the broker check the signature). The
// repair task has the failed task's repository, class, agent and base and the
// prompt "Goal: " + instruction, and it is created through the API's own
// submit validation and queue limits (SetSubmitter, the same function as POST
// /tasks and a `/orch revise` comment) as the actor system:repair.
//
// Right after it is created orchd writes <ReportDir>/<task>.repair.json
// ({"parent":N,"base":"<sha>","prompt_sha256":"<hex>"}, 0600, atomic, never
// replaced). The gate runs that task in repair mode (gate.Options.RepairBase)
// only while that file's base is the task's base AND its prompt_sha256 is the
// SHA-256 of the instruction stored in the task's prompt (repairBaseFor); any
// difference is the normal gate.
//
// Durable limits: one repair per (repository, base), from the .repair.json
// files; at most repairPerHour started repairs per hour, from the ledger's
// repair records. The instruction is never logged, written to the ledger, a
// state file or an error: only numbers and fixed codes are.

const (
	// RepairFileSuffix names a repair task's link next to its report.
	RepairFileSuffix = ".repair.json"
	// repairActor is the actor of a repair task (store.WithActor).
	repairActor = "system:repair"
	// repairPerHour caps started repairs per rolling hour (R-D1).
	repairPerHour = 3
	// repairGoalPrefix is the prompt prefix (the console's form).
	repairGoalPrefix   = "Goal: "
	maxRepairLinkBytes = 4 << 10

	// Repair codes (API answers and the repair ledger record).
	RepairStarted         = "started"
	RepairPolicyOff       = "policy_off"
	RepairNotFound        = "not_found"
	RepairNotRepairable   = "not_repairable"
	RepairAlreadyRepaired = "already_repaired"
	RepairRateLimited     = "rate_limited"
	RepairQueueFull       = "queue_full"
	RepairInvalid         = "invalid"
	RepairFailed          = "failed"
)

var repairSHARE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// PromptSHA256 is the lowercase hex SHA-256 of the instruction's UTF-8 bytes:
// the prompt_sha256 a repair_task signature covers.
func PromptSHA256(instruction string) string {
	h := sha256.Sum256([]byte(instruction))
	return hex.EncodeToString(h[:])
}

// ValidRepairInstruction is the instruction rule (R-D3): 1..800 runes of
// valid UTF-8, no control or format character (so one line), no leading or
// trailing white space, nothing that looks like a secret.
func ValidRepairInstruction(s string) bool {
	return validInstruction(s) && !refine.LooksLikeSecret(s)
}

// RepairLink is <ReportDir>/<task>.repair.json.
type RepairLink struct {
	Parent       int64  `json:"parent"`
	Base         string `json:"base"`
	PromptSHA256 string `json:"prompt_sha256"`
}

// RepairPath is where task id's repair link lives in reportDir.
func RepairPath(reportDir string, id int64) string {
	return filepath.Join(reportDir, taskID(store.Task{ID: id})+RepairFileSuffix)
}

var errRepairLink = errors.New("repair link unreadable")

// readRepairLink reads one link strictly (regular file, no symlink, size cap,
// exact keys, valid values). found is false when there is none.
func readRepairLink(path string, id int64) (RepairLink, bool, error) {
	var l RepairLink
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return l, false, nil
	}
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxRepairLinkBytes {
		return l, false, errRepairLink
	}
	b, err := os.ReadFile(path)
	if err != nil || len(b) > maxRepairLinkBytes {
		return l, false, errRepairLink
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(b, &raw) != nil || len(raw) != 3 {
		return l, false, errRepairLink
	}
	for _, k := range []string{"parent", "base", "prompt_sha256"} {
		if _, ok := raw[k]; !ok { // exact spelling
			return l, false, errRepairLink
		}
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&l) != nil {
		return RepairLink{}, false, errRepairLink
	}
	if _, err := dec.Token(); err != io.EOF || l.Parent < 1 || l.Parent == id || !repairSHARE.MatchString(l.Base) || !isHex64(l.PromptSHA256) {
		return RepairLink{}, false, errRepairLink
	}
	return l, true, nil
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !(s[i] >= '0' && s[i] <= '9' || s[i] >= 'a' && s[i] <= 'f') {
			return false
		}
	}
	return true
}

// LoadRepair reads task id's repair link.
func (p *Provider) LoadRepair(id int64) (RepairLink, bool, error) {
	return readRepairLink(RepairPath(p.cfg.ReportDir, id), id)
}

// saveRepair writes the link atomically and never over an existing one: a
// 0600 temporary file in the report dir, synced, then hard-linked to the
// final name (which fails when the name exists).
func (p *Provider) saveRepair(id int64, l RepairLink) error {
	body, err := json.Marshal(l)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(p.cfg.ReportDir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(p.cfg.ReportDir, ".tmp-repair-*")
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
	return os.Link(tmp, RepairPath(p.cfg.ReportDir, id))
}

// ---------- the gate option ----------

// repairBaseFor reports whether task t runs the gate in repair mode: it has a
// readable repair link whose base is t's base, t's prompt is "Goal: " + an
// instruction whose SHA-256 is the link's prompt_sha256, and the link's parent
// is a task of the same repository on the same base. Anything else (no link,
// an unreadable link, any difference) is the normal gate.
func (p *Provider) repairBaseFor(ctx context.Context, t store.Task) bool {
	l, found, err := p.LoadRepair(t.ID)
	if err != nil {
		log.Printf("orchd: repair: task %d link unreadable, normal gate", t.ID)
		return false
	}
	if !found {
		return false
	}
	instr, ok := strings.CutPrefix(t.Prompt, repairGoalPrefix)
	if !ok || l.Base != t.Base || PromptSHA256(instr) != l.PromptSHA256 {
		log.Printf("orchd: repair: task %d link does not match the task, normal gate", t.ID)
		return false
	}
	parent, err := p.st.GetTask(context.WithoutCancel(ctx), l.Parent)
	if err != nil || parent.Repo != t.Repo || parent.Base != t.Base {
		log.Printf("orchd: repair: task %d parent does not match, normal gate", t.ID)
		return false
	}
	return true
}

// ---------- eligibility ----------

// RepairAllowed: base_repair passes the floor and the allowlist (the
// policy's when set, else MRAllow).
func (p *Provider) RepairAllowed() bool {
	allow := p.cfg.MRAllow
	if p.cfg.Policy != nil {
		allow = p.cfg.Policy.Current().AllowList()
	}
	return allow.Permit(publish.KindBaseRepair) == nil
}

// RepairEligibility checks R-D1 for task id except the diagnosis (the API
// reads that file itself): the policy, the task's state, verdict and report,
// one repair per (repository, base) and, when withRate, the hourly cap. It
// returns the task, "" or a fixed code, and for already_repaired the repair
// task's number.
func (p *Provider) RepairEligibility(ctx context.Context, id int64, withRate bool) (store.Task, string, int64) {
	if !p.RepairAllowed() {
		return store.Task{}, RepairPolicyOff, 0
	}
	t, err := p.st.GetTask(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return store.Task{}, RepairNotFound, 0
	}
	if err != nil {
		return store.Task{}, RepairFailed, 0
	}
	if t.State != machine.StateFailed || t.Verdict != string(rules.CategoryIncomplete) || !repairSHARE.MatchString(t.Base) {
		return t, RepairNotRepairable, 0
	}
	r, ok := (&BrokerMR{ReportDir: p.cfg.ReportDir}).readTaskReport(t)
	if !ok || r.Category != rules.CategoryIncomplete || !repairRuleHit(r) || r.Base != t.Base {
		return t, RepairNotRepairable, 0
	}
	existing, err := p.repairOf(ctx, t.Repo, t.Base)
	switch {
	case err != nil:
		return t, RepairFailed, 0
	case existing > 0:
		return t, RepairAlreadyRepaired, existing
	}
	if withRate {
		n, err := p.repairsLastHour()
		switch {
		case err != nil:
			return t, RepairFailed, 0
		case n >= repairPerHour:
			return t, RepairRateLimited, 0
		}
	}
	return t, "", 0
}

// repairRuleHit: the report has a base_not_green or base_unreliable
// violation (R-D1: exactly the two rules repair mode relaxes; a head
// setup_or_collection_error alone is not a red base).
func repairRuleHit(r report.Report) bool {
	for _, v := range r.Violations {
		if rules.RelaxedInRepair(v.Rule) {
			return true
		}
	}
	return false
}

// repairOf returns the repair task of (repo, base), or 0. Every
// <task>.repair.json in the report dir is read; a link whose base matches
// counts when its parent is a task of repo. An unreadable link or parent is
// an error (fail closed: never treated as "no repair yet").
func (p *Provider) repairOf(ctx context.Context, repo, base string) (int64, error) {
	ents, err := os.ReadDir(p.cfg.ReportDir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var match int64
	for _, e := range ents {
		name := e.Name()
		num, ok := strings.CutSuffix(name, RepairFileSuffix)
		if !ok {
			continue
		}
		id, err := strconv.ParseInt(num, 10, 64)
		if err != nil || id < 1 || strconv.FormatInt(id, 10) != num {
			return 0, errRepairLink
		}
		l, found, err := readRepairLink(filepath.Join(p.cfg.ReportDir, name), id)
		if err != nil || !found {
			return 0, errRepairLink
		}
		if l.Base != base || match > 0 {
			continue // every link is still read: one unreadable link fails the whole check
		}
		parent, err := p.st.GetTask(context.WithoutCancel(ctx), l.Parent)
		if err != nil {
			return 0, err
		}
		if parent.Repo == repo {
			match = id
		}
	}
	return match, nil
}

// repairsLastHour counts the started repairs of the last hour in the ledger
// (an unreadable time counts: fail closed).
func (p *Provider) repairsLastHour() (int, error) {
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
		if e.Type != "repair" || e.Payload["code"] != RepairStarted {
			continue
		}
		ts, err := time.Parse(time.RFC3339Nano, e.TS)
		if err != nil || ts.After(since) {
			n++
		}
	}
	return n, nil
}

// ---------- start ----------

// StartRepair creates the repair task of parent (its number) for a signed
// instruction, after the API has checked the signature with the broker. The
// whole check-and-create runs under one lock, so two signed requests for the
// same base make one task. It returns the new task's number and "started",
// or 0 and a fixed code.
func (p *Provider) StartRepair(ctx context.Context, parentID int64, instruction string) (int64, string) {
	p.repairMu.Lock()
	defer p.repairMu.Unlock()
	wctx := store.WithActor(context.WithoutCancel(ctx), repairActor)
	id, code := p.startRepairLocked(wctx, parentID, instruction)
	if code != RepairStarted {
		log.Printf("orchd: repair of task %d: %s", parentID, code)
	} else {
		log.Printf("orchd: repair of task %d: %s, task %d", parentID, code, id)
	}
	return id, code
}

func (p *Provider) startRepairLocked(ctx context.Context, parentID int64, instruction string) (int64, string) {
	if !ValidRepairInstruction(instruction) {
		return 0, RepairInvalid
	}
	parent, code, _ := p.RepairEligibility(ctx, parentID, true)
	if code != "" {
		if code != RepairPolicyOff && code != RepairNotFound {
			_ = p.recordRepair(parentID, code, 0)
		}
		return 0, code
	}
	f := p.submitFns()
	if f.submit == nil || f.cancel == nil {
		_ = p.recordRepair(parentID, RepairFailed, 0)
		return 0, RepairFailed
	}
	goal := repairGoalPrefix + instruction
	id, scode := callSubmit(ctx, f.submit, store.Task{Repo: parent.Repo, Base: parent.Base, Prompt: goal, Class: parent.Class, Agent: parent.Agent})
	switch {
	case scode == RepairQueueFull || scode == RepairInvalid:
		_ = p.recordRepair(parentID, scode, 0)
		return 0, scode
	case scode != "" || id < 1:
		_ = p.recordRepair(parentID, RepairFailed, 0)
		return 0, RepairFailed
	}
	// The task the shared submit stored must be exactly the repair: the same
	// repository and base and the signed instruction.
	got, err := p.st.GetTask(ctx, id)
	if err == nil && (got.Repo != parent.Repo || got.Base != parent.Base || got.Prompt != goal) {
		err = errRepairLink
	}
	if err == nil {
		err = p.saveRepair(id, RepairLink{Parent: parent.ID, Base: parent.Base, PromptSHA256: PromptSHA256(instruction)})
		if err == nil {
			if err = p.recordRepair(parentID, RepairStarted, id); err != nil {
				_ = os.Remove(RepairPath(p.cfg.ReportDir, id)) // the link this call wrote
			}
		}
	}
	if err != nil {
		if cerr := f.cancel(ctx, id); cerr != nil {
			log.Printf("orchd: repair of task %d: new task %d not cancelled", parentID, id)
		}
		_ = p.recordRepair(parentID, RepairFailed, id)
		return 0, RepairFailed
	}
	return id, RepairStarted
}

// recordRepair appends the repair ledger event: the failed task, the code
// and (when made) the new task. Never the instruction, its hash or the actor.
func (p *Provider) recordRepair(parent int64, code string, newTask int64) error {
	payload := map[string]any{"task": int(parent), "code": code}
	if newTask > 0 {
		payload["new_task"] = int(newTask)
	}
	home, err := gate.Home(p.cfg.GateHome)
	if err == nil {
		err = ledger.Append(policy.OrchLedgerPath(home), "repair", policy.OrchRepo, payload, time.Now().UTC())
	}
	if err != nil {
		log.Printf("orchd: ledger: repair of task %d not recorded", parent)
	}
	return err
}
