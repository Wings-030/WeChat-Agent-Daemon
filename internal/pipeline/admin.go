package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/channel/native"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/runtime"
)

func adminInstruction(text string) (string, native.ManagementRequest) {
	var q native.ManagementRequest
	if strings.ContainsAny(text, "\r\n") {
		return "", q
	}
	verb, rest, _ := strings.Cut(strings.TrimSpace(text), " ")
	rest = strings.TrimSpace(rest)
	switch verb {
	case "通过好友申请":
		if rest != "" && !strings.ContainsAny(rest, " \t") {
			q.Action, q.ID = "accept", rest
			return "wechat_accept_friend", q
		}
	case "添加好友":
		id, msg, _ := strings.Cut(rest, " ")
		if id != "" && strings.TrimSpace(msg) != "" {
			q.Action, q.Search, q.Message = "apply", id, strings.TrimSpace(msg)
			return "wechat_add_friend", q
		}
	}
	return "", q
}

func adminText(cfg *config.Config, b DebouncedBatch) (string, bool) {
	if b.Profile != runtime.ProfileAdminPrivate || b.IsGroup || b.SenderID == "" || b.SenderID != b.ChatID || len(b.Items) == 0 || !cfg.Channels.Native.Enabled || cfg.Channels.Native.AccountID == "" {
		return "", false
	}
	if runtime.DetermineProfile(cfg.Admins, b.Channel, b.SenderID, false) != runtime.ProfileAdminPrivate {
		return "", false
	}
	item := b.Items[len(b.Items)-1]
	if item.MessageID == "" {
		return "", false
	}
	text := item.Text
	if item.Kind != channel.KindText || item.Quote != nil {
		text = ""
	}
	switch b.Channel {
	case "native":
		return text, b.AccountID == cfg.Channels.Native.AccountID
	case "weixinoc":
		if !cfg.Channels.WeixinOC.Enabled || b.AccountID != cfg.Channels.WeixinOC.BotID || VerifiedOwner(cfg) == "" || cfg.Admins.MemoryOwner[3] != b.SenderID {
			return "", false
		}
		return strings.CutPrefix(text, "Native "+cfg.Channels.Native.AccountID+" ")
	}
	return "", false
}

func (e *Engine) adminTurn(cfg *config.Config, b DebouncedBatch, valid func() bool) *mcp.AdminTurn {
	text, ok := adminText(cfg, b)
	if !ok || e.channels == nil || e.store == nil {
		return nil
	}
	ch, _ := e.channels.Get("native")
	adapter, ok := ch.(*native.Adapter)
	if !ok {
		return nil
	}
	account := cfg.Channels.Native.AccountID
	item := b.Items[len(b.Items)-1]
	current := func() bool {
		now := e.cfgFn()
		live, _ := e.channels.Get("native")
		_, bound := adminText(now, b)
		return bound && live == adapter && now.Channels.Native == cfg.Channels.Native && now.Admins.MemoryOwner == cfg.Admins.MemoryOwner && valid()
	}
	name, write := adminInstruction(text)
	write.Account = account
	write.RequestID = fmt.Sprintf("admin-%x", sha256.Sum256([]byte(strings.Join([]string{b.Channel, b.AccountID, b.SenderID, item.MessageID, account}, "\x00"))))
	return &mcp.AdminTurn{Write: name, Valid: current, Call: func(ctx context.Context, tool, search, cursor string) (any, error) {
		allowed := func() bool {
			if ctx.Err() != nil || !current() {
				return false
			}
			recalled, err := e.store.IsRecalled(ctx, b.Channel, b.ChatID, item.MessageID)
			return err == nil && !recalled
		}
		if !allowed() {
			return nil, context.Canceled
		}
		auth := native.Authority{Account: account, Actor: b.SenderID, Entry: "mcp", Allowed: native.Read, Valid: allowed}
		q := native.ManagementRequest{Account: account, Search: search, Cursor: cursor}
		switch tool {
		case "wechat_contacts":
			q.Action = "contacts"
		case "wechat_friend_requests":
			q.Action = "requests"
		case "wechat_discover_contact":
			q.Action = "discover"
		default:
			if name == "" || tool != name {
				return nil, context.Canceled
			}
			q = write
			auth.Allowed |= native.Admin
			if q.Action == "accept" {
				row, err := adapter.Manage(ctx, auth, native.ManagementRequest{Account: account, Action: "request", ID: q.ID})
				var candidate struct {
					ID, Version string
					Actionable  bool
				}
				if err != nil || json.Unmarshal(row.Data, &candidate) != nil || candidate.ID != q.ID || !candidate.Actionable || candidate.Version == "" {
					return nil, &mcp.GatewayError{Code: "not_found"}
				}
				q.Version = candidate.Version
			}
		}
		result, err := adapter.Manage(ctx, auth, q)
		if result.Operation != nil {
			return result.Operation, nil
		}
		if err != nil || !allowed() {
			return nil, &mcp.GatewayError{Code: "permission_denied"}
		}
		if q.Action == "discover" {
			var match struct{ ContactID, DisplayName string }
			if err = json.Unmarshal(result.Data, &match); err != nil {
				return nil, err
			}
			return match, nil
		}
		return result.Data, nil
	}}
}
