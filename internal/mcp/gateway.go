package mcp

import (
	"context"
	"fmt"
	"time"
)

// Capabilities declares which WeChat operations a bound channel supports.
type Capabilities struct {
	SendVoice    bool `json:"sendVoice"`
	SendText     bool `json:"sendText"`
	SendQuote    bool `json:"sendQuote"`
	SendImage    bool `json:"sendImage"`
	SendFile     bool `json:"sendFile"`
	SendSticker  bool `json:"sendSticker"`
	ReadMessages bool `json:"readMessages"`
	ListChats    bool `json:"listChats"`
}

// DefaultP0Capabilities returns the standard P0 capability set.
func DefaultP0Capabilities() Capabilities {
	return Capabilities{
		SendText:     true,
		SendQuote:    true,
		SendImage:    true,
		SendFile:     true,
		SendSticker:  true,
		ReadMessages: true,
		ListChats:    true,
	}
}

// SendTextRequest describes an outbound text/quote message.
type SendTextRequest struct {
	ChatID         string   `json:"chatId"`
	Text           string   `json:"text"`
	QuoteMessageID string   `json:"quoteMessageId,omitempty"`
	MentionUserIDs []string `json:"mentionUserIds,omitempty"`
}

// SendImageRequest describes an outbound image message.
type SendImageRequest struct {
	ChatID  string `json:"chatId"`
	Path    string `json:"path"`
	Caption string `json:"caption,omitempty"`
}

// SendFileRequest describes an outbound file attachment.
type SendFileRequest struct {
	ChatID   string `json:"chatId"`
	Path     string `json:"path"`
	Filename string `json:"filename,omitempty"`
}

// SendStickerRequest describes an outbound native WeChat sticker.
type SendStickerRequest struct {
	ChatID     string `json:"chatId"`
	SourceKind string `json:"sourceKind"` // saved | pack | prepared
	StickerID  string `json:"stickerId,omitempty"`
	PackID     string `json:"packId,omitempty"`
	PreparedID string `json:"preparedId,omitempty"`
}

// SendResult summarizes an accepted or sent WeChat message.
type SendResult struct {
	TaskID         string `json:"taskId,omitempty"`
	IdempotencyKey string `json:"-"`
	MessageID      string `json:"messageId,omitempty"`
	Status         string `json:"status"`
}

// Check accepts only explicit success states, never HTTP success alone.
func (r SendResult) Check() error {
	switch r.Status {
	case "accepted", "sent", "succeeded", "skipped":
		return nil
	case "failed", "cancelled":
		return &GatewayError{Code: "send_failed", Message: "渠道发送失败"}
	default:
		return &GatewayError{Code: "send_unconfirmed", Message: "渠道未确认发送结果，请先核实，避免重复发送"}
	}
}

type ParticipantRole struct {
	IsAdmin            bool `json:"isAdmin,omitempty"`
	IsCurrentRequester bool `json:"isCurrentRequester,omitempty"`
}

type DirectoryEntry struct {
	ID, DisplayName, Nickname, RoomDisplayName, Username string
}

// MessageSummary is a sanitized view of a WeChat message exposed via MCP.
type MessageSummary struct {
	ParticipantRole
	PatBack       string           `json:"patBack,omitempty"`
	QuoteSenderID string           `json:"quoteSenderId,omitempty"`
	QuoteRole     *ParticipantRole `json:"quoteRole,omitempty"`
	MessageID     string           `json:"messageId"`
	ChatID        string           `json:"chatId"`
	SenderID      string           `json:"senderId"`
	SenderName    string           `json:"senderName,omitempty"`
	Type          string           `json:"type"`
	Text          string           `json:"text"`
	Timestamp     time.Time        `json:"timestamp"`
}

// ChatSummary is a sanitized view of a WeChat thread exposed to administrators.
type ChatSummary struct {
	ChatID     string    `json:"chatId"`
	Name       string    `json:"name"`
	IsGroup    bool      `json:"isGroup"`
	LastActive time.Time `json:"lastActive,omitempty"`
}

// GatewayError represents a structured, non-retried channel error.
type GatewayError struct {
	HTTPStatus int    `json:"-"`
	Code       string `json:"code"`
	Message    string `json:"message"`
	Retryable  bool   `json:"retryable"`
}

func (e *GatewayError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// WeChatGateway defines the channel-facing operations required by the local MCP server.
type WeChatGateway interface {
	SendText(ctx context.Context, channel string, req SendTextRequest) (SendResult, error)
	SendImage(ctx context.Context, channel string, req SendImageRequest) (SendResult, error)
	SendFile(ctx context.Context, channel string, req SendFileRequest) (SendResult, error)
	SendSticker(ctx context.Context, channel string, req SendStickerRequest) (SendResult, error)
	ListMessages(ctx context.Context, channel, chatID string, limit int) ([]MessageSummary, error)
	GetMessage(ctx context.Context, channel, chatID, messageID string) (MessageSummary, error)
	ListChats(ctx context.Context, channel string, limit int) ([]ChatSummary, error)
}

// UnavailableGateway is a placeholder WeChatGateway used before Stage 3 channels are wired.
type UnavailableGateway struct{}

func (UnavailableGateway) unavailable() error {
	return &GatewayError{
		Code:      "channel_unavailable",
		Message:   "no WeChat channel gateway is attached in standalone mode",
		Retryable: false,
	}
}

func (g UnavailableGateway) SendText(_ context.Context, _ string, _ SendTextRequest) (SendResult, error) {
	return SendResult{}, g.unavailable()
}

func (g UnavailableGateway) SendImage(_ context.Context, _ string, _ SendImageRequest) (SendResult, error) {
	return SendResult{}, g.unavailable()
}

func (g UnavailableGateway) SendFile(_ context.Context, _ string, _ SendFileRequest) (SendResult, error) {
	return SendResult{}, g.unavailable()
}

func (g UnavailableGateway) SendSticker(_ context.Context, _ string, _ SendStickerRequest) (SendResult, error) {
	return SendResult{}, g.unavailable()
}

func (g UnavailableGateway) ListMessages(_ context.Context, _, _ string, _ int) ([]MessageSummary, error) {
	return nil, g.unavailable()
}

func (g UnavailableGateway) GetMessage(_ context.Context, _, _, _ string) (MessageSummary, error) {
	return MessageSummary{}, g.unavailable()
}

func (g UnavailableGateway) ListChats(_ context.Context, _ string, _ int) ([]ChatSummary, error) {
	return nil, g.unavailable()
}
