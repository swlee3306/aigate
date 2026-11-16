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
}

// gitlabUserRE: a GitLab username (letters, digits, '_', '.', '-'; at most
// 255; not starting with '.' or '-'). GitHub logins are a subset.
var gitlabUserRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,254}$`)

// validCommandAuthor is the one login shape accepted in pr_commands.authors
// and in a provider's answer: a GitHub login or a GitLab username.
func validCommandAuthor(s string) bool {
	return registrymsg.ValidGitHubLogin(s) || (gitlabUserRE.MatchString(s) && !strings.HasSuffix(s, "."))
}

var errBadPRCommands = errors.New("pr_commands 설정이 올바르지 않습니다(authors는 GitHub/GitLab 로그인 목록, list_per_hour는 양수)")

// UnmarshalJSON is strict and presence-aware: only authors and list_per_hour;
// list_per_hour absent takes the default, 0 or negative is refused; every
// author has the login shape and appears once.
func (p *PRCommandsConfig) UnmarshalJSON(b []byte) error {
	var a struct {
		Authors     []string `json:"authors"`
		ListPerHour *int     `json:"list_per_hour"`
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
	if len(a.Authors) > maxPRCommandAuthors {
		return errBadPRCommands
	}
	seen := map[string]bool{}
	for _, au := range a.Authors {
		k := strings.ToLower(au)
		if !validCommandAuthor(au) || seen[k] {
			return errBadPRCommands
		}
		seen[k] = true
	}
	p.Authors = append([]string{}, a.Authors...)
	return nil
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
	if c.PRCommands == nil || !validCommandAuthor(author) {
		return false
	}
	for _, a := range c.PRCommands.Authors {
		if strings.EqualFold(a, author) {
			return true
		}
	}
	return false
}

// ---------- the grammar (C-D1) ----------

// Command reviewers: "" means the policy's whole list (orchd decides).
var commandReviewers = map[string]bool{"": true, reviewerOpenAI: true, reviewerClaude: true, reviewerCodex: true}

// parseCommandLine: the whole line (leading and trailing spaces and tabs
// allowed) is exactly "/orch review" or "/orch review <reviewer>".
func parseCommandLine(line string) (string, bool) {
	l := strings.Trim(line, " \t")
	if l == "/orch review" {
		return "", true
	}
	r, ok := strings.CutPrefix(l, "/orch review ")
	if !ok || r == "" || !commandReviewers[r] {
		return "", false
	}
	return r, true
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

// findCommand returns the reviewer of the FIRST command line of body that is
// outside a fenced code block and is not a quote line. found is false when
// there is none.
func findCommand(body string) (reviewer string, found bool) {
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
		if r, ok := parseCommandLine(line); ok {
			return r, true
		}
	}
	return "", false
}

// isOrchComment: a comment orch posted (the review marker on its first line).
// orch never writes a command line, and its own comments are skipped anyway.
func isOrchComment(body string) bool {
	first, _, _ := strings.Cut(body, "\n")
	return strings.HasPrefix(strings.TrimSuffix(first, "\r"), "<!-- orch-ai-review ")
}

// ---------- the op ----------

type listCommandsArgs struct {
	Repo string `json:"repo"`
	Task int64  `json:"task"`
	IID  int64  `json:"iid"`
	Head string `json:"head"`
}

var listCommandsKeys = []string{"repo", "task", "iid", "head"}

// PRCommand is one recognised command (the whole answer: no comment text).
type PRCommand struct {
	CommentID int64  `json:"comment_id"`
	Author    string `json:"author"`
	Reviewer  string `json:"reviewer"`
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
	if s.Config.PRCommands == nil || len(s.Config.PRCommands.Authors) == 0 {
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
	for _, c := range comments {
		if len(out) == maxListedCommands {
			break
		}
		if c.ID <= 0 || seen[c.ID] || isOrchComment(c.Body) || !s.Config.commandAuthorAllowed(c.Author) {
			continue
		}
		seen[c.ID] = true
		if r, ok := findCommand(c.Body); ok {
			out = append(out, PRCommand{CommentID: c.ID, Author: c.Author, Reviewer: r})
		}
	}
	return map[string]any{"commands": out}, nil
}

// ---------- the provider read ----------

// prComment is one comment as list_commands reads it. Body never leaves the
// broker.
type prComment struct {
	ID     int64
	Author string
	Body   string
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
			out = append(out, prComment{ID: *c.ID, Author: *c.Author.Username, Body: *c.Body})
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
