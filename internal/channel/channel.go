package channel

import (
	"context"
	"time"

	"wechat-agent-daemon/internal/mcp"
)

// EventType identifies normalized inbound channel events.
type EventType string

const (
	EventMessage    EventType = "message"
	EventRecalled   EventType = "recalled"
	EventConnection EventType = "connection"
)

// MessageKind classifies normalized WeChat message types.
type MessageKind string

const (
	KindText    MessageKind = "text"
	KindImage   MessageKind = "image"
	KindVoice   MessageKind = "voice"
	KindFile    MessageKind = "file"
	KindVideo   MessageKind = "video"
	KindSticker MessageKind = "sticker"
	KindNote    MessageKind = "note"
	KindPat     MessageKind = "pat"
	KindOther   MessageKind = "other"
)

// MediaAttachment describes an inbound media item downloaded to a chat sandbox.
type MediaAttachment struct {
	Kind        MessageKind
	LocalPath   string
	MimeType    string
	Filename    string
	DurationSec int
	DownloadErr string
}

// QuoteInfo represents a referenced/quoted message attached to an inbound message.
type QuoteInfo struct {
	MessageID  string
	SenderID   string
	SenderName string
	Text       string
	ImagePath  string
	Recalled   bool
}

// InboundEvent is the channel-agnostic event dispatched into the message pipeline.
type InboundEvent struct {
	Admitted        bool  `json:"-"`
	Persisted       bool  `json:"-"`
	ReceiptID       int64 `json:"-"`
	Logged          bool  `json:"-"`
	Type            EventType
	Channel         string
	AccountID       string
	EventID         string
	ServerID        string
	MessageID       string
	ChatID          string
	IsGroup         bool
	SenderID        string
	SenderName      string
	IsFromSelf      bool
	Kind            MessageKind
	Text            string
	InitialProfile  string `json:",omitempty"`
	PendingMedia    []byte `json:",omitempty"`
	MentionsSelf    bool
	MentionsAll     bool
	Quote           *QuoteInfo
	Attachments     []MediaAttachment
	OccurredAt      time.Time
	ConnectionState string
}

// MediaResolver resolves persisted media descriptors only after admission.
type MediaResolver interface {
	ResolveMedia(context.Context, *InboundEvent)
}

// HealthStatus summarizes live channel connectivity for /status and WebUI.
type HealthStatus struct {
	Channel      string    `json:"channel"`
	Enabled      bool      `json:"enabled"`
	Connected    bool      `json:"connected"`
	AuthRequired bool      `json:"authRequired"`
	AccountID    string    `json:"accountId,omitempty"`
	Detail       string    `json:"detail,omitempty"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// QRLoginSession describes an active QR login flow exposed to WebUI.
type QRLoginSession struct {
	OperationID string `json:"operationId,omitempty"`
	QRCodePNG   []byte `json:"qrCodePng,omitempty"`
	QRCodeURL   string `json:"qrCodeUrl,omitempty"`
	Status      string `json:"status"`
}

// EventHandler consumes normalized inbound events from a Channel adapter.
type EventHandler func(ctx context.Context, ev InboundEvent)

// Channel abstracts a WeChat transport backend (agent-wechat-native or weixin_oc).
type Channel interface {
	Name() string
	Capabilities() mcp.Capabilities
	Start(ctx context.Context, handler EventHandler) error
	Close() error
	Status() HealthStatus

	SendText(ctx context.Context, req mcp.SendTextRequest) (mcp.SendResult, error)
	SendImage(ctx context.Context, req mcp.SendImageRequest) (mcp.SendResult, error)
	SendFile(ctx context.Context, req mcp.SendFileRequest) (mcp.SendResult, error)
	SendSticker(ctx context.Context, req mcp.SendStickerRequest) (mcp.SendResult, error)
	ListMessages(ctx context.Context, chatID string, limit int) ([]mcp.MessageSummary, error)
	GetMessage(ctx context.Context, chatID, messageID string) (mcp.MessageSummary, error)
	ListChats(ctx context.Context, limit int) ([]mcp.ChatSummary, error)
	SendTyping(ctx context.Context, chatID string, typing bool) error
}
