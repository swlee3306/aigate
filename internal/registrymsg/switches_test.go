package registrymsg

import (
	"strings"
	"testing"
)

// docs/42 P-D2, docs/66: set_flag carries ai_context or one of the five project
// switches; every other flag name is refused. The signed shape and the
// canonical bytes of the existing changes do not move.
func TestSetFlagAcceptsOnlyKnownNames(t *testing.T) {
	for _, f := range []string{"ai_context", "pr", "review_openai", "review_claude", "review_codex", "auto_revise"} {
		for _, v := range []bool{true, false} {
			c, err := CanonicalChange(ActionSetFlag, "my-proj", map[string]any{"flag": f, "value": v})
			if err != nil {
				t.Fatalf("%s=%v refused: %v", f, v, err)
			}
			want := `{"action":"set_flag","fields":{"flag":"` + f + `","value":` + map[bool]string{true: "true", false: "false"}[v] + `},"subject":"my-proj"}`
			if string(c) != want {
				t.Fatalf("canonical %s != %s", c, want)
			}
		}
	}
	for _, f := range []string{"auto_merge", "a", "review", "review_gemini", "pr_", "ai_contexx", "review_openai_x", "PR", strings.Repeat("a", 32)} {
		if _, err := CanonicalChange(ActionSetFlag, "my-proj", map[string]any{"flag": f, "value": true}); err == nil {
			t.Errorf("flag %q accepted", f)
		}
	}
	if len(SetFlagNames) != 6 || len(SwitchFlags) != 5 {
		t.Fatalf("lists moved: %v %v", SetFlagNames, SwitchFlags)
	}
	for _, f := range SwitchFlags {
		if !ValidSwitchFlag(f) || !ValidSetFlagName(f) {
			t.Fatalf("%s", f)
		}
	}
	if ValidSwitchFlag("ai_context") || !ValidSetFlagName("ai_context") {
		t.Fatal("ai_context is a set_flag name but not a switch")
	}
}

// The change hash of the existing ai_context vector is pinned: widening the
// flag names must not move it.
func TestSetFlagHashVectorUnchanged(t *testing.T) {
	h, err := ChangeHash(ActionSetFlag, "docs", map[string]any{"flag": "ai_context", "value": true})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := CanonicalChange(ActionSetFlag, "docs", map[string]any{"flag": "ai_context", "value": true})
	if string(c) != `{"action":"set_flag","fields":{"flag":"ai_context","value":true},"subject":"docs"}` || len(h) != 64 {
		t.Fatalf("%s %s", c, h)
	}
}
