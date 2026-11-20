package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// The runtime master switch of the dashboard chatbot (docs/62, "갱신").
//
// State file `chat-switch.json` in the broker state dir (0600):
//
//	{"enabled":true,"changed_at":"2026-11-20T01:02:03Z","changed_by":"session:alice"}
//
// Absent, unreadable, unsafe or malformed = OFF. The file is read on every
// check (it is tiny), so deleting it, or an emergency edit, takes effect at
// once and the file is the single source of truth: a write that fails leaves
// the old state in force and the op fails (never reports "on" unwritten).
//
// Precedence: broker.json `chat.enabled:false` is a HARD OFF that this switch
// cannot override. Effective enabled = config not false AND file enabled.
const (
	chatSwitchFile    = "chat-switch.json"
	chatSwitchMaxSize = 1024
	// maxChatSwitchPerHour caps set_chat_switch, broker-wide (in memory).
	maxChatSwitchPerHour = 20
)

var chatActorRE = regexp.MustCompile(`^[A-Za-z0-9._@:-]{1,64}$`)

// ChatSwitchState is the content of the file.
type ChatSwitchState struct {
	Enabled   bool   `json:"enabled"`
	ChangedAt string `json:"changed_at"`
	ChangedBy string `json:"changed_by"`
}

// ChatSwitch reads and writes the state file.
type ChatSwitch struct {
	path string
	mu   sync.Mutex
	// OnPersistError, when set, is called (no arguments) when a write fails.
	OnPersistError func()
}

// NewChatSwitch binds the switch to <dir>/chat-switch.json.
func NewChatSwitch(dir string) *ChatSwitch {
	return &ChatSwitch{path: filepath.Join(dir, chatSwitchFile)}
}

// Load returns the stored state; ok is false (and the state OFF) when the
// file is absent or cannot be trusted.
func (c *ChatSwitch) Load() (ChatSwitchState, bool) {
	fi, err := os.Lstat(c.path)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o022 != 0 || fi.Size() > chatSwitchMaxSize {
		return ChatSwitchState{}, false
	}
	f, err := os.Open(c.path)
	if err != nil {
		return ChatSwitchState{}, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, chatSwitchMaxSize+1))
	if err != nil || len(b) > chatSwitchMaxSize {
		return ChatSwitchState{}, false
	}
	var raw map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(b))
	if dec.Decode(&raw) != nil || raw == nil {
		return ChatSwitchState{}, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return ChatSwitchState{}, false
	}
	var st ChatSwitchState
	d2 := json.NewDecoder(bytes.NewReader(b))
	d2.DisallowUnknownFields()
	if d2.Decode(&st) != nil || len(raw) != 3 {
		return ChatSwitchState{}, false
	}
	if _, err := time.Parse(time.RFC3339, st.ChangedAt); err != nil || !chatActorRE.MatchString(st.ChangedBy) {
		return ChatSwitchState{}, false
	}
	return st, true
}

// Enabled is the file's own value (false when absent or untrusted).
func (c *ChatSwitch) Enabled() bool {
	st, ok := c.Load()
	return ok && st.Enabled
}

// Set writes the new state atomically (temp file, fsync, rename, directory
// fsync). On any error the old file is untouched.
func (c *ChatSwitch) Set(enabled bool, actor string, at time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	err := c.write(ChatSwitchState{Enabled: enabled, ChangedAt: at.UTC().Format(time.RFC3339), ChangedBy: actor})
	if err != nil && c.OnPersistError != nil {
		c.OnPersistError()
	}
	return err
}

func (c *ChatSwitch) write(st ChatSwitchState) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(c.path), ".chat-switch-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(name)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, c.path); err != nil {
		return err
	}
	ok = true
	if d, err := os.Open(filepath.Dir(c.path)); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// chatEffective: enabled (config allows AND the file says on), locked (config
// hard off), and the file's changed_at ("" when there is none).
func (s *Server) chatEffective() (enabled, locked bool, changedAt string) {
	locked = s.Config.Chat.HardOff()
	var st ChatSwitchState
	var ok bool
	if s.ChatSwitch != nil {
		st, ok = s.ChatSwitch.Load()
	}
	if ok {
		changedAt = st.ChangedAt
	}
	return !locked && ok && st.Enabled, locked, changedAt
}

var setChatSwitchKeys = []string{"enabled", "actor"}

type setChatSwitchArgs struct {
	Enabled *bool  `json:"enabled"`
	Actor   string `json:"actor"`
}

// setChatSwitchHandler is the unsigned `set_chat_switch` op (both directions;
// the user's decision: one click in a logged-in session, no passkey).
// Strict args {"enabled":bool,"actor":"<label>"}. A config hard off refuses
// ON (chat_hard_off). A failed write is an error and the state is unchanged.
func (s *Server) setChatSwitchHandler(_ context.Context, raw json.RawMessage) (any, *OpError) {
	var a setChatSwitchArgs
	if !decodeStrict(raw, &a, setChatSwitchKeys) || a.Enabled == nil || !chatActorRE.MatchString(a.Actor) {
		return fail("bad_request")
	}
	if s.ChatSwitch == nil {
		return fail("internal_error")
	}
	if *a.Enabled && s.Config.Chat.HardOff() {
		return fail("chat_hard_off")
	}
	if s.State.ChatSwitch == nil || !s.State.ChatSwitch.Allow() {
		return fail("rate_limited")
	}
	cur, ok := s.ChatSwitch.Load()
	if !(ok && cur.Enabled == *a.Enabled) {
		if err := s.ChatSwitch.Set(*a.Enabled, a.Actor, s.now()); err != nil {
			return fail("chat_switch_failed")
		}
	}
	// report what is really stored (fail closed: on only if the file says on)
	en, locked, at := s.chatEffective()
	if en != *a.Enabled {
		return fail("chat_switch_failed")
	}
	return map[string]any{"enabled": en, "config_locked": locked, "changed_at": at}, nil
}
