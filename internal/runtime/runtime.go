package runtime

import (
	"context"
	"errors"
	"time"

	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/store"
)

// Profile represents the capability tier assigned to a chat turn. There are
// only two tiers: the configured administrator ID (any chat) and everyone else.
type Profile string

const (
	// ProfilePublic restricts external contacts and groups to safe chat capabilities.
	ProfilePublic Profile = "chat_public"
	// ProfileAdmin grants full Antigravity capabilities to the configured
	// administrator ID in any chat. The legacy value keeps stored sessions
	// and schedules compatible.
	ProfileAdmin Profile = "admin_private"
)

func (p Profile) IsAdmin() bool { return p == ProfileAdmin }

// EventType classifies streaming runtime events emitted during a turn.
type EventType string

const (
	EventThought    EventType = "thought"
	EventTextDelta  EventType = "text_delta"
	EventToolCall   EventType = "tool_call"
	EventToolUpdate EventType = "tool_update"
	EventPermission EventType = "permission"
	EventUsage      EventType = "usage"
	EventDone       EventType = "done"
	EventError      EventType = "error"
)

var (
	// ErrAuthRequired indicates the CLI runtime has no valid login/OAuth credentials.
	ErrAuthRequired = errors.New("runtime: authentication required")
	// ErrQuotaExceeded indicates upstream model quota or rate limits were hit.
	ErrQuotaExceeded = errors.New("runtime: quota exceeded")
	// ErrSessionClosed indicates the underlying session was closed.
	ErrSessionClosed = errors.New("runtime: session closed")
	// ErrSessionNotFound indicates no persisted or active session exists.
	ErrSessionNotFound = errors.New("runtime: session not found")
	// ErrTurnTimeout indicates a turn exceeded its configured deadline.
	ErrTurnTimeout = errors.New("runtime: turn timeout")
	// ErrProcessExited indicates the CLI child process exited unexpectedly.
	ErrProcessExited = errors.New("runtime: child process exited")
	// ErrPermissionDenied indicates a tool invocation was blocked by host policy.
	ErrPermissionDenied = errors.New("runtime: permission denied")
)

// MCPServerSpec describes an HTTP MCP server mounted into an Agent session.
type MCPServerSpec struct {
	Name    string
	URL     string
	Headers map[string]string
}

// ImageInput carries an inbound image attachment for multimodal turns.
type ImageInput struct {
	MimeType string
	Data     []byte
}

// AudioInput carries an inbound voice attachment for multimodal turns.
type AudioInput struct {
	MimeType string
	Data     []byte
}

// BindMCP enables a process-local endpoint for one turn. The adapter retains
// only the opaque key and calls release even if session setup fails.
type BindMCP func(previous string) (key string, server MCPServerSpec, release func(), err error)

// SessionSpec identifies the WeChat chat, security tier, and session setup.
type SessionSpec struct {
	Audience         *memory.Audience
	Valid            func() bool
	SetOutputDir     func(string)
	Channel          string
	ChatID           string
	SenderID         string
	Profile          Profile
	ModelID          string
	SystemPrompt     string
	MediaSandboxDir  string
	MCPServers       []MCPServerSpec
	BindMCP          BindMCP
	ColdStartHistory []store.ChatLog
}

// PromptInput provides the user turn text, attachments, and injected contexts.
type PromptInput struct {
	Text          string
	Images        []ImageInput
	Audio         []AudioInput
	MemoryContext string
	// AdminProfile carries the administrator's long-term profile for this turn
	// only, so it never invalidates the stable system prompt hash.
	AdminProfile string
	// TurnNotes carries per-turn instructions such as the active sticker policy.
	TurnNotes string
	// RecoverText merges fallback logs into this turn only if the saved session could not load.
	RecoverText func([]store.ChatLog) string
}

// ToolCallSummary captures tool execution and policy decision details for audit.
type ToolCallSummary struct {
	ID       string `json:"id,omitempty"`
	Name     string `json:"name"`
	Kind     string `json:"kind,omitempty"`
	Status   string `json:"status,omitempty"`
	Decision string `json:"decision,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// UsageInfo reports token usage for a turn when provided by the CLI runtime.
type UsageInfo struct {
	InputTokens  int64 `json:"inputTokens,omitempty"`
	OutputTokens int64 `json:"outputTokens,omitempty"`
	TotalTokens  int64 `json:"totalTokens,omitempty"`
}

// TurnEvent represents a single streaming notification from AgentRuntime.RunTurn.
type TurnEvent struct {
	Type  EventType
	Text  string
	Tool  *ToolCallSummary
	Usage *UsageInfo
	Err   error
}

// TurnResult contains the completed output of a single Agent turn.
type TurnResult struct {
	SessionID  string
	Text       string
	StopReason string
	ToolCalls  []ToolCallSummary
	Usage      UsageInfo
	Duration   time.Duration
}

// AgentRuntime defines the protocol-agnostic interface for Agent CLI adapters.
type AgentRuntime interface {
	Name() string
	RunTurn(ctx context.Context, spec SessionSpec, input PromptInput, onEvent func(TurnEvent)) (TurnResult, error)
	ResetSession(ctx context.Context, channel, chatID string) error
	CancelTurn(ctx context.Context, channel, chatID string) error
	Close() error
}

// MemoryFact is a long-term memory proposed by the background classifier. The
// Go host decides privacy level, audience and whether each source is valid;
// these fields are suggestions only.
type MemoryFact struct {
	Index                int
	Kind, Content, Other string
	Importance           float64
	Confidence           float64
	Sources              []int
}
