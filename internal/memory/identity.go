package memory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type Identity struct{ Channel, Account, User string }

func key(parts ...string) string {
	data, _ := json.Marshal(parts)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
func (i Identity) ID() string {
	if i.Channel == "" || i.Account == "" || strings.TrimSpace(i.User) == "" || strings.HasSuffix(i.User, "@chatroom") {
		return ""
	}
	return key(i.Channel, i.Account, i.User)
}

// Pair only explicitly verified endpoints. Rebinding either endpoint changes the pair.
func (i Identity) Person(native, oc Identity) string {
	id := i.ID()
	if native.ID() != "" && oc.ID() != "" && (id == native.ID() || id == oc.ID()) {
		return key("owner", native.ID(), oc.ID())
	}
	return id
}

func (s *Store) Observe(ctx context.Context, i Identity, person, chat, alias string) error {
	if i.ID() == "" || person == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO identities VALUES(?,?,?,?,?,?,?)
ON CONFLICT(channel,account,user,chat,alias) DO UPDATE SET person=excluded.person,seen=excluded.seen`, i.Channel, i.Account, i.User, chat, alias, person, time.Now().UnixMilli())
	return err
}

// Legacy scopes lack account and audience evidence. Keep their original data
// for review but exclude them from automatic recall, including cached vectors.
func (s *Store) migrateAudience(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var done bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=2)").Scan(&done); err != nil || done {
		return err
	}
	_, err = tx.ExecContext(ctx, `
CREATE TABLE legacy_scopes AS SELECT id,scope FROM memories;
UPDATE memories SET scope='review:'||id;
UPDATE memories_fts SET scope='review:'||memory_id;
CREATE TABLE legacy_profile AS SELECT * FROM memory_profile;
DELETE FROM memory_profile;
CREATE TABLE evidence(memory_id TEXT PRIMARY KEY,person TEXT,window TEXT,source_id TEXT,level INTEGER,kind TEXT,other TEXT,confidence REAL,previous TEXT,expires INTEGER DEFAULT 0,pinned INTEGER DEFAULT 0);
CREATE INDEX evidence_source ON evidence(window,source_id);
CREATE TABLE forgotten(window TEXT,source_id TEXT,PRIMARY KEY(window,source_id));
CREATE TABLE processed(batch TEXT PRIMARY KEY);
INSERT INTO schema_migrations VALUES(2,unixepoch()*1000);`)
	if err != nil {
		return err
	}
	return tx.Commit()
}
