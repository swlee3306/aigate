package registrymsg

import (
	"strings"
	"testing"
	"time"

	"aigate/internal/approval/signing"
)

func repairFields(over map[string]any) map[string]any {
	m := map[string]any{"task": "41", "base": strings.Repeat("a", 40), "prompt_sha256": strings.Repeat("b", 64)}
	for k, v := range over {
		if v == nil {
			delete(m, k)
			continue
		}
		m[k] = v
	}
	return m
}

func TestRepairTaskChange(t *testing.T) {
	c, err := CanonicalChange(ActionRepairTask, "my-app", repairFields(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"action":"repair_task","fields":{"base":"` + strings.Repeat("a", 40) + `","prompt_sha256":"` + strings.Repeat("b", 64) +
		`","task":"41"},"subject":"my-app"}`
	if string(c) != want {
		t.Fatalf("canonical %s", c)
	}
	for _, task := range []string{"1", "999999999"} {
		if _, err := CanonicalChange(ActionRepairTask, "my-app", repairFields(map[string]any{"task": task})); err != nil {
			t.Errorf("task %q refused: %v", task, err)
		}
	}
	for name, f := range map[string]map[string]any{
		"task zero":          repairFields(map[string]any{"task": "0"}),
		"task leading zero":  repairFields(map[string]any{"task": "041"}),
		"task ten digits":    repairFields(map[string]any{"task": "1234567890"}),
		"task signed":        repairFields(map[string]any{"task": "-4"}),
		"task bool":          repairFields(map[string]any{"task": true}),
		"task empty":         repairFields(map[string]any{"task": ""}),
		"base upper":         repairFields(map[string]any{"base": strings.Repeat("A", 40)}),
		"base 39":            repairFields(map[string]any{"base": strings.Repeat("a", 39)}),
		"base 64":            repairFields(map[string]any{"base": strings.Repeat("a", 64)}),
		"base ref name":      repairFields(map[string]any{"base": "main"}),
		"hash upper":         repairFields(map[string]any{"prompt_sha256": strings.Repeat("B", 64)}),
		"hash short":         repairFields(map[string]any{"prompt_sha256": strings.Repeat("b", 63)}),
		"missing task":       repairFields(map[string]any{"task": nil}),
		"missing hash":       repairFields(map[string]any{"prompt_sha256": nil}),
		"extra prompt field": repairFields(map[string]any{"prompt": "fix it"}),
		"extra flag":         repairFields(map[string]any{"value": true}),
	} {
		if _, err := CanonicalChange(ActionRepairTask, "my-app", f); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	for _, s := range []string{"", "My-App", "1a", "a_b"} {
		if _, err := CanonicalChange(ActionRepairTask, s, repairFields(nil)); err == nil {
			t.Errorf("subject %q accepted", s)
		}
	}
	// the other actions did not gain the repair fields
	if _, err := CanonicalChange(ActionSetFlag, "my-app", map[string]any{"flag": "pr", "value": true, "task": "41"}); err == nil {
		t.Error("set_flag accepted a task field")
	}
	// same subject and fields under another action never share a change hash
	h1, _ := ChangeHash(ActionRepairTask, "my-app", repairFields(nil))
	h2, _ := ChangeHash(ActionRemoveDeployKey, "my-app", map[string]any{"remote_path": "a/b"})
	if h1 == "" || h1 == h2 {
		t.Fatal("hash")
	}
}

func TestRepairTaskSigningAgrees(t *testing.T) {
	if ActionRepairTask != "repair_task" || signing.RegistryActionRepairTask != ActionRepairTask {
		t.Fatalf("constants drift: %q %q", ActionRepairTask, signing.RegistryActionRepairTask)
	}
	issued := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	for _, s := range []string{"a", "my-app", "", "A", "1a", "a_b", "a" + strings.Repeat("b", 40)} {
		m := signing.RegistryMessage{Action: ActionRepairTask, Subject: s, Change: strings.Repeat("c", 64), Request: strings.Repeat("1", 32), Issued: issued}
		if got, want := m.Validate() == nil, ValidSubject(s); got != want {
			t.Errorf("subject %q: signing %v registrymsg %v", s, got, want)
		}
	}
	// the message format is the existing six lines, unchanged
	m := signing.RegistryMessage{Action: ActionRepairTask, Subject: "my-app", Change: strings.Repeat("c", 64), Request: strings.Repeat("1", 32), Issued: issued}
	want := "aigate-registry-v1\naction: repair_task\nsubject: my-app\nchange: " + strings.Repeat("c", 64) + "\nrequest: " + strings.Repeat("1", 32) + "\nissued: 2026-11-17T12:00:00Z\n"
	if m.Text() != want {
		t.Fatalf("text %q", m.Text())
	}
	if back, err := signing.ParseRegistryMessage(want); err != nil || back != m {
		t.Fatalf("parse %v %+v", err, back)
	}
}
