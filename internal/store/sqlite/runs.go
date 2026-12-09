package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"crux/internal/run"
	"crux/internal/store"
)

// maxFinishedRunsPerAgent bounds how many finished Runs an agent keeps. Active Runs are never
// dropped.
const maxFinishedRunsPerAgent = 500

func nullTS(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixNano()
}

func (s *Store) SaveRun(ctx context.Context, r run.Run) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO runs(id, agent_id, requester, parent_run_id, depth, input_message_id, output_message_id,
		                  status, error, created_at, started_at, finished_at, task)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(id) DO UPDATE SET requester=excluded.requester, parent_run_id=excluded.parent_run_id, task=excluded.task,
		   depth=excluded.depth, input_message_id=excluded.input_message_id,
		   output_message_id=excluded.output_message_id, status=excluded.status, error=excluded.error,
		   started_at=excluded.started_at, finished_at=excluded.finished_at`,
		r.ID, r.AgentID, r.Requester, r.ParentRunID, r.Depth, r.InputMessageID, r.OutputMessageID,
		string(r.Status), r.Error, ts(r.CreatedAt), nullTS(r.StartedAt), nullTS(r.FinishedAt), r.Task); err != nil {
		return err
	}
	if !r.Status.Active() {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM runs WHERE agent_id=? AND status IN ('done','failed','cancelled') AND id NOT IN
			   (SELECT id FROM runs WHERE agent_id=? AND status IN ('done','failed','cancelled')
			    ORDER BY created_at DESC LIMIT ?)`,
			r.AgentID, r.AgentID, maxFinishedRunsPerAgent); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const runColumns = `id, agent_id, requester, parent_run_id, depth, input_message_id, output_message_id,
	status, error, created_at, started_at, finished_at, task`

type rowScanner interface{ Scan(dest ...any) error }

func scanRun(sc rowScanner) (run.Run, error) {
	var (
		r                   run.Run
		status              string
		created             int64
		started, finishedAt sql.NullInt64
	)
	if err := sc.Scan(&r.ID, &r.AgentID, &r.Requester, &r.ParentRunID, &r.Depth, &r.InputMessageID,
		&r.OutputMessageID, &status, &r.Error, &created, &started, &finishedAt, &r.Task); err != nil {
		return run.Run{}, err
	}
	r.Status, r.CreatedAt = run.Status(status), fromTS(created)
	if started.Valid {
		t := fromTS(started.Int64)
		r.StartedAt = &t
	}
	if finishedAt.Valid {
		t := fromTS(finishedAt.Int64)
		r.FinishedAt = &t
	}
	return r, nil
}

func (s *Store) GetRun(ctx context.Context, id string) (run.Run, error) {
	r, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return run.Run{}, store.ErrNotFound
	}
	return r, err
}

func (s *Store) ListRuns(ctx context.Context, f run.Filter) ([]run.Run, error) {
	var (
		where []string
		args  []any
	)
	if f.AgentID != "" {
		where, args = append(where, "agent_id=?"), append(args, f.AgentID)
	}
	if f.Requester != "" {
		where, args = append(where, "requester=?"), append(args, f.Requester)
	}
	if f.ParentRunID != "" {
		where, args = append(where, "parent_run_id=?"), append(args, f.ParentRunID)
	}
	if len(f.Statuses) > 0 {
		marks := make([]string, len(f.Statuses))
		for i, st := range f.Statuses {
			marks[i], args = "?", append(args, string(st))
		}
		where = append(where, "status IN ("+strings.Join(marks, ",")+")")
	}
	q := `SELECT ` + runColumns + ` FROM runs`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY created_at DESC, id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []run.Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
