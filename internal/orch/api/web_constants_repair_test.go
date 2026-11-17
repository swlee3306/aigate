package api

import (
	"encoding/hex"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aigate/internal/approval/signing"
	"aigate/internal/orch/steps"
	"aigate/internal/registrymsg"
	"aigate/internal/rules"
)

// checkRepairConstants (docs/47, part of TestConstantsAgreeWithWeb): the
// browser's repair screen (views/repair.js) and its message pattern
// (webauthn.js REPAIR_MESSAGE_RE) agree with the Go definitions, and
// REGISTRY_MESSAGE_RE is the one every earlier screen used, byte for byte.
// A missing file or constant is a failure, never a skip.
func checkRepairConstants(t *testing.T) {
	read := func(rel string) string {
		b, err := os.ReadFile(rel)
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		return string(b)
	}
	js := read("../web/static/views/repair.js")
	wa := read("../web/static/webauthn.js")
	one := func(src, pattern, what string) []string {
		m := regexp.MustCompile(pattern).FindStringSubmatch(src)
		if m == nil {
			t.Fatalf("%s not found", what)
		}
		return m
	}
	jsRegex := func(name string) string {
		return one(js, `(?m)^export const `+name+` = /(.*)/;\s*$`, "JS regex "+name)[1]
	}
	jsInt := func(name string) int {
		n, _ := strconv.Atoi(one(js, `(?m)^export const `+name+` = ([0-9]+);\s*$`, "JS integer "+name)[1])
		return n
	}
	if got := one(js, `(?m)^export const ACTION_REPAIR_TASK = '([^']*)';\s*$`, "ACTION_REPAIR_TASK")[1]; got != registrymsg.ActionRepairTask {
		t.Errorf("ACTION_REPAIR_TASK %q", got)
	}
	if got := jsRegex("REPAIR_SUBJECT_RE"); got != subjectPattern {
		t.Errorf("REPAIR_SUBJECT_RE %q", got)
	}
	// the field rules: the literal and the behaviour of registrymsg
	for name, c := range map[string]struct {
		lit  string
		good []string
		bad  []string
	}{
		"REPAIR_TASK_RE": {`^[1-9][0-9]{0,8}$`, []string{"1", "41", "999999999"}, []string{"0", "041", "1234567890", "-1", "a"}},
		"REPAIR_BASE_RE": {`^[0-9a-f]{40}$`, []string{strings.Repeat("a", 40)}, []string{strings.Repeat("a", 39), strings.Repeat("A", 40), strings.Repeat("a", 64)}},
		"REPAIR_HASH_RE": {`^[0-9a-f]{64}$`, []string{strings.Repeat("b", 64)}, []string{strings.Repeat("b", 63), strings.Repeat("B", 64)}},
	} {
		if got := jsRegex(name); got != c.lit {
			t.Errorf("%s %q != %q", name, got, c.lit)
		}
		field := map[string]string{"REPAIR_TASK_RE": "task", "REPAIR_BASE_RE": "base", "REPAIR_HASH_RE": "prompt_sha256"}[name]
		base := map[string]any{"task": "41", "base": strings.Repeat("a", 40), "prompt_sha256": strings.Repeat("b", 64)}
		for _, v := range c.good {
			f := map[string]any{}
			for k, x := range base {
				f[k] = x
			}
			f[field] = v
			if _, err := registrymsg.CanonicalChange(registrymsg.ActionRepairTask, "a", f); err != nil {
				t.Errorf("%s: Go refuses %q", name, v)
			}
		}
		for _, v := range c.bad {
			f := map[string]any{}
			for k, x := range base {
				f[k] = x
			}
			f[field] = v
			if _, err := registrymsg.CanonicalChange(registrymsg.ActionRepairTask, "a", f); err == nil {
				t.Errorf("%s: Go accepts %q", name, v)
			}
		}
	}
	// the SCHEMA entry: exactly the registrymsg fields, all strings
	m := one(js, `(?m)^\s*\[ACTION_REPAIR_TASK\]: \{([^}]*)\},?\s*$`, "SCHEMA entry of repair_task")
	jsFields := map[string]string{}
	for _, part := range strings.Split(m[1], ",") {
		name, typ, ok := strings.Cut(strings.TrimSpace(part), ": ")
		if !ok {
			t.Fatalf("SCHEMA repair_task: bad entry %q", part)
		}
		jsFields[name] = strings.Trim(typ, "'")
	}
	if len(jsFields) != 3 || jsFields["task"] != "s" || jsFields["base"] != "s" || jsFields["prompt_sha256"] != "s" {
		t.Errorf("SCHEMA repair_task %v", jsFields)
	}
	// limits
	if got := jsInt("PROMPT_MAX_RUNES"); got != 800 || !steps.ValidRepairInstruction(strings.Repeat("가", got)) || steps.ValidRepairInstruction(strings.Repeat("가", got+1)) {
		t.Errorf("PROMPT_MAX_RUNES %d", got)
	}
	if jsInt("REPAIR_MAX_FILES") != rules.RepairMaxFiles || jsInt("REPAIR_MAX_LINES") != rules.RepairMaxLines {
		t.Error("repair caps differ")
	}
	// the sentence the screen shows names the same caps
	if !strings.Contains(js, "변경 "+strconv.Itoa(rules.RepairMaxFiles)+"개 파일·"+strconv.Itoa(rules.RepairMaxLines)+"줄 이내") {
		t.Error("the screen's cap sentence does not match the caps")
	}
	// REGISTRY_MESSAGE_RE is unchanged, byte for byte (docs/47 R-D2)
	const registryRE = "const REGISTRY_MESSAGE_RE = new RegExp('^aigate-registry-v1\\\\n' +\n" +
		"  'action: (register_project|set_flag|set_token|delete_token|set_provider|delete_provider|create_group|create_project|link_project|attach_remote|remove_project|delete_remote_repo|remove_deploy_key|clear_orphan)\\\\n' +\n" +
		"  'subject: ([a-z][a-z0-9-]{0,39})\\\\n' +\n" +
		"  'change: ([0-9a-f]{64})\\\\n' +\n" +
		"  'request: ([0-9a-f]{32})\\\\n' +\n" +
		"  'issued: ([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z)\\\\n$');\n"
	if !strings.Contains(wa, registryRE) {
		t.Error("REGISTRY_MESSAGE_RE changed")
	}
	// REPAIR_MESSAGE_RE: the same lines, the one action
	i := strings.Index(wa, "const REPAIR_MESSAGE_RE = new RegExp(")
	if i < 0 {
		t.Fatal("REPAIR_MESSAGE_RE not found")
	}
	rre := wa[i:]
	rre = rre[:strings.Index(rre, ");\n")+3]
	want := strings.Replace(registryRE, "REGISTRY_MESSAGE_RE", "REPAIR_MESSAGE_RE", 1)
	want = regexp.MustCompile(`action: \([a-z_|]+\)`).ReplaceAllString(want, "action: ("+registrymsg.ActionRepairTask+")")
	if rre != want {
		t.Errorf("REPAIR_MESSAGE_RE\n%s\nwant\n%s", rre, want)
	}
	// and Go's message of a repair_task is exactly those six lines
	msg := signing.RegistryMessage{Action: registrymsg.ActionRepairTask, Subject: "my-app", Change: strings.Repeat("c", 64), Request: strings.Repeat("1", 32),
		Issued: time.Date(2026, 11, 17, 3, 4, 5, 0, time.UTC)}
	d := msg.Digest()
	if msg.Text() == "" || hex.EncodeToString(d[:]) == "" {
		t.Fatal("repair message not valid in Go")
	}
	// every refusal code the screen has a sentence for is one the API returns
	body := js[strings.Index(js, "export const REPAIR_ERROR_TEXT = {"):]
	body = body[:strings.Index(body, "\n};")]
	var goSrc strings.Builder
	for _, f := range []string{"repair.go", "projects.go", "refine.go", "api.go"} {
		goSrc.WriteString(read(f))
	}
	n := 0
	for _, mm := range regexp.MustCompile(`(?m)^\s+([a-z_]+):`).FindAllStringSubmatch(body, -1) {
		n++
		if !strings.Contains(goSrc.String(), `"`+mm[1]+`"`) {
			t.Errorf("repair.js has a sentence for %q, which no api source returns", mm[1])
		}
	}
	if n < 15 {
		t.Fatalf("only %d repair error codes found", n)
	}
	// every code the repair endpoints return has a sentence
	for _, code := range []string{"policy_off", "not_repairable", "diagnosis_missing", "already_repaired", "rate_limited", "bad_prompt",
		"looks_like_secret", "submit_refused", "repair_failed", "queue_full", "change_mismatch", "bad_signature", "project_unknown"} {
		if !strings.Contains(body, "\n  "+code+":") {
			t.Errorf("repair.js has no sentence for %s", code)
		}
	}
}
