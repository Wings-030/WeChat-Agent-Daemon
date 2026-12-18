package backup

import (
	"os"
	"path/filepath"
	"testing"
	"time"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/scheduler"
	"wechat-agent-daemon/internal/store"
)

func fixture(t *testing.T) *Manager {
	t.Helper()
	d := t.TempDir()
	m := &Manager{Root: filepath.Join(d, "backups"), Paths: [3]string{filepath.Join(d, "a.db"), filepath.Join(d, "b.db"), filepath.Join(d, "config.yaml")}}
	if err := os.WriteFile(m.Paths[2], []byte("daemon: {}"), 0600); err != nil {
		t.Fatal(err)
	}
	return m
}
func TestSnapshot(t *testing.T) {
	m := fixture(t)
	ctx := t.Context()
	a, err := store.Open(ctx, m.Paths[0])
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := memory.Open(ctx, m.Paths[1], memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	id, err := m.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Verify(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err = m.Verify(ctx, "../"); err == nil {
		t.Fatal("traversal")
	}
	list, err := m.List()
	if err != nil || len(list) != 1 || list[0].Bytes <= 0 {
		t.Fatal(list, err)
	}
	if err = os.WriteFile(filepath.Join(m.Root, id, names[0]), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if m.Verify(ctx, id) == nil {
		t.Fatal("corrupt copy")
	}
}

func TestRestore(t *testing.T) {
	m := fixture(t)
	ctx := t.Context()
	a, err := store.Open(ctx, m.Paths[0])
	if err != nil {
		t.Fatal(err)
	}
	b, err := memory.Open(ctx, m.Paths[1], memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err = a.CreateTask(ctx, scheduler.Target{Channel: "native", Chat: "dm"}, "hello", now.Add(time.Hour).Format(time.RFC3339), "", now); err != nil {
		t.Fatal(err)
	}
	who := memory.Audience{Person: "owner", Window: "dm", Admin: true, Source: "msg"}
	fact, err := b.Remember(ctx, who, "测试记忆")
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	who.Source = "msg2"
	if _, err = b.Remember(ctx, who, "另一条"); err != nil {
		t.Fatal(err)
	}
	a.Close()
	b.Close()
	if err = os.WriteFile(m.Paths[2], []byte("admins:\n  native_ids: [other]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if m.Restore(ctx, id) == nil {
		t.Fatal("changed binding accepted")
	}
	if err = os.WriteFile(m.Paths[2], []byte("daemon: {}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = m.Restore(ctx, id); err != nil {
		t.Fatal(err)
	}
	a, err = store.Open(ctx, m.Paths[0])
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := a.TaskPage(ctx, 0)
	if err != nil || len(tasks) != 1 || !tasks[0].Paused {
		t.Fatal(tasks, err)
	}
	a.Close()
	b, err = memory.Open(ctx, m.Paths[1], memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := b.Export(ctx, "owner")
	if err != nil || len(data) != 1 {
		t.Fatal(data, err)
	}
	if err = b.Delete(ctx, who.Access(), fact.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	b.Close()
	if m.Restore(ctx, id) == nil {
		t.Fatal("resurrected erased fact")
	}
}

func TestCreateFailure(t *testing.T) {
	m := fixture(t)
	if _, err := m.Create(t.Context()); err == nil || m.LastFailure() == nil || m.LastFailure().Reason == "" {
		t.Fatal("missing failure")
	}
	if items, err := m.List(); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
}
