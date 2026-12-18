package pipeline

import (
	"testing"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/runtime"
)

func TestBoundAdminInstructions(t *testing.T) {
	c := config.Default()
	c.Channels.Native.Enabled = true
	c.Channels.Native.AccountID = "n"
	c.Admins.NativeIDs = []string{"owner"}
	c.Channels.WeixinOC.Enabled = true
	c.Channels.WeixinOC.BotID = "o"
	c.Admins.WeixinOCIDs = []string{"me"}
	b := DebouncedBatch{Profile: runtime.ProfileAdminPrivate, Channel: "weixinoc", AccountID: "o", SenderID: "me", ChatID: "me", Items: []DebouncedItem{{MessageID: "m", Kind: channel.KindText, Text: "Native n 添加好友 wxid_friend hello world"}}}
	if _, ok := adminText(c, b); ok {
		t.Fatal("unpaired OC")
	}
	c.Admins.MemoryOwner = [4]string{"n", "owner", "o", "me"}
	text, ok := adminText(c, b)
	name, q := adminInstruction(text)
	if !ok || name != "wechat_add_friend" || q.Search != "wxid_friend" || q.Message != "hello world" {
		t.Fatal(text, ok, name, q)
	}
	b.Items[0].Text = "通过好友申请 r"
	if _, ok := adminText(c, b); ok {
		t.Fatal("implicit target")
	}
	b.AccountID, b.Channel, b.SenderID, b.ChatID = "n", "native", "owner", "owner"
	text, ok = adminText(c, b)
	name, q = adminInstruction(text)
	if !ok || name != "wechat_accept_friend" || q.ID != "r" {
		t.Fatal(text, ok)
	}
	b.Items[0].Quote = &channel.QuoteInfo{}
	if text, _ := adminText(c, b); text != "" {
		t.Fatal("quoted command")
	}
	b.IsGroup = true
	if _, ok := adminText(c, b); ok {
		t.Fatal("group admin")
	}
}
