package pipeline

import (
	"cmp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
	prompts "wechat-agent-daemon/internal/prompt"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

type groupLine struct {
	at         int64
	text       string
	current    bool
	prefixSize int
}

func chatLine(at time.Time, name, id, mark, body string) groupLine {
	if strings.TrimSpace(name) == "" {
		name = id
	}
	stamp := ""
	if !at.IsZero() {
		stamp = at.Local().Format("01-02 15:04:05 ")
		if at.Local().Format(time.DateOnly) == time.Now().Format(time.DateOnly) {
			stamp = at.Local().Format("15:04 ")
		}
	}
	name = strings.Join(strings.Fields(name), " ")
	if strings.HasPrefix(name, ">") || strings.HasPrefix(name, "+") || strings.HasPrefix(name, "[") {
		name = "\\" + name
	}
	body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
	prefix := stamp + mark + name + ": "
	return groupLine{at: at.UnixMilli(), current: mark != "", prefixSize: utf8.RuneCountInString(prefix), text: prefix + strings.ReplaceAll(strings.TrimSpace(body), "\n", "\n  ")}
}

// Replace logged placeholders with the actual input, including quotes and media.
// Stable sorting keeps the log order for messages with identical timestamps.
func groupTimeline(batch DebouncedBatch, bodies []string, logs []store.ChatLog, p config.PipelineConfig) string {
	current := make(map[string]int, len(batch.Items))
	for i, it := range batch.Items {
		if it.MessageID != "" {
			current[it.MessageID] = i
		}
	}
	used := make([]bool, len(batch.Items))
	lines := make([]groupLine, 0, len(logs)+len(batch.Items))
	add := func(i int, at time.Time) {
		if used[i] {
			return
		}
		used[i] = true
		mark := ">"
		if batch.Items[i].FollowUp {
			mark = "+"
		}
		lines = append(lines, chatLine(at, batch.SenderName, batch.SenderID, mark, bodies[i]))
	}
	for _, l := range logs {
		if i, ok := current[l.MessageID]; ok {
			add(i, l.OccurredAt)
		} else if strings.TrimSpace(l.Content) != "" {
			lines = append(lines, chatLine(l.OccurredAt, l.SenderName, l.SenderID, "", l.Content))
		}
	}
	for i, it := range batch.Items {
		add(i, it.OccurredAt)
	}
	slices.SortStableFunc(lines, func(a, b groupLine) int { return cmp.Compare(a.at, b.at) })
	// Spend the background budget newest first. Never clip the current request.
	count, left := p.GroupContextLimit, p.GroupContextMaxChars
	for i := len(lines) - 1; i >= 0; i-- {
		l := &lines[i]
		if l.current {
			continue
		}
		if count <= 0 || left <= 0 {
			l.text = ""
			continue
		}
		if count < p.GroupContextLimit {
			left--
		}
		size := utf8.RuneCountInString(l.text)
		if size > left {
			if left <= l.prefixSize+1 {
				l.text = ""
			} else {
				l.text = string([]rune(l.text)[:left-1]) + "…"
			}
		}
		left -= size
		count--
	}
	var out strings.Builder
	if len(batch.Items) == 0 {
		out.WriteString(prompts.Text("history"))
	} else {
		if batch.Admin {
			out.WriteString(prompts.Text("group_admin"))
		} else {
			out.WriteString(prompts.Text("group_public"))
		}
	}
	for _, l := range lines {
		if l.text == "" {
			continue
		}
		out.WriteByte('\n')
		out.WriteString(l.text)
	}
	return out.String()
}

// Only a failed session load needs this extra work. Keep live message bodies
// (including quotes and attachments) ahead of log copies with the same ID.
func recoveryText(batch DebouncedBatch, bodies []string, recent []store.ChatLog, p config.PipelineConfig, request string) func([]store.ChatLog) string {
	return func(cold []store.ChatLog) string {
		seen := make(map[string]bool, len(batch.Items)+len(recent))
		for _, it := range batch.Items {
			seen[it.MessageID] = true
		}
		seenRows := make(map[int64]bool, len(recent))
		merged := slices.Clone(recent)
		for _, l := range recent {
			seenRows[l.ID] = true
			seen[l.MessageID] = true
		}
		since := time.Now().Add(-time.Duration(p.GroupContextMinutes) * time.Minute)
		for _, l := range cold {
			if l.AccountID != batch.AccountID || l.Recalled || (l.ID != 0 && seenRows[l.ID]) || (l.MessageID != "" && seen[l.MessageID]) {
				continue
			}
			if batch.IsGroup && l.OccurredAt.Before(since) {
				continue
			}
			seen[l.MessageID] = true
			seenRows[l.ID] = true
			merged = append(merged, l)
		}
		if batch.IsGroup {
			slices.SortStableFunc(merged, func(a, b store.ChatLog) int { return cmp.Compare(a.ID, b.ID) })
			if len(batch.Items) > 0 {
				return groupTimeline(batch, bodies, merged, p)
			}
			if len(merged) > 0 {
				return groupTimeline(batch, nil, merged, p) + "\n\n" + request
			}
		} else if history := runtime.FormatColdStartHistory(merged); history != "" {
			return "[History]\n" + history + "\n\n" + request
		}
		return request
	}
}
