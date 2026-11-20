package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func tailTask(t *testing.T, s *Store) int64 {
	t.Helper()
	id, err := s.CreateTask(context.Background(), Task{Repo: "/r", Base: "main", Prompt: "p", Class: "docs", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAgentTailMigrationIsAdditiveAndIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "o.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id := tailTask(t, s)
	if err := s.SetAgentTail(ctx, id, "kept"); err != nil {
		t.Fatal(err)
	}
	var v int
	s.db.QueryRow(`SELECT version FROM schema_version`).Scan(&v)
	if v != len(migrations) || v != 10 {
		t.Fatalf("version %d", v)
	}
	// the documented rollback: only the version goes back to 9; the column stays
	if _, err := s.db.Exec(`UPDATE schema_version SET version = 9`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatalf("rolling forward again failed: %v", err)
	}
	defer s.Close()
	if got, err := s.AgentTail(ctx, id); err != nil || got != "kept" {
		t.Fatalf("data lost: %q %v", got, err)
	}
	s.db.QueryRow(`SELECT version FROM schema_version`).Scan(&v)
	if v != 10 {
		t.Fatalf("version %d", v)
	}
	// a v9 database made by the previous build (no column) gains it, old rows read ""
	s2, err := Open(filepath.Join(t.TempDir(), "n.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if _, err := s2.db.Exec(`ALTER TABLE tasks DROP COLUMN agent_tail`); err != nil {
		t.Fatal(err)
	}
	old := tailTask(t, s2)
	s2.db.Exec(`UPDATE schema_version SET version = 9`)
	s2.Close()
	s2, err = Open(s2.path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s2.AgentTail(ctx, old); err != nil || got != "" {
		t.Fatalf("old row: %q %v", got, err)
	}
}

func TestAgentTailCapRuneBoundaryAndReplace(t *testing.T) {
	ctx := context.Background()
	s, _ := chatStore(t)
	id := tailTask(t, s)
	if got, err := s.AgentTail(ctx, id); err != nil || got != "" {
		t.Fatalf("new task: %q %v", got, err)
	}
	big := strings.Repeat("가", 5000)
	if err := s.SetAgentTail(ctx, id, big); err != nil {
		t.Fatal(err)
	}
	got, _ := s.AgentTail(ctx, id)
	if len(got) > MaxAgentTail || len(got) < MaxAgentTail-3 || !utf8.ValidString(got) {
		t.Fatalf("len %d valid %v", len(got), utf8.ValidString(got))
	}
	if err := s.SetAgentTail(ctx, id, "new"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.AgentTail(ctx, id); got != "new" {
		t.Fatalf("replace: %q", got)
	}
	if _, err := s.AgentTail(ctx, 99999); err != ErrNotFound {
		t.Fatalf("unknown task: %v", err)
	}
	if err := s.SetAgentTail(ctx, 99999, "x"); err == nil {
		t.Fatal("setting the tail of a missing task must fail")
	}
}

func TestAgentTailClearedOnRetryOfAStepThatRunsTheAgent(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		to   State
		kept bool
	}{{StatePreparing, false}, {StateAgentRunning, false}, {StateCollecting, true}, {StateVerifying, true}} {
		s, _ := chatStore(t)
		id := tailTask(t, s)
		if err := s.SetAgentTail(ctx, id, "tail-"+string(tc.to)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE tasks SET state='failed', infra_failed=1, retry_state=? WHERE id=?`, tc.to, id); err != nil {
			t.Fatal(err)
		}
		if err := s.RetryFailed(ctx, id, tc.to, 3, "retry"); err != nil {
			t.Fatal(err)
		}
		got, _ := s.AgentTail(ctx, id)
		if tc.kept && got != "tail-"+string(tc.to) || !tc.kept && got != "" {
			t.Fatalf("retry into %s: tail %q", tc.to, got)
		}
		evs, _ := s.Events(ctx, id)
		for _, e := range evs {
			if strings.Contains(e.Note, "tail-") {
				t.Fatalf("tail in an event note: %q", e.Note)
			}
		}
	}
}
