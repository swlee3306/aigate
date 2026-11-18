package broker

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"aigate/internal/registrymsg"
)

// docs/52 (G-D2..G-D4, G-D6): create_group records the group, the read op
// list_created_groups, and the signed op delete_group.

// addGroupRec stores a record of a group this tool created.
func (c *c3env) addGroupRec(provider, path string, id int64) {
	c.t.Helper()
	if err := c.s.Registry.Update(func(r *Registry) error {
		r.Groups = append(r.Groups, groupRec(provider, path, id))
		return nil
	}); err != nil {
		c.t.Fatal(err)
	}
}

func (c *c3env) groupRecs() []CreatedGroup { return c.s.Registry.Snapshot().Groups }

func delGroupFields(path, id, confirm string) map[string]any {
	return delGroupFieldsN(path, id, confirm, "0", "0") // an empty group (docs/55: 0/0)
}

// delGroupFieldsN: the fields of a group with contents (docs/55 X-D1) and no
// registered project inside (docs/56 Y-D1: 0 and the hash of no id).
func delGroupFieldsN(path, id, confirm, projects, subgroups string) map[string]any {
	return map[string]any{"group_path": path, "group_id": id, "confirm_name": confirm, "expected_projects": projects, "expected_subgroups": subgroups,
		"expected_registered": "0", "registered_sha256": registrymsg.RegisteredSHA256(nil)}
}

// delGroupArgs: signed delete_group args (provider gl) for the record team/sub (id 9).
func (c *c3env) delGroupArgs(mod func(f map[string]any)) map[string]any {
	f := delGroupFields("team/sub", "9", "sub")
	if mod != nil {
		mod(f)
	}
	return c.signedArgs(c.alice, registrymsg.ActionDeleteGroup, "gl", f)
}

// newGroupDel: provider gl with the record of team/sub (GitLab id 9, empty).
func newGroupDel(t *testing.T) *c3env {
	t.Helper()
	c := newC3(t)
	c.addGroupRec("gl", "team/sub", 9)
	return c
}

func (c *c3env) groupDeletes() int {
	n := 0
	for _, r := range c.gl.all() {
		if r.Method == "DELETE" {
			n++
		}
	}
	return n
}

// refusedNoBurnGL: the op refuses with code twice with the same args (the
// request ID is NOT burnt), GitLab saw nothing, the state files are unchanged.
func (c *c3env) refusedNoBurnGL(op string, a map[string]any, code string) {
	c.t.Helper()
	before := c.snap()
	for i := 0; i < 2; i++ {
		c.wantCode(op, a, code)
	}
	c.noGLHits(op + " " + code)
	c.mustEqual(before, op+" "+code)
}

// refusedBurnt: the op refuses with code, sends no DELETE, leaves the
// registry as it was, and the same args are then request_reused.
func (c *c3env) refusedBurnt(a map[string]any, code string) {
	c.t.Helper()
	before := c.regFile()
	c.wantCode("delete_group", a, code)
	if c.groupDeletes() != 0 {
		c.t.Fatalf("%s: a DELETE was sent: %v", code, c.gl.trace())
	}
	if string(before) != string(c.regFile()) {
		c.t.Fatalf("%s: the registry changed", code)
	}
	c.wantCode("delete_group", a, "request_reused")
}

// ---------- create_group records the group ----------

func TestCreateGroupRecordsTheGroup(t *testing.T) {
	c := newC3(t)
	res, e := c.do("create_group", c.groupArgs("newg", "newg", ""))
	if e != nil {
		t.Fatal(e.Code)
	}
	b, _ := json.Marshal(res)
	if string(b) != `{"group":{"name":"newg","path":"newg","tracked":true},"provider":"gl"}` {
		t.Fatalf("result %s", b)
	}
	if _, e := c.do("create_group", c.groupArgs("kid", "kid", "team")); e != nil {
		t.Fatal(e.Code)
	}
	recs := c.groupRecs()
	if len(recs) != 2 || recs[0].Provider != "gl" || recs[0].Path != "newg" || recs[0].ID <= 0 || recs[0].CreatedAt != "2026-11-09T12:00:00Z" ||
		recs[1].Path != "team/kid" || recs[1].ID == recs[0].ID {
		t.Fatalf("records %+v", recs)
	}
	c.gl.mu.Lock()
	idNew, idKid := c.gl.groups["newg"], c.gl.groups["team/kid"]
	c.gl.mu.Unlock()
	if recs[0].ID != idNew || recs[1].ID != idKid {
		t.Fatalf("ids %+v, GitLab %d %d", recs, idNew, idKid)
	}
	// a refusal or an error before the POST records nothing
	c.wantCode("create_group", c.groupArgs("newg", "newg", ""), "group_exists")
	c.gl.fail["POST /api/v4/groups"] = 403
	c.wantCode("create_group", c.groupArgs("g3", "g3", ""), "gitlab_refused")
	if len(c.groupRecs()) != 2 {
		t.Fatalf("records after refusals: %+v", c.groupRecs())
	}
}

// A stale record of the same path (the group was deleted outside this tool
// and GitLab has just made a new one there) is replaced by the new group.
func TestCreateGroupReplacesAStaleRecordOfThePath(t *testing.T) {
	c := newC3(t)
	c.addGroupRec("gl", "newg", 4242)
	if _, e := c.do("create_group", c.groupArgs("newg", "newg", "")); e != nil {
		t.Fatal(e.Code)
	}
	recs := c.groupRecs()
	if len(recs) != 1 || recs[0].Path != "newg" || recs[0].ID == 4242 {
		t.Fatalf("records %+v", recs)
	}
}

func TestCreateGroupRecordWriteFailureIsUntracked(t *testing.T) {
	c := newC3(t)
	c.s.Registry.opts.failAt = func(stage string) error {
		if len(c.gl.writes()) > 0 {
			return os.ErrPermission
		}
		return nil
	}
	res, e := c.do("create_group", c.groupArgs("newg", "newg", ""))
	c.s.Registry.opts.failAt = nil
	if e != nil {
		t.Fatalf("the group was created: the answer must be ok (%s)", e.Code)
	}
	b, _ := json.Marshal(res)
	if string(b) != `{"group":{"name":"newg","path":"newg","tracked":false},"provider":"gl"}` {
		t.Fatalf("result %s", b)
	}
	if len(c.groupRecs()) != 0 {
		t.Fatalf("records %+v", c.groupRecs())
	}
	logs := c.logs.String()
	if !strings.Contains(logs, createGroupUntrackedLog) || strings.Contains(logs, "newg") || strings.Contains(logs, c3Canary) {
		t.Fatalf("logs %q", logs)
	}
}

// ---------- list_created_groups ----------

func listCreated(t *testing.T, c *c3env, provider string) map[string]any {
	t.Helper()
	res, e := c.do("list_created_groups", map[string]any{"provider": provider})
	if e != nil {
		t.Fatalf("list: %s", e.Code)
	}
	b, _ := json.Marshal(res)
	var m map[string]any
	json.Unmarshal(b, &m)
	return m
}

func TestListCreatedGroupsArgsAndProviders(t *testing.T) {
	c := newC3(t)
	for _, raw := range []string{`{}`, `{"provider":"gl","x":1}`, `{"provider":"GL"}`, `{"provider":7}`, `[]`, `{"provider":"gl","provider":"gl"}`} {
		if _, e := c.s.Handlers["list_created_groups"](t.Context(), json.RawMessage(raw)); codeOf(e) != "bad_request" {
			t.Errorf("%s: %v", raw, codeOf(e))
		}
	}
	c.wantCode("list_created_groups", map[string]any{"provider": "ghost"}, "provider_unknown")
	if err := c.s.Registry.Update(func(r *Registry) error {
		r.Providers = append(r.Providers, Provider{ID: "gh", Kind: "github", BaseURL: "https://api.github.com", SSHURL: "ssh://git@github.com", TokenRef: "gh-tok"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c.wantCode("list_created_groups", map[string]any{"provider": "gh"}, "not_supported_for_provider")
	c.noGLHits("refused lists")
	if m := listCreated(t, c, "gl"); fmt.Sprint(m["groups"]) != "[]" || m["provider"] != "gl" {
		t.Fatalf("empty list: %v", m)
	}
}

func TestListCreatedGroupsStatesAndCounts(t *testing.T) {
	c := newC3(t)
	c.gl.mu.Lock()
	c.gl.groups["full"], c.gl.groups["arch"], c.gl.groups["broken"] = 40, 41, 42
	c.gl.grpActive[40], c.gl.grpSubs[40] = 100, 3
	c.gl.grpArchived[41] = 2
	c.gl.mu.Unlock()
	c.gl.fail["GET /api/v4/groups/broken"] = 500
	c.addGroupRec("gl", "team/sub", 9) // ok, empty
	c.addGroupRec("gl", "gone", 50)    // missing (404)
	c.addGroupRec("gl", "team", 8)     // changed (GitLab says id 7)
	c.addGroupRec("gl", "full", 40)    // ok, capped
	c.addGroupRec("gl", "arch", 41)    // ok, two archived projects
	c.addGroupRec("gl", "broken", 42)  // unknown (500)
	// another provider's record is never listed
	if err := c.s.AddProviderChecked(Provider{ID: "gl2", Kind: "gitlab", BaseURL: c.gl.URL, SSHURL: "ssh://git@10.0.0.9", TokenRef: "gl-admin"}); err != nil {
		t.Fatal(err)
	}
	c.addGroupRec("gl2", "secret-grp", 77)
	m := listCreated(t, c, "gl")
	b, _ := json.Marshal(m)
	want := `{"groups":[` +
		`{"capped":false,"created_at":"2026-11-18T01:02:03Z","id":9,"name":"sub","path":"team/sub","project_count":0,"state":"ok","subgroup_count":0},` +
		`{"capped":false,"created_at":"2026-11-18T01:02:03Z","id":50,"name":"","path":"gone","project_count":0,"state":"missing","subgroup_count":0},` +
		`{"capped":false,"created_at":"2026-11-18T01:02:03Z","id":8,"name":"","path":"team","project_count":0,"state":"changed","subgroup_count":0},` +
		`{"capped":true,"created_at":"2026-11-18T01:02:03Z","id":40,"name":"full","path":"full","project_count":100,"state":"ok","subgroup_count":3},` +
		`{"capped":false,"created_at":"2026-11-18T01:02:03Z","id":41,"name":"arch","path":"arch","project_count":2,"state":"ok","subgroup_count":0},` +
		`{"capped":false,"created_at":"2026-11-18T01:02:03Z","id":42,"name":"","path":"broken","project_count":0,"state":"unknown","subgroup_count":0}` +
		`],"provider":"gl"}`
	if string(b) != want {
		t.Fatalf("list\n%s\nwant\n%s", b, want)
	}
	for _, leak := range []string{c3Canary, "REFLECT", "secret-grp", "description", "x0"} {
		if strings.Contains(string(b), leak) || strings.Contains(c.logs.String(), leak) {
			t.Errorf("leak %q", leak)
		}
	}
	// reads only
	if w := c.gl.writes(); len(w) != 0 {
		t.Fatalf("writes %v", w)
	}
	// a count that GitLab refuses is unknown too (the group itself was read)
	c.gl.fail["GET /api/v4/groups/9/subgroups"] = 403
	m = listCreated(t, c, "gl")
	if g := m["groups"].([]any)[0].(map[string]any); g["state"] != "unknown" || g["name"] != "" {
		t.Fatalf("refused count: %v", g)
	}
	// the registry is not touched by a list
	before := c.regFile()
	listCreated(t, c, "gl")
	if string(before) != string(c.regFile()) {
		t.Fatal("the list wrote the registry")
	}
}

func TestListCreatedGroupsHoldsAtMost200(t *testing.T) {
	c := newC3(t)
	if err := c.s.Registry.Update(func(r *Registry) error {
		for i := 1; i <= maxGroups; i++ {
			r.Groups = append(r.Groups, groupRec("gl", fmt.Sprintf("g%d", 100+i), int64(1000+i)))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.s.Registry.Update(func(r *Registry) error { r.Groups = append(r.Groups, groupRec("gl", "one-more", 5)); return nil }); err == nil {
		t.Fatal("201 records")
	}
	m := listCreated(t, c, "gl")
	if n := len(m["groups"].([]any)); n != maxGroups {
		t.Fatalf("%d rows", n)
	}
}

// ---------- delete_group: refusals before the signature (no ID burnt) ----------

func TestDeleteGroupShapeRefusalsBurnNoID(t *testing.T) {
	c := newGroupDel(t)
	// no signature, no change, wrong change: no ID burnt either
	a := c.delGroupArgs(nil)
	delete(a, "signature")
	c.refusedNoBurnGL("delete_group", a, "not_signed")
	a = c.delGroupArgs(nil)
	a["change"] = ""
	c.refusedNoBurnGL("delete_group", a, "change_mismatch")
	a = c.delGroupArgs(nil)
	a["group_id"] = "10" // the signer saw 9; (team/sub, 10) has no record: the full path must be typed (docs/53)
	c.refusedNoBurnGL("delete_group", a, "confirm_mismatch")
	// strict args
	for _, k := range []string{"group_path", "group_id", "confirm_name", "expected_projects", "expected_subgroups", "expected_registered", "registered_sha256",
		"id", "request", "issued"} {
		a := c.delGroupArgs(nil)
		delete(a, k)
		_, e := c.do("delete_group", a)
		if e == nil {
			t.Fatalf("without %s accepted", k)
		}
	}
	a = c.delGroupArgs(nil)
	a["extra"] = true
	c.refusedNoBurnGL("delete_group", a, "bad_request")
	// shapes
	for name, mod := range map[string]func(f map[string]any){
		"path upper":     func(f map[string]any) { f["group_path"] = "Team/sub" },
		"path five":      func(f map[string]any) { f["group_path"] = "a1/b2/c3/d4/e5" },
		"id zero":        func(f map[string]any) { f["group_id"] = "0" },
		"id lead zero":   func(f map[string]any) { f["group_id"] = "09" },
		"confirm slash":  func(f map[string]any) { f["confirm_name"] = "team/sub/" },
		"confirm upper":  func(f map[string]any) { f["confirm_name"] = "Sub" },
		"confirm empty":  func(f map[string]any) { f["confirm_name"] = "" },
		"path traversal": func(f map[string]any) { f["group_path"] = "team/../sub" },
		// docs/55 (X-D1)
		"projects 100":       func(f map[string]any) { f["expected_projects"] = "100" },
		"projects 01":        func(f map[string]any) { f["expected_projects"] = "01" },
		"projects -1":        func(f map[string]any) { f["expected_projects"] = "-1" },
		"projects empty":     func(f map[string]any) { f["expected_projects"] = "" },
		"subgroups text":     func(f map[string]any) { f["expected_subgroups"] = "two" },
		"subgroups a number": func(f map[string]any) { f["expected_subgroups"] = 2 },
		// docs/56 (Y-D1)
		"registered 100":   func(f map[string]any) { f["expected_registered"] = "100" },
		"registered 01":    func(f map[string]any) { f["expected_registered"] = "01" },
		"registered empty": func(f map[string]any) { f["expected_registered"] = "" },
		"hash upper":       func(f map[string]any) { f["registered_sha256"] = strings.ToUpper(registrymsg.RegisteredSHA256(nil)) },
		"hash short":       func(f map[string]any) { f["registered_sha256"] = "e3b0" },
	} {
		f := delGroupFields("team/sub", "9", "sub")
		mod(f)
		a := c.delGroupArgs(nil)
		for k, v := range f {
			a[k] = v
		}
		t.Log(name)
		c.refusedNoBurnGL("delete_group", a, "bad_request")
	}
	// docs/53: no record of (provider, path, id) is no longer a refusal; the
	// typed name must then be the full path (groupview_test.go has the rest)
	for name, f := range map[string]map[string]any{
		"unrecorded, last segment typed": delGroupFields("team/other", "11", "other"),
		"record id differs":              delGroupFields("team/sub", "10", "sub"),
		"record path other":              delGroupFields("team/other", "9", "other"),
	} {
		t.Log(name)
		c.refusedNoBurnGL("delete_group", c.signedArgs(c.alice, registrymsg.ActionDeleteGroup, "gl", f), "confirm_mismatch")
	}
	// the typed name must be the recorded path's last segment, exactly (not the full path)
	c.refusedNoBurnGL("delete_group", c.delGroupArgs(func(f map[string]any) { f["confirm_name"] = "team" }), "confirm_mismatch")
	c.refusedNoBurnGL("delete_group", c.delGroupArgs(func(f map[string]any) { f["confirm_name"] = "team/sub" }), "confirm_mismatch")
	// docs/55: with contents the typed name is the FULL path, recorded group or not
	for _, n := range [][2]string{{"3", "2"}, {"1", "0"}, {"0", "1"}} {
		c.refusedNoBurnGL("delete_group", c.signedArgs(c.alice, registrymsg.ActionDeleteGroup, "gl", delGroupFieldsN("team/sub", "9", "sub", n[0], n[1])), "confirm_mismatch")
	}
	// a registered project's remote inside the group: docs/56 replaces
	// group_in_use for the SAME provider; signed without it (0 and the empty
	// hash), the registry differs from what was signed (shape stage)
	for _, remote := range []string{"team/sub/app", "team/sub/deeper/app", "Team/Sub/app"} {
		cc := newGroupDel(t)
		prov, rid := "gl", int64(21)
		if err := cc.s.Registry.Update(func(r *Registry) error {
			r.Projects = append(r.Projects, Project{ID: "inside", Path: cc.root + "/inside", Kind: "registered", Provider: &prov, Remote: &RemoteLink{Path: remote, ID: &rid}, Origin: OriginLinked})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		cc.refusedNoBurnGL("delete_group", cc.delGroupArgs(nil), "group_changed")
		cc.refusedNoBurnGL("delete_group", cc.signedArgs(cc.alice, registrymsg.ActionDeleteGroup, "gl", delGroupFieldsN("team/sub", "9", "team/sub", "3", "2")), "group_changed")
	}
	// a project of a sibling group with the same prefix is not inside
	cc := newGroupDel(t)
	prov, rid := "gl", int64(21)
	if err := cc.s.Registry.Update(func(r *Registry) error {
		r.Projects = append(r.Projects, Project{ID: "beside", Path: cc.root + "/beside", Kind: "registered", Provider: &prov, Remote: &RemoteLink{Path: "team/subway", ID: &rid}, Origin: OriginLinked})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, e := cc.do("delete_group", cc.delGroupArgs(nil)); e != nil {
		t.Fatalf("sibling prefix: %s", e.Code)
	}
	// provider: unknown, or not GitLab
	c.refusedNoBurnGL("delete_group", c.signedArgs(c.alice, registrymsg.ActionDeleteGroup, "ghost", delGroupFields("team/sub", "9", "sub")), "provider_unknown")
	if err := c.s.Registry.Update(func(r *Registry) error {
		r.Providers = append(r.Providers, Provider{ID: "gh", Kind: "github", BaseURL: "https://api.github.com", SSHURL: "ssh://git@github.com", TokenRef: "gh-tok"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c.refusedNoBurnGL("delete_group", c.signedArgs(c.alice, registrymsg.ActionDeleteGroup, "gh", delGroupFields("team/sub", "9", "sub")), "not_supported_for_provider")
	if len(c.groupRecs()) != 1 {
		t.Fatal("record changed")
	}
}

func TestDeleteGroupSignatureRefusals(t *testing.T) {
	c := newGroupDel(t)
	bob := newSSHTestSigner(t, "bob") // not in the signer list
	c.refusedNoBurnGL("delete_group", c.signedArgs(bob, registrymsg.ActionDeleteGroup, "gl", delGroupFields("team/sub", "9", "sub")), "unknown_signer")
	// a signature over other fields (the change hash of another group)
	a := c.delGroupArgs(nil)
	other := c.signedArgs(c.alice, registrymsg.ActionDeleteGroup, "gl", delGroupFields("team/sub", "9", "sub"))
	a["signature"] = other["signature"]
	c.wantCode("delete_group", a, "bad_signature")
	if c.groupDeletes() != 0 || len(c.groupRecs()) != 1 {
		t.Fatal("a bad signature changed something")
	}
	// the signed change differs from the request: change_mismatch (the
	// registry rules pass for both)
	c.addGroupRec("gl", "team", 7)
	signed := c.signedArgs(c.alice, registrymsg.ActionDeleteGroup, "gl", delGroupFields("team", "7", "team"))
	for k, v := range delGroupFields("team/sub", "9", "sub") {
		signed[k] = v
	}
	c.wantCode("delete_group", signed, "change_mismatch")
	if c.groupDeletes() != 0 {
		t.Fatal("DELETE after change_mismatch")
	}
	// a stale signature
	c.now = c.now.Add(10 * time.Minute)
	c.wantCode("delete_group", c.signedArgsWith(c.alice, registrymsg.ActionDeleteGroup, "gl", delGroupFields("team/sub", "9", "sub"),
		registrymsg.NewRequestID(), wNow, "aigate-registry"), "stale_signature")
	if c.groupDeletes() != 0 || len(c.groupRecs()) != 2 {
		t.Fatal("stale signature changed something")
	}
}

// ---------- delete_group: refusals after the signature (ID burnt) ----------

func TestDeleteGroupLiveChecks(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(c *c3env)
		code  string
	}{
		"group gone (404)":     {func(c *c3env) { delete(c.gl.groups, "team/sub") }, "remote_changed"},
		"other id at the path": {func(c *c3env) { c.gl.groups["team/sub"] = 99 }, "remote_changed"},
		"read redirected":      {func(c *c3env) { c.gl.fail["GET /api/v4/groups/team%2Fsub"] = 301 }, "remote_changed"},
		"read refused":         {func(c *c3env) { c.gl.fail["GET /api/v4/groups/team%2Fsub"] = 403 }, "gitlab_refused"},
		"read 500":             {func(c *c3env) { c.gl.fail["GET /api/v4/groups/team%2Fsub"] = 500 }, "provider_unreachable"},
		// docs/55: signed 0/0, the live counts differ: group_changed
		"a project":              {func(c *c3env) { c.gl.grpActive[9] = 1 }, "group_changed"},
		"an archived project":    {func(c *c3env) { c.gl.grpArchived[9] = 1 }, "group_changed"},
		"a subgroup":             {func(c *c3env) { c.gl.grpSubs[9] = 1 }, "group_changed"},
		"a full page (capped)":   {func(c *c3env) { c.gl.grpActive[9] = 150 }, "group_too_large"},
		"count refused":          {func(c *c3env) { c.gl.fail["GET /api/v4/groups/9/projects"] = 403 }, "gitlab_refused"},
		"count unreachable":      {func(c *c3env) { c.gl.fail["GET /api/v4/groups/9/subgroups"] = 502 }, "provider_unreachable"},
		"hourly limit spent":     {func(c *c3env) { c.s.State.DeleteGroup = NewHourlyLimiter(1, nil); c.s.State.DeleteGroup.Allow() }, "rate_limited"},
		"no limiter (fail shut)": {func(c *c3env) { c.s.State.DeleteGroup = nil }, "rate_limited"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newGroupDel(t)
			c.gl.mu.Lock()
			tc.setup(c)
			c.gl.mu.Unlock()
			c.refusedBurnt(c.delGroupArgs(nil), tc.code)
			if len(c.groupRecs()) != 1 {
				t.Fatal("record changed")
			}
		})
	}
}

func TestDeleteGroupBusyLock(t *testing.T) {
	c := newGroupDel(t)
	if !c.s.lockName(groupLockKey("gl", "team/sub")) {
		t.Fatal("lock")
	}
	c.refusedBurnt(c.delGroupArgs(nil), "busy")
	c.s.unlockName(groupLockKey("gl", "team/sub"))
	if c.gl.hits() != 0 {
		t.Fatalf("busy reached GitLab: %v", c.gl.trace())
	}
}

// ---------- delete_group: the DELETE ----------

func TestDeleteGroupSuccess(t *testing.T) {
	c := newGroupDel(t)
	c.addGroupRec("gl", "team", 7) // another record stays
	res, e := c.do("delete_group", c.delGroupArgs(nil))
	if e != nil {
		t.Fatal(e.Code)
	}
	b, _ := json.Marshal(res)
	if string(b) != `{"deleted_projects":0,"deleted_subgroups":0,"group":"team/sub","state":"requested"}` {
		t.Fatalf("result %s", b)
	}
	w := c.gl.writes()
	if len(w) != 1 || w[0].Method != "DELETE" || w[0].URI != "/api/v4/groups/9" {
		t.Fatalf("writes %+v", w)
	}
	tr := strings.Join(c.gl.trace(), "|")
	if tr != "GET /groups/team%2Fsub|GET /groups/9/projects|GET /groups/9/projects|GET /groups/9/subgroups|DELETE /groups/9" {
		t.Fatalf("requests %s", tr)
	}
	if recs := c.groupRecs(); len(recs) != 1 || recs[0].Path != "team" {
		t.Fatalf("records %+v", recs)
	}
	// once only: the request ID is spent, a second signature finds no record
	// (docs/53: then the full path must be typed)
	c.wantCode("delete_group", c.delGroupArgs(nil), "confirm_mismatch")
	if c.groupDeletes() != 1 {
		t.Fatal("second DELETE")
	}
	for _, leak := range []string{c3Canary, "REFLECT"} {
		if strings.Contains(c.logs.String(), leak) {
			t.Fatalf("log leaks %q", leak)
		}
	}
}

func TestDeleteGroupUncertainOutcomes(t *testing.T) {
	for name, setup := range map[string]func(c *c3env){
		"500":      func(c *c3env) { c.gl.grpDelStatus = 500 },
		"502":      func(c *c3env) { c.gl.grpDelStatus = 502 },
		"200":      func(c *c3env) { c.gl.grpDelStatus = 200 },
		"204":      func(c *c3env) { c.gl.grpDelStatus = 204 },
		"redirect": func(c *c3env) { c.gl.grpDelStatus = 307 },
		"connection dropped": func(c *c3env) {
			c.gl.override = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != "DELETE" {
					return false
				}
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
				return true
			}
		},
		"timeout": func(c *c3env) {
			c.gl.delay["DELETE /api/v4/groups/9"] = 1500 * time.Millisecond
			c.s.apiSeams = &apiSeams{policy: allowLoopback, total: 300 * time.Millisecond}
		},
		"registry write fails after the DELETE": func(c *c3env) {
			c.s.Registry.opts.failAt = func(string) error {
				if c.groupDeletes() > 0 {
					return os.ErrPermission
				}
				return nil
			}
		},
		"panic after the DELETE": func(c *c3env) {
			c.s.Registry.opts.failAt = func(string) error {
				if c.groupDeletes() > 0 {
					panic("boom " + c3Canary)
				}
				return nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newGroupDel(t)
			setup(c)
			before := c.groupRecs()
			a := c.delGroupArgs(nil)
			c.wantCode("delete_group", a, "delete_group_partial")
			c.s.Registry.opts.failAt = nil
			if c.groupDeletes() != 1 {
				t.Fatalf("%d DELETE requests: %v", c.groupDeletes(), c.gl.trace())
			}
			if !reflect.DeepEqual(before, c.groupRecs()) {
				t.Fatalf("the registry changed: %+v", c.groupRecs())
			}
			// never retried, the signature is spent
			c.wantCode("delete_group", a, "request_reused")
			if c.groupDeletes() != 1 {
				t.Fatal("retried")
			}
			logs := c.logs.String()
			if strings.Contains(logs, "boom") || strings.Contains(logs, c3Canary) || strings.Contains(logs, "REFLECT") || strings.Contains(logs, "team/sub") {
				t.Fatalf("logs %q", logs)
			}
		})
	}
}

func TestDeleteGroupProviderRefusals(t *testing.T) {
	for st, code := range map[int]string{400: "remove_refused", 401: "remove_refused", 403: "remove_refused", 404: "remove_refused",
		409: "remove_refused", 422: "remove_refused", 429: "provider_rate_limited"} {
		t.Run(fmt.Sprint(st), func(t *testing.T) {
			c := newGroupDel(t)
			c.gl.grpDelStatus = st
			a := c.delGroupArgs(nil)
			c.wantCode("delete_group", a, code)
			if c.groupDeletes() != 1 || len(c.groupRecs()) != 1 {
				t.Fatalf("deletes %d records %+v", c.groupDeletes(), c.groupRecs())
			}
			c.wantCode("delete_group", a, "request_reused")
			if c.groupDeletes() != 1 {
				t.Fatal("retried")
			}
		})
	}
}

// The token is the provider's own token_ref token; a request never carries
// one and the reply never shows one.
func TestDeleteGroupUsesTheProviderToken(t *testing.T) {
	c := newGroupDel(t)
	var tokens []string
	c.gl.override = func(w http.ResponseWriter, r *http.Request) bool {
		c.gl.mu.Lock()
		tokens = append(tokens, r.Header.Get("PRIVATE-TOKEN"))
		c.gl.mu.Unlock()
		return false
	}
	res, e := c.do("delete_group", c.delGroupArgs(nil))
	if e != nil {
		t.Fatal(e.Code)
	}
	b, _ := json.Marshal(res)
	if strings.Contains(string(b), c3Canary) {
		t.Fatal("token in the reply")
	}
	for _, tok := range tokens {
		if tok != c3Canary {
			t.Fatalf("token %q", tok)
		}
	}
	a := c.delGroupArgs(nil)
	a["token"] = "x"
	c.wantCode("delete_group", a, "bad_request")
}

func TestDeleteGroupLimitConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		v    any
		ok   bool
		want int
	}{"absent": {nil, true, 5}, "custom": {2, true, 2}, "zero": {0, false, 0}, "negative": {-1, false, 0}} {
		te := newTestEnv(t)
		if tc.v != nil {
			te.set(t, []string{"limits", "delete_group_per_hour"}, tc.v)
		}
		cfg, err := LoadConfigOpts(te.CfgPath, te.loadOpts())
		if (err == nil) != tc.ok {
			t.Fatalf("%s: %v", name, err)
		}
		if err == nil && cfg.Limits.DeleteGroupPerHour != tc.want {
			t.Fatalf("%s: %d", name, cfg.Limits.DeleteGroupPerHour)
		}
		if err != nil && !errors.Is(err, errBadLimit) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// the server's limiter takes the configured number
	c := newC3CfgMod(t, func(te *testEnv, t *testing.T) { te.set(t, []string{"limits", "delete_group_per_hour"}, 2) }, nil)
	if c.s.State.DeleteGroup == nil || c.s.State.DeleteGroup.Remaining() != 2 {
		t.Fatal("limiter")
	}
}

func TestGroupOpsRegistered(t *testing.T) {
	for _, code := range []string{"group_changed", "group_too_large", "group_in_use", "delete_group_partial"} {
		if strings.TrimSpace(fixedMessages[code]) == "" {
			t.Errorf("%s has no fixed sentence", code)
		}
	}
	if defaultOpTimeouts["delete_group"] != 45*time.Second || defaultOpTimeouts["list_created_groups"] != 60*time.Second {
		t.Fatalf("timeouts %v %v", defaultOpTimeouts["delete_group"], defaultOpTimeouts["list_created_groups"])
	}
}
