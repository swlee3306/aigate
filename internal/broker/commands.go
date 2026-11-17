package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"aigate/internal/registrymsg"
)

// list_commands (docs/45 C-D2): PR comment commands, step 1 `/orch review`.
//
// The broker reads the comments of one of our open Draft PRs and returns ONLY
// structured values for the lines that match the C-D1 grammar exactly:
// {comment_id, author, reviewer}. The comment text (the rest of the comment,
// any request or injection attempt) never leaves this file: it is not in the
// response, a log line or an error. Only authors listed in broker.json
// (pr_commands.authors) count; without that section (or with an empty list)
// nobody can command and the op answers an empty list without any provider
// call. No model, no budget, no write: the review itself goes through
// review_mr / post_review with the optional `request` field (C-D3).
// docs/50: on GitLab, an author outside those lists may also command when
// pr_commands.gitlab_member_{review,revise}_min_level is set and GitLab says,
// live, that the author is a project member at or above it (gitlab_member.go).
//
// docs/46 (V-D1, V-D2): `/orch revise <instruction>` is the one exception to
// "no comment text leaves": for an author in pr_commands.revise_authors (a
// list independent of authors) the instruction (one line, 1..800 runes, no
// control or format character) is returned after the secret scan, and only in
// the answer (never a log line or an error). Every command carries its kind
// ("review" or "revise") and the answer carries the PR's live head.

const (
	// maxListedCommands is the most commands one answer carries (newest first).
	maxListedCommands = 5
	// defaultListCommandsPerHour is pr_commands.list_per_hour when absent.
	defaultListCommandsPerHour = 1200
	// maxPRCommandAuthors bounds pr_commands.authors.
	maxPRCommandAuthors = 50
)

// PRCommandsConfig is the optional pr_commands section of broker.json.
// Absent: the feature is inert (nobody may command).
type PRCommandsConfig struct {
	Authors     []string `json:"authors"`
	ListPerHour int      `json:"list_per_hour"`
	// ReviseAuthors (docs/46 V-D2) may write `/orch revise`; independent of
	// Authors (which only counts for `/orch review`). Empty: revise is off.
	ReviseAuthors []string `json:"revise_authors"`
	// GitLabMemberReviewMinLevel and GitLabMemberReviseMinLevel (docs/50 M-D1):
	// on a GitLab provider, an author not in the list above whose access to the
	// project (members/all: inherited group members count) is at least this
	// GitLab level may also write that command. 0 (or absent): off.
	GitLabMemberReviewMinLevel int `json:"gitlab_member_review_min_level"`
	GitLabMemberReviseMinLevel int `json:"gitlab_member_revise_min_level"`
}

// gitlabUserRE: a GitLab username (letters, digits, '_', '.', '-'; at most
// 255; not starting with '.' or '-'). GitHub logins are a subset.
var gitlabUserRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,254}$`)

// validCommandAuthor is the one login shape accepted in pr_commands.authors
// and in a provider's answer: a GitHub login or a GitLab username.
func validCommandAuthor(s string) bool {
	return registrymsg.ValidGitHubLogin(s) || (gitlabUserRE.MatchString(s) && !strings.HasSuffix(s, "."))
}

var errBadPRCommands = errors.New("pr_commands 설정이 올바르지 않습니다(authors와 revise_authors는 GitHub/GitLab 로그인 목록, list_per_hour는 양수)")

var errBadMemberLevel = errors.New("pr_commands의 gitlab_member_review_min_level과 gitlab_member_revise_min_level은 0(꺼짐) 또는 GitLab 권한 값 10, 20, 30, 40, 50 중 하나여야 합니다")

// gitLabAccessLevels are the GitLab access levels a member rule may require
// (Guest, Reporter, Developer, Maintainer, Owner); 0 switches the rule off.
var gitLabAccessLevels = map[int]bool{0: true, 10: true, 20: true, 30: true, 40: true, 50: true}

// UnmarshalJSON is strict and presence-aware: only authors, list_per_hour,
// revise_authors and the two member levels; list_per_hour absent takes the
// default, 0 or negative is refused; every author has the login shape and
// appears once in its list; a member level is 0 or a GitLab access level.
func (p *PRCommandsConfig) UnmarshalJSON(b []byte) error {
	var a struct {
		Authors       []string `json:"authors"`
		ListPerHour   *int     `json:"list_per_hour"`
		ReviseAuthors []string `json:"revise_authors"`
		ReviewLevel   *int     `json:"gitlab_member_review_min_level"`
		ReviseLevel   *int     `json:"gitlab_member_revise_min_level"`
	}
	if err := strictDecode(b, &a); err != nil {
		return errConfigFormat
	}
	*p = PRCommandsConfig{ListPerHour: defaultListCommandsPerHour}
	if a.ListPerHour != nil {
		if *a.ListPerHour <= 0 {
			return errBadLimit
		}
		p.ListPerHour = *a.ListPerHour
	}
	if !authorListOK(a.Authors) || !authorListOK(a.ReviseAuthors) {
		return errBadPRCommands
	}
	p.Authors = append([]string{}, a.Authors...)
	p.ReviseAuthors = append([]string{}, a.ReviseAuthors...)
	for _, lv := range []struct {
		in  *int
		out *int
	}{{a.ReviewLevel, &p.GitLabMemberReviewMinLevel}, {a.ReviseLevel, &p.GitLabMemberReviseMinLevel}} {
		if lv.in == nil {
			continue
		}
		if !gitLabAccessLevels[*lv.in] {
			return errBadMemberLevel
		}
		*lv.out = *lv.in
	}
	return nil
}

// authorListOK: at most maxPRCommandAuthors logins of the login shape, each
// once (case-insensitive).
func authorListOK(list []string) bool {
	if len(list) > maxPRCommandAuthors {
		return false
	}
	seen := map[string]bool{}
	for _, au := range list {
		k := strings.ToLower(au)
		if !validCommandAuthor(au) || seen[k] {
			return false
		}
		seen[k] = true
	}
	return true
}

// listCommandsLimit is the hourly cap of list_commands.
func (c Config) listCommandsLimit() int {
	if c.PRCommands != nil && c.PRCommands.ListPerHour > 0 {
		return c.PRCommands.ListPerHour
	}
	return defaultListCommandsPerHour
}

// commandAuthorAllowed: the author is in pr_commands.authors. Logins are
// compared without case (GitHub and GitLab logins are unique regardless of
// case); both sides have the ASCII login shape.
func (c Config) commandAuthorAllowed(author string) bool {
	return c.PRCommands != nil && authorIn(c.PRCommands.Authors, author)
}

// reviseAuthorAllowed: the author is in pr_commands.revise_authors (docs/46
// V-D2; pr_commands.authors does not count for revise).
func (c Config) reviseAuthorAllowed(author string) bool {
	return c.PRCommands != nil && authorIn(c.PRCommands.ReviseAuthors, author)
}

func authorIn(list []string, author string) bool {
	if !validCommandAuthor(author) {
		return false
	}
	for _, a := range list {
		if strings.EqualFold(a, author) {
			return true
		}
	}
	return false
}

// commandsInert: nobody may command (no section, or both lists empty and both
// member rules off; docs/50 M-D1).
func (c Config) commandsInert() bool {
	p := c.PRCommands
	return p == nil || (len(p.Authors) == 0 && len(p.ReviseAuthors) == 0 &&
		p.GitLabMemberReviewMinLevel == 0 && p.GitLabMemberReviseMinLevel == 0)
}

// ---------- the grammar (C-D1) ----------

// Command reviewers: "" means the policy's whole list (orchd decides).
var commandReviewers = map[string]bool{"": true, reviewerOpenAI: true, reviewerClaude: true, reviewerCodex: true}

// The two command kinds (docs/45, docs/46).
const (
	cmdKindReview = "review"
	cmdKindRevise = "revise"
)

// maxInstructionRunes bounds a revise instruction (docs/46 V-D1).
const maxInstructionRunes = 800

// prCmd is one parsed command line: the kind, the reviewer (review) or the
// instruction (revise).
type prCmd struct {
	kind        string
	reviewer    string
	instruction string
}

// parseCommandLine: the whole line (leading and trailing spaces and tabs
// allowed) is exactly "/orch review", "/orch review <reviewer>" or (docs/46)
// "/orch revise <instruction>" with a valid instruction.
func parseCommandLine(line string) (prCmd, bool) {
	l := strings.Trim(line, " \t")
	if l == "/orch review" {
		return prCmd{kind: cmdKindReview}, true
	}
	if r, ok := strings.CutPrefix(l, "/orch review "); ok {
		if r == "" || !commandReviewers[r] {
			return prCmd{}, false
		}
		return prCmd{kind: cmdKindReview, reviewer: r}, true
	}
	if r, ok := strings.CutPrefix(l, "/orch revise "); ok {
		in := strings.TrimSpace(r)
		if !validInstruction(in) {
			return prCmd{}, false
		}
		return prCmd{kind: cmdKindRevise, instruction: in}, true
	}
	return prCmd{}, false
}

// validInstruction (docs/46 V-D1): 1..800 runes of valid UTF-8 without any
// control or format character and without a line or paragraph separator.
func validInstruction(s string) bool {
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > maxInstructionRunes {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == 0x2028 || r == 0x2029 {
			return false
		}
	}
	return true
}

// indentedCode: the line starts with a tab or four or more spaces, which markdown
// renders as an indented code block (docs/45: code blocks are not commands). Up to
// three leading spaces are an ordinary paragraph line and stay allowed.
func indentedCode(line string) bool {
	return strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "    ")
}

// fenceOf reports the fence a line opens or closes (``` or ~~~, three or
// more, after at most three spaces).
func fenceOf(line string) (byte, int) {
	l := strings.TrimLeft(line, " ")
	if len(line)-len(l) > 3 || len(l) < 3 || (l[0] != '`' && l[0] != '~') {
		return 0, 0
	}
	n := 0
	for n < len(l) && l[n] == l[0] {
		n++
	}
	if n < 3 {
		return 0, 0
	}
	return l[0], n
}

// findCommand returns the reviewer when the FIRST command line of body is a
// review command (see findPRCommand).
func findCommand(body string) (reviewer string, found bool) {
	c, ok := findPRCommand(body)
	if !ok || c.kind != cmdKindReview {
		return "", false
	}
	return c.reviewer, true
}

// findPRCommand returns the FIRST command line of body (review or revise)
// that is outside a fenced code block, not indented code and not a quote
// line. found is false when there is none.
func findPRCommand(body string) (cmd prCmd, found bool) {
	var fence byte
	fenceLen := 0
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if c, n := fenceOf(line); c != 0 {
			switch {
			case fence == 0:
				fence, fenceLen = c, n
			case c == fence && n >= fenceLen && strings.Trim(line, " \t"+string(c)) == "":
				fence, fenceLen = 0, 0
			}
			continue
		}
		if fence != 0 {
			continue // inside a code block (an unclosed fence runs to the end)
		}
		if indentedCode(line) {
			continue // four spaces or a tab: an indented code block in markdown
		}
		if c, ok := parseCommandLine(line); ok {
			return c, true
		}
	}
	return prCmd{}, false
}

// isOrchComment: a comment orch posted (the review or, docs/46, the notice
// marker on its first line). orch never writes a command line, and its own
// comments are skipped anyway.
func isOrchComment(body string) bool {
	first, _, _ := strings.Cut(body, "\n")
	first = strings.TrimSuffix(first, "\r")
	return strings.HasPrefix(first, "<!-- orch-ai-review ") || strings.HasPrefix(first, noticeMarkerPrefix)
}

// ---------- the op ----------

type listCommandsArgs struct {
	Repo string `json:"repo"`
	Task int64  `json:"task"`
	IID  int64  `json:"iid"`
	Head string `json:"head"`
}

var listCommandsKeys = []string{"repo", "task", "iid", "head"}

// PRCommand is one recognised command (the whole answer: no comment text
// other than, for a revise command of a revise author, the instruction after
// the secret scan; docs/46 V-D2). A review command has no instruction field.
type PRCommand struct {
	CommentID   int64  `json:"comment_id"`
	Author      string `json:"author"`
	Reviewer    string `json:"reviewer"`
	Command     string `json:"command"`
	Instruction string `json:"instruction,omitempty"`
}

func decodeListCommandsArgs(raw json.RawMessage) (listCommandsArgs, bool) {
	var a listCommandsArgs
	top, ok := exactObjectKeys(raw, listCommandsKeys)
	if !ok || len(top) != len(listCommandsKeys) {
		return a, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&a) != nil {
		return a, false
	}
	_, err := dec.Token()
	return a, err == io.EOF
}

func (s *Server) listCommandsHandler(ctx context.Context, raw json.RawMessage) (any, *OpError) {
	a, ok := decodeListCommandsArgs(raw)
	if !ok {
		return fail("bad_request")
	}
	if s.Registry.Err() != nil {
		return fail("registry_unavailable")
	}
	row, linked := s.providerLinkedRow(a.Repo)
	if !linked {
		return fail("repo_not_mapped")
	}
	if a.Task < 1 || a.Task > maxTaskNumber || !validIID(a.IID) || !mrHeadRE.MatchString(a.Head) {
		return fail("bad_request")
	}
	empty := map[string]any{"commands": []PRCommand{}}
	if s.Config.commandsInert() {
		return empty, nil // feature inert: nobody may command, nothing is read
	}
	if !s.State.ListCommands.Allow() {
		return fail("rate_limited")
	}
	tgt, oe := s.reviewTargetFor(ctx, row, reviewArgs{Repo: a.Repo, Task: a.Task, IID: a.IID, Head: a.Head}, nil)
	if oe != nil {
		return nil, oe
	}
	st, found, err := tgt.rp.OpenPRState(ctx, tgt.repo, tgt.branch, tgt.base)
	if err != nil {
		_, oe := providerMRFail(err)
		return nil, oe
	}
	if !found {
		return fail("pr_closed")
	}
	if st.IID != a.IID || st.Head != a.Head || !st.Draft {
		return fail("pr_mismatch")
	}
	cp, ok := tgt.rp.(commandProvider)
	if !ok {
		return fail("upstream_error")
	}
	comments, err := cp.CommandComments(ctx, tgt.repo, a.IID)
	if err != nil {
		_, oe := providerMRFail(err)
		return nil, oe
	}
	out := []PRCommand{}
	sort.SliceStable(comments, func(i, j int) bool { return comments[i].ID > comments[j].ID })
	seen := map[int64]bool{}
	mc := s.newMemberCheck(tgt.rp, tgt.repo)
	for _, c := range comments {
		if len(out) == maxListedCommands {
			break
		}
		if c.ID <= 0 || seen[c.ID] || isOrchComment(c.Body) {
			continue
		}
		seen[c.ID] = true
		pc, ok := findPRCommand(c.Body)
		switch {
		case !ok:
		case pc.kind == cmdKindReview && (s.Config.commandAuthorAllowed(c.Author) || mc.allowed(ctx, c, cmdKindReview)):
			out = append(out, PRCommand{CommentID: c.ID, Author: c.Author, Reviewer: pc.reviewer, Command: cmdKindReview})
		case pc.kind == cmdKindRevise && (s.Config.reviseAuthorAllowed(c.Author) || mc.allowed(ctx, c, cmdKindRevise)) && !LooksLikeSecret(pc.instruction):
			// docs/46 V-D2: only a revise author's instruction, only after the
			// secret scan; a secret-looking one is skipped (not in the answer).
			out = append(out, PRCommand{CommentID: c.ID, Author: c.Author, Command: cmdKindRevise, Instruction: pc.instruction})
		}
	}
	// docs/46: the PR's current head (checked equal to the request above).
	return map[string]any{"commands": out, "head": st.Head}, nil
}

// ---------- the provider read ----------

// prComment is one comment as list_commands reads it. Body never leaves the
// broker. AuthorID is the GitLab author.id (docs/50 M-D4; 0 for GitHub or
// when GitLab names none): only the member rule reads it.
type prComment struct {
	ID       int64
	Author   string
	Body     string
	AuthorID int64
}

// commandProvider is the comment read list_commands needs: the same GET as
// CommentBodies (issues/{n}/comments, merge_requests/{iid}/notes; per_page
// and page only), keeping the id and the author too. Both clients implement it.
type commandProvider interface {
	CommandComments(ctx context.Context, repo RepoInfo, iid int64) ([]prComment, error)
}

func (a *GitHubAPI) CommandComments(ctx context.Context, repo RepoInfo, iid int64) ([]prComment, error) {
	owner, name, ok := splitGH(repo.Path)
	if !ok || !validIID(iid) {
		return nil, ErrBadInput
	}
	path := "/repos/" + owner + "/" + name + "/issues/" + strconv.FormatInt(iid, 10) + "/comments"
	var out []prComment
	for page := 1; page <= apiMaxPages; page++ {
		q := url.Values{"per_page": {strconv.Itoa(apiPerPage)}, "page": {strconv.Itoa(page)}}
		raw, err := a.do(ctx, http.MethodGet, path, q, nil, http.StatusOK)
		if err != nil {
			return nil, err
		}
		var list []struct {
			ID   *int64  `json:"id"`
			Body *string `json:"body"`
			User *struct {
				Login *string `json:"login"`
			} `json:"user"`
		}
		if !decodeFields(raw, &list) {
			return nil, ghBadResponse()
		}
		for _, c := range list {
			if c.ID == nil || c.Body == nil || c.User == nil || c.User.Login == nil {
				continue // cannot be attributed: never a command
			}
			out = append(out, prComment{ID: *c.ID, Author: *c.User.Login, Body: *c.Body})
		}
		if len(list) < apiPerPage {
			return out, nil
		}
	}
	return nil, ghBadResponse()
}

func (a *GitLabAPI) CommandComments(ctx context.Context, repo RepoInfo, iid int64) ([]prComment, error) {
	ref, ok := mrProjectRef(repo)
	if !ok || repo.liveID <= 0 || !validIID(iid) {
		return nil, ErrBadInput
	}
	path := "/api/v4/projects/" + ref + "/merge_requests/" + strconv.FormatInt(iid, 10) + "/notes"
	var out []prComment
	for page := 1; page <= apiMaxPages; page++ {
		q := url.Values{"per_page": {strconv.Itoa(apiPerPage)}, "page": {strconv.Itoa(page)}}
		raw, err := a.do(ctx, http.MethodGet, path, q, nil, http.StatusOK)
		if err != nil {
			return nil, err
		}
		var list []struct {
			ID     *int64  `json:"id"`
			Body   *string `json:"body"`
			System *bool   `json:"system"`
			Author *struct {
				ID       *int64  `json:"id"`
				Username *string `json:"username"`
			} `json:"author"`
		}
		if !decodeFields(raw, &list) {
			return nil, badResponse()
		}
		for _, c := range list {
			if c.ID == nil || c.Body == nil || c.Author == nil || c.Author.Username == nil || (c.System != nil && *c.System) {
				continue // system notes and unattributed notes are never commands
			}
			pc := prComment{ID: *c.ID, Author: *c.Author.Username, Body: *c.Body}
			if c.Author.ID != nil && *c.Author.ID > 0 {
				pc.AuthorID = *c.Author.ID // absent: the member rule does not apply
			}
			out = append(out, pc)
		}
		if len(list) < apiPerPage {
			return out, nil
		}
	}
	return nil, badResponse()
}

func (g gitlabRepoProvider) CommandComments(ctx context.Context, repo RepoInfo, iid int64) ([]prComment, error) {
	return g.api.CommandComments(ctx, repo, iid)
}

// ---------- the review request marker (C-D3) ----------

// requestMarker is the marker of a review a command asked for: the reviewer
// marker with " req:<comment id>" added. An automatic review's marker is
// unchanged (reviewMarker).
func requestMarker(task int64, head, reviewer string, req int64) string {
	return "<!-- orch-ai-review task:" + strconv.FormatInt(task, 10) + " head:" + head + " reviewer:" + reviewer +
		" req:" + strconv.FormatInt(req, 10) + " -->"
}

// marker is the first line of this target's comment and what the duplicate
// check looks for.
func (t reviewTarget) marker() string {
	if t.request > 0 {
		return requestMarker(t.task, t.head, t.reviewer, t.request)
	}
	return reviewMarker(t.task, t.head, t.reviewer)
}

// requestKeyCount is 1 when the args carry the optional "request" key.
func requestKeyCount(top map[string]json.RawMessage) int {
	if _, ok := top["request"]; ok {
		return 1
	}
	return 0
}

// requestOK: an absent request is fine (an automatic review); a present one
// is a positive integer (a comment id).
func requestOK(top map[string]json.RawMessage, req int64) bool {
	return requestKeyCount(top) == 0 || req > 0
}

// ---------- C-D6: orch never writes a command line ----------

// noCommandLines removes "/orch" (any case, with the white space before it)
// from the start of every line of a comment orch is about to post, so no line
// of it can read as a command.
func noCommandLines(body string) string {
	const cmdLeadSpace = " \t\u00a0\u3000"
	lines := strings.Split(body, "\n")
	for i, l := range lines {
		for {
			t := strings.TrimLeft(l, cmdLeadSpace)
			if len(t) < 5 || !strings.EqualFold(t[:5], "/orch") {
				break
			}
			l = strings.TrimLeft(t[5:], cmdLeadSpace)
		}
		lines[i] = l
	}
	return strings.Join(lines, "\n")
}
