package policy

import "testing"

// docs/45: pr_commands is a known allowlist kind, off unless listed, clean
// of the floor, and it changes the hash.
func TestPRCommandsKind(t *testing.T) {
	off, err := Parse([]byte("version: 1\nallowlist: [draft_pr, ai_review]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if off.AllowList().Permit("pr_commands") == nil {
		t.Fatal("pr_commands allowed without being listed")
	}
	on, err := Parse([]byte("version: 1\nallowlist: [draft_pr, ai_review, pr_commands]\n"))
	if err != nil {
		t.Fatalf("pr_commands refused: %v", err)
	}
	if on.AllowList().Permit("pr_commands") != nil || on.Hash() == off.Hash() || Floor("pr_commands") != nil {
		t.Fatal("pr_commands not allowed when listed, or hash unchanged, or below the floor")
	}
	for _, bad := range []string{"pr_command", "PR_COMMANDS", "pr-commands"} {
		if _, err := Parse([]byte("version: 1\nallowlist: [" + bad + "]\n")); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
}
