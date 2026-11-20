package broker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The runtime chat master switch (chat_switch.go): state file, precedence with
// broker.json chat.enabled, the unsigned set_chat_switch op.

func switchFilePath(e *testEnv) string { return filepath.Join(e.Dir, "state", chatSwitchFile) }

func setSwitch(t *testing.T, s *Server, args any) (map[string]any, *OpError) {
	t.Helper()
	return chatCall(t, s, "set_chat_switch", args)
}

func TestChatSwitchFileAbsentIsOff(t *testing.T) {
	fake := newChatFake(t, func(int) (int, string) { return 200, finalReply("x") })
	e := newTestEnv(t)
	e.Raw["chat"] = map[string]any{"enabled": true} // config allows; the file is absent
	e.write(t)
	s, _ := e.newServer(t, func(s *Server) { s.OpenAI.BaseURL = fake.URL })
	st, oe := chatCall(t, s, "chat_status", map[string]any{})
	if oe != nil || st["enabled"] != false || st["config_locked"] != false || st["changed_at"] != "" || st["remaining_pct"] != float64(100) {
		t.Fatalf("status %v %v", st, oe)
	}
	_, oe = chatCall(t, s, "chat_turn", oneUser("hi"))
	wantCode(t, oe, "chat_disabled")
	if fake.Hits() != 0 {
		t.Fatalf("outbound calls with the switch off: %d", fake.Hits())
	}
	if _, err := os.Lstat(switchFilePath(e)); err == nil {
		t.Fatal("reads must not create the file")
	}
}

func TestChatSwitchRoundTripPersistsAcrossRestart(t *testing.T) {
	fake := newChatFake(t, func(int) (int, string) { return 200, finalReply("답") })
	e := newTestEnv(t)
	e.write(t) // no chat block at all: absent = the switch decides
	now := time.Date(2026, 11, 20, 1, 2, 3, 0, time.UTC)
	s, _ := e.newServer(t, func(s *Server) { s.OpenAI.BaseURL = fake.URL; s.Now = func() time.Time { return now } })

	on, oe := setSwitch(t, s, map[string]any{"enabled": true, "actor": "session:alice"})
	if oe != nil || on["enabled"] != true || on["config_locked"] != false || on["changed_at"] != "2026-11-20T01:02:03Z" || len(on) != 3 {
		t.Fatalf("on %v %v", on, oe)
	}
	fi, err := os.Stat(switchFilePath(e))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file %v %v", fi, err)
	}
	raw, _ := os.ReadFile(switchFilePath(e))
	if string(raw) != `{"enabled":true,"changed_at":"2026-11-20T01:02:03Z","changed_by":"session:alice"}` {
		t.Fatalf("file content %s", raw)
	}
	if _, oe := chatCall(t, s, "chat_turn", oneUser("hi")); oe != nil {
		t.Fatalf("turn with the switch on: %v", oe)
	}
	// a NEW server instance on the same state dir reads the file
	s2, err := New(e.load(t), Options{StateDir: filepath.Join(e.Dir, "state"), KeyOwnerOK: func(uint32) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	st, oe := chatCall(t, s2, "chat_status", map[string]any{})
	if oe != nil || st["enabled"] != true || st["changed_at"] != "2026-11-20T01:02:03Z" {
		t.Fatalf("after restart %v %v", st, oe)
	}
	off, oe := setSwitch(t, s2, map[string]any{"enabled": false, "actor": "session:bob"})
	if oe != nil || off["enabled"] != false {
		t.Fatalf("off %v %v", off, oe)
	}
	hits := fake.Hits()
	if _, oe := chatCall(t, s2, "chat_turn", oneUser("hi")); oe == nil || oe.Code != "chat_disabled" || fake.Hits() != hits {
		t.Fatalf("turn after off: %v hits %d->%d", oe, hits, fake.Hits())
	}
	// and a third instance sees off
	s3, _ := New(e.load(t), Options{StateDir: filepath.Join(e.Dir, "state"), KeyOwnerOK: func(uint32) bool { return true }})
	if st, _ := chatCall(t, s3, "chat_status", map[string]any{}); st["enabled"] != false {
		t.Fatalf("restart after off %v", st)
	}
	// setting the same state again does not rewrite changed_at
	before, _ := os.ReadFile(switchFilePath(e))
	if _, oe := setSwitch(t, s3, map[string]any{"enabled": false, "actor": "session:carol"}); oe != nil {
		t.Fatal(oe)
	}
	if after, _ := os.ReadFile(switchFilePath(e)); string(after) != string(before) {
		t.Fatalf("no-op rewrote the file: %s", after)
	}
}

func TestChatSwitchPersistFailureStaysOff(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	e := newTestEnv(t)
	e.write(t)
	s, logs := e.newServer(t, nil)
	dir := filepath.Join(e.Dir, "state")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	res, oe := setSwitch(t, s, map[string]any{"enabled": true, "actor": "session:alice"})
	wantCode(t, oe, "chat_switch_failed")
	if res != nil {
		t.Fatalf("a result came back with a failed write: %v", res)
	}
	st, _ := chatCall(t, s, "chat_status", map[string]any{})
	if st["enabled"] != false {
		t.Fatalf("status after failed write: %v", st)
	}
	if _, err := os.Lstat(switchFilePath(e)); err == nil {
		t.Fatal("file appeared")
	}
	if !strings.Contains(logs.String(), "챗봇 스위치 저장 실패") {
		t.Fatalf("persist error not logged: %q", logs.String())
	}
	// a failed OFF write leaves an existing ON in force and says so (no false "off" claim)
	os.Chmod(dir, 0o700)
	if _, oe := setSwitch(t, s, map[string]any{"enabled": true, "actor": "session:alice"}); oe != nil {
		t.Fatal(oe)
	}
	os.Chmod(dir, 0o500)
	if _, oe := setSwitch(t, s, map[string]any{"enabled": false, "actor": "session:alice"}); oe == nil || oe.Code != "chat_switch_failed" {
		t.Fatalf("off write failure: %v", oe)
	}
	if st, _ := chatCall(t, s, "chat_status", map[string]any{}); st["enabled"] != true {
		t.Fatalf("state must be unchanged (still on): %v", st)
	}
}

func TestChatSwitchConfigHardOff(t *testing.T) {
	fake := newChatFake(t, func(int) (int, string) { return 200, finalReply("x") })
	e := newTestEnv(t)
	e.Raw["chat"] = map[string]any{"enabled": false}
	e.write(t)
	s, _ := e.newServer(t, func(s *Server) { s.OpenAI.BaseURL = fake.URL })
	res, oe := setSwitch(t, s, map[string]any{"enabled": true, "actor": "session:alice"})
	wantCode(t, oe, "chat_hard_off")
	if res != nil {
		t.Fatal("result with hard off")
	}
	if _, err := os.Lstat(switchFilePath(e)); err == nil {
		t.Fatal("hard off must not write the file")
	}
	// even if the file says on (written by hand or before the config change), config wins
	if err := s.ChatSwitch.Set(true, "session:alice", time.Now()); err != nil {
		t.Fatal(err)
	}
	st, _ := chatCall(t, s, "chat_status", map[string]any{})
	if st["enabled"] != false || st["config_locked"] != true || st["changed_at"] == "" {
		t.Fatalf("status %v", st)
	}
	_, oe = chatCall(t, s, "chat_turn", oneUser("hi"))
	wantCode(t, oe, "chat_disabled")
	if fake.Hits() != 0 {
		t.Fatalf("outbound calls under hard off: %d", fake.Hits())
	}
	// turning off is still allowed and reports locked
	off, oe := setSwitch(t, s, map[string]any{"enabled": false, "actor": "session:alice"})
	if oe != nil || off["enabled"] != false || off["config_locked"] != true {
		t.Fatalf("off under hard off: %v %v", off, oe)
	}
}

func TestChatSwitchConfigTriState(t *testing.T) {
	for name, tc := range map[string]struct {
		chat   any
		bad    bool
		locked bool
	}{
		"no block":       {nil, false, false},
		"empty block":    {map[string]any{}, false, false},
		"true":           {map[string]any{"enabled": true}, false, false},
		"false":          {map[string]any{"enabled": false}, false, true},
		"null":           {map[string]any{"enabled": nil}, true, false},
		"string":         {map[string]any{"enabled": "false"}, true, false},
		"number":         {map[string]any{"enabled": 0}, true, false},
		"limits only":    {map[string]any{"per_hour": 5}, false, false},
		"false + limits": {map[string]any{"enabled": false, "per_hour": 5}, false, true},
	} {
		e := newTestEnv(t)
		if tc.chat != nil {
			e.Raw["chat"] = tc.chat
		}
		e.write(t)
		c, err := LoadConfigOpts(e.CfgPath, e.loadOpts())
		if (err != nil) != tc.bad {
			t.Errorf("%s: err %v", name, err)
			continue
		}
		if err == nil && c.Chat.HardOff() != tc.locked {
			t.Errorf("%s: HardOff = %v", name, c.Chat.HardOff())
		}
	}
}

func TestChatSwitchStrictArgs(t *testing.T) {
	e := newTestEnv(t)
	e.write(t)
	s, _ := e.newServer(t, nil)
	long := strings.Repeat("a", 65)
	for name, args := range map[string]string{
		"empty":           `{}`,
		"no actor":        `{"enabled":true}`,
		"no enabled":      `{"actor":"session:alice"}`,
		"null enabled":    `{"enabled":null,"actor":"session:alice"}`,
		"string enabled":  `{"enabled":"true","actor":"session:alice"}`,
		"number enabled":  `{"enabled":1,"actor":"session:alice"}`,
		"unknown key":     `{"enabled":true,"actor":"session:alice","x":1}`,
		"case key":        `{"Enabled":true,"actor":"session:alice"}`,
		"signature":       `{"enabled":true,"actor":"session:alice","signature":null}`,
		"duplicate key":   `{"enabled":true,"enabled":false,"actor":"session:alice"}`,
		"trailing":        `{"enabled":true,"actor":"session:alice"} {}`,
		"array":           `[]`,
		"null args":       `null`,
		"empty actor":     `{"enabled":true,"actor":""}`,
		"space actor":     `{"enabled":true,"actor":"a b"}`,
		"newline actor":   `{"enabled":true,"actor":"a\nb"}`,
		"slash actor":     `{"enabled":true,"actor":"a/b"}`,
		"quote actor":     `{"enabled":true,"actor":"a\"b"}`,
		"unicode actor":   `{"enabled":true,"actor":"앨리스"}`,
		"long actor":      `{"enabled":true,"actor":"` + long + `"}`,
		"actor not str":   `{"enabled":true,"actor":5}`,
		"actor with bidi": "{\"enabled\":true,\"actor\":\"a‮b\"}",
	} {
		if _, oe := chatCall(t, s, "set_chat_switch", args); oe == nil || oe.Code != "bad_request" {
			t.Errorf("%s: %v", name, oe)
		}
	}
	if _, err := os.Lstat(switchFilePath(e)); err == nil {
		t.Fatal("a refused request wrote the file")
	}
	// the longest allowed label works
	if _, oe := setSwitch(t, s, map[string]any{"enabled": true, "actor": strings.Repeat("a", 64)}); oe != nil {
		t.Fatal(oe)
	}
}

func TestChatSwitchRateLimit(t *testing.T) {
	e := newTestEnv(t)
	e.write(t)
	s, _ := e.newServer(t, nil)
	for i := 0; i < maxChatSwitchPerHour; i++ {
		if _, oe := setSwitch(t, s, map[string]any{"enabled": i%2 == 0, "actor": "session:alice"}); oe != nil {
			t.Fatalf("change %d: %v", i, oe)
		}
	}
	if maxChatSwitchPerHour != 20 {
		t.Fatal("the documented limit is 20 per hour")
	}
	_, oe := setSwitch(t, s, map[string]any{"enabled": true, "actor": "session:alice"})
	wantCode(t, oe, "rate_limited")
	// the refused call changed nothing
	st, _ := chatCall(t, s, "chat_status", map[string]any{})
	if st["enabled"] != false {
		t.Fatalf("state changed by a refused call: %v", st)
	}
}

func TestChatSwitchFileTrust(t *testing.T) {
	e := newTestEnv(t)
	e.write(t)
	s, _ := e.newServer(t, nil)
	path := switchFilePath(e)
	good := `{"enabled":true,"changed_at":"2026-11-20T01:02:03Z","changed_by":"session:alice"}`
	write := func(content string, mode os.FileMode) {
		os.Remove(path)
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		os.Chmod(path, mode)
	}
	write(good, 0o600)
	if st, _ := chatCall(t, s, "chat_status", map[string]any{}); st["enabled"] != true {
		t.Fatalf("good file not honoured: %v", st)
	}
	for name, tc := range map[string]struct {
		content string
		mode    os.FileMode
	}{
		"world writable": {good, 0o666},
		"group writable": {good, 0o660},
		"garbage":        {"enabled", 0o600},
		"empty":          {"", 0o600},
		"extra key":      {`{"enabled":true,"changed_at":"2026-11-20T01:02:03Z","changed_by":"a","x":1}`, 0o600},
		"missing key":    {`{"enabled":true,"changed_at":"2026-11-20T01:02:03Z"}`, 0o600},
		"bad time":       {`{"enabled":true,"changed_at":"yesterday","changed_by":"a"}`, 0o600},
		"bad actor":      {`{"enabled":true,"changed_at":"2026-11-20T01:02:03Z","changed_by":"a b"}`, 0o600},
		"string enabled": {`{"enabled":"true","changed_at":"2026-11-20T01:02:03Z","changed_by":"a"}`, 0o600},
		"trailing":       {good + "{}", 0o600},
		"too big":        {`{"enabled":true,"changed_at":"2026-11-20T01:02:03Z","changed_by":"a"}` + strings.Repeat(" ", 2000), 0o600},
	} {
		write(tc.content, tc.mode)
		if st, _ := chatCall(t, s, "chat_status", map[string]any{}); st["enabled"] != false || st["changed_at"] != "" {
			t.Errorf("%s: %v", name, st)
		}
	}
	// a symlink is not trusted
	os.Remove(path)
	target := filepath.Join(e.Dir, "elsewhere.json")
	os.WriteFile(target, []byte(good), 0o600)
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if st, _ := chatCall(t, s, "chat_status", map[string]any{}); st["enabled"] != false {
		t.Fatalf("symlink followed: %v", st)
	}
	// deleting the file is the rollback: off at once, no restart
	os.Remove(path)
	write(good, 0o600)
	os.Remove(path)
	if st, _ := chatCall(t, s, "chat_status", map[string]any{}); st["enabled"] != false {
		t.Fatalf("deleted file: %v", st)
	}
}

func TestChatSwitchOverTheSocketIsUnsignedBothWays(t *testing.T) {
	e := newTestEnv(t)
	e.write(t)
	e.newServer(t, nil)
	sock := e.Raw["socket"].(string)
	r, _ := call(t, sock, `{"v":1,"op":"set_chat_switch","args":{"enabled":true,"actor":"session:alice"}}`)
	if !r.OK || !strings.Contains(string(r.Result), `"enabled":true`) {
		t.Fatalf("%+v", r)
	}
	r, _ = call(t, sock, `{"v":1,"op":"set_chat_switch","args":{"enabled":false,"actor":"session:alice"}}`)
	if !r.OK || !strings.Contains(string(r.Result), `"enabled":false`) {
		t.Fatalf("%+v", r)
	}
	r, _ = call(t, sock, `{"v":1,"op":"set_chat_switch","args":{"enabled":true}}`)
	if r.OK || r.Code != "bad_request" {
		t.Fatalf("%+v", r)
	}
	if defaultOpTimeouts["set_chat_switch"] <= 0 {
		t.Fatal("no timeout registered")
	}
}
