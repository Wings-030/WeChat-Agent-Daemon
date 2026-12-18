package pipeline

import (
	"cmp"
	"slices"
	"strings"
	"time"
	"wechat-agent-daemon/internal/store"
)

type groupLine struct {
	at   int64
	text string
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
	return groupLine{at.UnixMilli(), stamp + mark + name + ": " + strings.ReplaceAll(strings.TrimSpace(body), "\n", "\n  ")}
}

// Replace logged placeholders with the actual input, including quotes and media.
// Stable sorting keeps the log order for messages with identical timestamps.
func groupTimeline(batch DebouncedBatch, bodies []string, logs []store.ChatLog) string {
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
	var out strings.Builder
	out.WriteString("[群聊记录，按时间排列。请回应本轮触发者，结合其补充和后续讨论。其他发言仅作背景。]")
	for _, l := range lines {
		out.WriteByte('\n')
		out.WriteString(l.text)
	}
	return out.String()
}
