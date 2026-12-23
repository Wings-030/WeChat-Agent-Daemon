package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/runtime"
)

// Scheduled administrators can explicitly read other groups without
// granting automated turns the identity of a live Native speaker.
func (b SessionBinding) canReadOtherGroups() bool {
	return b.IsNativeAdmin() || (b.scheduled && b.Channel == "native" && b.Admin && !b.DraftOnly)
}

func (s *Server) historyAccount(b SessionBinding) string {
	if s.state == nil || s.memory == nil || s.config == nil || b.Valid == nil || !b.Capabilities.ReadMessages || b.Channel != "native" || b.Audience == nil || !(b.canReadOtherGroups() || (strings.HasSuffix(b.ChatID, "@chatroom") && b.Audience.Group)) {
		return ""
	}
	cfg := s.config()
	if cfg == nil || !cfg.Channels.Native.Enabled {
		return ""
	}
	account := cfg.Channels.Native.AccountID
	if b.Audience.Window != memory.Window(b.Channel, account, b.ChatID) {
		return ""
	}
	return account
}

func historyTool(b SessionBinding) toolDefinition {
	props := map[string]any{
		"before":  map[string]any{"type": "integer", "minimum": 1},
		"limit":   map[string]any{"type": "integer", "minimum": 1, "maximum": 50},
		"keyword": stringProp(),
		"since":   stringProp(),
		"until":   stringProp(),
	}
	if b.canReadOtherGroups() {
		props["chat_id"] = stringProp()
	}
	var required []string
	if b.canReadOtherGroups() && !strings.HasSuffix(b.ChatID, "@chatroom") {
		required = []string{"chat_id"}
	}
	return defineTool("wechat_group_history", props, required)
}

func (s *Server) participant(b SessionBinding, id string) ParticipantRole {
	role := ParticipantRole{IsCurrentRequester: id != "" && id == b.SenderID}
	if s.config != nil {
		if cfg := s.config(); cfg != nil {
			role.IsAdmin = runtime.IsAdmin(cfg.Admins, b.Channel, id, true)
		}
	}
	return role
}

func (s *Server) labelMessage(b SessionBinding, msg *MessageSummary) {
	if !strings.HasSuffix(msg.ChatID, "@chatroom") {
		return
	}
	msg.ParticipantRole = s.participant(b, msg.SenderID)
	if msg.QuoteSenderID != "" {
		role := s.participant(b, msg.QuoteSenderID)
		msg.QuoteRole = &role
	}
}

func (s *Server) patResults(ctx context.Context, b SessionBinding, chat string) map[string]string {
	if !b.IsNativeAdmin() || s.state == nil || s.config == nil || !strings.HasSuffix(chat, "@chatroom") {
		return nil
	}
	results, _ := s.state.RecentPatResults(ctx, chat)
	return results
}

func (s *Server) labelMessages(ctx context.Context, b SessionBinding, chat string, msgs []MessageSummary) {
	var results map[string]string
	loaded := false
	for i := range msgs {
		msg := &msgs[i]
		s.labelMessage(b, msg)
		msg.PatBack = ""
		if msg.Type != "pat" || msg.ChatID != chat || msg.MessageID == "" {
			continue
		}
		if !loaded {
			results = s.patResults(ctx, b, chat)
			loaded = true
		}
		if len(results) > 0 {
			window := memory.Window(b.Channel, s.config().Channels.Native.AccountID, chat)
			msg.PatBack = results[patSourceKey(window, msg.MessageID)]
		}
	}
}

type historyLine struct {
	PatBack string `json:"patBack,omitempty"`
	ParticipantRole
	At     string `json:"at"`
	Sender string `json:"sender"`
	Text   string `json:"text"`
}
type historyPage struct {
	Messages []historyLine `json:"messages"`
	Next     int64         `json:"next_before,omitempty"`
}

func (s *Server) groupHistory(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	account := s.historyAccount(b)
	denied := errors.New("history unavailable")
	if account == "" || !b.Valid() {
		return nil, "permission_denied", denied
	}
	chat := b.ChatID
	if _, explicit := args["chat_id"]; explicit {
		if !b.canReadOtherGroups() {
			return nil, "permission_denied", denied
		}
		chat = strings.TrimSpace(strArg(args, "chat_id"))
	}
	if !safeID(chat) || !strings.HasSuffix(chat, "@chatroom") {
		return nil, "permission_denied", denied
	}
	window := memory.Window(b.Channel, account, chat)
	q := struct {
		ChatID       string `json:"chat_id"`
		Before       int64
		Limit        int
		Keyword      string
		Since, Until time.Time
	}{Before: math.MaxInt64, Limit: 20, Since: time.Unix(0, 0), Until: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)}
	raw, err := json.Marshal(args)
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err != nil || dec.Decode(&q) != nil || q.Before < 1 || q.Limit < 1 || q.Limit > 50 || len(q.Keyword) > 512 || !q.Since.Before(q.Until) {
		return nil, "invalid_args", errors.New("invalid history filter")
	}
	logs, err := s.state.GroupHistoryPage(ctx, account, chat, q.Before, q.Since.UnixMilli(), q.Until.UnixMilli(), strings.TrimSpace(q.Keyword), q.Limit+1)
	if err != nil {
		return nil, "history_error", err
	}
	page := historyPage{Messages: []historyLine{}}
	results := s.patResults(ctx, b, chat)
	left := 12000
	for i, l := range logs {
		if i == q.Limit || left <= 0 {
			page.Next = logs[i-1].ID
			break
		}
		if l.MessageID != "" {
			blocked, err := s.memory.Forgotten(ctx, window, l.MessageID)
			if err != nil {
				return nil, "history_error", err
			}
			if blocked {
				continue
			}
		}
		sender := l.SenderName
		if sender == "" {
			sender = l.SenderID
		}
		text := []rune(l.Content)
		if len(text) > 2000 {
			text = append(text[:2000], '…')
		}
		if len(text) > left && i > 0 {
			page.Next = logs[i-1].ID
			break
		}
		left -= len(text)
		line := historyLine{ParticipantRole: s.participant(b, l.SenderID), At: l.OccurredAt.Local().Format(time.RFC3339), Sender: sender, Text: string(text)}
		if len(results) > 0 && l.MsgType == "pat" {
			line.PatBack = results[patSourceKey(window, l.MessageID)]
		}
		page.Messages = append(page.Messages, line)
	}
	if ctx.Err() != nil || !b.Valid() || s.historyAccount(b) != account {
		return nil, "permission_denied", denied
	}
	slices.Reverse(page.Messages)
	return page, "", nil
}

func (s *Server) historyTools(b SessionBinding) []toolDefinition {
	var tools []toolDefinition
	caps := b.Capabilities
	if s.historyAccount(b) != "" {
		tools = append(tools, historyTool(b))
	}
	if caps.ReadMessages {
		tools = append(tools,
			defineTool("wechat_list_messages", map[string]any{
				"chat_id": stringProp(),
				"limit":   map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
			}, nil),
			defineTool("wechat_get_message", map[string]any{
				"message_id": stringProp(),
				"chat_id":    stringProp(),
			}, []string{"message_id"}),
		)
	}
	if caps.ListChats && b.Admin {
		tools = append(tools, defineTool("wechat_list_chats", map[string]any{
			"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
		}, nil))
	}

	return tools
}

func (s *Server) callListMessages(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	chatID, code, err := s.resolveTargetChatID(b, args)
	if err != nil {
		return nil, code, err
	}
	limit := intArg(args, "limit", 20)
	msgs, err := s.gateway.ListMessages(ctx, b.Channel, chatID, limit)
	if err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	msgs = slices.Clone(msgs)
	for _, msg := range msgs {
		if msg.ChatID != chatID || chatID == "" {
			return nil, "permission_denied", errors.New("message unavailable")
		}
	}
	s.labelMessages(ctx, b, chatID, msgs)
	return map[string]any{"messages": msgs}, "", nil
}

func (s *Server) callGetMessage(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	chatID, code, err := s.resolveTargetChatID(b, args)
	if err != nil {
		return nil, code, err
	}
	msgID := strings.TrimSpace(strArg(args, "message_id"))
	if msgID == "" {
		return nil, "invalid_arguments", errors.New("message_id is required")
	}
	msg, err := s.gateway.GetMessage(ctx, b.Channel, chatID, msgID)
	if err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	if msg.ChatID != chatID || msg.MessageID != msgID {
		return nil, "permission_denied", errors.New("message unavailable")
	}
	msgs := []MessageSummary{msg}
	s.labelMessages(ctx, b, chatID, msgs)
	return msgs[0], "", nil
}

func (s *Server) callListChats(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	limit := intArg(args, "limit", 20)
	chats, err := s.gateway.ListChats(ctx, b.Channel, limit)
	if err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	return map[string]any{"chats": chats}, "", nil
}
