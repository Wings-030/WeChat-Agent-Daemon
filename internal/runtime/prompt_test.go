package runtime

import (
	"strings"
	"testing"
	"unicode"
)

func TestBuildSystemPromptIncludesToolUseRules(t *testing.T) {
	for _, profile := range []Profile{ProfileChatPublic, ProfileAdminPrivate} {
		prompt := BuildSystemPrompt("persona", profile)
		for _, want := range []string{
			"[Tool use]",
			"wechat_send_image",
			"wechat_send_file",
			"wechat_send_video or wechat_send_media_batch",
			"Never output local paths, file:// URLs, or Markdown links to local files.",
			"Inbound voice messages include their audio; listen to the audio directly.",
			"output only [SKIP]",
			"schedule_* for reminders",
			"memory_* for memory",
			"Never resend after an unconfirmed send.",
			"admin write tool",
		} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("profile %s prompt missing %q:\n%s", profile, want, prompt)
			}
		}
		for _, r := range prompt {
			if unicode.Is(unicode.Han, r) {
				t.Fatalf("profile %s prompt still contains Chinese: %s", profile, prompt)
			}
		}
	}
	if got := BuildSystemPrompt("persona", ProfileAdminPrivate); !strings.Contains(got, "[Session mode: admin_private]") {
		t.Fatalf("missing admin profile block: %s", got)
	}
	if got := BuildSystemPrompt("persona", ProfileChatPublic); !strings.Contains(got, "[Session mode: chat_public]") {
		t.Fatalf("missing public profile block: %s", got)
	}
	if got := BuildSystemPrompt("persona", ProfileAdminPrivate); strings.Contains(got, "[Admin profile]") || strings.Contains(got, "[Turn notes]") {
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
		"[Relevant long-term memory]\n- [global/fact] likes tea",
		"[Admin profile]\nprefers brief replies",
		"[Turn notes]\nsticker tools are enabled",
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
