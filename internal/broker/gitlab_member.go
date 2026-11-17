package broker

import (
	"context"
	"net/http"
	"strconv"
	"strings"
)

// docs/50: GitLab project (group) members may command a PR.
//
// When pr_commands.gitlab_member_review_min_level or
// gitlab_member_revise_min_level is set, list_commands may ask GitLab, live and
// for one user at a time, what access that comment author has to the project:
//
//	GET /projects/{id}/members/all/{user_id}   (members/all: inherited group members count)
//
// The answer (level, username) is used in memory for one list_commands call
// only: never stored, logged or returned. There is no member list read, no
// group member path and no member write.

// gitlabMemberRows are the docs/50 rows, kept apart like gitlabSharedKeyRows;
// allowed consults them too. TestGitLabMemberRowsExact pins the exact set: one
// GET of one member by numeric ids, no query.
var gitlabMemberRows = []allowEntry{
	al("GET", `projects/`+reID+`/members/all/`+reID),
}

// memberCheckFailedLog is the one log line of a failed lookup (no user, id or
// level in it).
const memberCheckFailedLog = "list_commands: GitLab 구성원 확인 실패, 그 코멘트는 건너뜁니다"

// memberAccessProvider is the optional member lookup of docs/50 M-D6. The
// GitLab provider implements it; the GitHub client does not (no member rule
// there). found is false when the user is not an active member of the
// project; level is the GitLab access level, username the member's username.
type memberAccessProvider interface {
	MemberAccess(ctx context.Context, repo RepoInfo, userID int64) (level int, username string, found bool, err error)
}

// MemberAccess reads one member of the project repo.liveID (the id the PR's
// live check confirmed). 404: not a member. The answer must name the asked id
// and carry a username and an access level; a state other than "active" is
// not a member. Anything else is an error.
func (a *GitLabAPI) MemberAccess(ctx context.Context, repo RepoInfo, userID int64) (int, string, bool, error) {
	if repo.liveID <= 0 || userID <= 0 {
		return 0, "", false, ErrBadInput
	}
	path := "/api/v4/projects/" + strconv.FormatInt(repo.liveID, 10) + "/members/all/" + strconv.FormatInt(userID, 10)
	raw, err := a.do(ctx, http.MethodGet, path, nil, nil, http.StatusOK)
	if ErrCode(err) == CodeNotFound {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, err
	}
	var m struct {
		ID          *int64  `json:"id"`
		Username    *string `json:"username"`
		State       *string `json:"state"`
		AccessLevel *int    `json:"access_level"`
	}
	if !decodeFields(raw, &m) || m.ID == nil || *m.ID != userID || m.Username == nil || m.State == nil || m.AccessLevel == nil {
		return 0, "", false, badResponse()
	}
	if *m.State != "active" {
		return 0, "", false, nil
	}
	return *m.AccessLevel, *m.Username, true, nil
}

func (g gitlabRepoProvider) MemberAccess(ctx context.Context, repo RepoInfo, userID int64) (int, string, bool, error) {
	return g.api.MemberAccess(ctx, repo, userID)
}

// maxMemberLookups bounds the member requests of one list_commands call
// (docs/50 M-D3); comments that would need another lookup are skipped.
const maxMemberLookups = 10

// memberAnswer is one lookup's result, kept for the rest of ONE call only.
type memberAnswer struct {
	level    int
	username string
	ok       bool // found and no error
}

// memberCheck is the member rule of one list_commands call: the levels of
// the config, the provider's lookup (nil: not GitLab, the rule is off) and the
// answers so far by user id.
type memberCheck struct {
	s             *Server
	mp            memberAccessProvider
	repo          RepoInfo
	review, revis int
	seen          map[int64]memberAnswer
	lookups       int
}

func (s *Server) newMemberCheck(rp reviewProvider, repo RepoInfo) *memberCheck {
	m := &memberCheck{s: s, repo: repo, seen: map[int64]memberAnswer{}}
	if p := s.Config.PRCommands; p != nil {
		m.review, m.revis = p.GitLabMemberReviewMinLevel, p.GitLabMemberReviseMinLevel
	}
	m.mp, _ = rp.(memberAccessProvider)
	return m
}

// allowed (docs/50 M-D2) reports whether the comment's author may write a
// command of kind as a project member: the rule for kind is on, the provider
// is GitLab, the note names a positive author id, and GitLab says (now) that
// this id is an active member with the comment's username (any case) and at
// least the configured level. Any failure is "no" for this comment only.
func (m *memberCheck) allowed(ctx context.Context, c prComment, kind string) bool {
	min := m.review
	if kind == cmdKindRevise {
		min = m.revis
	}
	if min <= 0 || m.mp == nil || c.AuthorID <= 0 || !validCommandAuthor(c.Author) {
		return false
	}
	a, ok := m.seen[c.AuthorID]
	if !ok {
		if m.lookups >= maxMemberLookups {
			return false
		}
		m.lookups++
		lv, user, found, err := m.mp.MemberAccess(ctx, m.repo, c.AuthorID)
		if err != nil {
			m.s.logf(memberCheckFailedLog)
		}
		a = memberAnswer{level: lv, username: user, ok: err == nil && found}
		m.seen[c.AuthorID] = a
	}
	return a.ok && strings.EqualFold(a.username, c.Author) && a.level >= min
}
