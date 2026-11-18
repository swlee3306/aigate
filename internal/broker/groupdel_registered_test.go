package broker

import (
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"aigate/internal/registrymsg"
)

// docs/56: delete_group of a group that holds registered projects of the
// same provider. The signed expected_registered / registered_sha256 must equal
// the registry's (shape stage, no request ID burnt); the group record and all
// those rows go in ONE registry write after the single accepted DELETE; a row
// of another provider inside the group is group_in_use.

// grpRegFields: the fields of team/sub (id 9, full path typed) with the given
// counts and the registered ids the signer saw.
func grpRegFields(projects, subgroups string, ids ...string) map[string]any {
	f := delGroupFieldsN("team/sub", "9", "team/sub", projects, subgroups)
	f["expected_registered"], f["registered_sha256"] = fmt.Sprint(len(ids)), registrymsg.RegisteredSHA256(ids)
	return f
}

func (c *c3env) regArgs(projects, subgroups string, ids ...string) map[string]any {
	return c.signedArgs(c.alice, registrymsg.ActionDeleteGroup, "gl", grpRegFields(projects, subgroups, ids...))
}

// addProjectOf registers a project of provider prov whose remote is remotePath.
func (c *c3env) addProjectOf(prov, id, remotePath string) {
	c.t.Helper()
	if err := c.s.Registry.Update(func(r *Registry) error {
		rid := int64(21 + len(r.Projects))
		r.Projects = append(r.Projects, Project{ID: id, Path: c.root + "/" + id, Kind: "registered", Provider: &prov, Remote: &RemoteLink{Path: remotePath, ID: &rid}, Origin: OriginCreated})
		return nil
	}); err != nil {
		c.t.Fatal(err)
	}
}

func (c *c3env) addGL2() {
	c.t.Helper()
	if err := c.s.AddProviderChecked(Provider{ID: "gl2", Kind: "gitlab", BaseURL: c.gl.URL, SSHURL: "ssh://git@10.0.0.9", TokenRef: "gl-admin"}); err != nil {
		c.t.Fatal(err)
	}
}

// projectIDs: the registry's project ids but the environment's own repo-a.
func (c *c3env) projectIDs() []string {
	var out []string
	for _, p := range c.s.Registry.Snapshot().Projects {
		if p.ID != "repo-a" {
			out = append(out, p.ID)
		}
	}
	return out
}

// newRegGroup: the record of team/sub (id 9) holding 3 projects and 1
// subgroup at GitLab; test-2 and test-1 (gl) registered inside it, beside
// (gl, a sibling group with the same prefix) outside.
func newRegGroup(t *testing.T) *c3env {
	t.Helper()
	c := newGroupDel(t)
	c.addProjectOf("gl", "test-2", "team/sub/deeper/test-2")
	c.addProjectOf("gl", "test-1", "team/sub/test-1")
	c.addProjectOf("gl", "beside", "team/subway/beside")
	c.setContents(9, 2, 1, 1)
	return c
}

func TestDeleteGroupRemovesRegisteredProjects(t *testing.T) {
	c := newRegGroup(t)
	c.addGroupRec("gl", "team", 7) // another record stays
	writes := 0
	c.s.Registry.opts.failAt = func(stage string) error {
		if stage == "temp-written" && c.groupDeletes() > 0 {
			writes++
		}
		return nil
	}
	res, e := c.do("delete_group", c.regArgs("3", "1", "test-2", "test-1"))
	c.s.Registry.opts.failAt = nil
	if e != nil {
		t.Fatal(e.Code)
	}
	if got := wireJSON(t, res); got != `{"deleted_projects":3,"deleted_subgroups":1,"group":"team/sub","removed_registered":["test-1","test-2"],"state":"requested"}` {
		t.Fatalf("result %s", got)
	}
	// the same requests as ever, ONE DELETE by id
	if tr := strings.Join(c.gl.trace(), "|"); tr != "GET /groups/team%2Fsub|GET /groups/9/projects|GET /groups/9/projects|GET /groups/9/subgroups|DELETE /groups/9" {
		t.Fatalf("requests %s", tr)
	}
	if c.groupDeletes() != 1 {
		t.Fatalf("%d DELETE", c.groupDeletes())
	}
	// ONE registry write took the record and both rows
	if writes != 1 {
		t.Fatalf("%d registry writes", writes)
	}
	if recs := c.groupRecs(); len(recs) != 1 || recs[0].Path != "team" {
		t.Fatalf("records %+v", recs)
	}
	if ids := c.projectIDs(); fmt.Sprint(ids) != "[beside]" {
		t.Fatalf("projects %v", ids)
	}
	for _, leak := range []string{c3Canary, "REFLECT", "team/sub", "test-1", "test-2"} {
		if strings.Contains(c.logs.String(), leak) {
			t.Fatalf("log leaks %q: %q", leak, c.logs.String())
		}
	}
}

// An unrecorded group: no record to remove, the rows go in one write.
func TestDeleteUnrecordedGroupRemovesRegisteredProjects(t *testing.T) {
	c := newFreeGroup(t)
	c.setContents(12, 1, 0, 0)
	c.addProjectOf("gl", "only", "team/free/only")
	f := delGroupFieldsN("team/free", "12", "team/free", "1", "0")
	f["expected_registered"], f["registered_sha256"] = "1", registrymsg.RegisteredSHA256([]string{"only"})
	res, e := c.do("delete_group", c.signedArgs(c.alice, registrymsg.ActionDeleteGroup, "gl", f))
	if e != nil {
		t.Fatal(e.Code)
	}
	if got := wireJSON(t, res); got != `{"deleted_projects":1,"deleted_subgroups":0,"group":"team/free","removed_registered":["only"],"state":"requested"}` {
		t.Fatalf("result %s", got)
	}
	if len(c.projectIDs()) != 0 || len(c.groupRecs()) != 1 || c.groupDeletes() != 1 {
		t.Fatalf("projects %v records %+v deletes %d", c.projectIDs(), c.groupRecs(), c.groupDeletes())
	}
}

// What was signed is not what the registry holds: group_changed in the shape
// stage (no request ID burnt, GitLab not asked, nothing written).
func TestDeleteGroupRegisteredMismatchBurnsNoID(t *testing.T) {
	c := newRegGroup(t)
	for name, a := range map[string]map[string]any{
		"none signed": c.regArgs("3", "1"),
		"one less":    c.regArgs("3", "1", "test-1"),
		"another id":  c.regArgs("3", "1", "test-1", "beside"),
		"one more":    c.regArgs("3", "1", "test-1", "test-2", "beside"),
		"count, other hash": c.signedArgs(c.alice, registrymsg.ActionDeleteGroup, "gl", func() map[string]any {
			f := grpRegFields("3", "1", "test-1", "test-2")
			f["expected_registered"] = "1"
			return f
		}()),
		"hash, other count": c.signedArgs(c.alice, registrymsg.ActionDeleteGroup, "gl", func() map[string]any {
			f := grpRegFields("3", "1", "test-1", "test-2")
			f["registered_sha256"] = registrymsg.RegisteredSHA256([]string{"test-1", "test-3"})
			return f
		}()),
	} {
		t.Log(name)
		c.refusedNoBurnGL("delete_group", a, "group_changed")
	}
	// more registered than signed projects: a bad request (shape stage)
	c.refusedNoBurnGL("delete_group", c.regArgs("1", "1", "test-1", "test-2"), "bad_request")
	// registered projects inside: the typed name is the full path
	f := grpRegFields("3", "1", "test-1", "test-2")
	f["confirm_name"] = "sub"
	c.refusedNoBurnGL("delete_group", c.signedArgs(c.alice, registrymsg.ActionDeleteGroup, "gl", f), "confirm_mismatch")
	// a third row inside (case folded) that the signer did not see
	cc := newRegGroup(t)
	cc.addProjectOf("gl", "test-3", "TEAM/SUB/test-3") // case folded: inside
	cc.refusedNoBurnGL("delete_group", cc.regArgs("3", "1", "test-1", "test-2"), "group_changed")
	if len(c.projectIDs()) != 3 || len(c.groupRecs()) != 1 {
		t.Fatal("something changed")
	}
}

// A row of another provider under the same path prefix: group_in_use (shape
// stage), whatever was signed.
func TestDeleteGroupForeignRegisteredIsInUse(t *testing.T) {
	c := newRegGroup(t)
	c.addGL2()
	c.addProjectOf("gl2", "foreign", "team/sub/foreign")
	c.refusedNoBurnGL("delete_group", c.regArgs("3", "1", "test-1", "test-2"), "group_in_use")
	c.refusedNoBurnGL("delete_group", c.regArgs("3", "1", "test-1", "test-2", "foreign"), "group_in_use")
	if !strings.HasPrefix(fixedMessages["group_in_use"], "다른 제공자에 등록된 프로젝트가 같은 경로에 있습니다") {
		t.Fatalf("sentence %q", fixedMessages["group_in_use"])
	}
}

// A registered project being changed by another op: busy (after the
// signature), nothing sent.
func TestDeleteGroupRegisteredProjectLocked(t *testing.T) {
	c := newRegGroup(t)
	if !c.s.lockName("test-2") {
		t.Fatal("lock")
	}
	c.refusedBurnt(c.regArgs("3", "1", "test-1", "test-2"), "busy")
	c.s.unlockName("test-2")
	if c.gl.hits() != 0 {
		t.Fatalf("busy reached GitLab: %v", c.gl.trace())
	}
}

// After an accepted DELETE the registry write fails, or the rows changed
// meanwhile: delete_group_partial, the registry exactly as it was (or as the
// other writer left it), never retried.
func TestDeleteGroupRegisteredPartial(t *testing.T) {
	for name, setup := range map[string]func(c *c3env){
		"registry write fails": func(c *c3env) {
			c.s.Registry.opts.failAt = func(string) error {
				if c.groupDeletes() > 0 {
					return os.ErrPermission
				}
				return nil
			}
		},
		"a row inside appears meanwhile": func(c *c3env) {
			c.gl.override = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == "DELETE" {
					c.addProjectOf("gl", "late", "team/sub/late")
				}
				return false
			}
		},
		"a row leaves meanwhile": func(c *c3env) {
			c.gl.override = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == "DELETE" {
					if err := c.s.Registry.Update(func(reg *Registry) error {
						kept := reg.Projects[:0:0]
						for _, p := range reg.Projects {
							if p.ID != "test-1" {
								kept = append(kept, p)
							}
						}
						reg.Projects = kept
						return nil
					}); err != nil {
						c.t.Error(err)
					}
				}
				return false
			}
		},
		"DELETE 500": func(c *c3env) { c.gl.grpDelStatus = 500 },
	} {
		t.Run(name, func(t *testing.T) {
			c := newRegGroup(t)
			setup(c)
			a := c.regArgs("3", "1", "test-1", "test-2")
			beforeRecs := c.groupRecs()
			beforeIDs := c.projectIDs()
			c.wantCode("delete_group", a, "delete_group_partial")
			c.s.Registry.opts.failAt = nil
			c.gl.override = nil
			if c.groupDeletes() != 1 {
				t.Fatalf("%d DELETE", c.groupDeletes())
			}
			if !reflect.DeepEqual(beforeRecs, c.groupRecs()) {
				t.Fatalf("records %+v", c.groupRecs())
			}
			ids := c.projectIDs()
			switch name {
			case "a row inside appears meanwhile":
				beforeIDs = append(beforeIDs, "late")
			case "a row leaves meanwhile":
				beforeIDs = []string{"test-2", "beside"}
			}
			if fmt.Sprint(ids) != fmt.Sprint(beforeIDs) {
				t.Fatalf("projects %v, want %v", ids, beforeIDs)
			}
			again := "request_reused"
			if name != "registry write fails" && name != "DELETE 500" {
				again = "group_changed" // the registry now differs from what was signed (shape stage)
			}
			c.wantCode("delete_group", a, again)
			if c.groupDeletes() != 1 {
				t.Fatal("retried")
			}
			for _, leak := range []string{c3Canary, "REFLECT", "team/sub", "test-1"} {
				if strings.Contains(c.logs.String(), leak) {
					t.Fatalf("log leaks %q", leak)
				}
			}
		})
	}
}

// docs/56 (Y-D3): describe_group lists the registered projects of the
// provider inside the group (sorted, at most 99) and says whether a row of
// another provider is there; no extra request.
func TestDescribeGroupRegistered(t *testing.T) {
	c := newRegGroup(t)
	before := len(c.gl.all())
	got := describe(t, c, "team/sub")
	if !strings.Contains(got, `"registered":[{"id":"test-1","remote_path":"team/sub/test-1"},{"id":"test-2","remote_path":"team/sub/deeper/test-2"}],"registered_foreign":false,"registered_projects":2,`) {
		t.Fatalf("describe %s", got)
	}
	if n := len(c.gl.all()) - before; n != 4 {
		t.Fatalf("%d requests: %v", n, c.gl.trace())
	}
	c.addGL2()
	c.addProjectOf("gl2", "foreign", "Team/Sub/foreign")
	got = describe(t, c, "team/sub")
	if !strings.Contains(got, `"registered":[{"id":"test-1","remote_path":"team/sub/test-1"},{"id":"test-2","remote_path":"team/sub/deeper/test-2"}],"registered_foreign":true,"registered_projects":3,`) {
		t.Fatalf("describe %s", got)
	}
	// not ok: neither
	c.gl.fail["GET /api/v4/groups/9/subgroups"] = 403
	if got := describe(t, c, "team/sub"); strings.Contains(got, `"registered"`) || strings.Contains(got, "registered_foreign") {
		t.Fatalf("unknown: %s", got)
	}
	// at most 99 listed
	cc := newGroupDel(t)
	if err := cc.s.Registry.Update(func(r *Registry) error {
		prov := "gl"
		for i := 0; i < 120; i++ {
			rid := int64(100 + i)
			id := fmt.Sprintf("p%03d", i)
			r.Projects = append(r.Projects, Project{ID: id, Path: cc.root + "/" + id, Kind: "registered", Provider: &prov, Remote: &RemoteLink{Path: "team/sub/" + id, ID: &rid}, Origin: OriginCreated})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got = describe(t, cc, "team/sub")
	if n := strings.Count(got, `"remote_path"`); n != 99 || !strings.Contains(got, `"registered_projects":120`) || !strings.Contains(got, `{"id":"p000",`) {
		t.Fatalf("%d listed: %s", n, got)
	}
}

// Only the directory fsync failed: the file holds the write, the delete is ok.
func TestDeleteGroupRegisteredDirSyncFailure(t *testing.T) {
	c := newRegGroup(t)
	c.s.Registry.opts.failAt = func(stage string) error {
		if stage == "dir-synced" && c.groupDeletes() > 0 {
			return os.ErrPermission
		}
		return nil
	}
	res, e := c.do("delete_group", c.regArgs("3", "1", "test-1", "test-2"))
	c.s.Registry.opts.failAt = nil
	if e != nil {
		t.Fatal(e.Code)
	}
	if got := wireJSON(t, res); !strings.Contains(got, `"removed_registered":["test-1","test-2"]`) {
		t.Fatalf("result %s", got)
	}
	if fmt.Sprint(c.projectIDs()) != "[beside]" || len(c.groupRecs()) != 0 {
		t.Fatalf("projects %v records %+v", c.projectIDs(), c.groupRecs())
	}
}
