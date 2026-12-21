package pipeline

import (
	"strings"
	"testing"
	"time"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

func TestComposeScope(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := Engine{store: db}
	cfg := config.Default()
	req := ProactiveRequest{Channel: "native", ChatID: "g@chatroom", Prompt: "join", Mode: "draft"}
	for _, group := range []bool{true, false} {
		if !group {
			req.ChatID = "direct"
		}
		a := audience(cfg, req.Channel, "a", req.ChatID, req.ChatID, group, false)
		in, err := e.composeInput(ctx, cfg, a, "a", req)
		if err != nil || in.Text != "[Task]\njoin" {
			t.Fatal(in.Text, err)
		}
		for i, body := range []string{"topic", "previous", "foreign", "wrong room", "recalled"} {
			l := store.ChatLog{AccountID: "a", ChatID: req.ChatID, Channel: req.Channel, SenderName: "Alice", Content: body, Direction: "incoming", OccurredAt: time.Now()}
			switch i {
			case 1:
				l.Direction = "outgoing"
			case 2:
				l.AccountID = "b"
			case 3:
				l.ChatID = "other"
			case 4:
				l.Recalled = true
			}
			if _, err = db.AppendChatLog(ctx, l); err != nil {
				t.Fatal(err)
			}
		}
		in, err = e.composeInput(ctx, cfg, a, "a", req)
		if err != nil || !strings.Contains(in.Text, "topic") || !strings.Contains(in.Text, "previous") || strings.Contains(in.Text, "foreign") || strings.Contains(in.Text, "wrong room") || strings.Contains(in.Text, "recalled") {
			t.Fatal(in.Text, err)
		}
	}
}
func TestHistoryDeltaAndBudget(t *testing.T) {
	p := config.Default().Pipeline
	var in runtime.PromptInput
	attachHistory(&in, DebouncedBatch{}, nil, []store.ChatLog{{ID: 30, Content: "old"}, {ID: 31, Direction: "outgoing", MessageID: "manual:one", Content: "edited"}, {ID: 32, Content: "new"}}, p, "request")
	txt, n := in.HistoryAfter(30)
	if n != 32 || strings.Contains(txt, "old") || !strings.Contains(txt, "edited") || !strings.Contains(txt, "new") {
		t.Fatal(txt, n)
	}
	if again, _ := in.HistoryAfter(n); again != "request" {
		t.Fatal(again)
	}
	hit := memory.SearchHit{Memory: memory.Memory{ID: "1", Content: "tea"}}
	items, _ := memoryBudget([]memory.SearchHit{hit, hit}, 100)
	if len(items) != 1 {
		t.Fatal(items)
	}
	if _, txt := memoryBudget([]memory.SearchHit{hit}, 1); txt != "" {
		t.Fatal(txt)
	}
}
