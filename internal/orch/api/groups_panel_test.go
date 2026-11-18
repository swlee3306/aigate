package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"aigate/internal/registrymsg"
)

// docs/53: the groups panel endpoints (overview, describe) and the delete of
// any empty group (groups/delete/*, with created-groups/delete/* kept as
// aliases of the same handlers).

const gpBase = "/api/v1/providers/gl/groups"

func gpListRow(path string, id int64, tool bool, reg int) map[string]any {
	return map[string]any{"path": path, "name": path[strings.LastIndex(path, "/")+1:], "id": id, "tool_created": tool, "registered_projects": reg}
}

func gpDescRow(path string, id int64, state string, tool bool, reg, np, ns int, capped bool) map[string]any {
	name := path[strings.LastIndex(path, "/")+1:]
	if state != "ok" {
		name = ""
	}
	return map[string]any{"path": path, "name": name, "id": id, "state": state, "tool_created": tool, "registered_projects": reg,
		"project_count": np, "subgroup_count": ns, "capped": capped}
}

func TestGroupsOverview(t *testing.T) {
	g := newGDEnv(t)
	g.all = []map[string]any{gpListRow("team", 7, false, 3), gpListRow("team/sub", 9, true, 0)}
	g.truncated = true
	c, b := g.sockJSON(t, "GET", gpBase+"/overview", "")
	if c != 200 || string(b) != `{"groups":[{"path":"team","name":"team","id":7,"tool_created":false,"registered_projects":3},`+
		`{"path":"team/sub","name":"sub","id":9,"tool_created":true,"registered_projects":0}],"provider":"gl","truncated":true}`+"\n" {
		t.Fatalf("%d %s", c, b)
	}
	if calls := g.wb.opsNamed("list_provider_groups"); len(calls) != 1 || string(calls[0].Args) != `{"provider":"gl"}` {
		t.Fatalf("calls %+v", calls)
	}
	// an empty list is a list
	g.all, g.truncated = nil, false
	if c, b := g.sockJSON(t, "GET", gpBase+"/overview", ""); c != 200 || string(b) != `{"groups":[],"provider":"gl","truncated":false}`+"\n" {
		t.Fatalf("empty: %d %s", c, b)
	}
	// a row that is not plausible is a broker error, never shown
	for name, row := range map[string]map[string]any{
		"bad path":     gpListRow("../x", 7, false, 0),
		"upper path":   {"path": "Team", "name": "t", "id": 7, "tool_created": false, "registered_projects": 0},
		"hostile name": {"path": "team", "name": "a‮b", "id": 7, "tool_created": false, "registered_projects": 0},
		"empty name":   {"path": "team", "name": "", "id": 7, "tool_created": false, "registered_projects": 0},
		"id zero":      gpListRow("team", 0, false, 0),
		"negative":     gpListRow("team", 7, false, -1),
		"huge count":   gpListRow("team", 7, false, 100001),
	} {
		g.all = []map[string]any{row}
		if c, b := g.sockJSON(t, "GET", gpBase+"/overview", ""); c != 502 || v1Code(b) != "broker_error" {
			t.Errorf("%s: %d %s", name, c, b)
		}
	}
	// more rows than five pages
	g.all = nil
	for i := 0; i < 501; i++ {
		g.all = append(g.all, gpListRow("team", 7, false, 0))
	}
	if c, b := g.sockJSON(t, "GET", gpBase+"/overview", ""); c != 502 || v1Code(b) != "broker_error" {
		t.Fatalf("501 rows: %d %s", c, b)
	}
	// broker refusals map to fixed sentences
	g.wb.setReply(func(op string, a json.RawMessage) string { return errReply("not_supported_for_provider") })
	if c, b := g.sockJSON(t, "GET", gpBase+"/overview", ""); c != 400 || v1Code(b) != "not_supported_for_provider" {
		t.Fatalf("github: %d %s", c, b)
	}
	g.wb.setReply(func(op string, a json.RawMessage) string {
		return `{"ok":false,"code":"provider_unreachable","message":"SECRET-BROKER-TEXT"}`
	})
	if c, b := g.sockJSON(t, "GET", gpBase+"/overview", ""); c != 502 || strings.Contains(string(b), "SECRET") {
		t.Fatalf("unreachable: %d %s", c, b)
	}
	if c, _ := g.sockJSON(t, "GET", "/api/v1/providers/G_L/groups/overview", ""); c != 400 {
		t.Fatalf("bad id: %d", c)
	}
}

func TestGroupsDescribe(t *testing.T) {
	g := newGDEnv(t)
	g.desc["team/sub"] = gpDescRow("team/sub", 9, "ok", false, 2, 1, 3, true)
	c, b := g.sockJSON(t, "GET", gpBase+"/describe?path=team/sub", "")
	if c != 200 || string(b) != `{"path":"team/sub","name":"sub","id":9,"state":"ok","tool_created":false,"registered_projects":2,"project_count":1,"subgroup_count":3,"capped":true}`+"\n" {
		t.Fatalf("%d %s", c, b)
	}
	// the escaped form is the same path
	if c, b := g.sockJSON(t, "GET", gpBase+"/describe?path=team%2Fsub", ""); c != 200 {
		t.Fatalf("escaped: %d %s", c, b)
	}
	if calls := g.wb.opsNamed("describe_group"); len(calls) != 2 || string(calls[0].Args) != `{"path":"team/sub","provider":"gl"}` {
		t.Fatalf("calls %+v", calls)
	}
	// every state passes through
	for _, st := range []string{"missing", "changed", "unknown"} {
		g.desc["team/sub"] = gpDescRow("team/sub", 9, st, true, 0, 0, 0, false)
		if c, b := g.sockJSON(t, "GET", gpBase+"/describe?path=team/sub", ""); c != 200 || !strings.Contains(string(b), `"state":"`+st+`"`) {
			t.Errorf("%s: %d %s", st, c, b)
		}
	}
	// a bad path never reaches the broker
	n := len(g.wb.allOps())
	for _, q := range []string{"", "?path=", "?path=Team", "?path=team/", "?path=team/../x", "?path=a1/b2/c3/d4/e5", "?path=team&path=team",
		"?path=team%2F%2Fsub", "?path=%E2%80%AEteam", "?path=team&x=1", "?paths=team"} {
		if c, b := g.sockJSON(t, "GET", gpBase+"/describe"+q, ""); c != 400 || v1Code(b) != "bad_request" {
			t.Errorf("%q: %d %s", q, c, b)
		}
	}
	if len(g.wb.allOps()) != n {
		t.Fatal("a bad path reached the broker")
	}
	// a reply that is not plausible is a broker error
	for name, d := range map[string]map[string]any{
		"other path":    gpDescRow("team", 7, "ok", false, 0, 0, 0, false),
		"bad state":     gpDescRow("team/sub", 9, "deleted", false, 0, 0, 0, false),
		"ok without id": gpDescRow("team/sub", 0, "ok", false, 0, 0, 0, false),
		"negative":      gpDescRow("team/sub", 9, "ok", false, 0, -1, 0, false),
		"hostile name":  {"path": "team/sub", "name": "a‮b", "id": 9, "state": "ok", "tool_created": false, "registered_projects": 0, "project_count": 0, "subgroup_count": 0, "capped": false},
	} {
		g.desc["team/sub"] = d
		if c, b := g.sockJSON(t, "GET", gpBase+"/describe?path=team/sub", ""); c != 502 || v1Code(b) != "broker_error" {
			t.Errorf("%s: %d %s", name, c, b)
		}
	}
	g.wb.setReply(func(op string, a json.RawMessage) string { return errReply("not_supported_for_provider") })
	if c, b := g.sockJSON(t, "GET", gpBase+"/describe?path=team", ""); c != 400 || v1Code(b) != "not_supported_for_provider" {
		t.Fatalf("github: %d %s", c, b)
	}
}

// docs/55 (X-D3, X-D4): the lists of an ok, uncapped group pass through;
// a reply whose lists are not plausible is a broker error.
func TestGroupsDescribeContents(t *testing.T) {
	g := newGDEnv(t)
	with := func(projects, subgroups []string, incomplete bool, mod func(d map[string]any)) map[string]any {
		d := gpDescRow("team/sub", 9, "ok", false, 0, 3, 2, false)
		d["projects"], d["subgroups"], d["inventory_incomplete"] = projects, subgroups, incomplete
		if mod != nil {
			mod(d)
		}
		return d
	}
	g.desc["team/sub"] = with([]string{"team/sub/app", "team/sub/x1/lib", "team/sub/zz"}, []string{"team/sub/x1", "team/sub/x2"}, false, nil)
	c, b := g.sockJSON(t, "GET", gpBase+"/describe?path=team/sub", "")
	if c != 200 || string(b) != `{"path":"team/sub","name":"sub","id":9,"state":"ok","tool_created":false,"registered_projects":0,"project_count":3,`+
		`"subgroup_count":2,"capped":false,"projects":["team/sub/app","team/sub/x1/lib","team/sub/zz"],"subgroups":["team/sub/x1","team/sub/x2"],`+
		`"inventory_incomplete":false}`+"\n" {
		t.Fatalf("%d %s", c, b)
	}
	// empty lists of an empty group, and a list with skipped entries
	g.desc["team/sub"] = with([]string{}, []string{}, false, func(d map[string]any) { d["project_count"], d["subgroup_count"] = 0, 0 })
	if c, b := g.sockJSON(t, "GET", gpBase+"/describe?path=team/sub", ""); c != 200 || !strings.Contains(string(b), `"projects":[],"subgroups":[],"inventory_incomplete":false}`) {
		t.Fatalf("empty: %d %s", c, b)
	}
	g.desc["team/sub"] = with([]string{"team/sub/app"}, []string{}, true, nil)
	if c, b := g.sockJSON(t, "GET", gpBase+"/describe?path=team/sub", ""); c != 200 || !strings.Contains(string(b), `"projects":["team/sub/app"],"subgroups":[],"inventory_incomplete":true}`) {
		t.Fatalf("incomplete: %d %s", c, b)
	}
	// propose shows the same group row (with its lists)
	if c, b := g.proposeGD(t, "team/sub", "team/sub"); c != 200 || !strings.Contains(string(b), `"inventory_incomplete":true`) {
		t.Fatalf("propose: %d %s", c, b)
	}
	many := make([]string, 100)
	for i := range many {
		many[i] = fmt.Sprintf("team/sub/p%03d", i)
	}
	for name, d := range map[string]map[string]any{
		"outside the group":   with([]string{"team/other/app", "team/sub/b1", "team/sub/c1"}, []string{"team/sub/x1", "team/sub/x2"}, false, nil),
		"sibling prefix":      with([]string{"team/subway/app", "team/sub/b1", "team/sub/c1"}, []string{"team/sub/x1", "team/sub/x2"}, false, nil),
		"the group itself":    with([]string{"team/sub/a1", "team/sub/b1", "team/sub/c1"}, []string{"team/sub", "team/sub/x2"}, false, nil),
		"bad project path":    with([]string{"team/sub/App", "team/sub/b1", "team/sub/c1"}, []string{"team/sub/x1", "team/sub/x2"}, false, nil),
		"hostile path":        with([]string{"team/sub/a\u202eb", "team/sub/b1", "team/sub/c1"}, []string{"team/sub/x1", "team/sub/x2"}, false, nil),
		"too deep subgroup":   with([]string{"team/sub/a1", "team/sub/b1", "team/sub/c1"}, []string{"team/sub/x1/y1/z1", "team/sub/x2"}, false, nil),
		"fewer, not flagged":  with([]string{"team/sub/a1"}, []string{"team/sub/x1", "team/sub/x2"}, false, nil),
		"more than the count": with([]string{"team/sub/a1", "team/sub/b1", "team/sub/c1", "team/sub/d1"}, []string{"team/sub/x1", "team/sub/x2"}, true, nil),
		"100 entries":         with(many, []string{}, true, func(d map[string]any) { d["project_count"] = 100 }),
		"lists of a capped":   with([]string{}, []string{}, true, func(d map[string]any) { d["capped"] = true }),
		"lists of unknown":    with([]string{}, []string{}, true, func(d map[string]any) { d["state"], d["name"] = "unknown", "" }),
		"one list missing":    with([]string{"team/sub/a1", "team/sub/b1", "team/sub/c1"}, nil, false, func(d map[string]any) { delete(d, "subgroups") }),
		"no flag":             with([]string{"team/sub/a1", "team/sub/b1", "team/sub/c1"}, []string{"team/sub/x1", "team/sub/x2"}, false, func(d map[string]any) { delete(d, "inventory_incomplete") }),
	} {
		g.desc["team/sub"] = d
		if c, b := g.sockJSON(t, "GET", gpBase+"/describe?path=team/sub", ""); c != 502 || v1Code(b) != "broker_error" {
			t.Errorf("%s: %d %s", name, c, b)
		}
	}
	// a reply the client cannot decode is the broker's failure (as before)
	g.desc["team/sub"] = with(nil, []string{"team/sub/x1", "team/sub/x2"}, false, func(d map[string]any) { d["projects"] = []any{"team/sub/a1", 7, "team/sub/c1"} })
	if c, b := g.sockJSON(t, "GET", gpBase+"/describe?path=team/sub", ""); c != 503 || strings.Contains(string(b), "team/sub/a1") {
		t.Errorf("a number in a list: %d %s", c, b)
	}
}

func TestGroupsPanelTiers(t *testing.T) {
	g := newGDEnv(t)
	g.desc["team/free"] = gpDescRow("team/free", 12, "ok", false, 0, 0, 0, false)
	srv := g.httpServer(t)
	tok, csrf := g.newSession(t, "alice")
	// the reads need authentication only
	for _, p := range []string{gpBase + "/overview", gpBase + "/describe?path=team/free"} {
		if c, _, _ := httpDo(t, srv, "GET", p, "", hdr{}); c != 401 {
			t.Fatalf("%s without credentials: %d", p, c)
		}
		if c, _, b := httpDo(t, srv, "GET", p, "", hdr{"Cookie": cookie(tok)}); c != 200 {
			t.Fatalf("%s with a session: %d %s", p, c, b)
		}
	}
	// the writes need the write tier and CSRF
	c, b := g.sockJSON(t, "POST", gpBase+"/delete/propose", jsonBody(map[string]any{"path": "team/free", "confirm_name": "team/free"}))
	if c != 200 {
		t.Fatalf("propose: %d %s", c, b)
	}
	var p w3cProposal
	json.Unmarshal(b, &p)
	for _, ep := range []struct{ path, body string }{
		{gpBase + "/delete/propose", jsonBody(map[string]any{"path": "team/free", "confirm_name": "team/free"})},
		{gpBase + "/delete/apply", jsonBody(gdApplyBody(p, "team/free", "team/free"))},
	} {
		before := len(g.wb.allOps())
		for name, h := range map[string]hdr{"no credentials": {}, "session no csrf": {"Cookie": cookie(tok)}, "bad bearer": {"Authorization": "Bearer nope"}} {
			code, _, b := httpDo(t, srv, "POST", ep.path, ep.body, h)
			if code != 401 && code != 403 {
				t.Errorf("%s %s: %d %s", ep.path, name, code, b)
			}
		}
		if len(g.wb.allOps()) != before {
			t.Errorf("%s: reached the broker without authority", ep.path)
		}
		if code, _, b := httpDo(t, srv, "POST", ep.path, ep.body, hdr{"Cookie": cookie(tok), CSRFHeader: csrf}); code != 200 {
			t.Errorf("%s with a session and csrf: %d %s", ep.path, code, b)
		}
	}
}

// A group this tool did not create: the typed name is the full path, the
// preview warns, and the signed fields carry the full path.
func TestGroupDeleteUnrecorded(t *testing.T) {
	for _, base := range []string{gpBase, gdBase} { // the new routes and the old aliases
		g := newGDEnv(t)
		g.desc["team/free"] = gpDescRow("team/free", 12, "ok", false, 0, 0, 0, false)
		propose := func(confirm string) (int, []byte) {
			return g.sockJSON(t, "POST", base+"/delete/propose", jsonBody(map[string]any{"path": "team/free", "confirm_name": confirm}))
		}
		for _, wrong := range []string{"free", "team", "team/sub", "Team/free"} {
			if c, b := propose(wrong); c != 400 || v1Code(b) != "confirm_mismatch" {
				t.Fatalf("%s %q: %d %s", base, wrong, c, b)
			}
		}
		c, b := propose("team/free")
		if c != 200 {
			t.Fatalf("%s propose: %d %s", base, c, b)
		}
		var p w3cProposal
		json.Unmarshal(b, &p)
		want := map[string]any{"group_path": "team/free", "group_id": "12", "confirm_name": "team/free", "expected_projects": "0", "expected_subgroups": "0",
			"expected_registered": "0", "registered_sha256": registrymsg.RegisteredSHA256(nil)}
		if p.Action != "delete_group" || p.Subject != "gl" || jsonBody(p.Fields) != jsonBody(want) {
			t.Fatalf("proposal %+v", p)
		}
		var extra struct {
			ToolCreated *bool          `json:"tool_created"`
			Group       map[string]any `json:"group"`
		}
		json.Unmarshal(b, &extra)
		if extra.ToolCreated == nil || *extra.ToolCreated || jsonBody(extra.Group) != jsonBody(gpDescRow("team/free", 12, "ok", false, 0, 0, 0, false)) {
			t.Fatalf("group %s", b)
		}
		if len(p.Preview) != 4 || !strings.Contains(p.Preview[0], "'team/free'(id 12)") || !strings.Contains(p.Preview[1], "이 도구가 만들지 않은 그룹") ||
			!strings.Contains(p.Preview[1], "'team/free'") || strings.Contains(p.Preview[2], "기록도 지웁니다") || p.Preview[3] != deleteStamp {
			t.Fatalf("preview %q", p.Preview)
		}
		h, _ := registrymsg.ChangeHash(registrymsg.ActionDeleteGroup, "gl", want)
		if p.Change != h {
			t.Fatal("change")
		}
		// apply: the last segment does not do for an unrecorded group
		if c, b := g.sockJSON(t, "POST", base+"/delete/apply", jsonBody(gdApplyBody(p, "team/free", "free"))); c != 400 || v1Code(b) != "confirm_mismatch" {
			t.Fatalf("apply with the last segment: %d %s", c, b)
		}
		c, b = g.sockJSON(t, "POST", base+"/delete/apply", jsonBody(gdApplyBody(p, "team/free", "team/free")))
		if c != 200 || string(b) != `{"deleted_projects":0,"deleted_subgroups":0,"group":"team/free","provider":"gl","state":"requested"}`+"\n" {
			t.Fatalf("apply: %d %s", c, b)
		}
		calls := g.deletes()
		var args map[string]any
		if len(calls) != 1 || json.Unmarshal(calls[0].Args, &args) != nil || args["group_path"] != "team/free" || args["group_id"] != "12" ||
			args["confirm_name"] != "team/free" || len(args) != 12 {
			t.Fatalf("broker calls %+v", calls)
		}
		// the group was read with describe_group, never with the record list
		if len(g.wb.opsNamed("list_created_groups")) != 0 {
			t.Fatal("the delete read list_created_groups")
		}
	}
}

func TestGroupDeleteUnrecordedRefusedBeforeSigning(t *testing.T) {
	for name, tc := range map[string]struct {
		desc   map[string]any
		status int
		code   string
	}{
		"missing":           {gpDescRow("team/free", 0, "missing", false, 0, 0, 0, false), 404, "not_found"},
		"missing, recorded": {gpDescRow("team/free", 12, "missing", true, 0, 0, 0, false), 409, "remote_changed"},
		"changed":           {gpDescRow("team/free", 12, "changed", true, 0, 0, 0, false), 409, "remote_changed"},
		"unknown":           {gpDescRow("team/free", 0, "unknown", false, 0, 0, 0, false), 502, "provider_unreachable"},
		// docs/55: contents are no refusal; too many are
		"capped":             {gpDescRow("team/free", 12, "ok", false, 0, 0, 0, true), 409, "group_too_large"},
		"100 projects":       {gpDescRow("team/free", 12, "ok", false, 0, 100, 0, false), 409, "group_too_large"},
		"registered project": {gpDescRow("team/free", 12, "ok", false, 1, 0, 0, false), 409, "group_in_use"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGDEnv(t)
			g.desc["team/free"] = tc.desc
			c, b := g.sockJSON(t, "POST", gpBase+"/delete/propose", jsonBody(map[string]any{"path": "team/free", "confirm_name": "team/free"}))
			if c != tc.status || v1Code(b) != tc.code {
				t.Fatalf("propose: %d %s", c, b)
			}
			body := map[string]any{"path": "team/free", "confirm_name": "team/free", "change": strings.Repeat("a", 64), "request": strings.Repeat("b", 32),
				"issued": "2026-11-18T01:02:03Z", "signature": webauthnSig}
			if c, b := g.sockJSON(t, "POST", gpBase+"/delete/apply", jsonBody(body)); c != tc.status || v1Code(b) != tc.code {
				t.Fatalf("apply: %d %s", c, b)
			}
			if len(g.deletes()) != 0 {
				t.Fatal("reached delete_group")
			}
		})
	}
	// a registered project the broker does not count yet but the registry
	// shows (orchd's own view) is refused too
	g := newGDEnv(t)
	g.desc["team/free"] = gpDescRow("team/free", 12, "ok", false, 0, 0, 0, false)
	g.wb.mu.Lock()
	g.wb.projects = append(g.wb.projects, map[string]any{"id": "app-one", "path": "/repos/app-one", "kind": "registered", "ai_context": false,
		"provider": "gl", "remote": map[string]any{"path": "Team/Free/app-one", "id": 21}, "auto_merge": map[string]any{"enabled": false}, "origin": "created"})
	g.wb.mu.Unlock()
	if c, b := g.sockJSON(t, "POST", gpBase+"/delete/propose", jsonBody(map[string]any{"path": "team/free", "confirm_name": "team/free"})); c != 409 || v1Code(b) != "group_in_use" {
		t.Fatalf("registry project: %d %s", c, b)
	}
}
