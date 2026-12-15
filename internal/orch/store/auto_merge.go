package store

import (
	"context"
	"strings"
)

// SetAutoMerge records the fixed code auto merge ended with for task id (the last answer wins).
func (s *Store) SetAutoMerge(ctx context.Context, id int64, code string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO task_auto_merge(task_id, code, at) VALUES(?, ?, ?)
		ON CONFLICT(task_id) DO UPDATE SET code = excluded.code, at = excluded.at`, id, code, s.nowNanos())
	return err
}

// AutoMergeCodes returns the recorded code of each of the tasks that has one.
func (s *Store) AutoMergeCodes(ctx context.Context, ids []int64) (map[int64]string, error) {
	out := map[int64]string{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.db.QueryContext(ctx, `SELECT task_id, code FROM task_auto_merge WHERE task_id IN (`+
		strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var code string
		if err := rows.Scan(&id, &code); err != nil {
			return nil, err
		}
		out[id] = code
	}
	return out, rows.Err()
}
