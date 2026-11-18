package registrymsg

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"aigate/internal/approval/signing"
)

// docs/52 (G-D4): delete_group, a signed deletion of a GitLab group this tool
// created. Subject: the provider id; fields (all strings): group_path,
// group_id, confirm_name.

func groupDelFields() map[string]any {
	return map[string]any{"group_path": "team/sub", "group_id": "42", "confirm_name": "sub", "expected_projects": "0", "expected_subgroups": "0"}
}

func TestValidExpectedCount(t *testing.T) {
	for i := 0; i <= 99; i++ {
		if s := strconv.Itoa(i); !ValidExpectedCount(s) {
			t.Errorf("%s refused", s)
		}
	}
	for _, s := range []string{"", "100", "999", "01", "00", "-1", "+1", " 1", "1 ", "1\n", "a", "1a", "１"} {
		if ValidExpectedCount(s) {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestDeleteGroupSchema(t *testing.T) {
	if ActionDeleteGroup != "delete_group" || signing.RegistryActionDeleteGroup != ActionDeleteGroup {
		t.Fatalf("constants: %q %q", ActionDeleteGroup, signing.RegistryActionDeleteGroup)
	}
	// docs/55 (X-D1): the counts the signer saw, decimal strings 0..99
	want := map[string]fieldKind{"group_path": kindString, "group_id": kindString, "confirm_name": kindString,
		"expected_projects": kindString, "expected_subgroups": kindString}
	got := schema[ActionDeleteGroup]
	if len(got) != len(want) {
		t.Fatalf("schema %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("schema field %s: %v, want %v", k, got[k], v)
		}
	}
	if _, ok := optionalFields[ActionDeleteGroup]; ok {
		t.Error("delete_group has no optional fields")
	}
	if len(emptyOK[ActionDeleteGroup]) != 0 {
		t.Error("no field of delete_group may be empty")
	}
	c, err := CanonicalChange(ActionDeleteGroup, "gl", groupDelFields())
	if err != nil {
		t.Fatal(err)
	}
	if string(c) != `{"action":"delete_group","fields":{"confirm_name":"sub","expected_projects":"0","expected_subgroups":"0","group_id":"42","group_path":"team/sub"},"subject":"gl"}` {
		t.Fatalf("canonical %s", c)
	}
	ok := []map[string]any{
		{"group_path": "team", "group_id": "7", "confirm_name": "team", "expected_projects": "0", "expected_subgroups": "0"},
		{"group_path": "a1/b2/c3/d4", "group_id": "999999999999999", "confirm_name": "d4", "expected_projects": "0", "expected_subgroups": "0"},
		// docs/53: an unrecorded group is confirmed by its full path
		{"group_path": "team/sub", "group_id": "42", "confirm_name": "team/sub", "expected_projects": "0", "expected_subgroups": "0"},
		{"group_path": "a1/b2/c3/d4", "group_id": "7", "confirm_name": "a1/b2/c3/d4", "expected_projects": "0", "expected_subgroups": "0"},
		// docs/55: a group with contents
		{"group_path": "team/sub", "group_id": "42", "confirm_name": "team/sub", "expected_projects": "3", "expected_subgroups": "2"},
		{"group_path": "team/sub", "group_id": "42", "confirm_name": "team/sub", "expected_projects": "99", "expected_subgroups": "99"},
		{"group_path": "team/sub", "group_id": "42", "confirm_name": "team/sub", "expected_projects": "10", "expected_subgroups": "0"},
	}
	for _, f := range ok {
		if _, err := CanonicalChange(ActionDeleteGroup, "gl", f); err != nil {
			t.Errorf("%v refused: %v", f, err)
		}
	}
	bad := map[string]func(f map[string]any){
		"path five segments": func(f map[string]any) { f["group_path"] = "a1/b2/c3/d4/e5" },
		"path upper":         func(f map[string]any) { f["group_path"] = "Team" },
		"path dotdot":        func(f map[string]any) { f["group_path"] = "team/../x" },
		"path slash end":     func(f map[string]any) { f["group_path"] = "team/" },
		"path empty":         func(f map[string]any) { f["group_path"] = "" },
		"id zero":            func(f map[string]any) { f["group_id"] = "0" },
		"id leading zero":    func(f map[string]any) { f["group_id"] = "042" },
		"id signed":          func(f map[string]any) { f["group_id"] = "-4" },
		"id 16 digits":       func(f map[string]any) { f["group_id"] = "1234567890123456" },
		"id number":          func(f map[string]any) { f["group_id"] = true },
		"confirm slash end":  func(f map[string]any) { f["confirm_name"] = "team/sub/" },
		"confirm slash lead": func(f map[string]any) { f["confirm_name"] = "/team/sub" },
		"confirm slash dup":  func(f map[string]any) { f["confirm_name"] = "team//sub" },
		"confirm path upper": func(f map[string]any) { f["confirm_name"] = "Team/sub" },
		"confirm five":       func(f map[string]any) { f["confirm_name"] = "a1/b2/c3/d4/e5" },
		"confirm dotdot":     func(f map[string]any) { f["confirm_name"] = "team/../sub" },
		"confirm space":      func(f map[string]any) { f["confirm_name"] = "team/ sub" },
		"confirm upper":      func(f map[string]any) { f["confirm_name"] = "Sub" },
		"confirm one char":   func(f map[string]any) { f["confirm_name"] = "s" },
		"confirm empty":      func(f map[string]any) { f["confirm_name"] = "" },
		"missing id":         func(f map[string]any) { delete(f, "group_id") },
		// docs/55 (X-D1): ^(0|[1-9][0-9]?)$
		"projects 100":      func(f map[string]any) { f["expected_projects"] = "100" },
		"projects 01":       func(f map[string]any) { f["expected_projects"] = "01" },
		"projects 00":       func(f map[string]any) { f["expected_projects"] = "00" },
		"projects -1":       func(f map[string]any) { f["expected_projects"] = "-1" },
		"projects +1":       func(f map[string]any) { f["expected_projects"] = "+1" },
		"projects empty":    func(f map[string]any) { f["expected_projects"] = "" },
		"projects text":     func(f map[string]any) { f["expected_projects"] = "three" },
		"projects space":    func(f map[string]any) { f["expected_projects"] = " 3" },
		"projects newline":  func(f map[string]any) { f["expected_projects"] = "3\n" },
		"projects number":   func(f map[string]any) { f["expected_projects"] = 3 },
		"subgroups 100":     func(f map[string]any) { f["expected_subgroups"] = "100" },
		"subgroups 01":      func(f map[string]any) { f["expected_subgroups"] = "01" },
		"subgroups -1":      func(f map[string]any) { f["expected_subgroups"] = "-1" },
		"subgroups empty":   func(f map[string]any) { f["expected_subgroups"] = "" },
		"subgroups text":    func(f map[string]any) { f["expected_subgroups"] = "x" },
		"subgroups bool":    func(f map[string]any) { f["expected_subgroups"] = false },
		"missing projects":  func(f map[string]any) { delete(f, "expected_projects") },
		"missing subgroups": func(f map[string]any) { delete(f, "expected_subgroups") },
		"extra field":       func(f map[string]any) { f["also_local"] = true },
	}
	for name, mod := range bad {
		f := groupDelFields()
		mod(f)
		if _, err := CanonicalChange(ActionDeleteGroup, "gl", f); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// the subject is a provider id
	for _, s := range []string{"", "Gl", "a/b", "1a"} {
		if _, err := CanonicalChange(ActionDeleteGroup, s, groupDelFields()); err == nil {
			t.Errorf("subject %q accepted", s)
		}
	}
	// drift: signing accepts exactly the subjects registrymsg accepts
	corpus := []string{"a", "aa", "gl", "my-app", "a" + strings.Repeat("b", 39), "a" + strings.Repeat("b", 40),
		"", "A", "1a", "-a", "a_b", "a b", "a.b", "a/b"}
	for _, s := range corpus {
		m := signing.RegistryMessage{Action: ActionDeleteGroup, Subject: s, Change: strings.Repeat("c", 64), Request: strings.Repeat("1", 32),
			Issued: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)}
		if got, want := m.Validate() == nil, ValidProviderID(s); got != want {
			t.Errorf("subject %q: signing %v registrymsg %v", s, got, want)
		}
	}
}
