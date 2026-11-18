package registrymsg

import (
	"strings"
	"testing"
	"time"

	"aigate/internal/approval/signing"
)

// docs/52 (G-D4): delete_group, a signed deletion of a GitLab group this tool
// created. Subject: the provider id; fields (all strings): group_path,
// group_id, confirm_name.

func groupDelFields() map[string]any {
	return map[string]any{"group_path": "team/sub", "group_id": "42", "confirm_name": "sub"}
}

func TestDeleteGroupSchema(t *testing.T) {
	if ActionDeleteGroup != "delete_group" || signing.RegistryActionDeleteGroup != ActionDeleteGroup {
		t.Fatalf("constants: %q %q", ActionDeleteGroup, signing.RegistryActionDeleteGroup)
	}
	want := map[string]fieldKind{"group_path": kindString, "group_id": kindString, "confirm_name": kindString}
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
	if string(c) != `{"action":"delete_group","fields":{"confirm_name":"sub","group_id":"42","group_path":"team/sub"},"subject":"gl"}` {
		t.Fatalf("canonical %s", c)
	}
	ok := []map[string]any{
		{"group_path": "team", "group_id": "7", "confirm_name": "team"},
		{"group_path": "a1/b2/c3/d4", "group_id": "999999999999999", "confirm_name": "d4"},
		// docs/53: an unrecorded group is confirmed by its full path
		{"group_path": "team/sub", "group_id": "42", "confirm_name": "team/sub"},
		{"group_path": "a1/b2/c3/d4", "group_id": "7", "confirm_name": "a1/b2/c3/d4"},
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
		"extra field":        func(f map[string]any) { f["also_local"] = true },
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
