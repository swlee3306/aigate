package policy

import "testing"

// docs/46: pr_revise is a known allowlist kind, off unless listed, clean of
// the floor, and it changes the hash.
func TestPRReviseKind(t *testing.T) {
	off, err := Parse([]byte("version: 1\nallowlist: [draft_pr, pr_commands]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if off.AllowList().Permit("pr_revise") == nil {
		t.Fatal("pr_revise allowed without being listed")
	}
	on, err := Parse([]byte("version: 1\nallowlist: [draft_pr, pr_commands, pr_revise]\n"))
	if err != nil {
		t.Fatalf("pr_revise refused: %v", err)
	}
	if on.AllowList().Permit("pr_revise") != nil || on.Hash() == off.Hash() || Floor("pr_revise") != nil {
		t.Fatal("pr_revise not allowed when listed, or hash unchanged, or below the floor")
	}
	for _, bad := range []string{"pr_revises", "PR_REVISE", "pr-revise", "revise"} {
		if _, err := Parse([]byte("version: 1\nallowlist: [" + bad + "]\n")); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
}
