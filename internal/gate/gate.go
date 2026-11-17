// Package gate orchestrates a verification run: it resolves base and head,
// runs each configured check on both commits in isolated worktrees, applies
// the pure rules, and records the report and ledger event.
package gate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"aigate/internal/approval"
	"aigate/internal/config"
	"aigate/internal/gitx"
	"aigate/internal/ledger"
	"aigate/internal/pathfold"
	"aigate/internal/report"
	"aigate/internal/rules"
	"aigate/internal/textsafe"
)

// ToolVersion is recorded in every report.
const ToolVersion = "0.1.0"

// Options configures Run.
type Options struct {
	Repo, Base, Head, TaskClass, ApproveHash, HomeDir string
	// Initial requests initial mode explicitly (no base; head-only green
	// check, config read from head). Base must then be empty.
	Initial bool
	// RepairBase runs a compare in repair mode (docs/47 R-D5, R-D6; see
	// rules/repair.go): base_not_green and base_unreliable are relaxed and
	// the change must stay within the repair caps. Only orchd sets it, from
	// a signed <task>.repair.json; .aigate.yml and the aigate CLI cannot.
	RepairBase bool
	// Executor runs the checks; nil means a LocalExecutor. Run prepares it
	// but does not close it: the caller owns an Executor it passes in.
	Executor Executor
}

func sortedCopy(s []string) []string {
	c := append([]string{}, s...)
	sort.Strings(c)
	return c
}

// Home returns the aigate home directory (override, AIGATE_HOME, user home).
func Home(override string) (string, error) {
	if override != "" {
		return override, nil
	}
	if h := os.Getenv("AIGATE_HOME"); h != "" {
		return h, nil
	}
	return os.UserHomeDir()
}

// RepoID returns the repo id and absolute toplevel path of repo.
func RepoID(repo string) (id, top string, err error) {
	cmd := exec.Command("git", "-C", repo, "rev-parse", "--show-toplevel")
	out, err := cmd.Output()
	if err != nil {
		return "", "", fmt.Errorf("git rev-parse --show-toplevel in %q: %w", repo, err)
	}
	top = strings.TrimSpace(string(out))
	sum := sha256.Sum256([]byte(top))
	return hex.EncodeToString(sum[:])[:12], top, nil
}

// ApprovalsPath is the approvals store file under home.
func ApprovalsPath(home string) string { return filepath.Join(home, ".aigate", "approvals.json") }

// LedgerPath is the ledger file of a repo under home.
func LedgerPath(home, repoID string) string {
	return filepath.Join(home, ".aigate", "ledger", repoID+".jsonl")
}

var baseCandidates = []string{"origin/HEAD", "origin/main", "origin/master", "main", "master"}

// resolveBase returns the base SHA. With base empty it uses the merge-base of
// head with the first candidate ref; when there is none, or it equals head,
// it is an error: initial mode is only ever entered explicitly
// (Options.Initial).
func resolveBase(repo, base, head string) (string, error) {
	if base != "" {
		return gitx.Resolve(repo, base)
	}
	for _, c := range baseCandidates {
		cs, err := gitx.Resolve(repo, c)
		if err != nil {
			continue
		}
		mb, err := gitx.MergeBase(repo, head, cs)
		if err != nil {
			continue
		}
		if mb == head {
			return "", fmt.Errorf("no base given and the merge-base with %s is head %s itself: pass the base the task started from, or request initial mode explicitly", c, short(head))
		}
		return mb, nil
	}
	return "", errors.New("no base given and no base candidate (origin/HEAD, origin/main, origin/master, main, master) found: pass the base the task started from, or request initial mode explicitly")
}

func union(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range [][]string{a, b} {
		for _, s := range l {
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

// BuiltinGuarded are approval_on_add paths that apply whatever the repo
// config says. Each one can change how the runner or its dependencies behave
// without touching any test: a committed node_modules/ can replace the test
// runner itself (npx resolves node_modules/.bin first); .gitattributes can
// change how git presents diffs; .gitmodules, go.work, vendor/, lock files,
// requirements and .npmrc decide which code `setup` installs or the build
// uses; a new pytest.ini/tox.ini/setup.cfg can take over pytest's config;
// sitecustomize/usercustomize run at interpreter start. Like every
// approval_on_add path they are also part of the protected diff, so any
// change to an existing one needs approval too. They are matched
// case-insensitively (git ":(glob,icase)", ASCII only; fix wave 7 (A)), so
// `Node_Modules/`, `Vendor/` or `.NPMRC` cannot slip past them on a
// case-insensitive file system; repo-config globs stay case-sensitive so the
// approval hashes of existing user globs do not change. Unicode folding
// (ſ, K) of an existing spelling is caught by the path collision check; a
// lone folded spelling of a NEW guarded name (pyteſt.ini, go.worK) or a
// case variant of a user approval_on_add glob (Conftest.py) is caught by
// the folded-alias rule (foldAliases, fix wave 8).
var BuiltinGuarded = []string{
	"**/node_modules/**",
	".gitattributes", "**/.gitattributes", ".gitmodules",
	".npmrc", "**/.npmrc",
	"pytest.ini", "**/pytest.ini", "tox.ini", "**/tox.ini", "setup.cfg", "**/setup.cfg",
	"go.work", "**/go.work", "go.work.sum", "**/go.work.sum", "vendor/**", "**/vendor/**",
	"**/sitecustomize.py", "**/usercustomize.py",
	"requirements*.txt", "**/requirements*.txt", "requirements/*.txt", "**/requirements/*.txt",
	"package-lock.json", "**/package-lock.json", "yarn.lock", "**/yarn.lock", "pnpm-lock.yaml", "**/pnpm-lock.yaml",
}

// Protected describes the repo-level protected diff between base and head.
type Protected struct {
	RepoID, Top, Base, Head string
	Diff                    gitx.ProtDiff
	AddedGuarded            []string
	Cfg                     config.Config
	// Collisions are the path groups of the head tree that a case- or
	// normalization-insensitive file system maps onto one entry and that are
	// not pre-existing (identical) in base (fix wave 7 (B)). Non-empty: run
	// skips every check (path_case_collision) and approve refuses.
	Collisions []pathfold.Group
}

// NeedsApproval reports whether the protected diff needs a human approval:
// any change to a protected file that exists at base (any hunk, pure text
// additions included — user decision 2026-11-04, option 1; deletion; type,
// mode or binary change), or a new guarded file. A new file that matches
// only the `protected` list is free (spec item [6]).
func (p Protected) NeedsApproval() bool {
	return len(p.Diff.Changed()) > 0 || len(p.AddedGuarded) > 0
}

// Prepare resolves commits and computes the protected diff exactly as Run does.
// Base must resolve (initial mode has no protected diff).
func Prepare(o Options) (Protected, error) {
	id, top, err := RepoID(o.Repo)
	if err != nil {
		return Protected{}, err
	}
	hr := o.Head
	if hr == "" {
		hr = "HEAD"
	}
	head, err := gitx.Resolve(top, hr)
	if err != nil {
		return Protected{}, err
	}
	base, err := resolveBase(top, o.Base, head)
	if err != nil {
		return Protected{}, err
	}
	if base == head {
		return Protected{}, selfCompare(base)
	}
	cfg, err := loadConfig(top, base)
	if err != nil {
		return Protected{}, err
	}
	p := Protected{RepoID: id, Top: top, Base: base, Head: head, Cfg: cfg}
	if p.Collisions, err = newCollisions(top, base, head); err != nil {
		return Protected{}, err
	}
	// user globs case-sensitive, built-in guards case-insensitive (git ORs
	// the pathspecs, so a user glob equal to a built-in one is harmless)
	builtin := gitx.ICaseGlobs(BuiltinGuarded...)
	guarded := append(gitx.Globs(cfg.ApprovalOnAdd...), builtin...)
	listed, err := gitx.AddedMatching(top, base, head, guarded)
	if err != nil {
		return Protected{}, err
	}
	// Fix wave 8: a new path whose folded name matches a guard glob that
	// git's ASCII-only / case-sensitive matching missed (go.worK with the
	// Kelvin sign, pyteſt.ini, Conftest.py for **/conftest.py) is guarded
	// too; its exact path joins the protected diff as a literal pathspec, so
	// the approval hash covers it. No alias: the pathspecs (and hashes) are
	// exactly what they were before.
	added, err := gitx.AddedPaths(top, base, head)
	if err != nil {
		return Protected{}, err
	}
	aliases := foldAliases(added, listed, BuiltinGuarded, cfg.ApprovalOnAdd)
	specs := append(gitx.Globs(union(cfg.Protected, cfg.ApprovalOnAdd)...), builtin...)
	p.Diff, err = gitx.ProtectedDiff(top, base, head, append(specs, gitx.Literals(aliases...)...))
	if err != nil {
		return Protected{}, err
	}
	p.AddedGuarded = sortedCopy(union(listed, aliases))
	return p, nil
}

// foldAliases returns the added paths (sorted) that are FOLDED ALIASES of a
// guard glob (fix wave 8, R1 and R3): the path's fold key (pathfold.KeyPath:
// Unicode full case folding + NFD per component, what APFS opens) matches
// the folded glob (pathfold.FoldGlob) of a built-in guard or of a user
// approval_on_add glob, while git's own matching did not list the path
// (listed: ":(glob,icase)" for built-ins, case-sensitive for user globs).
// To keep MatchGlob's structural differences from git out of the decision,
// a path also counts only when MatchGlob does NOT match it unfolded
// (ASCII-lowered for built-ins, as git's icase): the alias must come from
// the folding itself. Names that merely fold to ASCII (Straße.txt) are not
// aliases: the rule keys on a guard-glob match, not on non-ASCII bytes.
func foldAliases(added, listed, builtin, user []string) []string {
	type glob struct{ folded, plain string }
	var gs []glob
	for _, g := range builtin {
		gs = append(gs, glob{pathfold.FoldGlob(g), asciiLower(g)})
	}
	for _, g := range user {
		gs = append(gs, glob{pathfold.FoldGlob(g), g})
	}
	known := map[string]bool{}
	for _, l := range listed {
		known[l] = true
	}
	var out []string
	for i, p := range added {
		if known[p] {
			continue
		}
		k := pathfold.KeyPath(p)
		for j, g := range gs {
			plain := p
			if j < len(builtin) {
				plain = asciiLower(p)
			}
			if gitx.MatchGlob(g.folded, k) && !gitx.MatchGlob(g.plain, plain) {
				out = append(out, added[i])
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// asciiLower lowers A-Z only (git's icase), leaving every other byte as is.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// newCollisions returns the case/Unicode-folding collision groups of the
// head tree that are not pre-existing in the base tree (base "": initial
// mode, every group counts). Pre-existing means the same members with the
// same mode and object id on both sides (fix wave 8 (R2)): a content change
// inside an old group makes it new. Only the trees are read; nothing is
// checked out.
func newCollisions(top, base, head string) ([]pathfold.Group, error) {
	hp, hs, err := gitx.TreeSigs(top, head)
	if err != nil {
		return nil, err
	}
	hg := pathfold.Collisions(hp)
	if len(hg) == 0 || base == "" {
		return pathfold.New(hg, nil, hs, nil), nil
	}
	bp, bs, err := gitx.TreeSigs(top, base)
	if err != nil {
		return nil, err
	}
	return pathfold.New(hg, pathfold.Collisions(bp), hs, bs), nil
}

// maxCollisionGroups is how many collision groups a message lists.
const maxCollisionGroups = 5

// CollisionList renders up to maxCollisionGroups groups as
// "{a, b}; {c, d}" (every member escaped: a path may hold control bytes)
// plus " 외 N건" for the rest. In a group with a non-ASCII member every
// member is followed by its non-ASCII code points ("문서 [U+BB38 U+C11C]",
// an ASCII-only member "[ASCII]"), so NFC and NFD spellings that look the
// same can be told apart (fix wave 8 (R4)); the suffix is ASCII.
func CollisionList(gs []pathfold.Group) string {
	var parts []string
	for i, g := range gs {
		if i == maxCollisionGroups {
			break
		}
		ms := make([]string, len(g.Members))
		nonASCII := false
		for _, m := range g.Members {
			nonASCII = nonASCII || !isASCII(m)
		}
		for j, m := range g.Members {
			ms[j] = textsafe.Escape(m)
			if nonASCII {
				ms[j] += " " + codePoints(m)
			}
		}
		parts = append(parts, "{"+strings.Join(ms, ", ")+"}")
	}
	s := strings.Join(parts, "; ")
	if n := len(gs) - maxCollisionGroups; n > 0 {
		s += fmt.Sprintf(" 외 %d건", n)
	}
	return s
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// codePoints lists the non-ASCII runes of s as "[U+XXXX ...]" (an invalid
// UTF-8 byte as \xNN), or "[ASCII]" when there is none.
func codePoints(s string) string {
	var cps []string
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n <= 1:
			cps = append(cps, fmt.Sprintf("\\x%02x", s[i]))
		case r >= 0x80:
			cps = append(cps, fmt.Sprintf("U+%04X", r))
		}
		i += max(n, 1)
	}
	if len(cps) == 0 {
		return "[ASCII]"
	}
	return "[" + strings.Join(cps, " ") + "]"
}

// collisionViolation is the one path_case_collision violation of a run.
func collisionViolation(gs []pathfold.Group) rules.Violation {
	return rules.Violation{Rule: "path_case_collision", Category: rules.CategoryIncomplete,
		Detail: fmt.Sprintf("head 트리에 대소문자·유니코드 정규화를 구분하지 않는 파일 시스템(macOS APFS, Windows NTFS)에서 같은 경로가 되는 이름이 있습니다(충돌 %d건, base에 똑같이 있던 충돌은 제외): %s. "+
			"그런 파일 시스템에서는 이 경로들이 서로 덮어쓰거나 가려 checkout 결과가 커밋된 트리와 같지 않으므로 검사를 실행하지 않았습니다. 커밋에서 충돌하는 이름을 고치세요.",
			len(gs), CollisionList(gs))}
}

func selfCompare(sha string) error {
	return fmt.Errorf("base and head are the same commit %s: comparing a commit with itself proves nothing (pass the base the task started from, or use initial mode explicitly)", short(sha))
}

// ConfigHashAt returns the hash of the .aigate.yml committed at sha (what a
// report made against base sha records as config_hash).
func ConfigHashAt(repo, sha string) (string, error) {
	cfg, err := loadConfig(repo, sha)
	if err != nil {
		return "", err
	}
	return cfg.Hash(), nil
}

func loadConfig(top, sha string) (config.Config, error) {
	data, err := gitx.Show(top, sha, ".aigate.yml")
	if err != nil {
		return config.Config{}, fmt.Errorf("read .aigate.yml at %s: %w", short(sha), err)
	}
	cfg, err := config.Parse(data)
	if err != nil {
		return config.Config{}, fmt.Errorf(".aigate.yml at %s: %w", short(sha), err)
	}
	return cfg, nil
}

func isRepoLevel(rule string) bool { return rule == "dirty_tree" || rule == "protected_modified" }

// Run executes the gate. A non-nil error is a GATE ERROR (never a verdict).
func Run(ctx context.Context, o Options) (report.Report, error) {
	started := time.Now().UTC()
	home, err := Home(o.HomeDir)
	if err != nil {
		return report.Report{}, err
	}
	repoID, top, err := RepoID(o.Repo)
	if err != nil {
		return report.Report{}, err
	}
	hr := o.Head
	if hr == "" {
		hr = "HEAD"
	}
	head, err := gitx.Resolve(top, hr)
	if err != nil {
		return report.Report{}, err
	}
	var base string
	switch {
	case o.Initial && o.Base != "":
		return report.Report{}, errors.New("initial mode takes no base")
	case o.Initial && o.RepairBase:
		return report.Report{}, errors.New("repair mode needs a base")
	case o.Initial:
	default:
		if base, err = resolveBase(top, o.Base, head); err != nil {
			return report.Report{}, err
		}
		if base == head {
			return report.Report{}, selfCompare(base)
		}
	}
	dirty, err := gitx.Dirty(top)
	if err != nil {
		return report.Report{}, err
	}

	r := report.Report{SchemaVersion: 1, Repo: top, Head: head, ToolVersion: ToolVersion,
		StartedAt: started.Format(time.RFC3339), Checks: []report.CheckResult{},
		Violations: []rules.Violation{}, Waived: []string{}, Approvals: []report.ApprovalState{}}
	counts := map[string]any{}
	ex := o.Executor
	if ex == nil {
		ex = &LocalExecutor{}
		defer ex.Close()
	}

	switch {
	case o.Initial:
		r.Initial = true
		err = runInitial(ctx, ex, top, head, dirty != "", &r, counts)
	default:
		r.Base = base
		var anc bool
		anc, err = gitx.IsAncestor(top, base, head)
		if err != nil {
			break
		}
		if !anc {
			r.Violations = append(r.Violations, rules.Violation{Rule: "base_not_ancestor", Category: rules.CategoryIncomplete,
				Detail: fmt.Sprintf("base %s 는 head %s 의 조상이 아닙니다", short(base), short(head))})
			break
		}
		err = runCompare(ctx, ex, o, home, repoID, top, base, head, dirty != "", &r, counts)
	}
	if err != nil {
		return report.Report{}, err
	}

	r.Category = rules.Verdict(r.Violations)
	r.ExitCode = r.Category.ExitCode()
	r.FinishedAt = time.Now().UTC().Format(time.RFC3339)

	tc := o.TaskClass
	if tc == "" {
		tc = "unclassified"
	}
	// Save first, then bind the saved bytes in the ledger. A report saved
	// without its ledger event (ledger failure = gate error) fails `check`.
	path, err := report.Save(top, r)
	if err != nil {
		return report.Report{}, fmt.Errorf("save report: %w", err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		return report.Report{}, fmt.Errorf("read saved report: %w", err)
	}
	sum := sha256.Sum256(saved)
	payload := map[string]any{
		"report": short(head), "category": string(r.Category), "base": r.Base, "head": head,
		"task_class": tc, "initial": r.Initial, "checks": counts,
		"config_hash": r.ConfigHash, "report_sha256": hex.EncodeToString(sum[:]),
		"rules": ruleNames(r.Violations),
	}
	if o.RepairBase {
		payload["repair_base"] = true // docs/47: the run's base rules were relaxed
	}
	if err := ledger.Append(LedgerPath(home, repoID), "run_result", repoID, payload, time.Now().UTC()); err != nil {
		return report.Report{}, fmt.Errorf("ledger (report %s was saved but is not bound; `aigate check` will reject it): %w", path, err)
	}
	return r, nil
}

// ruleNames returns the sorted unique rule names of vs (never nil: an ok
// run records an empty list). Details and paths are left out on purpose.
func ruleNames(vs []rules.Violation) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, v := range vs {
		if !seen[v.Rule] {
			seen[v.Rule] = true
			out = append(out, v.Rule)
		}
	}
	sort.Strings(out)
	return out
}

func runInitial(ctx context.Context, ex Executor, top, head string, dirty bool, r *report.Report, counts map[string]any) error {
	cfg, err := loadConfig(top, head)
	if err != nil {
		return err
	}
	r.ConfigHash = cfg.Hash()
	gs, err := newCollisions(top, "", head)
	if err != nil {
		return err
	}
	if len(gs) > 0 {
		r.Violations = append(r.Violations, collisionViolation(gs))
		return nil
	}
	if dirty {
		r.Violations = append(r.Violations, rules.Violation{Rule: "dirty_tree", Category: rules.CategoryIncomplete,
			Detail: "커밋되지 않은 변경이 있습니다"})
	}
	if !hasRequired(cfg) {
		r.Violations = append(r.Violations, noRequired())
	}
	if err := ex.Prepare(ctx, top, []string{head}); err != nil {
		return fmt.Errorf("prepare executor: %w", err)
	}
	for _, c := range cfg.Checks {
		hi, hs, err := runSide(ctx, ex, head, c)
		if err != nil {
			return err
		}
		r.Checks = append(r.Checks, report.CheckResult{ID: c.ID, Head: hs})
		counts[c.ID] = map[string]any{"head_passed": hs.Counts.Passed, "head_failed": hs.Counts.Failed}
		for _, v := range initialViolations(c.ID, c.Required, hi) {
			r.Violations = append(r.Violations, withCause(v, rules.RunInfo{}, hi))
		}
	}
	return nil
}

func runCompare(ctx context.Context, ex Executor, o Options, home, repoID, top, base, head string, dirty bool, r *report.Report, counts map[string]any) error {
	p, err := Prepare(Options{Repo: top, Base: base, Head: head})
	if err != nil {
		return err
	}
	cfg := p.Cfg
	r.ConfigHash = cfg.Hash()
	// Before any checkout: a colliding head would not be checked out as
	// committed, so no check result could be trusted (like base_not_ancestor).
	if len(p.Collisions) > 0 {
		r.Violations = append(r.Violations, collisionViolation(p.Collisions))
		return nil
	}

	hasProt := p.NeedsApproval()
	valid := false
	if hasProt {
		valid = approval.Store{Path: ApprovalsPath(home)}.Valid(repoID, base, p.Diff.Hash)
		r.Approvals = append(r.Approvals, report.ApprovalState{Hash: p.Diff.Hash, Valid: valid})
	}

	seen := map[string]bool{}
	add := func(v rules.Violation) {
		k := v.Rule + "\x00" + v.Detail
		if !seen[k] {
			seen[k] = true
			r.Violations = append(r.Violations, v)
		}
	}
	// Repo-level rules run once, independent of the number of checks.
	repoVs, _ := rules.Evaluate(rules.Input{Dirty: dirty, ProtectedChanged: p.Diff.Changed(),
		AddedGuardedFiles: p.AddedGuarded, ApprovalHashValid: valid})
	for _, v := range repoVs {
		if !isRepoLevel(v.Rule) {
			continue
		}
		if v.Rule == "protected_modified" {
			v.Detail += symlinkNote(p.Diff.HeadSymlinks(), v.IDs) + protectedHint(p.Diff.Hash, o.ApproveHash)
		}
		add(v)
	}
	if !hasRequired(cfg) {
		add(noRequired())
	}
	if o.RepairBase {
		// docs/47 R-D6: the repair's scope, base..head as committed.
		ds, err := gitx.DiffSize(top, base, head)
		if err != nil {
			return fmt.Errorf("repair scope: %w", err)
		}
		if v, over := rules.RepairScope(ds.Files, ds.Lines, ds.Binary); over {
			add(v)
		}
	}
	// All base runs first, then all head runs: head code must not run before
	// any base run, or it could poison shared state ($TMPDIR, caches) and turn
	// base results into waived failures.
	if err := ex.Prepare(ctx, top, []string{base, head}); err != nil {
		return fmt.Errorf("prepare executor: %w", err)
	}
	baseRuns := make([]rules.RunInfo, len(cfg.Checks))
	baseSums := make([]report.RunSummary, len(cfg.Checks))
	for i, c := range cfg.Checks {
		if baseRuns[i], baseSums[i], err = runSide(ctx, ex, base, c); err != nil {
			return err
		}
	}
	for i, c := range cfg.Checks {
		bi, bs := baseRuns[i], baseSums[i]
		hi, hsum, err := runSide(ctx, ex, head, c)
		if err != nil {
			return err
		}
		r.Checks = append(r.Checks, report.CheckResult{ID: c.ID, Base: bs, Head: hsum})
		counts[c.ID] = map[string]any{"head_passed": hsum.Counts.Passed, "head_failed": hsum.Counts.Failed}

		in := rules.Input{CheckID: c.ID, Required: c.Required, Base: bi, Head: hi, ApprovalHashValid: true, RepairBase: o.RepairBase}
		vs, waived := rules.Evaluate(in)
		for _, v := range vs {
			if isRepoLevel(v.Rule) || !c.Required {
				continue
			}
			v.Detail = "[" + c.ID + "] " + v.Detail
			add(withCause(v, bi, hi))
		}
		if c.Required {
			for _, w := range waived {
				r.Waived = append(r.Waived, c.ID+":"+w)
			}
		}
	}
	return nil
}

// symlinkNote marks the files that are symlinks at head with their targets
// (the Markdown view escapes control bytes) and says the target's content is
// not part of the reviewed diff; "" when none is a symlink.
func symlinkNote(links map[string]string, files []string) string {
	var marked []string
	for _, f := range files {
		if t, ok := links[f]; ok {
			marked = append(marked, gitx.SymlinkMark(map[string]string{f: textsafe.Escape(t)}, f))
		}
	}
	if len(marked) == 0 {
		return ""
	}
	return "; 심볼릭 링크: " + strings.Join(marked, ", ") + " — 링크 대상 파일의 내용은 검토한 보호 파일 diff에 포함되지 않습니다"
}

func protectedHint(real, given string) string {
	s := fmt.Sprintf(" — diff 해시 %s; 사람이 `aigate approve` 로 승인해야 합니다", real)
	if given != "" && given != real {
		s += fmt.Sprintf(" (--approve %s 는 실제 해시와 달라 무시됨)", given)
	}
	return s
}

func hasRequired(cfg config.Config) bool {
	for _, c := range cfg.Checks {
		if c.Required {
			return true
		}
	}
	return false
}

func noRequired() rules.Violation {
	return rules.Violation{Rule: "no_required_checks", Category: rules.CategoryIncomplete,
		Detail: "필수(required) 검사가 하나도 없어 검증 증거가 없습니다"}
}
