-- Schema v11 (docs/71, docs/72): plans, their slices and their events. Additive:
-- nothing else is touched, so lowering schema_version back to 10 (a code rollback)
-- leaves these tables unused and harmless; every statement is IF NOT EXISTS so the
-- migration can run again over them.
CREATE TABLE IF NOT EXISTS plans (
	id               TEXT PRIMARY KEY,
	owner            TEXT NOT NULL,
	project          TEXT NOT NULL,
	branch           TEXT NOT NULL,
	class            TEXT NOT NULL,
	agent            TEXT NOT NULL,
	requirement      TEXT NOT NULL,
	state            TEXT NOT NULL,
	ai_mode          TEXT NOT NULL,
	round            INTEGER NOT NULL DEFAULT 0,
	doc              TEXT NOT NULL DEFAULT '',
	approved_hash    TEXT NOT NULL DEFAULT '',
	approved_by      TEXT NOT NULL DEFAULT '',
	paused_reason    TEXT NOT NULL DEFAULT '',
	paused_kind      TEXT NOT NULL DEFAULT '',
	merge_wait_since INTEGER NOT NULL DEFAULT 0,
	created_at       INTEGER NOT NULL,
	updated_at       INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS plans_owner_updated ON plans(owner, updated_at);

CREATE TABLE IF NOT EXISTS plan_slices (
	plan_id          TEXT NOT NULL REFERENCES plans(id) ON DELETE CASCADE,
	slice_id         TEXT NOT NULL,
	ord              INTEGER NOT NULL,
	title            TEXT NOT NULL,
	instruction      TEXT NOT NULL,
	instruction_hash TEXT NOT NULL DEFAULT '',
	depends_on       TEXT NOT NULL DEFAULT '[]',
	est_files        INTEGER NOT NULL DEFAULT 0,
	est_lines        INTEGER NOT NULL DEFAULT 0,
	large            INTEGER NOT NULL DEFAULT 0,
	user_edited      INTEGER NOT NULL DEFAULT 0,
	state            TEXT NOT NULL DEFAULT 'waiting',
	task_id          TEXT NOT NULL DEFAULT '',
	pr_iid           INTEGER NOT NULL DEFAULT 0,
	attempts         INTEGER NOT NULL DEFAULT 0,
	last_pr_check_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (plan_id, slice_id)
);

CREATE TABLE IF NOT EXISTS plan_events (
	plan_id TEXT NOT NULL REFERENCES plans(id) ON DELETE CASCADE,
	at      INTEGER NOT NULL,
	kind    TEXT NOT NULL,
	actor   TEXT NOT NULL,
	detail  TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS plan_events_plan ON plan_events(plan_id, at);
