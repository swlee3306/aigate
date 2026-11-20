package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Dashboard chatbot storage (schema v9, docs/62). Every read and write names
// the owning user; a row of another user is ErrNotFound, indistinguishable from
// a missing one. The caller stores content already masked.

const (
	// MaxChatMessages is the cap of messages in one conversation.
	MaxChatMessages = 200
	// MaxChatConversations is the cap of conversations one user keeps.
	MaxChatConversations = 50
)

var (
	ErrChatMessageCap      = errors.New("store: conversation has too many messages")
	ErrChatConversationCap = errors.New("store: too many conversations")
)

// ChatConversation is one conversation row (MessageCount only from listings).
type ChatConversation struct {
	ID           string
	User         string
	ProjectID    string // "" = none
	Title        string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	MessageCount int
}

// ChatMessage is one stored message.
type ChatMessage struct {
	ID             string
	ConversationID string
	Role           string // "user" or "assistant"
	Content        string // masked
	ToolsJSON      string // names, args, paths, sizes only; "" is stored as []
	TokensIn       int64
	TokensOut      int64
	CostMicro      int64
	CreatedAt      time.Time
}

// CreateChatConversation inserts c (ID, User, Title and ProjectID set by the
// caller; times are the store's now) unless the user already has
// MaxChatConversations.
func (s *Store) CreateChatConversation(ctx context.Context, c ChatConversation) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM chat_conversations WHERE "user" = ?`, c.User).Scan(&n); err != nil {
		return err
	}
	if n >= MaxChatConversations {
		return ErrChatConversationCap
	}
	t := s.nowNanos()
	var pid any
	if c.ProjectID != "" {
		pid = c.ProjectID
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO chat_conversations(id, "user", project_id, title, created_at, updated_at) VALUES (?,?,?,?,?,?)`,
		c.ID, c.User, pid, c.Title, t, t); err != nil {
		return err
	}
	return tx.Commit()
}

func scanConversation(r scanner) (ChatConversation, error) {
	var c ChatConversation
	var pid sql.NullString
	var cr, up int64
	if err := r.Scan(&c.ID, &c.User, &pid, &c.Title, &cr, &up, &c.MessageCount); err != nil {
		return c, err
	}
	c.ProjectID, c.CreatedAt, c.UpdatedAt = pid.String, ts(cr), ts(up)
	return c, nil
}

const convCols = `c.id, c."user", c.project_id, c.title, c.created_at, c.updated_at, (SELECT COUNT(*) FROM chat_messages m WHERE m.conversation_id = c.id)`

// GetChatConversation returns the user's conversation or ErrNotFound.
func (s *Store) GetChatConversation(ctx context.Context, user, id string) (ChatConversation, error) {
	c, err := scanConversation(s.db.QueryRowContext(ctx, `SELECT `+convCols+` FROM chat_conversations c WHERE c.id = ? AND c."user" = ?`, id, user))
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// ListChatConversations lists the user's conversations, most recently updated first.
func (s *Store) ListChatConversations(ctx context.Context, user string, limit int) ([]ChatConversation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+convCols+` FROM chat_conversations c WHERE c."user" = ? ORDER BY c.updated_at DESC, c.id LIMIT ?`, user, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatConversation
	for rows.Next() {
		c, err := scanConversation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListChatMessages returns the messages of the user's conversation, oldest
// first, or ErrNotFound.
func (s *Store) ListChatMessages(ctx context.Context, user, id string) ([]ChatMessage, error) {
	if _, err := s.GetChatConversation(ctx, user, id); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, conversation_id, role, content, tools_json, tokens_in, tokens_out, cost_micro, created_at
		FROM chat_messages WHERE conversation_id = ? ORDER BY created_at, rowid`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatMessage
	for rows.Next() {
		var m ChatMessage
		var at int64
		if err := rows.Scan(&m.ID, &m.ConversationID, &m.Role, &m.Content, &m.ToolsJSON, &m.TokensIn, &m.TokensOut, &m.CostMicro, &at); err != nil {
			return nil, err
		}
		m.CreatedAt = ts(at)
		out = append(out, m)
	}
	return out, rows.Err()
}

// AppendChatMessages adds msgs to the user's conversation in one transaction
// (ErrNotFound for another user's or a missing one; ErrChatMessageCap when the
// result would exceed MaxChatMessages) and moves updated_at to now.
func (s *Store) AppendChatMessages(ctx context.Context, user, id string, msgs []ChatMessage) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var owned int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM chat_conversations WHERE id = ? AND "user" = ?`, id, user).Scan(&owned); err != nil {
		return err
	}
	if owned == 0 {
		return ErrNotFound
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, id).Scan(&n); err != nil {
		return err
	}
	if n+len(msgs) > MaxChatMessages {
		return ErrChatMessageCap
	}
	t := s.nowNanos()
	for i, m := range msgs {
		tools := m.ToolsJSON
		if tools == "" {
			tools = "[]"
		}
		// distinct, ordered timestamps inside one append
		if _, err := tx.ExecContext(ctx, `INSERT INTO chat_messages(id, conversation_id, role, content, tools_json, tokens_in, tokens_out, cost_micro, created_at)
			VALUES (?,?,?,?,?,?,?,?,?)`, m.ID, id, m.Role, m.Content, tools, m.TokensIn, m.TokensOut, m.CostMicro, t+int64(i)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE chat_conversations SET updated_at = ? WHERE id = ?`, t, id); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteChatConversation deletes the user's conversation and its messages, or
// returns ErrNotFound.
func (s *Store) DeleteChatConversation(ctx context.Context, user, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM chat_conversations WHERE id = ? AND "user" = ?`, id, user)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// PurgeChatBefore deletes every conversation (and its messages) whose last
// activity is older than cutoff and returns how many went.
func (s *Store) PurgeChatBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM chat_conversations WHERE updated_at < ?`, cutoff.UTC().UnixNano())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ChatNow is the store's clock reading (tests inject it with SetClock).
func (s *Store) ChatNow() time.Time { return ts(s.nowNanos()) }
