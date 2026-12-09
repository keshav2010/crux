package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"crux/internal/fact"
	"crux/internal/store"
)

const factCols = `id, scope, agent_id, content, source_message_id, confidence, source, vector, vector_model, created_at, updated_at`

func scanFact(row interface{ Scan(...any) error }) (fact.Fact, error) {
	var f fact.Fact
	var vec []byte
	var created, updated int64
	err := row.Scan(&f.ID, &f.Scope, &f.AgentID, &f.Content, &f.SourceMessageID, &f.Confidence, &f.Source,
		&vec, &f.VectorModel, &created, &updated)
	f.Vector, f.CreatedAt, f.UpdatedAt = decodeVector(vec), fromTS(created), fromTS(updated)
	return f, err
}

func (s *Store) UpsertFact(ctx context.Context, f fact.Fact) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO knowledge(`+factCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(id) DO UPDATE SET content=excluded.content, confidence=excluded.confidence,
		   vector=excluded.vector, vector_model=excluded.vector_model, updated_at=excluded.updated_at`,
		f.ID, f.Scope, f.AgentID, f.Content, f.SourceMessageID, f.Confidence, f.Source,
		encodeVector(f.Vector), f.VectorModel, ts(f.CreatedAt), ts(f.UpdatedAt))
	return err
}

func (s *Store) GetFact(ctx context.Context, id string) (fact.Fact, error) {
	f, err := scanFact(s.db.QueryRowContext(ctx, `SELECT `+factCols+` FROM knowledge WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return f, store.ErrNotFound
	}
	return f, err
}

func (s *Store) ListFacts(ctx context.Context, agentID string) ([]fact.Fact, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+factCols+` FROM knowledge WHERE agent_id=? ORDER BY updated_at DESC, rowid DESC`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []fact.Fact
	for rows.Next() {
		f, err := scanFact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) DeleteFact(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM knowledge WHERE id=?`, id)
	return affected(res, err)
}
