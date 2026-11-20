-- Schema version 10: the masked tail of the agent's last output (docs/10 section 26), additive only.
--   agent_tail  the last 2048 bytes of the agent's output after masking (secret-shaped lines replaced),
--               NULL until an agent run finished. Never copied to the ledger, task_events or reports.
-- The column is added by migrateV10 (store.go) only when it is missing, so a rollback that only set
-- schema_version back to 9 rolls forward again without "duplicate column name". Existing rows keep NULL.
-- (SQLite has no ADD COLUMN IF NOT EXISTS; this file documents the statement the guard runs.)
ALTER TABLE tasks ADD COLUMN agent_tail TEXT;
