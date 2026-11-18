package broker

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"aigate/internal/registrymsg"
)

// docs/53 (P-D1, P-D2): the groups panel. list_provider_groups lists every
// group the token can see, describe_group reads one group live, and
// delete_group also deletes an empty group this tool did not create (typed
// full path).

func wireJSON(t *testing.T, res any) string {
	t.Helper()
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// addProject registers a project whose remote is remotePath (provider gl).
func (c *c3env) addRemoteProject(id, remotePath string) {
	c.t.Helper()
	prov := "gl"
	if err := c.s.Registry.Update(func(r *Registry) error {
		rid := int64(21 + len(r.Projects))
		r.Projects = append(r.Projects, Project{ID: id, Path: c.root + "/" + id, Kind: "registered", Provider: &prov, Remote: &RemoteLink{Path: remotePath, ID: &rid}, Origin: OriginLinked})
		return nil
	}); err != nil {
		c.t.Fatal(err)
	}
}

func (c *c3env) addGitHub() {
	c.t.Helper()
	if err := c.s.Registry.Update(func(r *Registry) error {
		r.Providers = append(r.Providers, Provider{ID: "gh", Kind: "github", BaseURL: "https://api.github.com", SSHURL: "ssh://git@github.com", TokenRef: "gh-tok"})
		return nil
	}); err != nil {
		c.t.Fatal(err)
	}
}

// The panel needs no new row of the allowed GitLab API: the group list
// without min_access_level is an allowed use of the existing `GET groups` row,
// and one group is read through the existing `GET groups/{path}` row.
func TestGroupPanelNeedsNoNewAllowRow(t *testing.T) {
	q := func(s string) url.Values { v, _ := url.ParseQuery(s); return v }
	for _, tc := range []struct {
		m, p, q string
		want    bool
	}{
		{"GET", "/api/v4/groups", "order_by=path&sort=asc&per_page=100&page=1", true},
		{"GET", "/api/v4/groups", "min_access_level=40&order_by=path&sort=asc&per_page=100&page=1", true},
		{"GET", "/api/v4/groups/team%2Fsub", "", true},
		// still no other query key on the list (all_available, search, ...)
		{"GET", "/api/v4/groups", "all_available=true", false},
		{"GET", "/api/v4/groups", "search=x", false},
	} {
		if got := allowed(tc.m, tc.p, q(tc.q)); got != tc.want {
			t.Errorf("%s %s?%s: %v, want %v", tc.m, tc.p, tc.q, got, tc.want)
		}
	}
	if len(allowlist) != 9 || len(gitlabGroupRows) != 3 {
		t.Fatalf("tables changed: %d %d", len(allowlist), len(gitlabGroupRows))
	}
}

// ---------- list_provider_groups ----------

func TestListProviderGroupsArgsAndProviders(t *testing.T) {
	c := newC3(t)
	for _, raw := range []string{`{}`, `{"provider":"gl","x":1}`, `{"provider":"GL"}`, `{"provider":7}`, `[]`, `{"provider":"gl","provider":"gl"}`} {
		if _, e := c.s.Handlers["list_provider_groups"](t.Context(), json.RawMessage(raw)); codeOf(e) != "bad_request" {
			t.Errorf("%s: %v", raw, codeOf(e))
		}
	}
	c.wantCode("list_provider_groups", map[string]any{"provider": "ghost"}, "provider_unknown")
	c.addGitHub()
	c.wantCode("list_provider_groups", map[string]any{"provider": "gh"}, "not_supported_for_provider")
	c.noGLHits("refused lists")
	// a provider failure fails the list (nothing partial)
	c.gl.fail["GET /api/v4/groups"] = 500
	c.wantCode("list_provider_groups", map[string]any{"provider": "gl"}, "provider_unreachable")
	if strings.Contains(c.logs.String(), c3Canary) || strings.Contains(c.logs.String(), "REFLECT") {
		t.Fatalf("logs %q", c.logs.String())
	}
}

func TestListProviderGroupsRowsAndCounts(t *testing.T) {
	c := newC3(t)
	c.gl.mu.Lock()
	c.gl.groups["alpha"], c.gl.groups["team/zed"], c.gl.groups["team/sub/leaf"] = 12, 13, 14
	c.gl.mu.Unlock()
	c.addGroupRec("gl", "team/sub", 9)  // tool_created
	c.addGroupRec("gl", "team/zed", 99) // a stale record (another id): not this group
	c.addGroupRec("gl", "alpha-x", 12)  // the same id at another path: not this group
	c.addRemoteProject("p1", "Team/Sub/app")
	c.addRemoteProject("p2", "team/sub/leaf/deep")
	c.addRemoteProject("p3", "team/subway")
	c.addRemoteProject("p4", "teams/app")
	res, e := c.do("list_provider_groups", map[string]any{"provider": "gl"})
	if e != nil {
		t.Fatal(e.Code)
	}
	want := `{"groups":[` +
		`{"id":12,"name":"alpha","path":"alpha","registered_projects":0,"tool_created":false},` +
		`{"id":7,"name":"team","path":"team","registered_projects":3,"tool_created":false},` +
		`{"id":9,"name":"sub","path":"team/sub","registered_projects":2,"tool_created":true},` +
		`{"id":14,"name":"leaf","path":"team/sub/leaf","registered_projects":1,"tool_created":false},` +
		`{"id":13,"name":"zed","path":"team/zed","registered_projects":0,"tool_created":false}` +
		`],"provider":"gl","truncated":false}`
	if got := wireJSON(t, res); got != want {
		t.Fatalf("list\n%s\nwant\n%s", got, want)
	}
	// every group the token sees: no access level filter
	reqs := c.gl.all()
	if len(reqs) != 1 || reqs[0].Method != "GET" {
		t.Fatalf("requests %+v", reqs)
	}
	u, _ := url.Parse(reqs[0].URI)
	if u.Path != "/api/v4/groups" || u.Query().Has("min_access_level") || u.Query().Get("order_by") != "path" || u.Query().Get("per_page") != "100" || u.Query().Get("page") != "1" {
		t.Fatalf("request %s", reqs[0].URI)
	}
	for _, leak := range []string{c3Canary, "description", "REFLECT"} {
		if strings.Contains(wireJSON(t, res), leak) || strings.Contains(c.logs.String(), leak) {
			t.Errorf("leak %q", leak)
		}
	}
	// reads only, the registry is untouched
	before := c.regFile()
	c.do("list_provider_groups", map[string]any{"provider": "gl"})
	if len(c.gl.writes()) != 0 || string(before) != string(c.regFile()) {
		t.Fatal("the list wrote something")
	}
}

func TestListProviderGroupsSkipsAndCaps(t *testing.T) {
	page := func(start, n int) string {
		var parts []string
		for i := 0; i < n; i++ {
			parts = append(parts, fmt.Sprintf(`{"id":%d,"name":"G %d","path":"g%04d","full_path":"g%04d"}`, start+i, start+i, start+i, start+i))
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	// five full pages: the cap, truncated
	c := newC3(t)
	c.gl.listAll = []string{page(1000, 100), page(1100, 100), page(1200, 100), page(1300, 100), page(1400, 100), page(1500, 100)}
	res, e := c.do("list_provider_groups", map[string]any{"provider": "gl"})
	if e != nil {
		t.Fatal(e.Code)
	}
	var m struct {
		Groups    []map[string]any `json:"groups"`
		Truncated bool             `json:"truncated"`
	}
	json.Unmarshal([]byte(wireJSON(t, res)), &m)
	if len(m.Groups) != 500 || !m.Truncated || c.gl.hits() != 5 {
		t.Fatalf("%d rows truncated %v, %d requests", len(m.Groups), m.Truncated, c.gl.hits())
	}
	// an entry outside our path rules is skipped and the list says so
	c = newC3(t)
	c.gl.listAll = []string{`[{"id":5,"name":"ok","path":"okay","full_path":"okay"},{"id":6,"name":"Bad","path":"Bad_Path","full_path":"Bad_Path"},` +
		`{"id":7,"name":"deep","path":"e5","full_path":"a1/b2/c3/d4/e5"},{"id":0,"name":"zero","path":"zero","full_path":"zero"}]`}
	res, e = c.do("list_provider_groups", map[string]any{"provider": "gl"})
	if e != nil {
		t.Fatal(e.Code)
	}
	if got := wireJSON(t, res); got != `{"groups":[{"id":5,"name":"ok","path":"okay","registered_projects":0,"tool_created":false}],"provider":"gl","truncated":true}` {
		t.Fatalf("skipped: %s", got)
	}
	// a body that is not a group list fails the whole list
	c = newC3(t)
	c.gl.listAll = []string{`{"message":"` + c3Canary + `"}`}
	c.wantCode("list_provider_groups", map[string]any{"provider": "gl"}, "gitlab_refused")
}

// ---------- describe_group ----------

func describe(t *testing.T, c *c3env, path string) string {
	t.Helper()
	res, e := c.do("describe_group", map[string]any{"provider": "gl", "path": path})
	if e != nil {
		t.Fatalf("describe %s: %s", path, e.Code)
	}
	return wireJSON(t, res)
}

func TestDescribeGroupArgs(t *testing.T) {
	c := newC3(t)
	for _, raw := range []string{`{}`, `{"provider":"gl"}`, `{"path":"team"}`, `{"provider":"gl","path":"team","x":1}`, `{"provider":"gl","path":7}`,
		`{"provider":"gl","path":"Team"}`, `{"provider":"gl","path":"team/"}`, `{"provider":"gl","path":"team/../x"}`, `{"provider":"gl","path":"a1/b2/c3/d4/e5"}`,
		`{"provider":"gl","path":"team%2Fsub"}`, `{"provider":"gl","path":""}`, `{"provider":"GL","path":"team"}`} {
		if _, e := c.s.Handlers["describe_group"](t.Context(), json.RawMessage(raw)); codeOf(e) != "bad_request" {
			t.Errorf("%s: %v", raw, codeOf(e))
		}
	}
	c.wantCode("describe_group", map[string]any{"provider": "ghost", "path": "team"}, "provider_unknown")
	c.addGitHub()
	c.wantCode("describe_group", map[string]any{"provider": "gh", "path": "team"}, "not_supported_for_provider")
	c.noGLHits("refused describes")
}

func TestDescribeGroupStates(t *testing.T) {
	c := newC3(t)
	c.gl.mu.Lock()
	c.gl.groups["full"], c.gl.groups["broken"], c.gl.groups["moved"], c.gl.groups["arch"] = 40, 42, 43, 41
	c.gl.grpActive[40], c.gl.grpSubs[40] = 100, 3
	c.gl.grpArchived[41], c.gl.grpSubs[41] = 2, 1
	c.gl.mu.Unlock()
	c.gl.fail["GET /api/v4/groups/broken"] = 500
	c.gl.fail["GET /api/v4/groups/moved"] = 301
	c.gl.fail["GET /api/v4/groups/gone-moved"] = 301
	c.addGroupRec("gl", "team/sub", 9)    // ok, recorded
	c.addGroupRec("gl", "gone", 50)       // recorded, missing
	c.addGroupRec("gl", "team", 8)        // recorded, GitLab says id 7: changed
	c.addGroupRec("gl", "gone-moved", 51) // recorded, redirected: changed
	c.addRemoteProject("p1", "team/sub/app")
	for path, want := range map[string]string{
		"team/sub":   `{"capped":false,"id":9,"name":"sub","path":"team/sub","project_count":0,"registered_projects":1,"state":"ok","subgroup_count":0,"tool_created":true}`,
		"arch":       `{"capped":false,"id":41,"name":"arch","path":"arch","project_count":2,"registered_projects":0,"state":"ok","subgroup_count":1,"tool_created":false}`,
		"full":       `{"capped":true,"id":40,"name":"full","path":"full","project_count":100,"registered_projects":0,"state":"ok","subgroup_count":3,"tool_created":false}`,
		"ghost":      `{"capped":false,"id":0,"name":"","path":"ghost","project_count":0,"registered_projects":0,"state":"missing","subgroup_count":0,"tool_created":false}`,
		"moved":      `{"capped":false,"id":0,"name":"","path":"moved","project_count":0,"registered_projects":0,"state":"missing","subgroup_count":0,"tool_created":false}`,
		"gone":       `{"capped":false,"id":50,"name":"","path":"gone","project_count":0,"registered_projects":0,"state":"missing","subgroup_count":0,"tool_created":true}`,
		"team":       `{"capped":false,"id":7,"name":"","path":"team","project_count":0,"registered_projects":1,"state":"changed","subgroup_count":0,"tool_created":true}`,
		"gone-moved": `{"capped":false,"id":51,"name":"","path":"gone-moved","project_count":0,"registered_projects":0,"state":"changed","subgroup_count":0,"tool_created":true}`,
		"broken":     `{"capped":false,"id":0,"name":"","path":"broken","project_count":0,"registered_projects":0,"state":"unknown","subgroup_count":0,"tool_created":false}`,
	} {
		if got := describe(t, c, path); got != want {
			t.Errorf("%s:\n%s\nwant\n%s", path, got, want)
		}
	}
	// a count that fails is unknown (the group itself was read)
	c.gl.fail["GET /api/v4/groups/9/subgroups"] = 403
	if got := describe(t, c, "team/sub"); got != `{"capped":false,"id":9,"name":"","path":"team/sub","project_count":0,"registered_projects":1,"state":"unknown","subgroup_count":0,"tool_created":true}` {
		t.Fatalf("refused count: %s", got)
	}
	logs := c.logs.String()
	for _, leak := range []string{c3Canary, "REFLECT", "description"} {
		if strings.Contains(logs, leak) {
			t.Errorf("log leaks %q", leak)
		}
	}
	if len(c.gl.writes()) != 0 {
		t.Fatal("describe wrote")
	}
	// the path is used in the URL only escaped, after the shape rule
	for _, r := range c.gl.all() {
		if strings.HasPrefix(r.URI, "/api/v4/groups/team/") {
			t.Fatalf("unescaped path %s", r.URI)
		}
	}
}

// ---------- delete_group of a group this tool did not create ----------

// newFreeGroup: provider gl, GitLab group team/free (id 12, empty) with no record.
func newFreeGroup(t *testing.T) *c3env {
	t.Helper()
	c := newGroupDel(t) // the record of team/sub stays
	c.gl.mu.Lock()
	c.gl.groups["team/free"] = 12
	c.gl.mu.Unlock()
	return c
}

func (c *c3env) freeArgs(mod func(f map[string]any)) map[string]any {
	f := delGroupFields("team/free", "12", "team/free")
	if mod != nil {
		mod(f)
	}
	return c.signedArgs(c.alice, registrymsg.ActionDeleteGroup, "gl", f)
}

func TestDeleteUnrecordedGroupByFullPath(t *testing.T) {
	c := newFreeGroup(t)
	before := c.regFile()
	res, e := c.do("delete_group", c.freeArgs(nil))
	if e != nil {
		t.Fatal(e.Code)
	}
	if got := wireJSON(t, res); got != `{"group":"team/free","state":"requested"}` {
		t.Fatalf("result %s", got)
	}
	w := c.gl.writes()
	if len(w) != 1 || w[0].Method != "DELETE" || w[0].URI != "/api/v4/groups/12" {
		t.Fatalf("writes %+v", w)
	}
	if tr := strings.Join(c.gl.trace(), "|"); tr != "GET /groups/team%2Ffree|GET /groups/12/projects|GET /groups/12/projects|GET /groups/12/subgroups|DELETE /groups/12" {
		t.Fatalf("requests %s", tr)
	}
	// no record: the registry is not written at all
	if string(before) != string(c.regFile()) {
		t.Fatal("the registry changed")
	}
	if recs := c.groupRecs(); len(recs) != 1 || recs[0].Path != "team/sub" {
		t.Fatalf("records %+v", recs)
	}
	for _, leak := range []string{c3Canary, "REFLECT", "team/free"} {
		if strings.Contains(c.logs.String(), leak) {
			t.Fatalf("log leaks %q: %q", leak, c.logs.String())
		}
	}
}

func TestDeleteUnrecordedGroupRefusals(t *testing.T) {
	// before the signature: no ID burnt, GitLab not asked
	c := newFreeGroup(t)
	c.refusedNoBurnGL("delete_group", c.freeArgs(func(f map[string]any) { f["confirm_name"] = "free" }), "confirm_mismatch")
	c.refusedNoBurnGL("delete_group", c.freeArgs(func(f map[string]any) { f["confirm_name"] = "team" }), "confirm_mismatch")
	c.refusedNoBurnGL("delete_group", c.freeArgs(func(f map[string]any) { f["confirm_name"] = "team/sub" }), "confirm_mismatch")
	a := c.freeArgs(nil)
	a["confirm_name"] = "team/free/"
	c.refusedNoBurnGL("delete_group", a, "bad_request")
	// a recorded group still takes its last segment, not the full path
	c.refusedNoBurnGL("delete_group", c.delGroupArgs(func(f map[string]any) { f["confirm_name"] = "team/sub" }), "confirm_mismatch")
	// a registered project inside an unrecorded group (case folded)
	cc := newFreeGroup(t)
	cc.addRemoteProject("inside", "Team/Free/app")
	cc.refusedNoBurnGL("delete_group", cc.freeArgs(nil), "group_in_use")

	// after the signature: ID burnt, no DELETE, registry unchanged
	for name, tc := range map[string]struct {
		setup func(c *c3env)
		mod   func(f map[string]any)
		code  string
	}{
		"signed id is not the live id": {nil, func(f map[string]any) { f["group_id"] = "13" }, "remote_changed"},
		"group gone (404)":             {func(c *c3env) { delete(c.gl.groups, "team/free") }, nil, "remote_changed"},
		"read redirected":              {func(c *c3env) { c.gl.fail["GET /api/v4/groups/team%2Ffree"] = 301 }, nil, "remote_changed"},
		"a project":                    {func(c *c3env) { c.gl.grpActive[12] = 1 }, nil, "group_not_empty"},
		"a subgroup":                   {func(c *c3env) { c.gl.grpSubs[12] = 1 }, nil, "group_not_empty"},
		"a full page":                  {func(c *c3env) { c.gl.grpArchived[12] = 100 }, nil, "group_not_empty"},
		"hourly limit spent":           {func(c *c3env) { c.s.State.DeleteGroup = NewHourlyLimiter(1, nil); c.s.State.DeleteGroup.Allow() }, nil, "rate_limited"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newFreeGroup(t)
			if tc.setup != nil {
				c.gl.mu.Lock()
				tc.setup(c)
				c.gl.mu.Unlock()
			}
			c.refusedBurnt(c.freeArgs(tc.mod), tc.code)
		})
	}
	// busy: the same lock key as a recorded group
	c = newFreeGroup(t)
	if !c.s.lockName(groupLockKey("gl", "team/free")) {
		t.Fatal("lock")
	}
	c.refusedBurnt(c.freeArgs(nil), "busy")
	c.s.unlockName(groupLockKey("gl", "team/free"))
}

func TestDeleteUnrecordedGroupUncertainLeavesRegistry(t *testing.T) {
	for name, setup := range map[string]func(c *c3env){
		"500": func(c *c3env) { c.gl.grpDelStatus = 500 },
		"200": func(c *c3env) { c.gl.grpDelStatus = 200 },
	} {
		t.Run(name, func(t *testing.T) {
			c := newFreeGroup(t)
			before := c.regFile()
			setup(c)
			a := c.freeArgs(nil)
			c.wantCode("delete_group", a, "delete_group_partial")
			if c.groupDeletes() != 1 || string(before) != string(c.regFile()) {
				t.Fatalf("deletes %d, registry changed %v", c.groupDeletes(), string(before) != string(c.regFile()))
			}
			c.wantCode("delete_group", a, "request_reused")
			if c.groupDeletes() != 1 {
				t.Fatal("retried")
			}
		})
	}
	// an unrecorded group's success never writes the registry: a registry
	// that cannot be written does not turn it into an uncertain outcome
	c := newFreeGroup(t)
	wrote := false
	c.s.Registry.opts.failAt = func(string) error {
		if c.groupDeletes() > 0 {
			wrote = true
			return os.ErrPermission
		}
		return nil
	}
	if _, e := c.do("delete_group", c.freeArgs(nil)); e != nil || wrote {
		t.Fatalf("code %v, registry written %v", codeOf(e), wrote)
	}
	c.s.Registry.opts.failAt = nil
	// a provider refusal of an unrecorded group: nothing deleted, nothing written
	c = newFreeGroup(t)
	c.gl.grpDelStatus = 403
	c.wantCode("delete_group", c.freeArgs(nil), "remove_refused")
}

func TestGroupPanelOpsRegistered(t *testing.T) {
	if defaultOpTimeouts["list_provider_groups"] != 60*time.Second || defaultOpTimeouts["describe_group"] != 30*time.Second {
		t.Fatalf("timeouts %v %v", defaultOpTimeouts["list_provider_groups"], defaultOpTimeouts["describe_group"])
	}
	c := newC3(t)
	for _, op := range []string{"list_provider_groups", "describe_group"} {
		if c.s.Handlers[op] == nil {
			t.Errorf("%s not registered", op)
		}
	}
}
