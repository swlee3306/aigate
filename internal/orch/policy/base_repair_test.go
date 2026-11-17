package policy

import "testing"

// docs/47 R-D8: base_repair is a known allowlist kind, off unless listed,
// clean of the floor, and it changes the hash.
func TestBaseRepairKind(t *testing.T) {
	off, err := Parse([]byte("version: 1\nallowlist: [draft_pr]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if off.AllowList().Permit("base_repair") == nil {
		t.Fatal("base_repair allowed without being listed")
	}
	on, err := Parse([]byte("version: 1\nallowlist: [draft_pr, base_repair]\n"))
	if err != nil {
		t.Fatalf("base_repair refused: %v", err)
	}
	if on.AllowList().Permit("base_repair") != nil || on.Hash() == off.Hash() || Floor("base_repair") != nil {
		t.Fatal("base_repair not allowed when listed, or hash unchanged, or below the floor")
	}
	for _, bad := range []string{"base_repairs", "BASE_REPAIR", "base-repair", "repair"} {
		if _, err := Parse([]byte("version: 1\nallowlist: [" + bad + "]\n")); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
}
