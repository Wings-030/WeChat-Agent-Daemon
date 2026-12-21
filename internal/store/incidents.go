package store

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"regexp"
	"time"
)

// Incident carries diagnostic metadata only. Never pass raw errors, requests,
// prompts, command lines or tool arguments.
type Incident struct {
	When                                            time.Time
	Feature, Model, Category, Stage, Reason, Source string
	Tool, Kind, Stop, Trace, Outcome                string
	DurationMS                                      int64
	Code                                            int
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9_./:-]{1,96}$`)

func safeID(s string) string {
	if s == "" || identifier.MatchString(s) {
		return s
	}
	return "redacted"
}

func ErrorClass(err error) string {
	var n net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return "timeout"
	case errors.Is(err, os.ErrPermission):
		return "permission_denied"
	case errors.Is(err, os.ErrNotExist):
		return "not_found"
	case errors.As(err, &n):
		if n.Timeout() {
			return "timeout"
		}
		return "network_error"
	}
	return "operation_failed"
}

// SetIncidentRedactor installs the live secret registry before starting workers.
func (s *Store) SetIncidentRedactor(redact func(string) string) { s.redactIncident = redact }

func (s *Store) RecordIncident(i Incident) {
	if s == nil {
		return
	}
	if i.When.IsZero() {
		i.When = time.Now().UTC()
	}
	i.Tool, i.Kind, i.Model, i.Stop = safeID(i.Tool), safeID(i.Kind), safeID(i.Model), safeID(i.Stop)
	if redact := s.redactIncident; redact != nil {
		for _, field := range []*string{&i.Feature, &i.Model, &i.Tool, &i.Kind, &i.Reason, &i.Stop, &i.Stage, &i.Outcome, &i.Trace} {
			if *field != "" {
				*field = redact(*field)
			}
		}
	}
	b, err := json.Marshal(i)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err == nil {
		_, err = s.db.ExecContext(ctx, "INSERT INTO incidents(at,feature,model,category,payload) VALUES(?,?,?,?,?)", i.When.UnixMilli(), i.Feature, i.Model, i.Category, string(b))
	}
	if err != nil {
		slog.Warn("incident persistence failed")
	}
}

func (s *Store) PruneIncidents(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM incidents WHERE at < ? OR id <= (SELECT id FROM incidents ORDER BY id DESC LIMIT 1 OFFSET 10000)", now.Add(-30*24*time.Hour).UnixMilli())
	return err
}

func (s *Store) Incidents(ctx context.Context, since int64, feature, model, category string) ([]Incident, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT payload FROM incidents WHERE at>=? AND (?='' OR feature=?) AND (?='' OR model=?) AND (?='' OR category=?) ORDER BY at DESC,id DESC LIMIT 100`, since, feature, feature, model, model, category, category)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Incident
	for rows.Next() {
		var raw string
		var i Incident
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &i); err != nil {
			return nil, err
		}
		list = append(list, i)
	}
	return list, rows.Err()
}

func (s *Store) IncidentFilters(ctx context.Context) (map[string][]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT 'feature',feature FROM incidents UNION SELECT 'model',model FROM incidents WHERE model<>'' UNION SELECT 'category',category FROM incidents ORDER BY 1,2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = append(out[k], v)
	}
	return out, rows.Err()
}
