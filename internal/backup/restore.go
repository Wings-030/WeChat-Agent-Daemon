package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"wechat-agent-daemon/internal/config"
)

// Restore runs offline only. Rollback journals allow SQLite to commit changes
// to both attached databases atomically via its super-journal.
func (m *Manager) Restore(ctx context.Context, id string) error {
	if err := m.Verify(ctx, id); err != nil {
		return err
	}
	current, err := config.Load(m.Paths[2])
	if err != nil {
		return err
	}
	saved, err := config.Load(filepath.Join(m.Root, id, names[2]))
	if err != nil {
		return err
	}
	if current.Channels.Native.AccountID != saved.Channels.Native.AccountID || current.Channels.WeixinOC.BotID != saved.Channels.WeixinOC.BotID ||
		current.Admins.MemoryOwner != saved.Admins.MemoryOwner || !slices.Equal(current.Admins.NativeIDs, saved.Admins.NativeIDs) || !slices.Equal(current.Admins.WeixinOCIDs, saved.Admins.WeixinOCIDs) {
		return errors.New("snapshot belongs to a different channel or administrator binding")
	}
	for _, p := range m.Paths[:2] {
		if _, err := os.Stat(p); err != nil {
			return err
		}
	}
	db, err := sql.Open("sqlite", m.Paths[0])
	if err != nil {
		return err
	}
	defer db.Close()
	c, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	dir := filepath.Join(m.Root, id)
	for _, a := range [][2]string{{"mem", m.Paths[1]}, {"oldcore", filepath.Join(dir, names[0])}, {"oldmem", filepath.Join(dir, names[1])}} {
		if _, err = c.ExecContext(ctx, "ATTACH DATABASE ? AS "+a[0], a[1]); err != nil {
			return err
		}
	}
	for _, schema := range []string{"main", "mem"} {
		var mode string
		if err = c.QueryRowContext(ctx, "PRAGMA "+schema+".journal_mode=DELETE").Scan(&mode); err != nil || mode != "delete" {
			return errors.New("stop all daemon connections before restore")
		}
		if _, err = c.ExecContext(ctx, "PRAGMA "+schema+".synchronous=FULL"); err != nil {
			return err
		}
	}
	tx, err := c.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Fail closed even for legacy deletes without a source tombstone.
	for _, q := range []string{
		"SELECT channel,chat_id,reset_id FROM main.chat_progress WHERE reset_id>0 EXCEPT SELECT channel,chat_id,reset_id FROM oldcore.chat_progress",
		"SELECT * FROM mem.forgotten EXCEPT SELECT * FROM oldmem.forgotten",
		"SELECT memory_id,created_at_ms FROM mem.memory_audit WHERE action='restrict' EXCEPT SELECT memory_id,created_at_ms FROM oldmem.memory_audit WHERE action='restrict'",
		"SELECT memory_id FROM mem.memory_audit WHERE action='delete' EXCEPT SELECT memory_id FROM oldmem.memory_audit WHERE action='delete'",
		"SELECT channel,chat_id,message_id FROM main.chat_logs WHERE recalled=1 EXCEPT SELECT channel,chat_id,message_id FROM oldcore.chat_logs WHERE recalled=1",
		"SELECT * FROM mem.memory_profile EXCEPT SELECT * FROM oldmem.memory_profile",
		"SELECT version FROM main.schema_migrations EXCEPT SELECT version FROM oldcore.schema_migrations",
		"SELECT version FROM oldcore.schema_migrations EXCEPT SELECT version FROM main.schema_migrations",
		"SELECT version FROM mem.schema_migrations EXCEPT SELECT version FROM oldmem.schema_migrations",
		"SELECT version FROM oldmem.schema_migrations EXCEPT SELECT version FROM mem.schema_migrations",
	} {
		var unsafe bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS("+q+")").Scan(&unsafe); err != nil {
			return err
		}
		if unsafe {
			return errors.New("snapshot predates erasure or recall, or has incompatible schema/profile")
		}
	}
	for _, pair := range []struct {
		dst, src string
		tables   []string
	}{
		{"main", "oldcore", []string{"schedules", "schedule_runs", "chat_logs", "chat_progress", "learning"}},
		{"mem", "oldmem", []string{"memories", "memories_fts", "identities", "evidence", "processed", "derivations", "disputes", "exposed", "recall_counts"}},
	} {
		for _, t := range pair.tables {
			target := pair.dst + "." + t
			if _, err = tx.ExecContext(ctx, "DELETE FROM "+target+"; INSERT INTO "+target+" SELECT * FROM "+pair.src+"."+t); err != nil {
				return fmt.Errorf("restore %s: %w", t, err)
			}
		}
	}
	// Never rewind the live channel cursor, reuse a session or replay a claimed task.
	for _, t := range []string{"channel_cursors", "inbound_dedupe", "channel_context_tokens", "message_aliases", "voice_daily", "voice_cooldown", "recall_resets"} {
		if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO main."+t+" SELECT * FROM oldcore."+t); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM main.chat_sessions;
 UPDATE main.schedules SET paused=1;
 INSERT OR IGNORE INTO mem.forgotten SELECT * FROM oldmem.forgotten;
 INSERT OR IGNORE INTO mem.pending_reset SELECT * FROM oldmem.pending_reset;
 INSERT INTO mem.memory_audit(memory_id,action,scope,actor,created_at_ms) VALUES('','restore','host','offline',unixepoch('subsec')*1000);`); err != nil {
		return err
	}
	for _, schema := range []string{"main", "mem"} {
		var n int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM pragma_foreign_key_check(NULL,?)", schema).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return errors.New("restore failed foreign key check")
		}
	}
	return tx.Commit()
}
