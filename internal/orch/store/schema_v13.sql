-- Schema v13 (docs/79): the fixed code of what auto merge decided for a task ("merged", "cap_reached", "review_warn",
-- ...). Additive and IF NOT EXISTS, so lowering schema_version back to 12 (a code rollback) leaves an unused table.
CREATE TABLE IF NOT EXISTS task_auto_merge (
	task_id INTEGER PRIMARY KEY,
	code    TEXT NOT NULL,
	at      INTEGER NOT NULL
);
