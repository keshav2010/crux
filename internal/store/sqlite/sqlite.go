// Package sqlite is the SQLite implementation of store.Store, using a pure-Go driver (no CGO).
package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"crux/internal/agent"
	"crux/internal/conversation"
	"crux/internal/registry"
	"crux/internal/store"
)

const schemaV1 = `
CREATE TABLE providers (
  name TEXT PRIMARY KEY,
  type TEXT NOT NULL,
  endpoint TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);
CREATE TABLE models (
  id TEXT PRIMARY KEY,
  provider TEXT NOT NULL REFERENCES providers(name),
  name TEXT NOT NULL,
  context_window INTEGER NOT NULL DEFAULT 0,
  vision INTEGER NOT NULL DEFAULT 0,
  tools INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);
CREATE TABLE agents (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  persona TEXT NOT NULL DEFAULT '',
  is_default INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX one_default_agent ON agents(is_default) WHERE is_default = 1;
CREATE TABLE bindings (
  agent_id TEXT PRIMARY KEY REFERENCES agents(id),
  model TEXT NOT NULL,
  fallbacks TEXT NOT NULL DEFAULT '[]',
  on_outage TEXT NOT NULL,
  on_removal TEXT NOT NULL
);
CREATE TABLE messages (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  id TEXT NOT NULL UNIQUE,
  agent_id TEXT NOT NULL REFERENCES agents(id),
  role TEXT NOT NULL,
  content TEXT NOT NULL,
  target_agent_id TEXT NOT NULL DEFAULT '',
  mentions TEXT NOT NULL DEFAULT '[]',
  model TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  thread_id TEXT NOT NULL,
  parent_id TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);
CREATE INDEX messages_by_agent ON messages(agent_id, seq);
`

const schemaV2 = `
CREATE TABLE threads (
  id TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL REFERENCES agents(id),
  created_at INTEGER NOT NULL,
  last_active_at INTEGER NOT NULL,
  summary TEXT NOT NULL DEFAULT '',
  summary_upto_seq INTEGER NOT NULL DEFAULT 0,
  vector BLOB,
  vector_model TEXT NOT NULL DEFAULT '',
  msg_count INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX threads_by_agent ON threads(agent_id, last_active_at);
CREATE TABLE thread_links (
  thread_id TEXT NOT NULL REFERENCES threads(id),
  parent_id TEXT NOT NULL REFERENCES threads(id),
  PRIMARY KEY (thread_id, parent_id)
);
CREATE TABLE attach_log (
  id TEXT PRIMARY KEY,
  message_id TEXT NOT NULL,
  agent_id TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  outcome TEXT NOT NULL,
  thread_id TEXT NOT NULL,
  parents TEXT NOT NULL DEFAULT '[]',
  candidates TEXT NOT NULL DEFAULT '[]',
  degraded INTEGER NOT NULL DEFAULT 0,
  reason TEXT NOT NULL DEFAULT ''
);
CREATE INDEX attach_by_agent ON attach_log(agent_id, created_at);
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE INDEX messages_by_thread ON messages(thread_id, seq);
INSERT INTO threads(id, agent_id, created_at, last_active_at, msg_count)
  SELECT thread_id, agent_id, MIN(created_at), MAX(created_at), COUNT(*) FROM messages GROUP BY thread_id, agent_id;
`

// Store implements store.Store on SQLite.
type Store struct{ db *sql.DB }

var _ store.Store = (*Store)(nil)

// Open opens (creating if needed) the database at path and migrates it.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// One connection keeps per-connection pragmas in force and serialises writes.
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{
		"PRAGMA journal_mode = WAL",
		"PRAGMA busy_timeout = 5000",
		"PRAGMA foreign_keys = ON",
	} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, fmt.Errorf("%s: %w", pragma, err)
		}
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

const schemaV3 = `
CREATE TABLE knowledge (
  id TEXT PRIMARY KEY,
  scope TEXT NOT NULL,
  agent_id TEXT NOT NULL REFERENCES agents(id),
  content TEXT NOT NULL,
  source_message_id TEXT NOT NULL DEFAULT '',
  confidence REAL NOT NULL DEFAULT 1,
  source TEXT NOT NULL,
  vector BLOB,
  vector_model TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX knowledge_by_agent ON knowledge(agent_id, updated_at);
`

const schemaV4 = `
CREATE TABLE context_snapshots (
  message_id TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  data TEXT NOT NULL
);
CREATE INDEX context_by_agent ON context_snapshots(agent_id, created_at);
`

const schemaV5 = `
CREATE TABLE runs (
  id TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL,
  requester TEXT NOT NULL,
  parent_run_id TEXT NOT NULL DEFAULT '',
  depth INTEGER NOT NULL DEFAULT 0,
  input_message_id TEXT NOT NULL DEFAULT '',
  output_message_id TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  started_at INTEGER,
  finished_at INTEGER
);
CREATE INDEX runs_by_agent ON runs(agent_id, created_at);
CREATE INDEX runs_by_parent ON runs(parent_run_id);
`

const schemaV6 = `
ALTER TABLE agents ADD COLUMN delegation TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN source TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN run_id TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN task TEXT NOT NULL DEFAULT '';
`

var migrations = []string{schemaV1, schemaV2, schemaV3, schemaV4, schemaV5, schemaV6}

func (s *Store) migrate() error {
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	for v := version; v < len(migrations); v++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[v]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migrate to v%d: %w", v+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", v+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }

func ts(t time.Time) int64 {
	if t.IsZero() {
		t = time.Now()
	}
	return t.UnixNano()
}

func fromTS(n int64) time.Time { return time.Unix(0, n).UTC() }

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// --- providers and models ---

func (s *Store) UpsertProvider(ctx context.Context, p registry.Provider) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO providers(name, type, endpoint, created_at) VALUES(?,?,?,?)
		 ON CONFLICT(name) DO UPDATE SET type=excluded.type, endpoint=excluded.endpoint`,
		p.Name, p.Type, p.Endpoint, ts(p.CreatedAt))
	return err
}

func (s *Store) GetProvider(ctx context.Context, name string) (registry.Provider, error) {
	var p registry.Provider
	var created int64
	err := s.db.QueryRowContext(ctx,
		`SELECT name, type, endpoint, created_at FROM providers WHERE name=?`, name).
		Scan(&p.Name, &p.Type, &p.Endpoint, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return p, store.ErrNotFound
	}
	p.CreatedAt = fromTS(created)
	return p, err
}

func (s *Store) ListProviders(ctx context.Context) ([]registry.Provider, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, type, endpoint, created_at FROM providers ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []registry.Provider
	for rows.Next() {
		var p registry.Provider
		var created int64
		if err := rows.Scan(&p.Name, &p.Type, &p.Endpoint, &created); err != nil {
			return nil, err
		}
		p.CreatedAt = fromTS(created)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) DeleteProvider(ctx context.Context, name string) error {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM models WHERE provider=?`, name).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return store.ErrExists
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM providers WHERE name=?`, name)
	return affected(res, err)
}

func affected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) DeleteModel(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM models WHERE id=?`, id)
	return affected(res, err)
}

func (s *Store) SetBindingModel(ctx context.Context, agentID, model string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE bindings SET model=? WHERE agent_id=?`, model, agentID)
	return affected(res, err)
}

func (s *Store) SetBinding(ctx context.Context, b agent.Binding) error {
	fb, err := json.Marshal(nonNilFallbacks(b.Fallbacks))
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE bindings SET model=?, fallbacks=?, on_outage=?, on_removal=? WHERE agent_id=?`,
		b.Model, string(fb), b.OnOutage, b.OnRemoval, b.AgentID)
	return affected(res, err)
}

func (s *Store) DeleteAgent(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var isDefault bool
	if err := tx.QueryRowContext(ctx, `SELECT is_default FROM agents WHERE id=?`, id).Scan(&isDefault); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		return err
	}
	if isDefault {
		return store.ErrExists // the default agent cannot be deleted
	}
	for _, q := range []string{
		`DELETE FROM knowledge WHERE agent_id=?`,
		`DELETE FROM context_snapshots WHERE agent_id=?`,
		`DELETE FROM runs WHERE agent_id=?`,
		`DELETE FROM attach_log WHERE agent_id=?`,
		`DELETE FROM thread_links WHERE thread_id IN (SELECT id FROM threads WHERE agent_id=?)`,
		`DELETE FROM threads WHERE agent_id=?`,
		`DELETE FROM messages WHERE agent_id=?`,
		`DELETE FROM bindings WHERE agent_id=?`,
		`DELETE FROM agents WHERE id=?`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	// No agent may keep a deleted agent on its delegation allowlist.
	rows, err := tx.QueryContext(ctx, `SELECT id, delegation FROM agents WHERE delegation LIKE ?`, "%"+id+"%")
	if err != nil {
		return err
	}
	type fix struct{ id, delegation string }
	var fixes []fix
	for rows.Next() {
		var other, enc string
		if err := rows.Scan(&other, &enc); err != nil {
			rows.Close()
			return err
		}
		var d agent.Delegation
		if json.Unmarshal([]byte(enc), &d) != nil {
			continue
		}
		kept := make([]string, 0, len(d.Allow))
		for _, a := range d.Allow {
			if a != id {
				kept = append(kept, a)
			}
		}
		if len(kept) != len(d.Allow) {
			d.Allow = kept
			if enc, err = encodeDelegation(d); err != nil {
				rows.Close()
				return err
			}
			fixes = append(fixes, fix{other, enc})
		}
	}
	rows.Close()
	for _, f := range fixes {
		if _, err := tx.ExecContext(ctx, `UPDATE agents SET delegation=? WHERE id=?`, f.delegation, f.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) SetPersona(ctx context.Context, agentID, persona string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE agents SET persona=? WHERE id=?`, persona, agentID)
	return affected(res, err)
}

func (s *Store) UpsertModel(ctx context.Context, m registry.Model) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO models(id, provider, name, context_window, vision, tools, created_at) VALUES(?,?,?,?,?,?,?)
		 ON CONFLICT(id) DO UPDATE SET context_window=excluded.context_window, vision=excluded.vision, tools=excluded.tools`,
		m.ID, m.Provider, m.Name, m.ContextWindow, m.Vision, m.Tools, ts(m.CreatedAt))
	return err
}

func scanModel(row interface{ Scan(...any) error }) (registry.Model, error) {
	var m registry.Model
	var created int64
	err := row.Scan(&m.ID, &m.Provider, &m.Name, &m.ContextWindow, &m.Vision, &m.Tools, &created)
	m.CreatedAt = fromTS(created)
	return m, err
}

func (s *Store) GetModel(ctx context.Context, id string) (registry.Model, error) {
	m, err := scanModel(s.db.QueryRowContext(ctx,
		`SELECT id, provider, name, context_window, vision, tools, created_at FROM models WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return m, store.ErrNotFound
	}
	return m, err
}

func (s *Store) ListModels(ctx context.Context) ([]registry.Model, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, provider, name, context_window, vision, tools, created_at FROM models ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []registry.Model
	for rows.Next() {
		m, err := scanModel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// --- agents ---

func (s *Store) CreateAgent(ctx context.Context, a agent.Agent, b agent.Binding) error {
	fb, err := json.Marshal(nonNilFallbacks(b.Fallbacks))
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	deleg, err := encodeDelegation(a.Delegation)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO agents(id, name, persona, is_default, delegation, created_at) VALUES(?,?,?,?,?,?)`,
		a.ID, a.Name, a.Persona, a.IsDefault, deleg, ts(a.CreatedAt)); err != nil {
		if isUnique(err) {
			return store.ErrExists
		}
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO bindings(agent_id, model, fallbacks, on_outage, on_removal) VALUES(?,?,?,?,?)`,
		a.ID, b.Model, string(fb), b.OnOutage, b.OnRemoval); err != nil {
		return err
	}
	return tx.Commit()
}

func nonNilFallbacks(f []agent.Fallback) []agent.Fallback {
	if f == nil {
		return []agent.Fallback{}
	}
	return f
}

func encodeDelegation(d agent.Delegation) (string, error) {
	if d.Allow == nil {
		d.Allow = []string{}
	}
	b, err := json.Marshal(d)
	return string(b), err
}

func (s *Store) SetDelegation(ctx context.Context, agentID string, d agent.Delegation) error {
	enc, err := encodeDelegation(d)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE agents SET delegation=? WHERE id=?`, enc, agentID)
	return affected(res, err)
}

const agentSelect = `
SELECT a.id, a.name, a.persona, a.is_default, a.created_at, a.delegation,
       b.model, b.fallbacks, b.on_outage, b.on_removal
FROM agents a JOIN bindings b ON b.agent_id = a.id`

func scanAgent(row interface{ Scan(...any) error }) (store.AgentRecord, error) {
	var r store.AgentRecord
	var created int64
	var fb, deleg string
	err := row.Scan(&r.Agent.ID, &r.Agent.Name, &r.Agent.Persona, &r.Agent.IsDefault, &created, &deleg,
		&r.Binding.Model, &fb, &r.Binding.OnOutage, &r.Binding.OnRemoval)
	if err != nil {
		return r, err
	}
	if deleg != "" {
		if err := json.Unmarshal([]byte(deleg), &r.Agent.Delegation); err != nil {
			return r, fmt.Errorf("decode delegation: %w", err)
		}
	}
	if r.Agent.Delegation.Allow == nil {
		r.Agent.Delegation.Allow = []string{}
	}
	r.Agent.CreatedAt = fromTS(created)
	r.Binding.AgentID = r.Agent.ID
	if err := json.Unmarshal([]byte(fb), &r.Binding.Fallbacks); err != nil {
		return r, fmt.Errorf("decode fallbacks: %w", err)
	}
	return r, nil
}

func (s *Store) GetAgent(ctx context.Context, ref string) (agent.Agent, agent.Binding, error) {
	r, err := scanAgent(s.db.QueryRowContext(ctx, agentSelect+` WHERE a.name = ? OR a.id = ?`, ref, ref))
	if errors.Is(err, sql.ErrNoRows) {
		return r.Agent, r.Binding, store.ErrNotFound
	}
	return r.Agent, r.Binding, err
}

func (s *Store) DefaultAgent(ctx context.Context) (agent.Agent, agent.Binding, error) {
	r, err := scanAgent(s.db.QueryRowContext(ctx, agentSelect+` WHERE a.is_default = 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return r.Agent, r.Binding, store.ErrNotFound
	}
	return r.Agent, r.Binding, err
}

func (s *Store) ListAgents(ctx context.Context) ([]store.AgentRecord, error) {
	rows, err := s.db.QueryContext(ctx, agentSelect+` ORDER BY a.is_default DESC, a.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.AgentRecord
	for rows.Next() {
		r, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- messages ---

func (s *Store) AppendMessage(ctx context.Context, m conversation.Message) error {
	mentions, err := json.Marshal(nonNilStrings(m.Mentions))
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO messages(id, agent_id, role, content, target_agent_id, mentions, model, status, thread_id, parent_id, created_at, source, run_id)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		m.ID, m.AgentID, string(m.Role), m.Content, m.TargetAgentID, string(mentions), m.Model,
		string(m.Status), m.ThreadID, m.ParentID, ts(m.CreatedAt), m.Source, m.RunID)
	return err
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (s *Store) RecentMessages(ctx context.Context, agentID string, n int, includeNotices bool) ([]conversation.Message, error) {
	q := `SELECT ` + messageCols + ` FROM messages WHERE agent_id = ?`
	if !includeNotices {
		q += ` AND role != 'notice'`
	}
	q += ` ORDER BY seq DESC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, q, agentID, n)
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Collected newest first; return oldest first.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}
