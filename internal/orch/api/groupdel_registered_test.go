package api

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aigate/internal/orch/store"
	"aigate/internal/registrymsg"
)

// docs/56 (Y-D4): a group delete that takes the registered projects of the
// provider inside the group. propose signs their count and hash from
// describe_group's registered list (checked against orchd's own registry
// read); busy projects are refused before anything is signed; the clone and
// the key folder of each removed id go through removeLocal ONLY after the
// broker answered ok with exactly the signed ids.

// regDesc is describe_group of team/sub (id 9, recorded) with np projects and
// ns subgroups and the registered rows (id, remote path) in the given order.
func regDesc(np, ns int, foreign bool, rows ...[2]string) map[string]any {
	d := gdDesc(gdRow("team/sub", 9, "ok", np, ns, false), true)
	reg := []map[string]any{}
	for _, r := range rows {
		reg = append(reg, map[string]any{"id": r[0], "remote_path": r[1]})
	}
	d["registered"], d["registered_foreign"], d["registered_projects"] = reg, foreign, len(rows)
	if foreign {
		d["registered_projects"] = len(rows) + 1
	}
	return d
}

type regGD struct {
	*gdEnv
	del *delEnv // the registry rows and local files of delete-project tests
}

func (r *regGD) setDesc(d map[string]any) {
	r.mu.Lock()
	r.desc["team/sub"] = d
	r.mu.Unlock()
}

// newRegGD: team/sub (3 projects, 1 subgroup) holds test-1 and test-2 (gl,
// with clones and key folders); beside (a sibling group with the same
// prefix) has a clone too.
func newRegGD(t *testing.T) *regGD {
	t.Helper()
	g := newGDEnv(t)
	r := &regGD{gdEnv: g, del: &delEnv{w3cEnv: g.w3cEnv}}
	r.del.addDel(t, delProject{id: "test-1", origin: "created", prov: "gl", remote: "team/sub/test-1", remoteID: 31, withKey: true})
	r.del.addDel(t, delProject{id: "test-2", origin: "created", prov: "gl", remote: "team/sub/deeper/test-2", remoteID: 32, withKey: true})
	r.del.addDel(t, delProject{id: "beside", origin: "created", prov: "gl", remote: "team/subway/beside", remoteID: 33, withKey: true})
	g.desc["team/sub"] = regDesc(3, 1, false, [2]string{"test-1", "team/sub/test-1"}, [2]string{"test-2", "team/sub/deeper/test-2"})
	g.removed = []string{"test-1", "test-2"}
	return r
}

func (r *regGD) clone(id string) string  { return filepath.Join(r.root, id) }
func (r *regGD) keyDir(id string) string { return filepath.Join(r.keysDir(), id) }

func (r *regGD) propose(t *testing.T) w3cProposal {
	t.Helper()
	c, b := r.proposeGD(t, "team/sub", "team/sub")
	if c != 200 {
		t.Fatalf("propose: %d %s", c, b)
	}
	var p w3cProposal
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func (r *regGD) apply(t *testing.T, p w3cProposal) (int, []byte) {
	t.Helper()
	return r.applyGD(t, gdApplyBody(p, "team/sub", "team/sub"))
}

func (r *regGD) localsLeft(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if !exists(r.clone(id)) || !exists(r.keyDir(id)) {
			t.Fatalf("%s: a local file was touched", id)
		}
	}
}

func TestGroupDeleteRegisteredProposeAndApply(t *testing.T) {
	r := newRegGD(t)
	p := r.propose(t)
	hash := registrymsg.RegisteredSHA256([]string{"test-1", "test-2"})
	want := map[string]any{"group_path": "team/sub", "group_id": "9", "confirm_name": "team/sub", "expected_projects": "3", "expected_subgroups": "1",
		"expected_registered": "2", "registered_sha256": hash}
	if jsonBody(p.Fields) != jsonBody(want) {
		t.Fatalf("fields %s", jsonBody(p.Fields))
	}
	if h, _ := registrymsg.ChangeHash(registrymsg.ActionDeleteGroup, "gl", want); p.Change != h {
		t.Fatal("change")
	}
	if len(p.Preview) != 5 || !strings.Contains(p.Preview[3], "등록된 프로젝트 2개") || !strings.Contains(p.Preview[3], "test-1, test-2") ||
		!strings.Contains(p.Preview[3], "클론") || p.Preview[4] != deleteStamp {
		t.Fatalf("preview %q", p.Preview)
	}
	// the clones are there while the broker works: nothing local goes first
	seen := false
	r.mu.Lock()
	r.onDelete = func(map[string]any) {
		seen = exists(r.clone("test-1")) && exists(r.clone("test-2")) && exists(r.keyDir("test-1"))
	}
	r.mu.Unlock()
	c, b := r.apply(t, p)
	if c != 200 || string(b) != `{"deleted_projects":3,"deleted_subgroups":1,"group":"team/sub",`+
		`"local":{"test-1":{"clone":"removed","key":"removed"},"test-2":{"clone":"removed","key":"removed"}},`+
		`"provider":"gl","removed_registered":["test-1","test-2"],"state":"requested"}`+"\n" {
		t.Fatalf("apply: %d %s", c, b)
	}
	if !seen {
		t.Fatal("a local file went before the broker's answer")
	}
	for _, id := range []string{"test-1", "test-2"} {
		if exists(r.clone(id)) || exists(r.keyDir(id)) {
			t.Fatalf("%s left", id)
		}
	}
	r.localsLeft(t, "beside")
	var args map[string]any
	if calls := r.deletes(); len(calls) != 1 || json.Unmarshal(calls[0].Args, &args) != nil || args["expected_registered"] != "2" ||
		args["registered_sha256"] != hash || len(args) != 12 {
		t.Fatalf("broker args %v", args)
	}
	ev := r.ledgerPayloads(t, "group_delete")
	if len(ev) != 1 || ev[0]["ok"] != true || fmt.Sprint(ev[0]["removed_registered"]) != "2" || ledgerKeys(ev[0]) != "action,actor,code,ok,removed_registered,subject" {
		t.Fatalf("ledger %v", ev)
	}
}

// The broker refused, failed, or its answer is not exactly the signed ids:
// NO local file is touched.
func TestGroupDeleteRegisteredNoLocalOnBrokerFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		reply   string
		removed []string
		status  int
		code    string
	}{
		"refused":         {errReply("remove_refused"), nil, 502, "remove_refused"},
		"partial":         {errReply("delete_group_partial"), nil, 504, "delete_group_partial"},
		"group_changed":   {errReply("group_changed"), nil, 409, "group_changed"},
		"timeout":         {errReply("timeout"), nil, 504, "outcome_unknown"},
		"dropped":         {"DROP", nil, 504, "outcome_unknown"},
		"no ids":          {"", []string{}, 504, "outcome_unknown"},
		"one id":          {"", []string{"test-1"}, 504, "outcome_unknown"},
		"another id":      {"", []string{"test-1", "beside"}, 504, "outcome_unknown"},
		"unsorted":        {"", []string{"test-2", "test-1"}, 504, "outcome_unknown"},
		"an id too many":  {"", []string{"test-1", "test-2", "beside"}, 504, "outcome_unknown"},
		"ids not a list":  {`{"ok":true,"result":{"group":"team/sub","state":"requested","deleted_projects":3,"deleted_subgroups":1,"removed_registered":"test-1"}}`, nil, 504, "outcome_unknown"},
		"ids absent (0?)": {`{"ok":true,"result":{"group":"team/sub","state":"requested","deleted_projects":3,"deleted_subgroups":1}}`, nil, 504, "outcome_unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRegGD(t)
			p := r.propose(t)
			r.setReply(tc.reply)
			if tc.removed != nil {
				r.mu.Lock()
				r.removed = tc.removed
				r.mu.Unlock()
			}
			c, b := r.apply(t, p)
			if c != tc.status || v1Code(b) != tc.code {
				t.Fatalf("apply: %d %s", c, b)
			}
			if len(r.deletes()) != 1 {
				t.Fatal("no delete call")
			}
			r.localsLeft(t, "test-1", "test-2", "beside")
		})
	}
}

// A part of the local removal fails: the group is gone already, so the
// answer is 200 with local_partial and what remains.
func TestGroupDeleteRegisteredLocalPartial(t *testing.T) {
	r := newRegGD(t)
	p := r.propose(t)
	r.mu.Lock()
	r.onDelete = func(map[string]any) {
		// test-2's clone stops being a removable project folder meanwhile
		os.RemoveAll(filepath.Join(r.clone("test-2"), ".git"))
	}
	r.mu.Unlock()
	c, b := r.apply(t, p)
	if c != 200 || string(b) != `{"deleted_projects":3,"deleted_subgroups":1,"group":"team/sub",`+
		`"local":{"test-1":{"clone":"removed","key":"removed"},"test-2":{"clone":"kept_in_place","key":"removed"}},`+
		`"local_partial":true,"provider":"gl","remaining":[{"id":"test-2","items":["clone"]}],`+
		`"removed_registered":["test-1","test-2"],"state":"requested"}`+"\n" {
		t.Fatalf("apply: %d %s", c, b)
	}
	if exists(r.clone("test-1")) || !exists(r.clone("test-2")) || exists(r.keyDir("test-2")) {
		t.Fatal("local files")
	}
	if ev := r.ledgerPayloads(t, "group_delete"); len(ev) != 1 || ev[0]["ok"] != true || fmt.Sprint(ev[0]["removed_registered"]) != "2" {
		t.Fatalf("ledger %v", ev)
	}
}

// Refusals before anything is signed or sent (and again at apply).
func TestGroupDeleteRegisteredRefusedBeforeSigning(t *testing.T) {
	for name, tc := range map[string]struct {
		setup  func(t *testing.T, r *regGD)
		status int
		code   string
	}{
		"a task of test-2 is queued": {func(t *testing.T, r *regGD) { r.del.task(t, r.clone("test-2"), store.StateQueued) }, 409, "busy"},
		"a task of test-1 is preparing": {func(t *testing.T, r *regGD) {
			r.del.task(t, r.clone("test-1"), store.StatePreparing)
		}, 409, "busy"},
		"a clone into test-1 runs": {func(t *testing.T, r *regGD) {
			if !r.d.handler.guard.tryClone(r.clone("test-1")) {
				t.Fatal("guard")
			}
		}, 409, "busy"},
		"another provider's row (broker)": {func(t *testing.T, r *regGD) {
			r.setDesc(regDesc(3, 1, true, [2]string{"test-1", "team/sub/test-1"}, [2]string{"test-2", "team/sub/deeper/test-2"}))
		}, 409, "group_in_use"},
		"another provider's row (registry)": {func(t *testing.T, r *regGD) {
			r.del.addDel(t, delProject{id: "foreign", origin: "created", prov: "gh", remote: "team/sub/foreign", remoteID: 40})
		}, 409, "group_in_use"},
		"the registry has one more": {func(t *testing.T, r *regGD) {
			r.del.addDel(t, delProject{id: "test-3", origin: "created", prov: "gl", remote: "Team/Sub/test-3", remoteID: 34})
		}, 409, "group_changed"},
		"the broker lists one more": {func(t *testing.T, r *regGD) {
			r.setDesc(regDesc(3, 1, false, [2]string{"test-1", "team/sub/test-1"}, [2]string{"test-2", "team/sub/deeper/test-2"},
				[2]string{"test-3", "team/sub/test-3"}))
		}, 409, "group_changed"},
		"more registered than projects": {func(t *testing.T, r *regGD) {
			r.setDesc(regDesc(1, 1, false, [2]string{"test-1", "team/sub/test-1"}, [2]string{"test-2", "team/sub/deeper/test-2"}))
		}, 409, "group_changed"},
		"a clone that is not a project folder": {func(t *testing.T, r *regGD) {
			os.RemoveAll(filepath.Join(r.clone("test-1"), ".git"))
			os.WriteFile(filepath.Join(r.clone("test-1"), ".git"), []byte("gitdir: /elsewhere"), 0o644)
		}, 409, "local_unsafe"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRegGD(t)
			tc.setup(t, r)
			c, b := r.proposeGD(t, "team/sub", "team/sub")
			if c != tc.status || v1Code(b) != tc.code {
				t.Fatalf("propose: %d %s", c, b)
			}
			body := map[string]any{"path": "team/sub", "confirm_name": "team/sub", "change": strings.Repeat("a", 64), "request": strings.Repeat("b", 32),
				"issued": "2026-11-18T01:02:03Z", "signature": webauthnSig}
			if c, b := r.applyGD(t, body); c != tc.status || v1Code(b) != tc.code {
				t.Fatalf("apply: %d %s", c, b)
			}
			if len(r.deletes()) != 0 {
				t.Fatal("reached delete_group")
			}
		})
	}
	// registered projects need the full path typed
	r := newRegGD(t)
	if c, b := r.proposeGD(t, "team/sub", "sub"); c != 400 || v1Code(b) != "confirm_mismatch" {
		t.Fatalf("last segment: %d %s", c, b)
	}
}

// apply recomputes the registered list: another one since the proposal is
// change_mismatch before anything is sent.
func TestGroupDeleteRegisteredApplyRecomputes(t *testing.T) {
	r := newRegGD(t)
	p := r.propose(t)
	r.setDesc(regDesc(3, 1, false, [2]string{"test-1", "team/sub/test-1"}))
	r.del.wb.mu.Lock()
	kept := r.del.wb.projects[:0:0]
	for _, row := range r.del.wb.projects {
		if row["id"] != "test-2" {
			kept = append(kept, row)
		}
	}
	r.del.wb.projects = kept
	r.del.wb.mu.Unlock()
	if c, b := r.apply(t, p); c != 400 || v1Code(b) != "change_mismatch" {
		t.Fatalf("apply: %d %s", c, b)
	}
	if len(r.deletes()) != 0 {
		t.Fatal("reached delete_group")
	}
	r.localsLeft(t, "test-1", "test-2")
}

// describe passes the registered list through, re-bounded.
func TestGroupsDescribeRegistered(t *testing.T) {
	r := newRegGD(t)
	c, b := r.sockJSON(t, "GET", gpBase+"/describe?path=team/sub", "")
	if c != 200 || !strings.Contains(string(b), `"registered":[{"id":"test-1","remote_path":"team/sub/test-1"},{"id":"test-2","remote_path":"team/sub/deeper/test-2"}],"registered_foreign":false`) {
		t.Fatalf("%d %s", c, b)
	}
	for name, mod := range map[string]func(d map[string]any){
		"unsorted": func(d map[string]any) {
			d["registered"] = []map[string]any{{"id": "test-2", "remote_path": "team/sub/b"}, {"id": "test-1", "remote_path": "team/sub/a"}}
		},
		"twice": func(d map[string]any) {
			d["registered"] = []map[string]any{{"id": "a1", "remote_path": "team/sub/a"}, {"id": "a1", "remote_path": "team/sub/a"}}
		},
		"outside": func(d map[string]any) {
			d["registered"] = []map[string]any{{"id": "a1", "remote_path": "team/subway/a"}}
		},
		"bad id": func(d map[string]any) {
			d["registered"] = []map[string]any{{"id": "../x", "remote_path": "team/sub/a"}}
		},
		"hostile path": func(d map[string]any) {
			d["registered"] = []map[string]any{{"id": "a1", "remote_path": "team/sub/a‮"}}
		},
		"more than the count": func(d map[string]any) {
			d["registered_projects"] = 1
		},
		"not ok": func(d map[string]any) { d["state"], d["name"] = "unknown", "" },
		"foreign only": func(d map[string]any) {
			delete(d, "registered")
		},
		"100": func(d map[string]any) {
			rows := []map[string]any{}
			for i := 0; i < 100; i++ {
				id := "p" + string(rune('a'+i/26)) + string(rune('a'+i%26))
				rows = append(rows, map[string]any{"id": id, "remote_path": "team/sub/" + id})
			}
			d["registered"], d["registered_projects"] = rows, 100
		},
	} {
		d := regDesc(3, 1, false, [2]string{"test-1", "team/sub/test-1"}, [2]string{"test-2", "team/sub/deeper/test-2"})
		mod(d)
		r.setDesc(d)
		if c, b := r.sockJSON(t, "GET", gpBase+"/describe?path=team/sub", ""); c != 502 || v1Code(b) != "broker_error" {
			t.Errorf("%s: %d %s", name, c, b)
		}
	}
}
