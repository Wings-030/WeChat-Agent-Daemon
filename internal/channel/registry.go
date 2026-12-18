package channel

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"wechat-agent-daemon/internal/mcp"
)

// Registry manages active WeChat Channel adapters and implements mcp.WeChatGateway
// with Shadow-mode and emergency-pause outbound interception.
type Registry struct {
	mu          sync.RWMutex
	channels    map[string]Channel
	isShadow    func(chatID string) bool
	isPaused    func() bool
	onShadowOut func(channel, chatID, kind, summary string)
}

// NewRegistry creates an empty channel Registry.
func NewRegistry() *Registry {
	return &Registry{
		channels: make(map[string]Channel),
	}
}

// SetOutboundGuards wires Shadow-mode and emergency-pause checks into MCP outbound tools.
func (r *Registry) SetOutboundGuards(
	isShadow func(chatID string) bool,
	isPaused func() bool,
	onShadowOut func(channel, chatID, kind, summary string),
) {
	r.mu.Lock()
	r.isShadow = isShadow
	r.isPaused = isPaused
	r.onShadowOut = onShadowOut
	r.mu.Unlock()
}

// Register adds or replaces a Channel adapter by name.
func (r *Registry) Register(ch Channel) {
	if ch == nil {
		return
	}
	r.mu.Lock()
	r.channels[ch.Name()] = ch
	r.mu.Unlock()
}

// Unregister removes a Channel adapter by name.
func (r *Registry) Unregister(name string) {
	r.mu.Lock()
	delete(r.channels, name)
	r.mu.Unlock()
}

// Get returns a registered Channel by name.
func (r *Registry) Get(name string) (Channel, bool) {
	r.mu.RLock()
	ch, ok := r.channels[name]
	r.mu.RUnlock()
	return ch, ok
}

// All returns all registered channels in deterministic name order.
func (r *Registry) All() []Channel {
	r.mu.RLock()
	names := make([]string, 0, len(r.channels))
	for k := range r.channels {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]Channel, 0, len(names))
	for _, k := range names {
		out = append(out, r.channels[k])
	}
	r.mu.RUnlock()
	return out
}

// Statuses returns health snapshots for all registered channels.
func (r *Registry) Statuses() []HealthStatus {
	all := r.All()
	out := make([]HealthStatus, 0, len(all))
	for _, ch := range all {
		out = append(out, ch.Status())
	}
	return out
}

// Capabilities returns the declared MCP capabilities for the named channel.
func (r *Registry) Capabilities(name string) mcp.Capabilities {
	ch, ok := r.Get(name)
	if !ok {
		return mcp.Capabilities{}
	}
	return ch.Capabilities()
}

func (r *Registry) checkOutbound(channelName, chatID, kind, summary string) (intercepted bool, res mcp.SendResult, err error) {
	r.mu.RLock()
	shadowFn := r.isShadow
	pauseFn := r.isPaused
	shadowCB := r.onShadowOut
	r.mu.RUnlock()

	if shadowFn != nil && shadowFn(chatID) {
		if shadowCB != nil {
			shadowCB(channelName, chatID, kind, summary)
		}
		return true, mcp.SendResult{Status: "shadow_intercepted"}, nil
	}
	if pauseFn != nil && pauseFn() {
		return true, mcp.SendResult{}, &mcp.GatewayError{
			Code:      "daemon_paused",
			Message:   "outbound sending is paused by administrator",
			Retryable: false,
		}
	}
	return false, mcp.SendResult{}, nil
}

func (r *Registry) requireChannel(name string) (Channel, error) {
	ch, ok := r.Get(name)
	if !ok {
		return nil, &mcp.GatewayError{
			Code:      "channel_unavailable",
			Message:   fmt.Sprintf("channel %q is not enabled", name),
			Retryable: false,
		}
	}
	return ch, nil
}

// SendText implements mcp.WeChatGateway.
func (r *Registry) SendText(ctx context.Context, channelName string, req mcp.SendTextRequest) (mcp.SendResult, error) {
	if intercepted, res, err := r.checkOutbound(channelName, req.ChatID, "text", req.Text); intercepted {
		return res, err
	}
	ch, err := r.requireChannel(channelName)
	if err != nil {
		return mcp.SendResult{}, err
	}
	return ch.SendText(ctx, req)
}

// SendImage implements mcp.WeChatGateway.
func (r *Registry) SendImage(ctx context.Context, channelName string, req mcp.SendImageRequest) (mcp.SendResult, error) {
	if intercepted, res, err := r.checkOutbound(channelName, req.ChatID, "image", req.Path); intercepted {
		return res, err
	}
	ch, err := r.requireChannel(channelName)
	if err != nil {
		return mcp.SendResult{}, err
	}
	return ch.SendImage(ctx, req)
}

// SendFile implements mcp.WeChatGateway.
func (r *Registry) SendFile(ctx context.Context, channelName string, req mcp.SendFileRequest) (mcp.SendResult, error) {
	if intercepted, res, err := r.checkOutbound(channelName, req.ChatID, "file", req.Path); intercepted {
		return res, err
	}
	ch, err := r.requireChannel(channelName)
	if err != nil {
		return mcp.SendResult{}, err
	}
	return ch.SendFile(ctx, req)
}

// SendSticker implements mcp.WeChatGateway.
func (r *Registry) SendSticker(ctx context.Context, channelName string, req mcp.SendStickerRequest) (mcp.SendResult, error) {
	if intercepted, res, err := r.checkOutbound(channelName, req.ChatID, "sticker", req.SourceKind+":"+req.StickerID); intercepted {
		return res, err
	}
	ch, err := r.requireChannel(channelName)
	if err != nil {
		return mcp.SendResult{}, err
	}
	return ch.SendSticker(ctx, req)
}

// ListMessages implements mcp.WeChatGateway.
func (r *Registry) ListMessages(ctx context.Context, channelName, chatID string, limit int) ([]mcp.MessageSummary, error) {
	ch, err := r.requireChannel(channelName)
	if err != nil {
		return nil, err
	}
	return ch.ListMessages(ctx, chatID, limit)
}

// GetMessage implements mcp.WeChatGateway.
func (r *Registry) GetMessage(ctx context.Context, channelName, chatID, messageID string) (mcp.MessageSummary, error) {
	ch, err := r.requireChannel(channelName)
	if err != nil {
		return mcp.MessageSummary{}, err
	}
	return ch.GetMessage(ctx, chatID, messageID)
}

// ListChats implements mcp.WeChatGateway.
func (r *Registry) ListChats(ctx context.Context, channelName string, limit int) ([]mcp.ChatSummary, error) {
	ch, err := r.requireChannel(channelName)
	if err != nil {
		return nil, err
	}
	return ch.ListChats(ctx, limit)
}
