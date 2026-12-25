package native

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/prompt"
)

type directoryEntry = mcp.DirectoryEntry

// ContactName resolves the display name of a contact from the directory.
// Native message events carry no sender name, so identity observation uses
// this fallback to keep human-readable aliases in the memory graph.
func (a *Adapter) ContactName(ctx context.Context, chatID string) string {
	if !safeID(chatID) {
		return ""
	}
	base := "/v1/accounts/" + url.PathEscape(a.cfg.AccountID) + "/"
	raw, err := a.doJSON(ctx, http.MethodGet, base+"contacts/"+url.PathEscape(chatID), nil, "")
	if err != nil {
		return ""
	}
	var rec directoryEntry
	if json.Unmarshal(raw, &rec) != nil || rec.ID != chatID {
		return ""
	}
	if rec.DisplayName != "" {
		return rec.DisplayName
	}
	return rec.Nickname
}

func (a *Adapter) directory(ctx context.Context, base string, r mcp.NativeRequest) (any, error) {
	id := r.Chat
	path := "threads/" + url.PathEscape(id)
	switch r.Tool {
	case "wechat_get_contact":
		id = r.ID
		path = "contacts/" + url.PathEscape(id)
	case "wechat_get_group":
		path = "groups/" + url.PathEscape(id)
	case "wechat_group_members":
		path = "groups/" + url.PathEscape(id) + "/members?limit=100"
	}
	raw, err := a.doJSON(ctx, "GET", base+path, nil, "")
	if err != nil {
		return nil, err
	}
	if r.Tool == "wechat_group_members" {
		var page struct{ Items []directoryEntry }
		if err = json.Unmarshal(raw, &page); err != nil {
			return nil, err
		}
		return page.Items, nil
	}
	var record directoryEntry
	if json.Unmarshal(raw, &record) != nil || record.ID != id {
		return nil, &mcp.GatewayError{Code: "permission_denied"}
	}
	return record, nil
}

func (a *Adapter) messageAction(ctx context.Context, base string, r mcp.NativeRequest) (any, error) {
	msg, err := a.fetchMessage(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	denied := &mcp.GatewayError{Code: "permission_denied"}
	if msg.ID != r.ID || msg.ThreadID != r.Chat || msg.Deleted || msg.Recall != nil || !r.Valid() {
		return nil, denied
	}
	if r.Tool == "wechat_download_media" {
		if msg.kind() == channel.KindNote {
			return nil, &mcp.GatewayError{Code: "unsupported"}
		}
		if a.sandbox == nil {
			return nil, denied
		}
		att := a.downloadMessageMedia(ctx, r.ID, r.Chat, msg.kind(), msg.DurationSec)
		if att.DownloadErr != "" || att.LocalPath == "" {
			return nil, &mcp.GatewayError{Code: "not_found"}
		}
		return map[string]string{"path": att.LocalPath}, nil
	}
	if msg.Direction != "outgoing" || msg.ServerID == "" {
		return nil, denied
	}
	raw, err := a.doJSON(ctx, "POST", base+"messages/"+url.PathEscape(msg.ID)+"/recall", map[string]string{"serverId": msg.ServerID}, newIdempotencyKey("recall"))
	if err != nil {
		return nil, err
	}
	var op struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	if json.Unmarshal(raw, &op) != nil || op.ID == "" {
		return nil, &mcp.GatewayError{Code: "send_unconfirmed"}
	}
	poll, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for op.State == "pending" || op.State == "queued" || op.State == "running" {
		select {
		case <-poll.Done():
			return nil, &mcp.GatewayError{Code: "send_unconfirmed"}
		case <-time.After(250 * time.Millisecond):
		}
		op.State, err = a.PollAccountOperation(poll, op.ID)
		if err != nil {
			return nil, err
		}
	}
	if op.State != "succeeded" {
		return nil, &mcp.GatewayError{Code: "send_unconfirmed"}
	}
	return map[string]string{"id": op.ID, "state": op.State}, nil
}

// ListMessages queries GET /v1/accounts/{a}/threads/{thread}/messages.
func (a *Adapter) ListMessages(ctx context.Context, chatID string, limit int) ([]mcp.MessageSummary, error) {
	return a.searchMessages(ctx, chatID, limit, "")
}

func (a *Adapter) searchMessages(ctx context.Context, chatID string, limit int, query string) ([]mcp.MessageSummary, error) {
	if limit <= 0 {
		limit = 20
	}
	path := fmt.Sprintf("/v1/accounts/%s/threads/%s/messages?limit=%d",
		url.PathEscape(a.cfg.AccountID), url.PathEscape(chatID), limit)
	if query != "" {
		path += "&search=" + url.QueryEscape(query)
	}
	raw, err := a.doJSON(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nil, err
	}
	var resp struct {
		Items []nativeMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("native: decode messages: %w", err)
	}
	out := make([]mcp.MessageSummary, 0, len(resp.Items))
	for _, m := range resp.Items {
		if m.Deleted {
			continue
		}
		if chatID == "" || m.ThreadID != chatID || (m.AccountID != "" && m.AccountID != a.cfg.AccountID) {
			return nil, &mcp.GatewayError{Code: "permission_denied", Message: "message unavailable"}
		}
		if m.Recall == nil {
			out = append(out, m.toSummary())
		}
	}
	return out, nil
}

// GetMessage fetches GET /v1/accounts/{a}/messages/{id}.
func (a *Adapter) GetMessage(ctx context.Context, chatID, messageID string) (mcp.MessageSummary, error) {
	msg, err := a.fetchMessage(ctx, messageID)
	if err != nil {
		return mcp.MessageSummary{}, err
	}
	if msg.Deleted || msg.Recall != nil || strings.TrimSpace(chatID) == "" || msg.ThreadID != chatID || msg.ID != messageID {
		return mcp.MessageSummary{}, &mcp.GatewayError{Code: "permission_denied", Message: "message unavailable"}
	}
	return msg.toSummary(), nil
}

// ListChats fetches GET /v1/accounts/{a}/threads.
func (a *Adapter) ListChats(ctx context.Context, limit int) ([]mcp.ChatSummary, error) {
	if limit <= 0 {
		limit = 20
	}
	path := fmt.Sprintf("/v1/accounts/%s/threads?limit=%d",
		url.PathEscape(a.cfg.AccountID), limit)
	raw, err := a.doJSON(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nil, err
	}
	var resp struct {
		Items []struct {
			ID          string `json:"id"`
			Kind        string `json:"kind"`
			DisplayName string `json:"displayName"`
			Deleted     bool   `json:"deleted"`
			LastMessage *struct {
				CreatedAt string `json:"createdAt"`
			} `json:"lastMessage"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("native: decode threads: %w", err)
	}
	out := make([]mcp.ChatSummary, 0, len(resp.Items))
	for _, t := range resp.Items {
		if t.Deleted {
			continue
		}
		var ts time.Time
		if t.LastMessage != nil && t.LastMessage.CreatedAt != "" {
			ts, _ = time.Parse(time.RFC3339, t.LastMessage.CreatedAt)
		}
		out = append(out, mcp.ChatSummary{
			ChatID:     t.ID,
			Name:       t.DisplayName,
			IsGroup:    t.Kind == "group" || strings.HasSuffix(t.ID, "@chatroom"),
			LastActive: ts,
		})
	}
	return out, nil
}

type nativeMessage struct {
	AccountID      string    `json:"accountId"`
	Body           string    `json:"body"`
	Recall         *struct{} `json:"recall"`
	Deleted        bool      `json:"deleted"`
	ID             string    `json:"id"`
	ServerID       string    `json:"serverId"`
	ThreadID       string    `json:"threadId"`
	Direction      string    `json:"direction"`
	SenderID       string    `json:"senderId"`
	SenderName     string    `json:"senderName"`
	Type           int       `json:"type"`
	AppMessageType int       `json:"appMessageType"`
	Summary        *struct {
		Kind        string `json:"kind"`
		Title       string `json:"title"`
		Excerpt     string `json:"excerpt"`
		FromID      string `json:"fromId"`
		PattedID    string `json:"pattedId"`
		TargetsSelf bool   `json:"targetsSelf"`
	} `json:"summary"`
	Text        string `json:"text"`
	Content     string `json:"content"`
	DurationSec int    `json:"durationSeconds"`
	CreatedAt   string `json:"createdAt"`
	TimestampMS int64  `json:"timestampMs"`
	Mentions    *struct {
		State   string   `json:"state"`
		UserIDs []string `json:"userIds"`
		Self    *bool    `json:"self"`
		All     *bool    `json:"all"`
	} `json:"mentions"`
	Quote *struct {
		ServerID      string `json:"serverId"`
		MessageID     string `json:"messageId"`
		State         string `json:"state"`
		SenderID      string `json:"senderId"`
		SenderName    string `json:"senderName"`
		EmbeddedText  string `json:"embeddedText"`
		EmbeddedImage bool   `json:"embeddedImage"`
		Type          int    `json:"type"`
	} `json:"quote"`
}

func (m nativeMessage) resolvedText() string {
	if m.Deleted || m.Recall != nil {
		return ""
	}
	if m.kind() == channel.KindNote {
		// Native renders the same preview in body. Never append it to the
		// structured fields or expose raw app message content as note text.
		if s := m.Summary; s != nil && s.Kind == "note" {
			title, excerpt := strings.TrimSpace(s.Title), strings.TrimSpace(s.Excerpt)
			if title != "" || excerpt != "" {
				return prompt.NotePreview(title, excerpt)
			}
		}
		body := strings.TrimSpace(m.Body)
		if body == "" {
			body = strings.TrimSpace(m.Text)
		}
		return prompt.NotePreview("", strings.TrimSpace(strings.TrimPrefix(body, "[Note]")))
	}
	if m.Body != "" {
		return m.Body
	}
	if m.Text != "" {
		return m.Text
	}
	return m.Content
}

func (m nativeMessage) resolvedTime() time.Time {
	if m.TimestampMS > 0 {
		return time.UnixMilli(m.TimestampMS).UTC()
	}
	if m.CreatedAt != "" {
		if ts, err := time.Parse(time.RFC3339, m.CreatedAt); err == nil {
			return ts.UTC()
		}
	}
	return time.Now().UTC()
}

// canQuote mirrors Native v4.10.1 quote_send.rs for text replies. The
// normalized KindOther includes both quotable links and unsupported app types.
func (m nativeMessage) canQuote() bool {
	id, err := strconv.ParseUint(m.ServerID, 10, 64)
	if err != nil || id == 0 || strings.HasPrefix(m.ServerID, "0") {
		return false
	}
	switch m.Type {
	case 1, 3, 34, 42, 43, 47, 48:
		return true
	case 49:
		switch m.AppMessageType {
		case 1, 3, 4, 5, 6, 8, 19, 51, 57, 87:
			return true
		}
	}
	return false
}

func (m nativeMessage) kind() channel.MessageKind {
	switch m.Type {
	case 1:
		return channel.KindText
	case 3:
		return channel.KindImage
	case 34:
		return channel.KindVoice
	case 43:
		return channel.KindVideo
	case 47:
		return channel.KindSticker
	case 49:
		switch m.AppMessageType {
		case 6:
			return channel.KindFile
		case 24:
			return channel.KindNote
		case 57:
			return channel.KindText
		case 62:
			return channel.KindPat
		default:
			return channel.KindOther
		}
	default:
		return channel.KindOther
	}
}

// Group pats can have no top-level sender. Never infer identities from
// display names, rendered sentences or a member's customizable pat suffix.
func (m nativeMessage) patSender() string {
	s := m.Summary
	if m.Type != 49 || m.AppMessageType != 62 || s == nil || s.Kind != "pat" || !safeID(s.FromID) || !safeID(s.PattedID) || strings.HasSuffix(s.FromID, "@chatroom") || (m.SenderID != "" && m.SenderID != s.FromID) {
		return ""
	}
	return s.FromID
}

func (m nativeMessage) toSummary() mcp.MessageSummary {
	sender := m.SenderID
	if m.kind() == channel.KindPat {
		sender = m.patSender()
	}
	var quote string
	if m.Quote != nil && !strings.EqualFold(m.Quote.State, "recalled") {
		quote = m.Quote.SenderID
	}
	return mcp.MessageSummary{
		QuoteSenderID: quote,
		MessageID:     m.ID,
		ChatID:        m.ThreadID,
		SenderID:      sender,
		SenderName:    m.SenderName,
		Type:          string(m.kind()),
		Text:          m.resolvedText(),
		Timestamp:     m.resolvedTime(),
	}
}

func (a *Adapter) fetchMessage(ctx context.Context, messageID string) (nativeMessage, error) {
	path := fmt.Sprintf("/v1/accounts/%s/messages/%s",
		url.PathEscape(a.cfg.AccountID), url.PathEscape(messageID))
	raw, err := a.doJSON(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nativeMessage{}, err
	}
	var msg nativeMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return nativeMessage{}, fmt.Errorf("native: decode message %s: %w", messageID, err)
	}
	if msg.AccountID != "" && msg.AccountID != a.cfg.AccountID {
		return nativeMessage{}, denied
	}
	return msg, nil
}
