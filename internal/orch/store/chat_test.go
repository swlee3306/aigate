package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func chatStore(t *testing.T) (*Store, *time.Time) {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "o.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	return s, &now
}

func TestChatMigrationIsAdditive(t *testing.T) {
	s, _ := chatStore(t)
	var n int
	for _, tbl := range []string{"chat_conversations", "chat_messages", "tasks", "sessions"} {
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&n); err != nil {
			t.Fatalf("%s: %v", tbl, err)
		}
	}
	var v int
	s.db.QueryRow(`SELECT version FROM schema_version`).Scan(&v)
	if v != len(migrations) || v != 12 {
		t.Fatalf("version %d", v)
	}
}

func TestChatOwnershipAndCaps(t *testing.T) {
	ctx := context.Background()
	s, _ := chatStore(t)
	if err := s.CreateChatConversation(ctx, ChatConversation{ID: "c0000000000000001", User: "session:alice", ProjectID: "proj", Title: "t"}); err != nil {
		t.Fatal(err)
	}
	msgs := []ChatMessage{{ID: "m1", Role: "user", Content: "q"}, {ID: "m2", Role: "assistant", Content: "a", ToolsJSON: `[{"name":"list_projects"}]`, TokensIn: 5, TokensOut: 6, CostMicro: 7}}
	if err := s.AppendChatMessages(ctx, "session:alice", "c0000000000000001", msgs); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetChatConversation(ctx, "session:bob", "c0000000000000001"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get: %v", err)
	}
	if _, err := s.ListChatMessages(ctx, "session:bob", "c0000000000000001"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("list msgs: %v", err)
	}
	if err := s.AppendChatMessages(ctx, "session:bob", "c0000000000000001", []ChatMessage{{ID: "m9", Role: "user", Content: "x"}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("append: %v", err)
	}
	if err := s.DeleteChatConversation(ctx, "session:bob", "c0000000000000001"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete: %v", err)
	}
	if l, _ := s.ListChatConversations(ctx, "session:bob", 10); len(l) != 0 {
		t.Fatal("bob sees alice")
	}
	l, _ := s.ListChatConversations(ctx, "session:alice", 10)
	if len(l) != 1 || l[0].MessageCount != 2 || l[0].ProjectID != "proj" {
		t.Fatalf("list %+v", l)
	}
	got, err := s.ListChatMessages(ctx, "session:alice", "c0000000000000001")
	if err != nil || len(got) != 2 || got[0].ID != "m1" || got[1].ToolsJSON != `[{"name":"list_projects"}]` || got[0].ToolsJSON != "[]" || got[1].CostMicro != 7 {
		t.Fatalf("msgs %+v %v", got, err)
	}

	many := make([]ChatMessage, MaxChatMessages-1)
	for i := range many {
		many[i] = ChatMessage{ID: fmt.Sprintf("x%d", i), Role: "user", Content: "x"}
	}
	if err := s.AppendChatMessages(ctx, "session:alice", "c0000000000000001", many); !errors.Is(err, ErrChatMessageCap) {
		t.Fatalf("cap: %v", err)
	}
	if got, _ := s.ListChatMessages(ctx, "session:alice", "c0000000000000001"); len(got) != 2 {
		t.Fatal("partial append")
	}
	if err := s.AppendChatMessages(ctx, "session:alice", "c0000000000000001", many[:MaxChatMessages-2]); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendChatMessages(ctx, "session:alice", "c0000000000000001", []ChatMessage{{ID: "last", Role: "user", Content: "x"}}); !errors.Is(err, ErrChatMessageCap) {
		t.Fatalf("200th+1: %v", err)
	}

	for i := 1; i < MaxChatConversations; i++ {
		if err := s.CreateChatConversation(ctx, ChatConversation{ID: fmt.Sprintf("c%016x", 100+i), User: "session:alice", Title: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateChatConversation(ctx, ChatConversation{ID: "c00000000000009999", User: "session:alice", Title: "t"}); !errors.Is(err, ErrChatConversationCap) {
		t.Fatalf("conversation cap: %v", err)
	}
	if err := s.CreateChatConversation(ctx, ChatConversation{ID: "c00000000000009998", User: "session:bob", Title: "t"}); err != nil {
		t.Fatalf("bob has his own cap: %v", err)
	}
	if err := s.DeleteChatConversation(ctx, "session:alice", "c0000000000000001"); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM chat_messages`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d orphan messages", n)
	}
}

func TestChatPurgeAfterThirtyDays(t *testing.T) {
	ctx := context.Background()
	s, now := chatStore(t)
	mk := func(id string) {
		if err := s.CreateChatConversation(ctx, ChatConversation{ID: id, User: "session:alice", Title: "t"}); err != nil {
			t.Fatal(err)
		}
		if err := s.AppendChatMessages(ctx, "session:alice", id, []ChatMessage{{ID: "m-" + id, Role: "user", Content: "x"}}); err != nil {
			t.Fatal(err)
		}
	}
	mk("c0000000000000old")
	*now = now.Add(20 * 24 * time.Hour)
	mk("c0000000000000mid")
	*now = now.Add(11 * 24 * time.Hour) // old is 31 days, mid is 11
	n, err := s.PurgeChatBefore(ctx, s.ChatNow().Add(-30*24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("purged %d %v", n, err)
	}
	l, _ := s.ListChatConversations(ctx, "session:alice", 10)
	if len(l) != 1 || l[0].ID != "c0000000000000mid" {
		t.Fatalf("left %+v", l)
	}
	var m int
	s.db.QueryRow(`SELECT COUNT(*) FROM chat_messages`).Scan(&m)
	if m != 1 {
		t.Fatalf("messages left %d", m)
	}
}

func TestChatMigrationRollsForwardAgainAfterAVersionOnlyRollback(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "o.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateChatConversation(ctx, ChatConversation{ID: "c0000000000000001", User: "u", Title: "kept"}); err != nil {
		t.Fatal(err)
	}
	// the documented rollback: only the version goes back to 8; the tables stay
	if _, err := s.db.Exec(`UPDATE schema_version SET version = 8`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatalf("rolling forward again failed: %v", err)
	}
	defer s.Close()
	if c, err := s.GetChatConversation(ctx, "u", "c0000000000000001"); err != nil || c.Title != "kept" {
		t.Fatalf("data lost: %+v %v", c, err)
	}
	var v int
	s.db.QueryRow(`SELECT version FROM schema_version`).Scan(&v)
	if v != 12 { // rolling forward from 8 now passes v9, v10, v11 and v12
		t.Fatalf("version %d", v)
	}
}
