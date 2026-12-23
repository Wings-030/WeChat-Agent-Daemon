package runtime

import (
	"slices"
	"strings"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/scheduler"
)

// IsAdmin reports whether the verified sender is the configured administrator.
// It uses the channel's sender identity, never the room ID or nickname.
func IsAdmin(admins config.AdminsConfig, channel, senderID string, isGroup bool) bool {
	sender := strings.TrimSpace(senderID)
	if sender == "" || strings.HasSuffix(sender, "@chatroom") {
		return false
	}

	var list []string
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "native":
		list = admins.NativeIDs
	case "weixinoc", "weixin_oc":
		// QR login binds one private owner. Group members never elevate.
		if isGroup || len(admins.WeixinOCIDs) != 1 {
			return false
		}
		list = admins.WeixinOCIDs
	default:
		return false
	}

	for _, id := range list {
		if strings.TrimSpace(id) == sender {
			return true
		}
	}
	return false
}

// TurnPermissions travels by value with a single input. Admin records the
// effective privilege of this turn. Live revocation still uses SessionSpec.Valid.
type TurnPermissions struct {
	Channel   string
	SenderID  string
	Admin     bool
	DraftOnly bool
}

const webUISender = "webui_admin"

// ProactivePermissions uses the verified execution role for automated actions.
// Drafts keep their audience for reads but never run as administrators.
func ProactivePermissions(channel string, executionAdmin, draft bool) TurnPermissions {
	return TurnPermissions{Channel: channel, SenderID: webUISender, Admin: executionAdmin && !draft, DraftOnly: draft}
}

// IsNativeAdmin identifies an actual Native administrator speaking this turn.
// Automated turns can have Admin privileges without an administrator speaker.
func (p TurnPermissions) IsNativeAdmin() bool {
	return p.Channel == "native" && p.Admin && !p.DraftOnly &&
		p.SenderID != "" && p.SenderID != webUISender && !strings.HasSuffix(p.SenderID, "@chatroom")
}

// ScheduleAllowed decides whether a task target is authorized by its current
// owner. The configured administrator may schedule any chat on the native
// channel; everyone else is limited to their own conversation.
func ScheduleAllowed(c *config.Config, t scheduler.Target) bool {
	if t.Owner == "" || t.Chat == "" || t.Account == "" || t.Owner == webUISender {
		return false
	}
	admin := IsAdmin(c.Admins, t.Channel, t.Owner, false)
	if t.Channel == "weixinoc" {
		return admin && c.Channels.WeixinOC.Enabled && c.Channels.WeixinOC.BotID == t.Account
	}
	if t.Channel != "native" || !c.Channels.Native.Enabled || c.Channels.Native.AccountID != t.Account {
		return false
	}
	if admin {
		return true
	}
	group := strings.HasSuffix(t.Chat, "@chatroom")
	if group || t.Owner != t.Chat {
		return false
	}
	return c.Access.DMMode == "open" || (c.Access.DMMode == "whitelist" && slices.Contains(c.Access.DMWhitelist, t.Chat))
}
