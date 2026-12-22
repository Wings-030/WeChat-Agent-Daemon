package runtime

import (
	"strings"
	"testing"
	"unicode"
)

func TestBuildSystemPromptIncludesToolUseRules(t *testing.T) {
	for _, admin := range []bool{false, true} {
		prompt := BuildSystemPrompt("persona", admin)
		for _, want := range []string{
			"auto-sends", "[SKIP]", "wechat_send_voice", "memory_*", "retry uncertain sends", "local paths",
			"check recent chat history before guessing or asking",
		} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("admin=%v prompt missing %q:\n%s", admin, want, prompt)
			}
		}
		for _, r := range prompt {
			if unicode.Is(unicode.Han, r) {
				t.Fatalf("admin=%v prompt still contains Chinese: %s", admin, prompt)
			}
		}
	}
	if got := BuildSystemPrompt("persona", true); !strings.Contains(got, "Admin:") {
		t.Fatalf("missing admin mode block: %s", got)
	}
	if got := BuildSystemPrompt("persona", false); !strings.Contains(got, "Public:") {
		t.Fatalf("missing public mode block: %s", got)
	}
	if got := BuildSystemPrompt("persona", true); strings.Contains(got, "[Profile]") || strings.Contains(got, "[Notes]") {
		t.Fatalf("dynamic per-turn context leaked into stable system prompt: %s", got)
	}
}

func TestBuildTurnPromptIncludesPerTurnContext(t *testing.T) {
	prompt := BuildTurnPrompt(PromptInput{
		MemoryContext: "- [global/fact] likes tea",
		AdminProfile:  "prefers brief replies",
		TurnNotes:     "sticker tools are enabled",
		Text:          "hello",
	})
	wantOrder := []string{
		"[Memory]\n- [global/fact] likes tea",
		"[Profile]\nprefers brief replies",
		"sticker tools are enabled",
		"hello",
	}
	last := -1
	for _, want := range wantOrder {
		idx := strings.Index(prompt, want)
		if idx < 0 || idx <= last {
			t.Fatalf("missing or out-of-order block %q in:\n%s", want, prompt)
		}
		last = idx
	}
	if plain := BuildTurnPrompt(PromptInput{Text: "hello"}); plain != "hello" {
		t.Fatalf("empty per-turn context must be omitted, got %q", plain)
	}
}

func TestTurnSectionOrderAndWhitespace(t *testing.T) {
	in := PromptInput{MemoryContext: " fact ", AdminProfile: " owner ", TurnNotes: "note\nsecond", Text: " 你好 "}
	if got, want := BuildTurnPrompt(in), "[Memory]\nfact\n\n[Profile]\nowner\n\nnote\nsecond\n\n你好"; got != want {
		t.Fatalf("turn = %q", got)
	}
	if got := BuildTurnPrompt(PromptInput{Text: " hello "}); got != "hello" {
		t.Fatalf("empty sections = %q", got)
	}
}
