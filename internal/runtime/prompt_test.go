package runtime

import (
	"strings"
	"testing"
	"unicode"
	"wechat-agent-daemon/internal/memory"
)

func TestBuildSystemPromptIncludesToolUseRules(t *testing.T) {
	for _, profile := range []Profile{ProfileChatPublic, ProfileAdminPrivate} {
		prompt := BuildSystemPrompt("persona", memory.Profile{}, profile)
		for _, want := range []string{
			"[Tool use]",
			"wechat_send_image",
			"wechat_send_file",
			"wechat_send_video or wechat_send_media_batch",
			"Never output local paths, file:// URLs, or Markdown links to local files.",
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
	if got := BuildSystemPrompt("persona", memory.Profile{}, ProfileAdminPrivate); !strings.Contains(got, "[Session mode: admin_private]") {
		t.Fatalf("missing admin profile block: %s", got)
	}
	if got := BuildSystemPrompt("persona", memory.Profile{}, ProfileChatPublic); !strings.Contains(got, "[Session mode: chat_public]") {
		t.Fatalf("missing public profile block: %s", got)
	}
	withProfile := BuildSystemPrompt("persona", memory.Profile{Content: "likes rice"}, ProfileAdminPrivate)
	if !strings.Contains(withProfile, "[Admin profile]\nlikes rice") {
		t.Fatalf("missing admin profile content: %s", withProfile)
	}
	if got := BuildSystemPrompt("persona", memory.Profile{Content: "likes rice"}, ProfileChatPublic); strings.Contains(got, "likes rice") {
		t.Fatalf("public prompt leaked admin profile: %s", got)
	}
}
