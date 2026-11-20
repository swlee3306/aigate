package api

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"aigate/internal/ledger"
	"aigate/internal/orch/policy"
)

// docs/62 "갱신": POST /api/v1/chat/switch. The broker is the fake of chat_test.go.

func (cb *chatBroker) switchCount() int {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	return len(cb.switchArgs)
}

func switchEvents(t *testing.T, ce *chatEnv) []ledger.Event {
	t.Helper()
	evs, err := ledger.Events(policy.OrchLedgerPath(ce.home))
	if err != nil {
		t.Fatal(err)
	}
	var out []ledger.Event
	for _, ev := range evs {
		if ev.Type == "chat_switch" {
			out = append(out, ev)
		}
	}
	return out
}

func TestChatSwitchRoundTripCacheLedger(t *testing.T) {
	ce := newChatEnv(t)
	ce.cb.mu.Lock()
	ce.cb.enabled = false
	ce.cb.mu.Unlock()
	// prime the 5-second status cache with "off"; the handler clock does NOT move
	_, b := ce.as(t, "alice", "GET", "/api/v1/chat/status", "")
	if m := decode(t, b); m["enabled"] != false {
		t.Fatalf("%s", b)
	}
	code, b := ce.as(t, "alice", "POST", "/api/v1/chat/switch", `{"enabled":true}`)
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	if string(b) != `{"enabled":true,"config_locked":false,"changed_at":"2026-11-20T01:02:03Z"}`+"\n" && string(b) != `{"enabled":true,"config_locked":false,"changed_at":"2026-11-20T01:02:03Z"}` {
		t.Fatalf("switch response: %s", b)
	}
	// the cache was invalidated: the very next status shows the change
	_, b = ce.as(t, "alice", "GET", "/api/v1/chat/status", "")
	if m := decode(t, b); m["enabled"] != true || m["changed_at"] != "2026-11-20T01:02:03Z" || m["config_locked"] != false {
		t.Fatalf("status after on: %s", b)
	}
	// the broker got exactly the actor label and the value
	if !reflect.DeepEqual(ce.cb.switchArgs, []map[string]any{{"enabled": true, "actor": "session:alice"}}) {
		t.Fatalf("broker args %v", ce.cb.switchArgs)
	}
	code, b = ce.as(t, "bob", "POST", "/api/v1/chat/switch", `{"enabled":false}`)
	if code != 200 || decode(t, b)["enabled"] != false {
		t.Fatalf("%d %s", code, b)
	}
	_, b = ce.as(t, "alice", "GET", "/api/v1/chat/status", "")
	if m := decode(t, b); m["enabled"] != false {
		t.Fatalf("status after off: %s", b)
	}
	// ledger: one chat_switch event per change with exactly actor, enabled, result
	evs := switchEvents(t, ce)
	if len(evs) != 2 {
		t.Fatalf("%d events", len(evs))
	}
	if !reflect.DeepEqual(evs[0].Payload, map[string]any{"actor": "session:alice", "enabled": true, "result": "ok"}) ||
		!reflect.DeepEqual(evs[1].Payload, map[string]any{"actor": "session:bob", "enabled": false, "result": "ok"}) {
		t.Fatalf("payloads %v %v", evs[0].Payload, evs[1].Payload)
	}
	if _, err := ledger.Verify(policy.OrchLedgerPath(ce.home)); err != nil {
		t.Fatal(err)
	}
}

func TestChatSwitchSessionAndCSRF(t *testing.T) {
	ce := newChatEnv(t)
	// no session
	code, _, b := httpDo(t, ce.srv, "POST", "/api/v1/chat/switch", `{"enabled":true}`, hdr{"Content-Type": "application/json"})
	if code != 401 {
		t.Fatalf("no session: %d %s", code, b)
	}
	tok, csrf := ce.env.newSession(t, "alice")
	// session without the CSRF header, and with a wrong one
	for name, h := range map[string]hdr{
		"no csrf":    {"Cookie": cookie(tok), "Content-Type": "application/json"},
		"wrong csrf": {"Cookie": cookie(tok), CSRFHeader: csrf + "x", "Content-Type": "application/json"},
	} {
		code, _, b := httpDo(t, ce.srv, "POST", "/api/v1/chat/switch", `{"enabled":true}`, h)
		if code != 403 || errCode(b) != "csrf_failed" {
			t.Fatalf("%s: %d %s", name, code, b)
		}
	}
	// GET is not a route for the switch
	code, _, _ = httpDo(t, ce.srv, "GET", "/api/v1/chat/switch", "", hdr{"Cookie": cookie(tok)})
	if code != 405 && code != 404 {
		t.Fatalf("GET: %d", code)
	}
	if ce.cb.switchCount() != 0 || len(switchEvents(t, ce)) != 0 {
		t.Fatal("a refused request reached the broker or the ledger")
	}
}

func TestChatSwitchStrictBody(t *testing.T) {
	ce := newChatEnv(t)
	for name, body := range map[string]string{
		"empty":         ``,
		"object empty":  `{}`,
		"null":          `null`,
		"array":         `[]`,
		"string value":  `{"enabled":"true"}`,
		"number value":  `{"enabled":1}`,
		"null value":    `{"enabled":null}`,
		"extra key":     `{"enabled":true,"actor":"session:root"}`,
		"case":          `{"Enabled":true}`,
		"duplicate":     `{"enabled":true,"enabled":false}`,
		"trailing":      `{"enabled":true}{"enabled":false}`,
		"trailing text": `{"enabled":true} x`,
		"bad utf8":      "{\"enabled\":true,\"x\":\"\xff\"}",
		"too large":     `{"enabled":true,"pad":"` + strings.Repeat("a", 2000) + `"}`,
	} {
		code, b := ce.as(t, "alice", "POST", "/api/v1/chat/switch", body)
		if body == "" { // as() sends no content type for an empty body; still a bad request
			if code != 400 && code != 415 {
				t.Errorf("%s: %d %s", name, code, b)
			}
			continue
		}
		if (code != 400 && code != 413) || (errCode(b) != "bad_request" && errCode(b) != "body_too_large") {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
	if ce.cb.switchCount() != 0 || len(switchEvents(t, ce)) != 0 {
		t.Fatal("a malformed body reached the broker or the ledger")
	}
}

func TestChatSwitchPerUserLimit(t *testing.T) {
	ce := newChatEnv(t)
	for i := 0; i < ChatSwitchPerUserHour; i++ {
		code, b := ce.as(t, "alice", "POST", "/api/v1/chat/switch", `{"enabled":`+map[bool]string{true: "true", false: "false"}[i%2 == 0]+`}`)
		if code != 200 {
			t.Fatalf("change %d: %d %s", i, code, b)
		}
	}
	code, b := ce.as(t, "alice", "POST", "/api/v1/chat/switch", `{"enabled":true}`)
	if code != 429 || errCode(b) != "rate_limited" {
		t.Fatalf("11th: %d %s", code, b)
	}
	if ce.cb.switchCount() != ChatSwitchPerUserHour {
		t.Fatalf("broker calls %d", ce.cb.switchCount())
	}
	// another user has their own budget
	if code, b := ce.as(t, "bob", "POST", "/api/v1/chat/switch", `{"enabled":false}`); code != 200 {
		t.Fatalf("bob: %d %s", code, b)
	}
}

func TestChatSwitchHardOffAndStatusFields(t *testing.T) {
	ce := newChatEnv(t)
	ce.cb.mu.Lock()
	ce.cb.enabled, ce.cb.locked, ce.cb.changed = false, true, "2026-11-19T00:00:00Z"
	ce.cb.mu.Unlock()
	code, b := ce.as(t, "alice", "POST", "/api/v1/chat/switch", `{"enabled":true}`)
	if code != 409 || errCode(b) != "chat_hard_off" {
		t.Fatalf("%d %s", code, b)
	}
	_, b = ce.as(t, "alice", "GET", "/api/v1/chat/status", "")
	m := decode(t, b)
	if len(m) != 5 || m["enabled"] != false || m["config_locked"] != true || m["changed_at"] != "2026-11-19T00:00:00Z" {
		t.Fatalf("%s", b)
	}
	evs := switchEvents(t, ce)
	if len(evs) != 1 || evs[0].Payload["result"] != "chat_hard_off" || evs[0].Payload["enabled"] != true {
		t.Fatalf("%v", evs)
	}
}

func TestChatSwitchBrokerFailures(t *testing.T) {
	cases := map[string]struct {
		reply string
		code  int
		want  string
	}{
		"old broker":       {`{"ok":false,"code":"unknown_op"}`, 503, "broker_unavailable"},
		"persist failed":   {`{"ok":false,"code":"chat_switch_failed"}`, 503, "chat_switch_failed"},
		"broker limit":     {`{"ok":false,"code":"rate_limited"}`, 429, "rate_limited"},
		"busy":             {`{"ok":false,"code":"busy"}`, 503, "broker_unavailable"},
		"broker timeout":   {`{"ok":false,"code":"timeout"}`, 504, "outcome_unknown"},
		"weird code":       {`{"ok":false,"code":"something_else"}`, 502, "broker_error"},
		"wrong state":      {`{"ok":true,"result":{"enabled":false,"config_locked":false,"changed_at":""}}`, 504, "outcome_unknown"},
		"extra field":      {`{"ok":true,"result":{"enabled":true,"config_locked":false,"changed_at":"","x":1}}`, 504, "outcome_unknown"},
		"missing in reply": {`{"ok":true,"result":{"enabled":true}}`, 504, "outcome_unknown"},
		"bad changed_at":   {`{"ok":true,"result":{"enabled":true,"config_locked":false,"changed_at":"<b>x</b>"}}`, 504, "outcome_unknown"},
		"garbage":          {`not json`, 504, "outcome_unknown"},
	}
	for name, tc := range cases {
		ce := newChatEnv(t)
		reply := tc.reply
		ce.cb.mu.Lock()
		ce.cb.switchFn = func(map[string]any) string { return reply }
		ce.cb.mu.Unlock()
		code, b := ce.as(t, "alice", "POST", "/api/v1/chat/switch", `{"enabled":true}`)
		if code != tc.code || (tc.want != "" && errCode(b) != tc.want) {
			t.Errorf("%s: %d %s", name, code, b)
		}
		if strings.Contains(string(b), "<b>") || strings.Contains(string(b), "something_else") {
			t.Errorf("%s: broker text leaked: %s", name, b)
		}
	}
}

func TestChatSwitchBrokerDown(t *testing.T) {
	e := newEnv(t, noSteps{}, 1) // no broker socket
	srv := e.httpServer(t)
	tok, csrf := e.newSession(t, "alice")
	code, _, b := httpDo(t, srv, "POST", "/api/v1/chat/switch", `{"enabled":true}`, hdr{"Cookie": cookie(tok), CSRFHeader: csrf, "Content-Type": "application/json"})
	if code != 503 || errCode(b) != "broker_unavailable" {
		t.Fatalf("%d %s", code, b)
	}
	// a socket nobody listens on
	home := t.TempDir()
	e2 := newEnv(t, noSteps{}, 1, func(c *Config) { c.BrokerSocket = home + "/none.sock"; c.GateHome = home })
	srv2 := e2.httpServer(t)
	tok, csrf = e2.newSession(t, "alice")
	code, _, b = httpDo(t, srv2, "POST", "/api/v1/chat/switch", `{"enabled":true}`, hdr{"Cookie": cookie(tok), CSRFHeader: csrf, "Content-Type": "application/json"})
	if code != 503 || errCode(b) != "broker_unavailable" {
		t.Fatalf("dead socket: %d %s", code, b)
	}
}

func TestChatSwitchLedgerHoldsNothingElse(t *testing.T) {
	ce := newChatEnv(t)
	ce.as(t, "alice", "POST", "/api/v1/chat/switch", `{"enabled":true}`)
	raw, _ := os.ReadFile(policy.OrchLedgerPath(ce.home))
	for _, ev := range switchEvents(t, ce) {
		keys := []string{}
		for k := range ev.Payload {
			keys = append(keys, k)
		}
		if len(keys) != 3 {
			t.Fatalf("payload keys %v\n%s", keys, raw)
		}
	}
}

func TestChatStatusHostileBrokerFieldsReadAsOff(t *testing.T) {
	ce := newChatEnv(t)
	ce.cb.mu.Lock()
	ce.cb.changed = "<script>alert(1)</script>"
	ce.cb.mu.Unlock()
	_, b := ce.as(t, "alice", "GET", "/api/v1/chat/status", "")
	m := decode(t, b)
	if m["enabled"] != false || m["changed_at"] != "" || strings.Contains(string(b), "script") {
		t.Fatalf("%s", b)
	}
}
