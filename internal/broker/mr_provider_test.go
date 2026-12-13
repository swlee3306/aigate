package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// W3d-1 (M1): create_mr through the registry provider. A project row that has
// BOTH a provider and a remote takes the provider path (GitHub PR or GitLab MR
// through the registry-era clients); every other row takes the legacy path,
// which is unchanged. The fakes are the E3 kit's (fake GitHub "gh" behind the
// /api/v3 front, fake GitLab "gl").

type mrpEnv struct {
	*e3env
	legacy *fakeGitLab // the legacy (broker.json) GitLab, recording
}

const (
	mrpGHRemote = "alice/webapp" // GitHub repository (id 31 at the fake)
	mrpGLRemote = "team/exist"   // GitLab project (id 21 at the fake)
)

// newMRP builds the kit. noGlobal removes broker.json's gitlab section.
func newMRP(t *testing.T, noGlobal bool) *mrpEnv {
	t.Helper()
	e := newE3Cfg(t, func(te *testEnv, t *testing.T) {
		te.set(t, []string{"limits", "create_mr_per_hour"}, 100)
		if noGlobal {
			te.set(t, []string{"gitlab"}, nil)
		}
	})
	e.gh.mu.Lock()
	e.gh.repos[mrpGHRemote] = mrpGHRemote
	e.gh.mu.Unlock()
	e.gl.mu.Lock()
	e.gl.existP[mrpGLRemote] = true
	e.gl.mu.Unlock()
	m := &mrpEnv{e3env: e, legacy: newFakeGitLab(t)}
	if e.s.Config.GitLab.Configured() {
		e.s.GitLab.BaseURL = m.legacy.URL
	}
	return m
}

func i64(v int64) *int64 { return &v }

// row registers local project id linked to remote at provider (provider "" = none).
func (m *mrpEnv) row(id, provider string, remote *RemoteLink) {
	m.t.Helper()
	var pp *string
	if provider != "" {
		pp = &provider
	}
	err := m.s.Registry.Update(func(r *Registry) error {
		r.Projects = append(r.Projects, Project{Origin: OriginUnknown, ID: id, Path: m.root + "/" + id, Kind: "registered", Provider: pp, Remote: remote})
		return nil
	})
	if err != nil {
		m.t.Fatal(err)
	}
}

func (m *mrpEnv) ghRow(id string) { m.row(id, "gh", &RemoteLink{Path: mrpGHRemote, ID: i64(31)}) }
func (m *mrpEnv) glRow(id string) { m.row(id, "gl", &RemoteLink{Path: mrpGLRemote, ID: i64(21)}) }

func (m *mrpEnv) mrArgs(id string) map[string]any {
	return map[string]any{
		"repo": m.root + "/" + id, "branch": "orch/12", "task": 12,
		"title_hint": "Add healthz endpoint", "summary": "Adds /healthz returning ok.",
		"actor": "user:alice", "verdict": "pass", "head": strings.Repeat("a", 40),
	}
}

func (m *mrpEnv) mr(args map[string]any) (map[string]any, *OpError) {
	m.t.Helper()
	res, oe := m.do("create_mr", args)
	if oe != nil {
		return nil, oe
	}
	b, _ := json.Marshal(res)
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		m.t.Fatal(err)
	}
	return out, nil
}

func (m *mrpEnv) mustMR(args map[string]any) map[string]any {
	m.t.Helper()
	out, oe := m.mr(args)
	if oe != nil {
		m.t.Fatalf("create_mr: %s", oe.Code)
	}
	return out
}

func (m *mrpEnv) wantMRCode(args map[string]any, code string) {
	m.t.Helper()
	_, oe := m.mr(args)
	if codeOf(oe) != code {
		m.t.Fatalf("create_mr: code %q, want %q", codeOf(oe), code)
	}
}

// ghReqs: every request the fake GitHub saw, as (method, path, query).
type seenReq struct {
	Method, Path string
	Query        url.Values
	RawQuery     string
	Body         map[string]any
}

func (m *mrpEnv) ghSeen() []seenReq {
	m.gh.mu.Lock()
	reqs := append([]string(nil), m.gh.reqs...)
	bodies := append([]string(nil), m.gh.bodies...)
	m.gh.mu.Unlock()
	var out []seenReq
	for i, r := range reqs {
		method, uri, _ := strings.Cut(r, " ")
		uri = strings.TrimPrefix(uri, "/api/v3")
		pth, rawq, _ := strings.Cut(uri, "?")
		q, _ := url.ParseQuery(rawq)
		var body map[string]any
		_ = json.Unmarshal([]byte(bodies[i]), &body)
		out = append(out, seenReq{method, pth, q, rawq, body})
	}
	return out
}

func (m *mrpEnv) glSeen() []seenReq {
	var out []seenReq
	for _, r := range m.gl.all() {
		pth, rawq, _ := strings.Cut(r.URI, "?")
		q, _ := url.ParseQuery(rawq)
		var body map[string]any
		_ = json.Unmarshal([]byte(r.Body), &body)
		out = append(out, seenReq{r.Method, pth, q, rawq, body})
	}
	return out
}

func shapes(rs []seenReq) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

func wantShapes(t *testing.T, what string, got []seenReq, want ...string) {
	t.Helper()
	g := shapes(got)
	if strings.Join(g, "\n") != strings.Join(want, "\n") {
		t.Fatalf("%s: requests\n%v\nwant\n%v", what, g, want)
	}
}

func (m *mrpEnv) noProviderHits(what string) {
	m.t.Helper()
	if n := m.gh.hits(); n != 0 {
		m.t.Fatalf("%s: %d request(s) reached GitHub: %v", what, n, m.gh.recorded())
	}
	if n := m.gl.hits(); n != 0 {
		m.t.Fatalf("%s: %d request(s) reached GitLab: %v", what, n, m.gl.trace())
	}
}

// ---------- branch (M-D1) ----------

func TestCreateMRUsesTheRegistryProviderWithoutGlobalGitLabConfig(t *testing.T) {
	m := newMRP(t, true)
	if m.s.Config.GitLab.Configured() {
		t.Fatal("control: the legacy gitlab section must be absent")
	}
	m.ghRow("webapp-local")
	m.glRow("glproj")
	out := m.mustMR(m.mrArgs("webapp-local"))
	ghProv, _ := m.s.Registry.ProviderByID("gh")
	ghURL := ghProv.BaseURL + "/" + mrpGHRemote + "/pull/41"
	if out["iid"] != float64(41) || out["created"] != true || out["url"] != ghURL {
		t.Fatalf("github result %v (want url %s)", out, ghURL)
	}
	out = m.mustMR(m.mrArgs("glproj"))
	glURL := m.gl.URL + "/" + mrpGLRemote + "/-/merge_requests/7"
	if out["iid"] != float64(7) || out["created"] != true || out["url"] != glURL {
		t.Fatalf("gitlab result %v", out)
	}
	if len(out) != 3 {
		t.Fatalf("response shape changed: %v", out)
	}
	// once more: the same MR/PR comes back, nothing new is made
	if out := m.mustMR(m.mrArgs("webapp-local")); out["created"] != false || out["iid"] != float64(41) {
		t.Fatalf("github again %v", out)
	}
	if out := m.mustMR(m.mrArgs("glproj")); out["created"] != false || out["iid"] != float64(7) {
		t.Fatalf("gitlab again %v", out)
	}
	if m.gh.prCount() != 1 || m.gl.mrCount() != 1 {
		t.Fatalf("made %d PRs and %d MRs", m.gh.prCount(), m.gl.mrCount())
	}
}

func TestCreateMRLegacyPathUnchanged(t *testing.T) {
	// no provider, no global config: repo_not_mapped, nothing is reached
	m := newMRP(t, true)
	m.row("plain", "", &RemoteLink{Path: "grp/x"})
	m.wantMRCode(m.mrArgs("plain"), "repo_not_mapped")
	m.noProviderHits("provider-less row without global config")
	if m.legacy.Hits() != 0 {
		t.Fatal("legacy GitLab reached")
	}

	// no provider, global config present: the legacy client, exactly as before
	g := newMRP(t, false)
	g.row("plain", "", &RemoteLink{Path: "grp/x"})
	out, oe := g.mr(g.mrArgs("plain"))
	if oe != nil || out["created"] != true || out["iid"] != float64(7) {
		t.Fatalf("legacy path: %v %v", out, codeOf(oe))
	}
	reqs := g.legacy.Reqs()
	if len(reqs) != 2 || reqs[0].Method != "GET" || reqs[0].Path != "/api/v4/projects/grp%2Fx/merge_requests" ||
		reqs[1].Method != "POST" || reqs[1].Path != "/api/v4/projects/grp%2Fx/merge_requests" {
		t.Fatalf("legacy requests %v", reqs)
	}
	if q, _ := url.ParseQuery(reqs[0].Query); q.Get("source_branch") != "orch/12" || q.Get("state") != "opened" || len(q) != 2 {
		t.Fatalf("legacy query %v", reqs[0].Query)
	}
	g.noProviderHits("provider-less row with global config")

	// a provider row wins over the global config: the legacy client is never asked
	p := newMRP(t, false)
	p.ghRow("webapp-local")
	if out := p.mustMR(p.mrArgs("webapp-local")); out["created"] != true || out["iid"] != float64(41) {
		t.Fatalf("provider row with global config: %v", out)
	}
	if p.legacy.Hits() != 0 {
		t.Fatalf("legacy GitLab reached for a provider row: %v", p.legacy.Reqs())
	}
}

func TestCreateMRRemoteNilIsNotMapped(t *testing.T) {
	m := newMRP(t, false)
	// a provider but no remote (an older row, or after its remote was deleted)
	m.row("noremote", "gh", nil)
	m.row("noremote-gl", "gl", nil)
	deleted := "2026-11-01T00:00:00Z"
	prov := "gh"
	if err := m.s.Registry.Update(func(r *Registry) error {
		r.Projects = append(r.Projects, Project{Origin: OriginCreated, ID: "gone", Path: m.root + "/gone", Kind: "registered", Provider: &prov, RemoteDeletedAt: &deleted})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"noremote", "noremote-gl", "gone"} {
		m.wantMRCode(m.mrArgs(id), "repo_not_mapped")
	}
	// the legacy-origin row of broker.json's context repo without a gitlab project
	n := newMRP(t, true)
	a := n.mrArgs("x")
	a["repo"] = n.e.Dir + "/repo-a"
	n.wantMRCode(a, "repo_not_mapped")
	m.noProviderHits("rows without a remote")
	n.noProviderHits("legacy row")
	if m.legacy.Hits() != 0 {
		t.Fatal("legacy GitLab reached")
	}
}

// ---------- GitHub ----------

func TestGitHubPRCreatedAsDraftAgainstDefaultBranch(t *testing.T) {
	m := newMRP(t, true)
	m.gh.mu.Lock()
	m.gh.defBranch = "trunk"
	m.gh.mu.Unlock()
	m.ghRow("webapp-local")
	out := m.mustMR(m.mrArgs("webapp-local"))
	if out["created"] != true || out["iid"] != float64(41) {
		t.Fatalf("result %v", out)
	}
	seen := m.ghSeen()
	wantShapes(t, "github create", seen,
		"GET /repos/alice/webapp", "GET /repos/alice/webapp/pulls", "POST /repos/alice/webapp/pulls")
	q := seen[1].Query
	if q.Get("head") != "alice:orch/12" || q.Get("base") != "trunk" || q.Get("state") != "open" || len(q) != 3 {
		t.Fatalf("list query %v", q)
	}
	if !strings.Contains(seen[1].RawQuery, "head=alice%3Aorch%2F12") {
		t.Fatalf("head not URL-encoded: %s", seen[1].RawQuery)
	}
	b := seen[2].Body
	if b["draft"] != true || b["base"] != "trunk" || b["head"] != "orch/12" || b["title"] != "Draft: orch task 12" {
		t.Fatalf("create body %v", b)
	}
	body, _ := b["body"].(string)
	// W3d-1 (user decision): no actor or summary in the body (was: both)
	if strings.Contains(body, "user:alice") || strings.Contains(body, "healthz") {
		t.Fatalf("request text in the body: %s", body)
	}
	for _, w := range []string{"orch/12", strings.Repeat("a", 40), "pass", "orch는 이 PR을 병합하지 않습니다"} {
		if !strings.Contains(body, w) {
			t.Fatalf("body lacks %q: %s", w, body)
		}
	}
	for k := range b {
		switch k {
		case "title", "head", "base", "body", "draft":
		default:
			t.Fatalf("unexpected body field %q", k)
		}
	}
	if seen[2].RawQuery != "" {
		t.Fatalf("POST carries a query: %s", seen[2].RawQuery)
	}
}

func TestGitHubPRExistingOpenPRIsReused(t *testing.T) {
	m := newMRP(t, true)
	m.ghRow("webapp-local")
	m.gh.addPR(fakePR{Number: 77, Repo: mrpGHRemote, Head: "orch/12", Base: "main", State: "open"})
	out := m.mustMR(m.mrArgs("webapp-local"))
	if out["created"] != false || out["iid"] != float64(77) {
		t.Fatalf("result %v", out)
	}
	wantShapes(t, "reuse", m.ghSeen(), "GET /repos/alice/webapp", "GET /repos/alice/webapp/pulls")

	// entries the filter should not have returned are checked, never trusted:
	// a fork's branch of the same name, another base, a closed one
	f := newMRP(t, true)
	f.ghRow("webapp-local")
	f.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/pulls") {
			w.Header().Set("Content-Type", "application/json")
			host := "http://" + r.Host
			w.Write([]byte(`[` +
				`{"number":90,"html_url":"` + host + `/alice/webapp/pull/90","state":"open","draft":true,"head":{"ref":"orch/12","repo":{"full_name":"mallory/webapp"}},"base":{"ref":"main"}},` +
				`{"number":91,"html_url":"` + host + `/alice/webapp/pull/91","state":"open","draft":true,"head":{"ref":"orch/12","repo":{"full_name":"alice/webapp"}},"base":{"ref":"dev"}},` +
				`{"number":92,"html_url":"` + host + `/alice/webapp/pull/92","state":"closed","draft":true,"head":{"ref":"orch/12","repo":{"full_name":"alice/webapp"}},"base":{"ref":"main"}},` +
				`{"number":93,"html_url":"` + host + `/alice/webapp/pull/93","state":"open","draft":true,"head":{"ref":"orch/13","repo":{"full_name":"alice/webapp"}},"base":{"ref":"main"}}` +
				`]`))
			return true
		}
		return false
	}
	out = f.mustMR(f.mrArgs("webapp-local"))
	if out["created"] != true || out["iid"] != float64(41) {
		t.Fatalf("a non-matching entry was reused: %v", out)
	}
}

func TestGitHubPRCreateConflictRereadsTheOpenPR(t *testing.T) {
	m := newMRP(t, true)
	m.ghRow("webapp-local")
	var once sync.Once
	m.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
		hit := false
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/pulls") {
			once.Do(func() {
				// someone else made it in between
				m.gh.addPR(fakePR{Number: 55, Repo: mrpGHRemote, Head: "orch/12", Base: "main", State: "open", Draft: true})
				w.WriteHeader(422)
				w.Write([]byte(`{"message":"A pull request already exists ` + ghCanary + `"}`))
				hit = true
			})
		}
		return hit
	}
	out := m.mustMR(m.mrArgs("webapp-local"))
	if out["created"] != false || out["iid"] != float64(55) {
		t.Fatalf("result %v", out)
	}
	wantShapes(t, "conflict", m.ghSeen(),
		"GET /repos/alice/webapp", "GET /repos/alice/webapp/pulls", "POST /repos/alice/webapp/pulls", "GET /repos/alice/webapp/pulls")

	// 422 and nothing found on the re-read: a fixed upstream_error
	n := newMRP(t, true)
	n.ghRow("webapp-local")
	n.gh.fail["POST /repos/alice/webapp/pulls"] = 422
	n.wantMRCode(n.mrArgs("webapp-local"), "upstream_error")
	wantShapes(t, "conflict without PR", n.ghSeen(),
		"GET /repos/alice/webapp", "GET /repos/alice/webapp/pulls", "POST /repos/alice/webapp/pulls", "GET /repos/alice/webapp/pulls")
}

// ---------- GitLab ----------

func TestGitLabProviderMRCreatedAsDraftAgainstDefaultBranch(t *testing.T) {
	m := newMRP(t, true)
	m.gl.mu.Lock()
	m.gl.defBr = "develop"
	m.gl.mu.Unlock()
	m.glRow("glproj")
	out := m.mustMR(m.mrArgs("glproj"))
	if out["created"] != true || out["iid"] != float64(7) || out["url"] != m.gl.URL+"/team/exist/-/merge_requests/7" {
		t.Fatalf("result %v", out)
	}
	seen := m.glSeen()
	wantShapes(t, "gitlab create", seen,
		"GET /api/v4/projects/team%2Fexist", "GET /api/v4/projects/21/merge_requests", "POST /api/v4/projects/21/merge_requests")
	q := seen[1].Query
	if q.Get("state") != "opened" || q.Get("source_branch") != "orch/12" || q.Get("target_branch") != "develop" || len(q) != 3 {
		t.Fatalf("list query %v", q)
	}
	b := seen[2].Body
	if b["draft"] != true || b["target_branch"] != "develop" || b["source_branch"] != "orch/12" ||
		b["title"] != "Draft: orch task 12" || b["remove_source_branch"] != false || b["squash"] != false {
		t.Fatalf("create body %v", b)
	}
	if d, _ := b["description"].(string); !strings.Contains(d, "orch는 이 MR을 병합하지 않습니다") {
		t.Fatalf("description %q", d)
	}
	for k := range b {
		switch k {
		case "source_branch", "target_branch", "title", "description", "draft", "remove_source_branch", "squash":
		default:
			t.Fatalf("unexpected body field %q", k)
		}
	}
	// reuse
	if out := m.mustMR(m.mrArgs("glproj")); out["created"] != false || out["iid"] != float64(7) {
		t.Fatalf("again %v", out)
	}

	// a row without a numeric id names the project by its encoded path
	p := newMRP(t, true)
	p.row("byname", "gl", &RemoteLink{Path: mrpGLRemote})
	if out := p.mustMR(p.mrArgs("byname")); out["created"] != true {
		t.Fatalf("by path %v", out)
	}
	wantShapes(t, "gitlab by path", p.glSeen(),
		"GET /api/v4/projects/team%2Fexist", "GET /api/v4/projects/team%2Fexist/merge_requests", "POST /api/v4/projects/team%2Fexist/merge_requests")

	// 409 race: the re-read returns the other one
	c := newMRP(t, true)
	c.glRow("glproj")
	c.gl.onReq = func(r glReq) {
		c.gl.mu.Lock()
		defer c.gl.mu.Unlock()
		if r.Method == "POST" && strings.HasSuffix(r.URI, "/merge_requests") && len(c.gl.mrs) == 0 {
			c.gl.mrs = append(c.gl.mrs, fakeMR{IID: 30, Source: "orch/12", Target: "main", State: "opened", Draft: true})
		}
	}
	if out := c.mustMR(c.mrArgs("glproj")); out["created"] != false || out["iid"] != float64(30) {
		t.Fatalf("409 re-read %v", out)
	}
	wantShapes(t, "gitlab conflict", c.glSeen(),
		"GET /api/v4/projects/team%2Fexist", "GET /api/v4/projects/21/merge_requests", "POST /api/v4/projects/21/merge_requests", "GET /api/v4/projects/21/merge_requests")

	// the project id must still name the registered project
	d := newMRP(t, true)
	d.row("otherid", "gl", &RemoteLink{Path: mrpGLRemote, ID: i64(22)})
	d.wantMRCode(d.mrArgs("otherid"), "upstream_error")
	wantShapes(t, "gitlab id mismatch", d.glSeen(), "GET /api/v4/projects/team%2Fexist")
}

// ---------- allowlists ----------

var (
	ghMRShape = regexp.MustCompile(`^(GET /repos/alice/webapp|GET /repos/alice/webapp/pulls|POST /repos/alice/webapp/pulls)$`)
	glMRShape = regexp.MustCompile(`^(GET /api/v4/projects/team%2Fexist|(GET|POST) /api/v4/projects/(21|team%2Fexist)/merge_requests)$`)
)

// mrScenarios runs the create, reuse, conflict, failure and odd-answer paths
// once each against a fresh kit and returns every kit used.
func mrScenarios(t *testing.T, gh bool) []*mrpEnv {
	var envs []*mrpEnv
	mk := func(mod func(m *mrpEnv)) {
		m := newMRP(t, true)
		m.ghRow("webapp-local")
		m.glRow("glproj")
		m.row("byname", "gl", &RemoteLink{Path: mrpGLRemote})
		if mod != nil {
			mod(m)
		}
		ids := []string{"glproj", "byname"}
		if gh {
			ids = []string{"webapp-local"}
		}
		for _, id := range ids {
			m.mr(m.mrArgs(id))
			m.mr(m.mrArgs(id)) // reuse
		}
		envs = append(envs, m)
	}
	mk(nil)
	mk(func(m *mrpEnv) {
		m.gh.fail["POST /repos/alice/webapp/pulls"] = 422
		m.gl.fail["POST /api/v4/projects/21/merge_requests"] = 409
		m.gl.fail["POST /api/v4/projects/team%2Fexist/merge_requests"] = 409
	})
	mk(func(m *mrpEnv) {
		m.gh.fail["GET /repos/alice/webapp/pulls"] = 500
		m.gl.fail["GET /api/v4/projects/21/merge_requests"] = 500
		m.gl.fail["GET /api/v4/projects/team%2Fexist/merge_requests"] = 500
	})
	mk(func(m *mrpEnv) {
		m.gh.mu.Lock()
		m.gh.defBranch = "a..b"
		m.gh.mu.Unlock()
		m.gl.defBr = "a..b"
	})
	return envs
}

func TestGitHubPRAllowlistExactAndNoMerge(t *testing.T) {
	want := []string{
		"GET ^/repos/" + ghOwner + "/" + ghRepo + "/pulls$ q=head,base,state",
		"POST ^/repos/" + ghOwner + "/" + ghRepo + "/pulls$ q=",
	}
	if got := rowStrings(githubMRRows); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("GitHub MR rows\n%v\nwant\n%v", got, want)
	}
	total, posts := 0, 0
	for _, m := range mrScenarios(t, true) {
		for _, r := range m.ghSeen() {
			total++
			if !githubAllowed(r.Method, r.Path, r.Query) {
				t.Fatalf("request outside the allowlist: %s %s?%s", r.Method, r.Path, r.RawQuery)
			}
			if !ghMRShape.MatchString(r.Method + " " + r.Path) {
				t.Fatalf("request outside the W3d-1 shapes: %s %s", r.Method, r.Path)
			}
			if strings.Contains(strings.ToLower(r.Path), "merge") || (r.Method != "GET" && r.Method != "POST") {
				t.Fatalf("merge/update call: %s %s", r.Method, r.Path)
			}
			if r.Method == "POST" {
				posts++
				if r.Body["draft"] != true {
					t.Fatalf("a PR create without draft:true: %v", r.Body)
				}
			}
			if strings.HasSuffix(r.Path, "/pulls") && r.Method == "GET" && (r.Query.Get("state") != "open" || r.Query.Get("head") != "alice:orch/12") {
				t.Fatalf("list query %v", r.Query)
			}
		}
		if m.gl.hits() != 0 {
			t.Fatalf("a GitHub row reached GitLab: %v", m.gl.trace())
		}
	}
	if total < 10 || posts < 2 {
		t.Fatalf("control: %d requests, %d creates", total, posts)
	}
	// the send primitive refuses every update/merge/close shape before the network
	probe := newFakeGH(t)
	a := ghFor(t, probe, ghTokens(t), nil)
	for _, c := range []struct{ m, p, q string }{
		{"PATCH", "/repos/alice/webapp/pulls/1", ""}, {"PUT", "/repos/alice/webapp/pulls/1", ""},
		{"DELETE", "/repos/alice/webapp/pulls/1", ""},
		// docs/69: PUT .../pulls/{n}/merge and GET .../pulls/{n} are the two merge rows
		// (TestGitHubMergeRowsExact); every other shape and any query stays refused
		{"POST", "/repos/alice/webapp/pulls/1/merge", ""}, {"PUT", "/repos/alice/webapp/pulls/1/merge", "x=1"},
		{"PUT", "/repos/alice/webapp/pulls/x/merge", ""}, {"PUT", "/repos/alice/webapp/pulls/1/merge/", ""},
		{"GET", "/repos/alice/webapp/pulls/1", "x=1"}, {"DELETE", "/repos/alice/webapp/pulls/1/merge", ""},
		{"POST", "/repos/alice/webapp/pulls/1/reviews", ""}, {"PUT", "/repos/alice/webapp/pulls/1/update-branch", ""},
		{"POST", "/repos/alice/webapp/merges", ""}, {"PATCH", "/repos/alice/webapp/pulls", ""},
		{"POST", "/repos/alice/webapp/pulls", "state=open"},
		{"GET", "/repos/alice/webapp/pulls", ""},
		{"GET", "/repos/alice/webapp/pulls", "head=alice:orch/12&base=main&state=all"},
		{"GET", "/repos/alice/webapp/pulls", "head=alice:orch/12&base=main&state=open&per_page=100"},
		{"GET", "/repos/alice/webapp/pulls", "head=mallory:orch/12&base=main&state=open"},
		{"GET", "/repos/alice/webapp/pulls", "head=alice:main&base=main&state=open"},
		{"GET", "/repos/alice/webapp/pulls", "head=orch/12&base=main&state=open"},
		{"GET", "/repos/alice/webapp/pulls", "head=alice:orch/12&base=a..b&state=open"},
		{"GET", "/repos/alice/webapp/pulls", "head=alice:orch/12&head=alice:orch/13&base=main&state=open"},
		{"GET", "/repos/alice/../pulls", ""}, {"GET", "/repos/alice/webapp/pulls/", ""},
		// docs/38 widened the effective GitHub set by exactly the two comment rows
		// (githubReviewRows, pinned by TestGitHubReviewRowsExact): editing,
		// deleting or reading a single comment, and any pull request comment or
		// review shape, stay refused.
		{"PATCH", "/repos/alice/webapp/issues/comments/1", ""}, {"DELETE", "/repos/alice/webapp/issues/comments/1", ""},
		{"POST", "/repos/alice/webapp/pulls/1/comments", ""}, {"PATCH", "/repos/alice/webapp/issues/1", ""},
	} {
		q, _ := url.ParseQuery(c.q)
		if _, err := a.do(context.Background(), c.m, c.p, q, nil, 200); ErrCode(err) != CodeNotAllowlisted {
			t.Errorf("%s %s?%s: %v", c.m, c.p, c.q, err)
		}
	}
	if probe.hits() != 0 {
		t.Fatalf("probe reached the network: %v", probe.recorded())
	}
}

// docs/69: the merge rows are exactly these two, and no other table carries a
// merge shape.
func TestGitHubMergeRowsExact(t *testing.T) {
	want := []string{
		"GET ^/repos/" + ghOwner + "/" + ghRepo + "/pulls/" + reID + "$ q=",
		"PUT ^/repos/" + ghOwner + "/" + ghRepo + "/pulls/" + reID + "/merge$ q=",
	}
	if got := rowStrings(githubMergeRows); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("GitHub merge rows\n%v\nwant\n%v", got, want)
	}
	for _, rows := range [][]allowEntry{githubAllowlist, githubDeleteRows, githubMRRows, githubReviewRows, githubRepoListRows} {
		for _, e := range rows {
			if strings.Contains(e.path.String(), "merge") && e.method != "GET" {
				t.Fatalf("a merge shape outside githubMergeRows: %s %s", e.method, e.path)
			}
		}
	}
}

func TestGitLabMRAllowlistExactAndNoMerge(t *testing.T) {
	want := []string{
		"GET ^/api/v4/projects/(?:" + reID + "|" + reProj + ")/merge_requests$ q=state,source_branch,target_branch",
		"POST ^/api/v4/projects/(?:" + reID + "|" + reProj + ")/merge_requests$ q=",
	}
	if got := rowStrings(gitlabMRRows); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("GitLab MR rows\n%v\nwant\n%v", got, want)
	}
	total, posts := 0, 0
	for _, m := range mrScenarios(t, false) {
		for _, r := range m.glSeen() {
			total++
			if !allowed(r.Method, r.Path, r.Query) {
				t.Fatalf("request outside the allowlist: %s %s?%s", r.Method, r.Path, r.RawQuery)
			}
			if !glMRShape.MatchString(r.Method + " " + r.Path) {
				t.Fatalf("request outside the W3d-1 shapes: %s %s", r.Method, r.Path)
			}
			if r.Method != "GET" && r.Method != "POST" {
				t.Fatalf("update call: %s %s", r.Method, r.Path)
			}
			if r.Method == "POST" {
				posts++
				if r.Body["draft"] != true || !strings.HasPrefix(r.Body["title"].(string), "Draft: ") {
					t.Fatalf("an MR create that is not a draft: %v", r.Body)
				}
			}
		}
		if m.gh.hits() != 0 {
			t.Fatalf("a GitLab row reached GitHub: %v", m.gh.recorded())
		}
	}
	if total < 15 || posts < 4 {
		t.Fatalf("control: %d requests, %d creates", total, posts)
	}
	c := newC3(t)
	a, err := c.s.GitLabAPIFor("gl")
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct{ m, p, q string }{
		{"PUT", "/api/v4/projects/21/merge_requests/1", ""}, {"PUT", "/api/v4/projects/21/merge_requests/1/merge", ""},
		{"POST", "/api/v4/projects/21/merge_requests/1/merge", ""}, {"DELETE", "/api/v4/projects/21/merge_requests/1", ""},
		{"GET", "/api/v4/projects/21/merge_requests/1", ""}, {"POST", "/api/v4/projects/21/merge_requests/1/approve", ""},
		{"PATCH", "/api/v4/projects/21/merge_requests", ""}, {"PUT", "/api/v4/projects/21/merge_requests", ""},
		{"POST", "/api/v4/projects/21/merge_requests", "state=opened"},
		{"GET", "/api/v4/projects/21/merge_requests", ""},
		{"GET", "/api/v4/projects/21/merge_requests", "state=merged&source_branch=orch/12&target_branch=main"},
		{"GET", "/api/v4/projects/21/merge_requests", "state=opened&source_branch=main&target_branch=main"},
		{"GET", "/api/v4/projects/21/merge_requests", "state=opened&source_branch=orch/12&target_branch=a..b"},
		{"GET", "/api/v4/projects/21/merge_requests", "state=opened&source_branch=orch/12&target_branch=main&author_id=1"},
		{"GET", "/api/v4/projects/team/merge_requests", ""}, {"GET", "/api/v4/merge_requests", ""},
		{"GET", "/api/v4/projects/21/merge_requests/", ""},
		// docs/38 widened the effective GitLab set by exactly the two note rows
		// (gitlabReviewRows, pinned by TestGitLabReviewRowsExact): editing or
		// deleting a note and every other merge request sub path stay refused.
		{"PUT", "/api/v4/projects/21/merge_requests/1/notes/2", ""}, {"DELETE", "/api/v4/projects/21/merge_requests/1/notes/2", ""},
		{"POST", "/api/v4/projects/21/merge_requests/1/discussions", ""},
	} {
		q, _ := url.ParseQuery(x.q)
		if _, err := a.do(context.Background(), x.m, x.p, q, nil, 200); ErrCode(err) != CodeNotAllowlisted {
			t.Errorf("%s %s?%s: %v", x.m, x.p, x.q, err)
		}
	}
	c.noGLHits("off-list MR requests handed to the sender")
}

// ---------- injection ----------

func TestPRQueryInjectionRefused(t *testing.T) {
	ctx := context.Background()
	f := newFakeGH(t)
	a := ghFor(t, f, ghTokens(t), nil)
	ok := RepoInfo{ID: 31, Path: "alice/webapp"}
	for _, p := range []string{"alice/webapp?x=1", "alice:bob/webapp", "alice/web app", "../x", "alice/webapp/pulls", "alice", "alice/webapp#x", "alice&state=all/webapp", "-alice/webapp"} {
		if _, _, err := a.FindOpenMR(ctx, RepoInfo{ID: 31, Path: p}, "orch/12", "main"); !errorsIsBadInput(err) {
			t.Errorf("find with repo %q: %v", p, err)
		}
		if _, err := a.CreateDraftMR(ctx, RepoInfo{ID: 31, Path: p}, MRCreate{SourceBranch: "orch/12", TargetBranch: "main", Title: "t", Description: "d", Draft: true}); !errorsIsBadInput(err) {
			t.Errorf("create with repo %q: %v", p, err)
		}
	}
	for _, br := range []string{"orch/12&state=all", "orch/12#x", "orch/12 x", "bob:orch/12", "orch/12:x", "main", "orch/12\n", "orch/12/../x", ""} {
		if _, _, err := a.FindOpenMR(ctx, ok, br, "main"); !errorsIsBadInput(err) {
			t.Errorf("find with branch %q: %v", br, err)
		}
		if _, err := a.CreateDraftMR(ctx, ok, MRCreate{SourceBranch: br, TargetBranch: "main", Title: "t", Description: "d", Draft: true}); !errorsIsBadInput(err) {
			t.Errorf("create with branch %q: %v", br, err)
		}
	}
	for _, base := range []string{"main&head=x", "main#x", "ma in", "a..b", "x:y", "", strings.Repeat("m", 65), "main.lock"} {
		if _, _, err := a.FindOpenMR(ctx, ok, "orch/12", base); !errorsIsBadInput(err) {
			t.Errorf("find with base %q: %v", base, err)
		}
		if _, err := a.CreateDraftMR(ctx, ok, MRCreate{SourceBranch: "orch/12", TargetBranch: base, Title: "t", Description: "d", Draft: true}); !errorsIsBadInput(err) {
			t.Errorf("create with base %q: %v", base, err)
		}
	}
	// a create that is not a draft cannot be sent at all
	if _, err := a.CreateDraftMR(ctx, ok, MRCreate{SourceBranch: "orch/12", TargetBranch: "main", Title: "t", Description: "d"}); !errorsIsBadInput(err) {
		t.Errorf("non-draft create: %v", err)
	}
	if f.hits() != 0 {
		t.Fatalf("hostile values reached GitHub: %v", f.recorded())
	}

	// through the handler: the owner of head is the registered remote's, never
	// anything from the request (whose repo is only a local path), and the
	// request cannot carry an owner, a head or a base
	m := newMRP(t, true)
	m.ghRow("mallory") // local id "mallory", remote alice/webapp
	for _, k := range []string{"owner", "head_owner", "base", "target_branch", "project", "remote"} {
		args := m.mrArgs("mallory")
		args[k] = "mallory"
		m.wantMRCode(args, "bad_request")
	}
	for _, br := range []string{"orch/12&state=all", "orch/12#x", "orch/12 x", "mallory:orch/12", "orch/12:x"} {
		args := m.mrArgs("mallory")
		args["branch"] = br
		m.wantMRCode(args, "bad_branch")
	}
	m.noProviderHits("refused requests")
	m.mustMR(m.mrArgs("mallory"))
	for _, r := range m.ghSeen() {
		if r.Method == "GET" && strings.HasSuffix(r.Path, "/pulls") && r.Query.Get("head") != "alice:orch/12" {
			t.Fatalf("head owner not from the registry: %v", r.Query)
		}
		if r.Method == "POST" && r.Body["head"] != "orch/12" {
			t.Fatalf("create head %v", r.Body["head"])
		}
		if strings.Contains(strings.ToLower(r.Path+r.RawQuery), "mallory") {
			t.Fatalf("request value leaked into the call: %s?%s", r.Path, r.RawQuery)
		}
	}
}

// ---------- default branch ----------

func TestDefaultBranchSuspiciousRefused(t *testing.T) {
	for _, v := range []string{"ma in", "a..b", strings.Repeat("x", 65), "main\n", "-main", "main.lock", "feature/x", "", "main.", "ma\x00in", "null"} {
		// GitHub
		m := newMRP(t, true)
		m.ghRow("webapp-local")
		raw := v
		m.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/repos/alice/webapp") {
				db, _ := json.Marshal(raw)
				if raw == "null" {
					db = []byte("null")
				}
				w.Write([]byte(`{"id":31,"full_name":"alice/webapp","default_branch":` + string(db) + `,"private":true}`))
				return true
			}
			return false
		}
		m.wantMRCode(m.mrArgs("webapp-local"), "upstream_error")
		wantShapes(t, "github default "+v, m.ghSeen(), "GET /repos/alice/webapp")
		// GitLab
		if v == "null" {
			continue // a branch may be called "null" at GitLab; JSON null is the GitHub case above
		}
		g := newMRP(t, true)
		g.glRow("glproj")
		g.gl.defBr = v
		g.wantMRCode(g.mrArgs("glproj"), "upstream_error")
		wantShapes(t, "gitlab default "+v, g.glSeen(), "GET /api/v4/projects/team%2Fexist")
	}
	for _, v := range []string{"a..b", "x.lock", "x.", "", strings.Repeat("x", 65), "a b", "a/b", "-a"} {
		if validBaseBranch(v) {
			t.Errorf("validBaseBranch(%q)", v)
		}
	}
	for _, v := range []string{"main", "master", "trunk", "develop", "release-1.2", "v2_x"} {
		if !validBaseBranch(v) {
			t.Errorf("validBaseBranch(%q) refused", v)
		}
	}
}

// ---------- failures ----------

func TestMRUpstreamFailuresAreFixedCodesWithoutLeaks(t *testing.T) {
	type tc struct {
		name string
		gh   bool
		mod  func(m *mrpEnv)
		code string
	}
	hang := func(w http.ResponseWriter) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			panic("no hijacker")
		}
		c, _, _ := hj.Hijack()
		c.Close()
	}
	cases := []tc{
		{"gh token missing", true, func(m *mrpEnv) {
			if err := m.s.Tokens.Delete("gh-tok"); err != nil {
				m.t.Fatal(err)
			}
		}, "upstream_error"},
		{"gl token missing", false, func(m *mrpEnv) {
			if err := m.s.Tokens.Delete("gl-admin"); err != nil {
				m.t.Fatal(err)
			}
		}, "upstream_error"},
		{"gh token rejected", true, func(m *mrpEnv) { m.gh.fail["GET /repos/alice/webapp"] = 401 }, "upstream_error"},
		{"gh forbidden", true, func(m *mrpEnv) { m.gh.fail["POST /repos/alice/webapp/pulls"] = 403 }, "upstream_error"},
		{"gh not found", true, func(m *mrpEnv) { m.gh.fail["GET /repos/alice/webapp"] = 404 }, "upstream_error"},
		{"gh pulls not found", true, func(m *mrpEnv) { m.gh.fail["GET /repos/alice/webapp/pulls"] = 404 }, "upstream_error"},
		{"gh 502", true, func(m *mrpEnv) { m.gh.fail["POST /repos/alice/webapp/pulls"] = 502 }, "upstream_error"},
		{"gh rate limited", true, func(m *mrpEnv) { m.gh.fail["GET /repos/alice/webapp/pulls"] = 429 }, "upstream_error"},
		{"gl token rejected", false, func(m *mrpEnv) { m.gl.fail["GET /api/v4/projects/team%2Fexist"] = 401 }, "upstream_error"},
		{"gl 500", false, func(m *mrpEnv) { m.gl.fail["POST /api/v4/projects/21/merge_requests"] = 500 }, "upstream_error"},
		{"gl forbidden", false, func(m *mrpEnv) { m.gl.fail["GET /api/v4/projects/21/merge_requests"] = 403 }, "upstream_error"},
		{"gh connection dropped", true, func(m *mrpEnv) {
			m.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, "/pulls") {
					hang(w)
					return true
				}
				return false
			}
		}, "upstream_error"},
		{"gh odd list", true, func(m *mrpEnv) {
			m.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/pulls") {
					w.Write([]byte(`{"message":"` + ghCanary + `"}`))
					return true
				}
				return false
			}
		}, "upstream_error"},
		{"gh created not a draft", true, func(m *mrpEnv) {
			m.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/pulls") {
					w.WriteHeader(201)
					w.Write([]byte(`{"number":41,"html_url":"http://` + r.Host + `/alice/webapp/pull/41","state":"open","draft":false,"head":{"ref":"orch/12","repo":{"full_name":"alice/webapp"}},"base":{"ref":"main"}}`))
					return true
				}
				return false
			}
		}, "upstream_error"},
		{"gh created other base", true, func(m *mrpEnv) {
			m.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/pulls") {
					w.WriteHeader(201)
					w.Write([]byte(`{"number":41,"html_url":"http://` + r.Host + `/alice/webapp/pull/41","state":"open","draft":true,"head":{"ref":"orch/12","repo":{"full_name":"alice/webapp"}},"base":{"ref":"dev"}}`))
					return true
				}
				return false
			}
		}, "upstream_error"},
		{"gh foreign html_url", true, func(m *mrpEnv) {
			m.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/pulls") {
					w.WriteHeader(201)
					w.Write([]byte(`{"number":41,"html_url":"https://evil.example/alice/webapp/pull/41","state":"open","draft":true,"head":{"ref":"orch/12","repo":{"full_name":"alice/webapp"}},"base":{"ref":"main"}}`))
					return true
				}
				return false
			}
		}, "bad_url"},
		{"gl foreign web_url", false, func(m *mrpEnv) {
			m.gl.mrProj = "other/proj" // web_url outside the project
		}, "bad_url"},
		{"gl odd answer", false, func(m *mrpEnv) {
			m.gl.onReq = func(r glReq) {
				if r.Method == "GET" && strings.Contains(r.URI, "/merge_requests") {
					m.gl.mu.Lock()
					m.gl.mrs = append(m.gl.mrs, fakeMR{IID: -1, Source: "orch/12", Target: "main", State: "opened"})
					m.gl.mu.Unlock()
				}
			}
		}, "upstream_error"},
		{"gl dropped", false, func(m *mrpEnv) {
			m.gl.fail["GET /api/v4/projects/21/merge_requests"] = 302
		}, "upstream_error"},
	}
	for _, c := range cases {
		m := newMRP(t, true)
		m.ghRow("webapp-local")
		m.glRow("glproj")
		c.mod(m)
		id := "glproj"
		if c.gh {
			id = "webapp-local"
		}
		r, body := call(t, m.sock, mustJSON(t, map[string]any{"v": 1, "op": "create_mr", "args": m.mrArgs(id)}))
		if r.OK || r.Code != c.code {
			t.Fatalf("%s: reply %s", c.name, body)
		}
		if r.Message != fixedMessages[c.code] {
			t.Fatalf("%s: message %q is not the fixed sentence", c.name, r.Message)
		}
		all := string(body) + m.logs.String()
		for _, leak := range []string{ghCanary, c3Canary, "REFLECT", "evil.example", "Bearer", "PRIVATE-TOKEN"} {
			if strings.Contains(all, leak) {
				t.Fatalf("%s: %q leaked: %s", c.name, leak, all)
			}
		}
	}
}

// ---------- concurrency ----------

func TestMRConcurrentRequestsCreateOne(t *testing.T) {
	for _, gh := range []bool{true, false} {
		m := newMRP(t, true)
		m.ghRow("webapp-local")
		m.glRow("glproj")
		id := "glproj"
		if gh {
			id = "webapp-local"
			m.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, "/pulls") {
					time.Sleep(50 * time.Millisecond)
				}
				return false
			}
		} else {
			m.gl.delay["GET /api/v4/projects/21/merge_requests"] = 50 * time.Millisecond
		}
		var wg sync.WaitGroup
		outs := make([]map[string]any, 2)
		errs := make([]*OpError, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				raw, _ := json.Marshal(m.mrArgs(id))
				res, oe := m.s.Handlers["create_mr"](context.Background(), raw)
				errs[i] = oe
				if oe == nil {
					b, _ := json.Marshal(res)
					json.Unmarshal(b, &outs[i])
				}
			}(i)
		}
		wg.Wait()
		if errs[0] != nil || errs[1] != nil {
			t.Fatalf("gh=%v: errors %v %v", gh, codeOf(errs[0]), codeOf(errs[1]))
		}
		created := 0
		for _, o := range outs {
			if o["created"] == true {
				created++
			}
		}
		if created != 1 || outs[0]["iid"] != outs[1]["iid"] {
			t.Fatalf("gh=%v: results %v", gh, outs)
		}
		posts := 0
		for _, r := range append(m.ghSeen(), m.glSeen()...) {
			if r.Method == "POST" {
				posts++
			}
		}
		if posts != 1 || m.gh.prCount()+m.gl.mrCount() != 1 {
			t.Fatalf("gh=%v: %d creates", gh, posts)
		}
	}
}

// ---------- M1 review round 1 ----------

// The repository's own web address (GitLab web_url, GitHub html_url of the
// repository GET) is checked BEFORE anything is created: when the provider's
// web host differs from what the registered base URL implies, the answer is
// bad_url and no create request is sent (a post-create bad_url would leave a
// Draft MR/PR behind that orchd never retries).
func TestMRWebAddressMismatchRefusedBeforeCreate(t *testing.T) {
	probe := newMRP(t, true)
	ghProv, _ := probe.s.Registry.ProviderByID("gh")
	ghPort := ghProv.BaseURL[strings.LastIndexByte(ghProv.BaseURL, ':'):]
	glPort := probe.gl.URL[strings.LastIndexByte(probe.gl.URL, ':'):]
	for _, wb := range []string{"http://gitlab.example", "https://127.0.0.1" + glPort, "http://127.0.0.1:1", "http://127.0.0.1" + glPort + "/sub"} {
		m := newMRP(t, true)
		m.glRow("glproj")
		m.gl.mu.Lock()
		m.gl.webBase = wb
		m.gl.mu.Unlock()
		m.wantMRCode(m.mrArgs("glproj"), "bad_url")
		wantShapes(t, "gitlab web "+wb, m.glSeen(), "GET /api/v4/projects/team%2Fexist")
		if m.gl.mrCount() != 0 {
			t.Fatalf("%s: an MR was created", wb)
		}
	}
	for _, wb := range []string{"http://github.example", "https://127.0.0.1" + ghPort, "http://127.0.0.1:1", "https://github.com"} {
		m := newMRP(t, true)
		m.ghRow("webapp-local")
		m.gh.mu.Lock()
		m.gh.webBase = wb
		m.gh.mu.Unlock()
		m.wantMRCode(m.mrArgs("webapp-local"), "bad_url")
		wantShapes(t, "github web "+wb, m.ghSeen(), "GET /repos/alice/webapp")
		if m.gh.prCount() != 0 {
			t.Fatalf("%s: a PR was created", wb)
		}
	}
	// the matching case is unchanged
	m := newMRP(t, true)
	m.ghRow("webapp-local")
	m.glRow("glproj")
	if out := m.mustMR(m.mrArgs("webapp-local")); out["created"] != true {
		t.Fatalf("github match %v", out)
	}
	if out := m.mustMR(m.mrArgs("glproj")); out["created"] != true {
		t.Fatalf("gitlab match %v", out)
	}
	// a repository answer without its web address is refused the same way
	n := newMRP(t, true)
	n.ghRow("webapp-local")
	n.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/repos/alice/webapp") {
			w.Write([]byte(`{"id":31,"full_name":"alice/webapp","default_branch":"main","private":true}`))
			return true
		}
		return false
	}
	n.wantMRCode(n.mrArgs("webapp-local"), "bad_url")
	wantShapes(t, "github no html_url", n.ghSeen(), "GET /repos/alice/webapp")
}

// GitHub web addresses on api.github.com: exactly https://github.com/<path>
// (repository) and .../pull/<n> (pull request); another repository on the same
// host, a longer path, another number or scheme is refused.
func TestGitHubWebAddressExactOnGitHubCom(t *testing.T) {
	a, err := newGitHubAPI(Provider{ID: "gh", Kind: "github", BaseURL: "https://api.github.com", SSHURL: "ssh://git@github.com", TokenRef: "gh-admin"}, ghTokens(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	pr := func(n int64, u string) ghPRJSON { return ghPRJSON{Number: &n, HTMLURL: &u} }
	if mr, err := a.prResult(pr(1, "https://github.com/alice/webapp/pull/1"), "alice/webapp"); err != nil || mr.IID != 1 {
		t.Fatalf("own PR refused: %v", err)
	}
	if _, err := a.prResult(pr(1, "https://github.com/Alice/WebApp/pull/1"), "alice/webapp"); err != nil {
		t.Fatalf("GitHub's spelling refused: %v", err)
	}
	for _, u := range []string{"https://github.com/other/repo/pull/1", "https://github.com/alice/webapp/pull/2", "https://github.com/alice/webapp/pull/1/files",
		"http://github.com/alice/webapp/pull/1", "https://github.com.evil/alice/webapp/pull/1", "https://github.com/alice/webapp-x/pull/1", "https://github.com/alice/webapp/pull/1\n"} {
		if _, err := a.prResult(pr(1, u), "alice/webapp"); !errors.Is(err, ErrBadURL) {
			t.Errorf("PR url %q: %v", u, err)
		}
	}
	if !a.RepoWebURLOK("https://github.com/alice/webapp", "alice/webapp") || !a.RepoWebURLOK("https://github.com/Alice/webapp", "alice/webapp") {
		t.Fatal("own repository address refused")
	}
	for _, u := range []string{"https://github.com/other/repo", "https://github.com/alice/webapp/x", "http://github.com/alice/webapp", "https://api.github.com/alice/webapp", "", "https://github.com/alice/webapp2"} {
		if a.RepoWebURLOK(u, "alice/webapp") {
			t.Errorf("repo url %q accepted", u)
		}
	}
}

func TestGitLabLookupChecksEveryFilteredField(t *testing.T) {
	// a GitLab that ignores the filters: only the open MR from orch/12 into the
	// default branch counts
	m := newMRP(t, true)
	m.glRow("glproj")
	m.gl.mu.Lock()
	m.gl.mrNoFilter = true
	m.gl.mrs = append(m.gl.mrs,
		fakeMR{IID: 3, Source: "orch/13", Target: "main", State: "opened", Draft: true},
		fakeMR{IID: 4, Source: "orch/12", Target: "dev", State: "opened", Draft: true},
		fakeMR{IID: 5, Source: "orch/12", Target: "main", State: "closed", Draft: true})
	m.gl.mu.Unlock()
	out := m.mustMR(m.mrArgs("glproj"))
	if out["created"] != true || out["iid"] != float64(10) {
		t.Fatalf("a non-matching MR was reused: %v", out)
	}
	// a create answer that says draft:false is refused like GitHub's
	n := newMRP(t, true)
	n.glRow("glproj")
	n.gl.mu.Lock()
	n.gl.mrUndraft = true
	n.gl.mu.Unlock()
	n.wantMRCode(n.mrArgs("glproj"), "upstream_error")
}

// The provider path spends the same create_mr quota as the legacy one: with
// the quota used up it answers rate_limited and asks no provider anything.
func TestMRProviderPathConsumesTheRateLimit(t *testing.T) {
	m := newMRP(t, true)
	m.ghRow("webapp-local")
	m.glRow("glproj")
	for m.s.State.CreateMR.Allow() {
	}
	m.wantMRCode(m.mrArgs("webapp-local"), "rate_limited")
	m.wantMRCode(m.mrArgs("glproj"), "rate_limited")
	m.noProviderHits("rate limited")

	// and a provider call spends one slot
	e := newE3Cfg(t, func(te *testEnv, t *testing.T) {
		te.set(t, []string{"limits", "create_mr_per_hour"}, 1)
		te.set(t, []string{"gitlab"}, nil)
	})
	e.gh.mu.Lock()
	e.gh.repos[mrpGHRemote] = mrpGHRemote
	e.gh.mu.Unlock()
	p := &mrpEnv{e3env: e}
	p.ghRow("webapp-local")
	if out := p.mustMR(p.mrArgs("webapp-local")); out["created"] != true {
		t.Fatalf("first %v", out)
	}
	n := p.gh.hits()
	p.wantMRCode(p.mrArgs("webapp-local"), "rate_limited")
	if p.gh.hits() != n {
		t.Fatal("a rate-limited request reached GitHub")
	}
}

// GitLab web addresses are exact: a shorter address that is a prefix of the
// expected one (another project, iid 1 for iid 10) is refused too.
func TestGitLabWebAddressExact(t *testing.T) {
	a, err := newGitLabAPI(Provider{ID: "gl", Kind: "gitlab", BaseURL: "https://gitlab.example", SSHURL: "ssh://git@gitlab.example", TokenRef: "gl-admin"}, apiTokens(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !a.RepoWebURLOK("https://gitlab.example/team/exist", "team/exist") {
		t.Fatal("own project address refused")
	}
	for _, u := range []string{"https://gitlab.example/team", "https://gitlab.example", "https://gitlab.example/team/exist/x", "https://gitlab.example/team/existing",
		"http://gitlab.example/team/exist", "https://gitlab.example:8443/team/exist", "https://gitlab.example/Team/exist", ""} {
		if a.RepoWebURLOK(u, "team/exist") {
			t.Errorf("project url %q accepted", u)
		}
	}
	iid := int64(10)
	repo := RepoInfo{ID: 21, Path: "team/exist"}
	mk := func(u string) glMRJSON { return glMRJSON{IID: &iid, WebURL: &u} }
	if mr, err := a.mrResult(mk("https://gitlab.example/team/exist/-/merge_requests/10"), repo); err != nil || mr.IID != 10 {
		t.Fatalf("own MR refused: %v", err)
	}
	for _, u := range []string{"https://gitlab.example/team/exist/-/merge_requests/1", "https://gitlab.example/team/exist/-/merge_requests/100", "https://gitlab.example/other/proj/-/merge_requests/10"} {
		if _, err := a.mrResult(mk(u), repo); !errors.Is(err, ErrBadURL) {
			t.Errorf("MR url %q: %v", u, err)
		}
	}
}
