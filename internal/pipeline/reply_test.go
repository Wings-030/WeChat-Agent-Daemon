package pipeline

import (
	"context"
	"testing"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/mcp"
)

type targetedChannel struct {
	channel.Channel
	sent []mcp.SendTextRequest
}

func (c *targetedChannel) Name() string { return "native" }
func (c *targetedChannel) GroupTarget(ctx context.Context, account, chat, sender, mode string, ids []string) (mcp.SendTextRequest, error) {
	return mcp.SendTextRequest{ChatID: chat, MentionUserIDs: []string{sender}}, nil
}
func (c *targetedChannel) SendText(ctx context.Context, req mcp.SendTextRequest) (mcp.SendResult, error) {
	c.sent = append(c.sent, req)
	if req.Text == "unknown" {
		return mcp.SendResult{}, nil
	}
	return mcp.SendResult{Status: "accepted"}, nil
}
func TestGroupTurnFirstTextOnly(t *testing.T) {
	ch := &targetedChannel{}
	e := Engine{channels: channel.NewRegistry()}
	e.channels.Register(ch)
	send := e.groupReply(DebouncedBatch{Channel: "native", IsGroup: true, SenderID: "speaker", ChatID: "g@chatroom"}, "mention", func() bool { return true })
	for _, text := range []string{"tool", "bubble", "unknown", "stop"} {
		_, _ = send(t.Context(), text)
	}
	if len(ch.sent) != 3 || ch.sent[0].MentionUserIDs[0] != "speaker" || len(ch.sent[1].MentionUserIDs) != 0 {
		t.Fatal(ch.sent)
	}
}
