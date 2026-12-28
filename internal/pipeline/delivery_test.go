package pipeline

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/channel/weixinoc"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/prompt"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

type deliveryChannel struct {
	stubChannel
	events  []string
	unknown bool
}

func (c *deliveryChannel) CheckSticker(context.Context, string, mcp.SendStickerRequest) error {
	return nil
}
func (c *deliveryChannel) SendText(_ context.Context, r mcp.SendTextRequest) (mcp.SendResult, error) {
	c.events = append(c.events, r.Text)
	if c.unknown {
		return mcp.SendResult{}, nil
	}
	return mcp.SendResult{Status: "accepted"}, nil
}
func (c *deliveryChannel) SendSticker(_ context.Context, r mcp.SendStickerRequest) (mcp.SendResult, error) {
	c.events = append(c.events, r.StickerID)
	return mcp.SendResult{Status: "accepted"}, nil
}
func TestDeliveryOrder(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := &Engine{channels: channel.NewRegistry(), store: db}
	for _, tc := range []struct {
		text    string
		unknown bool
		want    []string
	}{
		{"one\ntwo", false, []string{"one", "two", "sticker"}},
		{"", false, []string{"sticker"}},
		{"[SKIP]", false, nil},
		{"[SKIP]\n完成。", false, []string{"完成。", "sticker"}},
		{"完成。\n[skip]", false, []string{"完成。", "sticker"}},
		{"one\ntwo", true, []string{"one"}},
	} {
		ch := &deliveryChannel{stubChannel: stubChannel{name: "native"}, unknown: tc.unknown}
		e.channels.Register(ch)
		hooks := mcp.TurnHooks{}
		d := e.newDelivery(ctx, &runtime.SessionSpec{TurnPermissions: runtime.TurnPermissions{Channel: "native"}, ChatID: "chat"}, "a", func() bool { return true }, &hooks)
		req := mcp.SendStickerRequest{ChatID: "chat", SourceKind: "saved", StickerID: "sticker"}
		if err = hooks.Queue(ctx, req); err != nil {
			t.Fatal(err)
		}
		if len(ch.events) != 0 {
			t.Fatal("sent before finish")
		}
		_, err = d.finish(ctx, runtime.TurnResult{Text: tc.text}, config.PipelineConfig{}, false)
		if (err != nil) != tc.unknown || !reflect.DeepEqual(ch.events, tc.want) {
			t.Fatal(tc, ch.events, err)
		}
		if hooks.Queue(ctx, req) == nil {
			t.Fatal("queue after finish")
		}
	}
}

func TestWeixinOCBubbleReceipts(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name, second       string
		attempts, recorded int
	}{
		{"server IDs", `{"message_id":"9223372036854775809"}`, 3, 3},
		{"unknown stops without retry", `{}`, 2, 1},
		{"rejection stops without retry", `{"message_id":123,"ret":-1}`, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := store.Open(ctx, ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := db.SaveContextToken(ctx, "weixinoc", "bot", "chat", "token"); err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/ilink/bot/sendmessage" {
					t.Errorf("unexpected request to %s", r.URL.Path)
				}
				if calls.Add(1) == 2 {
					_, _ = io.WriteString(w, tc.second)
					return
				}
				_, _ = io.WriteString(w, `{"message_id":18446744073709551615}`)
			}))
			defer srv.Close()
			e := &Engine{channels: channel.NewRegistry(), store: db}
			e.channels.Register(weixinoc.New(weixinoc.Options{Store: db, Config: config.WeixinOCChannelConfig{BaseURL: srv.URL, BotID: "bot"}}))
			spec := &runtime.SessionSpec{TurnPermissions: runtime.TurnPermissions{Channel: "weixinoc"}, ChatID: "chat"}
			d := e.newDelivery(ctx, spec, "bot", func() bool { return true }, &mcp.TurnHooks{})
			want := []string{"欸？", "没有变少吧！", "后面还有一句。"}
			_, err = d.finish(ctx, runtime.TurnResult{Text: strings.Join(want, "")}, config.PipelineConfig{}, true)
			if (err != nil) != (tc.recorded < len(want)) || int(calls.Load()) != tc.attempts {
				t.Fatalf("attempts=%d, err=%v", calls.Load(), err)
			}
			rows, err := db.TargetHistory(ctx, "weixinoc", "bot", "chat", time.Time{}, 10)
			if err != nil || len(rows) != tc.recorded {
				t.Fatalf("recorded %d, err=%v", len(rows), err)
			}
			for i, row := range rows {
				if row.Content != want[i] {
					t.Fatalf("recorded %q, want %q", row.Content, want[i])
				}
			}
		})
	}
}

func TestStickerPolicyAtQueueAndDelivery(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := &Engine{channels: channel.NewRegistry(), store: db}
	ch := &deliveryChannel{stubChannel: stubChannel{name: "native"}}
	e.channels.Register(ch)
	if err = db.SyncSaved(ctx, "a", []store.Sticker{{ID: "x"}}); err != nil {
		t.Fatal(err)
	}
	p := store.StickerPolicy{Mode: "random"}
	save := func() {
		if err := db.SaveStickerPolicy(ctx, "a", "chat", p); err != nil {
			t.Fatal(err)
		}
	}
	save()
	var h mcp.TurnHooks
	var lastSpec *runtime.SessionSpec
	start := func() *delivery {
		h = mcp.TurnHooks{}
		lastSpec = &runtime.SessionSpec{TurnPermissions: runtime.TurnPermissions{Channel: "native"}, ChatID: "chat", SystemPrompt: "stable system prompt"}
		return e.newDelivery(ctx, lastSpec, "a", func() bool { return true }, &h)
	}
	r := mcp.SendStickerRequest{ChatID: "chat", SourceKind: "saved", StickerID: "x"}
	d := start()
	if lastSpec.SystemPrompt != prompt.Join("stable system prompt", prompt.Text("stickers")) || d.turnNotes != "[Sticker: random, normal, max=1]" {
		t.Fatalf("sticker policy must use per-turn notes, got prompt=%q notes=%q", lastSpec.SystemPrompt, d.turnNotes)
	}
	if err = h.React(ctx, mcp.Reaction{}); err != nil {
		t.Fatal(err)
	}
	if h.Queue(ctx, r) == nil {
		t.Fatal("separate quotas")
	}
	off := false
	p.Enabled = &off
	save()
	if _, err = d.finish(ctx, runtime.TurnResult{}, config.PipelineConfig{}, false); err == nil || len(ch.events) != 0 {
		t.Fatal("sent after disable")
	}
	if disabled := start(); disabled.turnNotes != prompt.StickersUnavailable {
		t.Fatal(disabled.turnNotes)
	}
	if h.Queue != nil || h.React != nil {
		t.Fatal("disabled hooks")
	}
	recent := 1
	p.Enabled = nil
	p.Recent = &recent
	save()
	d = start()
	if err = h.Queue(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, err = d.finish(ctx, runtime.TurnResult{}, config.PipelineConfig{}, false); err != nil {
		t.Fatal(err)
	}
	start()
	if h.Queue(ctx, r) == nil {
		t.Fatal("recent duplicate")
	}
	p.Recent = nil
	seconds := 60
	p.Cooldown = &seconds
	save()
	if cooling := start(); cooling.turnNotes != prompt.StickersUnavailable {
		t.Fatal(cooling.turnNotes)
	}
	r.StickerID = "y"
	if h.Queue(ctx, r) == nil {
		t.Fatal("cooldown")
	}
	cfg := config.Default()
	cfg.Prompts.Sticker = "我的表情规则"
	e.cfgFn = func() *config.Config { return cfg }
	wantSystem := prompt.Join("stable system prompt", prompt.Text("stickers"), cfg.Prompts.Sticker)
	limit := 2
	for _, mode := range []string{"exact", "random", "semantic", "mixed", "category"} {
		p = store.StickerPolicy{Mode: mode, Tendency: "high", Limit: &limit}
		save()
		turn := start()
		want := "[Sticker: " + mode + ", high, max=2]"
		if mode == "category" {
			want = prompt.StickersUnavailable
		}
		if lastSpec.SystemPrompt != wantSystem || turn.turnNotes != want || (h.React == nil) != (mode == "exact") {
			t.Fatalf("%s: %q %q", mode, lastSpec.SystemPrompt, turn.turnNotes)
		}
		turn.seal()
	}
}

func TestStickerStopsAfterToolFailureOrPause(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, reason := range []string{"pause", "unknown", "cancelled", "revoked"} {
		e := &Engine{channels: channel.NewRegistry(), store: db}
		ch := &deliveryChannel{stubChannel: stubChannel{name: "native"}, unknown: true}
		e.channels.Register(ch)
		var h mcp.TurnHooks
		active := true
		d := e.newDelivery(ctx, &runtime.SessionSpec{TurnPermissions: runtime.TurnPermissions{Channel: "native"}, ChatID: "chat"}, "a", func() bool { return active }, &h)
		if err = h.Queue(ctx, mcp.SendStickerRequest{ChatID: "chat", SourceKind: "saved", StickerID: "s"}); err != nil {
			t.Fatal(err)
		}
		result := runtime.TurnResult{}
		switch reason {
		case "pause":
			e.paused.Store(true)
		case "unknown":
			_, _ = h.SendText(ctx, mcp.SendTextRequest{ChatID: "chat", Text: "tool"})
		case "cancelled":
			result.StopReason = "cancelled"
		case "revoked":
			active = false
		}
		if _, err = d.finish(ctx, result, config.PipelineConfig{}, false); err == nil || d.wrote {
			t.Fatal(reason, ch.events)
		}
		for _, evt := range ch.events {
			if evt == "s" {
				t.Fatal(reason)
			}
		}
	}
}

func TestToolDeliveryWithSkip(t *testing.T) {
	for _, tc := range []struct {
		name       string
		skip, fail bool
	}{
		{"text", false, false}, {"media", false, false}, {"silent", true, false}, {"unknown", false, true}, {"other", true, false},
		{"scheduled-text", false, false}, {"scheduled-image", false, false}, {"scheduled-silent", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := &stubChannel{name: "native"}
			e := Engine{channels: channel.NewRegistry()}
			e.channels.Register(ch)
			h := mcp.TurnHooks{}
			purpose := "chat"
			if strings.HasPrefix(tc.name, "scheduled-") {
				purpose = "scheduled"
			}
			d := e.newDelivery(t.Context(), &runtime.SessionSpec{Purpose: purpose, TurnPermissions: runtime.TurnPermissions{Channel: "native"}, ChatID: "chat"}, "bot", func() bool { return true }, &h)
			switch tc.name {
			case "scheduled-image":
				h.OnSent("other", "image", "", mcp.SendResult{Status: "sent"})
			case "text", "other", "scheduled-text":
				target := "chat"
				if tc.name != "text" {
					target = "other"
				}
				if _, err := h.SendText(t.Context(), mcp.SendTextRequest{ChatID: target, Text: "done"}); err != nil {
					t.Fatal(err)
				}
			case "unknown":
				h.OnDelivery(mcp.SendResult{Status: "unknown"}.Check())
				h.OnDelivery(nil)
			case "media":
				h.OnDelivery(nil)
			}
			out, err := d.finish(t.Context(), runtime.TurnResult{Text: "[SKIP]"}, config.PipelineConfig{}, false)
			if purpose == "scheduled" && d.wrote {
				t.Fatal("cross-chat delivery marked the scheduling chat as answered")
			}
			if (err != nil) != tc.fail || err == nil && out.Skipped != tc.skip || len(out.Bubbles) > 0 {
				t.Fatal(out, err)
			}
		})
	}
}

func TestCrossChatToolHistory(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := config.Default()
	e := &Engine{channels: channel.NewRegistry(), store: db, cfgFn: func() *config.Config { return cfg }}
	ch := &deliveryChannel{stubChannel: stubChannel{name: "native"}}
	e.channels.Register(ch)
	var h mcp.TurnHooks
	d := e.newDelivery(ctx, &runtime.SessionSpec{TurnPermissions: runtime.TurnPermissions{Channel: "native"}, ChatID: "owner"}, "a", func() bool { return true }, &h)
	for _, target := range []string{"group@chatroom", "friend"} {
		before, err := db.AppendChatLog(ctx, store.ChatLog{AccountID: "a", Channel: "native", ChatID: target, Direction: "incoming", Content: "before"})
		if err != nil {
			t.Fatal(err)
		}
		body := "reply to " + target
		ch.unknown = false
		if _, err := h.SendText(ctx, mcp.SendTextRequest{ChatID: target, Text: body}); err != nil {
			t.Fatal(err)
		}
		ch.unknown = true
		if _, err := h.SendText(ctx, mcp.SendTextRequest{ChatID: target, Text: "not confirmed"}); err == nil {
			t.Fatal("expected unknown outcome")
		}
		if d.wrote || d.failed != nil {
			t.Fatal("cross-chat send counted as a reply to owner")
		}
		rows, err := db.TargetHistory(ctx, "native", "a", target, time.Time{}, 20)
		if err != nil || len(rows) != 2 || rows[1].Content != body || rows[1].SenderID != "assistant" || !replayOutgoing(rows[1]) {
			t.Fatal(rows, err)
		}
		req := ProactiveRequest{Channel: "native", ChatID: target, Mode: "draft", Prompt: "join"}
		in, err := e.composeInput(ctx, cfg, memory.Audience{Group: strings.HasSuffix(target, "@chatroom")}, "a", req)
		if err != nil || strings.Count(in.Text, "Assistant: "+body) != 1 || strings.Contains(in.Text, "not confirmed") {
			t.Fatal(in.Text, err)
		}
		delta, cursor := in.HistoryAfter(before)
		if !strings.Contains(delta, body) {
			t.Fatal(delta)
		}
		if next, _ := in.HistoryAfter(cursor); strings.Contains(next, body) {
			t.Fatal("duplicate", next)
		}
		if rows, err := db.TargetHistory(ctx, "native", "other", target, time.Time{}, 20); err != nil || len(rows) != 0 {
			t.Fatal("account leak", err)
		}
	}
	if rows, err := db.TargetHistory(ctx, "native", "a", "owner", time.Time{}, 20); err != nil || len(rows) != 0 {
		t.Fatal("source leak", err)
	}
	if len(ch.events) != 4 {
		t.Fatal("unexpected retry")
	}
}

func TestSameChatHistory(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := &Engine{channels: channel.NewRegistry(), store: db}
	ch := &deliveryChannel{stubChannel: stubChannel{name: "native"}}
	e.channels.Register(ch)
	var h mcp.TurnHooks
	d := e.newDelivery(ctx, &runtime.SessionSpec{TurnPermissions: runtime.TurnPermissions{Channel: "native"}, ChatID: "chat"}, "a", func() bool { return true }, &h)
	if _, err = h.SendText(ctx, mcp.SendTextRequest{ChatID: "chat", Text: "tool"}); err != nil {
		t.Fatal(err)
	}
	if err = h.Queue(ctx, mcp.SendStickerRequest{ChatID: "chat", SourceKind: "saved", StickerID: "internal"}); err != nil {
		t.Fatal(err)
	}
	if _, err = d.finish(ctx, runtime.TurnResult{Text: "bubble"}, config.PipelineConfig{}, false); err != nil {
		t.Fatal(err)
	}
	rows, err := db.TargetHistory(ctx, "native", "a", "chat", time.Time{}, 10)
	if err != nil || len(rows) != 3 || rows[0].Content != "tool" || rows[1].Content != "bubble" || replayOutgoing(rows[1]) || rows[2].Content != "[Sticker]" {
		t.Fatal(rows, err)
	}
}

func TestStickerTargetFollowsSpeaker(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := &Engine{channels: channel.NewRegistry(), store: db}
	ch := &deliveryChannel{stubChannel: stubChannel{name: "native"}}
	e.channels.Register(ch)
	e.cfgFn = config.Default
	if err = db.SyncSaved(ctx, "a", []store.Sticker{{ID: "x"}}); err != nil {
		t.Fatal(err)
	}
	if err = db.SaveStickerPolicy(ctx, "a", "target", store.StickerPolicy{Mode: "random"}); err != nil {
		t.Fatal(err)
	}
	for _, admin := range []bool{true, false} {
		var h mcp.TurnHooks
		speaker := "guest"
		if admin {
			speaker = "owner"
		}
		d := e.newDelivery(ctx, &runtime.SessionSpec{TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: speaker, Admin: admin}, ChatID: "origin@chatroom"}, "a", func() bool { return true }, &h)
		r := mcp.SendStickerRequest{ChatID: "target", SourceKind: "saved", StickerID: "x"}
		if !admin {
			if h.Queue(ctx, r) == nil {
				t.Fatal("guest crossed chats")
			}
			continue
		}
		if err = h.React(ctx, mcp.Reaction{ChatID: "target"}); err != nil {
			t.Fatal(err)
		}
		if h.Queue(ctx, r) == nil {
			t.Fatal("target quota ignored")
		}
		r.ChatID = "other"
		if err = h.Queue(ctx, r); err != nil {
			t.Fatal(err)
		}
		if _, err = d.finish(ctx, runtime.TurnResult{}, config.PipelineConfig{}, true); err != nil || d.wrote {
			t.Fatal(err, d.wrote)
		}
	}
	for chat, want := range map[string]int{"origin@chatroom": 0, "other": 1, "target": 1} {
		rows, err := db.TargetHistory(ctx, "native", "a", chat, time.Time{}, 10)
		if err != nil || len(rows) != want {
			t.Fatal(chat, rows, err)
		}
	}
}

// Measure only repeated instructions, excluding the message and system prompt.
// Character counts are deterministic across providers and are not token counts.
func TestRepeatedPromptBudget(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := &Engine{channels: channel.NewRegistry(), store: db}
	e.channels.Register(&deliveryChannel{stubChannel: stubChannel{name: "native"}})
	if err := db.SaveStickerPolicy(ctx, "a", "g", store.StickerPolicy{Mode: "semantic"}); err != nil {
		t.Fatal(err)
	}
	spec := runtime.SessionSpec{TurnPermissions: runtime.TurnPermissions{Channel: "native"}, ChatID: "g"}
	d := e.newDelivery(ctx, &spec, "a", func() bool { return true }, &mcp.TurnHooks{})
	defer d.seal()
	header := func(admin bool) string {
		b := DebouncedBatch{IsGroup: true, TurnPermissions: runtime.TurnPermissions{Admin: admin}, Items: []DebouncedItem{{}}}
		timeline := groupTimeline(b, []string{"hello"}, nil, config.PipelineConfig{})
		return timeline[:strings.LastIndexByte(timeline, '\n')]
	}
	public, admin := header(false), header(true)
	if public == admin || !strings.Contains(d.turnNotes, "semantic") {
		t.Fatal(public, admin, d.turnNotes)
	}
	for _, tc := range []struct {
		name, text string
		limit      int
	}{
		{"sticker", d.turnNotes, 40},
		{"public", public, 40},
		{"admin", admin, 85},
		{"random", prompt.Text("group_probability"), 100},
		{"pat", prompt.PatBack("peer"), 100},
	} {
		n := utf8.RuneCountInString(tc.text)
		t.Logf("%s: %d characters", tc.name, n)
		if n == 0 || n > tc.limit {
			t.Errorf("%s: expected 1..%d characters, got %d", tc.name, tc.limit, n)
		}
	}
}
