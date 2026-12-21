package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"runtime"
	"strconv"
	"wechat-agent-daemon/internal/store"
)

// Only application-defined log messages and component names are copied.
// Dynamic fields (including error text, paths and chat IDs) stay out of SQLite.
type incidentHandler struct {
	component string
	queue     chan store.Incident
}

func (h incidentHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelWarn
}
func (h incidentHandler) WithGroup(string) slog.Handler { return h }
func (h incidentHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	for _, a := range attrs {
		if a.Key == "component" {
			h.component = a.Value.String()
		}
	}
	return h
}
func (h incidentHandler) Handle(_ context.Context, r slog.Record) error {
	frame, _ := runtime.CallersFrames([]uintptr{r.PC}).Next()
	i := store.Incident{When: r.Time, Source: "wxagd", Feature: h.component, Category: r.Level.String(), Stage: filepath.Base(frame.File) + ":" + strconv.Itoa(frame.Line), Reason: r.Message}
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "class" {
			i.Outcome = a.Value.String()
		}
		if err, ok := a.Value.Any().(error); ok {
			i.Outcome = store.ErrorClass(err)
		}
		return true
	})
	select {
	case h.queue <- i:
	default:
		slog.Warn("incident queue full")
	}
	return nil
}

// The log producer may hold a SQLite connection. Persist on a separate worker.
func incidentLogger(logger *slog.Logger, s *store.Store) (*slog.Logger, func()) {
	h := incidentHandler{"daemon", make(chan store.Incident, 512)}
	done, stop := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case i := <-h.queue:
				s.RecordIncident(i)
			case <-stop:
				for n := len(h.queue); n > 0; n-- {
					s.RecordIncident(<-h.queue)
				}
				return
			}
		}
	}()
	return slog.New(slog.NewMultiHandler(logger.Handler(), h)), func() { close(stop); <-done }
}
