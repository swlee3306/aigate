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
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"aigate/internal/gate"
	"aigate/internal/ledger"
	"aigate/internal/orch/machine"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/publish"
	"aigate/internal/orch/refine"
	"aigate/internal/orch/store"
	"aigate/internal/report"
	"aigate/internal/reviewprompt"
	"aigate/internal/rules"
)

// Base failure diagnosis (docs/43, auto recovery stage 1). When a task ends
// failed with verdict verification_incomplete because its base is not green
// (one of reviewprompt.DiagnoseRules), and the allowlist names ai_review (the
// same external-model permission as the AI review), one best-effort
// goroutine gathers read-only facts (the report's violations and base check
// counts, recent base history, the last merge's change statistics, the base's
// top-level file names) and asks the broker (diagnose_base) for a diagnosis.
// It is stored as <ReportDir>/<task>.diagnosis.json (0600, atomic, one per
// task, never overwritten) without the model's analysis. Nothing about the
// task, its PR or its retries changes. The request text and the actor are
// never sent. The outcome is one ledger record (ai_diagnosis: task, code) and
// one log line with fixed words only; no error, path, git output, fact or
// diagnosis text is ever logged.

const (
	// diagnoseHookTimeout bounds one diagnosis (git, the broker's 73 s).
	diagnoseHookTimeout = 90 * time.Second
	maxDiagnoseGitBytes = 64 << 10
	diagnoseLogCount    = "12"

	// The ledger codes (D-D7).
	DiagnosisPosted  = "posted"
	DiagnosisSecret  = "secret"
	DiagnosisFailed  = "failed"
	DiagnosisSkipped = "skipped"
)

// DiagnosisFileSuffix names the stored diagnosis next to the task's report.
const DiagnosisFileSuffix = ".diagnosis.json"

// Diagnosis is a validated diagnosis as the broker returned it (sanitized
// there; checked again here).
type Diagnosis struct {
	Cause      string `json:"cause"`
	Evidence   string `json:"evidence"`
	Proposal   string `json:"proposal"`
	Confidence string `json:"confidence"`
}

// StoredDiagnosis is the file's content (D-D5): the diagnosis and the UTC
// time it was made. The model's analysis is never part of it.
type StoredDiagnosis struct {
	Cause      string `json:"cause"`
	Evidence   string `json:"evidence"`
	Proposal   string `json:"proposal"`
	Confidence string `json:"confidence"`
	CreatedAt  string `json:"created_at"`
}

// BaseDiagnoser gathers the facts of a failed task and asks for a diagnosis.
// code is "posted" with a diagnosis, else a fixed lowercase code
// ("looks_like_secret" when the facts look like a credential).
type BaseDiagnoser interface {
	DiagnoseBase(ctx context.Context, t store.Task, r report.Report) (Diagnosis, string)
}

// DiagnosisPath is where the diagnosis of task id lives in reportDir.
func DiagnosisPath(reportDir string, id int64) string {
	return filepath.Join(reportDir, taskID(store.Task{ID: id})+DiagnosisFileSuffix)
}

// ValidDiagnosis checks the shape both orchd sides accept: valid UTF-8, a
// non-blank cause and proposal within their limits, an evidence within its
// limit and a known confidence; an empty evidence always has low confidence.
func ValidDiagnosis(d Diagnosis) bool {
	for _, s := range []string{d.Cause, d.Evidence, d.Proposal} {
		if !utf8.ValidString(s) || strings.ContainsAny(s, "\x00\n\r") {
			return false
		}
	}
	if strings.TrimSpace(d.Cause) == "" || utf8.RuneCountInString(d.Cause) > reviewprompt.DiagnoseMaxCause ||
		strings.TrimSpace(d.Proposal) == "" || utf8.RuneCountInString(d.Proposal) > reviewprompt.DiagnoseMaxProposal ||
		utf8.RuneCountInString(d.Evidence) > reviewprompt.MaxEvidenceRunes {
		return false
	}
	switch d.Confidence {
	case "low":
	case "medium", "high":
		if d.Evidence == "" {
			return false
		}
	default:
		return false
	}
	return true
}

// diagnoseAllowed: ai_review passes the floor and the allowlist (the
// policy's when set, else MRAllow). draft_pr is not needed: nothing is posted.
func (p *Provider) diagnoseAllowed() bool {
	allow := p.cfg.MRAllow
	if p.cfg.Policy != nil {
		allow = p.cfg.Policy.Current().AllowList()
	}
	return allow.Permit(publish.KindAIReview) == nil
}

// baseRuleHit: the report has a violation of one of the base rules.
func baseRuleHit(r report.Report) bool {
	for _, v := range r.Violations {
		for _, rule := range reviewprompt.DiagnoseRules {
			if v.Rule == rule {
				return true
			}
		}
	}
	return false
}

// diagnoseHook runs after verifying -> failed committed. Every condition is
// checked here (cheap, synchronous); the work runs in its own goroutine.
func (p *Provider) diagnoseHook(ctx context.Context, t store.Task) {
	defer func() {
		if recover() != nil {
			log.Printf("orchd: ai diagnosis hook for task %d panicked", t.ID)
		}
	}()
	if p.cfg.Diagnose == nil || !p.diagnoseAllowed() {
		return
	}
	wctx := context.WithoutCancel(ctx)
	cur, err := p.st.GetTask(wctx, t.ID)
	if err != nil || cur.State != machine.StateFailed || cur.Verdict != string(rules.CategoryIncomplete) {
		return
	}
	r, ok := (&BrokerMR{ReportDir: p.cfg.ReportDir}).readTaskReport(cur)
	if !ok || r.Category != rules.CategoryIncomplete || !baseRuleHit(r) {
		return
	}
	if _, err := os.Lstat(DiagnosisPath(p.cfg.ReportDir, cur.ID)); err == nil {
		p.finishDiagnosis(wctx, cur.ID, DiagnosisSkipped, "exists")
		return
	}
	limit := p.diagnoseTimeout
	if limit <= 0 {
		limit = diagnoseHookTimeout
	}
	p.diagnoses.Add(1)
	go func() {
		defer p.diagnoses.Done()
		status, why := DiagnosisFailed, mrCodeInternal
		defer func() {
			if recover() != nil {
				status, why = DiagnosisFailed, mrCodeInternal
			}
			p.finishDiagnosis(wctx, cur.ID, status, why)
		}()
		cctx, cancel := context.WithTimeout(wctx, limit)
		defer cancel()
		d, code := p.cfg.Diagnose.DiagnoseBase(cctx, cur, r)
		if !mrCodeRe.MatchString(code) {
			code = mrCodeInternal
		}
		switch {
		case code == reviewPosted && ValidDiagnosis(d):
			status, why = p.saveDiagnosis(cur.ID, d)
		case code == reviewPosted:
			why = mrCodeUpstream
		case code == mrCodeSecret:
			status, why = DiagnosisSecret, code
		case errors.Is(cctx.Err(), context.DeadlineExceeded):
			why = mrCodeTimeout
		default:
			why = code
		}
	}()
}

// waitDiagnoses waits for the diagnosis goroutines (tests).
func (p *Provider) waitDiagnoses() { p.diagnoses.Wait() }

// finishDiagnosis writes the log line (fixed words and a fixed code) and the
// ai_diagnosis ledger event (best effort).
func (p *Provider) finishDiagnosis(ctx context.Context, id int64, status, why string) {
	log.Printf("orchd: ai diagnosis %s task %d (%s)", status, id, why)
	home, err := gate.Home(p.cfg.GateHome)
	if err != nil {
		log.Printf("orchd: ledger: ai diagnosis of task %d not recorded", id)
		return
	}
	err = ledger.Append(policy.OrchLedgerPath(home), "ai_diagnosis", policy.OrchRepo, map[string]any{
		"task": int(id), "code": status,
	}, time.Now().UTC())
	if err != nil {
		log.Printf("orchd: ledger: ai diagnosis of task %d not recorded", id)
	}
}

// saveDiagnosis writes the file atomically and only when there is none yet:
// a 0600 temporary file in the report dir, then a hard link to the final name
// (which fails when the name exists, so a diagnosis is never replaced).
func (p *Provider) saveDiagnosis(id int64, d Diagnosis) (string, string) {
	body, err := json.Marshal(StoredDiagnosis{Cause: d.Cause, Evidence: d.Evidence, Proposal: d.Proposal,
		Confidence: d.Confidence, CreatedAt: time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		return DiagnosisFailed, mrCodeInternal
	}
	if err := os.MkdirAll(p.cfg.ReportDir, 0o700); err != nil {
		return DiagnosisFailed, "write_error"
	}
	f, err := os.CreateTemp(p.cfg.ReportDir, ".tmp-diag-*")
	if err != nil {
		return DiagnosisFailed, "write_error"
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return DiagnosisFailed, "write_error"
	}
	if _, err := f.Write(body); err != nil {
		f.Close()
		return DiagnosisFailed, "write_error"
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return DiagnosisFailed, "write_error"
	}
	if err := f.Close(); err != nil {
		return DiagnosisFailed, "write_error"
	}
	if err := os.Link(tmp, DiagnosisPath(p.cfg.ReportDir, id)); err != nil {
		if errors.Is(err, os.ErrExist) {
			return DiagnosisSkipped, "exists"
		}
		return DiagnosisFailed, "write_error"
	}
	return DiagnosisPosted, reviewPosted
}

// ---------- the facts (BrokerMR) ----------

// outputTailMark separates a violation's sentence from its output tail
// (gate.withCause).
const outputTailMark = " | 출력 끝: "

var diagnoseRuleRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// DiagnoseBase gathers the facts of t's failed verification (report r) and
// calls diagnose_base. Only the facts and the repository path go to the
// broker: never the request text or the actor.
func (b *BrokerMR) DiagnoseBase(ctx context.Context, t store.Task, r report.Report) (Diagnosis, string) {
	if t.ID < 1 || t.ID > 999999999 || !filepath.IsAbs(t.Repo) {
		return Diagnosis{}, mrCodeBadRequest
	}
	facts := b.diagnoseFacts(ctx, t.Repo, r)
	if len(facts.Violations) == 0 {
		return Diagnosis{}, mrCodeBadRequest
	}
	if facts.looksLikeSecret() {
		return Diagnosis{}, mrCodeSecret
	}
	args := map[string]any{"repo": t.Repo, "task": t.ID, "facts": facts}
	raw, oerr := b.Client.Do(ctx, "diagnose_base", args)
	if oerr != nil {
		if oerr.TimedOut {
			return Diagnosis{}, mrCodeTimeout
		}
		return Diagnosis{}, oerr.Code
	}
	var res struct {
		Diagnosis *struct {
			Cause      *string `json:"cause"`
			Evidence   *string `json:"evidence"`
			Proposal   *string `json:"proposal"`
			Confidence *string `json:"confidence"`
		} `json:"diagnosis"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&res); err != nil || res.Diagnosis == nil {
		return Diagnosis{}, mrCodeUpstream
	}
	x := res.Diagnosis
	if x.Cause == nil || x.Evidence == nil || x.Proposal == nil || x.Confidence == nil {
		return Diagnosis{}, mrCodeUpstream
	}
	d := Diagnosis{Cause: *x.Cause, Evidence: *x.Evidence, Proposal: *x.Proposal, Confidence: *x.Confidence}
	if !ValidDiagnosis(d) {
		return Diagnosis{}, mrCodeUpstream
	}
	return d, reviewPosted
}

// diagnoseFactsArg is the "facts" argument of diagnose_base (D-D3).
type diagnoseFactsArg struct {
	Violations []diagnoseViolationArg `json:"violations"`
	Checks     []diagnoseCheckArg     `json:"checks"`
	Log        []string               `json:"log"`
	Stat       []string               `json:"stat"`
	Files      []string               `json:"files"`
}

type diagnoseViolationArg struct {
	Rule string `json:"rule"`
	Tail string `json:"tail"`
}

type diagnoseCheckArg struct {
	ID      string `json:"id"`
	Passed  int    `json:"passed"`
	Failed  int    `json:"failed"`
	Errored int    `json:"errored"`
	Skipped int    `json:"skipped"`
}

// looksLikeSecret scans every string of the facts and all of them together.
func (f diagnoseFactsArg) looksLikeSecret() bool {
	var all []string
	for _, v := range f.Violations {
		all = append(all, v.Rule, v.Tail)
	}
	for _, c := range f.Checks {
		all = append(all, c.ID)
	}
	all = append(all, f.Log...)
	all = append(all, f.Stat...)
	all = append(all, f.Files...)
	for _, s := range all {
		if refine.LooksLikeSecret(s) {
			return true
		}
	}
	return refine.LooksLikeSecret(strings.Join(all, "\n"))
}

// diagnoseFacts builds the facts. The report gives the violations and the
// base side check counts; git (read-only, hardened, each call 10 s) gives the
// history, the last merge's statistics and the file names. A git call that
// fails only drops its part.
func (b *BrokerMR) diagnoseFacts(ctx context.Context, repo string, r report.Report) diagnoseFactsArg {
	f := diagnoseFactsArg{Violations: diagnoseViolations(r.Violations), Checks: []diagnoseCheckArg{}, Log: []string{}, Stat: []string{}, Files: []string{}}
	for _, c := range r.Checks {
		n := c.Base.Counts // the three rules are about the base
		if len(f.Checks) >= reviewprompt.DiagnoseMaxChecks || !factCheckIDRE.MatchString(c.ID) || refine.LooksLikeSecret(c.ID) ||
			!factNumberOK(int64(n.Passed)) || !factNumberOK(int64(n.Failed)) || !factNumberOK(int64(n.Error)) || !factNumberOK(int64(n.Skipped)) {
			continue
		}
		f.Checks = append(f.Checks, diagnoseCheckArg{ID: c.ID, Passed: n.Passed, Failed: n.Failed, Errored: n.Error, Skipped: n.Skipped})
	}
	base := r.Base
	if !factSHARE.MatchString(base) {
		return f
	}
	budget := reviewprompt.DiagnoseMaxHistoryBytes
	if out, ok := b.gitRead(ctx, repo, "log", "--no-color", "--no-show-signature", "--format=%h %s", "-n", diagnoseLogCount, base, "--"); ok {
		f.Log = diagnoseLines(out, &budget)
	}
	if out, ok := b.gitRead(ctx, repo, "rev-list", "--merges", "-n", "1", base, "--"); ok {
		if m := strings.TrimSpace(string(out)); factSHARE.MatchString(m) {
			if out, ok := b.gitRead(ctx, repo, "show", "--no-color", "--no-show-signature", "--no-ext-diff", "--no-textconv", "--no-renames",
				"--stat", "--format=%h %s", "-m", "--first-parent", m, "--"); ok {
				f.Stat = diagnoseLines(out, &budget)
			}
		}
	}
	if out, ok := b.gitRead(ctx, repo, "ls-tree", "--name-only", "-z", base); ok {
		for _, name := range strings.Split(string(out), "\x00") {
			if len(f.Files) >= reviewprompt.DiagnoseMaxFiles {
				break
			}
			if name != "" && factPathOK(name) {
				f.Files = append(f.Files, name)
			}
		}
	}
	return f
}

// diagnoseViolations: the base rules first, then the others (report order
// within each), at most 12; each tail is the end of the output tail (the text
// after the tail mark, else the whole detail), at most 1.5 KiB and 4 KiB in
// all (a tail that does not fit any more is sent empty).
func diagnoseViolations(vs []rules.Violation) []diagnoseViolationArg {
	sorted := append([]rules.Violation(nil), vs...)
	isBase := func(v rules.Violation) bool {
		for _, r := range reviewprompt.DiagnoseRules {
			if v.Rule == r {
				return true
			}
		}
		return false
	}
	sort.SliceStable(sorted, func(i, j int) bool { return isBase(sorted[i]) && !isBase(sorted[j]) })
	out := []diagnoseViolationArg{}
	used := 0
	for _, v := range sorted {
		if len(out) >= reviewprompt.DiagnoseMaxViolations {
			break
		}
		if !diagnoseRuleRE.MatchString(v.Rule) {
			continue
		}
		tail := v.Detail
		if _, after, ok := strings.Cut(tail, outputTailMark); ok {
			tail = after
		}
		tail = keepEnd(cleanFactText(tail), reviewprompt.DiagnoseMaxTailBytes)
		if used+len(tail) > reviewprompt.DiagnoseMaxTailsBytes {
			tail = ""
		}
		used += len(tail)
		out = append(out, diagnoseViolationArg{Rule: v.Rule, Tail: tail})
	}
	return out
}

// cleanFactText: valid UTF-8, no NUL, control or format characters (a line
// break or tab becomes a space), surrounding space trimmed.
func cleanFactText(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == 0x2028 || r == 0x2029:
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

// keepEnd keeps at most max bytes from the end of s, on a rune boundary.
func keepEnd(s string, max int) string {
	if len(s) <= max {
		return s
	}
	s = s[len(s)-max:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

// keepStart keeps at most max bytes from the start of s, on a rune boundary.
func keepStart(s string, max int) string {
	if len(s) <= max {
		return s
	}
	s = s[:max]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// diagnoseLines: the non-blank lines of git output, cleaned, each at most
// DiagnoseMaxLine bytes, while they fit the shared budget.
func diagnoseLines(out []byte, budget *int) []string {
	lines := []string{}
	for _, l := range strings.Split(string(out), "\n") {
		l = keepStart(cleanFactText(l), reviewprompt.DiagnoseMaxLine)
		if l == "" {
			continue
		}
		if len(l) > *budget {
			break
		}
		*budget -= len(l)
		lines = append(lines, l)
	}
	return lines
}

// gitRead runs one read-only git command in repo with the hardened setup of
// numstat (fresh empty HOME, no system or global config, no hooks, no
// fsmonitor, no signature check, no optional locks, no discovery above repo,
// a time limit) and a 64 KiB output cap.
func (b *BrokerMR) gitRead(ctx context.Context, repo string, args ...string) ([]byte, bool) {
	if b.Git == "" || !filepath.IsAbs(b.Git) || !filepath.IsAbs(repo) {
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
	full := append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "log.showSignature=false",
		"-c", "core.quotePath=true", "-C", repo}, args...)
	cmd := exec.CommandContext(cctx, b.Git, full...)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0", "GIT_CEILING_DIRECTORIES=" + filepath.Dir(repo), "GIT_PAGER=cat",
	}
	out := &capWriter{max: maxDiagnoseGitBytes}
	cmd.Stdout, cmd.Stderr, cmd.Stdin = out, io.Discard, nil
	cmd.WaitDelay = factsWaitDelaySec * time.Second
	if err := cmd.Run(); err != nil || cctx.Err() != nil {
		return nil, false
	}
	return out.buf.Bytes(), true
}
