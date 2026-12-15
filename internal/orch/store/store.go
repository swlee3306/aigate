// Package store keeps orchestrator state in one SQLite file (WAL). Every state
// change is a compare-and-set on the current state and is recorded in
// task_events in the same transaction.
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaV1 string

//go:embed schema_v2.sql
var schemaV2 string

//go:embed schema_v3.sql
var schemaV3 string

//go:embed schema_v4.sql
var schemaV4 string

//go:embed schema_v5.sql
var schemaV5 string

//go:embed schema_v6.sql
var schemaV6 string

//go:embed schema_v7.sql
var schemaV7 string

//go:embed schema_v8.sql
var schemaV8 string

//go:embed schema_v9.sql
var schemaV9 string

//go:embed schema_v10.sql
var schemaV10 string

//go:embed schema_v11.sql
var schemaV11 string

//go:embed schema_v12.sql
var schemaV12 string

//go:embed schema_v13.sql
var schemaV13 string

// MaxAgentTail caps the stored agent_tail (bytes, cut on a rune boundary).
const MaxAgentTail = 2048

// MaxErrorText caps Task.ErrorText so a noisy failure cannot bloat the DB.
const MaxErrorText = 4096

var (
	ErrNotFound      = errors.New("store: not found")
	ErrStateMismatch = errors.New("store: task is not in the expected state")
	ErrNotApprovable = errors.New("store: this approval kind is record-only")
	ErrNotPending    = errors.New("store: approval is not pending")
)

// Task is one unit of work submitted to the orchestrator.
type Task struct {
	ID         int64
	Repo       string
	Base       string
	Prompt     string
	Class      string
	Agent      string
	State      State
	Attempts   int   // failed attempts of the current step
	RetryState State // step to resume when State == StateError
	CreatedAt  time.Time
	UpdatedAt  time.Time
	ErrorText  string
	HeadSHA    string // the agent's head commit, set by the collecting step
	Verdict    string // gate category of the last verification
	ReportPath string // saved report JSON of the last verification
	// PolicyHash is the hash of the policy.yml the task started under.
	PolicyHash string
	// InfraFailed is true for a failed task whose step kept failing on an
	// infrastructure error (not a verdict); RetryState then names that step.
	InfraFailed bool
	// Retries counts operator retries (orch retry).
	Retries int
	// LastActor is the actor of the task's latest event (read-only; empty
	// when that event predates schema v7).
	LastActor string
	// Merge request of a published task (schema v8; see mr.go). All empty
	// until the post-publish step has run.
	Branch  string // "orch/<id>"
	MRIID   int64  // 0 unless MRState is "created"
	MRURL   string // http(s) address, only when created
	MRState string // "", MRCreated, MRFailed or MRSkipped
	MRCode  string // fixed failure code when MRState is MRFailed
}

// Approval is a pending-approvals entry (design section 6).
type Approval struct {
	ID        int64
	TaskID    int64
	Kind      string
	Hash      string
	Base      string
	Head      string
	Reason    string
	CreatedAt time.Time
	Status    string
}

// Event is one recorded transition.
type Event struct {
	ID     int64
	TaskID int64
	From   State
	To     State
	Note   string
	At     time.Time
	// Actor is who made the change ("kind:id" or "system"; see actor.go).
	// Empty for events recorded before schema v7.
	Actor string
}

// TransitionOpts carries the optional extras of a transition.
type TransitionOpts struct {
	ErrorText  string // recorded when moving to StateError or StateFailed
	RetryState State  // step to resume, recorded when moving to StateError (or failed with InfraFailed)
	// InfraFailed marks a move to StateFailed caused by a step failing after the
	// attempt limit; RetryState (the failed step) is then kept for `orch retry`.
	InfraFailed bool
}

// Store is safe for concurrent use.
type Store struct {
	db   *sql.DB
	path string
	id   os.FileInfo // identity of the database file at Open
	// clock overrides time.Now in tests (expiry of sessions, challenges, keys); nil means real time.
	clock func() time.Time
}

// ErrDBGone is returned when the database file was deleted or replaced while
// the store is open. Working on the unlinked file would keep running tasks
// whose state no restarted orchd could ever see.
var ErrDBGone = errors.New("store: the database file was deleted or replaced while open")

// alive reports ErrDBGone when path no longer names the file opened.
func (s *Store) alive() error {
	fi, err := os.Stat(s.path)
	if err != nil || (s.id != nil && !os.SameFile(fi, s.id)) {
		return fmt.Errorf("%w: %s", ErrDBGone, s.path)
	}
	return nil
}

// migrations[i] upgrades schema version i to i+1.
var migrations = []func(tx *sql.Tx) error{
	func(tx *sql.Tx) error { _, err := tx.Exec(schemaV1); return err },
	func(tx *sql.Tx) error { _, err := tx.Exec(schemaV2); return err },
	func(tx *sql.Tx) error { _, err := tx.Exec(schemaV3); return err },
	func(tx *sql.Tx) error { _, err := tx.Exec(schemaV4); return err },
	func(tx *sql.Tx) error { _, err := tx.Exec(schemaV5); return err },
	func(tx *sql.Tx) error { _, err := tx.Exec(schemaV6); return err },
	func(tx *sql.Tx) error { _, err := tx.Exec(schemaV7); return err },
	func(tx *sql.Tx) error { _, err := tx.Exec(schemaV8); return err },
	func(tx *sql.Tx) error { _, err := tx.Exec(schemaV9); return err }, // docs/62: chat tables
	migrateV10, // docs/10 section 26: tasks.agent_tail
	func(tx *sql.Tx) error { _, err := tx.Exec(schemaV11); return err }, // docs/71: plans (every statement is IF NOT EXISTS)
	func(tx *sql.Tx) error { _, err := tx.Exec(schemaV12); return err }, // docs/77: plan shares (every statement is IF NOT EXISTS)
	func(tx *sql.Tx) error { _, err := tx.Exec(schemaV13); return err }, // docs/79: auto merge result per task (IF NOT EXISTS)
}

// migrateV10 adds tasks.agent_tail unless it is already there (a rollback that only lowered
// schema_version leaves the column in place). schemaV10 is the documented statement.
func migrateV10(tx *sql.Tx) error {
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('tasks') WHERE name='agent_tail'`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err := tx.Exec(schemaV10)
	return err
}

// Open creates or opens the database at path with mode 0600.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// Create the file ourselves so SQLite never makes it with a looser umask;
	// SQLite gives -wal/-shm the mode of the main file.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}
	dsn := "file:" + path + "?_txlock=immediate" +
		"&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)" +
		"&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, path: path}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); err == nil {
			_ = os.Chmod(path+suffix, 0o600)
		}
	}
	if s.id, err = os.Stat(path); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Path is the database file.
func (s *Store) Path() string { return s.path }

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return err
	}
	var cur int
	err = tx.QueryRow(`SELECT version FROM schema_version`).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := tx.Exec(`INSERT INTO schema_version(version) VALUES (0)`); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if cur > len(migrations) {
		return fmt.Errorf("store: database schema version %d is newer than this build (%d)", cur, len(migrations))
	}
	for v := cur; v < len(migrations); v++ {
		if err := migrations[v](tx); err != nil {
			return fmt.Errorf("store: migration %d: %w", v+1, err)
		}
		if _, err := tx.Exec(`UPDATE schema_version SET version = ?`, v+1); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func now() int64 { return time.Now().UTC().UnixNano() }

func ts(n int64) time.Time { return time.Unix(0, n).UTC() }

func capText(s string) string {
	if len(s) <= MaxErrorText {
		return s
	}
	s = s[:MaxErrorText]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "…[cut]"
}

// taskCols ends with the actor of the task's latest event (Task.LastActor),
// read with the task_events_task index; every query using it selects FROM tasks.
const taskCols = `id, repo, base, prompt, class, agent, state, attempts, retry_state, error_text, created_at, updated_at, head_sha, verdict, report_path, policy_hash, infra_failed, retries,
	(SELECT e.actor FROM task_events e WHERE e.task_id = tasks.id ORDER BY e.id DESC LIMIT 1),
	branch, mr_iid, mr_url, mr_state, mr_code`

// insertEvent records one task event with its actor (schema v7).
const insertEvent = `INSERT INTO task_events(task_id, from_state, to_state, note, at, actor) VALUES (?,?,?,?,?,?)`

type scanner interface{ Scan(...any) error }

func scanTask(r scanner) (Task, error) {
	var t Task
	var c, u int64
	var infra int
	var actor, branch, mrURL, mrState, mrCode sql.NullString
	var mrIID sql.NullInt64
	err := r.Scan(&t.ID, &t.Repo, &t.Base, &t.Prompt, &t.Class, &t.Agent, &t.State,
		&t.Attempts, &t.RetryState, &t.ErrorText, &c, &u, &t.HeadSHA, &t.Verdict, &t.ReportPath, &t.PolicyHash, &infra, &t.Retries, &actor,
		&branch, &mrIID, &mrURL, &mrState, &mrCode)
	t.InfraFailed = infra != 0
	t.LastActor = actor.String
	t.Branch, t.MRIID, t.MRURL, t.MRState, t.MRCode = branch.String, mrIID.Int64, mrURL.String, mrState.String, mrCode.String
	t.CreatedAt, t.UpdatedAt = ts(c), ts(u)
	return t, err
}

// ErrQueueFull is CreateTaskLimited's per-actor refusal: the submitting actor
// already has perActor tasks in StateQueued.
var ErrQueueFull = errors.New("store: actor queue is full")

// ErrQueueFullTotal is CreateTaskLimited's server-wide refusal: the queue
// already holds total tasks in StateQueued, whoever made them.
var ErrQueueFullTotal = errors.New("store: server queue is full")

// CreateTask inserts t in StateQueued (State and timestamps are ignored).
func (s *Store) CreateTask(ctx context.Context, t Task) (int64, error) {
	return s.CreateTaskLimited(ctx, t, 0, 0)
}

// queuedByActorSQL counts the queued tasks whose earliest 'created' event
// carries the given actor. The subquery walks the task_events (task_id, id)
// index, one row per queued task.
const queuedByActorSQL = `SELECT COUNT(*) FROM tasks t WHERE t.state = ? AND
	(SELECT e.actor FROM task_events e WHERE e.task_id = t.id AND e.note = 'created' ORDER BY e.id LIMIT 1) = ?`

// CreateTaskLimited is CreateTask with two queue limits, both checked in the
// one transaction that inserts (every transaction takes the write lock at
// BEGIN, _txlock=immediate, so concurrent callers can never overshoot):
//
//  1. ErrQueueFull when the actor of ctx (ActorFrom) already has perActor or
//     more queued tasks, counted by the actor of each task's earliest
//     'created' event;
//  2. ErrQueueFullTotal when perActor or not, total or more tasks are queued.
//
// perActor <= 0 / total <= 0 skip that check. The actors "system" and
// "invalid", and tasks whose creating event has no actor (made before schema
// v7), are never counted toward an actor's limit, only toward the total.
func (s *Store) CreateTaskLimited(ctx context.Context, t Task, perActor, total int) (int64, error) {
	if t.Repo == "" {
		return 0, errors.New("store: task needs a repo")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := createTaskTx(ctx, tx, t, perActor, total)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// createTaskTx is the body of CreateTaskLimited inside the caller's transaction (the plan chain inserts a task and
// updates its slice in one).
func createTaskTx(ctx context.Context, tx *sql.Tx, t Task, perActor, total int) (int64, error) {
	actor := ActorFrom(ctx)
	if perActor > 0 && actor != ActorSystem && actor != ActorInvalid {
		var q int
		if err := tx.QueryRowContext(ctx, queuedByActorSQL, StateQueued, actor).Scan(&q); err != nil {
			return 0, err
		}
		if q >= perActor {
			return 0, ErrQueueFull
		}
	}
	if total > 0 {
		var q int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE state = ?`, StateQueued).Scan(&q); err != nil {
			return 0, err
		}
		if q >= total {
			return 0, ErrQueueFullTotal
		}
	}
	n := now()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO tasks(repo, base, prompt, class, agent, state, created_at, updated_at)
		 VALUES (?,?,?,?,?,?,?,?)`,
		t.Repo, t.Base, t.Prompt, t.Class, t.Agent, StateQueued, n, n)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	if _, err := tx.ExecContext(ctx,
		insertEvent, id, "", StateQueued, "created", n, actor); err != nil {
		return 0, err
	}
	return id, nil
}

// CountQueued is the number of tasks in StateQueued. Test/ops-only:
// production submits count inside CreateTaskLimited's transaction.
func (s *Store) CountQueued(ctx context.Context) (int, error) {
	var q int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE state = ?`, StateQueued).Scan(&q)
	return q, err
}

// CountActiveByRepo is the number of tasks of repo (the exact path string the
// task was submitted with, or a path below it) that are not in a final state: queued, running,
// waiting for an approval, publishing, or in the resumable error state. A
// project with such a task is busy (W3f deletion refuses it).
func (s *Store) CountActiveByRepo(ctx context.Context, repo string) (int, error) {
	var n int
	esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(repo)
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM tasks WHERE (repo = ? OR repo LIKE ? ESCAPE '\') AND state NOT IN (?, ?, ?)`,
		repo, esc+"/%", StateDone, StateFailed, StateCancelled).Scan(&n)
	return n, err
}

// GetTask returns one task or ErrNotFound.
func (s *Store) GetTask(ctx context.Context, id int64) (Task, error) {
	t, err := scanTask(s.db.QueryRowContext(ctx, `SELECT `+taskCols+` FROM tasks WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, ErrNotFound
	}
	return t, err
}

// ListTasks returns up to limit tasks, newest first (limit <= 0 means 100).
func (s *Store) ListTasks(ctx context.Context, limit int) ([]Task, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+taskCols+` FROM tasks ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SetPolicyHash records the hash of the policy the task runs under. It is
// idempotent and overwrites (a retried first step records the current hash).
func (s *Store) SetPolicyHash(ctx context.Context, id int64, hash string) error {
	return s.setCols(ctx, id, `policy_hash=?`, hash)
}

// SetHeadSHA records the agent's head commit. It is idempotent.
func (s *Store) SetHeadSHA(ctx context.Context, id int64, sha string) error {
	return s.setCols(ctx, id, `head_sha=?`, sha)
}

// SetVerdict records the gate category and the saved report path of the last
// verification. It is idempotent.
func (s *Store) SetVerdict(ctx context.Context, id int64, verdict, reportPath string) error {
	return s.setCols(ctx, id, `verdict=?, report_path=?`, verdict, reportPath)
}

// capAgentTail cuts t to at most MaxAgentTail bytes, keeping the END, on a rune boundary.
func capAgentTail(t string) string {
	if len(t) <= MaxAgentTail {
		return t
	}
	t = t[len(t)-MaxAgentTail:]
	for len(t) > 0 && !utf8.RuneStart(t[0]) {
		t = t[1:]
	}
	return t
}

// SetAgentTail records (replaces) the masked tail of the agent's last output. The caller masks it;
// the store only enforces the size cap. An empty tail clears it. It is not written to task_events.
func (s *Store) SetAgentTail(ctx context.Context, id int64, tail string) error {
	return s.setCols(ctx, id, `agent_tail=?`, capAgentTail(tail))
}

// AgentTail returns the stored tail ("" when none). It is read only by the task detail view; no
// task query (list, ledger, chat tools) selects it.
func (s *Store) AgentTail(ctx context.Context, id int64) (string, error) {
	var t sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT agent_tail FROM tasks WHERE id=?`, id).Scan(&t)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return t.String, err
}

func (s *Store) setCols(ctx context.Context, id int64, set string, args ...any) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET `+set+` WHERE id=?`, append(args, id)...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Transition moves a task from `from` to `to` only if it is currently in
// `from`, and records the event in the same transaction. The rules about which
// pairs are legal belong to the caller (machine.Allowed).
func (s *Store) Transition(ctx context.Context, id int64, from, to State, note string) error {
	return s.TransitionWith(ctx, id, from, to, note, TransitionOpts{})
}

// TransitionWith is Transition with extras. Moving to StateError counts one
// failed attempt; leaving StateError keeps the count; any other move resets it.
// Every transition releases the worker claim.
func (s *Store) TransitionWith(ctx context.Context, id int64, from, to State, note string, o TransitionOpts) error {
	if err := s.alive(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := transitionTx(ctx, tx, id, from, to, note, o); err != nil {
		return err
	}
	return tx.Commit()
}

// transitionTx is the compare-and-set plus the event row, inside tx.
func transitionTx(ctx context.Context, tx *sql.Tx, id int64, from, to State, note string, o TransitionOpts) error {
	n := now()
	var q string
	var args []any
	switch {
	case to == StateError:
		q = `UPDATE tasks SET state=?, attempts=attempts+1, retry_state=?, error_text=?, running=0, updated_at=?
		     WHERE id=? AND state=?`
		args = []any{to, o.RetryState, capText(o.ErrorText), n, id, from}
	case to == StateFailed && o.InfraFailed:
		q = `UPDATE tasks SET state=?, attempts=0, retry_state=?, infra_failed=1, running=0, updated_at=?, error_text=?
		     WHERE id=? AND state=?`
		args = []any{to, o.RetryState, n, capText(o.ErrorText), id, from}
	case from == StateError:
		q = `UPDATE tasks SET state=?, retry_state='', running=0, updated_at=?, error_text=CASE WHEN ?<>'' THEN ? ELSE error_text END
		     WHERE id=? AND state=?`
		args = []any{to, n, o.ErrorText, capText(o.ErrorText), id, from}
	default:
		q = `UPDATE tasks SET state=?, attempts=0, retry_state='', running=0, updated_at=?, error_text=?
		     WHERE id=? AND state=?`
		args = []any{to, n, capText(o.ErrorText), id, from}
	}
	res, err := tx.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if c, _ := res.RowsAffected(); c == 0 {
		var cur State
		err := tx.QueryRowContext(ctx, `SELECT state FROM tasks WHERE id=?`, id).Scan(&cur)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("%w: task %d is %s, expected %s", ErrStateMismatch, id, cur, from)
	}
	if _, err := tx.ExecContext(ctx,
		insertEvent, id, from, to, note, n, ActorFrom(ctx)); err != nil {
		return err
	}
	return nil
}

// RetryFailed moves an infrastructure-failed task from `failed` back to `to`
// (the step recorded in retry_state), resets attempts and the error text, counts
// the retry and writes the event, all in one compare-and-set transaction. It
// returns ErrStateMismatch when the task is not (or no longer) in that failed
// state with a free retry, so of two concurrent callers exactly one succeeds.
// The edge failed -> to is NOT in machine.Allowed; only machine.Retry calls this.
func (s *Store) RetryFailed(ctx context.Context, id int64, to State, maxRetries int, note string) error {
	if err := s.alive(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	n := now()
	res, err := tx.ExecContext(ctx,
		`UPDATE tasks SET state=?, attempts=0, retry_state='', infra_failed=0, error_text='', retries=retries+1, running=0, updated_at=?,
		 agent_tail=CASE WHEN ? IN ('preparing','agent_running') THEN NULL ELSE agent_tail END
		 WHERE id=? AND state=? AND infra_failed=1 AND retry_state=? AND retries<?`,
		to, n, to, id, StateFailed, to, maxRetries)
	if err != nil {
		return err
	}
	if c, _ := res.RowsAffected(); c == 0 {
		var cur State
		err := tx.QueryRowContext(ctx, `SELECT state FROM tasks WHERE id=?`, id).Scan(&cur)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("%w: task %d is %s, not an infrastructure-failed task with a free retry", ErrStateMismatch, id, cur)
	}
	if _, err := tx.ExecContext(ctx,
		insertEvent, id, StateFailed, to, note, n, ActorFrom(ctx)); err != nil {
		return err
	}
	return tx.Commit()
}

// Events lists a task's transitions oldest first.
func (s *Store) Events(ctx context.Context, taskID int64) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, task_id, from_state, to_state, note, at, actor FROM task_events WHERE task_id=? ORDER BY id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var at int64
		var actor sql.NullString
		if err := rows.Scan(&e.ID, &e.TaskID, &e.From, &e.To, &e.Note, &at, &actor); err != nil {
			return nil, err
		}
		e.At, e.Actor = ts(at), actor.String
		out = append(out, e)
	}
	return out, rows.Err()
}

// ApprovalEverRequested reports whether any of the tasks ever went to
// needs_approval (docs/69: a change that needed a human decision once is never
// merged automatically, whatever came after). ids is at most a few entries (one
// auto-revise chain); an empty list is false.
func (s *Store) ApprovalEverRequested(ctx context.Context, ids []int64) (bool, error) {
	if len(ids) == 0 {
		return false, nil
	}
	if len(ids) > 16 {
		return false, errors.New("store: too many tasks")
	}
	q := `SELECT COUNT(*) FROM task_events WHERE to_state = ? AND task_id IN (?` + strings.Repeat(",?", len(ids)-1) + `)`
	args := []any{string(StateNeedsApproval)}
	for _, id := range ids {
		args = append(args, id)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// NextRunnable picks the oldest runnable task nobody holds and claims it
// atomically, so concurrent workers never get the same task. The claim is
// released by any transition, or by ReleaseClaims after a crash.
func (s *Store) NextRunnable(ctx context.Context) (Task, bool, error) {
	if err := s.alive(); err != nil {
		return Task{}, false, err
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(runnable)), ",")
	args := make([]any, len(runnable))
	for i, st := range runnable {
		args[i] = st
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, false, err
	}
	defer tx.Rollback()
	t, err := scanTask(tx.QueryRowContext(ctx,
		`SELECT `+taskCols+` FROM tasks WHERE running=0 AND state IN (`+ph+`) ORDER BY id LIMIT 1`, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, false, nil
	}
	if err != nil {
		return Task{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET running=1 WHERE id=?`, t.ID); err != nil {
		return Task{}, false, err
	}
	return t, true, tx.Commit()
}

// ReleaseClaims is for process start: every task still claimed was in flight
// when the previous process died. It clears the claims, counts that as one
// failed attempt of the step, records an event (from == to), and returns the
// affected tasks as they are after the update.
func (s *Store) ReleaseClaims(ctx context.Context) ([]Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id, state FROM tasks WHERE running=1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	type idState struct {
		id int64
		st State
	}
	var hit []idState
	for rows.Next() {
		var x idState
		if err := rows.Scan(&x.id, &x.st); err != nil {
			rows.Close()
			return nil, err
		}
		hit = append(hit, x)
	}
	rows.Close()
	n := now()
	var out []Task
	for _, x := range hit {
		if _, err := tx.ExecContext(ctx,
			`UPDATE tasks SET running=0, attempts=attempts+1, updated_at=? WHERE id=?`, n, x.id); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			insertEvent, x.id, x.st, x.st, "recovered: step was in flight when the process stopped", n, ActorSystem); err != nil {
			return nil, err
		}
		t, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskCols+` FROM tasks WHERE id=?`, x.id))
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, tx.Commit()
}

// ErrApprovalResolved is returned by AddApproval when the same (task, kind,
// hash) entry was already approved or rejected: parking the task again would
// be a dead end because nobody can answer a resolved entry.
var ErrApprovalResolved = errors.New("store: approval already resolved")

// AddApproval records a pending approval.
//   - Same (task_id, kind, hash): idempotent; the existing entry's id is
//     returned and, while it is pending, only its reason is refreshed. An
//     approved or rejected entry is left alone; a superseded one (the task
//     came back to this hash) becomes pending again.
//   - A new hash: the task's pending entries that this one replaces are marked
//     superseded (same kind with another hash, or any kind for another head).
//     A superseded entry can never be approved.
//
// Status and CreatedAt of the argument are ignored.
func (s *Store) AddApproval(ctx context.Context, a Approval) (int64, error) {
	switch a.Kind {
	case KindProtectedModified, KindPublishOutsideAllowlist, KindDestructiveBlocked:
	default:
		return 0, fmt.Errorf("store: unknown approval kind %q", a.Kind)
	}
	if a.Hash == "" {
		return 0, errors.New("store: approval needs a hash")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var id int64
	var cur string
	err = tx.QueryRowContext(ctx,
		`SELECT id, status FROM approvals_pending WHERE task_id=? AND kind=? AND hash=?`,
		a.TaskID, a.Kind, a.Hash).Scan(&id, &cur)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res, err := tx.ExecContext(ctx,
			`INSERT INTO approvals_pending(task_id, kind, hash, base, head, reason, created_at, status)
			 VALUES (?,?,?,?,?,?,?,?)`,
			a.TaskID, a.Kind, a.Hash, a.Base, a.Head, a.Reason, now(), ApprovalPending)
		if err != nil {
			return 0, err
		}
		id, _ = res.LastInsertId()
	case err != nil:
		return 0, err
	case cur == ApprovalPending:
		if _, err := tx.ExecContext(ctx, `UPDATE approvals_pending SET reason=? WHERE id=?`, a.Reason, id); err != nil {
			return 0, err
		}
	case cur == ApprovalSuperseded:
		if _, err := tx.ExecContext(ctx,
			`UPDATE approvals_pending SET status=?, reason=?, base=?, head=? WHERE id=?`,
			ApprovalPending, a.Reason, a.Base, a.Head, id); err != nil {
			return 0, err
		}
	default:
		// approved or rejected: history, not touched. The task asks for the
		// same approval again, which nothing can answer any more.
		return id, fmt.Errorf("%w: entry %d (task %d, %s) is already %s", ErrApprovalResolved, id, a.TaskID, a.Kind, cur)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE approvals_pending SET status=? WHERE task_id=? AND status=? AND id<>?
		   AND ((kind=? AND hash<>?) OR head<>?)`,
		ApprovalSuperseded, a.TaskID, ApprovalPending, id, a.Kind, a.Hash, a.Head); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

const approvalCols = `id, task_id, kind, hash, base, head, reason, created_at, status`

func scanApproval(r scanner) (Approval, error) {
	var a Approval
	var c int64
	err := r.Scan(&a.ID, &a.TaskID, &a.Kind, &a.Hash, &a.Base, &a.Head, &a.Reason, &c, &a.Status)
	a.CreatedAt = ts(c)
	return a, err
}

// GetApproval returns one entry or ErrNotFound.
func (s *Store) GetApproval(ctx context.Context, id int64) (Approval, error) {
	a, err := scanApproval(s.db.QueryRowContext(ctx, `SELECT `+approvalCols+` FROM approvals_pending WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, ErrNotFound
	}
	return a, err
}

// PendingApprovals lists entries with status pending, oldest first.
func (s *Store) PendingApprovals(ctx context.Context) ([]Approval, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+approvalCols+` FROM approvals_pending WHERE status='pending' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// PendingApprovableCount counts a task's pending entries a human can approve
// (destructive_blocked entries are excluded).
func (s *Store) PendingApprovableCount(ctx context.Context, taskID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM approvals_pending WHERE task_id=? AND status='pending' AND kind<>?`,
		taskID, KindDestructiveBlocked).Scan(&n)
	return n, err
}

// ApproveApproval marks a pending entry approved. It refuses destructive_blocked.
func (s *Store) ApproveApproval(ctx context.Context, id int64) error {
	return s.resolve(ctx, id, ApprovalApproved)
}

// RejectApproval marks a pending entry rejected.
func (s *Store) RejectApproval(ctx context.Context, id int64) error {
	return s.resolve(ctx, id, ApprovalRejected)
}

func (s *Store) resolve(ctx context.Context, id int64, status string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := resolveTx(ctx, tx, id, status); err != nil {
		return err
	}
	return tx.Commit()
}

// ResolveAndAdvance changes the status of one pending entry (approved or
// rejected) AND, when that leaves the task's approval to be settled, moves the
// task out of needs_approval, all in ONE transaction: a failure between the two
// can never leave an entry resolved with the task still waiting.
//   - approved: when no approvable pending entry is left, needs_approval -> approveTo.
//   - rejected: unless the entry is destructive_blocked, needs_approval -> rejectTo.
//
// moved is the task as it was before the move (valid when moved is true).
func (s *Store) ResolveAndAdvance(ctx context.Context, id int64, status string,
	approveTo, rejectTo State, note string, o TransitionOpts) (before Task, moved bool, err error) {
	if err := s.alive(); err != nil {
		return Task{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, false, err
	}
	defer tx.Rollback()
	a, err := resolveTx(ctx, tx, id, status)
	if err != nil {
		return Task{}, false, err
	}
	to := rejectTo
	if status == ApprovalApproved {
		var left int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM approvals_pending WHERE task_id=? AND status='pending' AND kind<>?`,
			a.taskID, KindDestructiveBlocked).Scan(&left); err != nil {
			return Task{}, false, err
		}
		if left > 0 {
			return Task{}, false, tx.Commit()
		}
		to = approveTo
	} else if a.kind == KindDestructiveBlocked {
		return Task{}, false, tx.Commit()
	}
	t, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskCols+` FROM tasks WHERE id=?`, a.taskID))
	if err != nil {
		return Task{}, false, err
	}
	if t.State != StateNeedsApproval {
		return Task{}, false, tx.Commit()
	}
	if err := transitionTx(ctx, tx, t.ID, t.State, to, note, o); err != nil {
		return Task{}, false, err
	}
	return t, true, tx.Commit()
}

type resolved struct {
	taskID int64
	kind   string
}

func resolveTx(ctx context.Context, tx *sql.Tx, id int64, status string) (resolved, error) {
	var kind, cur string
	var taskID int64
	var err error
	err = tx.QueryRowContext(ctx, `SELECT task_id, kind, status FROM approvals_pending WHERE id=?`, id).Scan(&taskID, &kind, &cur)
	if errors.Is(err, sql.ErrNoRows) {
		return resolved{}, ErrNotFound
	}
	if err != nil {
		return resolved{}, err
	}
	if status == ApprovalApproved && kind == KindDestructiveBlocked {
		return resolved{}, ErrNotApprovable
	}
	if cur != ApprovalPending {
		return resolved{}, ErrNotPending
	}
	if _, err := tx.ExecContext(ctx, `UPDATE approvals_pending SET status=? WHERE id=?`, status, id); err != nil {
		return resolved{}, err
	}
	return resolved{taskID, kind}, nil
}

// TaskSeq returns the highest task id handed out so far (0 for none), as
// recorded by the AUTOINCREMENT sequence, or the largest existing id if that
// is higher.
func (s *Store) TaskSeq(ctx context.Context) (int64, error) {
	var seq, maxID sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT seq FROM sqlite_sequence WHERE name = 'tasks'`).Scan(&seq); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(id) FROM tasks`).Scan(&maxID); err != nil {
		return 0, err
	}
	if maxID.Int64 > seq.Int64 {
		return maxID.Int64, nil
	}
	return seq.Int64, nil
}

// EnsureMinNextTaskID raises the task id sequence so the next created task
// gets an id >= next. It never lowers the sequence and is idempotent. It is
// used so a replaced database does not reuse ids that already left refs.
func (s *Store) EnsureMinNextTaskID(ctx context.Context, next int64) error {
	if next <= 1 {
		return nil
	}
	want := next - 1
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var cur int64
	err = tx.QueryRowContext(ctx, `SELECT seq FROM sqlite_sequence WHERE name = 'tasks'`).Scan(&cur)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err := tx.ExecContext(ctx, `INSERT INTO sqlite_sequence(name, seq) VALUES ('tasks', ?)`, want); err != nil {
			return err
		}
	case err != nil:
		return err
	case cur < want:
		if _, err := tx.ExecContext(ctx, `UPDATE sqlite_sequence SET seq = ? WHERE name = 'tasks'`, want); err != nil {
			return err
		}
	}
	return tx.Commit()
}
