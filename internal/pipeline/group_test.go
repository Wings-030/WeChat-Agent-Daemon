package pipeline

import (
	"context"
	"strings"
	"testing"
	"time"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/prompt"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

func TestTargetedWake(t *testing.T) {
	c := config.Default()
	c.Access.ChaseBot = map[string][]string{"g@chatroom": {"u"}}
	a := NewACL()
	ev := channel.InboundEvent{Channel: "native", IsGroup: true, ChatID: "g@chatroom", SenderID: "u", Text: "hello"}
	check := func(want bool) {
		t.Helper()
		if r := a.CheckAdmission(c, ev, false); r.Allowed != want {
			t.Fatal(r)
		}
	}
	check(true)
	ev.SenderID = "other"
	check(false)
	ev.SenderID = "u"
	ev.ChatID = "h@chatroom"
	check(false)
	ev.ChatID = "g@chatroom"
	c.Access.GroupMode = "disabled"
	check(false)
}
func TestAlbumBoundary(t *testing.T) {
	d := NewDebouncer()
	defer d.Close()
	got := make(chan int, 3)
	cb := func(b DebouncedBatch) { got <- len(b.Items) }
	for _, sep := range []bool{false, false, true, true} {
		d.Add(DebouncedBatch{ChatID: "chat"}, DebouncedItem{Separate: sep}, time.Hour, cb)
	}
	for _, n := range []int{2, 1, 1} {
		select {
		case count := <-got:
			if count != n {
				t.Fatal(count)
			}
		case <-time.After(time.Second):
			t.Fatal("missing batch")
		}
	}
}

func TestRecallFencesWarmSessionAfterRestart(t *testing.T) {
	ctx := t.Context()
	path := t.TempDir() + "/db"
	s, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"gone", "keep"} {
		if _, err := s.AppendChatLog(ctx, store.ChatLog{Channel: "native", ChatID: "dm", MessageID: id, Direction: "incoming", Content: id, MsgType: "text"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.Receive(ctx, store.ChannelCursor{Channel: "native"}, []store.Receipt{{Recall: true, ChatID: "dm", MessageID: "gone"}}, nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rt := &stubRuntime{}
	e := &Engine{store: s, rt: rt}
	if e.recallReady(ctx, "native", "dm") || !e.recallReady(ctx, "native", "other") {
		t.Fatal("scope")
	}
	if err = e.applyForget(ctx, "native", "dm", ""); err != nil || rt.resetCalls.Load() != 1 || !e.recallReady(ctx, "native", "dm") {
		t.Fatal(err)
	}
	logs, err := s.ListRecentChatLogs(ctx, "native", "dm", 10)
	if err != nil || len(logs) != 1 || logs[0].Content != "keep" {
		t.Fatal(logs, err)
	}
}

func TestLocalShortcuts(t *testing.T) {
	c := config.Default()
	c.Pipeline.Commands = map[string]string{"/hours": "9–5"}
	ev := channel.InboundEvent{Text: "@bot /hours", IsGroup: true, MentionsSelf: true}
	cmd, ok := parseLocalCommand(ev, c.Pipeline.Commands)
	if !ok {
		t.Fatal(cmd)
	}
	e := &Engine{cfgFn: func() *config.Config { return c }}
	if got := e.executeLocalCommand(t.Context(), ev, true, cmd); got != "9–5" {
		t.Fatal(got)
	}
	c.Pipeline.Commands["/reset"] = "blocked"
	if c.Validate() == nil {
		t.Fatal("override")
	}
}

func TestLiveLimitAndChatModels(t *testing.T) {
	c := config.Default()
	c.Runtime.Agy.ChatModels = map[string]string{"native:alice": "gemini-4-neon-low"}
	if c.Runtime.Agy.ModelFor("native", "alice") != "gemini-4-neon-low" || c.Runtime.Agy.ModelFor("weixinoc", "alice") != c.Runtime.Agy.DefaultModel {
		t.Fatal("model scope")
	}
	e := Engine{slots: newTurnLimit(1)}
	if !e.slots.acquire(t.Context()) {
		t.Fatal()
	}
	e.SetConcurrency(2)
	if !e.slots.acquire(t.Context()) {
		t.Fatal()
	}
	e.SetConcurrency(1)
	e.slots.release()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if e.slots.acquire(ctx) {
		t.Fatal("new turn admitted during shrink")
	}
	e.slots.release()
	if e.slots.busy() {
		t.Fatal("leaked slot")
	}
}

func TestMentionFollowUps(t *testing.T) {
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Pipeline.DebounceWindow = config.Duration(time.Hour)
	e := NewEngine(Options{Config: func() *config.Config { return cfg }, Runtime: &stubRuntime{}})
	defer e.Close()
	ev := channel.InboundEvent{Channel: "native", IsGroup: true, Type: channel.EventMessage, ChatID: "g@chatroom", SenderID: "a", Kind: channel.KindText, Text: "@bot", MentionsSelf: true, MessageID: "m"}
	e.HandleEvent(t.Context(), ev)
	ev.MentionsSelf = false
	ev.SenderID = "b"
	ev.Kind = channel.KindNote
	ev.Text = prompt.NotePreview("other", "")
	ev.MessageID = "other"
	e.HandleEvent(t.Context(), ev)
	ev.SenderID = "a"
	for _, kind := range []channel.MessageKind{channel.KindText, channel.KindImage, channel.KindFile} {
		ev.Kind = kind
		ev.MessageID = string(kind)
		ev.Text = "more"
		ev.Attachments = []channel.MediaAttachment{{Kind: kind, LocalPath: "file"}}
		e.HandleEvent(t.Context(), ev)
	}
	ev.Kind, ev.MessageID, ev.Attachments = channel.KindNote, "n", nil
	ev.Text = prompt.NotePreview("行程", "第一天")
	e.HandleEvent(t.Context(), ev)
	d := e.debouncer
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.pending) != 1 {
		t.Fatal(len(d.pending))
	}
	for _, p := range d.pending {
		items := p.batch.Items
		if len(items) != 5 || !items[0].Mention || items[1].Text != "more" || items[2].Attachments[0].Kind != channel.KindImage || !items[3].FollowUp || !items[4].FollowUp || items[4].Kind != channel.KindNote {
			t.Fatal(items)
		}
		lines, _, _ := assembleBatchInput(p.batch)
		timeline := groupTimeline(p.batch, lines, []store.ChatLog{{MessageID: "n", Content: ev.Text}}, cfg.Pipeline)
		if !strings.Contains(timeline, "+a: [WeChat note") || strings.Count(timeline, "行程") != 1 || strings.Contains(timeline, "other") {
			t.Fatal(timeline)
		}
	}
}

func TestGroupTimeline(t *testing.T) {
	at := time.Date(2025, 12, 2, 12, 0, 0, 0, time.Local)
	b := DebouncedBatch{SenderName: "小明", Items: []DebouncedItem{{MessageID: "a", OccurredAt: at}, {MessageID: "c", FollowUp: true, OccurredAt: at.Add(time.Second)}}}
	logs := []store.ChatLog{{MessageID: "a", Content: "重复", OccurredAt: at}, {MessageID: "b", SenderName: "小红", Content: "等等", OccurredAt: at}, {MessageID: "z", SenderID: "小李", Content: "好", OccurredAt: at.Add(-time.Second)}}
	got := groupTimeline(b, []string{"@bot", "取消"}, logs, config.Default().Pipeline)
	want := "11:59:59 小李: 好\n12-02 12:00:00 >小明: @bot\n12-02 12:00:00 小红: 等等\n12-02 12:00:01 +小明: 取消"
	if !strings.HasSuffix(got, want) || strings.Contains(got, "重复") {
		t.Fatal(got)
	}
}

func TestGroupHistoryBudget(t *testing.T) {
	b := DebouncedBatch{SenderName: "我", Items: []DebouncedItem{{MessageID: "ask"}}}
	logs := []store.ChatLog{{Content: "更早"}, {Content: "旧消息"}, {SenderName: "他", Content: "中文测试消息"}, {MessageID: "ask", Content: "重复"}}
	p := config.Default().Pipeline
	p.GroupContextLimit = 1
	input := []string{"我很长的完整提问"}
	got := groupTimeline(b, input, logs, p)
	if strings.Contains(got, "旧消息") || !strings.Contains(got, "中文测试消息") {
		t.Fatal(got)
	}
	p.GroupContextMaxChars = 6
	got = groupTimeline(b, input, logs, p)
	if !strings.Contains(got, "他: 中文…") || !strings.Contains(got, input[0]) {
		t.Fatal(got)
	}
}

func TestRecoveryKeepsLiveInputAndRespectsGroupBudget(t *testing.T) {
	now := time.Now()
	b := DebouncedBatch{AccountID: "a", IsGroup: true, SenderName: "me", Items: []DebouncedItem{{MessageID: "current", OccurredAt: now}}}
	p := config.Default().Pipeline
	recent := []store.ChatLog{{ID: 2, AccountID: "a", MessageID: "recent", SenderName: "other", Content: "live", OccurredAt: now}}
	cold := []store.ChatLog{
		{ID: 1, AccountID: "a", MessageID: "old", Content: "yesterday", OccurredAt: now.Add(-24 * time.Hour)},
		{ID: 2, AccountID: "a", MessageID: "recent", Content: "live", OccurredAt: now},
		{ID: 3, AccountID: "a", MessageID: "current", Content: "placeholder", OccurredAt: now},
		{ID: 4, AccountID: "other", Content: "foreign", OccurredAt: now},
		{ID: 5, AccountID: "a", Content: "assistant reply", OccurredAt: now},
	}
	run := func() string { return recoveryText(b, []string{"actual"}, recent, p, "actual")(cold) }
	got := run()
	if strings.Count(got, "live") != 1 || strings.Count(got, "actual") != 1 || !strings.Contains(got, "assistant reply") || strings.Contains(got, "yesterday") || strings.Contains(got, "foreign") || strings.Contains(got, "placeholder") {
		t.Fatal(got)
	}
	p.GroupContextLimit = 1
	if got = run(); strings.Contains(got, "live") || !strings.Contains(got, "actual") {
		t.Fatal(got)
	}
	b.IsGroup = false
	got = recoveryText(b, nil, nil, p, "actual")(cold)
	if !strings.Contains(got, "yesterday") || strings.Contains(got, "placeholder") || strings.Contains(got, "foreign") {
		t.Fatal(got)
	}
}

func TestPatWake(t *testing.T) {
	c := config.Default()
	c.Access.ProbabilityReply.Enabled = true
	c.Access.ProbabilityReply.Probability = 1
	c.Access.ChaseBot = map[string][]string{"g@chatroom": {"u"}}
	c.Access.WakePrefixes = []string{"Gemini"}
	a := NewACL()
	a.SetTestHooks(nil, func() float64 { t.Fatal("pat entered random draw"); return 0 })
	ev := channel.InboundEvent{Channel: "native", Kind: channel.KindPat, IsGroup: true, ChatID: "g@chatroom", SenderID: "u", Text: "Gemini 拍了拍你"}
	if a.CheckAdmission(c, ev, false).Allowed {
		t.Fatal("peer pat triggered")
	}
	c.Access.ChaseBot = nil
	c.Access.ProbabilityReply.Enabled = false
	ev.MentionsSelf = true
	if r := a.CheckAdmission(c, ev, false); !r.Allowed || r.Reason != "group_mention" {
		t.Fatal(r)
	}
	c.Access.GroupMode = "disabled"
	if a.CheckAdmission(c, ev, false).Allowed {
		t.Fatal("disabled group")
	}
	ev.IsGroup = false
	ev.ChatID = "u"
	ev.MentionsSelf = false
	if !a.CheckAdmission(c, ev, true).Allowed {
		t.Fatal("admin DM")
	}
}

func TestGroupProbabilityTurnNotes(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Channels.Native.AccountID = "a"
	cfg.Pipeline.DebounceWindow = config.Duration(80 * time.Millisecond)
	cfg.Access.ProbabilityReply = config.ProbabilityReplyConfig{Enabled: true, Probability: 1}
	reg := channel.NewRegistry()
	reg.Register(&stubChannel{name: "native"})
	rt := &stubRuntime{}
	e := NewEngine(Options{Config: func() *config.Config { return cfg }, Store: db, Channels: reg, Runtime: rt})
	defer e.Close()
	send := func(id string, mention bool) {
		e.HandleEvent(ctx, channel.InboundEvent{
			Type: channel.EventMessage, Channel: "native", AccountID: "a", ChatID: "g@chatroom",
			IsGroup: true, SenderID: "peer", Kind: channel.KindText, EventID: id, MessageID: id,
			Text: id, MentionsSelf: mention, OccurredAt: time.Now(),
		})
	}
	send("first", false)
	send("second", false)
	for deadline := time.Now().Add(2 * time.Second); len(rt.Turns()) < 1 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	send("random", false)
	send("mention", true)
	for deadline := time.Now().Add(2 * time.Second); len(rt.Turns()) < 2 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	turns := rt.Turns()
	const note = "[Random] Join naturally even unaddressed. Reply now unless already sent."
	if len(turns) != 2 || strings.Count(turns[0].TurnNotes, note) != 1 || strings.Contains(turns[1].TurnNotes, note) {
		t.Fatalf("unexpected probability notes: %+v", turns)
	}
}

func TestDirectPatTurn(t *testing.T) {
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Channels.Native.AccountID = "a"
	cfg.Access.DMMode = "open"
	cfg.Pipeline.DebounceWindow = 0
	reg := channel.NewRegistry()
	ch := &stubChannel{name: "native"}
	reg.Register(ch)
	rt := &stubRuntime{}
	e := NewEngine(Options{Config: func() *config.Config { return cfg }, Channels: reg, Runtime: rt})
	defer e.Close()
	for i, id := range []string{"pat", "text"} {
		ev := channel.InboundEvent{Type: channel.EventMessage, Channel: "native", AccountID: "a", ChatID: "peer", SenderID: "peer", SenderName: "other", Kind: channel.KindText, EventID: id, MessageID: id, Text: "other patted me", OccurredAt: time.Now()}
		if i == 0 {
			ev.Kind = channel.KindPat
			ev.MentionsSelf = true
		}
		e.HandleEvent(t.Context(), ev)
		for deadline := time.Now().Add(2 * time.Second); len(ch.Sent()) <= i && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
		turns := rt.Turns()
		if len(turns) != i+1 || len(ch.Sent()) != i+1 {
			t.Fatal(turns, ch.Sent())
		}
		if !strings.Contains(turns[i].Text, ev.Text) || strings.Contains(turns[i].TurnNotes, `You may pat back via wechat_pat(user_id="peer")`) != (i == 0) {
			t.Fatal(turns[i])
		}
	}
}

func TestGroupPatTurn(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := config.Default()
	cfg.Access.GroupReplies["g@chatroom"] = "mention"
	cfg.Channels.Native.Enabled = true
	cfg.Channels.Native.AccountID = "a"
	cfg.Pipeline.DebounceWindow = 0
	cfg.Access.ProbabilityReply.Enabled = true
	cfg.Access.ProbabilityReply.Probability = 1
	reg := channel.NewRegistry()
	ch := &stubChannel{name: "native"}
	reg.Register(ch)
	rt := &stubRuntime{}
	e := NewEngine(Options{Config: func() *config.Config { return cfg }, Store: db, Channels: reg, Runtime: rt})
	defer e.Close()
	ev := channel.InboundEvent{Type: channel.EventMessage, Channel: "native", AccountID: "a", ChatID: "g@chatroom", IsGroup: true, SenderID: "peer", SenderName: "Pat", Kind: channel.KindPat, EventID: "p1", MessageID: "p1", Text: "[Pat] 群友互拍", OccurredAt: time.Now()}
	e.HandleEvent(ctx, ev)
	ev.EventID, ev.MessageID, ev.MentionsSelf, ev.Text = "p2", "p2", true, "[Pat] Group member peer patted you."
	e.HandleEvent(ctx, ev)
	deadline := time.Now().Add(2 * time.Second)
	for len(ch.Sent()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	turns := rt.Turns()
	if len(turns) != 1 || !strings.Contains(turns[0].Text, "peer patted you") || !strings.Contains(turns[0].Text, "群友互拍") || !strings.Contains(turns[0].TurnNotes, `[Pat] You may pat back via wechat_pat(user_id="peer")`) || strings.Contains(turns[0].TurnNotes, "[Random]") || len(ch.Sent()) != 1 {
		t.Fatalf("unexpected turns: %+v, sends: %d", turns, len(ch.Sent()))
	}
	if sent := ch.Sent()[0]; sent.QuoteMessageID != "" || len(sent.MentionUserIDs) != 0 {
		t.Fatalf("pat reply targeted the sender: %+v", sent)
	}
}

func TestGroupAdminLabelsUseIDs(t *testing.T) {
	b := DebouncedBatch{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "other"},
		IsGroup:         true,
		SenderName:      "owner",
		admins:          config.AdminsConfig{NativeIDs: []string{"owner", "second"}},
		Items:           []DebouncedItem{{Quote: &channel.QuoteInfo{SenderID: "second", SenderName: "alias", Text: "hi"}}},
	}
	lines, _, _ := assembleBatchInput(b)
	got := groupTimeline(b, lines, []store.ChatLog{{SenderID: "owner", SenderName: "new name", Content: "old"}}, config.Default().Pipeline)
	if !strings.Contains(got, "[Admin] new name") || !strings.Contains(got, "[Admin] alias") || strings.Contains(got, ">[Admin]") || b.Admin {
		t.Fatal(got)
	}
}
