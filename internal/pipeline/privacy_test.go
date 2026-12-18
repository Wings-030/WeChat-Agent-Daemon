package pipeline

import (
	"testing"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

func TestForgetFencesExposedWindows(t *testing.T) {
	ctx := t.Context()
	path := t.TempDir() + "/memory.db"
	m, err := memory.Open(ctx, path, memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	a := memory.Audience{Person: "alice", Window: "dm", Text: "我喜欢抹茶 可以公开", Source: "msg"}
	fact, err := m.Remember(ctx, a, "我喜欢抹茶")
	if err != nil {
		t.Fatal(err)
	}
	g := memory.Audience{Person: "alice", Window: "room", Group: true}
	r, err := m.Search(ctx, g.Access(), memory.SearchRequest{Query: "抹茶"})
	if err != nil || len(r.Hits) != 1 {
		t.Fatal(r, err)
	}
	if err = m.Delete(ctx, a.Access(), fact.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	m, err = memory.Open(ctx, path, memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err = st.AppendChatLog(ctx, store.ChatLog{Channel: "native", ChatID: "room", MessageID: "m", Direction: "incoming", Content: "我喜欢抹茶"}); err != nil {
		t.Fatal(err)
	}
	rt := &stubRuntime{}
	e := &Engine{memory: m, store: st, rt: rt}
	if e.windowReady(ctx, "dm") || e.windowReady(ctx, "room") || !e.windowReady(ctx, "other") {
		t.Fatal("wrong windows fenced")
	}
	for range 2 {
		if err = e.applyForget(ctx, "native", "room", "room"); err != nil {
			t.Fatal(err)
		}
	}
	if !e.windowReady(ctx, "room") || e.windowReady(ctx, "dm") || rt.resetCalls.Load() != 1 {
		t.Fatal("reset did not stay isolated")
	}
	logs, err := st.ListRecentChatLogs(ctx, "native", "room", 10)
	if err != nil || len(logs) != 0 {
		t.Fatal(logs, err)
	}
}

func TestLocalForget(t *testing.T) {
	ctx := t.Context()
	m, err := memory.Open(ctx, ":memory:", memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Channels.Native.AccountID = "account"
	rt := &stubRuntime{}
	e := NewEngine(Options{Config: func() *config.Config { return cfg }, Memory: m, Runtime: rt})
	defer e.Close()
	ev := channel.InboundEvent{Channel: "native", AccountID: "account", ChatID: "room@chatroom", IsGroup: true, SenderID: "alice"}
	a := audience(cfg, ev.Channel, ev.AccountID, ev.ChatID, ev.SenderID, true, runtime.ProfileChatPublic)
	a.Source = "one"
	fact, err := m.Remember(ctx, a, "地点上海")
	if err != nil {
		t.Fatal(err)
	}
	ev.Text = "/forget " + fact.ID
	cmd, ok := parseLocalCommand(ev)
	if !ok {
		t.Fatal("unrecognized command")
	}
	for _, sender := range []string{"bob", "alice"} {
		ev.SenderID = sender
		reply := e.executeLocalCommand(ctx, ev, runtime.ProfileChatPublic, cmd)
		blocked, err := m.Forgotten(ctx, a.Window, a.Source)
		if err != nil || blocked != (sender == "alice") {
			t.Fatal(sender, reply, err)
		}
	}
	if rt.resetCalls.Load() != 1 || len(rt.Turns()) != 0 {
		t.Fatal("unexpected runtime calls")
	}
}
