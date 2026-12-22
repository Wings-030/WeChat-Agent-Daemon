package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

type stubChannel struct {
	name string
	mu   sync.Mutex
	sent []mcp.SendTextRequest
}

func (c *stubChannel) Name() string                                      { return c.name }
func (c *stubChannel) Capabilities() mcp.Capabilities                    { return mcp.DefaultP0Capabilities() }
func (c *stubChannel) Start(context.Context, channel.EventHandler) error { return nil }
func (c *stubChannel) Close() error                                      { return nil }
func (c *stubChannel) Status() channel.HealthStatus {
	return channel.HealthStatus{Channel: c.name, Enabled: true, Connected: true, Detail: "ok"}
}
func (c *stubChannel) SendTyping(context.Context, string, bool) error { return nil }
func (c *stubChannel) SendImage(context.Context, mcp.SendImageRequest) (mcp.SendResult, error) {
	return mcp.SendResult{Status: "sent"}, nil
}
func (c *stubChannel) SendFile(context.Context, mcp.SendFileRequest) (mcp.SendResult, error) {
	return mcp.SendResult{Status: "sent"}, nil
}
func (c *stubChannel) SendSticker(context.Context, mcp.SendStickerRequest) (mcp.SendResult, error) {
	return mcp.SendResult{Status: "sent"}, nil
}
func (c *stubChannel) ListMessages(context.Context, string, int) ([]mcp.MessageSummary, error) {
	return nil, nil
}
func (c *stubChannel) GetMessage(context.Context, string, string) (mcp.MessageSummary, error) {
	return mcp.MessageSummary{}, nil
}
func (c *stubChannel) ListChats(context.Context, int) ([]mcp.ChatSummary, error) { return nil, nil }
func (c *stubChannel) GroupTarget(_ context.Context, account, chat, sender, mode string, ids []string) (mcp.SendTextRequest, error) {
	if len(ids) == 0 {
		return mcp.SendTextRequest{}, errors.New("missing group message")
	}
	if mode == "plain" {
		return mcp.SendTextRequest{ChatID: chat}, nil
	}
	return mcp.SendTextRequest{ChatID: chat, QuoteMessageID: ids[len(ids)-1]}, nil
}
func (c *stubChannel) SendText(_ context.Context, req mcp.SendTextRequest) (mcp.SendResult, error) {
	c.mu.Lock()
	c.sent = append(c.sent, req)
	c.mu.Unlock()
	return mcp.SendResult{MessageID: "out-1", Status: "sent"}, nil
}
func (c *stubChannel) Sent() []mcp.SendTextRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]mcp.SendTextRequest, len(c.sent))
	copy(out, c.sent)
	return out
}

type stubRuntime struct {
	mu          sync.Mutex
	turns       []runtime.PromptInput
	replyFn     func(spec runtime.SessionSpec, input runtime.PromptInput) (string, error)
	resetCalls  atomic.Int32
	inFlight    atomic.Int32
	maxInFlight atomic.Int32
}

func (r *stubRuntime) Name() string { return "stub" }
func (r *stubRuntime) RunTurn(_ context.Context, spec runtime.SessionSpec, input runtime.PromptInput, _ func(runtime.TurnEvent)) (runtime.TurnResult, error) {
	cur := r.inFlight.Add(1)
	for {
		prev := r.maxInFlight.Load()
		if cur <= prev || r.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer r.inFlight.Add(-1)

	r.mu.Lock()
	r.turns = append(r.turns, input)
	fn := r.replyFn
	r.mu.Unlock()

	txt := "ok"
	var err error
	if fn != nil {
		txt, err = fn(spec, input)
	}
	return runtime.TurnResult{SessionID: "s1", Text: txt, StopReason: "end_turn"}, err
}
func (r *stubRuntime) ResetSession(context.Context, string, string) error {
	r.resetCalls.Add(1)
	return nil
}
func (r *stubRuntime) CancelTurn(context.Context, string, string) error { return nil }
func (r *stubRuntime) Close() error                                     { return nil }
func (r *stubRuntime) Turns() []runtime.PromptInput {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]runtime.PromptInput, len(r.turns))
	copy(out, r.turns)
	return out
}

func TestHumanizePipelineRules(t *testing.T) {
	cfg := config.Default().Pipeline
	cfg.StripTrailingPeriod = true

	// 1. [SKIP] silence
	if out := Humanize(" [SKIP] ", cfg, false, func() float64 { return 0.5 }); !out.Skipped || len(out.Bubbles) != 0 {
		t.Fatalf("expected [SKIP] skipped, got %+v", out)
	}

	// 2. >250 char exemption
	longText := strings.Repeat("今天天气真不错", 40) // 280 runes
	longOut := Humanize(longText, cfg, false, func() float64 { return 0.5 })
	if len(longOut.Bubbles) != 1 || longOut.Bubbles[0] != longText {
		t.Fatalf("expected long text sent as single intact bubble, got %d bubbles", len(longOut.Bubbles))
	}

	// 3. Admin technical output exemption preserves markdown code fence
	tech := "巡检结果如下：\n```bash\ndf -h\n```"
	techOut := Humanize(tech, cfg, true, func() float64 { return 0.5 })
	if len(techOut.Bubbles) != 1 || !strings.Contains(techOut.Bubbles[0], "```bash") {
		t.Fatalf("expected admin technical output preserved intact, got %+v", techOut)
	}

	// 4. Markdown strip + max bubble cap (4) + trailing period strip + logarithmic delay bounds
	raw := "## 标题\n**第一句**。`第二句`！- 第三句？第四句！第五句。第六句。"
	out := Humanize(raw, cfg, false, func() float64 { return 0.5 })
	if out.Skipped || len(out.Bubbles) != 4 {
		t.Fatalf("expected 4 capped bubbles, got %+v", out)
	}
	joined := strings.Join(out.Bubbles, " ")
	for _, forbidden := range []string{"##", "**", "`"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("expected markdown %q stripped, got %q", forbidden, joined)
		}
	}
	if strings.HasSuffix(out.Bubbles[1], "。") {
		t.Fatalf("expected trailing Chinese period stripped: %+v", out.Bubbles)
	}
	for i := 1; i < len(out.Delays); i++ {
		if out.Delays[i] < cfg.DelayMin.Std() || out.Delays[i] > cfg.DelayMax.Std() {
			t.Fatalf("delay[%d]=%v outside [%v, %v]", i, out.Delays[i], cfg.DelayMin.Std(), cfg.DelayMax.Std())
		}
	}
}

func TestHumanizeDropsSkipSentinelsWithoutDroppingRealText(t *testing.T) {
	cfg := config.Default().Pipeline
	cfg.StripTrailingPeriod = true
	for _, tc := range []struct {
		name      string
		raw       string
		admin     bool
		wantSkip  bool
		wantParts []string
	}{
		{name: "only sentinel", raw: " [skip] ", wantSkip: true},
		{name: "multiple sentinels", raw: "[SKIP]\n\nSKIP", wantSkip: true},
		{name: "sentinel before summary", raw: "[SKIP]\n补发完啦。", wantParts: []string{"补发完啦"}},
		{name: "sentinel between bubbles", raw: "已经发完啦。\n[skip]\n补发完啦。", wantParts: []string{"已经发完啦", "补发完啦"}},
		{name: "sentinel with long admin technical text", raw: strings.Repeat("日志", 160) + "\n[SKIP]", admin: true, wantParts: []string{strings.Repeat("日志", 160)}},
		{name: "literal inside sentence", raw: "普通说明里提到 [SKIP] 时不能删。", wantParts: []string{"普通说明里提到 [SKIP] 时不能删"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := Humanize(tc.raw, cfg, tc.admin, func() float64 { return 0.5 })
			if out.Skipped != tc.wantSkip {
				t.Fatalf("Skipped=%v want %v, out=%+v", out.Skipped, tc.wantSkip, out)
			}
			if len(out.Bubbles) != len(tc.wantParts) {
				t.Fatalf("Bubbles=%q want %q", out.Bubbles, tc.wantParts)
			}
			for i, want := range tc.wantParts {
				if out.Bubbles[i] != want {
					t.Fatalf("bubble[%d]=%q want %q", i, out.Bubbles[i], want)
				}
			}
			if tc.wantSkip && len(out.Bubbles) != 0 {
				t.Fatalf("skipped output still has bubbles: %q", out.Bubbles)
			}
		})
	}
}

func TestDebounceCoalescingRecallDedupeAndVoiceAudio(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Access.DMMode = "whitelist"
	cfg.Access.DMWhitelist = []string{"alice"}
	cfg.Pipeline.DebounceWindow = config.Duration(80 * time.Millisecond)
	cfg.Pipeline.DelayMin = 0
	cfg.Pipeline.DelayMax = 0

	ch := &stubChannel{name: "native"}
	reg := channel.NewRegistry()
	reg.Register(ch)

	doneCh := make(chan struct{}, 2)
	rt := &stubRuntime{
		replyFn: func(_ runtime.SessionSpec, _ runtime.PromptInput) (string, error) {
			doneCh <- struct{}{}
			return "收到啦", nil
		},
	}

	voiceFile := filepath.Join(t.TempDir(), "v.wav")
	_ = os.WriteFile(voiceFile, []byte("wav"), 0o600)

	eng := NewEngine(Options{
		Config:   func() *config.Config { return cfg },
		Store:    st,
		Runtime:  rt,
		Channels: reg,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	defer eng.Close()

	now := time.Now().UTC()
	// Send 3 messages quickly: m1, m2 (recalled!), m3 (voice), plus duplicate of m1.
	eng.HandleEvent(ctx, channel.InboundEvent{
		Type: channel.EventMessage, Channel: "native", EventID: "m1", MessageID: "m1",
		ChatID: "alice", SenderID: "alice", Kind: channel.KindText, Text: "第一条", OccurredAt: now,
	})
	// Duplicate m1 must be deduped.
	eng.HandleEvent(ctx, channel.InboundEvent{
		Type: channel.EventMessage, Channel: "native", EventID: "m1", MessageID: "m1",
		ChatID: "alice", SenderID: "alice", Kind: channel.KindText, Text: "第一条", OccurredAt: now,
	})
	eng.HandleEvent(ctx, channel.InboundEvent{
		Type: channel.EventMessage, Channel: "native", EventID: "m2", MessageID: "m2", ServerID: "server-2",
		ChatID: "alice", SenderID: "alice", Kind: channel.KindText, Text: "发错了撤回", OccurredAt: now,
	})
	eng.HandleEvent(ctx, channel.InboundEvent{
		Type: channel.EventRecalled, Channel: "native", ServerID: "server-2", ChatID: "alice",
	})
	eng.HandleEvent(ctx, channel.InboundEvent{
		Type: channel.EventMessage, Channel: "native", EventID: "m3", MessageID: "m3",
		ChatID: "alice", SenderID: "alice", Kind: channel.KindVoice,
		Attachments: []channel.MediaAttachment{{Kind: channel.KindVoice, LocalPath: voiceFile, MimeType: "audio/wav", DurationSec: 5}},
		OccurredAt:  now,
	})

	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for debounced turn")
	}

	turns := rt.Turns()
	if len(turns) != 1 {
		t.Fatalf("expected 1 coalesced turn, got %d", len(turns))
	}
	gotText := turns[0].Text
	if !strings.Contains(gotText, "第一条") || !strings.Contains(gotText, "[Voice 5s]") {
		t.Fatalf("expected ordered text + voice placeholder, got %q", gotText)
	}
	if len(turns[0].Audio) != 1 || turns[0].Audio[0].MimeType != "audio/wav" || string(turns[0].Audio[0].Data) != "wav" {
		t.Fatalf("expected voice audio input, got %+v", turns[0].Audio)
	}
	if strings.Contains(gotText, "发错了撤回") {
		t.Fatalf("recalled message leaked into coalesced batch: %q", gotText)
	}
	if strings.Count(gotText, "第一条") != 1 {
		t.Fatalf("duplicate event was not deduped: %q", gotText)
	}
}

func TestStickerMessageTriggersAdminReplyAndLogs(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Channels.Native.AccountID = "acc"
	cfg.Admins.NativeIDs = []string{"owner"}
	cfg.Pipeline.DebounceWindow = 0
	cfg.Pipeline.DelayMin = 0
	cfg.Pipeline.DelayMax = 0
	reg := channel.NewRegistry()
	reg.Register(&stubChannel{name: "native"})
	done := make(chan struct{}, 1)
	rt := &stubRuntime{replyFn: func(runtime.SessionSpec, runtime.PromptInput) (string, error) {
		done <- struct{}{}
		return "收到表情包啦", nil
	}}
	eng := NewEngine(Options{
		Config:   func() *config.Config { return cfg },
		Store:    st,
		Runtime:  rt,
		Channels: reg,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	defer eng.Close()

	eng.HandleEvent(ctx, channel.InboundEvent{
		Type: channel.EventMessage, Channel: "native", AccountID: "acc",
		EventID: "stk-1", MessageID: "stk-1", ChatID: "owner", SenderID: "owner",
		Kind: channel.KindSticker, OccurredAt: time.Now().UTC(),
	})
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("sticker message did not trigger a reply turn")
	}
	turns := rt.Turns()
	if len(turns) != 1 || !strings.Contains(turns[0].Text, "[Sticker]") {
		t.Fatalf("expected sticker placeholder in prompt, got %+v", turns)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		logs, err := st.ListRecentChatLogs(ctx, "native", "owner", 10)
		if err == nil && len(logs) >= 2 {
			if logs[len(logs)-1].Content != "[Sticker]" && logs[len(logs)-2].Content != "[Sticker]" {
				t.Fatalf("sticker placeholder missing from chat logs: %+v", logs)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("sticker chat log not persisted: %+v err=%v", logs, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestGroupIncrementalContextAndLocalCommands(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Admins.NativeIDs = []string{"admin1"}
	cfg.Access.GroupMode = "mention_or_prefix"
	cfg.Pipeline.DebounceWindow = 0
	cfg.Pipeline.DelayMin = 0
	cfg.Pipeline.DelayMax = 0

	ch := &stubChannel{name: "native"}
	reg := channel.NewRegistry()
	reg.Register(ch)

	rt := &stubRuntime{
		replyFn: func(_ runtime.SessionSpec, _ runtime.PromptInput) (string, error) {
			return "哈哈确实！你们聊啥呢？", nil
		},
	}

	eng := NewEngine(Options{
		Config:   func() *config.Config { return cfg },
		Store:    st,
		Runtime:  rt,
		Channels: reg,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	defer eng.Close()

	// 1. Un-triggered group message is logged, not sent to runtime.
	now := time.Now().UTC()
	eng.HandleEvent(ctx, channel.InboundEvent{
		Type: channel.EventMessage, Channel: "native", EventID: "g1", MessageID: "g1",
		ChatID: "grp@chatroom", IsGroup: true, SenderID: "u1", SenderName: "小明",
		Kind: channel.KindText, Text: "今晚去吃拉面吗", OccurredAt: now.Add(-2 * time.Second),
	})
	if len(rt.Turns()) != 0 {
		t.Fatalf("un-triggered group message should not invoke runtime")
	}

	// 2. Mention triggers runtime with incremental group script context.
	eng.HandleEvent(ctx, channel.InboundEvent{
		Type: channel.EventMessage, Channel: "native", EventID: "g2", MessageID: "g2",
		ChatID: "grp@chatroom", IsGroup: true, SenderID: "u2", SenderName: "小红",
		MentionsSelf: true, Kind: channel.KindText, Text: "@bot 你觉得呢", OccurredAt: now,
	})

	// Wait briefly for goroutine flush (window=0).
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(ch.Sent()) >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	turns := rt.Turns()
	if len(turns) != 1 || !strings.Contains(turns[0].Text, "小明: 今晚去吃拉面吗") {
		t.Fatalf("expected incremental group context injected, got %+v", turns)
	}
	if got := ch.Sent(); len(got) != 2 || got[0].QuoteMessageID != "g2" || got[1].QuoteMessageID != "" || !strings.Contains(got[1].Text, "你们聊啥呢") {
		t.Fatalf("unexpected group reply: %+v", got)
	}
	// 3. Test local commands (/reset, /pause, /resume, non-admin /status denied) without calling CLI.
	cfg.Access.DMMode = "whitelist"
	cfg.Access.DMWhitelist = []string{"normal_user"}

	prevTurns := len(rt.Turns())
	eng.HandleEvent(ctx, channel.InboundEvent{
		Type: channel.EventMessage, Channel: "native", EventID: "c1", MessageID: "c1",
		ChatID: "normal_user", SenderID: "normal_user", Kind: channel.KindText, Text: "/status", OccurredAt: now,
	})
	eng.HandleEvent(ctx, channel.InboundEvent{
		Type: channel.EventMessage, Channel: "native", EventID: "c2", MessageID: "c2",
		ChatID: "admin1", SenderID: "admin1", Kind: channel.KindText, Text: "/pause", OccurredAt: now,
	})
	if !eng.IsPaused() {
		t.Fatalf("expected /pause by admin to pause engine")
	}
	eng.HandleEvent(ctx, channel.InboundEvent{
		Type: channel.EventMessage, Channel: "native", EventID: "c3", MessageID: "c3",
		ChatID: "admin1", SenderID: "admin1", Kind: channel.KindText, Text: "/resume", OccurredAt: now,
	})
	if eng.IsPaused() {
		t.Fatalf("expected /resume by admin to resume engine")
	}
	eng.HandleEvent(ctx, channel.InboundEvent{
		Type: channel.EventMessage, Channel: "native", EventID: "c4", MessageID: "c4",
		ChatID: "normal_user", SenderID: "normal_user", Kind: channel.KindText, Text: "/reset", OccurredAt: now,
	})
	if rt.resetCalls.Load() != 1 || len(rt.Turns()) != prevTurns {
		t.Fatalf("expected local commands not to invoke LLM turns, resetCalls=%d turns=%d", rt.resetCalls.Load(), len(rt.Turns()))
	}
	sent := ch.Sent()[2:]
	if len(sent) < 4 || !strings.Contains(sent[0].Text, "权限不足") {
		t.Fatalf("expected non-admin /status denied and admin commands replied, got %+v", sent)
	}
}

func TestPerChatStrictSerialization(t *testing.T) {
	ctx := context.Background()
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Access.DMMode = "open"
	cfg.Pipeline.DebounceWindow = 0

	var doneCount atomic.Int32
	rt := &stubRuntime{
		replyFn: func(_ runtime.SessionSpec, _ runtime.PromptInput) (string, error) {
			time.Sleep(40 * time.Millisecond)
			doneCount.Add(1)
			return "ok", nil
		},
	}

	eng := NewEngine(Options{
		Config:  func() *config.Config { return cfg },
		Runtime: rt,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	defer eng.Close()

	// Fire two batches for the SAME chat concurrently -> must execute strictly serially (maxInFlight == 1).
	eng.HandleEvent(ctx, channel.InboundEvent{
		Type: channel.EventMessage, Channel: "native", EventID: "s1", MessageID: "s1",
		ChatID: "same-chat", SenderID: "u1", Kind: channel.KindText, Text: "a", OccurredAt: time.Now(),
	})
	eng.HandleEvent(ctx, channel.InboundEvent{
		Type: channel.EventMessage, Channel: "native", EventID: "s2", MessageID: "s2",
		ChatID: "same-chat", SenderID: "u1", Kind: channel.KindText, Text: "b", OccurredAt: time.Now(),
	})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && doneCount.Load() < 2 {
		time.Sleep(15 * time.Millisecond)
	}
	if doneCount.Load() != 2 {
		t.Fatalf("expected 2 completed turns, got %d", doneCount.Load())
	}
	if turns := rt.Turns(); len(turns) != 2 || turns[0].Text != "a" || turns[1].Text != "b" {
		t.Fatalf("out of order: %+v", turns)
	}
	if rt.maxInFlight.Load() != 1 {
		t.Fatalf("expected strict per-chat serialization (maxInFlight=1), got %d", rt.maxInFlight.Load())
	}
}

func TestACLProbabilityReplyAndCooldown(t *testing.T) {
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Access.GroupMode = "probability"
	cfg.Access.ProbabilityReply = config.ProbabilityReplyConfig{
		Enabled:       true,
		Probability:   0.3,
		Cooldown:      config.Duration(3 * time.Minute),
		AllowedGroups: []string{"grp1@chatroom"},
	}

	acl := NewACL()
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	roll := 0.1
	acl.SetTestHooks(func() time.Time { return now }, func() float64 { return roll })

	ev := channel.InboundEvent{
		Type: channel.EventMessage, Channel: "native", ChatID: "grp1@chatroom",
		IsGroup: true, SenderID: "u1", Text: "聊点啥", OccurredAt: now,
	}

	// First roll 0.1 < 0.3 triggers probability reply.
	if res := acl.CheckAdmission(cfg, ev, false); !res.Allowed || res.Reason != "group_probability" {
		t.Fatalf("expected group_probability hit, got %+v", res)
	}
	// Second roll within 3m cooldown must be skipped even with low roll.
	now = now.Add(1 * time.Minute)
	if res := acl.CheckAdmission(cfg, ev, false); res.Allowed {
		t.Fatalf("expected cooldown to suppress probability reply, got %+v", res)
	}
	// After cooldown expires, roll 0.5 >= 0.3 skips; roll 0.2 < 0.3 triggers again.
	now = now.Add(3 * time.Minute)
	roll = 0.5
	if res := acl.CheckAdmission(cfg, ev, false); res.Allowed {
		t.Fatalf("expected roll >= probability to skip, got %+v", res)
	}
	roll = 0.2
	if res := acl.CheckAdmission(cfg, ev, false); !res.Allowed || res.Reason != "group_probability" {
		t.Fatalf("expected probability hit after cooldown, got %+v", res)
	}
	// Group outside allowed_groups never triggers probability reply.
	evOther := ev
	evOther.ChatID = "other@chatroom"
	if res := acl.CheckAdmission(cfg, evOther, false); res.Allowed {
		t.Fatalf("expected unlisted group denied probability reply, got %+v", res)
	}
}

func TestRestartDuringDebounce(t *testing.T) {
	ctx := context.Background()
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Access.DMMode = "open"
	cfg.Pipeline.DebounceWindow = config.Duration(time.Hour)
	path := filepath.Join(t.TempDir(), "core.db")
	db, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	rt := &stubRuntime{}
	opts := Options{Config: func() *config.Config { return cfg }, Store: db, Runtime: rt}
	first := NewEngine(opts)
	cfg.Channels.Native.AccountID = "acc"
	cur := store.ChannelCursor{Channel: "native", AccountID: "acc", Cursor: "42"}
	msg := channel.InboundEvent{Type: channel.EventMessage, Channel: cur.Channel, AccountID: cur.AccountID, ChatID: "friend", SenderID: "friend", EventID: "m1", MessageID: "m1", Kind: channel.KindText, Text: "resume me", OccurredAt: time.Now()}
	if err = channel.Receive(ctx, db, cur, []channel.InboundEvent{msg}, nil, time.Hour, first.HandleEvent); err != nil {
		t.Fatal(err)
	}
	first.Close()
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	opts.Store = db
	cfg.Pipeline.DebounceWindow = 0
	delivered := make(chan string, 1)
	rt.replyFn = func(_ runtime.SessionSpec, in runtime.PromptInput) (string, error) {
		delivered <- in.Text
		return "[SKIP]", nil
	}
	second := NewEngine(opts)
	defer second.Close()
	if err = channel.ReplayPending(ctx, db, cur.Channel, cur.AccountID, second.HandleEvent); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-delivered:
		if !strings.Contains(got, msg.Text) {
			t.Fatalf("wrong message: %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pending turn lost")
	}
	logs, err := db.ListRecentChatLogs(ctx, cur.Channel, msg.ChatID, 10)
	if err != nil || len(logs) != 1 {
		t.Fatalf("repeated inbound chat log: %d %v", len(logs), err)
	}
	if pending, err := db.Pending(ctx, cur.Channel, cur.AccountID, 0); err != nil || len(pending) != 0 {
		t.Fatalf("dispatched turn still pending: %v", err)
	}
}

func TestAdmissionBeforeSpeechAndCommands(t *testing.T) {
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Access.DMMode = "whitelist"
	cfg.Access.GroupMode = "disabled"
	rt := &stubRuntime{}
	reg := channel.NewRegistry()
	ch := &stubChannel{name: "native"}
	reg.Register(ch)
	e := NewEngine(Options{Config: func() *config.Config { return cfg }, Runtime: rt, Channels: reg})
	defer e.Close()
	ev := channel.InboundEvent{Type: channel.EventMessage, Channel: "native", ChatID: "stranger", SenderID: "stranger", Kind: channel.KindVoice, Attachments: []channel.MediaAttachment{{Kind: channel.KindVoice, LocalPath: "audio"}}}
	e.HandleEvent(t.Context(), ev)
	ev.IsGroup = true
	ev.ChatID = "room@chatroom"
	ev.Text = "/reset"
	e.HandleEvent(t.Context(), ev)
	cfg.Access.GroupMode = "mention"
	cfg.Access.GroupWhitelist = []string{"allowed@chatroom"}
	e.HandleEvent(t.Context(), ev)
	ev.ChatID = "allowed@chatroom"
	ev.OccurredAt = time.Now().Add(-48 * time.Hour)
	e.HandleEvent(t.Context(), ev)
	ev.OccurredAt = time.Now()
	e.SetPaused(true)
	e.HandleEvent(t.Context(), ev)
	if len(rt.Turns()) != 0 || rt.resetCalls.Load() != 0 || len(ch.Sent()) != 0 {
		t.Fatal("unauthorized speech or local command")
	}
}

func TestQueuedAccessChangesAndReset(t *testing.T) {
	for _, op := range []string{"revoke", "reset", "disable", "rebind", "stop"} {
		t.Run(op, func(t *testing.T) {
			cfg := config.Default()
			cfg.Access.DMMode = "open"
			cfg.Pipeline.DebounceWindow = config.Duration(time.Hour)
			cfg.Admins.NativeIDs = []string{"owner"}
			cfg.Admins.WeixinOCIDs = []string{"owner"}
			cfg.Channels.Native.Enabled = true
			cfg.Channels.WeixinOC.Enabled = true
			cfg.Channels.WeixinOC.BotID = "one"
			db, err := store.Open(t.Context(), ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			rt := &stubRuntime{}
			e := NewEngine(Options{Config: func() *config.Config { return cfg }, Runtime: rt, Store: db})
			defer e.Close()
			ev := channel.InboundEvent{Type: channel.EventMessage, Channel: "native", MessageID: "old", ChatID: "owner", SenderID: "owner", Text: "old"}
			if op == "disable" || op == "rebind" || op == "stop" {
				ev.Channel = "weixinoc"
				ev.AccountID = "one"
			}
			e.HandleEvent(t.Context(), ev)
			var b DebouncedBatch
			for _, p := range e.debouncer.pending {
				b = p.batch
			}
			if len(b.Items) != 1 || !b.Admin {
				t.Fatal("no admin batch")
			}
			switch op {
			case "revoke":
				cfg.Admins.NativeIDs = nil
			case "reset":
				ev.Text = "/reset"
				ev.MessageID = "reset"
				e.HandleEvent(t.Context(), ev)
				if rt.resetCalls.Load() != 1 {
					t.Fatal("reset not executed")
				}
				logs, err := db.ListRecentChatLogs(t.Context(), ev.Channel, ev.ChatID, 10)
				if err != nil || len(logs) > 0 {
					t.Fatalf("history after reset: %+v %v", logs, err)
				}
				pending, err := db.Pending(t.Context(), ev.Channel, ev.AccountID, 0)
				if err != nil || len(pending) != 0 {
					t.Fatal("stale pending after reset")
				}
			case "disable":
				cfg.Channels.WeixinOC.Enabled = false
			case "rebind":
				cfg.Channels.WeixinOC.BotID = "two"
			case "stop":
				e.RevokeChannel(ev.Channel)
			}
			e.processBatch(b.binding, b)
			if _, err := e.TriggerProactive(t.Context(), ProactiveRequest{Channel: ev.Channel, ChatID: "owner", Prompt: "no adapter"}); err == nil {
				t.Fatal("missing adapter accepted")
			}
			if len(rt.Turns()) != 0 {
				t.Fatal("stale work reached runtime")
			}
		})
	}
}

func TestQueueDoesNotBlockOtherChats(t *testing.T) {
	q := newChatQueue(2)
	defer q.close()
	release := make(chan struct{})
	defer close(release)
	other := make(chan struct{})
	for range 4 {
		q.submit(t.Context(), "busy", func() { <-release })
	}
	q.submit(t.Context(), "other", func() { close(other) })
	select {
	case <-other:
	case <-time.After(time.Second):
		t.Fatal("busy chat monopolized workers")
	}
}
func TestQuotedImageInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quote.png")
	if err := os.WriteFile(path, []byte("\x89PNG\r\n\x1a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, imgs, auds := assembleBatchInput(DebouncedBatch{Items: []DebouncedItem{{Quote: &channel.QuoteInfo{ImagePath: path}}, {Quote: &channel.QuoteInfo{ImagePath: path, Recalled: true}}}})
	if len(imgs) != 1 || imgs[0].MimeType != "image/png" {
		t.Fatalf("bad quoted image: %+v", imgs)
	}
	if len(auds) != 0 {
		t.Fatalf("unexpected voice audio: %+v", auds)
	}
}

type draftRuntime struct{ stubRuntime }

func (*draftRuntime) Draft(_ context.Context, spec runtime.SessionSpec, _ string) (string, error) {
	if !spec.DraftOnly {
		return "", fmt.Errorf("draft must be read-only")
	}
	return "generated", nil
}

func TestDraftTicketBoundToChannelLifetimeAndSingleUse(t *testing.T) {
	ctx := t.Context()
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Channels.Native.AccountID = "a"
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	reg := channel.NewRegistry()
	ch := &stubChannel{name: "native"}
	reg.Register(ch)
	e := NewEngine(Options{Config: func() *config.Config { return cfg }, Store: db, Runtime: &draftRuntime{}, Channels: reg})
	defer e.Close()
	draft := func() ProactiveRequest {
		req := ProactiveRequest{Channel: "native", ChatID: "same", Mode: "draft", Prompt: "hello"}
		res, err := e.TriggerProactive(ctx, req)
		if err != nil || res.Ticket == "" {
			t.Fatal(res, err)
		}
		req.Mode, req.Ticket, req.Prompt = "confirm", res.Ticket, res.Draft
		return req
	}
	stale := draft()
	e.RevokeChannel("native")
	if _, err = e.TriggerProactive(ctx, stale); err == nil || len(ch.Sent()) != 0 {
		t.Fatal("old adapter ticket accepted")
	}
	fresh := draft()
	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := e.TriggerProactive(ctx, fresh); results <- err }()
	}
	if ((<-results) == nil) == ((<-results) == nil) || len(ch.Sent()) != 1 {
		t.Fatal("expected exactly one confirmation", ch.Sent())
	}
}
