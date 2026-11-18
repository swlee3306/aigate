package registrymsg

import (
	"crypto/sha256"
	"encoding/hex"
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
	return map[string]any{"group_path": "team/sub", "group_id": "42", "confirm_name": "sub", "expected_projects": "0", "expected_subgroups": "0",
		"expected_registered": "0", "registered_sha256": emptySHA256}
}

// emptySHA256 is the SHA-256 of no bytes: registered_sha256 of no registered project.
const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// docs/56 (Y-D1): the hash over the sorted project ids joined by "\n".
func TestRegisteredSHA256(t *testing.T) {
	for name, tc := range map[string]struct {
		ids  []string
		want string
	}{
		"none":       {nil, emptySHA256},
		"empty":      {[]string{}, emptySHA256},
		"one":        {[]string{"test-1"}, "%"},
		"two sorted": {[]string{"test-2", "test-1"}, "#"},
	} {
		want := tc.want
		switch want {
		case "%":
			want = sha256Hex("test-1")
		case "#":
			want = sha256Hex("test-1\ntest-2")
		}
		if got := RegisteredSHA256(tc.ids); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	// the caller's slice is not reordered
	ids := []string{"b-1", "a-1"}
	RegisteredSHA256(ids)
	if ids[0] != "b-1" {
		t.Fatal("the input was sorted in place")
	}
}

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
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
	// docs/56 (Y-D1): the registered projects the signer saw (count and hash)
	want := map[string]fieldKind{"group_path": kindString, "group_id": kindString, "confirm_name": kindString,
		"expected_projects": kindString, "expected_subgroups": kindString, "expected_registered": kindString, "registered_sha256": kindString}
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
	if string(c) != `{"action":"delete_group","fields":{"confirm_name":"sub","expected_projects":"0","expected_registered":"0","expected_subgroups":"0","group_id":"42","group_path":"team/sub","registered_sha256":"`+emptySHA256+`"},"subject":"gl"}` {
		t.Fatalf("canonical %s", c)
	}
	ok := []map[string]any{
		{"group_path": "team", "group_id": "7", "confirm_name": "team", "expected_projects": "0", "expected_subgroups": "0", "expected_registered": "0", "registered_sha256": emptySHA256},
		{"group_path": "a1/b2/c3/d4", "group_id": "999999999999999", "confirm_name": "d4", "expected_projects": "0", "expected_subgroups": "0", "expected_registered": "0", "registered_sha256": emptySHA256},
		// docs/53: an unrecorded group is confirmed by its full path
		{"group_path": "team/sub", "group_id": "42", "confirm_name": "team/sub", "expected_projects": "0", "expected_subgroups": "0", "expected_registered": "0", "registered_sha256": emptySHA256},
		{"group_path": "a1/b2/c3/d4", "group_id": "7", "confirm_name": "a1/b2/c3/d4", "expected_projects": "0", "expected_subgroups": "0", "expected_registered": "0", "registered_sha256": emptySHA256},
		// docs/55: a group with contents
		{"group_path": "team/sub", "group_id": "42", "confirm_name": "team/sub", "expected_projects": "3", "expected_subgroups": "2", "expected_registered": "0", "registered_sha256": emptySHA256},
		{"group_path": "team/sub", "group_id": "42", "confirm_name": "team/sub", "expected_projects": "99", "expected_subgroups": "99", "expected_registered": "0", "registered_sha256": emptySHA256},
		{"group_path": "team/sub", "group_id": "42", "confirm_name": "team/sub", "expected_projects": "10", "expected_subgroups": "0", "expected_registered": "0", "registered_sha256": emptySHA256},
		// docs/56: registered projects inside the group
		{"group_path": "team/sub", "group_id": "42", "confirm_name": "team/sub", "expected_projects": "3", "expected_subgroups": "0", "expected_registered": "2", "registered_sha256": sha256Hex("test-1\ntest-2")},
		{"group_path": "team/sub", "group_id": "42", "confirm_name": "team/sub", "expected_projects": "99", "expected_subgroups": "0", "expected_registered": "99", "registered_sha256": strings.Repeat("0", 64)},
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
		// docs/56 (Y-D1)
		"registered 100":     func(f map[string]any) { f["expected_registered"] = "100" },
		"registered 01":      func(f map[string]any) { f["expected_registered"] = "01" },
		"registered -1":      func(f map[string]any) { f["expected_registered"] = "-1" },
		"registered empty":   func(f map[string]any) { f["expected_registered"] = "" },
		"registered number":  func(f map[string]any) { f["expected_registered"] = 0 },
		"hash 63":            func(f map[string]any) { f["registered_sha256"] = emptySHA256[:63] },
		"hash 65":            func(f map[string]any) { f["registered_sha256"] = emptySHA256 + "0" },
		"hash upper":         func(f map[string]any) { f["registered_sha256"] = strings.ToUpper(emptySHA256) },
		"hash not hex":       func(f map[string]any) { f["registered_sha256"] = strings.Repeat("g", 64) },
		"hash empty":         func(f map[string]any) { f["registered_sha256"] = "" },
		"missing registered": func(f map[string]any) { delete(f, "expected_registered") },
		"missing hash":       func(f map[string]any) { delete(f, "registered_sha256") },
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
