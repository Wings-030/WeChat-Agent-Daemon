package channel

import (
	"context"
	"testing"

	"wechat-agent-daemon/internal/mcp"
)

type mockChannel struct {
	name      string
	sendCount int
}

func (m *mockChannel) Name() string                              { return m.name }
func (m *mockChannel) Capabilities() mcp.Capabilities            { return mcp.DefaultP0Capabilities() }
func (m *mockChannel) Start(context.Context, EventHandler) error { return nil }
func (m *mockChannel) Close() error                              { return nil }
func (m *mockChannel) Status() HealthStatus {
	return HealthStatus{Channel: m.name, Enabled: true, Connected: true}
}
func (m *mockChannel) SendTyping(context.Context, string, bool) error { return nil }
func (m *mockChannel) SendImage(context.Context, mcp.SendImageRequest) (mcp.SendResult, error) {
	m.sendCount++
	return mcp.SendResult{Status: "sent"}, nil
}
func (m *mockChannel) SendFile(context.Context, mcp.SendFileRequest) (mcp.SendResult, error) {
	m.sendCount++
	return mcp.SendResult{Status: "sent"}, nil
}
func (m *mockChannel) SendSticker(context.Context, mcp.SendStickerRequest) (mcp.SendResult, error) {
	m.sendCount++
	return mcp.SendResult{Status: "sent"}, nil
}
func (m *mockChannel) SendText(context.Context, mcp.SendTextRequest) (mcp.SendResult, error) {
	m.sendCount++
	return mcp.SendResult{Status: "sent"}, nil
}
func (m *mockChannel) ListMessages(context.Context, string, int) ([]mcp.MessageSummary, error) {
	return nil, nil
}
func (m *mockChannel) GetMessage(context.Context, string, string) (mcp.MessageSummary, error) {
	return mcp.MessageSummary{}, nil
}
func (m *mockChannel) ListChats(context.Context, int) ([]mcp.ChatSummary, error) { return nil, nil }

func TestRegistryShadowAndPauseGuards(t *testing.T) {
	ctx := context.Background()
	reg := NewRegistry()
	ch := &mockChannel{name: "native"}
	reg.Register(ch)

	shadowed := false
	paused := false
	shadowHits := 0
	reg.SetOutboundGuards(
		func(string) bool { return shadowed },
		func() bool { return paused },
		func(_, _, _, _ string) { shadowHits++ },
	)

	// Shadow intercepts MCP outbound send without calling real channel.
	shadowed = true
	res, err := reg.SendText(ctx, "native", mcp.SendTextRequest{ChatID: "c1", Text: "hi"})
	if err != nil || res.Status != "shadow_intercepted" || ch.sendCount != 0 || shadowHits != 1 {
		t.Fatalf("expected shadow interception, res=%+v err=%v sends=%d hits=%d", res, err, ch.sendCount, shadowHits)
	}

	// Pause blocks MCP outbound send with error.
	shadowed = false
	paused = true
	if _, err := reg.SendText(ctx, "native", mcp.SendTextRequest{ChatID: "c1", Text: "hi"}); err == nil || ch.sendCount != 0 {
		t.Fatalf("expected pause rejection, err=%v sends=%d", err, ch.sendCount)
	}

	// Normal mode forwards to channel.
	paused = false
	if res, err := reg.SendText(ctx, "native", mcp.SendTextRequest{ChatID: "c1", Text: "hi"}); err != nil || res.Status != "sent" || ch.sendCount != 1 {
		t.Fatalf("expected normal forward, res=%+v err=%v sends=%d", res, err, ch.sendCount)
	}
}
