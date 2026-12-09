package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"crux/internal/conversation"
	"crux/internal/store"
)

// maxSnapshotsPerAgent bounds how many context snapshots an agent keeps. Each holds a copy of
// the prompt, so the oldest are dropped.
const maxSnapshotsPerAgent = 500

func (s *Store) SaveContext(ctx context.Context, c conversation.ContextSnapshot) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO context_snapshots(message_id, agent_id, created_at, data) VALUES(?,?,?,?)
		 ON CONFLICT(message_id) DO UPDATE SET data=excluded.data, created_at=excluded.created_at`,
		c.MessageID, c.AgentID, ts(c.CreatedAt), string(data)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM context_snapshots WHERE agent_id=? AND message_id NOT IN
		   (SELECT message_id FROM context_snapshots WHERE agent_id=? ORDER BY created_at DESC LIMIT ?)`,
		c.AgentID, c.AgentID, maxSnapshotsPerAgent); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) GetContext(ctx context.Context, messageID string) (conversation.ContextSnapshot, error) {
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT data FROM context_snapshots WHERE message_id=?`, messageID).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return conversation.ContextSnapshot{}, store.ErrNotFound
	}
	if err != nil {
		return conversation.ContextSnapshot{}, err
	}
	var c conversation.ContextSnapshot
	if err := json.Unmarshal([]byte(data), &c); err != nil {
		return conversation.ContextSnapshot{}, err
	}
	return c, nil
}
