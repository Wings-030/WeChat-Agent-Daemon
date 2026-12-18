// Package backup snapshots durable daemon state. Only metadata leaves the host.
package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	_ "modernc.org/sqlite"
	"os"
	"path/filepath"
	"sort"
	"sync/atomic"
	"time"
)

const layout = "20060102T150405.000000000Z"

var names = [3]string{"core.db", "memory.db", "config.yaml"}

type Manager struct {
	Root    string
	Paths   [3]string
	busy    atomic.Bool
	failure atomic.Pointer[Failure]
}
type Failure struct {
	At     time.Time
	Reason string
}

func (m *Manager) LastFailure() *Failure { return m.failure.Load() }
func (m *Manager) recordFailure(err error) {
	reason := "无法创建或校验快照，请检查数据库、配置和磁盘空间"
	switch {
	case errors.Is(err, os.ErrPermission):
		reason = "没有文件读写权限"
	case errors.Is(err, os.ErrNotExist):
		reason = "缺少备份源文件或快照文件"
	case errors.Is(err, context.DeadlineExceeded):
		reason = "备份超时"
	}
	m.failure.Store(&Failure{time.Now(), reason})
}

type Info struct {
	Created time.Time
	ID      string
	Bytes   int64
}

func (m *Manager) List() ([]Info, error) {
	entries, err := os.ReadDir(m.Root)
	out := []Info{}
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		created, err := time.Parse(layout, e.Name())
		if err != nil {
			continue
		}
		i := Info{ID: e.Name(), Created: created}
		for _, file := range names {
			stat, err := os.Stat(filepath.Join(m.Root, i.ID, file))
			if err != nil {
				return nil, err
			}
			i.Bytes += stat.Size()
		}
		out = append(out, i)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

func digest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}
func check(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer db.Close()
	var result string
	if err = db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return errors.New("invalid sqlite snapshot")
	}
	return nil
}
func (m *Manager) Verify(ctx context.Context, id string) error {
	t, err := time.Parse(layout, id)
	if err != nil || t.Format(layout) != id {
		return errors.New("invalid snapshot ID")
	}
	dir := filepath.Join(m.Root, id)
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return err
	}
	var hashes [3]string
	if err = json.Unmarshal(b, &hashes); err != nil {
		return err
	}
	for i, name := range names {
		path := filepath.Join(dir, name)
		got, err := digest(path)
		if err != nil || got != hashes[i] {
			return errors.New("snapshot checksum mismatch")
		}
		if i < 2 {
			if err = check(ctx, path); err != nil {
				return err
			}
		}
	}
	return nil
}

// Fence both WAL writers before reading either database on separate connections.
func (m *Manager) capture(ctx context.Context, dir string) error {
	var dbs [2]*sql.DB
	for i, path := range m.Paths[:2] {
		if _, err := os.Stat(path); err != nil {
			return err
		}
		db, err := sql.Open("sqlite", path)
		if err != nil {
			return err
		}
		defer db.Close()
		dbs[i] = db
		lock, err := db.Conn(ctx)
		if err != nil {
			return err
		}
		defer lock.Close()
		if _, err = lock.ExecContext(ctx, "PRAGMA busy_timeout=2000; BEGIN IMMEDIATE"); err != nil {
			return err
		}
		defer lock.ExecContext(context.Background(), "ROLLBACK")
	}
	for i, db := range dbs {
		path := filepath.Join(dir, names[i])
		if _, err := db.ExecContext(ctx, "VACUUM INTO ?", path); err != nil {
			return err
		}
		if err := os.Chmod(path, 0600); err != nil {
			return err
		}
	}
	b, err := os.ReadFile(m.Paths[2])
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, names[2]), b, 0600)
}

func (m *Manager) Create(ctx context.Context) (id string, err error) {
	defer func() {
		if err != nil {
			m.recordFailure(err)
		}
	}()
	if !m.busy.CompareAndSwap(false, true) {
		return "", errors.New("snapshot in progress")
	}
	defer m.busy.Store(false)
	if err := os.MkdirAll(m.Root, 0700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(m.Root, ".partial-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	limited, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err = m.capture(limited, dir); err != nil {
		return "", err
	}
	var sums [3]string
	for i, n := range names {
		path := filepath.Join(dir, n)
		if i < 2 {
			if err = check(ctx, path); err != nil {
				return "", err
			}
		}
		if sums[i], err = digest(path); err != nil {
			return "", err
		}
	}
	data, err := json.Marshal(sums)
	if err != nil {
		return "", err
	}
	if err = os.WriteFile(filepath.Join(dir, "manifest.json"), data, 0600); err != nil {
		return "", err
	}
	id = time.Now().UTC().Format(layout)
	if err = os.Rename(dir, filepath.Join(m.Root, id)); err != nil {
		return "", err
	}
	list, err := m.List()
	if err != nil {
		return id, err
	}
	for i, item := range list {
		if i >= 7 && item.ID != id {
			old := filepath.Join(m.Root, item.ID)
			if _, err = os.Stat(filepath.Join(old, "manifest.json")); err != nil {
				continue
			}
			if err = os.RemoveAll(old); err != nil {
				return id, err
			}
		}
	}
	return id, nil
}

func (m *Manager) Due(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		return nil
	}
	list, err := m.List()
	if err != nil {
		m.recordFailure(err)
		return err
	}
	if len(list) > 0 {
		last, err := time.Parse(layout, list[0].ID)
		if err != nil {
			return err
		}
		if time.Since(last) < interval {
			return nil
		}
	}
	_, err = m.Create(ctx)
	return err
}

func (m *Manager) Sizes() [2]int64 {
	var result [2]int64
	for i, p := range m.Paths[:2] {
		for _, suffix := range []string{"", "-wal"} {
			if st, err := os.Stat(p + suffix); err == nil {
				result[i] += st.Size()
			}
		}
	}
	return result
}
