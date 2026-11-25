package gate

import (
	"strings"
	"testing"

	"aigate/internal/rules"
)

func TestWithMessagesAppendsCleanedFailureText(t *testing.T) {
	v := rules.Violation{Rule: "regression", Detail: "d", IDs: []string{"a::x", "a::y", "a::z", "a::w"}}
	side := rules.RunInfo{Messages: map[string]string{
		"a::x": "\x1b[31mExpected\x1b[0m   1\n  Received 2 token=abc123secret",
		"a::y": strings.Repeat("é", 1000),
		"a::z": "third",
		"a::w": "fourth is dropped",
	}}
	got := withMessages(v, side).Detail
	if !strings.Contains(got, "실패 메시지(a::x): Expected 1 Received 2 token=***") {
		t.Fatalf("cleaned text missing: %q", got)
	}
	if strings.Contains(got, "abc123secret") || strings.Contains(got, "\x1b") {
		t.Fatalf("secret or escape leaked: %q", got)
	}
	if strings.Contains(got, "fourth") {
		t.Fatalf("more than %d ids: %q", maxMessageIDs, got)
	}
	if !strings.Contains(got, "…") {
		t.Fatalf("long text should be cut: %q", got)
	}
}

func TestWithMessagesWithoutMessagesKeepsDetail(t *testing.T) {
	v := rules.Violation{Rule: "regression", Detail: "d", IDs: []string{"a::x"}}
	if got := withMessages(v, rules.RunInfo{}).Detail; got != "d" {
		t.Fatalf("detail changed: %q", got)
	}
}
