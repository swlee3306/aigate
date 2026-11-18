package api

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aigate/internal/registrymsg"
)

// docs/52 (G-D7): the created-groups endpoints.

const gdBase = "/api/v1/providers/gl/created-groups"

// gdEnv is a W3c environment whose fake broker answers list_created_groups
// (rows) and delete_group (reply, "" = ok for the asked path).
type gdEnv struct {
	*w3cEnv
	mu    sync.Mutex
	rows  []map[string]any
	reply string
	// docs/53: describe_group answers desc[path] when set; otherwise a row of
	// rows (tool_created) or, without one, a missing group without a record.
	desc map[string]map[string]any
	// docs/53: the list_provider_groups reply groups and truncated flag
	all       []map[string]any
	truncated bool
	// docs/56: delete_group's ok reply carries removed (removed_registered)
	// when set; onDelete runs when the delete arrives (before the reply)
	removed  []string
	onDelete func(args map[string]any)
}

// gdDesc is the describe_group reply of a list_created_groups row.
func gdDesc(row map[string]any, toolCreated bool) map[string]any {
	return map[string]any{"path": row["path"], "name": row["name"], "id": row["id"], "state": row["state"], "tool_created": toolCreated,
		"registered_projects": 0, "project_count": row["project_count"], "subgroup_count": row["subgroup_count"], "capped": row["capped"]}
}

func gdRow(path string, id int64, state string, np, ns int, capped bool) map[string]any {
	name := path[strings.LastIndex(path, "/")+1:]
	if state != "ok" {
		name = ""
	}
	return map[string]any{"path": path, "id": id, "name": name, "created_at": "2026-11-18T01:02:03Z", "state": state,
		"project_count": np, "subgroup_count": ns, "capped": capped}
}

func newGDEnv(t *testing.T) *gdEnv {
	t.Helper()
	g := &gdEnv{w3cEnv: newW3cEnv(t), desc: map[string]map[string]any{}}
	g.rows = []map[string]any{gdRow("team/sub", 9, "ok", 0, 0, false)}
	g.wb.setReply(func(op string, a json.RawMessage) string {
		g.mu.Lock()
		defer g.mu.Unlock()
		ok := func(v any) string { b, _ := json.Marshal(map[string]any{"ok": true, "result": v}); return string(b) }
		var m map[string]any
		_ = json.Unmarshal(a, &m)
		switch op {
		case "list_created_groups":
			return ok(map[string]any{"provider": m["provider"], "groups": g.rows})
		case "describe_group":
			path, _ := m["path"].(string)
			if d, has := g.desc[path]; has {
				return ok(d)
			}
			for _, r := range g.rows {
				if r["path"] == path {
					return ok(gdDesc(r, true))
				}
			}
			return ok(map[string]any{"path": path, "name": "", "id": 0, "state": "missing", "tool_created": false, "registered_projects": 0,
				"project_count": 0, "subgroup_count": 0, "capped": false})
		case "list_provider_groups":
			return ok(map[string]any{"provider": m["provider"], "groups": g.all, "truncated": g.truncated})
		case "delete_group":
			if g.onDelete != nil {
				g.onDelete(m)
			}
			if g.reply != "" {
				return g.reply
			}
			// docs/55: the broker answers the signed counts it deleted with
			np, _ := strconv.Atoi(fmt.Sprint(m["expected_projects"]))
			ns, _ := strconv.Atoi(fmt.Sprint(m["expected_subgroups"]))
			res := map[string]any{"group": m["group_path"], "state": "requested", "deleted_projects": np, "deleted_subgroups": ns}
			if g.removed != nil {
				res["removed_registered"] = g.removed
			}
			return ok(res)
		}
		return ""
	})
	return g
}

func (g *gdEnv) setRows(rows ...map[string]any) {
	g.mu.Lock()
	g.rows = rows
	g.mu.Unlock()
}

func (g *gdEnv) setReply(r string) {
	g.mu.Lock()
	g.reply = r
	g.mu.Unlock()
}

func (g *gdEnv) proposeGD(t *testing.T, path, confirm string) (int, []byte) {
	t.Helper()
	return g.sockJSON(t, "POST", gdBase+"/delete/propose", jsonBody(map[string]any{"path": path, "confirm_name": confirm}))
}

func (g *gdEnv) mustProposeGD(t *testing.T) w3cProposal {
	t.Helper()
	c, b := g.proposeGD(t, "team/sub", "sub")
	if c != 200 {
		t.Fatalf("propose: %d %s", c, b)
	}
	var p w3cProposal
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func gdApplyBody(p w3cProposal, path, confirm string) map[string]any {
	return map[string]any{"path": path, "confirm_name": confirm, "change": p.Change, "request": p.Request, "issued": p.Issued, "signature": webauthnSig}
}

func (g *gdEnv) applyGD(t *testing.T, body map[string]any) (int, []byte) {
	t.Helper()
	return g.sockJSON(t, "POST", gdBase+"/delete/apply", jsonBody(body))
}

func (g *gdEnv) deletes() []regCall { return g.wb.opsNamed("delete_group") }

func TestCreatedGroupsList(t *testing.T) {
	g := newGDEnv(t)
	g.setRows(gdRow("team/sub", 9, "ok", 0, 0, false), gdRow("gone", 50, "missing", 0, 0, false), gdRow("full", 40, "ok", 100, 3, true))
	c, b := g.sockJSON(t, "GET", gdBase, "")
	if c != 200 {
		t.Fatalf("%d %s", c, b)
	}
	var out struct {
		Provider string             `json:"provider"`
		Groups   []CreatedGroupView `json:"groups"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.Provider != "gl" || len(out.Groups) != 3 || out.Groups[0].Path != "team/sub" ||
		out.Groups[0].ID != 9 || out.Groups[1].State != "missing" || !out.Groups[2].Capped || out.Groups[2].ProjectCount != 100 {
		t.Fatalf("%s", b)
	}
	if calls := g.wb.opsNamed("list_created_groups"); len(calls) != 1 || string(calls[0].Args) != `{"provider":"gl"}` {
		t.Fatalf("calls %+v", calls)
	}
	// a row that is not plausible is a broker error, never shown
	for name, row := range map[string]map[string]any{
		"bad state":    {"path": "team", "id": 7, "name": "team", "created_at": "2026-11-18T01:02:03Z", "state": "deleted", "project_count": 0, "subgroup_count": 0, "capped": false},
		"bad path":     {"path": "../x", "id": 7, "name": "x", "created_at": "2026-11-18T01:02:03Z", "state": "ok", "project_count": 0, "subgroup_count": 0, "capped": false},
		"hostile name": {"path": "team", "id": 7, "name": "a‮b", "created_at": "2026-11-18T01:02:03Z", "state": "ok", "project_count": 0, "subgroup_count": 0, "capped": false},
		"id zero":      {"path": "team", "id": 0, "name": "team", "created_at": "2026-11-18T01:02:03Z", "state": "ok", "project_count": 0, "subgroup_count": 0, "capped": false},
		"bad time":     {"path": "team", "id": 7, "name": "team", "created_at": "yesterday", "state": "ok", "project_count": 0, "subgroup_count": 0, "capped": false},
		"negative":     {"path": "team", "id": 7, "name": "team", "created_at": "2026-11-18T01:02:03Z", "state": "ok", "project_count": -1, "subgroup_count": 0, "capped": false},
	} {
		g.setRows(row)
		if c, b := g.sockJSON(t, "GET", gdBase, ""); c != 502 || v1Code(b) != "broker_error" {
			t.Errorf("%s: %d %s", name, c, b)
		}
	}
	// broker refusals map to fixed sentences
	g.wb.setReply(func(op string, a json.RawMessage) string { return errReply("not_supported_for_provider") })
	if c, b := g.sockJSON(t, "GET", gdBase, ""); c != 400 || v1Code(b) != "not_supported_for_provider" {
		t.Fatalf("github: %d %s", c, b)
	}
	if c, _ := g.sockJSON(t, "GET", "/api/v1/providers/G_L/created-groups", ""); c != 400 {
		t.Fatalf("bad id: %d", c)
	}
}

func TestCreatedGroupsReadTierAndWriteTier(t *testing.T) {
	g := newGDEnv(t)
	srv := g.httpServer(t)
	tok, csrf := g.newSession(t, "alice")
	// the list needs authentication only (no CSRF, no write tier)
	if c, _, _ := httpDo(t, srv, "GET", gdBase, "", hdr{}); c != 401 {
		t.Fatalf("list without credentials: %d", c)
	}
	if c, _, b := httpDo(t, srv, "GET", gdBase, "", hdr{"Cookie": cookie(tok)}); c != 200 {
		t.Fatalf("list with a session: %d %s", c, b)
	}
	p := g.mustProposeGD(t)
	for _, ep := range []struct{ path, body string }{
		{gdBase + "/delete/propose", jsonBody(map[string]any{"path": "team/sub", "confirm_name": "sub"})},
		{gdBase + "/delete/apply", jsonBody(gdApplyBody(p, "team/sub", "sub"))},
	} {
		before := len(g.wb.allOps())
		for name, h := range map[string]hdr{
			"no credentials":     {},
			"session no csrf":    {"Cookie": cookie(tok)},
			"session wrong csrf": {"Cookie": cookie(tok), CSRFHeader: "csrf-wrong"},
			"bad bearer":         {"Authorization": "Bearer nope"},
		} {
			code, _, b := httpDo(t, srv, "POST", ep.path, ep.body, h)
			want := 403
			if name == "no credentials" || name == "bad bearer" {
				want = 401
			}
			if code != want {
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

func TestGroupDeleteProposeAndApply(t *testing.T) {
	g := newGDEnv(t)
	p := g.mustProposeGD(t)
	want := map[string]any{"group_path": "team/sub", "group_id": "9", "confirm_name": "sub", "expected_projects": "0", "expected_subgroups": "0",
		"expected_registered": "0", "registered_sha256": registrymsg.RegisteredSHA256(nil)}
	if p.Action != "delete_group" || p.Subject != "gl" || jsonBody(p.Fields) != jsonBody(want) {
		t.Fatalf("proposal %+v", p)
	}
	h, _ := registrymsg.ChangeHash(registrymsg.ActionDeleteGroup, "gl", want)
	if p.Change != h || !strings.Contains(p.Message, "action: delete_group\nsubject: gl\nchange: "+h+"\n") {
		t.Fatalf("message %q", p.Message)
	}
	if len(p.Preview) != 4 || !strings.Contains(p.Preview[0], "'team/sub'(id 9)") || p.Preview[3] != deleteStamp {
		t.Fatalf("preview %q", p.Preview)
	}
	// propose sends no write
	if len(g.deletes()) != 0 {
		t.Fatal("propose sent a delete")
	}
	c, b := g.applyGD(t, gdApplyBody(p, "team/sub", "sub"))
	if c != 200 || string(b) != `{"deleted_projects":0,"deleted_subgroups":0,"group":"team/sub","provider":"gl","state":"requested"}`+"\n" {
		t.Fatalf("apply: %d %q", c, b)
	}
	calls := g.deletes()
	if len(calls) != 1 {
		t.Fatalf("calls %d", len(calls))
	}
	var args map[string]any
	json.Unmarshal(calls[0].Args, &args)
	if args["id"] != "gl" || args["group_path"] != "team/sub" || args["group_id"] != "9" || args["confirm_name"] != "sub" ||
		args["expected_projects"] != "0" || args["expected_subgroups"] != "0" ||
		args["change"] != p.Change || args["request"] != p.Request || args["issued"] != p.Issued || args["signature"] == nil || len(args) != 12 {
		t.Fatalf("broker args %v", args)
	}
	if g.changeCount() == 0 {
		t.Fatal("registry change not announced")
	}
	ev := g.ledgerPayloads(t, "group_delete")
	if len(ev) != 1 || ev[0]["ok"] != true || ev[0]["subject"] != "gl" || ledgerKeys(ev[0]) != "action,actor,code,ok,subject" {
		t.Fatalf("ledger %v", ev)
	}
	// an unexpected ok reply is an unknown outcome (docs/55: also other
	// counts than the signed ones, or none)
	for _, r := range []string{`{"group":"team/other","state":"requested","deleted_projects":0,"deleted_subgroups":0}`,
		`{"group":"team/sub","state":"requested","deleted_projects":1,"deleted_subgroups":0}`,
		`{"group":"team/sub","state":"requested","deleted_projects":0,"deleted_subgroups":"0"}`,
		`{"group":"team/sub","state":"requested"}`} {
		g.setReply(`{"ok":true,"result":` + r + `}`)
		p = g.mustProposeGD(t)
		if c, b := g.applyGD(t, gdApplyBody(p, "team/sub", "sub")); c != 504 || v1Code(b) != "outcome_unknown" {
			t.Fatalf("odd reply %s: %d %s", r, c, b)
		}
	}
}

func TestGroupDeleteRefusedBeforeSigning(t *testing.T) {
	for name, tc := range map[string]struct {
		rows          []map[string]any
		path, confirm string
		project       string // a registered project's remote
		status        int
		code          string
	}{
		"no group": {nil, "team/sub", "sub", "", 404, "not_found"}, // docs/53: no record is no refusal; GitLab has no such group
		"missing":  {[]map[string]any{gdRow("team/sub", 9, "missing", 0, 0, false)}, "team/sub", "sub", "", 409, "remote_changed"},
		"changed":  {[]map[string]any{gdRow("team/sub", 9, "changed", 0, 0, false)}, "team/sub", "sub", "", 409, "remote_changed"},
		"unknown":  {[]map[string]any{gdRow("team/sub", 9, "unknown", 0, 0, false)}, "team/sub", "sub", "", 502, "provider_unreachable"},
		// docs/55: contents are no refusal, but they need the full path typed
		"a project, last segment":  {[]map[string]any{gdRow("team/sub", 9, "ok", 1, 0, false)}, "team/sub", "sub", "", 400, "confirm_mismatch"},
		"a subgroup, last segment": {[]map[string]any{gdRow("team/sub", 9, "ok", 0, 1, false)}, "team/sub", "sub", "", 400, "confirm_mismatch"},
		"capped":                   {[]map[string]any{gdRow("team/sub", 9, "ok", 0, 0, true)}, "team/sub", "team/sub", "", 409, "group_too_large"},
		"100 projects":             {[]map[string]any{gdRow("team/sub", 9, "ok", 100, 0, false)}, "team/sub", "team/sub", "", 409, "group_too_large"},
		"100 subgroups":            {[]map[string]any{gdRow("team/sub", 9, "ok", 0, 100, false)}, "team/sub", "team/sub", "", 409, "group_too_large"},
		"registered child, contents": {[]map[string]any{gdRow("team/sub", 9, "ok", 3, 2, false)}, "team/sub", "team/sub", "team/sub/app-one", 409,
			"group_in_use"},
		"wrong name":       {[]map[string]any{gdRow("team/sub", 9, "ok", 0, 0, false)}, "team/sub", "team", "", 400, "confirm_mismatch"},
		"name upper":       {[]map[string]any{gdRow("team/sub", 9, "ok", 0, 0, false)}, "team/sub", "Sub", "", 400, "confirm_mismatch"},
		"registered child": {[]map[string]any{gdRow("team/sub", 9, "ok", 0, 0, false)}, "team/sub", "sub", "team/sub/app-one", 409, "group_in_use"},
		"bad path":         {[]map[string]any{gdRow("team/sub", 9, "ok", 0, 0, false)}, "team/../sub", "sub", "", 400, "bad_request"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGDEnv(t)
			g.setRows(tc.rows...)
			if tc.project != "" {
				g.wb.mu.Lock()
				g.wb.projects = append(g.wb.projects, map[string]any{"id": "app-one", "path": "/repos/app-one", "kind": "registered", "ai_context": false,
					"provider": "gl", "remote": map[string]any{"path": tc.project, "id": 21}, "auto_merge": map[string]any{"enabled": false}, "origin": "created"})
				g.wb.mu.Unlock()
			}
			c, b := g.proposeGD(t, tc.path, tc.confirm)
			if c != tc.status || v1Code(b) != tc.code {
				t.Fatalf("propose: %d %s", c, b)
			}
			// the same at apply, before anything is sent
			body := map[string]any{"path": tc.path, "confirm_name": tc.confirm, "change": strings.Repeat("a", 64), "request": strings.Repeat("b", 32),
				"issued": "2026-11-18T01:02:03Z", "signature": webauthnSig}
			if c, b := g.applyGD(t, body); c != tc.status || v1Code(b) != tc.code {
				t.Fatalf("apply: %d %s", c, b)
			}
			if len(g.deletes()) != 0 {
				t.Fatal("reached delete_group")
			}
		})
	}
}

// The server recomputes every signed value at apply: the signature of the
// proposal covers exactly the values it holds now.
func TestGroupDeleteApplyRecomputes(t *testing.T) {
	g := newGDEnv(t)
	g.setRows(gdRow("team/sub", 9, "ok", 0, 0, false), gdRow("team", 7, "ok", 0, 0, false))
	p := g.mustProposeGD(t)
	for name, body := range map[string]map[string]any{
		"another path": gdApplyBody(p, "team", "team"),
		"other change": func() map[string]any {
			m := gdApplyBody(p, "team/sub", "sub")
			m["change"] = strings.Repeat("c", 64)
			return m
		}(),
		"no signature": func() map[string]any { m := gdApplyBody(p, "team/sub", "sub"); delete(m, "signature"); return m }(),
		"null sig":     func() map[string]any { m := gdApplyBody(p, "team/sub", "sub"); m["signature"] = nil; return m }(),
		"extra member": func() map[string]any { m := gdApplyBody(p, "team/sub", "sub"); m["group_id"] = "9"; return m }(),
		"no request":   func() map[string]any { m := gdApplyBody(p, "team/sub", "sub"); delete(m, "request"); return m }(),
		"bad issued": func() map[string]any {
			m := gdApplyBody(p, "team/sub", "sub")
			m["issued"] = "2026-11-18 01:02:03"
			return m
		}(),
		"upper request": func() map[string]any {
			m := gdApplyBody(p, "team/sub", "sub")
			m["request"] = strings.ToUpper(p.Request)
			return m
		}(),
	} {
		c, b := g.applyGD(t, body)
		want := map[string]string{"another path": "change_mismatch", "other change": "change_mismatch", "no signature": "not_signed", "null sig": "not_signed"}[name]
		if want == "" {
			want = "bad_request"
		}
		if c < 400 || v1Code(b) != want {
			t.Errorf("%s: %d %s", name, c, b)
		}
	}
	// the group's id changed since the proposal (recreated at the same path)
	g.setRows(gdRow("team/sub", 10, "ok", 0, 0, false))
	if c, b := g.applyGD(t, gdApplyBody(p, "team/sub", "sub")); c != 400 || v1Code(b) != "change_mismatch" {
		t.Fatalf("id moved: %d %s", c, b)
	}
	// a project appeared meanwhile: the last segment no longer does (docs/55),
	// refused before the broker call
	g.setRows(gdRow("team/sub", 9, "ok", 1, 0, false))
	if c, b := g.applyGD(t, gdApplyBody(p, "team/sub", "sub")); c != 400 || v1Code(b) != "confirm_mismatch" {
		t.Fatalf("not empty at apply: %d %s", c, b)
	}
	if len(g.deletes()) != 0 {
		t.Fatal("reached delete_group")
	}
}

// docs/55 (X-D4): propose puts the LIVE counts of describe_group into the
// signed fields; apply recomputes them, and another count since the proposal
// is change_mismatch before anything is sent. The client never sends counts.
func TestGroupDeleteSignsTheLiveCounts(t *testing.T) {
	g := newGDEnv(t)
	g.setRows(gdRow("team/sub", 9, "ok", 3, 2, false))
	c, b := g.proposeGD(t, "team/sub", "team/sub")
	if c != 200 {
		t.Fatalf("propose: %d %s", c, b)
	}
	var p w3cProposal
	json.Unmarshal(b, &p)
	want := map[string]any{"group_path": "team/sub", "group_id": "9", "confirm_name": "team/sub", "expected_projects": "3", "expected_subgroups": "2",
		"expected_registered": "0", "registered_sha256": registrymsg.RegisteredSHA256(nil)}
	if jsonBody(p.Fields) != jsonBody(want) {
		t.Fatalf("fields %s", jsonBody(p.Fields))
	}
	if h, _ := registrymsg.ChangeHash(registrymsg.ActionDeleteGroup, "gl", want); p.Change != h {
		t.Fatal("change")
	}
	var extra struct {
		Group GroupDescView `json:"group"`
	}
	json.Unmarshal(b, &extra)
	if extra.Group.ProjectCount != 3 || extra.Group.SubgroupCount != 2 {
		t.Fatalf("group %s", b)
	}
	if len(p.Preview) != 4 || !strings.Contains(p.Preview[1], "프로젝트 3개") || !strings.Contains(p.Preview[1], "하위 그룹 2개") ||
		!strings.Contains(p.Preview[1], "'team/sub'") || p.Preview[3] != deleteStamp {
		t.Fatalf("preview %q", p.Preview)
	}
	// the counts are the server's: a body that carries them is refused
	for _, extraKey := range []string{"expected_projects", "expected_subgroups"} {
		if c, b := g.sockJSON(t, "POST", gdBase+"/delete/propose", jsonBody(map[string]any{"path": "team/sub", "confirm_name": "team/sub", extraKey: "3"})); c != 400 || v1Code(b) != "bad_request" {
			t.Fatalf("propose with %s: %d %s", extraKey, c, b)
		}
		m := gdApplyBody(p, "team/sub", "team/sub")
		m[extraKey] = "3"
		if c, b := g.applyGD(t, m); c != 400 || v1Code(b) != "bad_request" {
			t.Fatalf("apply with %s: %d %s", extraKey, c, b)
		}
	}
	// the counts changed since the proposal, either way: change_mismatch
	for _, n := range [][2]int{{4, 2}, {2, 2}, {3, 3}, {3, 1}, {1, 0}} {
		g.setRows(gdRow("team/sub", 9, "ok", n[0], n[1], false))
		if c, b := g.applyGD(t, gdApplyBody(p, "team/sub", "team/sub")); c != 400 || v1Code(b) != "change_mismatch" {
			t.Fatalf("%v: %d %s", n, c, b)
		}
	}
	// emptied meanwhile: an empty recorded group takes its last segment again
	g.setRows(gdRow("team/sub", 9, "ok", 0, 0, false))
	if c, b := g.applyGD(t, gdApplyBody(p, "team/sub", "team/sub")); c != 400 || v1Code(b) != "confirm_mismatch" {
		t.Fatalf("emptied: %d %s", c, b)
	}
	if len(g.deletes()) != 0 {
		t.Fatal("reached delete_group")
	}
	// the same counts: the broker gets them as the signed strings
	g.setRows(gdRow("team/sub", 9, "ok", 3, 2, false))
	c, b = g.applyGD(t, gdApplyBody(p, "team/sub", "team/sub"))
	if c != 200 || string(b) != `{"deleted_projects":3,"deleted_subgroups":2,"group":"team/sub","provider":"gl","state":"requested"}`+"\n" {
		t.Fatalf("apply: %d %s", c, b)
	}
	var args map[string]any
	if calls := g.deletes(); len(calls) != 1 || json.Unmarshal(calls[0].Args, &args) != nil || args["expected_projects"] != "3" ||
		args["expected_subgroups"] != "2" || args["confirm_name"] != "team/sub" {
		t.Fatalf("broker args %v", args)
	}
}

func TestGroupDeleteBrokerCodes(t *testing.T) {
	for code, want := range map[string]struct {
		status int
		v1     string
	}{
		"delete_group_partial":       {504, "delete_group_partial"},
		"timeout":                    {504, "outcome_unknown"},
		"internal_error":             {504, "outcome_unknown"},
		"something_new":              {504, "outcome_unknown"},
		"remove_refused":             {502, "remove_refused"},
		"gitlab_refused":             {502, "remove_refused"},
		"provider_rate_limited":      {429, "provider_rate_limited"},
		"rate_limited":               {429, "delete_rate_limited"},
		"busy":                       {409, "busy"},
		"group_not_empty":            {409, "group_not_empty"}, // an older broker
		"group_changed":              {409, "group_changed"},
		"group_too_large":            {409, "group_too_large"},
		"group_in_use":               {409, "group_in_use"},
		"not_created_by_tool":        {409, "not_created_by_tool"},
		"remote_changed":             {409, "remote_changed"},
		"confirm_mismatch":           {400, "confirm_mismatch"},
		"request_reused":             {409, "request_reused"},
		"bad_signature":              {403, "bad_signature"},
		"stale_signature":            {403, "stale_signature"},
		"change_mismatch":            {400, "change_mismatch"},
		"provider_unreachable":       {502, "provider_unreachable"},
		"not_supported_for_provider": {400, "not_supported_for_provider"},
		"unknown_op":                 {503, "broker_unavailable"},
	} {
		g := newGDEnv(t)
		g.setReply(`{"ok":false,"code":"` + code + `","message":"SECRET-BROKER-TEXT"}`)
		p := g.mustProposeGD(t)
		c, b := g.applyGD(t, gdApplyBody(p, "team/sub", "sub"))
		if c != want.status || v1Code(b) != want.v1 || strings.Contains(string(b), "SECRET") {
			t.Errorf("%s: %d %s", code, c, b)
		}
		var m struct{ Error struct{ Message string } }
		json.Unmarshal(b, &m)
		if !strings.ContainsAny(m.Error.Message, "가나다라마바사아자차카타파하") && m.Error.Message == "" {
			t.Errorf("%s: no Korean sentence: %s", code, b)
		}
	}
	// a dropped connection after the request left: unknown outcome
	g := newGDEnv(t)
	p := g.mustProposeGD(t)
	g.wb.setReply(func(op string, a json.RawMessage) string {
		if op == "delete_group" {
			return "DROP"
		}
		b, _ := json.Marshal(map[string]any{"ok": true, "result": gdDesc(gdRow("team/sub", 9, "ok", 0, 0, false), true)})
		if op == "describe_group" { // docs/53: propose and apply read describe_group
			return string(b)
		}
		return ""
	})
	if c, b := g.applyGD(t, gdApplyBody(p, "team/sub", "sub")); c != 504 || v1Code(b) != "outcome_unknown" {
		t.Fatalf("dropped: %d %s", c, b)
	}
	if ev := g.ledgerPayloads(t, "group_delete"); len(ev) != 1 || ev[0]["ok"] != false || ev[0]["code"] != "outcome_unknown" {
		t.Fatalf("ledger %v", ev)
	}
}

func TestGroupDeletePerActorLimit(t *testing.T) {
	if DeleteGroupPerActorHour != 5 {
		t.Fatal("limit changed")
	}
	g := newGDEnv(t)
	clk := &testClock{}
	g.d.handler.now = clk.now
	g.setReply(errReply("remove_refused")) // a known refusal keeps the slot
	for i := 0; i < DeleteGroupPerActorHour; i++ {
		p := g.mustProposeGD(t)
		if c, b := g.applyGD(t, gdApplyBody(p, "team/sub", "sub")); c != 502 {
			t.Fatalf("%d: %d %s", i, c, b)
		}
	}
	n := len(g.deletes())
	p := g.mustProposeGD(t)
	if c, b := g.applyGD(t, gdApplyBody(p, "team/sub", "sub")); c != 429 || v1Code(b) != "project_rate_limited" || len(g.deletes()) != n {
		t.Fatalf("6th: %d %s", c, b)
	}
	// another actor has its own bucket
	other := g.tokenCallerW3c(t, "mac-ssh")
	if c, b := other("POST", gdBase+"/delete/apply", jsonBody(gdApplyBody(p, "team/sub", "sub"))); c != 502 {
		t.Fatalf("second actor: %d %s", c, b)
	}
	// a broker that provably did nothing gives the slot back
	clk.set(time.Hour + time.Minute)
	g.setReply(errReply("busy"))
	for i := 0; i < DeleteGroupPerActorHour+2; i++ {
		p := g.mustProposeGD(t)
		if c, b := g.applyGD(t, gdApplyBody(p, "team/sub", "sub")); c != 409 || v1Code(b) != "busy" {
			t.Fatalf("busy %d: %d %s", i, c, b)
		}
	}
}
