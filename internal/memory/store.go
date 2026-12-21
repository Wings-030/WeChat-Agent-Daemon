package memory

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"wechat-agent-daemon/internal/prompt"

	_ "modernc.org/sqlite"
)

const (
	searchModeHybrid      = "hybrid"
	searchModeFTSOnly     = "fts_only"
	searchModeFTSFallback = "fts_fallback"
)

// Options configures the scoped long-term memory Store.
type Options struct {
	Embedder Embedder
	Logger   *slog.Logger
}

// Profile stores the single administrator preference and persona profile.
type Profile struct {
	Content   string
	UpdatedAt time.Time
}

// Memory represents an atomic scoped fact in long-term memory.
type Memory struct {
	ID             string
	Scope          string
	Category       string
	Content        string
	Importance     float64
	EmbeddingModel string
	EmbeddingDim   int
	Source         string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	pinned         bool
	reads          int64
}

// SaveRequest specifies parameters for saving an atomic memory.
type SaveRequest struct {
	Evidence     *Evidence
	EvidenceList []Evidence
	Scope        string
	Category     string
	Content      string
	Importance   float64
	Source       string
	Actor        string
}

// evidenceRows normalizes the single-evidence and multi-evidence forms.
func (r SaveRequest) evidenceRows() []Evidence {
	if len(r.EvidenceList) > 0 {
		return r.EvidenceList
	}
	if r.Evidence != nil {
		return []Evidence{*r.Evidence}
	}
	return nil
}

// SearchRequest specifies parameters for scoped memory retrieval.
type SearchRequest struct {
	Preview     bool // Local snapshot only. Do not record exposure or call embeddings.
	HistoryOnly bool // explicitly request expired versions instead of current facts
	Query       string
	Scopes      []string
	Limit       int
	MinCosine   float64
}

// SearchHit represents a single matched memory with hybrid ranking details.
type SearchHit struct {
	Memory      Memory
	Score       float64
	FTSScore    float64
	VectorScore float64
}

// SearchResponse holds search results and the active retrieval mode.
type SearchResponse struct {
	Hits []SearchHit
	Mode string
}

// AuditEntry records a mutation to profile or atomic memories.
type AuditEntry struct {
	ID            int64
	MemoryID      string
	Action        string
	Scope         string
	Actor         string
	BeforeContent string
	AfterContent  string
	CreatedAt     time.Time
}

type cachedVector struct {
	id      string
	scope   string
	model   string
	dim     int
	normVec []float32
}

// Store manages scoped long-term memory backed by SQLite FTS5 and in-memory
// cosine similarity vectors.
type Store struct {
	db     *sql.DB
	logger *slog.Logger

	embedderMu sync.RWMutex
	embedder   Embedder

	vecMu    sync.RWMutex
	vecCache map[string]cachedVector
}

// Open opens or initializes the scoped memory SQLite database and loads the
// in-memory vector cache.
func Open(ctx context.Context, dbPath string, opts Options) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, fmt.Errorf("memory: dbPath must not be empty")
	}
	if !isMemoryDSN(dbPath) {
		dir := filepath.Dir(dbPath)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return nil, fmt.Errorf("memory: create db directory %q: %w", dir, err)
			}
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("memory: open sqlite %q: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("memory: ping sqlite: %w", err)
	}

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA foreign_keys=ON;",
	}
	for _, p := range pragmas {
		if _, err := db.ExecContext(ctx, p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("memory: exec %q: %w", p, err)
		}
	}

	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	s := &Store{
		db:       db,
		logger:   logger,
		embedder: opts.Embedder,
		vecCache: make(map[string]cachedVector),
	}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.loadVectorCache(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the memory SQLite database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// SetEmbedder updates the active Embedder (e.g. during config hot-reload).
func (s *Store) SetEmbedder(e Embedder) {
	s.embedderMu.Lock()
	s.embedder = e
	s.embedderMu.Unlock()
}

func (s *Store) getEmbedder() Embedder {
	s.embedderMu.RLock()
	e := s.embedder
	s.embedderMu.RUnlock()
	return e
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS recall_counts(memory_id TEXT PRIMARY KEY REFERENCES memories(id) ON DELETE CASCADE, reads INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS derivations(
 parent TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
 child TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
 PRIMARY KEY(parent,child));
CREATE INDEX IF NOT EXISTS derivations_child ON derivations(child);
CREATE TABLE IF NOT EXISTS disputes(
 memory_id TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
 window TEXT NOT NULL, source_id TEXT NOT NULL, claim TEXT NOT NULL, created_ms INTEGER NOT NULL,
 PRIMARY KEY(window,source_id));
CREATE INDEX IF NOT EXISTS disputes_target ON disputes(memory_id);
CREATE TABLE IF NOT EXISTS exposed(window TEXT NOT NULL,memory_id TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,PRIMARY KEY(memory_id,window));
CREATE TABLE IF NOT EXISTS pending_reset(window TEXT PRIMARY KEY,token TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS schema_migrations (
	version       INTEGER PRIMARY KEY,
	applied_at_ms INTEGER NOT NULL
);`); err != nil {
		return fmt.Errorf("memory: create schema_migrations: %w", err)
	}

	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM schema_migrations WHERE version = 1`).Scan(&exists); err == nil {
		return s.migrateIncremental(ctx)
	}

	const ddl = `
CREATE TABLE identities(channel TEXT,account TEXT,user TEXT,chat TEXT,alias TEXT,person TEXT,seen INTEGER,PRIMARY KEY(channel,account,user,chat,alias));
CREATE TABLE evidence(memory_id TEXT PRIMARY KEY,person TEXT,window TEXT,source_id TEXT,level INTEGER,kind TEXT,other TEXT,confidence REAL,previous TEXT,expires INTEGER DEFAULT 0,pinned INTEGER DEFAULT 0);
CREATE INDEX evidence_source ON evidence(window,source_id);
CREATE TABLE forgotten(window TEXT,source_id TEXT,PRIMARY KEY(window,source_id));
CREATE TABLE processed(batch TEXT PRIMARY KEY);

CREATE TABLE IF NOT EXISTS memory_profile (
	id            INTEGER PRIMARY KEY CHECK (id = 1),
	content       TEXT NOT NULL DEFAULT '',
	updated_at_ms INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS memories (
	id              TEXT PRIMARY KEY,
	scope           TEXT NOT NULL,
	category        TEXT NOT NULL DEFAULT 'fact',
	content         TEXT NOT NULL,
	search_tokens   TEXT NOT NULL,
	importance      REAL NOT NULL DEFAULT 0.5,
	embedding       BLOB,
	embedding_model TEXT NOT NULL DEFAULT '',
	embedding_dim   INTEGER NOT NULL DEFAULT 0,
	source          TEXT NOT NULL DEFAULT '',
	created_at_ms   INTEGER NOT NULL,
	updated_at_ms   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_memories_scope
	ON memories (scope, updated_at_ms DESC);

CREATE VIRTUAL TABLE IF NOT EXISTS memories_fts USING fts5(
	memory_id UNINDEXED,
	scope UNINDEXED,
	search_tokens
);

CREATE TABLE IF NOT EXISTS memory_audit (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	memory_id      TEXT NOT NULL,
	action         TEXT NOT NULL,
	scope          TEXT NOT NULL,
	actor          TEXT NOT NULL DEFAULT '',
	before_content TEXT NOT NULL DEFAULT '',
	after_content  TEXT NOT NULL DEFAULT '',
	created_at_ms  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_memory_audit_created
	ON memory_audit (created_at_ms DESC, id DESC);
`

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("memory: begin migration: %w", err)
	}
	if _, err := tx.ExecContext(ctx, ddl); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("memory: apply migration: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at_ms) VALUES (1, ?)`,
		time.Now().UTC().UnixMilli()); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("memory: record migration: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("memory: commit migration: %w", err)
	}
	return s.migrateIncremental(ctx)
}

// migrateIncremental applies the migrations added after the initial schema.
func (s *Store) migrateIncremental(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, "SELECT coalesce(max(version),0) FROM schema_migrations").Scan(&version); err != nil {
		return fmt.Errorf("memory: read migration version: %w", err)
	}
	if version < 2 {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("memory: begin migration v2: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "ALTER TABLE evidence ADD COLUMN source_text TEXT NOT NULL DEFAULT ''"); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("memory: apply migration v2: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at_ms) VALUES (2, ?)`,
			time.Now().UTC().UnixMilli()); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("memory: record migration v2: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("memory: commit migration v2: %w", err)
		}
	}
	if version < 3 {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("memory: begin migration v3: %w", err)
		}
		// One fact may cite several original messages, so evidence allows
		// multiple rows per memory. evidence_primary keeps the single-row view
		// for listings that show one row per memory.
		if _, err := tx.ExecContext(ctx, `
CREATE TABLE evidence_rebuilt(memory_id TEXT NOT NULL,person TEXT,window TEXT,source_id TEXT,level INTEGER,kind TEXT,other TEXT,confidence REAL,previous TEXT,expires INTEGER DEFAULT 0,pinned INTEGER DEFAULT 0,source_text TEXT NOT NULL DEFAULT '');
INSERT INTO evidence_rebuilt(memory_id,person,window,source_id,level,kind,other,confidence,previous,expires,pinned,source_text)
 SELECT memory_id,person,window,source_id,level,kind,other,confidence,previous,expires,pinned,source_text FROM evidence;
DROP TABLE evidence;
ALTER TABLE evidence_rebuilt RENAME TO evidence;
CREATE INDEX evidence_memory ON evidence(memory_id);
CREATE INDEX evidence_source ON evidence(window,source_id);
CREATE VIEW evidence_primary AS
 SELECT memory_id,min(rowid) AS rowid,person,window,source_id,level,kind,other,confidence,previous,expires,pinned,source_text
 FROM evidence GROUP BY memory_id;
`); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("memory: apply migration v3: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at_ms) VALUES (3, ?)`,
			time.Now().UTC().UnixMilli()); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("memory: record migration v3: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("memory: commit migration v3: %w", err)
		}
	}
	if version < 4 {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("memory: begin migration v4: %w", err)
		}
		// Fold the retired role-named memory scope and category into the
		// administrator-owned names used by the current model.
		if _, err := tx.ExecContext(ctx, `
UPDATE memories SET scope='owner' WHERE scope='admin_private';
UPDATE memories SET category='admin' WHERE category='admin_private';
UPDATE memories_fts SET scope='owner' WHERE scope='admin_private';
UPDATE memory_audit SET scope='owner' WHERE scope='admin_private';
UPDATE evidence SET kind='admin' WHERE kind='admin_private';
`); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("memory: apply migration v4: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at_ms) VALUES (4, ?)`,
			time.Now().UTC().UnixMilli()); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("memory: record migration v4: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("memory: commit migration v4: %w", err)
		}
	}
	return nil
}

func (s *Store) loadVectorCache(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, scope, embedding, embedding_model, embedding_dim
FROM memories
WHERE embedding IS NOT NULL AND length(embedding) > 0`)
	if err != nil {
		return fmt.Errorf("memory: load vector cache: %w", err)
	}
	defer rows.Close()

	cache := make(map[string]cachedVector)
	for rows.Next() {
		var (
			id, scope, model string
			dim              int
			blob             []byte
		)
		if err := rows.Scan(&id, &scope, &blob, &model, &dim); err != nil {
			return fmt.Errorf("memory: scan vector cache: %w", err)
		}
		vec, err := DecodeVector(blob)
		if err != nil {
			s.logger.Warn("skipping corrupt memory embedding", "memory_id", id, "error", err)
			continue
		}
		norm := Normalize(vec)
		if len(norm) == 0 {
			continue
		}
		cache[id] = cachedVector{
			id:      id,
			scope:   scope,
			model:   model,
			dim:     len(norm),
			normVec: norm,
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("memory: iterate vector cache: %w", err)
	}

	s.vecMu.Lock()
	s.vecCache = cache
	s.vecMu.Unlock()
	return nil
}

// GetProfile returns the global profile layer. If unset, returns empty content.
func (s *Store) GetProfile(ctx context.Context) (Profile, error) {
	var p Profile
	var updatedMS int64
	err := s.db.QueryRowContext(ctx, `SELECT content, updated_at_ms FROM memory_profile WHERE id = 1`).
		Scan(&p.Content, &updatedMS)
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, nil
	}
	if err != nil {
		return Profile{}, fmt.Errorf("memory: get profile: %w", err)
	}
	if updatedMS != 0 {
		p.UpdatedAt = time.UnixMilli(updatedMS).UTC()
	}
	return p, nil
}

// UpdateProfile updates the global profile layer (admin only) and writes an audit record.
func (s *Store) UpdateProfile(ctx context.Context, access AccessContext, content, actor string) error {
	if !access.IsAdmin() {
		return ErrScopeForbidden
	}

	nowMS := time.Now().UTC().UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("memory: begin profile update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var prev string
	err = tx.QueryRowContext(ctx, `SELECT content FROM memory_profile WHERE id = 1`).Scan(&prev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("memory: read previous profile: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO memory_profile (id, content, updated_at_ms)
VALUES (1, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	content = excluded.content,
	updated_at_ms = excluded.updated_at_ms`,
		content, nowMS,
	); err != nil {
		return fmt.Errorf("memory: upsert profile: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO memory_audit (memory_id, action, scope, actor, before_content, after_content, created_at_ms)
VALUES ('profile', 'update_profile', 'global', ?, ?, ?, ?)`,
		actor, prev, content, nowMS,
	); err != nil {
		return fmt.Errorf("memory: record profile audit: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("memory: commit profile update: %w", err)
	}
	return nil
}

// Save stores a new atomic memory within an authorized scope. If embedding fails,
// the memory is still saved with FTS5 indexing so chat is never blocked.
func (s *Store) Save(ctx context.Context, access AccessContext, req SaveRequest) (Memory, error) {
	if err := ValidateScope(req.Scope); err != nil {
		return Memory{}, err
	}
	if !access.CanWrite(req.Scope) {
		return Memory{}, ErrScopeForbidden
	}

	content := strings.TrimSpace(req.Content)
	if content == "" {
		return Memory{}, fmt.Errorf("memory: content must not be empty")
	}

	category := strings.TrimSpace(req.Category)
	if category == "" {
		category = "fact"
	}
	importance := req.Importance
	if importance <= 0 {
		importance = 0.5
	} else if importance > 1.0 {
		importance = 1.0
	}

	id, err := newMemoryID()
	if err != nil {
		return Memory{}, fmt.Errorf("memory: generate id: %w", err)
	}

	searchTokens := TokenizeForIndex(content + " " + category)
	now := time.Now().UTC()
	nowMS := now.UnixMilli()

	var (
		blob           []byte
		normVec        []float32
		embeddingModel string
		embeddingDim   int
	)
	if emb := s.getEmbedder(); emb != nil && !access.local {
		vecs, embErr := emb.Embed(ctx, []string{content})
		if embErr != nil {
			s.logger.Warn("memory embedding failed during save; continuing with FTS5 only",
				"scope", req.Scope, "error", embErr)
		} else if len(vecs) == 1 && len(vecs[0]) > 0 {
			normVec = Normalize(vecs[0])
			if len(normVec) > 0 {
				blob = EncodeVector(normVec)
				embeddingModel = emb.Model()
				embeddingDim = len(normVec)
			}
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Memory{}, fmt.Errorf("memory: begin save: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	evidenceRows := req.evidenceRows()
	if len(evidenceRows) > 0 {
		primary := &evidenceRows[0]
		if primary.Previous != "" {
			if access.person == "" || access.person != primary.Person || primary.Source == "" {
				return Memory{}, ErrScopeForbidden
			}
			// Compare and close in one write. Stale edits cannot fork the chain.
			var pinned bool
			err := tx.QueryRowContext(ctx, "SELECT expires FROM evidence WHERE memory_id=?", primary.Previous).Scan(&primary.Expires)
			if errors.Is(err, sql.ErrNoRows) {
				return Memory{}, ErrScopeForbidden
			}
			if err != nil {
				return Memory{}, err
			}
			err = tx.QueryRowContext(ctx, `UPDATE evidence SET expires=?
    WHERE memory_id=? AND person=? AND level=? AND (expires=0 OR expires>?1)
    AND memory_id IN (SELECT id FROM memories WHERE scope=?)
    RETURNING kind,other,pinned`, nowMS, primary.Previous, primary.Person, primary.Level, req.Scope).Scan(&primary.Kind, &primary.Other, &pinned)
			if errors.Is(err, sql.ErrNoRows) {
				return Memory{}, ErrScopeForbidden
			}
			if err != nil {
				return Memory{}, fmt.Errorf("memory: close prior version: %w", err)
			}
			primary.Pinned = primary.Pinned || pinned
			category = primary.Kind
			searchTokens = TokenizeForIndex(content + " " + category)
		}
		for i := range evidenceRows {
			e := &evidenceRows[i]
			if e.Source == "" {
				continue
			}
			res, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO processed VALUES(?)", key(e.Window, e.Source, req.Content))
			if err != nil {
				return Memory{}, err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return Memory{}, ErrScopeForbidden
			}
			var blocked bool
			if err := tx.QueryRowContext(ctx, blockedSourceSQL, e.Window, e.Source).Scan(&blocked); err != nil {
				return Memory{}, err
			}
			if blocked {
				return Memory{}, ErrScopeForbidden
			}
		}
		if primary.Source != "" {
			target, err := checkPreference(ctx, tx, primary, req.Scope, content)
			if err != nil {
				return Memory{}, err
			}
			if target != "" {
				if err := tx.Commit(); err != nil {
					return Memory{}, err
				}
				return Memory{ID: target}, ErrPendingConfirmation
			}
		}
		for i := range evidenceRows {
			e := &evidenceRows[i]
			if _, err := tx.ExecContext(ctx, `INSERT INTO evidence(memory_id,person,window,source_id,level,kind,other,confidence,previous,expires,pinned,source_text) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, id, e.Person, e.Window, e.Source, e.Level, e.Kind, e.Other, e.Confidence, e.Previous, e.Expires, e.Pinned, e.SourceText); err != nil {
				return Memory{}, err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `

INSERT INTO memories (
	id, scope, category, content, search_tokens, importance,
	embedding, embedding_model, embedding_dim, source, created_at_ms, updated_at_ms
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, req.Scope, category, content, searchTokens, importance,
		blob, embeddingModel, embeddingDim, req.Source, nowMS, nowMS,
	); err != nil {
		return Memory{}, fmt.Errorf("memory: insert memory: %w", err)
	}

	if e := req.Evidence; e != nil {
		for _, parent := range e.Parents {
			res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO derivations(parent,child)
 SELECT m.id,? FROM memories m JOIN evidence e ON e.memory_id=m.id
 WHERE m.id=? AND m.scope=? AND e.person=? AND e.source_id<>'' AND e.person=?
 AND NOT(e.window=? AND e.source_id=?)`+versionFilter(false), id, parent, req.Scope, e.Person, access.person, e.Window, e.Source, nowMS)
			if err != nil {
				return Memory{}, err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return Memory{}, ErrScopeForbidden
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO memories_fts (memory_id, scope, search_tokens)
VALUES (?, ?, ?)`,
		id, req.Scope, searchTokens,
	); err != nil {
		return Memory{}, fmt.Errorf("memory: insert memory fts: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO memory_audit (memory_id, action, scope, actor, before_content, after_content, created_at_ms)
VALUES (?, 'save', ?, ?, '', ?, ?)`,
		id, req.Scope, req.Actor, "", nowMS,
	); err != nil {
		return Memory{}, fmt.Errorf("memory: insert memory audit: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return Memory{}, fmt.Errorf("memory: commit save: %w", err)
	}

	if len(normVec) > 0 {
		s.vecMu.Lock()
		s.vecCache[id] = cachedVector{
			id:      id,
			scope:   req.Scope,
			model:   embeddingModel,
			dim:     embeddingDim,
			normVec: normVec,
		}
		s.vecMu.Unlock()
	}

	return Memory{
		ID:             id,
		Scope:          req.Scope,
		Category:       category,
		Content:        content,
		Importance:     importance,
		EmbeddingModel: embeddingModel,
		EmbeddingDim:   embeddingDim,
		Source:         req.Source,
		CreatedAt:      now,
		UpdatedAt:      now,
	}, nil
}

// Forgotten checks a stable source before sending samples to the classifier.
// Save checks again inside its transaction to cover in-flight batches.
func (s *Store) Forgotten(ctx context.Context, window, source string) (bool, error) {
	var blocked bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM forgotten WHERE window=? AND source_id=?)", window, source).Scan(&blocked)
	return blocked, err
}

// Delete erases both directions of the version chain and facts derived from
// the same source. Empty source IDs never link otherwise unrelated facts.
func (s *Store) Delete(ctx context.Context, access AccessContext, id, actor string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `WITH RECURSIVE affected(id) AS (
 SELECT id FROM memories WHERE id=?
 UNION SELECT d.child FROM affected a JOIN derivations d ON d.parent=a.id
 UNION SELECT e.previous FROM affected a JOIN evidence e ON e.memory_id=a.id WHERE e.previous<>''
 UNION SELECT e.memory_id FROM affected a JOIN evidence e ON e.previous=a.id
 UNION SELECT d.memory_id FROM affected a JOIN evidence e ON e.memory_id=a.id
 JOIN evidence d ON d.window=e.window AND d.source_id=e.source_id WHERE e.source_id<>''
 )
 SELECT m.id,m.scope,coalesce(e.person,'') FROM affected a JOIN memories m ON m.id=a.id
 LEFT JOIN evidence e ON e.memory_id=m.id`, id)
	if err != nil {
		return fmt.Errorf("memory: trace versions: %w", err)
	}
	defer rows.Close()
	var ids []string
	var scope string
	for rows.Next() {
		var mid, sc, person string
		if err := rows.Scan(&mid, &sc, &person); err != nil {
			return err
		}
		if mid == id {
			scope = sc
		}
		if !access.CanWrite(sc) || person != "" && person != access.person {
			return ErrScopeForbidden
		}
		ids = append(ids, mid)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(ids) == 0 {
		return ErrNotFound
	}
	for _, mid := range ids {
		for _, q := range []string{
			`INSERT OR REPLACE INTO pending_reset(window,token)
   SELECT window,hex(randomblob(16)) FROM (
   SELECT window FROM evidence WHERE memory_id=?1 AND window NOT LIKE 'webui:%' UNION SELECT window FROM disputes WHERE memory_id=?1 AND window NOT LIKE 'webui:%' UNION SELECT window FROM exposed WHERE memory_id=?1)`,
			`INSERT OR IGNORE INTO forgotten(window,source_id) SELECT window,source_id FROM disputes WHERE memory_id=?`,
			`INSERT OR IGNORE INTO forgotten(window,source_id) SELECT window,source_id FROM evidence WHERE memory_id=? AND source_id<>''`,
			"DELETE FROM memories_fts WHERE memory_id=?",
			"DELETE FROM evidence WHERE memory_id=?",
			"DELETE FROM memories WHERE id=?",
			"DELETE FROM memory_audit WHERE memory_id=?",
		} {
			if _, err := tx.ExecContext(ctx, q, mid); err != nil {
				return fmt.Errorf("memory: erase version: %w", err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO memory_audit(memory_id,action,scope,actor,before_content,after_content,created_at_ms) VALUES (?,'delete',?,?,'','',?)`, id, scope, actor, time.Now().UnixMilli()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.vecMu.Lock()
	for _, mid := range ids {
		delete(s.vecCache, mid)
	}
	s.vecMu.Unlock()
	return nil
}

// Search performs scoped hybrid retrieval (SQLite FTS5 + in-memory cosine
// similarity), automatically degrading to pure FTS5 when embedding is disabled
// or fails.
func (s *Store) Search(ctx context.Context, access AccessContext, req SearchRequest) (SearchResponse, error) {
	limit := req.Limit
	if limit <= 0 {
		limit = 5
	}
	minCosine := req.MinCosine
	if minCosine <= 0 {
		minCosine = 0.25
	}

	allowedScopes, unrestricted := access.AllowedReadScopes(req.Scopes)
	if !unrestricted && len(allowedScopes) == 0 {
		return SearchResponse{Mode: searchModeFTSOnly}, nil
	}
	if strings.TrimSpace(req.Query) == "" {
		return SearchResponse{Mode: searchModeFTSOnly}, nil
	}

	type candidate struct {
		mem      Memory
		hasMem   bool
		ftsScore float64
		vecScore float64
	}
	candidates := make(map[string]*candidate)

	ftsQuery := BuildFTSQuery(req.Query)
	if ftsQuery != "" {
		ftsHits, err := s.queryFTS(ctx, ftsQuery, allowedScopes, unrestricted, limit*4, req.HistoryOnly)
		if err != nil {
			return SearchResponse{}, err
		}
		for _, h := range ftsHits {
			candidates[h.Memory.ID] = &candidate{
				mem:      h.Memory,
				hasMem:   true,
				ftsScore: h.FTSScore,
			}
		}
	}

	mode := searchModeFTSOnly
	if emb := s.getEmbedder(); emb != nil && !access.local && !req.Preview {
		vecs, err := emb.Embed(ctx, []string{req.Query})
		if err != nil {
			s.logger.Warn("memory embedding failed during search; falling back to FTS5", "error", err)
			mode = searchModeFTSFallback
		} else if len(vecs) == 1 {
			qNorm := Normalize(vecs[0])
			if len(qNorm) > 0 {
				mode = searchModeHybrid
				scopeSet := make(map[string]struct{}, len(allowedScopes))
				for _, sc := range allowedScopes {
					scopeSet[sc] = struct{}{}
				}

				s.vecMu.RLock()
				for _, cv := range s.vecCache {
					if cv.model != emb.Model() || cv.dim != len(qNorm) {
						continue
					}
					if !unrestricted {
						if _, ok := scopeSet[cv.scope]; !ok {
							continue
						}
					}
					sim := DotProduct(qNorm, cv.normVec)
					if sim < minCosine {
						continue
					}
					if c, ok := candidates[cv.id]; ok {
						c.vecScore = sim
					} else {
						candidates[cv.id] = &candidate{vecScore: sim}
					}
				}
				s.vecMu.RUnlock()
			}
		}
	}

	if len(candidates) == 0 {
		return SearchResponse{Mode: mode}, nil
	}

	var missingIDs []string
	for id, c := range candidates {
		if !c.hasMem {
			missingIDs = append(missingIDs, id)
		}
	}
	if len(missingIDs) > 0 {
		loaded, err := s.loadMemoriesByIDs(ctx, missingIDs, allowedScopes, unrestricted, req.HistoryOnly)
		if err != nil {
			return SearchResponse{}, err
		}
		for _, m := range loaded {
			if c, ok := candidates[m.ID]; ok {
				c.mem = m
				c.hasMem = true
			}
		}
	}

	hits := make([]SearchHit, 0, len(candidates))
	for _, c := range candidates {
		if !c.hasMem {
			continue
		}
		var score float64
		if mode == searchModeHybrid {
			score = 0.45*c.ftsScore + 0.55*c.vecScore + 0.05*c.mem.Importance
		} else {
			score = 0.95*c.ftsScore + 0.05*c.mem.Importance
		}
		if !req.HistoryOnly {
			score *= c.mem.retention(time.Now())
		}
		hits = append(hits, SearchHit{
			Memory:      c.mem,
			Score:       score,
			FTSScore:    c.ftsScore,
			VectorScore: c.vecScore,
		})
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Memory.UpdatedAt.After(hits[j].Memory.UpdatedAt)
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}

	if !req.Preview {
		if err := s.trackReads(ctx, access.window, hits); err != nil {
			return SearchResponse{}, err
		}
	}
	return SearchResponse{
		Hits: hits,
		Mode: mode,
	}, nil
}

// Recalls and importance stretch the half-life. Old facts keep a relevance floor.
func (m Memory) retention(now time.Time) float64 {
	if m.pinned {
		return 1
	}
	days := math.Max(0, now.Sub(m.UpdatedAt).Hours()/24)
	halfLife := 30 + 90*m.Importance + 15*math.Log2(1+float64(m.reads))
	return 0.25 + 0.75*math.Exp2(-days/halfLife)
}

const recallFields = `coalesce((SELECT pinned FROM evidence WHERE memory_id=m.id),0),
 coalesce((SELECT reads FROM recall_counts WHERE memory_id=m.id),0)`

// Apply validity before ranking and limiting, including vector-only candidates.
func versionFilter(history bool) string {
	predicate := " NOT EXISTS"
	prefix := ` AND NOT EXISTS(SELECT 1 FROM disputes d WHERE d.memory_id=m.id)
 AND NOT EXISTS(WITH RECURSIVE ancestors(id) AS (
 SELECT parent FROM derivations WHERE child=m.id
 UNION SELECT d.parent FROM derivations d JOIN ancestors a ON d.child=a.id)
 SELECT 1 FROM ancestors a JOIN evidence p ON p.memory_id=a.id
 WHERE (p.expires>0 AND p.expires<=unixepoch('subsec')*1000)
 OR EXISTS(SELECT 1 FROM disputes d WHERE d.memory_id=a.id))`
	if history {
		predicate = " EXISTS"
		prefix = ""
	}
	return prefix + " AND" + predicate + " (SELECT 1 FROM evidence e WHERE e.memory_id=m.id AND e.expires>0 AND e.expires<=?)"
}

func (s *Store) queryFTS(ctx context.Context, ftsQuery string, allowedScopes []string, unrestricted bool, limit int, history bool) ([]SearchHit, error) {
	if limit <= 0 {
		limit = 20
	}
	var (
		sqlBuf strings.Builder
		args   []any
	)
	sqlBuf.WriteString(`
SELECT m.id, m.scope, m.category, m.content, m.importance, m.embedding_model,
       m.embedding_dim, m.source, m.created_at_ms, m.updated_at_ms,
       ` + recallFields + `, bm25(memories_fts) AS rank_score
FROM memories_fts
JOIN memories m ON m.id = memories_fts.memory_id
WHERE memories_fts MATCH ?`)
	sqlBuf.WriteString(versionFilter(history))
	args = append(args, ftsQuery, time.Now().UnixMilli())

	if !unrestricted {
		placeholders := make([]string, len(allowedScopes))
		for i, sc := range allowedScopes {
			placeholders[i] = "?"
			args = append(args, sc)
		}
		sqlBuf.WriteString(" AND m.scope IN (" + strings.Join(placeholders, ",") + ")")
	}
	sqlBuf.WriteString(" ORDER BY rank_score ASC LIMIT ?")
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, sqlBuf.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("memory: fts search: %w", err)
	}
	defer rows.Close()

	var out []SearchHit
	for rows.Next() {
		var (
			m            Memory
			createdMS    int64
			updatedMS    int64
			rawBM25Score float64
		)
		if err := rows.Scan(
			&m.ID, &m.Scope, &m.Category, &m.Content, &m.Importance,
			&m.EmbeddingModel, &m.EmbeddingDim, &m.Source, &createdMS, &updatedMS,
			&m.pinned, &m.reads, &rawBM25Score,
		); err != nil {
			return nil, fmt.Errorf("memory: scan fts hit: %w", err)
		}
		m.CreatedAt = time.UnixMilli(createdMS).UTC()
		m.UpdatedAt = time.UnixMilli(updatedMS).UTC()
		out = append(out, SearchHit{
			Memory:   m,
			FTSScore: math.Abs(rawBM25Score) / (1.0 + math.Abs(rawBM25Score)),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: iterate fts hits: %w", err)
	}
	return out, nil
}

func (s *Store) loadMemoriesByIDs(ctx context.Context, ids, allowedScopes []string, unrestricted, history bool) ([]Memory, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	idPlaceholders := make([]string, len(ids))
	args := make([]any, 0, len(ids)+len(allowedScopes))
	for i, id := range ids {
		idPlaceholders[i] = "?"
		args = append(args, id)
	}

	var sqlBuf strings.Builder
	sqlBuf.WriteString(`
SELECT id, scope, category, content, importance, embedding_model,
       embedding_dim, source, created_at_ms, updated_at_ms, ` + recallFields + `
FROM memories m
WHERE id IN (` + strings.Join(idPlaceholders, ",") + `)`)
	sqlBuf.WriteString(versionFilter(history))
	args = append(args, time.Now().UnixMilli())

	if !unrestricted {
		scopePlaceholders := make([]string, len(allowedScopes))
		for i, sc := range allowedScopes {
			scopePlaceholders[i] = "?"
			args = append(args, sc)
		}
		sqlBuf.WriteString(" AND scope IN (" + strings.Join(scopePlaceholders, ",") + ")")
	}

	rows, err := s.db.QueryContext(ctx, sqlBuf.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("memory: load memories by ids: %w", err)
	}
	defer rows.Close()

	var out []Memory
	for rows.Next() {
		var (
			m         Memory
			createdMS int64
			updatedMS int64
		)
		if err := rows.Scan(
			&m.ID, &m.Scope, &m.Category, &m.Content, &m.Importance,
			&m.EmbeddingModel, &m.EmbeddingDim, &m.Source, &createdMS, &updatedMS, &m.pinned, &m.reads,
		); err != nil {
			return nil, fmt.Errorf("memory: scan memory by id: %w", err)
		}
		m.CreatedAt = time.UnixMilli(createdMS).UTC()
		m.UpdatedAt = time.UnixMilli(updatedMS).UTC()
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: iterate memories by id: %w", err)
	}
	return out, nil
}

// ListAudit returns memory change audit entries (admin only).
func (s *Store) ListAudit(ctx context.Context, access AccessContext, limit int) ([]AuditEntry, error) {
	if !access.IsAdmin() {
		return nil, ErrScopeForbidden
	}
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, memory_id, action, scope, actor, before_content, after_content, created_at_ms
FROM memory_audit
ORDER BY created_at_ms DESC, id DESC
LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("memory: list audit: %w", err)
	}
	defer rows.Close()

	var out []AuditEntry
	for rows.Next() {
		var (
			e         AuditEntry
			createdMS int64
		)
		if err := rows.Scan(
			&e.ID, &e.MemoryID, &e.Action, &e.Scope, &e.Actor,
			&e.BeforeContent, &e.AfterContent, &createdMS,
		); err != nil {
			return nil, fmt.Errorf("memory: scan audit: %w", err)
		}
		e.CreatedAt = time.UnixMilli(createdMS).UTC()
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: iterate audit: %w", err)
	}
	return out, nil
}

// Count returns the total number of atomic memories stored.
func (s *Store) Count(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM memories`).Scan(&n); err != nil {
		return 0, fmt.Errorf("memory: count: %w", err)
	}
	return n, nil
}

// Exists reports whether a memory with exact scope and content already exists.
func (s *Store) Exists(ctx context.Context, scope, content string) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM memories WHERE scope = ? AND content = ? LIMIT 1`,
		scope, strings.TrimSpace(content)).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("memory: check exists: %w", err)
	}
	return true, nil
}

// FormatContextBlock formats retrieved memories for prompt injection.
// Returns an empty string when hits is empty (no empty placeholder block).
func FormatContextBlock(hits []SearchHit) string {
	if len(hits) == 0 {
		return ""
	}
	var b strings.Builder
	for i, h := range hits {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(prompt.Fact(h.Memory.Scope, h.Memory.Category, h.Memory.Content))
	}
	return b.String()
}

func newMemoryID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func isMemoryDSN(dsn string) bool {
	lower := strings.ToLower(strings.TrimSpace(dsn))
	return lower == ":memory:" || strings.HasPrefix(lower, "file::memory:") || strings.Contains(lower, "mode=memory")
}
