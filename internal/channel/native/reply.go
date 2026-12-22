package native

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
)

// GroupTarget resolves only identities from the current inbound batch, newest first.
func (a *Adapter) GroupTarget(ctx context.Context, account, chat, sender, mode string, ids []string) (mcp.SendTextRequest, error) {
	req := mcp.SendTextRequest{ChatID: chat}
	if !a.cfg.Enabled || account != a.cfg.AccountID || !safeID(chat) || !strings.HasSuffix(chat, "@chatroom") || !safeID(sender) || !config.ValidGroupReply(mode) {
		return req, denied
	}
	if !a.groupMember(ctx, chat, sender) {
		return req, denied
	}
	for i := len(ids) - 1; i >= 0; i-- {
		if !safeID(ids[i]) {
			continue
		}
		m, e := a.fetchMessage(ctx, ids[i])
		if e != nil || m.ID != ids[i] || m.ThreadID != chat || m.Direction != "incoming" || m.Deleted || m.Recall != nil {
			continue
		}
		if m.kind() == channel.KindPat {
			if m.patSender() != sender || !m.Summary.TargetsSelf || sender == m.Summary.PattedID {
				continue
			}
			// A pat never needs a quote or a fallback mention.
			return req, nil
		}
		if m.SenderID != sender {
			continue
		}
		if mode == "plain" {
			return req, nil
		}
		if mode == "quote" && m.ServerID != "" && m.ServerID != "0" {
			req.QuoteMessageID = m.ID
		} else {
			req.MentionUserIDs = []string{sender}
		}
		return req, nil
	}
	return req, denied
}

func (a *Adapter) groupMember(ctx context.Context, chat, sender string) bool {
	raw, e := a.doJSON(ctx, "GET", a.root()+"groups/"+url.PathEscape(chat)+"/members/"+url.PathEscape(sender), nil, "")
	var lookup struct {
		GroupID, State string
		Member         struct{ ID string }
	}
	if e != nil || json.Unmarshal(raw, &lookup) != nil || lookup.GroupID != chat || lookup.State != "present" || lookup.Member.ID != sender {
		return false
	}
	return true
}
