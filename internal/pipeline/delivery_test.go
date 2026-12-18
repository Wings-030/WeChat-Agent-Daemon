package pipeline

import (
	"context"
	"reflect"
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
		{"one\ntwo", true, []string{"one"}},
	} {
		ch := &deliveryChannel{stubChannel: stubChannel{name: "native"}, unknown: tc.unknown}
		e.channels.Register(ch)
		hooks := mcp.TurnHooks{}
		d := e.newDelivery(&runtime.SessionSpec{Channel: "native", ChatID: "chat"}, "a", func() bool { return true }, &hooks)
		req := mcp.SendStickerRequest{ChatID: "chat", SourceKind: "saved", StickerID: "sticker"}
		if err = hooks.Queue(ctx, req); err != nil {
			t.Fatal(err)
		}
		if len(ch.events) != 0 {
			t.Fatal("sent before finish")
		}
		_, err = d.finish(ctx, runtime.TurnResult{Text: tc.text}, config.PipelineConfig{}, runtime.ProfileChatPublic)
		if (err != nil) != tc.unknown || !reflect.DeepEqual(ch.events, tc.want) {
			t.Fatal(tc, ch.events, err)
		}
		if hooks.Queue(ctx, req) == nil {
			t.Fatal("queue after finish")
		}
	}
}
