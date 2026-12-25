package pipeline

import (
	"encoding/json"
	"strings"
	"testing"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/channel/native"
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
	b := DebouncedBatch{
		TurnPermissions: runtime.TurnPermissions{Admin: true, Channel: "weixinoc", SenderID: "me"},
		AccountID:       "o",
		ChatID:          "me",
		Items:           []DebouncedItem{{MessageID: "m", Kind: channel.KindText, Text: "Native n 添加好友 wxid_friend hello world"}},
	}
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
	b.Items[0].Quote = nil
	b.Items[0].HadQuote = true
	if text, _ := adminText(c, b); text != "" {
		t.Fatal("recalled quote authorized")
	}
	b.IsGroup = true
	if _, ok := adminText(c, b); ok {
		t.Fatal("group admin")
	}
}

func TestForwardInstruction(t *testing.T) {
	name, q := adminInstruction("合并转发 source dest second,first 记录标题 | 请查收")
	var f native.Forward
	if name != "wechat_forward" || q.ID != "dest" || json.Unmarshal(q.Data, &f) != nil || f.Title == nil || *f.Title != "记录标题" || f.Note != "请查收" || len(f.IDs) != 2 || f.IDs[0] != "second" {
		t.Fatal(name, q, f)
	}
	for _, s := range []string{"逐条转发 a b x,x", "逐条转发 a b x 标题 | 尾注", "逐条转发 a b x,", "收到：逐条转发 a b x", "合并转发 a b x\n另一条"} {
		if n, _ := adminInstruction(s); n != "" {
			t.Fatal(s)
		}
	}
}

func TestGroupAdminBySender(t *testing.T) {
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Channels.Native.AccountID = "bot"
	cfg.Admins.NativeIDs = []string{"owner"}
	cfg.Access.GroupScope = "selected"
	cfg.Access.GroupWhitelist = []string{"g@chatroom"}
	reg := channel.NewRegistry()
	ch := &stubChannel{name: "native"}
	reg.Register(ch)
	e := NewEngine(Options{Config: func() *config.Config { return cfg }, Channels: reg})
	defer e.Close()
	ev := channel.InboundEvent{Type: channel.EventMessage, Channel: "native", AccountID: "bot", ChatID: "g@chatroom", SenderID: "friend", SenderName: "owner", IsGroup: true, Kind: channel.KindText, Text: "/pause"}
	send := func() { e.HandleEvent(t.Context(), ev) }
	send()
	if e.IsPaused() {
		t.Fatal("nickname granted admin")
	}
	ev.SenderID = "owner"
	ev.ChatID = "blocked@chatroom"
	send()
	if e.IsPaused() {
		t.Fatal("room ACL bypassed")
	}
	ev.ChatID = "g@chatroom"
	ev.Text = "@助手 /pause"
	ev.MentionsSelf = true
	send()
	if !e.IsPaused() {
		t.Fatal("group admin cannot pause")
	}
	ev.Text = "@助手 /status"
	send()
	if got := ch.Sent(); len(got) != 2 || !strings.Contains(got[1].Text, "状态概览") {
		t.Fatal(got)
	}
	ev.Text = "@助手 /resume"
	ev.SenderID = "friend"
	send()
	if !e.IsPaused() {
		t.Fatal("public resumed")
	}
	ev.SenderID = "owner"
	send()
	if e.IsPaused() {
		t.Fatal("group admin cannot resume")
	}
	cfg.Admins.NativeIDs = nil
	ev.Text = "@助手 /pause"
	send()
	if e.IsPaused() {
		t.Fatal("revocation ignored")
	}
}

func TestGroupAdminTurnContext(t *testing.T) {
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Channels.Native.AccountID = "bot"
	cfg.Admins.NativeIDs = []string{"owner"}
	cfg.Channels.Native.Token = "secret-token-example"
	ch := &stubChannel{name: "native"}
	reg := channel.NewRegistry()
	reg.Register(ch)
	rt := &stubRuntime{}
	e := NewEngine(Options{Config: func() *config.Config { return cfg }, Channels: reg, Runtime: rt})
	defer e.Close()
	b := DebouncedBatch{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "owner", Admin: true},
		AccountID:       "bot",
		ChatID:          "g@chatroom",
		IsGroup:         true,
		Items:           []DebouncedItem{{MessageID: "m1", Kind: channel.KindText, Text: "查询服务器状态", Mention: true}},
	}
	rt.replyFn = func(spec runtime.SessionSpec, input runtime.PromptInput) (string, error) {
		if spec.Audience.Admin || !spec.Audience.Group || !spec.Admin || !strings.Contains(input.Text, "Admin group.") {
			t.Fatal(spec, input)
		}
		if !b.passive {
			return "密码轮换已完成 " + cfg.Channels.Native.Token, nil
		}
		return "普通聊天", nil
	}
	e.processBatch(t.Context(), b)
	b.passive = true
	e.processBatch(t.Context(), b)
	// Discussing credentials must not suppress the requested status report.
	sent := ch.Sent()
	var output strings.Builder
	for _, msg := range sent {
		output.WriteString(msg.Text)
	}
	if len(sent) < 2 || strings.Contains(output.String(), cfg.Channels.Native.Token) || !strings.Contains(output.String(), "密码轮换已完成") || sent[len(sent)-1].Text != "普通聊天" {
		t.Fatal(sent)
	}
	cfg.Admins.NativeIDs = nil
	b.passive = false
	e.processBatch(t.Context(), b)
	if len(rt.Turns()) != 2 {
		t.Fatal("queued admin survived revocation")
	}
	shared := e.chatSystem(cfg, "native", false, true)
	for _, system := range []string{shared, e.chatSystem(cfg, "native", false, false), e.chatSystem(cfg, "weixinoc", false, false)} {
		if strings.Count(system, "Use search_web") != 1 {
			t.Fatal("missing or duplicated search guidance", system)
		}
	}
	if !strings.Contains(shared, "follow-ups (+)") || strings.Contains(e.chatSystem(cfg, "native", false, false), "follow-ups (+)") {
		t.Fatal(shared)
	}
	cfg.Admins.NativeIDs = []string{"owner"}
	rt.replyFn = func(spec runtime.SessionSpec, input runtime.PromptInput) (string, error) {
		if spec.SystemPrompt != shared || spec.Admin != b.Admin || strings.HasPrefix(input.Text, "Admin group.") != b.Admin || strings.HasPrefix(input.Text, "Public group.") == b.Admin || strings.Contains(input.Text, "follow-ups (+)") {
			t.Fatal(spec, input)
		}
		return "ok", nil
	}
	for _, sender := range []string{"peer", "owner", "peer"} {
		b.SenderID, b.Admin = sender, sender == "owner"
		e.processBatch(t.Context(), b)
	}
	if len(rt.Turns()) != 5 {
		t.Fatal(rt.Turns())
	}
}

func TestCommandHelpBySender(t *testing.T) {
	c := config.Default()
	c.Pipeline.Commands = map[string]string{"/hours": "hidden reply", "/about": "hidden reply"}
	e := &Engine{cfgFn: func() *config.Config { return c }}
	for _, admin := range []bool{false, true} {
		help := e.executeLocalCommand(t.Context(), channel.InboundEvent{}, admin, parsedCommand{Name: "/help"})
		for _, cmd := range config.BuiltinCommands() {
			if strings.Contains(help, cmd.Name) != (!cmd.AdminOnly || admin) {
				t.Fatal(admin, help)
			}
		}
		if !strings.Contains(help, "/about") || strings.Index(help, "/hours") < strings.Index(help, "/about") || strings.Contains(help, "hidden reply") {
			t.Fatal(help)
		}
	}
}

func TestGroupCommandRequiresAdminAndDirectMention(t *testing.T) {
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Channels.Native.AccountID = "bot"
	cfg.Admins.NativeIDs = []string{"owner"}
	cfg.Pipeline.Commands = map[string]string{"/hours": "open"}
	cfg.Pipeline.DebounceWindow = 0
	reg := channel.NewRegistry()
	ch := &stubChannel{name: "native"}
	reg.Register(ch)
	rt := &stubRuntime{}
	e := NewEngine(Options{Config: func() *config.Config { return cfg }, Channels: reg, Runtime: rt})
	defer e.Close()
	for _, c := range []struct {
		sender, text string
		self, all    bool
	}{
		{"friend", "@助手 /help", true, false},
		{"friend", "@助手 /hours", true, false},
		{"friend", "@助手 /reset", true, false},
		{"owner", "/reset", false, false},
		{"owner", "/help", true, false},
		{"owner", "@其他人 /reset", false, false},
		{"owner", "@所有人 /reset", true, true},
		{"owner", "@助手 /hours", true, false},
		{"owner", "@My Bot\u2005/reset", true, false},
	} {
		e.HandleEvent(t.Context(), channel.InboundEvent{Type: channel.EventMessage, Channel: "native", AccountID: "bot", ChatID: "g@chatroom", SenderID: c.sender, IsGroup: true, Kind: channel.KindText, Text: c.text, MentionsSelf: c.self, MentionsAll: c.all})
	}
	if got := ch.Sent(); len(got) != 2 || got[0].Text != "open" || rt.resetCalls.Load() != 1 || len(rt.Turns()) != 0 {
		t.Fatal(got, rt.resetCalls.Load(), rt.Turns())
	}
}
