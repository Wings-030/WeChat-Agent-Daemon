package agy

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/usage"
)

// The export does not contain turn IDs. Only consider bytes appended during
// this prompt; never replay an old session's entire history on first use.
type transcriptWindow struct {
	root   string
	before os.FileInfo
	cursor usage.Cursor
}

const transcriptName = ".system_generated/logs/transcript_full.jsonl"

func (a *Adapter) startUsage(cfg *config.Config, m *measurement) *transcriptWindow {
	sid := m.turn.Session
	if a.sink == nil || !cfg.Usage.Enabled || !cfg.Usage.StepDetails || !isSafeSessionID(sid) || !filepath.IsLocal(sid) {
		return nil
	}
	w := &transcriptWindow{root: filepath.Join(cfg.Runtime.Agy.GeminiDir, cfg.Runtime.Agy.AppDataDir, "brain", sid)}
	f, err := os.OpenInRoot(w.root, transcriptName)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err == nil {
		defer f.Close()
		w.before, err = f.Stat()
		if err != nil || !w.before.Mode().IsRegular() {
			return nil
		}
		w.cursor.Offset = w.before.Size()
	}
	w.cursor.LastStep = -1
	if m.reused && a.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if c, e := a.store.UsageCursor(ctx, a.Name(), sid); e == nil && c.Offset <= w.cursor.Offset {
			w.cursor.LastStep = c.LastStep
			w.cursor.Generation = c.Generation
		} else if e == nil {
			w.cursor.Generation = rand.Text()
		}
	}
	return w
}

func (w *transcriptWindow) collect(m *measurement) {
	if w == nil {
		return
	}
	t := &m.turn
	f, err := os.OpenInRoot(w.root, transcriptName)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	size := info.Size() - w.cursor.Offset
	if size == 0 {
		return
	}
	// An export can be replaced during compaction. Do not attribute the new
	// file's old messages to this turn.
	if size < 0 || size > 8<<20 || (w.before != nil && !os.SameFile(w.before, info)) {
		m.incomplete = true
		return
	}
	reader := bufio.NewReaderSize(io.NewSectionReader(f, w.cursor.Offset, size), 32<<10)
	deadline := time.Now().Add(80 * time.Millisecond)
	var inputs int
	for {
		line, e := reader.ReadBytes('\n')
		if e == io.EOF && len(line) == 0 {
			break
		}
		if e != nil || time.Now().After(deadline) || len(t.Steps) >= 512 {
			m.incomplete = true
			break
		}
		w.cursor.Offset += int64(len(line))
		var r struct {
			Type, Status, Model string
			Index               *int64 `json:"step_index"`
			Input               *int64 `json:"input_tokens"`
			Output              *int64 `json:"output_tokens"`
			Read                *int64 `json:"cache_read_tokens"`
			Write               *int64 `json:"cache_write_tokens"`
		}
		if json.Unmarshal(line, &r) != nil {
			m.incomplete = true
			continue
		}
		if r.Type == "USER_INPUT" {
			inputs++
			if inputs > 1 || len(t.Steps) > 0 {
				t.Steps = nil
				m.incomplete = true
				return
			}
		}
		if r.Type != "PLANNER_RESPONSE" || r.Status != "DONE" {
			continue
		}
		if r.Index == nil || *r.Index < 0 || len(r.Model) > 256 {
			m.incomplete = true
			continue
		}
		if *r.Index <= w.cursor.LastStep {
			continue
		}
		w.cursor.LastStep = *r.Index
		step := usage.Step{Index: *r.Index, Model: r.Model, Counts: usage.Counts{Input: r.Input, Output: r.Output, Read: r.Read, Write: r.Write}}
		if !step.Valid() {
			m.incomplete = true
			continue
		}
		if r.Input != nil && r.Output != nil {
			n := *r.Input + *r.Output
			if r.Read != nil {
				n += *r.Read
			}
			if r.Write != nil {
				n += *r.Write
			}
			step.Total = &n
		} else {
			m.incomplete = true
		}
		t.Steps = append(t.Steps, step)
	}
	t.Cursor = &w.cursor
}

// Reconcile alternative observations of one turn. Never add ACP and
// transcript totals. Missing cache fields stay nullable, even on a match.
func (m *measurement) reconcile(t *usage.Turn) {
	if m.incomplete {
		t.Quality = "partial"
		return
	}
	if len(t.Steps) == 0 {
		return
	}
	sum := usage.Counts{Input: new(int64), Output: new(int64), Read: new(int64), Write: new(int64), Total: new(int64)}
	add := func(dst **int64, v *int64) {
		if v == nil {
			*dst = nil
		} else if *dst != nil {
			**dst += *v
		}
	}
	for _, s := range t.Steps {
		add(&sum.Input, s.Input)
		add(&sum.Output, s.Output)
		add(&sum.Read, s.Read)
		add(&sum.Write, s.Write)
		add(&sum.Total, s.Total)
	}
	t.StepTotal = sum.Total
	if sum.Total == nil {
		t.Quality = "partial"
		return
	}
	if t.Reported == nil {
		t.Counts = sum
		t.Source = "transcript"
		t.Quality = "derived"
		if sum.Read == nil || sum.Write == nil {
			t.Quality = "partial"
		}
		return
	}
	t.Source = "both"
	if *t.Reported != *sum.Total {
		t.Quality = "mismatch"
		return
	}
	t.Quality = "matched"
	t.Counts = sum
	if sum.Read == nil {
		t.Read = m.usage.Read
	}
	if sum.Write == nil {
		t.Write = m.usage.Write
	}
}
