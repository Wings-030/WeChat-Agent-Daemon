package native

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"
	"wechat-agent-daemon/internal/mcp"
)

type directoryEntry struct{ ID, DisplayName, Nickname, RoomDisplayName, Username string }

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
	if msg.ID != r.ID || msg.ThreadID != r.Chat || msg.Recall != nil || !r.Valid() {
		return nil, denied
	}
	if r.Tool == "wechat_download_media" {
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
