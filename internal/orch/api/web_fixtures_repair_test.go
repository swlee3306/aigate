package api

import (
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"aigate/internal/approval/signing"
	"aigate/internal/orch/steps"
	"aigate/internal/registrymsg"
)

// TestWebFixturesRepairVectors writes the golden vectors of the repair_task
// change (docs/47) from the real Go code: canonical text and change hash,
// refused field sets, the signed message with its digest, and the prompt
// hashes. repair.test.js reproduces every one in the browser's code.
func TestWebFixturesRepairVectors(t *testing.T) {
	type vec struct {
		Name      string         `json:"name"`
		Subject   string         `json:"subject"`
		Fields    map[string]any `json:"fields"`
		Canonical string         `json:"canonical,omitempty"`
		Change    string         `json:"change,omitempty"`
	}
	f := func(over map[string]any) map[string]any {
		m := map[string]any{"task": "41", "base": "0123456789abcdef0123456789abcdef01234567", "prompt_sha256": steps.PromptSHA256("calc/core.py에 max_of를 되살리세요.")}
		for k, v := range over {
			m[k] = v
		}
		return m
	}
	good := []vec{
		{Name: "repair_task", Subject: "my-app", Fields: f(nil)},
		{Name: "repair_task largest task", Subject: "a", Fields: f(map[string]any{"task": "999999999"})},
		{Name: "repair_task task 1", Subject: "calc-lib", Fields: f(map[string]any{"task": "1", "base": strings.Repeat("f", 40)})},
	}
	for i := range good {
		c, err := registrymsg.CanonicalChange(registrymsg.ActionRepairTask, good[i].Subject, good[i].Fields)
		if err != nil {
			t.Fatalf("%s: %v", good[i].Name, err)
		}
		h, _ := registrymsg.ChangeHash(registrymsg.ActionRepairTask, good[i].Subject, good[i].Fields)
		good[i].Canonical, good[i].Change = string(c), h
	}
	refused := []vec{
		{Name: "task zero", Subject: "my-app", Fields: f(map[string]any{"task": "0"})},
		{Name: "task leading zero", Subject: "my-app", Fields: f(map[string]any{"task": "041"})},
		{Name: "task ten digits", Subject: "my-app", Fields: f(map[string]any{"task": "1234567890"})},
		{Name: "task number", Subject: "my-app", Fields: f(map[string]any{"task": true})},
		{Name: "base short", Subject: "my-app", Fields: f(map[string]any{"base": strings.Repeat("a", 39)})},
		{Name: "base upper", Subject: "my-app", Fields: f(map[string]any{"base": strings.Repeat("A", 40)})},
		{Name: "base ref", Subject: "my-app", Fields: f(map[string]any{"base": "main"})},
		{Name: "hash upper", Subject: "my-app", Fields: f(map[string]any{"prompt_sha256": strings.Repeat("B", 64)})},
		{Name: "prompt instead of hash", Subject: "my-app", Fields: map[string]any{"task": "41", "base": strings.Repeat("a", 40), "prompt": "fix"}},
		{Name: "extra field", Subject: "my-app", Fields: f(map[string]any{"prompt": "fix"})},
		{Name: "missing base", Subject: "my-app", Fields: map[string]any{"task": "41", "prompt_sha256": strings.Repeat("b", 64)}},
		{Name: "subject upper", Subject: "My-App", Fields: f(nil)},
		{Name: "subject underscore", Subject: "a_b", Fields: f(nil)},
	}
	for _, r := range refused {
		if _, err := registrymsg.CanonicalChange(registrymsg.ActionRepairTask, r.Subject, r.Fields); err == nil {
			t.Fatalf("Go accepts %q", r.Name)
		}
	}
	issued := time.Date(2026, 11, 17, 10, 4, 5, 0, time.UTC)
	request := "00112233445566778899aabbccddeeff"
	type msgVec struct {
		Name    string `json:"name"`
		Subject string `json:"subject"`
		Change  string `json:"change"`
		Request string `json:"request"`
		Issued  string `json:"issued"`
		Text    string `json:"text"`
		Digest  string `json:"digest"`
	}
	var messages []msgVec
	for _, g := range good {
		m := signing.RegistryMessage{Action: registrymsg.ActionRepairTask, Subject: g.Subject, Change: g.Change, Request: request, Issued: issued}
		d := m.Digest()
		messages = append(messages, msgVec{Name: g.Name, Subject: g.Subject, Change: g.Change, Request: request, Issued: issued.Format(registryTimeFormat),
			Text: m.Text(), Digest: hex.EncodeToString(d[:])})
	}
	type promptVec struct {
		Prompt string `json:"prompt"`
		SHA256 string `json:"sha256"`
		OK     bool   `json:"ok"`
	}
	var prompts []promptVec
	for _, p := range []string{"calc/core.py에 max_of를 되살리세요.", "fix the import in calc/__init__.py", "이모지 🔧 포함", "a", strings.Repeat("가", 800),
		strings.Repeat("가", 801), " lead", "two\nlines", "tab\there"} {
		prompts = append(prompts, promptVec{Prompt: p, SHA256: steps.PromptSHA256(p), OK: steps.ValidRepairInstruction(p)})
	}
	checkFixture(t, "repair-vectors.json", map[string]any{"good": good, "refused": refused, "messages": messages, "prompts": prompts})
}
