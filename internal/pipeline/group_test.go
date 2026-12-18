package pipeline

import (
	"testing"
	"time"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/runtime"
)

func TestTargetedWake(t *testing.T) {
	c := config.Default()
	c.Access.ChaseBot = map[string][]string{"g@chatroom": {"u"}}
	a := NewACL()
	ev := channel.InboundEvent{Channel: "native", IsGroup: true, ChatID: "g@chatroom", SenderID: "u", Text: "hello"}
	check := func(want bool) {
		t.Helper()
		if r := a.CheckAdmission(c, ev, runtime.ProfileChatPublic); r.Allowed != want {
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
