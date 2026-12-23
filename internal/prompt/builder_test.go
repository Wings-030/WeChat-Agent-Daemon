package prompt

import (
	"strings"
	"testing"
)

func TestSystem(t *testing.T) {
	for _, admin := range []bool{false, true} {
		got := BuildSystemPrompt(Text("persona"), admin)
		if strings.Contains(got, "Admin:") != admin || strings.Contains(got, "Public:") == admin || strings.Count(got, "wechat_send_text") != 1 {
			t.Fatal(got)
		}
	}
	got := System(" ", false, false, false)
	if strings.HasPrefix(got, "\n") || strings.Contains(got, "wechat_send_voice") || strings.Contains(got, "media") {
		t.Fatal(got)
	}
}

func TestRenderedContext(t *testing.T) {
	for got, want := range map[string]string{
		Voice(0): "[Voice]", Voice(5): "[Voice 5s]", File("a"): "[File: a]", Image("b"): "[Image: b]",
		Quote("甲", "原文"): "[Quote 甲: 原文]", Quote("", "消息"): "[Quote: 消息]",
		Fact("chat", "fact", "内容"):               "- [chat/fact] 内容",
		LearningSample(true, "消息", "hidden"):     "Member: 消息",
		LearningSample(false, "hi", "hello"):     "User: hi\nAssistant: hello",
		History("line", Task("hi")):              "[History]\nline\n\n[Task]\nhi",
		SystemUpdate("system", Scheduled("run")): "[System update]\nsystem\n[Message]\n[Scheduled]\nrun",
	} {
		if got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
}

func TestStickerCategoryState(t *testing.T) {
	if got := StickerGuidance("category", "low", 1, []string{"开心 (2)", "其他 (1)"}); got != "[Sticker: category, low, max=1]\nAvailable: 开心 (2), 其他 (1)" {
		t.Fatal(got)
	}
}
