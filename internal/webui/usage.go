package webui

import (
	"context"
	"encoding/csv"
	"net/http"
	"strconv"
	"strings"
	"time"

	"wechat-agent-daemon/internal/store"
)

// Use inclusive calendar dates in the daemon's scheduling timezone. Daily
// archives cannot be reinterpreted as arbitrary browser-local time ranges.
func usageQuery(r *http.Request, now time.Time) (store.UsageFilter, bool) {
	v := r.URL.Query()
	q := store.UsageFilter{Channel: v.Get("channel"), Account: v.Get("account"), Chat: v.Get("chat_id"), ChatType: v.Get("chat_type"), Task: v.Get("task_id"), Model: v.Get("model"), Mode: v.Get("session_mode"), Purpose: v.Get("purpose"), Status: v.Get("status"), Limit: 30}
	for _, list := range v {
		if len(list) != 1 || len(list[0]) > 512 {
			return q, false
		}
	}
	date := func(key string, fallback time.Time) (time.Time, error) {
		raw := v.Get(key)
		if raw == "" {
			raw = fallback.Format(time.DateOnly)
		}
		return time.ParseInLocation(time.DateOnly, raw, time.Local)
	}
	from, e := date("from", now.AddDate(0, 0, -6))
	to, e2 := date("to", now)
	if e != nil || e2 != nil || from.After(to) || to.After(from.AddDate(10, 0, 0)) {
		return q, false
	}
	q.From, q.To = from.UnixMilli(), to.AddDate(0, 0, 1).UnixMilli()
	if v.Has("limit") {
		q.Limit, e = strconv.Atoi(v.Get("limit"))
		if e != nil || q.Limit < 1 || q.Limit > 100 {
			return q, false
		}
	}
	if v.Has("cursor") {
		q.Before, e = strconv.ParseInt(v.Get("cursor"), 10, 64)
		if e != nil || q.Before <= 0 {
			return q, false
		}
	}
	return q, true
}

func (s *Server) usage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		writeJSONError(w, 405, "不支持的请求方式")
		return
	}
	fail := func() { writeJSONError(w, 503, "用量统计暂不可用") }
	if s.store == nil {
		fail()
		return
	}
	now := time.Now()
	q, ok := usageQuery(r, now)
	invalid := func() { writeJSONError(w, 400, "无效的统计条件") }
	if !ok {
		invalid()
		return
	}
	op := strings.TrimPrefix(r.URL.Path, "/api/usage/")
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	v := r.URL.Query()
	if strings.HasPrefix(op, "turns/") {
		id := strings.TrimPrefix(op, "turns/")
		if len(id) > 128 || id == "" || strings.Contains(id, "/") {
			invalid()
			return
		}
		rows, err := s.store.UsageTurns(ctx, q, id)
		if err != nil {
			fail()
			return
		}
		if len(rows) == 0 {
			writeJSONError(w, 404, "未找到调用记录")
			return
		}
		writeJSON(w, 200, rows[0])
		return
	}
	group := "summary"
	switch op {
	case "summary":
	case "trend":
		group = v.Get("granularity")
		if group == "" {
			group = "day"
		}
		if group != "day" && group != "month" && group != "hour" {
			invalid()
			return
		}
		if group == "hour" {
			days := 90
			if s.cfgMgr != nil {
				days = s.cfgMgr.Get().Usage.DetailDays
			}
			if q.To-q.From > 32*24*3600000 || time.UnixMilli(q.From).Format(time.DateOnly) < now.AddDate(0, 0, -days).Format(time.DateOnly) {
				invalid()
				return
			}
		}
	case "heatmap":
		group = "day"
	case "breakdown":
		group = v.Get("group_by")
		switch group {
		case "model", "purpose", "task", "chat", "account", "mode", "channel", "status":
		default:
			invalid()
			return
		}
	case "turns":
		q.Limit++
		rows, err := s.store.UsageTurns(ctx, q, "")
		if err != nil {
			fail()
			return
		}
		var next int64
		if len(rows) == q.Limit {
			rows = rows[:len(rows)-1]
			next = rows[len(rows)-1].Seq
		}
		writeJSON(w, 200, map[string]any{"rows": rows, "next": next})
		return
	case "export":
		s.exportUsage(ctx, w, q)
		return
	default:
		http.NotFound(w, r)
		return
	}
	rows, err := s.store.UsageStats(ctx, q, group)
	if err != nil {
		fail()
		return
	}
	response := map[string]any{"rows": rows, "today": now.Format(time.DateOnly), "timezone": time.Local.String(), "offset": now.Format("-07:00")}
	if s.cfgMgr != nil {
		response["settings"] = s.cfgMgr.Get().Usage
	}
	writeJSON(w, 200, response)
}

func safeCell(s string) string {
	if strings.TrimLeft(s, " \t\r\n") != s || strings.ContainsAny(firstRune(s), "=+-@＝＋－＠") {
		return "'" + s
	}
	return s
}
func firstRune(s string) string {
	for _, r := range s {
		return string(r)
	}
	return ""
}

func (s *Server) exportUsage(ctx context.Context, w http.ResponseWriter, q store.UsageFilter) {
	q.Limit = 500
	q.Before = 0
	num := func(n *int64) string {
		if n == nil {
			return ""
		}
		return strconv.FormatInt(*n, 10)
	}
	out := csv.NewWriter(w)
	for {
		rows, err := s.store.UsageTurns(ctx, q, "")
		if err != nil {
			if q.Before == 0 {
				writeJSONError(w, 503, "用量统计暂不可用")
			} else {
				panic(http.ErrAbortHandler)
			}
			return
		}
		if q.Before == 0 {
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			w.Header().Set("Content-Disposition", `attachment; filename="wxagd-usage.csv"`)
			_ = out.Write([]string{"started", "trace", "engine", "model", "purpose", "channel", "account", "chat", "task", "mode", "reused", "status", "elapsed_ms", "tools", "steps", "input", "output", "cache_read", "cache_write", "total", "source", "quality"})
		}
		for _, r := range rows {
			fields := []string{time.UnixMilli(r.Started).Format(time.RFC3339), r.Trace, r.Engine, r.Model, r.Purpose, r.Channel, r.Account, r.Chat, r.Task, r.Mode, strconv.FormatBool(r.Reused), r.Status, num(&r.Elapsed), num(&r.Tools), num(&r.StepCount), num(r.Input), num(r.Output), num(r.Read), num(r.Write), num(r.Total), r.Source, r.Quality}
			for i, x := range fields {
				fields[i] = safeCell(x)
			}
			if out.Write(fields) != nil {
				return
			}
			q.Before = r.Seq
		}
		out.Flush()
		if out.Error() != nil || len(rows) < q.Limit {
			return
		}
	}
}
