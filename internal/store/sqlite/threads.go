package sqlite

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"crux/internal/conversation"
	"crux/internal/store"
)

func encodeVector(v []float32) []byte {
	if len(v) == 0 {
		return nil
	}
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	return b
}

func decodeVector(b []byte) []float32 {
	if len(b) == 0 || len(b)%4 != 0 {
		return nil
	}
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v
}

// --- threads ---

func (s *Store) CreateThread(ctx context.Context, t conversation.Thread) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO threads(id, agent_id, created_at, last_active_at, summary, summary_upto_seq, vector, vector_model, msg_count)
		 VALUES(?,?,?,?,?,?,?,?,?)`,
		t.ID, t.AgentID, ts(t.CreatedAt), ts(t.LastActiveAt), t.Summary, t.SummaryUptoSeq,
		encodeVector(t.Vector), t.VectorModel, t.MsgCount); err != nil {
		if isUnique(err) {
			return store.ErrExists
		}
		return err
	}
	for _, p := range t.Parents {
		if _, err := tx.ExecContext(ctx, `INSERT INTO thread_links(thread_id, parent_id) VALUES(?,?)`, t.ID, p); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const threadSelect = `SELECT id, agent_id, created_at, last_active_at, summary, summary_upto_seq, vector, vector_model, msg_count FROM threads`

func scanThread(row interface{ Scan(...any) error }) (conversation.Thread, error) {
	var t conversation.Thread
	var created, active int64
	var vec []byte
	err := row.Scan(&t.ID, &t.AgentID, &created, &active, &t.Summary, &t.SummaryUptoSeq, &vec, &t.VectorModel, &t.MsgCount)
	t.CreatedAt, t.LastActiveAt, t.Vector = fromTS(created), fromTS(active), decodeVector(vec)
	return t, err
}

func (s *Store) parents(ctx context.Context, threadID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT parent_id FROM thread_links WHERE thread_id=? ORDER BY rowid`, threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) GetThread(ctx context.Context, id string) (conversation.Thread, error) {
	t, err := scanThread(s.db.QueryRowContext(ctx, threadSelect+` WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return t, store.ErrNotFound
	}
	if err != nil {
		return t, err
	}
	t.Parents, err = s.parents(ctx, id)
	return t, err
}

func (s *Store) ListThreads(ctx context.Context, agentID string, limit int) ([]conversation.Thread, error) {
	rows, err := s.db.QueryContext(ctx, threadSelect+` WHERE agent_id=? ORDER BY last_active_at DESC, rowid DESC LIMIT ?`, agentID, limit)
	if err != nil {
		return nil, err
	}
	var out []conversation.Thread
	for rows.Next() {
		t, err := scanThread(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close() // the single connection must be free before the next queries
	for i := range out {
		if out[i].Parents, err = s.parents(ctx, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) TouchThread(ctx context.Context, id string, vector []float32, vectorModel string, at time.Time) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE threads SET vector=?, vector_model=?, last_active_at=?, msg_count=msg_count+1 WHERE id=?`,
		encodeVector(vector), vectorModel, ts(at), id)
	return affected(res, err)
}

func (s *Store) SetThreadSummary(ctx context.Context, id, summary string, uptoSeq int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE threads SET summary=?, summary_upto_seq=? WHERE id=?`, summary, uptoSeq, id)
	return affected(res, err)
}

const messageCols = `id, agent_id, role, content, target_agent_id, mentions, model, status, thread_id, parent_id, created_at, seq, source, run_id`

func scanMessage(row interface{ Scan(...any) error }) (conversation.Message, error) {
	var m conversation.Message
	var role, status, mentions string
	var created int64
	if err := row.Scan(&m.ID, &m.AgentID, &role, &m.Content, &m.TargetAgentID, &mentions, &m.Model,
		&status, &m.ThreadID, &m.ParentID, &created, &m.Seq, &m.Source, &m.RunID); err != nil {
		return m, err
	}
	m.Role, m.Status, m.CreatedAt = conversation.Role(role), conversation.Status(status), fromTS(created)
	if err := json.Unmarshal([]byte(mentions), &m.Mentions); err != nil {
		return m, fmt.Errorf("decode mentions: %w", err)
	}
	if len(m.Mentions) == 0 {
		m.Mentions = nil
	}
	return m, nil
}

func (s *Store) ThreadMessages(ctx context.Context, threadID string, afterSeq int64) ([]conversation.Message, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+messageCols+` FROM messages WHERE thread_id=? AND seq>? AND role!='notice' ORDER BY seq`, threadID, afterSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []conversation.Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) LastThreadMessage(ctx context.Context, threadID string) (conversation.Message, error) {
	m, err := scanMessage(s.db.QueryRowContext(ctx,
		`SELECT `+messageCols+` FROM messages WHERE thread_id=? ORDER BY seq DESC LIMIT 1`, threadID))
	if errors.Is(err, sql.ErrNoRows) {
		return m, store.ErrNotFound
	}
	return m, err
}

// --- attach log ---

func (s *Store) AppendAttach(ctx context.Context, d conversation.AttachDecision) error {
	parents, _ := json.Marshal(nonNilStrings(d.Parents))
	cands := d.Candidates
	if cands == nil {
		cands = []conversation.Candidate{}
	}
	cb, _ := json.Marshal(cands)
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO attach_log(id, message_id, agent_id, created_at, outcome, thread_id, parents, candidates, degraded, reason)
		 VALUES(?,?,?,?,?,?,?,?,?,?)`,
		d.ID, d.MessageID, d.AgentID, ts(d.CreatedAt), d.Outcome, d.ThreadID, string(parents), string(cb), d.Degraded, d.Reason)
	return err
}

func (s *Store) ListAttach(ctx context.Context, agentID string, limit int) ([]conversation.AttachDecision, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, message_id, agent_id, created_at, outcome, thread_id, parents, candidates, degraded, reason
		 FROM attach_log WHERE agent_id=? ORDER BY rowid DESC LIMIT ?`, agentID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []conversation.AttachDecision
	for rows.Next() {
		var d conversation.AttachDecision
		var created int64
		var parents, cands string
		if err := rows.Scan(&d.ID, &d.MessageID, &d.AgentID, &created, &d.Outcome, &d.ThreadID, &parents, &cands, &d.Degraded, &d.Reason); err != nil {
			return nil, err
		}
		d.CreatedAt = fromTS(created)
		_ = json.Unmarshal([]byte(parents), &d.Parents)
		_ = json.Unmarshal([]byte(cands), &d.Candidates)
		out = append(out, d)
	}
	return out, rows.Err()
}

// --- settings ---

func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", store.ErrNotFound
	}
	return v, err
}

func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO settings(key, value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}
