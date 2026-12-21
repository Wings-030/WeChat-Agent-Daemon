package pipeline

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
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
		d := e.newDelivery(ctx, &runtime.SessionSpec{Channel: "native", ChatID: "chat"}, "a", func() bool { return true }, &hooks)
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
		lastSpec = &runtime.SessionSpec{Channel: "native", ChatID: "chat", SystemPrompt: "stable system prompt"}
		return e.newDelivery(ctx, lastSpec, "a", func() bool { return true }, &h)
	}
	r := mcp.SendStickerRequest{ChatID: "chat", SourceKind: "saved", StickerID: "x"}
	d := start()
	if lastSpec.SystemPrompt != "stable system prompt" || !strings.Contains(d.turnNotes, "sticker tools") {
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
	start()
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
	start()
	r.StickerID = "y"
	if h.Queue(ctx, r) == nil {
		t.Fatal("cooldown")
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
		d := e.newDelivery(ctx, &runtime.SessionSpec{Channel: "native", ChatID: "chat"}, "a", func() bool { return active }, &h)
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := &stubChannel{name: "native"}
			e := Engine{channels: channel.NewRegistry()}
			e.channels.Register(ch)
			h := mcp.TurnHooks{}
			d := e.newDelivery(t.Context(), &runtime.SessionSpec{Channel: "native", ChatID: "chat"}, "bot", func() bool { return true }, &h)
			switch tc.name {
			case "text", "other":
				target := "chat"
				if tc.name == "other" {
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
			if (err != nil) != tc.fail || err == nil && out.Skipped != tc.skip || len(out.Bubbles) > 0 {
				t.Fatal(out, err)
			}
		})
	}
}
