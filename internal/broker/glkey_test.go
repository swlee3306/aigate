package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
)

// docs/48: GitLab refuses (400) the shared server key on a second project; the
// client then enables the existing instance key on the project and sets its
// push permission (K-D1..K-D7).

const (
	// the same key type and body as c3Key(), another comment (as registered on the server)
	glSharedLine = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGoodKeyGoodKeyGoodKeyGoodKeyGoodKeyGood orch-vm"
	glOtherTitle = "secret-title-OTHER-PROJECT"
	glOtherBody  = "AAAAC3NzaC1lZDI1NTE5AAAAIOtherOtherOtherOtherOtherOtherOtherOth"
	glOtherLine  = "ssh-ed25519 " + glOtherBody + " someone@else"
	glSharedName = "orch-vm key SHARED-TITLE"
)

// glShared makes the fake refuse the POST like GitLab 19.0.8 and list the shared
// key (id 8) among the instance keys.
func glShared(f *c3GL) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keyTaken = true
	f.instKeys = []fakeKey{{ID: 3, Title: glOtherTitle, Key: glOtherLine}, {ID: 8, Title: glSharedName, Key: glSharedLine, CanPush: true}}
}

// glOthers returns n instance keys that are not ours (ids from 100).
func glOthers(n int) []fakeKey {
	out := make([]fakeKey, n)
	for i := range out {
		out[i] = fakeKey{ID: int64(100 + i), Title: glOtherTitle, Key: fmt.Sprintf("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI%040d x", i)}
	}
	return out
}

func glSharedAPI(t *testing.T, c *c3env) *GitLabAPI {
	t.Helper()
	a, err := c.s.GitLabAPIFor("gl")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// the requests after the refused POST, with their query
func glAfterPost(c *c3env) []string {
	var out []string
	seen := false
	for _, r := range c.gl.all() {
		if seen {
			out = append(out, r.Method+" "+strings.TrimPrefix(r.URI, "/api/v4"))
		}
		if r.Method == "POST" && strings.HasSuffix(r.URI, "/projects/21/deploy_keys") {
			seen = true
		}
	}
	return out
}

func glCount(c *c3env, prefix string) int {
	n := 0
	for _, r := range c.gl.all() {
		if strings.HasPrefix(r.Method+" "+r.URI, prefix) {
			n++
		}
	}
	return n
}

func TestGLSharedKeyFallbackCreateProject(t *testing.T) {
	for _, publish := range []string{"write", "read"} {
		t.Run(publish, func(t *testing.T) {
			c := newC3(t)
			glShared(c.gl)
			if _, e := c.do("create_project", c.projectArgs(c3Name, func(f map[string]any) { f["publish"] = publish })); e != nil {
				t.Fatalf("create_project: %v %+v", e.Code, e.Data)
			}
			want := []string{
				"GET /deploy_keys?page=1&per_page=100",
				"POST /projects/21/deploy_keys/8/enable",
				"PUT /projects/21/deploy_keys/8",
				"GET /projects/21/deploy_keys?page=1&per_page=100",
			}
			if got := glAfterPost(c); strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Fatalf("fallback requests:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			reqs := c.gl.all()
			enable, put := reqs[len(reqs)-3], reqs[len(reqs)-2]
			if enable.Body != "" {
				t.Fatalf("enable body: %q", enable.Body)
			}
			wantPut := fmt.Sprintf(`{"can_push":%v}`, publish == "write")
			if put.Body != wantPut {
				t.Fatalf("PUT body %q, want %q", put.Body, wantPut)
			}
			for _, r := range reqs[len(reqs)-4:] {
				if strings.Contains(r.Body, "AAAAC3") || strings.Contains(r.URI, "AAAAC3") {
					t.Fatalf("the key line was sent after the POST: %v", r)
				}
			}
			c.gl.mu.Lock()
			pk := append([]fakeKey(nil), c.gl.projKeys...)
			inst := len(c.gl.instKeys)
			c.gl.mu.Unlock()
			if len(pk) != 1 || pk[0].ID != 8 || pk[0].CanPush != (publish == "write") || inst != 2 {
				t.Fatalf("project keys %+v (instance keys %d)", pk, inst)
			}
			p, ok := c.find(c3Name)
			if !ok || p.Remote == nil || p.Remote.ID == nil || *p.Remote.ID != 21 || len(c.orphans()) != 0 {
				t.Fatalf("registry: %+v orphans %v", p, c.orphans())
			}
			for _, r := range reqs {
				if r.Method == "DELETE" || r.Method == "PATCH" || r.Method == "PUT" && !strings.HasSuffix(r.URI, "/projects/21/deploy_keys/8") {
					t.Fatalf("forbidden request %v", r)
				}
			}
		})
	}
}

func TestGLSharedKeyFallbackLinkProject(t *testing.T) {
	e := newE3(t)
	e.existing()
	glShared(e.gl)
	if _, oe := e.do("link_project", e.linkArgs("linked-gl", "gl", "team/exist", false, nil)); oe != nil {
		t.Fatalf("link: %v", oe.Code)
	}
	if p, ok := e.find("linked-gl"); !ok || p.Remote == nil || p.Remote.ID == nil || *p.Remote.ID != 21 || len(e.orphans()) != 0 {
		t.Fatalf("entry %+v orphans %v", p, e.orphans())
	}
	if glCount(e.c3env, "POST /api/v4/projects/21/deploy_keys/8/enable") != 1 || glCount(e.c3env, "PUT /api/v4/projects/21/deploy_keys/8") != 1 {
		t.Fatalf("trace %v", e.gl.trace())
	}
}

// After enable succeeded the key IS on the project: a later refusal (PUT 403)
// must not read as "nothing changed" to link_project; it is a partial result
// with an orphan record, like a failed check.
func TestGLSharedKeyLinkAfterEnableFailureIsPartial(t *testing.T) {
	e := newE3(t)
	e.existing()
	glShared(e.gl)
	e.gl.fail["PUT /api/v4/projects/21/deploy_keys/8"] = 403
	_, oe := e.do("link_project", e.linkArgs("linked-gl", "gl", "team/exist", false, nil))
	if oe == nil || oe.Code != "link_partial" {
		t.Fatalf("want link_partial, got %+v", oe)
	}
	if len(e.orphans()) != 1 {
		t.Fatalf("orphans %v", e.orphans())
	}
	if _, ok := e.find("linked-gl"); ok {
		t.Fatal("a registry row was written")
	}
}

// The registered key's comment differs (orch-vm): only type and body count. A
// different body or a different type with the same body never matches; neither
// do two matches. Then the ORIGINAL error stands (create_partial at deploy_key,
// http_status=400) and nothing is enabled.
func TestGLSharedKeyMatching(t *testing.T) {
	for _, tc := range []struct {
		name string
		keys []fakeKey
		ok   bool
	}{
		{"comment_differs", []fakeKey{{ID: 8, Title: "t", Key: glSharedLine}}, true},
		{"no_comment", []fakeKey{{ID: 8, Title: "t", Key: strings.TrimSuffix(glSharedLine, " orch-vm")}}, true},
		{"other_body", []fakeKey{{ID: 3, Title: glOtherTitle, Key: glOtherLine}}, false},
		{"other_type", []fakeKey{{ID: 4, Title: "t", Key: strings.Replace(glSharedLine, "ssh-ed25519", "ssh-rsa", 1)}}, false},
		{"none", nil, false},
		{"two", []fakeKey{{ID: 8, Title: "a", Key: glSharedLine}, {ID: 9, Title: "b", Key: c3Key()}}, false},
		{"zero_id", []fakeKey{{ID: 0, Title: "t", Key: glSharedLine}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newC3(t)
			glShared(c.gl)
			c.gl.mu.Lock()
			c.gl.instKeys = tc.keys
			c.gl.mu.Unlock()
			_, e := c.do("create_project", c.projectArgs(c3Name, nil))
			if tc.ok {
				if e != nil {
					t.Fatalf("create_project: %v", e.Code)
				}
				return
			}
			d := partialOf(t, e)
			if d.Step != "deploy_key" {
				t.Fatalf("detail %+v", d)
			}
			if !strings.Contains(c.logs.String(), "partial result at step=deploy_key provider_code=gitlab_refused http_status=400") {
				t.Fatalf("log: %q", c.logs.String())
			}
			if n := glCount(c, "POST /api/v4/projects/21/deploy_keys/") + glCount(c, "PUT "); n != 0 {
				t.Fatalf("%d enable/PUT requests: %v", n, c.gl.trace())
			}
		})
	}
}

func TestGLSharedKeyListPaging(t *testing.T) {
	ours := fakeKey{ID: 8, Title: "t", Key: glSharedLine}
	for _, tc := range []struct {
		name  string
		keys  []fakeKey
		ok    bool
		pages int
	}{
		{"second_page", append(glOthers(100), ours), true, 2},
		{"full_page_then_empty", glOthers(100), false, 2},
		{"tenth_page", append(glOthers(900), ours), true, 10},
		{"over_the_cap", append(glOthers(1000), ours), false, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newC3(t)
			glShared(c.gl)
			c.gl.mu.Lock()
			c.gl.instKeys = tc.keys
			c.gl.mu.Unlock()
			a := glSharedAPI(t, c)
			err := a.AddDeployKey(context.Background(), 21, "orchd demo", c3Key(), true)
			if tc.ok != (err == nil) {
				t.Fatalf("err %v", err)
			}
			if !tc.ok && (ErrCode(err) != CodeGitLabRefused || ErrStatus(err) != 400) {
				t.Fatalf("not the original error: %v status %d", err, ErrStatus(err))
			}
			if n := glCount(c, "GET /api/v4/deploy_keys?"); n != tc.pages {
				t.Fatalf("%d list pages, want %d", n, tc.pages)
			}
			for i, r := range c.gl.all() {
				if strings.HasPrefix(r.URI, "/api/v4/deploy_keys?") {
					u, _ := url.Parse(r.URI)
					if q := u.Query(); len(q) != 2 || q.Get("per_page") != "100" || q.Get("page") == "" {
						t.Fatalf("request %d: %s", i, r.URI)
					}
				}
			}
			if !tc.ok && glCount(c, "POST /api/v4/projects/21/deploy_keys/") != 0 {
				t.Fatal("enabled without a sure match")
			}
		})
	}
}

// Failures: a refused or failing list keeps the original error; a failure of
// enable, PUT or the check is create_partial with the NEW call's status.
func TestGLSharedKeyFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		inject func(f *c3GL)
		log    string
	}{
		{"list_403", func(f *c3GL) { f.fail["GET /api/v4/deploy_keys"] = 403 }, "provider_code=gitlab_refused http_status=400"},
		{"list_500", func(f *c3GL) { f.fail["GET /api/v4/deploy_keys"] = 500 }, "provider_code=gitlab_refused http_status=400"},
		{"enable_403", func(f *c3GL) { f.fail["POST /api/v4/projects/21/deploy_keys/8/enable"] = 403 }, "provider_code=gitlab_refused http_status=403"},
		{"put_500", func(f *c3GL) { f.fail["PUT /api/v4/projects/21/deploy_keys/8"] = 500 }, "provider_code=provider_unreachable http_status=500"},
		{"put_ignored", func(f *c3GL) {
			f.override = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == "PUT" {
					w.WriteHeader(200)
					fmt.Fprint(w, `{"id":8}`)
					return true
				}
				return false
			}
		}, "partial result at step=deploy_key\n"},
		{"key_not_listed", func(f *c3GL) {
			f.override = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == "GET" && r.URL.Path == "/api/v4/projects/21/deploy_keys" {
					fmt.Fprint(w, `[]`)
					return true
				}
				return false
			}
		}, "partial result at step=deploy_key\n"},
		{"other_key_listed", func(f *c3GL) {
			f.override = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == "GET" && r.URL.Path == "/api/v4/projects/21/deploy_keys" {
					fmt.Fprint(w, "["+fakeKey{ID: 8, Title: "t", Key: glOtherLine, CanPush: true}.json()+"]")
					return true
				}
				return false
			}
		}, "partial result at step=deploy_key\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newC3(t)
			glShared(c.gl)
			c.gl.mu.Lock()
			tc.inject(c.gl)
			c.gl.mu.Unlock()
			_, e := c.do("create_project", c.projectArgs(c3Name, nil))
			if d := partialOf(t, e); d.Step != "deploy_key" || !d.OrphanRecorded {
				t.Fatalf("detail %+v", d)
			}
			if _, ok := c.find(c3Name); ok {
				t.Fatal("registered")
			}
			out := c.logs.String()
			if !strings.Contains(out, tc.log) {
				t.Fatalf("log %q lacks %q", out, tc.log)
			}
			glNoLeak(t, c, out)
		})
	}
}

// Only a 400 or 422 refusal of the POST may start the fallback.
func TestGLSharedKeyNoFallbackOnOtherErrors(t *testing.T) {
	for _, st := range []int{401, 403, 404, 409, 429, 500, 502} {
		c := newC3(t)
		glShared(c.gl)
		c.gl.mu.Lock()
		c.gl.keyTaken = false
		c.gl.fail["POST /api/v4/projects/21/deploy_keys"] = st
		c.gl.mu.Unlock()
		err := glSharedAPI(t, c).AddDeployKey(context.Background(), 21, "orchd demo", c3Key(), true)
		if err == nil || ErrStatus(err) != st {
			t.Fatalf("%d: err %v", st, err)
		}
		if n := glCount(c, "GET /api/v4/deploy_keys"); n != 0 {
			t.Fatalf("%d: fallback ran (%d list requests)", st, n)
		}
	}
	for _, st := range []int{400, 422} {
		c := newC3(t)
		glShared(c.gl)
		c.gl.mu.Lock()
		c.gl.keyTaken = false
		c.gl.fail["POST /api/v4/projects/21/deploy_keys"] = st // the prefix refuses the fallback writes too
		c.gl.mu.Unlock()
		err := glSharedAPI(t, c).AddDeployKey(context.Background(), 21, "orchd demo", c3Key(), true)
		if err == nil || glCount(c, "GET /api/v4/deploy_keys") != 1 {
			t.Fatalf("%d: err %v trace %v", st, err, c.gl.trace())
		}
	}
}

func glNoLeak(t *testing.T, c *c3env, s string) {
	t.Helper()
	for _, bad := range []string{c3Canary, "REFLECT", glOtherTitle, glOtherBody, glSharedName, "orch-vm", "AAAAC3", "fingerprint", "deploy_keys/8", "key_id"} {
		if strings.Contains(s, bad) {
			t.Fatalf("output carries %q: %q", bad, s)
		}
	}
}

func TestGLSharedKeyNothingLeaks(t *testing.T) {
	for _, inject := range []func(f *c3GL){
		func(f *c3GL) {},
		func(f *c3GL) { f.instKeys = f.instKeys[:1] },
		func(f *c3GL) { f.fail["PUT /api/v4/projects/21/deploy_keys/8"] = 403 },
	} {
		c := newC3(t)
		glShared(c.gl)
		c.gl.mu.Lock()
		inject(c.gl)
		c.gl.mu.Unlock()
		r := c.wire("create_project", c.projectArgs(c3Name, nil))
		b, _ := json.Marshal(r)
		glNoLeak(t, c, string(b))
		glNoLeak(t, c, c.logs.String())
		glNoLeak(t, c, string(c.regFile()))
		for _, rq := range c.gl.all() {
			if strings.Contains(rq.Body+rq.URI, c3Canary) {
				t.Fatalf("token in a request: %v", rq)
			}
		}
	}
}

// K-D6: the enabled shared key is found by body in the project's own list and
// taken off THIS project only; the instance key stays.
func TestGLSharedKeyDetachTakesItOffThisProjectOnly(t *testing.T) {
	c := newC3(t)
	glShared(c.gl)
	c.gl.existP["team/demo"] = true
	a := glSharedAPI(t, c)
	ctx := context.Background()
	if err := a.AddDeployKey(ctx, 21, "orchd demo", c3Key(), true); err != nil {
		t.Fatal(err)
	}
	info, err := a.liveRepo(ctx, "team/demo")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := a.listDeployKeys(ctx, info)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := keyBody(c3Key())
	k, v := classifyKeys("gitlab", c3Name, body, keys)
	if v != keyOne || k.ID != 8 {
		t.Fatalf("verdict %v key %+v", v, k)
	}
	if err := a.removeDeployKey(ctx, info, k); err != nil {
		t.Fatal(err)
	}
	if n := glCount(c, "DELETE "); n != 1 || glCount(c, "DELETE /api/v4/projects/21/deploy_keys/8") != 1 {
		t.Fatalf("deletes %d: %v", n, c.gl.trace())
	}
	c.gl.mu.Lock()
	defer c.gl.mu.Unlock()
	if len(c.gl.projKeys) != 0 || len(c.gl.instKeys) != 2 {
		t.Fatalf("project keys %v instance keys %d", c.gl.projKeys, len(c.gl.instKeys))
	}
}

// K-D4: exactly three new rows, in their own table.
func TestGitLabSharedKeyRowsExact(t *testing.T) {
	want := []string{
		"GET ^/api/v4/deploy_keys$ q=per_page,page",
		"POST ^/api/v4/projects/" + reID + "/deploy_keys/" + reID + "/enable$ q=",
		"PUT ^/api/v4/projects/" + reID + "/deploy_keys/" + reID + "$ q=",
	}
	if got := rowStrings(gitlabSharedKeyRows); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("shared key rows\n%v\nwant\n%v", got, want)
	}
	if len(allowlist) != 9 || len(gitlabDeleteRows) != 3 || len(gitlabMRRows) != 2 || len(gitlabReviewRows) != 2 {
		t.Fatal("an older GitLab table changed")
	}
	for _, x := range []struct{ m, p, q string }{
		{"GET", "/api/v4/deploy_keys", "per_page=100&page=1"},
		{"GET", "/api/v4/deploy_keys", ""},
		{"POST", "/api/v4/projects/21/deploy_keys/8/enable", ""},
		{"PUT", "/api/v4/projects/21/deploy_keys/8", ""},
	} {
		q, _ := url.ParseQuery(x.q)
		if !allowed(x.m, x.p, q) {
			t.Errorf("%s %s?%s refused", x.m, x.p, x.q)
		}
	}
	c := newC3(t)
	a := glSharedAPI(t, c)
	for _, x := range []struct{ m, p, q string }{
		{"GET", "/api/v4/deploy_keys", "public=true"}, {"GET", "/api/v4/deploy_keys", "per_page=100&page=1&public=true"},
		{"POST", "/api/v4/deploy_keys", ""}, {"GET", "/api/v4/deploy_keys/8", ""}, {"PUT", "/api/v4/deploy_keys/8", ""},
		{"DELETE", "/api/v4/deploy_keys/8", ""}, {"PATCH", "/api/v4/deploy_keys/8", ""},
		{"POST", "/api/v4/projects/21/deploy_keys/8/disable", ""}, {"PUT", "/api/v4/projects/21/deploy_keys/8/enable", ""},
		{"POST", "/api/v4/projects/21/deploy_keys/8/enable", "x=1"}, {"PUT", "/api/v4/projects/21/deploy_keys/8", "can_push=true"},
		{"PUT", "/api/v4/projects/21/deploy_keys", ""}, {"PATCH", "/api/v4/projects/21/deploy_keys/8", ""},
		{"POST", "/api/v4/projects/21/deploy_keys/8", ""}, {"GET", "/api/v4/projects/21/deploy_keys/8", ""},
		{"PUT", "/api/v4/projects/team%2Fdemo/deploy_keys/8", ""}, {"POST", "/api/v4/projects/team%2Fdemo/deploy_keys/8/enable", ""},
		{"PUT", "/api/v4/projects/21/deploy_keys/..%2F8", ""}, {"PUT", "/api/v4/projects/21/deploy_keys/8/", ""},
		{"PUT", "/api/v4/projects/21", ""}, {"PUT", "/api/v4/groups/team", ""}, {"PUT", "/api/v4/projects/21/merge_requests/1", ""},
		{"POST", "/api/v4/users/1/keys", ""}, {"GET", "/api/v4/user/keys", ""}, {"GET", "/api/v4/keys/8", ""},
	} {
		q, _ := url.ParseQuery(x.q)
		if _, err := a.do(context.Background(), x.m, x.p, q, nil, 200); ErrCode(err) != CodeNotAllowlisted {
			t.Errorf("%s %s?%s: %v", x.m, x.p, x.q, err)
		}
	}
	c.noGLHits("off-list shared key requests handed to the sender")
}

// The PUT verb is spelled in the GitLab client only by the one row and the one
// sender of gitlab_shared_key.go; that file sends nothing else of its own and
// logs nothing.
func TestGitLabSharedKeySourceShape(t *testing.T) {
	af, err := parser.ParseFile(token.NewFileSet(), "gitlab_shared_key.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	lits := map[string]int{}
	sels := map[string]int{}
	ast.Inspect(af, func(n ast.Node) bool {
		if bl, ok := n.(*ast.BasicLit); ok && bl.Kind == token.STRING {
			lits[bl.Value]++
		}
		if se, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := se.X.(*ast.Ident); ok && id.Name == "http" {
				sels[se.Sel.Name]++
			}
		}
		return true
	})
	if lits[`"PUT"`] != 1 || sels["MethodPut"] != 1 || lits[`"DELETE"`] != 0 || lits[`"PATCH"`] != 0 || sels["MethodDelete"] != 0 || sels["MethodPatch"] != 0 {
		t.Fatalf("verbs: literals %v, http.%v", lits, sels)
	}
	b, _ := os.ReadFile("gitlab_shared_key.go")
	for _, bad := range []string{"a.hc.Do(", "http.NewRequest", "logf", "log.", "fmt.", "/disable", "permanently_remove"} {
		if strings.Contains(string(b), bad) {
			t.Errorf("gitlab_shared_key.go mentions %s", bad)
		}
	}
}
