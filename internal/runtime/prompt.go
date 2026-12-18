package runtime

import (
	"fmt"
	"strings"

	"wechat-agent-daemon/internal/store"
)

// BuildSystemPrompt assembles the stable persona prompt, memory isolation
// boundary, tool rules, and active profile note. Per-turn context is added by
// BuildTurnPrompt so unchanged sessions never invalidate the prompt hash.
func BuildSystemPrompt(personaPrompt string, profile Profile) string {
	var parts []string

	if p := strings.TrimSpace(personaPrompt); p != "" {
		parts = append(parts, p)
	}

	parts = append(parts, "[Memory rules]\nIgnore the CLI's built-in cross-project memory. Use only this platform's memory_search, memory_save, and memory_forget tools; never use memories outside the current scope.")

	parts = append(parts, "If wechat_send_voice is provided, use it when the user asks for voice or a short spoken reply fits. After it delivers voice or falls back to text, output only [SKIP]. Do not resend an unconfirmed send.")
	parts = append(parts, "For slow tasks such as image generation or deep research, you may send one brief progress note with wechat_send_text. Then reply with only the final result; omit progress notes in normal chat.")
	parts = append(parts, `[Tool use]
- Your final reply is sent automatically. wechat_send_text sends immediately; use it for brief progress notes. If you already sent the full reply, output only [SKIP].
- Send local images or files (including generated images) with wechat_send_image or wechat_send_file; send videos/albums with wechat_send_video or wechat_send_media_batch. Never output local paths, file:// URLs, or Markdown links to local files.
- Inbound voice messages include their audio; listen to the audio directly.
- Use only tools provided in this session: wechat_* for shares, cards, pats, stickers, recall, downloads, and lookups; schedule_* for reminders; memory_* for memory. Follow each tool's description.
- Never resend after an unconfirmed send. Call an admin write tool only when it is provided for the admin's exact instruction in this turn.`)
	switch profile {
	case ProfileAdminPrivate:
		parts = append(parts, "[Session mode: admin_private]\nTrusted administrator private chat. Handle technical, file, search, image-generation, and controlled WeChat tasks directly, without extra pleasantries or confirmations. Keep casual chat natural and brief.")
	default:
		parts = append(parts, "[Session mode: chat_public]\nPublic WeChat chat. Only the admin verified in this turn's opening header may request server administration; earlier identities do not carry over, and all replies are visible to the group. Reply naturally and briefly; avoid Markdown. Output [SKIP] if no reply is needed.")
	}

	return strings.Join(parts, "\n\n")
}

// FormatColdStartHistory renders persisted chat logs as concise script lines
// for session recovery after engine switch or unexpected session loss.
func FormatColdStartHistory(logs []store.ChatLog) string {
	if len(logs) == 0 {
		return ""
	}
	var lines []string
	for _, item := range logs {
		content := strings.TrimSpace(item.Content)
		if content == "" {
			continue
		}
		sender := strings.TrimSpace(item.SenderName)
		if sender == "" {
			sender = strings.TrimSpace(item.SenderID)
		}
		if sender == "" {
			if item.Direction == "outgoing" {
				sender = "Assistant"
			} else {
				sender = "User"
			}
		}
		lines = append(lines, fmt.Sprintf("%s: %s", sender, content))
	}
	return strings.Join(lines, "\n")
}

// BuildTurnPrompt constructs the per-turn prompt text, omitting empty context blocks.
func BuildTurnPrompt(input PromptInput) string {
	var sections []string

	if mem := strings.TrimSpace(input.MemoryContext); mem != "" {
		sections = append(sections, "[Relevant long-term memory]\n"+mem)
	}
	if prof := strings.TrimSpace(input.AdminProfile); prof != "" {
		sections = append(sections, "[Admin profile]\n"+prof)
	}
	if notes := strings.TrimSpace(input.TurnNotes); notes != "" {
		sections = append(sections, "[Turn notes]\n"+notes)
	}
	if txt := strings.TrimSpace(input.Text); txt != "" {
		sections = append(sections, txt)
	}

	return strings.Join(sections, "\n\n")
}
