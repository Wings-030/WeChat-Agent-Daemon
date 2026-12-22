package runtime

import (
	"testing"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/scheduler"
)

func TestIsAdmin(t *testing.T) {
	admins := config.AdminsConfig{
		NativeIDs:   []string{"wxid_admin_1"},
		WeixinOCIDs: []string{"oc_admin_1"},
	}

	if !IsAdmin(admins, "native", "wxid_admin_1", false) {
		t.Fatal("native administrator DM must be admin")
	}
	if !IsAdmin(admins, "weixinoc", "oc_admin_1", false) {
		t.Fatal("weixinoc administrator DM must be admin")
	}
	if !IsAdmin(admins, "native", "wxid_admin_1", true) {
		t.Fatal("native administrator inside a group must be admin")
	}
	if IsAdmin(admins, "native", "wxid_friend", false) {
		t.Fatal("non-admin DM must not be admin")
	}
}

func TestWeixinOCPrivateOwner(t *testing.T) {
	for _, tc := range []struct {
		owners []string
		sender string
		group  bool
	}{
		{nil, "stranger", false},
		{[]string{"owner"}, "stranger", false},
		{[]string{"owner"}, "owner", true},
		{[]string{"owner", "other"}, "owner", false},
		{[]string{"group@chatroom"}, "group@chatroom", false},
	} {
		if IsAdmin(config.AdminsConfig{WeixinOCIDs: tc.owners}, "weixinoc", tc.sender, tc.group) {
			t.Fatalf("unexpected admin identity for %+v", tc)
		}
	}
}

func TestScheduleAllowedForCurrentOwner(t *testing.T) {
	c := config.Default()
	c.Channels.Native.Enabled = true
	c.Channels.Native.AccountID = "acct"
	c.Admins.NativeIDs = []string{"owner"}
	c.Access.DMMode = "whitelist"
	c.Access.DMWhitelist = []string{"friend"}
	c.Channels.WeixinOC.Enabled = true
	c.Channels.WeixinOC.BotID = "bot"
	c.Admins.WeixinOCIDs = []string{"oc-owner"}
	for _, tc := range []struct {
		channel, account, owner, chat string
		want                          bool
	}{
		{"native", "acct", "owner", "g@chatroom", true},
		{"native", "acct", "friend", "g@chatroom", false},
		{"native", "acct", "friend", "friend", true},
		{"native", "acct", "stranger", "stranger", false},
		{"native", "acct", "stranger", "friend", false},
		{"native", "acct", "webui_admin", "friend", false},
		{"weixinoc", "bot", "oc-owner", "oc-owner", true},
		{"weixinoc", "bot", "other", "oc-owner", false},
	} {
		target := scheduler.Target{Channel: tc.channel, Account: tc.account, Owner: tc.owner, Chat: tc.chat}
		if ScheduleAllowed(c, target) != tc.want {
			t.Errorf("unexpected permission for %+v", target)
		}
	}
	c.Admins.NativeIDs = nil
	if ScheduleAllowed(c, scheduler.Target{Channel: "native", Account: "acct", Owner: "owner", Chat: "g@chatroom"}) {
		t.Fatal("revoked owner still allowed")
	}
}

func TestProactivePermissions(t *testing.T) {
	for _, channel := range []string{"native", "weixinoc"} {
		for _, tc := range []struct{ targetAdmin, draft, wantAdmin bool }{
			{true, false, true},
			{false, false, false},
			{true, true, false},
			{false, true, false},
		} {
			p := ProactivePermissions(channel, tc.targetAdmin, tc.draft)
			if p.Channel != channel || p.SenderID != "webui_admin" || p.Admin != tc.wantAdmin || p.DraftOnly != tc.draft || p.IsNativeAdmin() {
				t.Errorf("targetAdmin=%v draft=%v: %+v", tc.targetAdmin, tc.draft, p)
			}
		}
	}
}
