package broker

import (
	"strings"
	"testing"

	"aigate/internal/registrymsg"
)

// docs/55: delete_group of a group with contents. The signed
// expected_projects/expected_subgroups must equal the live counts exactly;
// a group of 100 or more is never deleted; the typed name is the full path.

// contentsArgs: signed delete_group of the record team/sub (id 9) with the
// given counts, confirmed by the full path.
func (c *c3env) contentsArgs(projects, subgroups string) map[string]any {
	return c.signedArgs(c.alice, registrymsg.ActionDeleteGroup, "gl", delGroupFieldsN("team/sub", "9", "team/sub", projects, subgroups))
}

// setContents sets the live contents of group id (active, archived projects
// and subgroups).
func (c *c3env) setContents(id int64, active, archived, subs int) {
	c.gl.mu.Lock()
	c.gl.grpActive[id], c.gl.grpArchived[id], c.gl.grpSubs[id] = active, archived, subs
	c.gl.mu.Unlock()
}

func TestDeleteGroupWithContents(t *testing.T) {
	for name, tc := range map[string]struct {
		active, archived, subs int
		np, ns                 string
		want                   string
	}{
		"3/2":                  {2, 1, 2, "3", "2", `{"deleted_projects":3,"deleted_subgroups":2,"group":"team/sub","state":"requested"}`},
		"projects only":        {0, 4, 0, "4", "0", `{"deleted_projects":4,"deleted_subgroups":0,"group":"team/sub","state":"requested"}`},
		"99/99 (not capped)":   {60, 39, 99, "99", "99", `{"deleted_projects":99,"deleted_subgroups":99,"group":"team/sub","state":"requested"}`},
		"empty, full path 0/0": {0, 0, 0, "0", "0", `{"deleted_projects":0,"deleted_subgroups":0,"group":"team/sub","state":"requested"}`},
	} {
		t.Run(name, func(t *testing.T) {
			c := newGroupDel(t)
			if tc.np == "0" && tc.ns == "0" {
				// 0/0 keeps the docs/53 rule: a recorded group takes its last segment
				c.refusedNoBurnGL("delete_group", c.contentsArgs("0", "0"), "confirm_mismatch")
				return
			}
			c.addGroupRec("gl", "team", 7) // another record stays
			c.setContents(9, tc.active, tc.archived, tc.subs)
			res, e := c.do("delete_group", c.contentsArgs(tc.np, tc.ns))
			if e != nil {
				t.Fatal(e.Code)
			}
			if got := wireJSON(t, res); got != tc.want {
				t.Fatalf("result %s", got)
			}
			// the same requests as an empty group's delete, ONE DELETE by id
			if tr := strings.Join(c.gl.trace(), "|"); tr != "GET /groups/team%2Fsub|GET /groups/9/projects|GET /groups/9/projects|GET /groups/9/subgroups|DELETE /groups/9" {
				t.Fatalf("requests %s", tr)
			}
			w := c.gl.writes()
			if len(w) != 1 || w[0].Method != "DELETE" || w[0].URI != "/api/v4/groups/9" || w[0].Body != "" {
				t.Fatalf("writes %+v", w)
			}
			if recs := c.groupRecs(); len(recs) != 1 || recs[0].Path != "team" {
				t.Fatalf("records %+v", recs)
			}
			for _, leak := range []string{c3Canary, "REFLECT", "team/sub"} {
				if strings.Contains(c.logs.String(), leak) {
					t.Fatalf("log leaks %q", leak)
				}
			}
		})
	}
}

func TestDeleteUnrecordedGroupWithContents(t *testing.T) {
	c := newFreeGroup(t)
	c.setContents(12, 1, 0, 1)
	before := c.regFile()
	res, e := c.do("delete_group", c.freeArgs(func(f map[string]any) { f["expected_projects"], f["expected_subgroups"] = "1", "1" }))
	if e != nil {
		t.Fatal(e.Code)
	}
	if got := wireJSON(t, res); got != `{"deleted_projects":1,"deleted_subgroups":1,"group":"team/free","state":"requested"}` {
		t.Fatalf("result %s", got)
	}
	if c.groupDeletes() != 1 || string(before) != string(c.regFile()) {
		t.Fatalf("deletes %d, registry changed %v", c.groupDeletes(), string(before) != string(c.regFile()))
	}
}

// The live counts differ from the signed ones in any direction: group_changed,
// the request ID is burnt, ZERO DELETE requests, the registry unchanged.
func TestDeleteGroupChangedContents(t *testing.T) {
	for name, live := range map[string][3]int{
		"a project more":       {3, 1, 2},
		"a project less":       {1, 1, 2},
		"an archived more":     {2, 2, 2},
		"a subgroup more":      {2, 1, 3},
		"a subgroup less":      {2, 1, 1},
		"empty now":            {0, 0, 0},
		"projects for groups":  {2, 1, 0},
		"subgroups for groups": {0, 0, 2},
	} {
		t.Run(name, func(t *testing.T) {
			c := newGroupDel(t)
			c.setContents(9, live[0], live[1], live[2])
			c.refusedBurnt(c.contentsArgs("3", "2"), "group_changed")
			if len(c.groupRecs()) != 1 {
				t.Fatal("record changed")
			}
		})
	}
	// what describe_group showed changes before the signed delete arrives
	c := newGroupDel(t)
	c.setContents(9, 2, 1, 2)
	if got := describe(t, c, "team/sub"); !strings.Contains(got, `"project_count":3`) || !strings.Contains(got, `"subgroup_count":2`) {
		t.Fatalf("describe %s", got)
	}
	a := c.contentsArgs("3", "2")
	c.setContents(9, 3, 1, 2) // someone adds a project
	c.refusedBurnt(a, "group_changed")
	// the hourly limit is not spent by a refusal before the write
	if c.s.State.DeleteGroup.Remaining() != defaultDeleteGroupPerHour {
		t.Fatalf("limit spent: %d", c.s.State.DeleteGroup.Remaining())
	}
}

// 100 or more projects or subgroups: group_too_large, burnt, ZERO DELETE.
func TestDeleteGroupTooLarge(t *testing.T) {
	for name, live := range map[string][3]int{
		"a full page of active projects":   {100, 0, 0},
		"a full page of archived projects": {0, 150, 0},
		"100 projects over two lists":      {60, 40, 0},
		"a full page of subgroups":         {0, 0, 100},
	} {
		t.Run(name, func(t *testing.T) {
			c := newGroupDel(t)
			c.setContents(9, live[0], live[1], live[2])
			c.refusedBurnt(c.contentsArgs("99", "99"), "group_too_large")
			if len(c.groupRecs()) != 1 {
				t.Fatal("record changed")
			}
		})
	}
}

func TestGroupChangedAndTooLargeHaveFixedSentences(t *testing.T) {
	for _, code := range []string{"group_changed", "group_too_large"} {
		m := fixedMessages[code]
		if strings.TrimSpace(m) == "" || strings.Contains(m, "%") {
			t.Errorf("%s: %q", code, m)
		}
	}
}
