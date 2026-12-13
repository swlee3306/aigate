package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// create_mr (decision D9). The project path and target branch come only from
// the broker config; title and description are built here from a fixed
// template; the merge request is a draft and is never merged.
//
// W3d-1 (M-D1): a registry row that has BOTH a provider and a remote takes the
// provider path instead (GitLab MR or GitHub PR through the registry-era
// client; the target is the repository's default branch, read live). Every
// other row takes the legacy path above, unchanged.

const (
	maxTitleHintRunes = 120
	maxMRSummaryRunes = 400
	maxVerdictRunes   = 60
	maxActorBytes     = 80
	maxTaskNumber     = 999999999
)

var (
	mrBranchRE = regexp.MustCompile(`^orch/[0-9]{1,9}$`)
	mrHeadRE   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	wwwRE      = regexp.MustCompile(`(?i)www\.`)
)

type mrArgs struct {
	Repo      string `json:"repo"`
	Branch    string `json:"branch"`
	Task      int64  `json:"task"`
	TitleHint string `json:"title_hint"`
	Summary   string `json:"summary"`
	Actor     string `json:"actor"`
	Verdict   string `json:"verdict"`
	Head      string `json:"head"`
	// Facts (optional, docs/37 K-D2) is validated separately by decodeFacts:
	// a bad value drops the facts, never the request.
	Facts json.RawMessage `json:"facts"`
	// auto (docs/69) is set by the broker, never read from the request: the
	// project has merge_on_pass on and a GitHub provider, so the pull request is
	// created as a regular (not draft) one and its text says so.
	auto bool
}

var mrArgKeys = []string{"repo", "branch", "task", "title_hint", "summary", "actor", "verdict", "head", "facts"}

// decodeMRArgs is strict: one JSON object, only known keys with exactly
// their spelling (encoding/json matches names case-insensitively), no
// trailing data.
func decodeMRArgs(raw json.RawMessage) (mrArgs, bool) {
	var a mrArgs
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &keys) != nil || keys == nil {
		return a, false
	}
	for k := range keys {
		known := false
		for _, w := range mrArgKeys {
			if k == w {
				known = true
			}
		}
		if !known {
			return a, false
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&a) != nil {
		return a, false
	}
	_, err := dec.Token()
	return a, err == io.EOF
}

// cleanLine turns untrusted text into one plain line: control, format and
// separator characters are dropped, whitespace runs become one space, and
// everything GitLab markdown could turn into a link, mention, reference,
// image, heading or HTML is removed. The result is capped at max runes.
func cleanLine(s string, max int) string {
	s = strings.ReplaceAll(s, "://", " ")
	s = wwwRE.ReplaceAllString(s, "www ")
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case r == utf8.RuneError, unicode.IsControl(r) && !unicode.IsSpace(r), unicode.Is(unicode.Cf, r),
			r == 0x2028 || r == 0x2029:
			continue
		case unicode.IsSpace(r):
			space = true
			continue
		case strings.ContainsRune("[]()<>`*_~|\\!@#%&$^{}", r):
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if utf8.RuneCountInString(out) > max {
		out = strings.TrimSpace(string([]rune(out)[:max]))
	}
	return out
}

// W3d-1 (user decision): no request text leaves the server in a merge or pull
// request. The title and the description carry only the task number, the
// branch, the head, the verdict and (docs/37) the typed facts; the request's
// title hint and summary and the requester are NOT sent (orchd still sends
// them to the broker, which scans them for secrets and drops them). Both
// paths (legacy GitLab and the registry provider) use these two functions.
// mrNoun is what the provider calls a change request: GitLab says merge
// request (MR), everything else pull request (PR). Both end in the sound "ㄹ",
// so the particles in the fixed sentences stay the same.
func mrNoun(kind string) string {
	if kind == "gitlab" {
		return "MR"
	}
	return "PR"
}

func buildMRTitle(task int64) string {
	return "Draft: orch task " + strconv.FormatInt(task, 10)
}

// buildMRTitleFor is buildMRTitle, or the title without "Draft: " for a regular
// pull request (docs/69).
func buildMRTitleFor(task int64, auto bool) string {
	if auto {
		return "orch task " + strconv.FormatInt(task, 10)
	}
	return buildMRTitle(task)
}

func draftWord(auto bool) string {
	if auto {
		return ""
	}
	return "Draft "
}

// buildMRDescription is the fixed Korean body (docs/37 K-D3). The task number
// is written as "작업 N번", not "#N": a "#N" would link (and notify) issue N of
// the target repository. facts may be nil (absent or dropped).
func buildMRDescription(a mrArgs, verdict string, facts *mrFacts, kind string) string {
	noun := mrNoun(kind)
	if verdict == "ok" {
		verdict = "통과(ok)"
	}
	var b strings.Builder
	b.WriteString("orch가 작업 " + strconv.FormatInt(a.Task, 10) + "번에 대해 만든 " + draftWord(a.auto) + noun + "입니다.\n\n")
	b.WriteString("- 브랜치: `" + a.Branch + "`\n")
	b.WriteString("- 커밋: `" + a.Head + "`\n")
	b.WriteString("- 게이트 판정: " + verdict + "\n")
	if facts != nil {
		writeFactLines(&b, *facts)
	}
	b.WriteString("\n확인할 점\n")
	if facts != nil && facts.Approved {
		b.WriteString("- 시험과 설정 파일이 약해지지 않았는지 변경 내용에서 확인하세요.\n")
	}
	if a.auto {
		b.WriteString("- 이 프로젝트는 '자동 병합'이 켜져 있습니다. 게이트와 AI 리뷰를 모두 통과하고 변경이 작으면 orch가 이 " + noun + "을 병합합니다. 병합을 원하지 않으면 지금 닫으세요.\n")
		return b.String()
	}
	b.WriteString("- 병합은 사람이 합니다. orch는 이 " + noun + "을 병합하지 않습니다.\n")
	return b.String()
}

func (s *Server) createMRHandler(ctx context.Context, raw json.RawMessage) (any, *OpError) {
	a, ok := decodeMRArgs(raw)
	if !ok {
		return fail("bad_request")
	}
	// The project is looked up in the registry; the request names only a repo.
	if s.Registry.Err() != nil {
		return fail("registry_unavailable")
	}
	linked, viaProvider := s.providerLinkedRow(a.Repo)
	// docs/42: the project's PR switch, before any limit, lock or provider call.
	if viaProvider && !switchOn(linked.PR) {
		return fail("switched_off")
	}
	var project string
	if !viaProvider {
		p, mapped := s.Registry.GitLabProject(a.Repo)
		if !mapped || !s.Config.GitLab.Configured() {
			return fail("repo_not_mapped")
		}
		project = p
	}
	// The branch must be exactly orch/<task> (this also rejects orch/012).
	if !mrBranchRE.MatchString(a.Branch) || (a.Task >= 1 && a.Branch != "orch/"+strconv.FormatInt(a.Task, 10)) {
		return fail("bad_branch")
	}
	if a.Task < 1 || a.Task > maxTaskNumber || !mrHeadRE.MatchString(a.Head) ||
		a.Actor == "" || len(a.Actor) > maxActorBytes || badText(a.Actor, false) {
		return fail("bad_request")
	}
	if !utf8.ValidString(a.TitleHint) || !utf8.ValidString(a.Summary) || !utf8.ValidString(a.Verdict) {
		return fail("bad_request")
	}
	// The summary is the task's request text, which a person wrote: the same
	// best-effort secret scan as for files applies before it is sent to GitLab.
	if LooksLikeSecret(a.TitleHint) || LooksLikeSecret(a.Summary) {
		return fail("looks_like_secret")
	}
	hint := cleanLine(a.TitleHint, maxTitleHintRunes)
	summary := cleanLine(a.Summary, maxMRSummaryRunes)
	verdict := cleanLine(a.Verdict, maxVerdictRunes)
	if verdict == "" {
		verdict = "-"
	}
	// hint and summary are only scanned (they are never sent: buildMRTitle)
	if LooksLikeSecret(hint) || LooksLikeSecret(summary) {
		return fail("looks_like_secret")
	}
	// Facts are decoration: anything wrong with them drops them, never the PR.
	var facts *mrFacts
	if f, ok := decodeFacts(a.Facts); ok {
		facts = &f
	}
	if !s.State.CreateMR.Allow() {
		return fail("rate_limited")
	}
	// One find+create at a time: two requests for the same branch must not
	// both see "no MR" and create twice.
	select {
	case s.mrLock <- struct{}{}:
		defer func() { <-s.mrLock }()
	case <-ctx.Done():
		return fail("upstream_error")
	}
	if viaProvider {
		// docs/69: a GitHub project with merge_on_pass explicitly on gets a regular
		// pull request (a draft cannot be merged); every other row stays a draft.
		a.auto = linked.MergeOnPass != nil && *linked.MergeOnPass && s.providerKindOfRow(linked) == "github"
		return s.createProviderMR(ctx, linked, MRCreate{
			SourceBranch: a.Branch,
			Title:        buildMRTitleFor(a.Task, a.auto),
			Description:  buildMRDescription(a, verdict, facts, s.providerKindOfRow(linked)),
			Draft:        !a.auto,
		})
	}
	gl := s.GitLab
	mr, found, err := gl.FindOpenMR(ctx, project, a.Branch, s.Config.GitLab.TargetBranch)
	if err != nil {
		return mrFail(err)
	}
	if found {
		return mrResult(mr, false), nil
	}
	mr, err = gl.CreateMR(ctx, project, MRCreate{
		SourceBranch: a.Branch,
		TargetBranch: s.Config.GitLab.TargetBranch,
		Title:        buildMRTitle(a.Task),
		Description:  buildMRDescription(a, verdict, facts, "gitlab"), // the legacy single-GitLab client
		Draft:        true,
	})
	if errors.Is(err, errConflict) {
		// Someone created it in between: return that one.
		mr, found, err = gl.FindOpenMR(ctx, project, a.Branch, s.Config.GitLab.TargetBranch)
		if err == nil && !found {
			err = errUpstream
		}
		if err != nil {
			return mrFail(err)
		}
		return mrResult(mr, false), nil
	}
	if err != nil {
		return mrFail(err)
	}
	return mrResult(mr, true), nil
}

func mrFail(err error) (any, *OpError) {
	if errors.Is(err, errBadURL) {
		return fail("bad_url")
	}
	return fail("upstream_error")
}

func mrResult(mr MR, created bool) map[string]any {
	return map[string]any{"iid": mr.IID, "url": mr.WebURL, "created": created}
}

// ---------- W3d-1: the registry provider path ----------

// providerLinkedRow returns the registry row of repo path when it has both a
// provider and a remote (the provider path); ok false otherwise.
func (s *Server) providerLinkedRow(path string) (Project, bool) {
	snap := s.Registry.Snapshot()
	for _, p := range snap.Projects {
		if p.Path == path {
			return p, p.Provider != nil && p.Remote != nil
		}
	}
	return Project{}, false
}

// providerKindOfRow is the kind ("gitlab", "github") of the provider a linked
// project row names, "" when the entry is gone.
func (s *Server) providerKindOfRow(row Project) string {
	if row.Provider == nil {
		return ""
	}
	if p, ok := s.Registry.ProviderByID(*row.Provider); ok {
		return p.Kind
	}
	return ""
}

// validBaseBranch: the default branch a provider names is used as the target
// only when it is a plain branch name: the client's branch rule (letters,
// digits, '.', '_', '-', at most 64, starting with a letter or digit) and no
// "..", no trailing "." or ".lock".
func validBaseBranch(b string) bool {
	return b != "" && len(b) <= 64 && branchNameRE.MatchString(b) && !strings.Contains(b, "..") &&
		!strings.HasSuffix(b, ".") && !strings.HasSuffix(b, ".lock")
}

// createProviderMR runs under s.mrLock with the rate limit already spent. The
// provider entry is read now and one client instance is built from it; the
// repository is read live for its default branch (never cached), then the open
// MR/PR is looked up and, when there is none, a draft one is created. Every
// failure is upstream_error (or bad_url for an address the client refused or a
// web URL outside the provider): no provider code, text or token goes out.
func (s *Server) createProviderMR(ctx context.Context, row Project, in MRCreate) (any, *OpError) {
	prov, ok := s.Registry.ProviderByID(*row.Provider)
	if !ok {
		return fail("upstream_error")
	}
	rp, err := s.repoProviderForEntry(prov)
	if err != nil {
		return providerMRFail(err)
	}
	repo := RepoInfo{Path: row.Remote.Path}
	if row.Remote.ID != nil {
		repo.ID = *row.Remote.ID
	}
	info, err := rp.GetRepo(ctx, repo.Path)
	if err != nil {
		return providerMRFail(err)
	}
	if repo.ID != 0 && info.ID != repo.ID {
		return fail("upstream_error") // the name now belongs to another repository
	}
	repo.liveID = info.ID
	if !validBaseBranch(info.DefaultBranch) {
		return fail("upstream_error")
	}
	// The provider's web address must be the one its MR/PR web URL will be
	// checked against after a create: refuse NOW, with nothing created, when the
	// provider's web host differs from what its registered base URL implies.
	if !rp.RepoWebURLOK(info.WebURL, repo.Path) {
		return fail("bad_url")
	}
	in.TargetBranch = info.DefaultBranch
	mr, found, err := rp.FindOpenMR(ctx, repo, in.SourceBranch, in.TargetBranch)
	if err != nil {
		return providerMRFail(err)
	}
	if found {
		return mrResult(mr, false), nil
	}
	if !in.Draft {
		// docs/69: only the GitHub client creates a regular pull request, and only
		// for a project with merge_on_pass on (the handler set Draft false)
		gh, isGH := rp.(*GitHubAPI)
		if !isGH || row.MergeOnPass == nil || !*row.MergeOnPass {
			return fail("upstream_error")
		}
		mr, err = gh.CreateOpenPR(ctx, repo, in)
	} else {
		mr, err = rp.CreateDraftMR(ctx, repo, in)
	}
	if errors.Is(err, errConflict) {
		// Someone created it in between: return that one.
		mr, found, err = rp.FindOpenMR(ctx, repo, in.SourceBranch, in.TargetBranch)
		if err == nil && !found {
			err = errUpstream
		}
		if err != nil {
			return providerMRFail(err)
		}
		return mrResult(mr, false), nil
	}
	if err != nil {
		return providerMRFail(err)
	}
	return mrResult(mr, true), nil
}

// providerMRFail maps a provider client error to create_mr's fixed codes.
func providerMRFail(err error) (any, *OpError) {
	if errors.Is(err, ErrBadURL) {
		return fail("bad_url")
	}
	return fail("upstream_error")
}
