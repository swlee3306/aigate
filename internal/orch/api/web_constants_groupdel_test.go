package api

import (
	"encoding/hex"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aigate/internal/approval/signing"
	"aigate/internal/registrymsg"
)

// checkGroupDelConstants is the "groupdel" subtest of TestConstantsAgreeWithWeb
// (docs/52): the console's copy of the delete_group action and its fields is
// pinned to Go. A missing constant or file is a failure, never a skip.
func checkGroupDelConstants(t *testing.T) {
	b, err := os.ReadFile("../web/static/views/providers.js")
	if err != nil {
		t.Fatalf("providers.js must exist and be readable: %v", err)
	}
	prov := string(b)
	m := regexp.MustCompile(`(?m)^export const ACTION_DELETE_GROUP = '([^']*)';\s*$`).FindStringSubmatch(prov)
	if m == nil || m[1] != registrymsg.ActionDeleteGroup {
		t.Fatalf("ACTION_DELETE_GROUP %v != %q", m, registrymsg.ActionDeleteGroup)
	}
	s := regexp.MustCompile(`(?m)^\s*\[ACTION_DELETE_GROUP\]: \{([^}]*)\},?\s*$`).FindStringSubmatch(prov)
	if s == nil {
		t.Fatal("SCHEMA entry of delete_group not found")
	}
	js := map[string]string{}
	for _, part := range strings.Split(s[1], ",") {
		name, typ, ok := strings.Cut(strings.TrimSpace(part), ": ")
		if !ok {
			t.Fatalf("SCHEMA delete_group: bad entry %q", part)
		}
		js[name] = strings.Trim(typ, "'")
	}
	// docs/55 (X-D1): the two signed counts; docs/56 (Y-D1): the registered
	// projects' count and hash
	want := map[string]string{"group_path": "s", "group_id": "s", "confirm_name": "s", "expected_projects": "s", "expected_subgroups": "s",
		"expected_registered": "s", "registered_sha256": "s"}
	if len(js) != len(want) {
		t.Fatalf("SCHEMA delete_group %v != %v", js, want)
	}
	full := map[string]any{"group_path": "team/sub", "group_id": "9", "confirm_name": "sub", "expected_projects": "0", "expected_subgroups": "0",
		"expected_registered": "0", "registered_sha256": registrymsg.RegisteredSHA256(nil)}
	for name, typ := range want {
		if js[name] != typ {
			t.Errorf("SCHEMA delete_group field %s: %q != %q", name, js[name], typ)
		}
	}
	if _, err := registrymsg.CanonicalChange(registrymsg.ActionDeleteGroup, "gl", full); err != nil {
		t.Errorf("registrymsg refuses the browser's delete_group fields: %v", err)
	}
	for name := range full {
		less := map[string]any{}
		for k, v := range full {
			if k != name {
				less[k] = v
			}
		}
		if _, err := registrymsg.CanonicalChange(registrymsg.ActionDeleteGroup, "gl", less); err == nil {
			t.Errorf("registrymsg accepts delete_group without %s", name)
		}
	}
	// the endpoints are the routes of v1.go
	v1, err := os.ReadFile("v1.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{`"GET "+v1Prefix+"/providers/{id}/created-groups"`, `"POST "+v1Prefix+"/providers/{id}/created-groups/delete/propose"`,
		`"POST "+v1Prefix+"/providers/{id}/created-groups/delete/apply"`,
		// docs/53: the groups panel
		`"GET "+v1Prefix+"/providers/{id}/groups/overview"`, `"GET "+v1Prefix+"/providers/{id}/groups/describe"`,
		`"POST "+v1Prefix+"/providers/{id}/groups/delete/propose"`, `"POST "+v1Prefix+"/providers/{id}/groups/delete/apply"`} {
		if !strings.Contains(string(v1), r) {
			t.Errorf("v1.go has no route %s", r)
		}
	}
}

// TestWebFixturesGroupDelVectors writes the golden vectors of delete_group
// from the real Go code (docs/52). Nothing in the page reads this file yet: it
// is the contract the phase-2 JS must reproduce (like w3f-vectors.json was).
func TestWebFixturesGroupDelVectors(t *testing.T) {
	type vec struct {
		Name      string         `json:"name"`
		Action    string         `json:"action"`
		Subject   string         `json:"subject"`
		Fields    map[string]any `json:"fields"`
		Canonical string         `json:"canonical,omitempty"`
		Change    string         `json:"change,omitempty"`
	}
	// docs/55 (X-D1): every change carries the signed counts; an empty group is 0/0
	// docs/56 (Y-D1): and the registered projects' count and hash (none: 0 and
	// the hash of the empty input)
	empty := registrymsg.RegisteredSHA256(nil)
	two := registrymsg.RegisteredSHA256([]string{"test-2", "test-1"}) // sha256("test-1\ntest-2")
	fr := func(path, id, confirm, projects, subgroups, registered, hash string) map[string]any {
		return map[string]any{"group_path": path, "group_id": id, "confirm_name": confirm, "expected_projects": projects, "expected_subgroups": subgroups,
			"expected_registered": registered, "registered_sha256": hash}
	}
	fc := func(path, id, confirm, projects, subgroups string) map[string]any {
		return fr(path, id, confirm, projects, subgroups, "0", empty)
	}
	withRegistered := func(registered, hash string) map[string]any {
		return fr("team/sub", "9", "team/sub", "3", "0", registered, hash)
	}
	f := func(path, id, confirm string) map[string]any { return fc(path, id, confirm, "0", "0") }
	without := func(name string) map[string]any {
		m := f("team/sub", "9", "team/sub")
		delete(m, name)
		return m
	}
	good := []vec{
		{Name: "top level", Action: "delete_group", Subject: "gl", Fields: f("team", "7", "team")},
		{Name: "nested", Action: "delete_group", Subject: "gl", Fields: f("team/sub", "9", "sub")},
		{Name: "four deep, max id", Action: "delete_group", Subject: "corp-gitlab", Fields: f("a1/b2/c3/d4", "999999999999999", "d4")},
		// docs/53: a group this tool did not create is confirmed by its full path
		{Name: "full path confirm", Action: "delete_group", Subject: "gl", Fields: f("team/sub", "9", "team/sub")},
		{Name: "full path confirm, four deep", Action: "delete_group", Subject: "gl", Fields: f("a1/b2/c3/d4", "12", "a1/b2/c3/d4")},
		// docs/55: a group with contents (always confirmed by its full path)
		{Name: "contents 3/2", Action: "delete_group", Subject: "gl", Fields: fc("team/sub", "9", "team/sub", "3", "2")},
		{Name: "contents 99/99", Action: "delete_group", Subject: "gl", Fields: fc("team/sub", "9", "team/sub", "99", "99")},
		// docs/56: registered projects of the provider inside the group
		{Name: "registered 0, empty hash", Action: "delete_group", Subject: "gl", Fields: withRegistered("0", empty)},
		{Name: "registered 2", Action: "delete_group", Subject: "gl", Fields: withRegistered("2", two)},
		{Name: "registered 99", Action: "delete_group", Subject: "gl", Fields: fr("team/sub", "9", "team/sub", "99", "0", "99",
			registrymsg.RegisteredSHA256([]string{"app-99", "app-01"}))},
	}
	for i := range good {
		c, err := registrymsg.CanonicalChange(good[i].Action, good[i].Subject, good[i].Fields)
		if err != nil {
			t.Fatalf("%s: %v", good[i].Name, err)
		}
		h, _ := registrymsg.ChangeHash(good[i].Action, good[i].Subject, good[i].Fields)
		good[i].Canonical, good[i].Change = string(c), h
	}
	refused := []vec{
		{Name: "id zero", Action: "delete_group", Subject: "gl", Fields: f("team", "0", "team")},
		{Name: "id leading zero", Action: "delete_group", Subject: "gl", Fields: f("team", "07", "team")},
		{Name: "id sixteen digits", Action: "delete_group", Subject: "gl", Fields: f("team", "1234567890123456", "team")},
		{Name: "path upper", Action: "delete_group", Subject: "gl", Fields: f("Team", "7", "team")},
		{Name: "path five segments", Action: "delete_group", Subject: "gl", Fields: f("a1/b2/c3/d4/e5", "7", "e5")},
		{Name: "path dotdot", Action: "delete_group", Subject: "gl", Fields: f("team/../x", "7", "x")},
		{Name: "confirm trailing slash", Action: "delete_group", Subject: "gl", Fields: f("team/sub", "9", "team/sub/")},
		{Name: "confirm leading slash", Action: "delete_group", Subject: "gl", Fields: f("team/sub", "9", "/team/sub")},
		{Name: "confirm double slash", Action: "delete_group", Subject: "gl", Fields: f("team/sub", "9", "team//sub")},
		{Name: "confirm path upper", Action: "delete_group", Subject: "gl", Fields: f("team/sub", "9", "Team/sub")},
		{Name: "confirm five segments", Action: "delete_group", Subject: "gl", Fields: f("a1/b2/c3/d4", "9", "a1/b2/c3/d4/e5")},
		{Name: "confirm dotdot", Action: "delete_group", Subject: "gl", Fields: f("team/sub", "9", "team/../sub")},
		{Name: "confirm empty", Action: "delete_group", Subject: "gl", Fields: f("team/sub", "9", "")},
		{Name: "subject upper", Action: "delete_group", Subject: "GL", Fields: f("team", "7", "team")},
		{Name: "extra field", Action: "delete_group", Subject: "gl", Fields: func() map[string]any { m := f("team", "7", "team"); m["also_local"] = true; return m }()},
		// docs/55 (X-D1): the signed counts are decimal strings 0..99
		{Name: "projects 100", Action: "delete_group", Subject: "gl", Fields: fc("team/sub", "9", "team/sub", "100", "0")},
		{Name: "subgroups 100", Action: "delete_group", Subject: "gl", Fields: fc("team/sub", "9", "team/sub", "0", "100")},
		{Name: "projects leading zero", Action: "delete_group", Subject: "gl", Fields: fc("team/sub", "9", "team/sub", "01", "0")},
		{Name: "subgroups leading zero", Action: "delete_group", Subject: "gl", Fields: fc("team/sub", "9", "team/sub", "0", "01")},
		{Name: "projects negative", Action: "delete_group", Subject: "gl", Fields: fc("team/sub", "9", "team/sub", "-1", "0")},
		{Name: "subgroups negative", Action: "delete_group", Subject: "gl", Fields: fc("team/sub", "9", "team/sub", "0", "-1")},
		{Name: "projects empty", Action: "delete_group", Subject: "gl", Fields: fc("team/sub", "9", "team/sub", "", "0")},
		{Name: "subgroups empty", Action: "delete_group", Subject: "gl", Fields: fc("team/sub", "9", "team/sub", "0", "")},
		{Name: "projects not a number", Action: "delete_group", Subject: "gl", Fields: fc("team/sub", "9", "team/sub", "three", "0")},
		{Name: "subgroups not a number", Action: "delete_group", Subject: "gl", Fields: fc("team/sub", "9", "team/sub", "0", "2x")},
		{Name: "projects a JSON number", Action: "delete_group", Subject: "gl", Fields: func() map[string]any {
			m := fc("team/sub", "9", "team/sub", "0", "0")
			m["expected_projects"] = 3
			return m
		}()},
		{Name: "projects missing", Action: "delete_group", Subject: "gl", Fields: without("expected_projects")},
		{Name: "subgroups missing", Action: "delete_group", Subject: "gl", Fields: without("expected_subgroups")},
		// docs/56 (Y-D1): the registered count is a decimal string 0..99, the
		// hash 64 lowercase hex digits
		{Name: "registered 100", Action: "delete_group", Subject: "gl", Fields: withRegistered("100", two)},
		{Name: "registered leading zero", Action: "delete_group", Subject: "gl", Fields: withRegistered("01", two)},
		{Name: "registered negative", Action: "delete_group", Subject: "gl", Fields: withRegistered("-1", two)},
		{Name: "registered empty", Action: "delete_group", Subject: "gl", Fields: withRegistered("", two)},
		{Name: "registered a JSON number", Action: "delete_group", Subject: "gl", Fields: map[string]any{"group_path": "team/sub", "group_id": "9",
			"confirm_name": "team/sub", "expected_projects": "3", "expected_subgroups": "0", "expected_registered": 2, "registered_sha256": two}},
		{Name: "hash 63 digits", Action: "delete_group", Subject: "gl", Fields: withRegistered("2", two[:63])},
		{Name: "hash 65 digits", Action: "delete_group", Subject: "gl", Fields: withRegistered("2", two+"0")},
		{Name: "hash upper", Action: "delete_group", Subject: "gl", Fields: withRegistered("2", strings.ToUpper(two))},
		{Name: "hash not hex", Action: "delete_group", Subject: "gl", Fields: withRegistered("2", strings.Repeat("g", 64))},
		{Name: "hash empty", Action: "delete_group", Subject: "gl", Fields: withRegistered("0", "")},
		{Name: "registered missing", Action: "delete_group", Subject: "gl", Fields: without("expected_registered")},
		{Name: "hash missing", Action: "delete_group", Subject: "gl", Fields: without("registered_sha256")},
	}
	for _, r := range refused {
		if _, err := registrymsg.CanonicalChange(r.Action, r.Subject, r.Fields); err == nil {
			t.Fatalf("Go accepts %q", r.Name)
		}
	}
	issued := time.Date(2026, 11, 18, 10, 4, 5, 0, time.UTC)
	request := "00112233445566778899aabbccddeeff"
	type msgVec struct {
		Name    string `json:"name"`
		Text    string `json:"text"`
		Digest  string `json:"digest"`
		Change  string `json:"change"`
		Request string `json:"request"`
		Issued  string `json:"issued"`
	}
	var messages []msgVec
	for _, g := range good {
		m := signing.RegistryMessage{Action: g.Action, Subject: g.Subject, Change: g.Change, Request: request, Issued: issued}
		if err := m.Validate(); err != nil {
			t.Fatalf("%s: %v", g.Name, err)
		}
		d := m.Digest()
		messages = append(messages, msgVec{Name: g.Name, Text: m.Text(), Digest: hex.EncodeToString(d[:]), Change: g.Change, Request: request,
			Issued: issued.Format(registryTimeFormat)})
	}
	checkFixture(t, "groupdel-vectors.json", map[string]any{"good": good, "refused": refused, "messages": messages})
}
