package pipeline

import (
	"context"
	"testing"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/runtime"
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
	send := e.groupReply(DebouncedBatch{TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "speaker"}, IsGroup: true, ChatID: "g@chatroom"}, "mention", func() bool { return true })
	for _, text := range []string{"tool", "bubble", "unknown", "stop"} {
		_, _ = send(t.Context(), text)
	}
	if len(ch.sent) != 3 || ch.sent[0].MentionUserIDs[0] != "speaker" || len(ch.sent[1].MentionUserIDs) != 0 {
		t.Fatal(ch.sent)
	}
}

func TestGroupToolPreservesExplicitDestination(t *testing.T) {
	ch := &targetedChannel{}
	e := Engine{channels: channel.NewRegistry(), cfgFn: config.Default}
	e.channels.Register(ch)
	batch := DebouncedBatch{TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "owner"}, IsGroup: true, ChatID: "g@chatroom"}
	valid := func() bool { return true }
	h := mcp.TurnHooks{Text: e.groupReply(batch, "mention", valid)}
	d := e.newDelivery(t.Context(), &runtime.SessionSpec{TurnPermissions: runtime.TurnPermissions{Channel: "native", Admin: true}, ChatID: batch.ChatID}, "bot", valid, &h)
	for _, target := range []string{"friend", "other@chatroom", batch.ChatID} {
		_, err := h.SendText(t.Context(), mcp.SendTextRequest{ChatID: target, Text: "hello"})
		if err != nil {
			t.Fatal(err)
		}
		last := ch.sent[len(ch.sent)-1]
		local := target == batch.ChatID
		if last.ChatID != target || (len(last.MentionUserIDs) > 0) != local || d.wrote != local {
			t.Fatal(ch.sent, d.wrote)
		}
	}
	if len(ch.sent) != 3 {
		t.Fatal(ch.sent)
	}
}

func TestGroupReplyModePrecedence(t *testing.T) {
	access := config.AccessConfig{GroupReply: "quote", GroupReplies: map[string]string{"room": "mention"}}
	if mode := groupReplyMode(access, "other", false); mode != "quote" {
		t.Fatal(mode)
	}
	if mode := groupReplyMode(access, "room", false); mode != "mention" {
		t.Fatal(mode)
	}
	batch := DebouncedBatch{Items: []DebouncedItem{{Kind: channel.KindPat, Mention: true, MessageID: "first"}, {Kind: channel.KindPat, Mention: true, MessageID: "last"}, {Kind: channel.KindText}}}
	pat := batch.directedPat()
	if pat == nil || pat.MessageID != "last" || groupReplyMode(access, "room", pat != nil) != "plain" {
		t.Fatal(pat)
	}
}
