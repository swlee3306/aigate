package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// W3d-1 (M3): adversarial suite for create_mr through the registry provider.
// Every test drives the real handler (and, where it matters, the real socket)
// against the E3 kit's fake GitHub and fake GitLab; nothing reaches a network
// outside the loopback fakes.

// ---------- 1. which rows take the provider path ----------

// Only a row with BOTH a provider and a remote takes the provider path. A
// provider without a remote (older row, remote deleted), an origin-legacy row
// and a remote_deleted_at row stay repo_not_mapped, with or without the
// legacy gitlab section, and reach neither the provider nor the legacy GitLab.
func TestW3d1OnlyProviderPlusRemoteTakesTheProviderPath(t *testing.T) {
	for _, noGlobal := range []bool{true, false} {
		m := newMRP(t, noGlobal)
		m.row("gh-noremote", "gh", nil)
		m.row("gl-noremote", "gl", nil)
		del, prov := "2026-11-02T03:04:05Z", "gl"
		if err := m.s.Registry.Update(func(r *Registry) error {
			r.Projects = append(r.Projects, Project{Origin: OriginCreated, ID: "deleted", Path: m.root + "/deleted", Kind: "registered", Provider: &prov, RemoteDeletedAt: &del})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"gh-noremote", "gl-noremote", "deleted"} {
			m.wantMRCode(m.mrArgs(id), "repo_not_mapped")
		}
		// broker.json's context repo: origin legacy, no provider
		legacy := m.mrArgs("x")
		legacy["repo"] = m.e.Dir + "/repo-a"
		_, oe := m.mr(legacy)
		if noGlobal && codeOf(oe) != "repo_not_mapped" {
			t.Fatalf("legacy row without global config: %v", codeOf(oe))
		}
		m.noProviderHits("rows without provider+remote")
		if noGlobal && m.legacy.Hits() != 0 {
			t.Fatal("legacy GitLab reached without a gitlab section")
		}
		if !noGlobal {
			// with the gitlab section the legacy row (remote grp/proj, no provider)
			// is the ONLY one that reaches the legacy client, and only it
			for _, r := range m.legacy.Reqs() {
				if !strings.HasPrefix(r.Path, "/api/v4/projects/grp%2Fproj/merge_requests") {
					t.Fatalf("legacy client asked for %s", r.Path)
				}
			}
			if m.legacy.Hits() == 0 {
				t.Fatal("control: the legacy row did not take the legacy path")
			}
		}
	}
}

// ---------- 2. every request of a full scenario ----------

var (
	w3d1GHShape = regexp.MustCompile(`^(GET /repos/alice/webapp|GET /repos/alice/webapp/pulls|POST /repos/alice/webapp/pulls)$`)
	w3d1GLShape = regexp.MustCompile(`^(GET /api/v4/projects/team%2Fexist|(GET|POST) /api/v4/projects/21/merge_requests)$`)
)

// A full create + retry (reuse) + conflict + web-mismatch scenario per
// provider: every request either fake saw has an allowlisted (method, path)
// of the W3d-1 shapes, carries the registered owner and the live default
// branch, URL-encodes head, sends draft:true on every create and is never a
// merge, update, close or delete. A web-address mismatch sends no POST.
func TestW3d1FullScenarioStaysInsideTheAllowlist(t *testing.T) {
	type obs struct {
		reqs []seenReq
		gh   bool
	}
	var all []obs
	run := func(gh bool, mod func(m *mrpEnv)) (*mrpEnv, map[string]any, *OpError) {
		m := newMRP(t, false) // the legacy gitlab section exists: it must not matter
		m.gh.mu.Lock()
		m.gh.defBranch = "trunk"
		m.gh.mu.Unlock()
		m.gl.mu.Lock()
		m.gl.defBr = "develop"
		m.gl.mu.Unlock()
		m.row("mallory-local", "gh", &RemoteLink{Path: mrpGHRemote, ID: i64(31)})
		m.glRow("glproj")
		if mod != nil {
			mod(m)
		}
		id := "glproj"
		if gh {
			id = "mallory-local"
		}
		first, oe := m.mr(m.mrArgs(id))
		if again, oe2 := m.mr(m.mrArgs(id)); codeOf(oe) == "" && (oe2 != nil || again["created"] != false || again["iid"] != first["iid"]) { // the retry: reuse
			t.Fatalf("gh=%v: retry %v %v after %v", gh, again, codeOf(oe2), first)
		}
		if m.legacy.Hits() != 0 {
			t.Fatalf("legacy GitLab reached for a provider row: %v", m.legacy.Reqs())
		}
		if gh {
			all = append(all, obs{m.ghSeen(), true})
		} else {
			all = append(all, obs{m.glSeen(), false})
		}
		return m, first, oe
	}
	for _, gh := range []bool{true, false} {
		if _, first, oe := run(gh, nil); oe != nil || first["created"] != true {
			t.Fatalf("gh=%v: create %v %v", gh, first, codeOf(oe))
		}
		_, first, oe := run(gh, func(m *mrpEnv) { // conflict: someone creates it first
			var once sync.Once
			if gh {
				m.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
					hit := false
					if r.Method == "POST" {
						once.Do(func() {
							m.gh.addPR(fakePR{Number: 9, Repo: mrpGHRemote, Head: "orch/12", Base: "trunk", State: "open", Draft: true})
							w.WriteHeader(422)
							hit = true
						})
					}
					return hit
				}
			} else {
				m.gl.onReq = func(r glReq) {
					m.gl.mu.Lock()
					defer m.gl.mu.Unlock()
					if r.Method == "POST" && len(m.gl.mrs) == 0 {
						m.gl.mrs = append(m.gl.mrs, fakeMR{IID: 9, Source: "orch/12", Target: "develop", State: "opened", Draft: true})
					}
				}
			}
		})
		if oe != nil || first["created"] != false || first["iid"] != float64(9) {
			t.Fatalf("gh=%v: conflict must answer the other one: %v %v", gh, first, codeOf(oe))
		}
		mm, _, oe := run(gh, func(m *mrpEnv) { // web address mismatch
			m.gh.mu.Lock()
			m.gh.webBase = "http://elsewhere.example"
			m.gh.mu.Unlock()
			m.gl.mu.Lock()
			m.gl.webBase = "http://elsewhere.example"
			m.gl.mu.Unlock()
		})
		if codeOf(oe) != "bad_url" {
			t.Fatalf("gh=%v: mismatch answered %v", gh, codeOf(oe))
		}
		for _, r := range append(mm.ghSeen(), mm.glSeen()...) {
			if r.Method == "POST" {
				t.Fatalf("gh=%v: a POST despite the web-address mismatch: %s", gh, r.Path)
			}
		}
	}
	total, posts := 0, 0
	for _, o := range all {
		for _, r := range o.reqs {
			total++
			shape := r.Method + " " + r.Path
			if r.Method != "GET" && r.Method != "POST" {
				t.Fatalf("method %s: %s", r.Method, shape)
			}
			low := strings.ToLower(r.Path)
			for _, bad := range []string{"/merge", "/close", "/update", "/reviews", "/approve", "mallory"} {
				if strings.Contains(low, bad) && !strings.HasSuffix(low, "/merge_requests") {
					t.Fatalf("forbidden piece %q: %s", bad, shape)
				}
			}
			if strings.Contains(strings.ToLower(r.RawQuery), "mallory") {
				t.Fatalf("request value in the query: %s", r.RawQuery)
			}
			if o.gh {
				if !w3d1GHShape.MatchString(shape) || !githubAllowed(r.Method, r.Path, r.Query) {
					t.Fatalf("github request outside the W3d-1 allowlist: %s?%s", shape, r.RawQuery)
				}
				if r.Method == "GET" && strings.HasSuffix(r.Path, "/pulls") {
					if r.Query.Get("head") != "alice:orch/12" || r.Query.Get("base") != "trunk" || r.Query.Get("state") != "open" ||
						!strings.Contains(r.RawQuery, "head=alice%3Aorch%2F12") {
						t.Fatalf("list query %s", r.RawQuery)
					}
				}
				if r.Method == "POST" && (r.Body["draft"] != true || r.Body["base"] != "trunk" || r.Body["head"] != "orch/12") {
					t.Fatalf("create body %v", r.Body)
				}
			} else {
				if !w3d1GLShape.MatchString(shape) || !allowed(r.Method, r.Path, r.Query) {
					t.Fatalf("gitlab request outside the W3d-1 allowlist: %s?%s", shape, r.RawQuery)
				}
				if r.Method == "GET" && strings.HasSuffix(r.Path, "/merge_requests") && r.Query.Get("target_branch") != "develop" {
					t.Fatalf("list query %s", r.RawQuery)
				}
				if r.Method == "POST" && (r.Body["draft"] != true || r.Body["target_branch"] != "develop" || !strings.HasPrefix(r.Body["title"].(string), "Draft: ")) {
					t.Fatalf("create body %v", r.Body)
				}
			}
			if r.Method == "POST" {
				posts++
			}
		}
	}
	if total < 20 || posts < 4 {
		t.Fatalf("control: %d requests, %d creates", total, posts)
	}
	// no row of either table can send an update, merge, close or delete of a
	// merge/pull request
	// githubMergeRows (docs/69) is pinned by TestGitHubMergeRowsExact
	for _, rows := range [][]allowEntry{githubAllowlist, githubDeleteRows, githubMRRows, allowlist, gitlabDeleteRows, gitlabMRRows} {
		for _, e := range rows {
			p := e.path.String()
			if (strings.Contains(p, "pulls") || strings.Contains(p, "merge_requests")) && (e.method != "GET" && e.method != "POST" || !strings.HasSuffix(p, "/pulls$") && !strings.HasSuffix(p, "/merge_requests$")) {
				t.Fatalf("an MR/PR row other than list/create: %s %s", e.method, p)
			}
		}
	}
}

// ---------- 3. hostile request values ----------

func TestW3d1BranchSeparatorsRefusedBeforeAnyCall(t *testing.T) {
	m := newMRP(t, true)
	m.ghRow("webapp-local")
	m.glRow("glproj")
	for _, id := range []string{"webapp-local", "glproj"} {
		for _, br := range []string{"orch/12:x", "alice:orch/12", "orch/12&state=all", "orch/12#frag", "orch/12 x", "orch/12?x", "orch/12%26", "orch/12\t", "orch/1 2"} {
			a := m.mrArgs(id)
			a["branch"] = br
			m.wantMRCode(a, "bad_branch")
		}
	}
	m.noProviderHits("hostile branches")
}

// ---------- 4. the token ----------

// The provider tokens (canaries) go out ONLY in the auth header of requests to
// their own provider: never in a URL, query or body, never to the other
// provider or the legacy GitLab, never in a reply or a log line, whatever
// fails.
func TestW3d1CanaryTokensNeverLeave(t *testing.T) {
	type sc struct {
		gh  bool
		mod func(m *mrpEnv)
	}
	reflect := func(code int) func(w http.ResponseWriter, r *http.Request) bool {
		return func(w http.ResponseWriter, r *http.Request) bool {
			w.WriteHeader(code)
			w.Write([]byte(`{"message":"` + r.Header.Get("Authorization") + r.Header.Get("PRIVATE-TOKEN") + ` ` + ghCanary + c3Canary + `"}`))
			return true
		}
	}
	cases := []sc{
		{true, nil}, {false, nil},
		{true, func(m *mrpEnv) { m.gh.override = reflect(401) }},
		{true, func(m *mrpEnv) { m.gh.override = reflect(500) }},
		{true, func(m *mrpEnv) { m.gh.override = reflect(200) }},
		{false, func(m *mrpEnv) { m.gl.override = reflect(403) }},
		{false, func(m *mrpEnv) { m.gl.override = reflect(502) }},
		{false, func(m *mrpEnv) { m.gl.override = reflect(200) }},
		{true, func(m *mrpEnv) { m.gh.mu.Lock(); m.gh.webBase = "http://x.example"; m.gh.mu.Unlock() }},
	}
	for i, c := range cases {
		m := newMRP(t, false)
		m.ghRow("webapp-local")
		m.glRow("glproj")
		if c.mod != nil {
			c.mod(m)
		}
		id := "glproj"
		if c.gh {
			id = "webapp-local"
		}
		_, body := call(t, m.sock, mustJSON(t, map[string]any{"v": 1, "op": "create_mr", "args": m.mrArgs(id)}))
		out := string(body) + m.logs.String()
		for _, tok := range []string{ghCanary, c3Canary, "Bearer"} {
			if strings.Contains(out, tok) {
				t.Fatalf("case %d: %q in the reply or the log: %s", i, tok, out)
			}
		}
		for _, r := range append(m.ghSeen(), m.glSeen()...) {
			if strings.Contains(r.Path+r.RawQuery, ghCanary) || strings.Contains(r.Path+r.RawQuery, c3Canary) {
				t.Fatalf("case %d: token in a URL: %s?%s", i, r.Path, r.RawQuery)
			}
			b, _ := json.Marshal(r.Body)
			if strings.Contains(string(b), ghCanary) || strings.Contains(string(b), c3Canary) {
				t.Fatalf("case %d: token in a body", i)
			}
		}
		m.gh.mu.Lock()
		for _, h := range m.gh.headers {
			if a := h.Get("Authorization"); a != "Bearer "+ghCanary || h.Get("PRIVATE-TOKEN") != "" {
				m.gh.mu.Unlock()
				t.Fatalf("case %d: GitHub auth header %q", i, a)
			}
		}
		m.gh.mu.Unlock()
		for _, r := range m.legacy.Reqs() {
			t.Fatalf("case %d: the legacy GitLab was asked: %v", i, r.Path)
		}
	}
}

// ---------- 5. hostile provider answers ----------

// A huge body, a redirect (never followed), HTML instead of JSON, a create
// answer that is not a draft or whose head is a fork's: each is the fixed
// upstream_error, nothing reflected leaks, the redirect target is never asked.
func TestW3d1HostileProviderAnswers(t *testing.T) {
	big := strings.Repeat("A", apiMaxBody+16)
	var redirectHits atomic.Int32
	type tc struct {
		name string
		gh   bool
		ov   func(w http.ResponseWriter, r *http.Request) bool
	}
	pullList := func(w http.ResponseWriter, r *http.Request, title string) {
		w.Header().Set("Content-Type", "application/json")
		host := "http://" + r.Host
		w.Write([]byte(`[{"number":77,"html_url":"` + host + `/alice/webapp/pull/77","state":"open","draft":true,"title":"` + title + `","head":{"ref":"orch/12","repo":{"full_name":"alice/webapp"}},"base":{"ref":"main"}}]`))
	}
	created := func(draft, fork, base string) func(w http.ResponseWriter, r *http.Request) bool {
		return func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != "POST" {
				return false
			}
			w.WriteHeader(201)
			w.Write([]byte(`{"number":41,"html_url":"http://` + r.Host + `/alice/webapp/pull/41","state":"open","draft":` + draft + `,"head":{"ref":"orch/12","repo":{"full_name":"` + fork + `"}},"base":{"ref":"` + base + `"}}`))
			return true
		}
	}
	cases := []tc{
		{"gh huge list", true, func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/pulls") {
				pullList(w, r, big)
				return true
			}
			return false
		}},
		{"gh redirect", true, func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, "/redirected") {
				redirectHits.Add(1)
				pullList(w, r, "t")
				return true
			}
			if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/pulls") {
				w.Header().Set("Location", "http://"+r.Host+"/api/v3/repos/alice/webapp/redirected")
				w.WriteHeader(302)
				return true
			}
			return false
		}},
		{"gh html", true, func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/pulls") {
				w.Header().Set("Content-Type", "text/html")
				w.Write([]byte("<html><body>" + ghCanary + "</body></html>"))
				return true
			}
			return false
		}},
		{"gh created not draft", true, created("false", "alice/webapp", "main")},
		{"gh created from a fork", true, created("true", "mallory/webapp", "main")},
		{"gh created into another base", true, created("true", "alice/webapp", "dev")},
		{"gl huge list", false, func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/merge_requests") {
				w.Write([]byte(`[{"iid":30,"web_url":"http://` + r.Host + `/team/exist/-/merge_requests/30","state":"opened","source_branch":"orch/12","target_branch":"main","title":"` + big + `"}]`))
				return true
			}
			return false
		}},
		{"gl redirect", false, func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, "/redirected") {
				redirectHits.Add(1)
				w.Write([]byte(`[]`))
				return true
			}
			if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/merge_requests") {
				w.Header().Set("Location", "http://"+r.Host+"/redirected")
				w.WriteHeader(301)
				return true
			}
			return false
		}},
		{"gl html", false, func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == "POST" {
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(201)
				w.Write([]byte("<html>" + c3Canary + "</html>"))
				return true
			}
			return false
		}},
	}
	for _, c := range cases {
		m := newMRP(t, true)
		m.ghRow("webapp-local")
		m.glRow("glproj")
		id := "glproj"
		if c.gh {
			id = "webapp-local"
			m.gh.override = c.ov
		} else {
			m.gl.override = c.ov
		}
		r, body := call(t, m.sock, mustJSON(t, map[string]any{"v": 1, "op": "create_mr", "args": m.mrArgs(id)}))
		if r.OK || r.Code != "upstream_error" || r.Message != fixedMessages["upstream_error"] {
			t.Fatalf("%s: %s", c.name, body)
		}
		out := string(body) + m.logs.String()
		for _, leak := range []string{ghCanary, c3Canary, "AAAA", "<html"} {
			if strings.Contains(out, leak) {
				t.Fatalf("%s: %q leaked", c.name, leak)
			}
		}
	}
	if redirectHits.Load() != 0 {
		t.Fatalf("a redirect was followed %d times", redirectHits.Load())
	}
}

// ---------- 6. quota and concurrency ----------

func TestW3d1QuotaAndConcurrency(t *testing.T) {
	// five requests at once for one branch: one create, five equal answers
	for _, gh := range []bool{true, false} {
		m := newMRP(t, true)
		m.ghRow("webapp-local")
		m.glRow("glproj")
		id := "glproj"
		if gh {
			id = "webapp-local"
		}
		// slow lists, so that without the one-at-a-time lock the requests would
		// all see "none" and all send a create
		m.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, "/pulls") && r.Method == "GET" {
				time.Sleep(30 * time.Millisecond)
			}
			return false
		}
		m.gl.delay["GET /api/v4/projects/21/merge_requests"] = 30 * time.Millisecond
		var wg sync.WaitGroup
		outs := make([]map[string]any, 5)
		for i := range outs {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				raw, _ := json.Marshal(m.mrArgs(id))
				res, oe := m.s.Handlers["create_mr"](context.Background(), raw)
				if oe != nil {
					return
				}
				b, _ := json.Marshal(res)
				json.Unmarshal(b, &outs[i])
			}(i)
		}
		wg.Wait()
		created := 0
		for _, o := range outs {
			if o == nil || o["iid"] != outs[0]["iid"] {
				t.Fatalf("gh=%v: answers %v", gh, outs)
			}
			if o["created"] == true {
				created++
			}
		}
		posts := 0
		for _, r := range append(m.ghSeen(), m.glSeen()...) {
			if r.Method == "POST" {
				posts++
			}
		}
		if created != 1 || posts != 1 || m.gh.prCount()+m.gl.mrCount() != 1 {
			t.Fatalf("gh=%v: %d created, %d creates sent, %d made", gh, created, posts, m.gh.prCount()+m.gl.mrCount())
		}
	}
	// the provider path spends the create_mr quota: three allowed, then refused
	// before any provider call
	e := newE3Cfg(t, func(te *testEnv, t *testing.T) {
		te.set(t, []string{"limits", "create_mr_per_hour"}, 3)
		te.set(t, []string{"gitlab"}, nil)
	})
	e.gl.mu.Lock()
	e.gl.existP[mrpGLRemote] = true
	e.gl.mu.Unlock()
	p := &mrpEnv{e3env: e}
	p.glRow("glproj")
	for i := 0; i < 3; i++ {
		p.mustMR(p.mrArgs("glproj"))
	}
	n := p.gl.hits()
	p.wantMRCode(p.mrArgs("glproj"), "rate_limited")
	if p.gl.hits() != n {
		t.Fatal("a refused request reached GitLab")
	}
}

// ---------- 7. bad_url, then the provider is fixed ----------

// The broker half of "a bad_url retry succeeds after the operator fixed the
// provider": a web-address mismatch answers bad_url with nothing created; once
// the provider's web address matches, the same create_mr creates exactly one
// draft. (The orchd half: steps TestW3d1BadURLRetryEndToEndThroughTheBrokerClient.)
func TestW3d1BadURLThenFixedProviderCreatesOnce(t *testing.T) {
	for _, gh := range []bool{true, false} {
		m := newMRP(t, true)
		m.ghRow("webapp-local")
		m.glRow("glproj")
		id := "glproj"
		if gh {
			id = "webapp-local"
		}
		set := func(v string) {
			m.gh.mu.Lock()
			m.gh.webBase = v
			m.gh.mu.Unlock()
			m.gl.mu.Lock()
			m.gl.webBase = v
			m.gl.mu.Unlock()
		}
		set("http://gitlab-external.example")
		m.wantMRCode(m.mrArgs(id), "bad_url")
		m.wantMRCode(m.mrArgs(id), "bad_url")
		set("")
		out := m.mustMR(m.mrArgs(id))
		if out["created"] != true {
			t.Fatalf("gh=%v: after the fix %v", gh, out)
		}
		posts := 0
		for _, r := range append(m.ghSeen(), m.glSeen()...) {
			if r.Method == "POST" {
				posts++
			}
		}
		if posts != 1 {
			t.Fatalf("gh=%v: %d creates", gh, posts)
		}
	}
}

// ---------- 8. fork merge requests (final review) ----------

// GitLab's merge request list of a project also returns MRs FROM A FORK into
// it, and their web_url lies under the target project. Only an MR whose source
// and target project are both this project is ours: a fork's orch/<n> is never
// reused, an answer without project ids is not trusted, a create answer that
// names another source project is the fixed upstream_error.
func TestW3d1GitLabForkMRIsNeverOurs(t *testing.T) {
	onlyGetPost := func(m *mrpEnv) {
		t.Helper()
		for _, r := range m.glSeen() {
			if r.Method != "GET" && r.Method != "POST" || strings.Contains(r.Path, "/merge_requests/") {
				t.Fatalf("update/merge call: %s %s", r.Method, r.Path)
			}
		}
	}
	// (a) a fork's open MR from orch/12 into our default branch: ours is made
	for _, byPath := range []bool{false, true} {
		m := newMRP(t, true)
		if byPath {
			m.row("glproj", "gl", &RemoteLink{Path: mrpGLRemote}) // no id: the live id is checked
		} else {
			m.glRow("glproj")
		}
		m.gl.mu.Lock()
		m.gl.mrs = append(m.gl.mrs, fakeMR{IID: 3, Source: "orch/12", Target: "main", State: "opened", Draft: true, SourceProj: 99})
		m.gl.mu.Unlock()
		out := m.mustMR(m.mrArgs("glproj"))
		if out["created"] != true || out["iid"] == float64(3) {
			t.Fatalf("byPath=%v: the fork's MR was taken: %v", byPath, out)
		}
		onlyGetPost(m)
	}
	// (a2) an answer that names another TARGET project (from ours into elsewhere)
	tp := newMRP(t, true)
	tp.glRow("glproj")
	tp.gl.mu.Lock()
	tp.gl.mrs = append(tp.gl.mrs, fakeMR{IID: 5, Source: "orch/12", Target: "main", State: "opened", Draft: true, TargetProj: 55})
	tp.gl.mu.Unlock()
	if out := tp.mustMR(tp.mrArgs("glproj")); out["created"] != true || out["iid"] == float64(5) {
		t.Fatalf("an MR into another project was taken: %v", out)
	}
	onlyGetPost(tp)
	// (b) an MR answer without project ids is not ours: not reused; GitLab then
	// refuses the create (it IS ours in truth) and the re-read finds nothing
	// trustworthy: upstream_error, never that MR
	b := newMRP(t, true)
	b.glRow("glproj")
	b.gl.mu.Lock()
	b.gl.mrs = append(b.gl.mrs, fakeMR{IID: 4, Source: "orch/12", Target: "main", State: "opened", Draft: true, NoProjIDs: true})
	b.gl.mu.Unlock()
	b.wantMRCode(b.mrArgs("glproj"), "upstream_error")
	onlyGetPost(b)
	// (c) a create answer naming another source project
	c := newMRP(t, true)
	c.glRow("glproj")
	c.gl.mu.Lock()
	c.gl.mrCreateSrc = 99
	c.gl.mu.Unlock()
	c.wantMRCode(c.mrArgs("glproj"), "upstream_error")
	onlyGetPost(c)
	// and a create answer without project ids
	d := newMRP(t, true)
	d.glRow("glproj")
	d.gl.mu.Lock()
	d.gl.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "POST" {
			w.WriteHeader(201)
			w.Write([]byte(`{"iid":7,"web_url":"http://` + r.Host + `/team/exist/-/merge_requests/7","state":"opened","source_branch":"orch/12","target_branch":"main","draft":true}`))
			return true
		}
		return false
	}
	d.gl.mu.Unlock()
	d.wantMRCode(d.mrArgs("glproj"), "upstream_error")
}

// ---------- 9. no request text leaves the server (user decision) ----------

// The title and description of a Draft MR/PR carry only the task number, the
// branch, the head and the verdict: the request's title hint and summary and
// the requester (actor) never reach GitLab or GitHub, on the provider path and
// on the legacy path alike. orchd still sends them (wire unchanged) and the
// secret scan still runs on them.
func TestW3d1NoRequestTextInTitleOrBody(t *testing.T) {
	canaries := []string{"canaryhint", "canarysummary", "canaryactor"}
	args := func(m *mrpEnv, id string) map[string]any {
		a := m.mrArgs(id)
		a["title_hint"] = "CanaryHint add the login page"
		a["summary"] = "CanarySummary: the customer Kim asked for this on 2026-11-01"
		a["actor"] = "session:canaryactor"
		return a
	}
	check := func(what string, title, body string, rawAll string) {
		t.Helper()
		if title != "Draft: orch task 12" {
			t.Fatalf("%s: title %q", what, title)
		}
		noun := "MR" // GitLab (provider and legacy path) says merge request; GitHub says PR
		if what == "github" {
			noun = "PR"
		}
		for _, w := range []string{"orch/12", strings.Repeat("a", 40), "pass", "orch는 이 " + noun + "을 병합하지 않습니다"} {
			if !strings.Contains(body, w) {
				t.Fatalf("%s: body lacks %q: %s", what, w, body)
			}
		}
		low := strings.ToLower(rawAll)
		for _, c := range canaries {
			if strings.Contains(low, c) {
				t.Fatalf("%s: request text %q left the server: %s", what, c, rawAll)
			}
		}
	}
	// provider paths
	m := newMRP(t, true)
	m.ghRow("webapp-local")
	m.glRow("glproj")
	m.mustMR(args(m, "webapp-local"))
	m.mustMR(args(m, "glproj"))
	var ghTitle, ghBody, glTitle, glBody string
	m.gh.mu.Lock()
	ghRaw := strings.Join(m.gh.reqs, "\n") + strings.Join(m.gh.bodies, "\n")
	m.gh.mu.Unlock()
	for _, r := range m.ghSeen() {
		if r.Method == "POST" {
			ghTitle, _ = r.Body["title"].(string)
			ghBody, _ = r.Body["body"].(string)
		}
	}
	var glRaw strings.Builder
	for _, r := range m.gl.all() {
		glRaw.WriteString(r.URI + r.Body)
	}
	for _, r := range m.glSeen() {
		if r.Method == "POST" {
			glTitle, _ = r.Body["title"].(string)
			glBody, _ = r.Body["description"].(string)
		}
	}
	check("github", ghTitle, ghBody, ghRaw)
	check("gitlab", glTitle, glBody, glRaw.String())
	// the legacy path obeys the same rule
	g := newMRP(t, false)
	g.row("plain", "", &RemoteLink{Path: "grp/x"})
	g.mustMR(args(g, "plain"))
	var lt, lb, lraw string
	for _, r := range g.legacy.Reqs() {
		lraw += r.Path + r.Query + r.Body
		if r.Method == "POST" {
			var b map[string]any
			json.Unmarshal([]byte(r.Body), &b)
			lt, _ = b["title"].(string)
			lb, _ = b["description"].(string)
		}
	}
	check("legacy", lt, lb, lraw)
	// the secret scan still covers the request text that is no longer sent
	s := newMRP(t, true)
	s.ghRow("webapp-local")
	a := s.mrArgs("webapp-local")
	a["summary"] = "token glpat-ABCDEFGHIJKLMNOPQRST in the request"
	s.wantMRCode(a, "looks_like_secret")
	s.noProviderHits("secret-looking summary")
}
