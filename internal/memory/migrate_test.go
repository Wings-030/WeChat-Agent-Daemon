package memory

import "testing"

// 旧版本的库在 schema_migrations 里只记录 v1。Open 必须仍然补跑增量迁移，
// 而不是在检查到 v1 后直接返回。
func TestMigrateIncrementalRunsAfterV1Exists(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.db.Exec("DELETE FROM schema_migrations WHERE version>1"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("DROP VIEW IF EXISTS evidence_primary"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("ALTER TABLE evidence DROP COLUMN source_text"); err != nil {
		t.Fatal(err)
	}
	if err = s.migrateIncremental(ctx); err != nil {
		t.Fatal(err)
	}
	var version int
	if err = s.db.QueryRowContext(ctx, "SELECT coalesce(max(version),0) FROM schema_migrations").Scan(&version); err != nil || version != 4 {
		t.Fatalf("expected schema version 4, got %d %v", version, err)
	}
	cols := map[string]bool{}
	rows, err := s.db.QueryContext(ctx, "SELECT name FROM pragma_table_info('evidence')")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		cols[name] = true
	}
	if !cols["source_text"] {
		t.Fatal("source_text column missing after incremental migration")
	}
	var exists int
	if err = s.db.QueryRowContext(ctx, "SELECT 1 FROM sqlite_master WHERE type='view' AND name='evidence_primary'").Scan(&exists); err != nil || exists != 1 {
		t.Fatalf("evidence_primary view missing: %d %v", exists, err)
	}
}

func TestMigrateRenamesRetiredOwnerValues(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.db.Exec(`
DELETE FROM schema_migrations WHERE version=4;
INSERT INTO memories(id,scope,category,content,search_tokens,created_at_ms,updated_at_ms)
VALUES('old-scope','admin_private','admin_private','legacy fact','legacy',1,1);
INSERT INTO memories_fts(memory_id,scope,search_tokens) VALUES('old-scope','admin_private','legacy');
INSERT INTO evidence(memory_id,person,window,source_id,level,kind,other,confidence,previous,expires,pinned,source_text)
VALUES('old-scope','owner','w','s',4,'admin_private','',1,'',0,0,'legacy');
INSERT INTO memory_audit(memory_id,action,scope,actor,before_content,after_content,created_at_ms)
VALUES('old-scope','save','admin_private','owner','','legacy',1);
`); err != nil {
		t.Fatal(err)
	}
	if err = s.migrateIncremental(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ query, want string }{
		{`SELECT scope || '/' || category FROM memories WHERE id='old-scope'`, "owner/admin"},
		{`SELECT scope FROM memories_fts WHERE memory_id='old-scope'`, "owner"},
		{`SELECT kind FROM evidence WHERE memory_id='old-scope'`, "admin"},
		{`SELECT scope FROM memory_audit WHERE memory_id='old-scope'`, "owner"},
	} {
		var got string
		if err = s.db.QueryRowContext(ctx, tc.query).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Fatalf("migrated value %q, want %q from %s", got, tc.want, tc.query)
		}
	}
}
