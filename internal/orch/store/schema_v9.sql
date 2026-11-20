-- Schema version 9: the dashboard chatbot's conversations (docs/62), additive only.
--   chat_conversations: one row per conversation, owned by one principal ("user":
--     the actor string, e.g. session:alice). project_id is the project the
--     conversation is about, or NULL. Times are UnixNano UTC.
--   chat_messages: role is 'user' or 'assistant'. content is stored AFTER masking
--     (secret-shaped lines replaced). tools_json holds tool names, arguments, the
--     paths read and result sizes only, never a tool result's text.
-- IF NOT EXISTS: after a rollback that only set schema_version back to 8, rolling forward again
-- passes over the tables that are still there.
-- Deleting a conversation deletes its messages (foreign key, foreign_keys=1).
CREATE TABLE IF NOT EXISTS chat_conversations (
    id         TEXT PRIMARY KEY,
    "user"     TEXT NOT NULL,
    project_id TEXT,
    title      TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS chat_conversations_user ON chat_conversations("user", updated_at);
CREATE INDEX IF NOT EXISTS chat_conversations_updated ON chat_conversations(updated_at);

CREATE TABLE IF NOT EXISTS chat_messages (
    id              TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL REFERENCES chat_conversations(id) ON DELETE CASCADE,
    role            TEXT NOT NULL,
    content         TEXT NOT NULL,
    tools_json      TEXT NOT NULL DEFAULT '[]',
    tokens_in       INTEGER NOT NULL DEFAULT 0,
    tokens_out      INTEGER NOT NULL DEFAULT 0,
    cost_micro      INTEGER NOT NULL DEFAULT 0,
    created_at      INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS chat_messages_conv ON chat_messages(conversation_id, created_at);
