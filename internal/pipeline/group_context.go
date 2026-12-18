package pipeline

import (
	"cmp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"wechat-agent-daemon/internal/config"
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
	}
	name = strings.Join(strings.Fields(name), " ")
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
		mark := "【本轮触发】"
		if batch.Items[i].FollowUp {
			mark = "【同一人补充】"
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
	out.WriteString("[群聊记录，按时间排列。请回应本轮触发者，结合其补充和后续讨论。其他发言仅作背景。需要回顾更早讨论时，若有 wechat_group_history 可按时间、关键词翻页查询本群记录。]")
	for _, l := range lines {
		if l.text == "" {
			continue
		}
		out.WriteByte('\n')
		out.WriteString(l.text)
	}
	return out.String()
}
