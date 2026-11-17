package broker

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

// docs/50: GitLab project (group) members may command a PR when
// pr_commands.gitlab_member_{review,revise}_min_level is set. Fakes: the
// list_commands kit (cmdEnv) with note author ids, and c3GL's
// GET /projects/21/members/all/{user_id}.

// glMember is one members/all answer like GitLab writes it.
func glMember(id int64, user, state string, level int) string {
	return fmt.Sprintf(`{"id":%d,"username":%q,"name":"Some Name","state":%q,"locked":false,"avatar_url":"http://x/a.png","web_url":"http://x/%s",`+
		`"access_level":%d,"created_at":"2026-01-01T00:00:00Z","expires_at":null,"membership_state":"active"}`, id, user, state, user, level)
}

// newMemberCmd: list_commands with explicit lists (authors may be empty) and
// the two member levels (0 = key absent).
func newMemberCmd(t *testing.T, authors, reviseAuthors []string, review, revise int) *cmdEnv {
	t.Helper()
	more := map[string]any{}
	if reviseAuthors != nil {
		more["revise_authors"] = reviseAuthors
	}
	if review != 0 {
		more["gitlab_member_review_min_level"] = review
	}
	if revise != 0 {
		more["gitlab_member_revise_min_level"] = revise
	}
	return newCmd(t, authors, more)
}

func (c *cmdEnv) setMembers(m map[int64]string) {
	c.gl.mu.Lock()
	c.gl.members = m
	c.gl.mu.Unlock()
}

// memberLookups: the member requests GitLab saw.
func (c *cmdEnv) memberLookups() []string {
	var out []string
	for _, r := range c.gl.all() {
		if strings.Contains(r.URI, "/members") {
			out = append(out, r.Method+" "+r.URI)
		}
	}
	return out
}

// noLeak: neither the reply nor the log carries a user id, a level, comment
// text or a name of the given list.
func (c *cmdEnv) noLeak(raw string, words ...string) {
	c.t.Helper()
	l := c.logs.String()
	for _, w := range append(words, cmdCanary, c3Canary, "access_level") {
		if strings.Contains(raw, w) || strings.Contains(l, w) {
			c.t.Fatalf("%q left the broker:\nreply %s\nlog %s", w, raw, l)
		}
	}
	for _, r := range c.glSeen() {
		if !allowed(r.Method, r.Path, r.Query) {
			c.t.Fatalf("off-list request %s %s?%s", r.Method, r.Path, r.RawQuery)
		}
	}
	if c.posts() != 0 || c.aiHits() != 0 {
		c.t.Fatal("list_commands posted or called the model")
	}
}

func TestPRCommandsMemberLevelConfig(t *testing.T) {
	type tc struct {
		sec map[string]any
		ok  bool
	}
	cases := map[string]tc{
		"absent":         {map[string]any{"authors": []string{"alice"}}, true},
		"zero is off":    {map[string]any{"authors": []string{"alice"}, "gitlab_member_review_min_level": 0, "gitlab_member_revise_min_level": 0}, true},
		"25":             {map[string]any{"gitlab_member_review_min_level": 25}, false},
		"35 revise":      {map[string]any{"gitlab_member_revise_min_level": 35}, false},
		"-1":             {map[string]any{"gitlab_member_review_min_level": -1}, false},
		"60":             {map[string]any{"gitlab_member_revise_min_level": 60}, false},
		"99":             {map[string]any{"gitlab_member_review_min_level": 99}, false},
		"string":         {map[string]any{"gitlab_member_review_min_level": "30"}, false},
		"fraction":       {map[string]any{"gitlab_member_revise_min_level": 30.5}, false},
		"null is absent": {map[string]any{"authors": []string{"alice"}, "gitlab_member_review_min_level": nil}, true},
	}
	for _, lv := range []int{10, 20, 30, 40, 50} {
		cases[fmt.Sprint("review ", lv)] = tc{map[string]any{"gitlab_member_review_min_level": lv}, true}
		cases[fmt.Sprint("revise ", lv)] = tc{map[string]any{"gitlab_member_revise_min_level": lv}, true}
	}
	for name, c := range cases {
		te := newTestEnv(t)
		te.set(t, []string{"pr_commands"}, c.sec)
		cfg, err := LoadConfigOpts(te.CfgPath, te.loadOpts())
		if (err == nil) != c.ok {
			t.Fatalf("%s: err %v", name, err)
		}
		if err != nil {
			for _, v := range []string{"25", "35", "60", "99", "30.5"} {
				if strings.Contains(err.Error(), v) {
					t.Fatalf("%s: error echoes a value: %v", name, err)
				}
			}
			continue
		}
		p := cfg.PRCommands
		var rv, rs int
		if v, ok := c.sec["gitlab_member_review_min_level"].(int); ok {
			rv = v
		}
		if v, ok := c.sec["gitlab_member_revise_min_level"].(int); ok {
			rs = v
		}
		if p.GitLabMemberReviewMinLevel != rv || p.GitLabMemberReviseMinLevel != rs {
			t.Fatalf("%s: levels %d/%d", name, p.GitLabMemberReviewMinLevel, p.GitLabMemberReviseMinLevel)
		}
		// a member level alone (no explicit list) makes the feature live
		if wantInert := len(p.Authors) == 0 && rv == 0 && rs == 0; cfg.commandsInert() != wantInert {
			t.Fatalf("%s: inert %v", name, cfg.commandsInert())
		}
	}
}

// (a) Developer and above may review; Reporter and Guest may not; revise is
// off (its level is absent).
func TestListCommandsGitLabMemberReview(t *testing.T) {
	c := newMemberCmd(t, []string{}, nil, 30, 0)
	c.glIDs = map[string]int64{"devon": 7001, "marta": 7002, "rhea": 7003, "gus": 7004, "Owen": 7005}
	c.setMembers(map[int64]string{
		7001: glMember(7001, "devon", "active", 30), 7002: glMember(7002, "marta", "active", 40),
		7003: glMember(7003, "rhea", "active", 20), 7004: glMember(7004, "gus", "active", 10), 7005: glMember(7005, "owen", "active", 50),
	})
	c.glC = []cmdComment{
		{11, "devon", "확인 부탁 " + cmdCanary + "\n/orch review\n" + cmdCanary, false},
		{12, "rhea", "/orch review", false},
		{13, "gus", "/orch review claude", false},
		{14, "marta", "/orch review codex", false},
		{15, "devon", "/orch revise 고쳐 주세요", false}, // revise is not on for members
		{16, "Owen", "/orch review", false},         // username compared without case
	}
	want := `{"commands":[{"comment_id":16,"author":"Owen","reviewer":"","command":"review"},{"comment_id":14,"author":"marta","reviewer":"codex","command":"review"},` +
		`{"comment_id":11,"author":"devon","reviewer":"","command":"review"}],` + revHeadJSON + `}`
	_, raw := c.list(c.listArgs("glproj", 7))
	if !strings.Contains(raw, want) {
		t.Fatalf("list_commands: %s\nwant %s", raw, want)
	}
	if got := c.memberLookups(); len(got) != 5 {
		t.Fatalf("lookups %v", got)
	}
	for _, id := range []string{"7001", "7002", "7003", "7004", "7005"} {
		n := 0
		for _, l := range c.memberLookups() {
			if l == "GET /api/v4/projects/21/members/all/"+id {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("lookup of %s: %d (%v)", id, n, c.memberLookups())
		}
	}
	c.noLeak(raw, "7001", "7003", "7004", "rhea", "gus", "고쳐")
	if c.gh.hits() != 0 {
		t.Fatal("a GitLab list reached GitHub")
	}
}

// (b) the two levels apply separately.
func TestListCommandsGitLabMemberReviseLevels(t *testing.T) {
	c := newMemberCmd(t, []string{}, nil, 40, 30)
	c.glIDs = map[string]int64{"devon": 7001, "marta": 7002, "rhea": 7003}
	c.setMembers(map[int64]string{
		7001: glMember(7001, "devon", "active", 30), 7002: glMember(7002, "marta", "active", 40), 7003: glMember(7003, "rhea", "active", 20),
	})
	c.glC = []cmdComment{
		{11, "devon", "/orch review", false},            // 30 < 40
		{12, "devon", "/orch revise 문서를 고쳐 주세요", false}, // 30 >= 30
		{13, "marta", "/orch review openai", false},
		{14, "marta", "/orch revise 테스트 추가", false},
		{15, "rhea", "/orch revise 안 됨", false}, // 20 < 30
	}
	c.wantList(c.listArgs("glproj", 7), `{"commands":[`+
		`{"comment_id":14,"author":"marta","reviewer":"","command":"revise","instruction":"테스트 추가"},`+
		`{"comment_id":13,"author":"marta","reviewer":"openai","command":"review"},`+
		`{"comment_id":12,"author":"devon","reviewer":"","command":"revise","instruction":"문서를 고쳐 주세요"}],`+revHeadJSON+`}`)
	if got := c.memberLookups(); len(got) != 3 {
		t.Fatalf("one lookup per author: %v", got)
	}
	_, raw := c.list(c.listArgs("glproj", 7))
	c.noLeak(raw, "7001", "rhea", "안 됨")
}

// (c) (d) not a member, not active, an answer about someone else.
func TestListCommandsGitLabMemberRefusals(t *testing.T) {
	c := newMemberCmd(t, []string{}, nil, 30, 30)
	c.glIDs = map[string]int64{"nina": 7011, "blake": 7012, "ida": 7013, "una": 7014, "devon": 7001, "dee": 7015}
	c.setMembers(map[int64]string{
		// nina: absent (404)
		7012: glMember(7012, "blake", "blocked", 50),
		7013: glMember(7099, "ida", "active", 50),     // the answer names another id
		7014: glMember(7014, "someone", "active", 50), // another username
		7015: glMember(7015, "dee", "deactivated", 40),
		7001: glMember(7001, "devon", "active", 30),
	})
	c.glC = []cmdComment{
		{11, "nina", "/orch review", false},
		{12, "blake", "/orch review", false},
		{13, "ida", "/orch revise x", false},
		{14, "una", "/orch review", false},
		{15, "dee", "/orch review", false},
		{16, "devon", "/orch review", false},
	}
	c.wantList(c.listArgs("glproj", 7), `{"commands":[{"comment_id":16,"author":"devon","reviewer":"","command":"review"}],`+revHeadJSON+`}`)
	_, raw := c.list(c.listArgs("glproj", 7))
	c.noLeak(raw, "nina", "blake", "someone", "7099", "7012")
}

// (e) a failed or odd lookup skips that comment only; the answer is fine.
func TestListCommandsGitLabMemberLookupErrors(t *testing.T) {
	c := newMemberCmd(t, []string{}, nil, 30, 0)
	c.glIDs = map[string]int64{"fivexx": 7101, "nojson": 7102, "nolevel": 7103, "alist": 7104, "strlevel": 7105, "devon": 7001, "nouser": 7106}
	c.setMembers(map[int64]string{
		7101: glMember(7101, "fivexx", "active", 50),
		7102: "not json " + c3Canary,
		7103: `{"id":7103,"username":"nolevel","state":"active"}`,
		7104: `[` + glMember(7104, "alist", "active", 50) + `]`,
		7105: `{"id":7105,"username":"strlevel","state":"active","access_level":"30"}`,
		7106: `{"id":7106,"state":"active","access_level":50}`,
		7001: glMember(7001, "devon", "active", 30),
	})
	c.gl.mu.Lock()
	c.gl.fail["GET /api/v4/projects/21/members/all/7101"] = 502
	c.gl.mu.Unlock()
	c.glC = []cmdComment{
		{11, "devon", "/orch review", false},
		{12, "fivexx", "/orch review", false},
		{13, "nojson", "/orch review", false},
		{14, "nolevel", "/orch review", false},
		{15, "alist", "/orch review", false},
		{16, "strlevel", "/orch review", false},
		{17, "nouser", "/orch review", false},
	}
	c.wantList(c.listArgs("glproj", 7), `{"commands":[{"comment_id":11,"author":"devon","reviewer":"","command":"review"}],`+revHeadJSON+`}`)
	if n := strings.Count(c.logs.String(), memberCheckFailedLog); n != 6 {
		t.Fatalf("log lines %d: %s", n, c.logs.String())
	}
	c.noLeak(c.logs.String(), "7101", "7102", "fivexx", "nojson", "strlevel")
}

// (f) an author of an explicit list needs no lookup.
func TestListCommandsGitLabMemberExplicitListFirst(t *testing.T) {
	c := newMemberCmd(t, []string{"carol"}, []string{"dave"}, 30, 30)
	c.glIDs = map[string]int64{"carol": 7021, "dave": 7022}
	c.setMembers(map[int64]string{7021: glMember(7021, "carol", "active", 50), 7022: glMember(7022, "dave", "active", 50)})
	secret := "ghp_" + strings.Repeat("A1b2", 6)
	c.glC = []cmdComment{
		{11, "carol", "/orch review", false},
		{12, "dave", "/orch revise 네", false},
		{13, "dave", "/orch revise use " + secret, false}, // explicit, secret: skipped without a lookup
	}
	c.wantList(c.listArgs("glproj", 7), `{"commands":[{"comment_id":12,"author":"dave","reviewer":"","command":"revise","instruction":"네"},`+
		`{"comment_id":11,"author":"carol","reviewer":"","command":"review"}],`+revHeadJSON+`}`)
	if got := c.memberLookups(); len(got) != 0 {
		t.Fatalf("explicit authors looked up: %v", got)
	}
}

// (g) one lookup per author per call, at most ten per call.
func TestListCommandsGitLabMemberLookupOnceAndCap(t *testing.T) {
	c := newMemberCmd(t, []string{}, nil, 30, 30)
	c.glIDs = map[string]int64{"devon": 7001}
	c.setMembers(map[int64]string{7001: glMember(7001, "devon", "active", 30)})
	c.glC = []cmdComment{
		{11, "devon", "/orch review", false}, {12, "devon", "/orch review codex", false},
		{13, "devon", "/orch revise 하나", false}, {14, "devon", "/orch revise 둘", false},
	}
	c.wantList(c.listArgs("glproj", 7), `{"commands":[`+
		`{"comment_id":14,"author":"devon","reviewer":"","command":"revise","instruction":"둘"},{"comment_id":13,"author":"devon","reviewer":"","command":"revise","instruction":"하나"},`+
		`{"comment_id":12,"author":"devon","reviewer":"codex","command":"review"},{"comment_id":11,"author":"devon","reviewer":"","command":"review"}],`+revHeadJSON+`}`)
	if got := c.memberLookups(); len(got) != 1 {
		t.Fatalf("lookups %v", got)
	}
	// the next call reads again (nothing is kept between calls)
	c.wantList(c.listArgs("glproj", 7), `{"commands":[`+
		`{"comment_id":14,"author":"devon","reviewer":"","command":"revise","instruction":"둘"},{"comment_id":13,"author":"devon","reviewer":"","command":"revise","instruction":"하나"},`+
		`{"comment_id":12,"author":"devon","reviewer":"codex","command":"review"},{"comment_id":11,"author":"devon","reviewer":"","command":"review"}],`+revHeadJSON+`}`)
	if got := c.memberLookups(); len(got) != 2 {
		t.Fatalf("lookups after two calls %v", got)
	}

	// eleven authors: ten non-members (newest), then a Developer: the cap
	// leaves the Developer unread; an explicit author still counts.
	c = newMemberCmd(t, []string{"carol"}, nil, 30, 0)
	c.glIDs = map[string]int64{"carol": 7020, "u11": 7211}
	c.setMembers(map[int64]string{7211: glMember(7211, "u11", "active", 50)})
	c.glC = []cmdComment{{1, "carol", "/orch review", false}, {2, "u11", "/orch review", false}}
	for i := int64(1); i <= 10; i++ {
		u := fmt.Sprintf("u%02d", i)
		c.glIDs[u] = 7200 + i
		c.glC = append(c.glC, cmdComment{2 + i, u, "/orch review", false})
	}
	c.wantList(c.listArgs("glproj", 7), `{"commands":[{"comment_id":1,"author":"carol","reviewer":"","command":"review"}],`+revHeadJSON+`}`)
	got := c.memberLookups()
	if len(got) != 10 {
		t.Fatalf("lookups %d: %v", len(got), got)
	}
	for _, l := range got {
		if strings.HasSuffix(l, "/7211") {
			t.Fatal("the eleventh author was looked up")
		}
	}
}

// (h) a comment whose line is not a command is never looked up; (j) neither is
// anyone while the rule is off; nor an author without a positive id.
func TestListCommandsGitLabMemberNoLookup(t *testing.T) {
	c := newMemberCmd(t, []string{}, nil, 30, 30)
	c.glIDs = map[string]int64{"devon": 7001, "zed": 0, "neg": -5}
	c.setMembers(map[int64]string{7001: glMember(7001, "devon", "active", 50)})
	c.glC = []cmdComment{
		{11, "devon", "/orch review gpt", false},
		{12, "devon", "```\n/orch review\n```", false},
		{13, "devon", "please /orch review", false},
		{14, "devon", "> /orch revise x", false},
		{15, "devon", "/orch review", true}, // a system note
		{16, "zed", "/orch review", false},
		{17, "neg", "/orch review", false},
		{18, "nobody", "/orch review", false}, // no author id at all
	}
	c.wantList(c.listArgs("glproj", 7), `{"commands":[],`+revHeadJSON+`}`)
	if got := c.memberLookups(); len(got) != 0 {
		t.Fatalf("lookups %v", got)
	}

	for name, lv := range map[string][2]int{"absent": {0, 0}, "review only": {30, 0}} {
		c = newMemberCmd(t, []string{"carol"}, nil, lv[0], lv[1])
		c.glIDs = map[string]int64{"devon": 7001, "carol": 7020}
		c.setMembers(map[int64]string{7001: glMember(7001, "devon", "active", 50)})
		c.glC = []cmdComment{{11, "carol", "/orch review", false}, {12, "devon", "/orch revise 해 주세요", false}}
		if lv[0] == 0 {
			c.glC = append(c.glC, cmdComment{13, "devon", "/orch review", false})
		}
		c.wantList(c.listArgs("glproj", 7), `{"commands":[{"comment_id":11,"author":"carol","reviewer":"","command":"review"}],`+revHeadJSON+`}`)
		if got := c.memberLookups(); len(got) != 0 {
			t.Fatalf("%s: lookups %v", name, got)
		}
	}
}

// (i) a member's revise instruction still goes through the secret scan.
func TestListCommandsGitLabMemberReviseSecretSkipped(t *testing.T) {
	c := newMemberCmd(t, []string{}, nil, 0, 30)
	c.glIDs = map[string]int64{"devon": 7001}
	c.setMembers(map[int64]string{7001: glMember(7001, "devon", "active", 40)})
	secret := "ghp_" + strings.Repeat("A1b2", 6)
	c.glC = []cmdComment{
		{11, "devon", "/orch revise use token " + secret, false},
		{12, "devon", "/orch revise api_key=Abcdef0123456789xyz please", false},
		{13, "devon", "/orch revise 평범한 지시", false},
	}
	c.wantList(c.listArgs("glproj", 7), `{"commands":[{"comment_id":13,"author":"devon","reviewer":"","command":"revise","instruction":"평범한 지시"}],`+revHeadJSON+`}`)
	_, raw := c.list(c.listArgs("glproj", 7))
	c.noLeak(raw, secret, "Abcdef0123456789xyz")
}

// (k) GitHub: the levels change nothing, GitLab is never asked.
func TestListCommandsMemberRuleNotOnGitHub(t *testing.T) {
	c := newMemberCmd(t, []string{"alice"}, nil, 10, 10)
	c.ghC = []cmdComment{{1, "alice", "/orch review", false}, {2, "bob", "/orch review", false}, {3, "bob", "/orch revise x", false}}
	c.wantList(c.listArgs("webapp-local", 41), `{"commands":[{"comment_id":1,"author":"alice","reviewer":"","command":"review"}],`+revHeadJSON+`}`)
	if c.gl.hits() != 0 {
		t.Fatalf("GitLab was asked: %v", c.gl.trace())
	}
	if _, ok := any(&GitHubAPI{}).(memberAccessProvider); ok {
		t.Fatal("the GitHub client has a member lookup")
	}
	if _, ok := any(gitlabRepoProvider{}).(memberAccessProvider); !ok {
		t.Fatal("the GitLab provider has no member lookup")
	}
}

// MemberAccess refuses before any request without a live project id or a
// positive user id.
func TestGitLabMemberAccessInputs(t *testing.T) {
	c := newC3(t)
	a := glSharedAPI(t, c)
	ctx := context.Background()
	for _, x := range []struct {
		repo RepoInfo
		uid  int64
	}{
		{RepoInfo{Path: "team/exist", ID: 21}, 7001},
		{RepoInfo{Path: "team/exist", ID: 21, liveID: 21}, 0},
		{RepoInfo{Path: "team/exist", ID: 21, liveID: 21}, -1},
		{RepoInfo{Path: "team/exist", liveID: -3}, 7001},
	} {
		if _, _, _, err := a.MemberAccess(ctx, x.repo, x.uid); err != ErrBadInput {
			t.Fatalf("%+v %d: %v", x.repo, x.uid, err)
		}
	}
	c.noGLHits("member lookups with bad inputs")
	c.gl.mu.Lock()
	c.gl.members = map[int64]string{7001: glMember(7001, "devon", "active", 30)}
	c.gl.mu.Unlock()
	lv, user, found, err := a.MemberAccess(ctx, RepoInfo{Path: "team/exist", ID: 21, liveID: 21}, 7001)
	if err != nil || !found || lv != 30 || user != "devon" {
		t.Fatalf("member: %d %q %v %v", lv, user, found, err)
	}
	if _, _, found, err := a.MemberAccess(ctx, RepoInfo{Path: "team/exist", ID: 21, liveID: 21}, 7002); err != nil || found {
		t.Fatalf("404: %v %v", found, err)
	}
}

// M-D5: exactly one new row, in its own table; the older tables are unchanged.
func TestGitLabMemberRowsExact(t *testing.T) {
	want := []string{"GET ^/api/v4/projects/" + reID + "/members/all/" + reID + "$ q="}
	if got := rowStrings(gitlabMemberRows); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("member rows\n%v\nwant\n%v", got, want)
	}
	if len(allowlist) != 9 || len(gitlabDeleteRows) != 3 || len(gitlabMRRows) != 2 || len(gitlabReviewRows) != 2 || len(gitlabSharedKeyRows) != 3 {
		t.Fatal("an older GitLab table changed")
	}
	if !allowed("GET", "/api/v4/projects/21/members/all/7001", nil) {
		t.Fatal("the member row is refused")
	}
	c := newC3(t)
	a := glSharedAPI(t, c)
	for _, x := range []struct{ m, p, q string }{
		{"GET", "/api/v4/projects/21/members", ""}, {"GET", "/api/v4/projects/21/members/all", ""},
		{"GET", "/api/v4/projects/21/members/all", "per_page=100&page=1"}, {"GET", "/api/v4/projects/21/members/7001", ""},
		{"GET", "/api/v4/projects/21/members/all/7001", "x=1"}, {"GET", "/api/v4/projects/21/members/all/7001", "per_page=100&page=1"},
		{"GET", "/api/v4/projects/21/members/all/7001/", ""}, {"GET", "/api/v4/projects/21/members/all/..%2F7001", ""},
		{"GET", "/api/v4/projects/21/members/all/devon", ""}, {"GET", "/api/v4/projects/team%2Fexist/members/all/7001", ""},
		{"GET", "/api/v4/groups/7/members/all/7001", ""}, {"GET", "/api/v4/groups/team/members/all/7001", ""},
		{"GET", "/api/v4/groups/7/members", ""}, {"GET", "/api/v4/projects/21/members/all/1234567890123456789", ""},
		{"POST", "/api/v4/projects/21/members", ""}, {"POST", "/api/v4/projects/21/members/all/7001", ""},
		{"PUT", "/api/v4/projects/21/members/all/7001", ""}, {"PUT", "/api/v4/projects/21/members/7001", ""},
		{"DELETE", "/api/v4/projects/21/members/7001", ""}, {"DELETE", "/api/v4/projects/21/members/all/7001", ""},
		{"GET", "/api/v4/users/7001", ""},
	} {
		q, _ := url.ParseQuery(x.q)
		if _, err := a.do(context.Background(), x.m, x.p, q, nil, 200); ErrCode(err) != CodeNotAllowlisted {
			t.Errorf("%s %s?%s: %v", x.m, x.p, x.q, err)
		}
	}
	c.noGLHits("off-list member requests handed to the sender")
}
