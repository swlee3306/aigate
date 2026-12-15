-- Schema v12 (docs/77): who a plan is shared with, and how far. Additive: nothing else is touched, so lowering
-- schema_version back to 11 (a code rollback) leaves this table unused and harmless; every statement is IF NOT
-- EXISTS so the migration can run again over it.
CREATE TABLE IF NOT EXISTS plan_shares (
	plan_id    TEXT NOT NULL REFERENCES plans(id) ON DELETE CASCADE,
	principal  TEXT NOT NULL,
	role       TEXT NOT NULL,
	granted_by TEXT NOT NULL,
	at         INTEGER NOT NULL,
	PRIMARY KEY (plan_id, principal)
);
CREATE INDEX IF NOT EXISTS plan_shares_principal ON plan_shares(principal);
