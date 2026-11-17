package broker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"aigate/internal/approval/signing"
	"aigate/internal/registrymsg"
)

const repairMarker = "REPAIR-MARKER-5f1c remove the shim and restore Helper()"

func repairPromptHash() string {
	h := sha256.Sum256([]byte(repairMarker))
	return hex.EncodeToString(h[:])
}

func repairFieldsB() map[string]any {
	return map[string]any{"task": "41", "base": strings.Repeat("ab", 20), "prompt_sha256": repairPromptHash()}
}

func TestAuthorizeRepairSigned(t *testing.T) {
	w := newWEnv(t)
	before := w.regFile()
	good := func() map[string]any {
		return w.signedArgs(w.alice, registrymsg.ActionRepairTask, "repo-a", repairFieldsB())
	}

	// a valid signature: fixed answer, the request id is spent, the registry is unchanged
	args := good()
	res, e := w.do("authorize_repair", args)
	if e != nil {
		t.Fatalf("valid: %v", e)
	}
	b, _ := json.Marshal(res)
	if string(b) != `{"ok":true}` {
		t.Fatalf("answer %s", b)
	}
	w.wantCode("authorize_repair", args, "request_reused")
	if !bytes.Equal(before, w.regFile()) {
		t.Fatal("authorize_repair changed the registry")
	}

	// no signature (absent or null): not_signed
	a := good()
	delete(a, "signature")
	w.wantCode("authorize_repair", a, "not_signed")
	a = good()
	a["signature"] = nil
	w.wantCode("authorize_repair", a, "not_signed")

	// a signature of another key: bad_signature
	mallory := newSSHTestSigner(t, "alice")
	w.wantCode("authorize_repair", w.signedArgs(mallory, registrymsg.ActionRepairTask, "repo-a", repairFieldsB()), "bad_signature")
	// an unknown signer
	w.wantCode("authorize_repair", w.signedArgs(newSSHTestSigner(t, "bob"), registrymsg.ActionRepairTask, "repo-a", repairFieldsB()), "unknown_signer")
	// stale
	old := w.signedArgsWith(w.alice, registrymsg.ActionRepairTask, "repo-a", repairFieldsB(), registrymsg.NewRequestID(), w.now.Add(-time.Hour), signing.NamespaceRegistry)
	w.wantCode("authorize_repair", old, "stale_signature")

	// the signed change differs from the request: change_mismatch (signature over the other change)
	for _, k := range []string{"task", "base", "prompt_sha256"} {
		a := good()
		switch k {
		case "task":
			a[k] = "42"
		case "base":
			a[k] = strings.Repeat("cd", 20)
		default:
			h := sha256.Sum256([]byte(repairMarker + " and more"))
			a[k] = hex.EncodeToString(h[:])
		}
		w.wantCode("authorize_repair", a, "change_mismatch")
	}
	// a signature for another action over the same subject never authorises a repair
	sf := w.signedArgs(w.alice, registrymsg.ActionSetFlag, "repo-a", flagFields("pr", true))
	for k, v := range repairFieldsB() {
		sf[k] = v
	}
	delete(sf, "flag")
	delete(sf, "value")
	w.wantCode("authorize_repair", sf, "bad_signature") // the message names the action

	// unknown project: project_unknown, and the id is NOT spent
	unk := w.signedArgs(w.alice, registrymsg.ActionRepairTask, "no-such", repairFieldsB())
	w.wantCode("authorize_repair", unk, "project_unknown")
	if err := w.s.Used.Mark(unk["request"].(string), w.now); err != nil {
		t.Fatal("project_unknown spent the request id")
	}

	// strict arguments
	for name, mut := range map[string]func(map[string]any){
		"extra prompt":  func(a map[string]any) { a["prompt"] = repairMarker },
		"extra field":   func(a map[string]any) { a["kind"] = "x" },
		"missing task":  func(a map[string]any) { delete(a, "task") },
		"task number":   func(a map[string]any) { a["task"] = 41 },
		"base ref name": func(a map[string]any) { a["base"] = "main" },
		"upper hash":    func(a map[string]any) { a["prompt_sha256"] = strings.ToUpper(repairPromptHash()) },
		"bad subject":   func(a map[string]any) { a["id"] = "Repo-A" },
	} {
		a := good()
		mut(a)
		_, e := w.do("authorize_repair", a)
		if e == nil || (e.Code != "bad_request" && e.Code != "change_mismatch") {
			t.Errorf("%s: %v", name, e)
		}
	}
	// a duplicate key is refused before anything else
	raw := []byte(`{"id":"repo-a","id":"repo-a"}`)
	if _, e := w.s.Handlers["authorize_repair"](context.Background(), raw); codeOf(e) != "bad_request" {
		t.Fatalf("duplicate key: %v", e)
	}

	// the broker log never holds the hash's preimage (it never sees it) nor the hash
	if strings.Contains(w.logs.String(), "REPAIR-MARKER") {
		t.Fatal("instruction in the broker log")
	}
}

func TestAuthorizeRepairOverTheSocket(t *testing.T) {
	w := newWEnv(t)
	args := w.signedArgs(w.alice, registrymsg.ActionRepairTask, "repo-a", repairFieldsB())
	body, _ := json.Marshal(map[string]any{"v": 1, "op": "authorize_repair", "args": args})
	r, raw := call(t, w.sock, string(body))
	if !r.OK || string(r.Result) != `{"ok":true}` {
		t.Fatalf("%s", raw)
	}
	r, raw = call(t, w.sock, string(body))
	if r.OK || r.Code != "request_reused" {
		t.Fatalf("%s", raw)
	}
	if strings.Contains(string(raw), "REPAIR-MARKER") || strings.Contains(w.logs.String(), "REPAIR-MARKER") {
		t.Fatal("marker leaked")
	}
}

// docs/47 R-D7: a repair task's PR body has one fixed line with the parent
// task's number, and never the instruction (title_hint and summary carry the
// prompt "Goal: <instruction>"; the broker only scans them).
func TestMRRepairOfLine(t *testing.T) {
	m := newFactsEnv(t)
	a := m.args()
	a["verdict"] = "ok"
	a["title_hint"] = "Goal: " + repairMarker
	a["summary"] = "Goal: " + repairMarker
	a["facts"] = map[string]any{"repair_of": 41, "approved": false}
	d := m.mrDescription(t, a)
	if !strings.Contains(d, "\n- 복구 작업: 작업 41의 빨간 base를 고칩니다\n") {
		t.Fatalf("body:\n%s", d)
	}
	if strings.Contains(d, "REPAIR-MARKER") || strings.Contains(d, "Goal:") {
		t.Fatalf("instruction in the body:\n%s", d)
	}
	// a bad repair_of drops the facts (the PR is still made, without the line)
	for _, bad := range []any{0, -1, "41", 1.5, true, 1000000000} {
		a := m.args()
		a["facts"] = map[string]any{"repair_of": bad}
		if d := m.mrDescription(t, a); strings.Contains(d, "복구 작업") {
			t.Fatalf("repair_of %v kept:\n%s", bad, d)
		}
	}
	if f, ok := decodeFacts(json.RawMessage(`{"repair_of":7}`)); !ok || f.RepairOf != 7 {
		t.Fatalf("%+v %v", f, ok)
	}
}
