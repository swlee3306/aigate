package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

// docs/54 (R-D2, R-D3): list_provider_repos, the read-only list of the
// repositories a provider's token can see, and its two allowed request rows.

// ---------- R-D3: the two read rows ----------

func TestRepoListRowsExact(t *testing.T) {
	if got, want := rowStrings(gitlabRepoListRows), []string{"GET ^/api/v4/projects$ q=simple,order_by,sort,per_page,page,search"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("GitLab repo list rows:\n%v\nwant\n%v", got, want)
	}
	if got, want := rowStrings(githubRepoListRows), []string{"GET ^/user/repos$ q=per_page,sort,affiliation,page"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("GitHub repo list rows:\n%v\nwant\n%v", got, want)
	}
	// every older table is unchanged in size (their contents are pinned by
	// their own tests)
	if len(allowlist) != 9 || len(gitlabDeleteRows) != 3 || len(gitlabMRRows) != 2 || len(gitlabReviewRows) != 2 || len(gitlabSharedKeyRows) != 3 ||
		len(gitlabMemberRows) != 1 || len(gitlabGroupRows) != 3 {
		t.Fatal("a GitLab table changed")
	}
	if len(githubAllowlist) != 9 || len(githubDeleteRows) != 3 || len(githubMRRows) != 2 || len(githubReviewRows) != 2 {
		t.Fatal("a GitHub table changed")
	}
	q := func(s string) url.Values { v, _ := url.ParseQuery(s); return v }
	const glBase = "simple=true&order_by=path&sort=asc&per_page=50"
	for _, tc := range []struct {
		m, p, q string
		want    bool
	}{
		{"GET", "/api/v4/projects", glBase + "&page=1", true},
		{"GET", "/api/v4/projects", glBase + "&page=50", true},
		{"GET", "/api/v4/projects", glBase + "&page=2&search=team%2Fapp+x", true},
		{"GET", "/api/v4/projects", glBase + "&page=1&search=" + strings.Repeat("a", 100), true},
		// the bare list, a missing key, another value: refused
		{"GET", "/api/v4/projects", "", false},
		{"GET", "/api/v4/projects", "simple=true&order_by=path&sort=asc&page=1", false},
		{"GET", "/api/v4/projects", "order_by=path&sort=asc&per_page=50&page=1", false},
		{"GET", "/api/v4/projects", "simple=false&order_by=path&sort=asc&per_page=50&page=1", false},
		{"GET", "/api/v4/projects", "simple=true&order_by=id&sort=asc&per_page=50&page=1", false},
		{"GET", "/api/v4/projects", "simple=true&order_by=path&sort=desc&per_page=50&page=1", false},
		{"GET", "/api/v4/projects", "simple=true&order_by=path&sort=asc&per_page=100&page=1", false},
		{"GET", "/api/v4/projects", glBase + "&page=0", false},
		{"GET", "/api/v4/projects", glBase + "&page=51", false},
		{"GET", "/api/v4/projects", glBase + "&page=01", false},
		{"GET", "/api/v4/projects", glBase + "&page=1&page=2", false},
		{"GET", "/api/v4/projects", glBase + "&page=1&search=", false},
		{"GET", "/api/v4/projects", glBase + "&page=1&search=a&search=b", false},
		{"GET", "/api/v4/projects", glBase + "&page=1&search=a%26b", false},
		{"GET", "/api/v4/projects", glBase + "&page=1&search=" + strings.Repeat("a", 101), false},
		{"GET", "/api/v4/projects", glBase + "&page=1&search=%E2%80%AE", false},
		// no membership, owned, archived, statistics or with_* filter
		{"GET", "/api/v4/projects", glBase + "&page=1&membership=true", false},
		{"GET", "/api/v4/projects", glBase + "&page=1&owned=true", false},
		{"GET", "/api/v4/projects", glBase + "&page=1&archived=true", false},
		{"GET", "/api/v4/projects", glBase + "&page=1&statistics=true", false},
		{"GET", "/api/v4/projects", glBase + "&page=1&with_issues_enabled=true", false},
		{"GET", "/api/v4/projects", glBase + "&page=1&with_custom_attributes=true", false},
		{"GET", "/api/v4/projects", glBase + "&page=1&with_programming_language=go", false},
		{"GET", "/api/v4/projects", glBase + "&page=1&min_access_level=10", false},
		{"GET", "/api/v4/projects", glBase + "&page=1&visibility=public", false},
		{"GET", "/api/v4/projects", glBase + "&page=1&search_namespaces=true", false},
		{"GET", "/api/v4/projects", "membership=true", false},
		{"GET", "/api/v4/projects", "statistics=true", false},
		// no write on the path-less collection but the existing create (no query)
		{"POST", "/api/v4/projects", "", true},
		{"POST", "/api/v4/projects", glBase + "&page=1", false},
		{"PUT", "/api/v4/projects", "", false},
		{"PATCH", "/api/v4/projects", "", false},
		{"DELETE", "/api/v4/projects", "", false},
		{"DELETE", "/api/v4/projects", glBase + "&page=1", false},
		{"GET", "/api/v4/projects/", glBase + "&page=1", false},
		{"GET", "/api/v4/users/1/projects", glBase + "&page=1", false},
		{"GET", "/api/v4/groups/7/projects", glBase + "&page=1", false},
	} {
		if got := allowed(tc.m, tc.p, q(tc.q)); got != tc.want {
			t.Errorf("GitLab %s %s?%s: %v, want %v", tc.m, tc.p, tc.q, got, tc.want)
		}
	}
	const ghBase = "per_page=100&sort=full_name&affiliation=owner%2Ccollaborator%2Corganization_member"
	for _, tc := range []struct {
		m, p, q string
		want    bool
	}{
		{"GET", "/user/repos", ghBase + "&page=1", true},
		{"GET", "/user/repos", ghBase + "&page=5", true},
		{"GET", "/user/repos", "", false},
		{"GET", "/user/repos", ghBase + "&page=0", false},
		{"GET", "/user/repos", ghBase + "&page=6", false},
		{"GET", "/user/repos", ghBase + "&page=1&page=2", false},
		{"GET", "/user/repos", "per_page=100&sort=full_name&page=1", false},
		{"GET", "/user/repos", "per_page=50&sort=full_name&affiliation=owner%2Ccollaborator%2Corganization_member&page=1", false},
		{"GET", "/user/repos", "per_page=100&sort=updated&affiliation=owner%2Ccollaborator%2Corganization_member&page=1", false},
		{"GET", "/user/repos", "per_page=100&sort=full_name&affiliation=owner&page=1", false},
		{"GET", "/user/repos", ghBase + "&page=1&type=all", false},
		{"GET", "/user/repos", ghBase + "&page=1&visibility=all", false},
		{"GET", "/user/repos", ghBase + "&page=1&since=2020-01-01T00:00:00Z", false},
		{"GET", "/user/repos", ghBase + "&page=1&direction=asc", false},
		{"GET", "/user/repos", ghBase + "&page=1&access_token=x", false},
		// the create row stays as it was (no query); nothing else on user/repos
		{"POST", "/user/repos", "", true},
		{"POST", "/user/repos", ghBase + "&page=1", false},
		{"PUT", "/user/repos", "", false},
		{"PATCH", "/user/repos", "", false},
		{"DELETE", "/user/repos", "", false},
		{"GET", "/user/repos/x", ghBase + "&page=1", false},
		{"GET", "/user/repos/", ghBase + "&page=1", false},
		{"GET", "/users/alice/repos", ghBase + "&page=1", false},
		{"GET", "/orgs/acme/repos", ghBase + "&page=1", false},
		{"GET", "/repositories", "", false},
	} {
		if got := githubAllowed(tc.m, tc.p, q(tc.q)); got != tc.want {
			t.Errorf("GitHub %s %s?%s: %v, want %v", tc.m, tc.p, tc.q, got, tc.want)
		}
	}
}

// An off-list repository list never reaches the network, and the refusal
// comes before the token is read.
func TestRepoListOffListNeverSent(t *testing.T) {
	gl := newFakeGL(t)
	a := apiFor(t, gl, apiTokens(t), nil)
	for _, q := range []string{"", "membership=true", "owned=true", "statistics=true", "with_issues_enabled=true",
		"simple=true&order_by=path&sort=asc&per_page=50&page=1&archived=false"} {
		v, _ := url.ParseQuery(q)
		if _, err := a.do(context.Background(), "GET", "/api/v4/projects", v, nil, 200); ErrCode(err) != CodeNotAllowlisted {
			t.Errorf("GitLab ?%s: %v", q, err)
		}
	}
	for _, m := range []string{"PUT", "DELETE", "PATCH"} {
		if _, err := a.do(context.Background(), m, "/api/v4/projects", nil, nil, 200); ErrCode(err) != CodeNotAllowlisted {
			t.Errorf("GitLab %s: %v", m, err)
		}
	}
	if gl.hits() != 0 {
		t.Fatalf("reached GitLab: %v", gl.recorded())
	}
	gh := newFakeGH(t)
	g := ghFor(t, gh, ghTokens(t), nil)
	for _, q := range []string{"", "type=all", "visibility=all&per_page=100&page=1", "per_page=100&sort=full_name&affiliation=owner&page=1"} {
		v, _ := url.ParseQuery(q)
		if _, err := g.do(context.Background(), "GET", "/user/repos", v, nil, 200); ErrCode(err) != CodeNotAllowlisted {
			t.Errorf("GitHub ?%s: %v", q, err)
		}
	}
	for _, m := range []string{"PUT", "DELETE", "PATCH"} {
		if _, err := g.do(context.Background(), m, "/user/repos", nil, nil, 200); ErrCode(err) != CodeNotAllowlisted {
			t.Errorf("GitHub %s: %v", m, err)
		}
	}
	if gh.hits() != 0 {
		t.Fatalf("reached GitHub: %v", gh.recorded())
	}
}

// ---------- R-D2: list_provider_repos ----------

func listRepos(t *testing.T, w *wenv, provider, search string, page int) string {
	t.Helper()
	res, e := w.do("list_provider_repos", map[string]any{"provider": provider, "search": search, "page": page})
	if e != nil {
		t.Fatalf("list_provider_repos %s %q %d: %s", provider, search, page, e.Code)
	}
	return wireJSON(t, res)
}

func TestListProviderReposArgs(t *testing.T) {
	c := newC3(t)
	for _, raw := range []string{`{}`, `[]`, `{"provider":"gl","page":1}`, `{"provider":"gl","search":""}`, `{"search":"","page":1}`,
		`{"provider":"gl","search":"","page":1,"x":1}`, `{"provider":"GL","search":"","page":1}`, `{"provider":7,"search":"","page":1}`,
		`{"provider":"gl","search":7,"page":1}`, `{"provider":"gl","search":null,"page":1}`, `{"provider":"gl","search":"","page":"1"}`,
		`{"provider":"gl","search":"","page":1.5}`, `{"provider":"gl","search":"","page":0}`, `{"provider":"gl","search":"","page":51}`,
		`{"provider":"gl","search":"","page":-1}`, `{"provider":"gl","search":"","page":1,"page":2}`,
		`{"provider":"gl","search":"a&b","page":1}`, `{"provider":"gl","search":"a=b","page":1}`, `{"provider":"gl","search":"a%2F","page":1}`,
		`{"provider":"gl","search":"a+b","page":1}`, `{"provider":"gl","search":"a\nb","page":1}`, `{"provider":"gl","search":"한글","page":1}`,
		`{"provider":"gl","search":"‮a","page":1}`, `{"provider":"gl","search":"` + strings.Repeat("a", 101) + `","page":1}`,
		`{"provider":"gl","search":"","page":1,"token":"x"}`} {
		if _, e := c.s.Handlers["list_provider_repos"](t.Context(), json.RawMessage(raw)); codeOf(e) != "bad_request" {
			t.Errorf("%s: %v", raw, codeOf(e))
		}
	}
	c.wantCode("list_provider_repos", map[string]any{"provider": "ghost", "search": "", "page": 1}, "provider_unknown")
	c.noGLHits("refused lists")
	// a provider failure fails the list (nothing partial), nothing it said is kept
	for st, code := range map[int]string{500: "provider_unreachable", 502: "provider_unreachable", 429: "provider_unreachable", 302: "provider_unreachable",
		401: "gitlab_refused", 403: "gitlab_refused", 404: "gitlab_refused", 400: "gitlab_refused"} {
		c.gl.fail["GET /api/v4/projects"] = st
		c.wantCode("list_provider_repos", map[string]any{"provider": "gl", "search": "", "page": 1}, code)
	}
	if strings.Contains(c.logs.String(), c3Canary) || strings.Contains(c.logs.String(), "REFLECT") {
		t.Fatalf("logs %q", c.logs.String())
	}
	// a token that is gone: nothing is sent
	c = newC3(t)
	if err := c.s.Tokens.Delete("gl-admin"); err != nil {
		t.Fatal(err)
	}
	c.wantCode("list_provider_repos", map[string]any{"provider": "gl", "search": "", "page": 1}, "token_ref_unknown")
	c.noGLHits("no token")
}

func TestListProviderReposGitLab(t *testing.T) {
	c := newC3(t)
	c.gl.projPaths = []string{"team/app", "team/sub/tool", "other/thing", "team/exist"}
	c.addRemoteProject("app-one", "team/app")      // exact: added
	c.addRemoteProject("tool-up", "Team/Sub/Tool") // GitLab compares exactly: not this repository
	got := listRepos(t, c.wenv, "gl", "", 1)
	want := `{"has_more":false,"page":1,"provider":"gl","repos":[` +
		`{"path":"team/app","name":"app","id":1000,"private":null,"archived":null,"added":true,"project":"app-one"},` +
		`{"path":"team/sub/tool","name":"tool","id":1001,"private":null,"archived":null,"added":false,"project":""},` +
		`{"path":"other/thing","name":"thing","id":1002,"private":null,"archived":null,"added":false,"project":""},` +
		`{"path":"team/exist","name":"exist","id":1003,"private":null,"archived":null,"added":false,"project":""}` +
		`],"truncated":false}`
	if got != want {
		t.Fatalf("list\n%s\nwant\n%s", got, want)
	}
	// exactly the documented query: no search key when the search is empty
	reqs := c.gl.all()
	if len(reqs) != 1 || reqs[0].Method != "GET" {
		t.Fatalf("requests %+v", reqs)
	}
	u, _ := url.Parse(reqs[0].URI)
	wantQ := url.Values{"simple": {"true"}, "order_by": {"path"}, "sort": {"asc"}, "per_page": {"50"}, "page": {"1"}}
	if u.Path != "/api/v4/projects" || !reflect.DeepEqual(u.Query(), wantQ) {
		t.Fatalf("request %s", reqs[0].URI)
	}
	// a search is sent URL-encoded, as the search key, with the asked page
	got = listRepos(t, c.wenv, "gl", "team/sub t", 2)
	reqs = c.gl.all()
	u, _ = url.Parse(reqs[len(reqs)-1].URI)
	wantQ.Set("page", "2")
	wantQ.Set("search", "team/sub t")
	if !reflect.DeepEqual(u.Query(), wantQ) || strings.Contains(u.RawQuery, " ") || strings.Contains(u.RawQuery, "/") {
		t.Fatalf("search request %s", reqs[len(reqs)-1].URI)
	}
	if got != `{"has_more":false,"page":2,"provider":"gl","repos":[],"truncated":false}` {
		t.Fatalf("page 2: %s", got)
	}
	// no secret, description, unlisted field or search text in the answer or the logs
	all := listRepos(t, c.wenv, "gl", "team", 1)
	for _, leak := range []string{c3Canary, "description", "visibility", "web_url", "REFLECT"} {
		if strings.Contains(all, leak) || strings.Contains(c.logs.String(), leak) {
			t.Errorf("leak %q", leak)
		}
	}
	if strings.Contains(c.logs.String(), "team/sub t") {
		t.Error("the search text was logged")
	}
	// reads only: nothing written anywhere
	before := c.regFile()
	listRepos(t, c.wenv, "gl", "", 1)
	if len(c.gl.writes()) != 0 || string(before) != string(c.regFile()) {
		t.Fatal("the list wrote something")
	}
}

func TestListProviderReposGitLabPagesAndSkips(t *testing.T) {
	c := newC3(t)
	for i := 0; i < 120; i++ {
		c.gl.projPaths = append(c.gl.projPaths, fmt.Sprintf("team/p%03d", i))
	}
	var m struct {
		Repos     []map[string]any `json:"repos"`
		Page      int              `json:"page"`
		HasMore   bool             `json:"has_more"`
		Truncated bool             `json:"truncated"`
	}
	for page, want := range map[int]struct {
		n    int
		more bool
	}{1: {50, true}, 2: {50, true}, 3: {20, false}, 4: {0, false}} {
		json.Unmarshal([]byte(listRepos(t, c.wenv, "gl", "", page)), &m)
		if len(m.Repos) != want.n || m.HasMore != want.more || m.Page != page || m.Truncated {
			t.Fatalf("page %d: %d rows, has_more %v, truncated %v", page, len(m.Repos), m.HasMore, m.Truncated)
		}
	}
	if c.gl.hits() != 4 {
		t.Fatalf("one request per page: %d", c.gl.hits())
	}
	// entries outside our path rules, without a required field, of the wrong
	// shape or with a hostile name are skipped and the list says so
	c = newC3(t)
	c.gl.projList = []string{
		`{"id":5,"name":"Ok App","path_with_namespace":"team/ok"}`,
		`{"id":6,"name":"Bad","path_with_namespace":"Team/Bad_Path"}`,
		`{"id":7,"name":"deep","path_with_namespace":"a1/b2/c3/d4/e5/f6"}`,
		`{"id":8,"name":"top","path_with_namespace":"top"}`,
		`{"id":0,"name":"zero","path_with_namespace":"team/zero"}`,
		`{"name":"noid","path_with_namespace":"team/noid"}`,
		`{"id":9,"path_with_namespace":"team/noname"}`,
		`{"id":10,"name":"nopath"}`,
		`{"id":"11","name":"strid","path_with_namespace":"team/strid"}`,
		`{"id":12,"name":"a‮b","path_with_namespace":"team/bidi"}`,
		`{"id":13,"name":"","path_with_namespace":"team/empty"}`,
		`{"id":14,"name":"dots","path_with_namespace":"team/../x"}`,
		`"team/str"`,
		`null`,
		`{"id":15,"name":"Second Ok","path_with_namespace":"team/ok2","private":true,"archived":true,"owner":{"token":"` + c3Canary + `"}}`,
	}
	got := listRepos(t, c.wenv, "gl", "", 1)
	if got != `{"has_more":false,"page":1,"provider":"gl","repos":[`+
		`{"path":"team/ok","name":"Ok App","id":5,"private":null,"archived":null,"added":false,"project":""},`+
		`{"path":"team/ok2","name":"Second Ok","id":15,"private":null,"archived":null,"added":false,"project":""}`+
		`],"truncated":true}` {
		t.Fatalf("skipped: %s", got)
	}
	// a body that is not a list, or more entries than asked, fails the whole list
	for _, body := range []string{`{"message":"` + c3Canary + `"}`, `[`, ``} {
		c = newC3(t)
		c.gl.override = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/api/v4/projects" {
				fmt.Fprint(w, body)
				return true
			}
			return false
		}
		c.wantCode("list_provider_repos", map[string]any{"provider": "gl", "search": "", "page": 1}, "gitlab_refused")
	}
	c = newC3(t)
	for i := 0; i < 51; i++ {
		c.gl.projList = append(c.gl.projList, fmt.Sprintf(`{"id":%d,"name":"n","path_with_namespace":"team/p%03d"}`, i+1, i))
	}
	c.gl.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/api/v4/projects" {
			fmt.Fprint(w, "["+strings.Join(c.gl.projList, ",")+"]") // GitLab ignored per_page
			return true
		}
		return false
	}
	c.wantCode("list_provider_repos", map[string]any{"provider": "gl", "search": "", "page": 1}, "gitlab_refused")
}

// ghRepoEntry is one raw entry of the fake GitHub's /user/repos.
func ghRepoEntry(id int, full string, private, archived bool) string {
	return fmt.Sprintf(`{"id":%d,"name":%q,"full_name":%q,"private":%v,"archived":%v,"description":"%s","owner":{"login":"x"},"permissions":{"admin":true},"clone_url":"x"}`,
		id, full[strings.Index(full, "/")+1:], full, private, archived, ghCanary)
}

func TestListProviderReposGitHub(t *testing.T) {
	e := newE3(t)
	e.gh.userRepos = []string{ghRepoEntry(1, "alice/App", true, false), ghRepoEntry(2, "Acme-Org/tools", false, true), ghRepoEntry(3, "bob/shared", false, false)}
	e.ownLinked("app-one", "gh", "ALICE/app") // GitHub compares case-insensitively: added
	e.ownLinked("tools-gl", "gl", "Acme-Org/tools")
	got := listRepos(t, e.wenv, "gh", "", 1)
	want := `{"has_more":false,"page":1,"provider":"gh","repos":[` +
		`{"path":"alice/App","name":"App","id":1,"private":true,"archived":false,"added":true,"project":"app-one"},` +
		`{"path":"Acme-Org/tools","name":"tools","id":2,"private":false,"archived":true,"added":false,"project":""},` +
		`{"path":"bob/shared","name":"shared","id":3,"private":false,"archived":false,"added":false,"project":""}` +
		`],"truncated":false}`
	if got != want {
		t.Fatalf("list\n%s\nwant\n%s", got, want)
	}
	tr := e.gh.recorded()
	if len(tr) != 1 {
		t.Fatalf("requests %v", tr)
	}
	_, uri, _ := strings.Cut(tr[0], " ")
	u, _ := url.Parse(uri)
	wantQ := url.Values{"per_page": {"100"}, "sort": {"full_name"}, "affiliation": {"owner,collaborator,organization_member"}, "page": {"1"}}
	if u.Path != "/user/repos" || !reflect.DeepEqual(u.Query(), wantQ) {
		t.Fatalf("request %s", tr[0])
	}
	// the search is never sent to GitHub: it filters full_name, case-insensitively
	got = listRepos(t, e.wenv, "gh", "ACME", 1)
	if !strings.Contains(got, `"path":"Acme-Org/tools"`) || strings.Contains(got, "alice/App") || strings.Contains(got, "bob/shared") {
		t.Fatalf("search: %s", got)
	}
	for _, r := range e.gh.recorded() {
		if strings.Contains(strings.ToLower(r), "acme") || strings.Contains(r, "search") {
			t.Fatalf("the search reached GitHub: %s", r)
		}
	}
	for _, leak := range []string{ghCanary, "description", "permissions", "clone_url", "owner", "REFLECT"} {
		if strings.Contains(got, leak) || strings.Contains(e.logs.String(), leak) {
			t.Errorf("leak %q", leak)
		}
	}
	if len(e.ghWrites()) != 0 {
		t.Fatal("the list wrote to GitHub")
	}
}

func TestListProviderReposGitHubPagesCapAndSkips(t *testing.T) {
	e := newE3(t)
	// 230 repositories: three requests (100, 100, 30); every tenth matches "x"
	for i := 0; i < 230; i++ {
		name := fmt.Sprintf("alice/r%03d", i)
		if i%10 == 0 {
			name = fmt.Sprintf("alice/X%03d", i)
		}
		e.gh.userRepos = append(e.gh.userRepos, ghRepoEntry(i+1, name, true, false))
	}
	var m struct {
		Repos     []map[string]any `json:"repos"`
		HasMore   bool             `json:"has_more"`
		Truncated bool             `json:"truncated"`
	}
	json.Unmarshal([]byte(listRepos(t, e.wenv, "gh", "", 1)), &m)
	if len(m.Repos) != 50 || !m.HasMore || m.Truncated || m.Repos[0]["path"] != "alice/X000" || m.Repos[49]["path"] != "alice/r049" {
		t.Fatalf("page 1: %d %v %v %v", len(m.Repos), m.HasMore, m.Truncated, m.Repos[0]["path"])
	}
	if n := len(e.gh.recorded()); n != 3 {
		t.Fatalf("pages read: %d", n)
	}
	json.Unmarshal([]byte(listRepos(t, e.wenv, "gh", "", 5)), &m)
	if len(m.Repos) != 30 || m.HasMore || m.Repos[0]["path"] != "alice/X200" {
		t.Fatalf("page 5: %d %v", len(m.Repos), m.HasMore)
	}
	json.Unmarshal([]byte(listRepos(t, e.wenv, "gh", "", 6)), &m)
	if len(m.Repos) != 0 || m.HasMore {
		t.Fatalf("page 6: %d %v", len(m.Repos), m.HasMore)
	}
	json.Unmarshal([]byte(listRepos(t, e.wenv, "gh", "x", 1)), &m)
	if len(m.Repos) != 23 || m.HasMore || m.Repos[22]["path"] != "alice/X220" {
		t.Fatalf("search x: %d %v", len(m.Repos), m.HasMore)
	}
	// five full pages: the cap (never a sixth request), truncated
	e = newE3(t)
	for i := 0; i < 600; i++ {
		e.gh.userRepos = append(e.gh.userRepos, ghRepoEntry(i+1, fmt.Sprintf("alice/r%03d", i), false, false))
	}
	json.Unmarshal([]byte(listRepos(t, e.wenv, "gh", "", 10)), &m)
	if len(m.Repos) != 50 || m.HasMore || !m.Truncated || m.Repos[49]["path"] != "alice/r499" {
		t.Fatalf("cap: %d %v %v", len(m.Repos), m.HasMore, m.Truncated)
	}
	for _, r := range e.gh.recorded() {
		if strings.Contains(r, "page=6") {
			t.Fatalf("a sixth page was read: %s", r)
		}
	}
	if n := len(e.gh.recorded()); n != 5 {
		t.Fatalf("pages read: %d", n)
	}
	// exactly 500 that end on a full fifth page: truncated too (GitHub may have more)
	e = newE3(t)
	for i := 0; i < 500; i++ {
		e.gh.userRepos = append(e.gh.userRepos, ghRepoEntry(i+1, fmt.Sprintf("alice/r%03d", i), false, false))
	}
	json.Unmarshal([]byte(listRepos(t, e.wenv, "gh", "", 1)), &m)
	if !m.Truncated {
		t.Fatal("a full fifth page must say truncated")
	}
	// skipped entries
	e = newE3(t)
	e.gh.userRepos = []string{
		ghRepoEntry(1, "alice/ok", false, false),
		ghRepoEntry(2, "alice/a.b/c", false, false),
		ghRepoEntry(3, "-bad/x", false, false),
		`{"id":4,"name":"np","full_name":"alice/np","archived":false}`,
		`{"id":5,"name":"na","full_name":"alice/na","private":false}`,
		`{"id":6,"name":"sp","full_name":"alice/sp","private":"yes","archived":false}`,
		`{"id":0,"name":"z","full_name":"alice/z","private":false,"archived":false}`,
		`{"name":"noid","full_name":"alice/noid","private":false,"archived":false}`,
		`{"id":7,"full_name":"alice/noname","private":false,"archived":false}`,
		`{"id":8,"name":"a\u0000b","full_name":"alice/nul","private":false,"archived":false}`,
		`7`,
		ghRepoEntry(9, "alice/ok2", true, true),
	}
	if got := listRepos(t, e.wenv, "gh", "", 1); got != `{"has_more":false,"page":1,"provider":"gh","repos":[`+
		`{"path":"alice/ok","name":"ok","id":1,"private":false,"archived":false,"added":false,"project":""},`+
		`{"path":"alice/ok2","name":"ok2","id":9,"private":true,"archived":true,"added":false,"project":""}`+
		`],"truncated":true}` {
		t.Fatalf("skipped: %s", got)
	}
	// provider failures
	for st, code := range map[int]string{401: "github_refused", 403: "github_refused", 404: "github_refused", 429: "provider_rate_limited",
		500: "provider_unreachable", 301: "provider_unreachable"} {
		e = newE3(t)
		e.gh.fail["GET /user/repos"] = st
		e.wantCode("list_provider_repos", map[string]any{"provider": "gh", "search": "", "page": 1}, code)
		if strings.Contains(e.logs.String(), ghCanary) || strings.Contains(e.logs.String(), "REFLECT") {
			t.Fatalf("logs %q", e.logs.String())
		}
	}
	e = newE3(t)
	e.gh.fail["GET /user/repos"] = 403
	e.gh.failHeader = map[string]string{"X-RateLimit-Remaining": "0"}
	e.wantCode("list_provider_repos", map[string]any{"provider": "gh", "search": "", "page": 1}, "provider_rate_limited")
	// a failure on a later page fails the whole list
	e = newE3(t)
	for i := 0; i < 150; i++ {
		e.gh.userRepos = append(e.gh.userRepos, ghRepoEntry(i+1, fmt.Sprintf("alice/r%03d", i), false, false))
	}
	e.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/user/repos" && r.URL.Query().Get("page") == "2" {
			w.WriteHeader(502)
			return true
		}
		return false
	}
	e.wantCode("list_provider_repos", map[string]any{"provider": "gh", "search": "", "page": 1}, "provider_unreachable")
	e = newE3(t)
	e.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/user/repos" {
			fmt.Fprint(w, `{"message":"`+ghCanary+`"}`)
			return true
		}
		return false
	}
	e.wantCode("list_provider_repos", map[string]any{"provider": "gh", "search": "", "page": 1}, "github_refused")
}

func TestListProviderReposRegistered(t *testing.T) {
	if defaultOpTimeouts["list_provider_repos"] != 60*time.Second {
		t.Fatalf("timeout %v", defaultOpTimeouts["list_provider_repos"])
	}
	c := newC3(t)
	if c.s.Handlers["list_provider_repos"] == nil {
		t.Fatal("not registered")
	}
	if _, ok := fixedMessages["list_provider_repos"]; ok {
		t.Fatal("an op name is not a code")
	}
}
