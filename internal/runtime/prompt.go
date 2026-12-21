package runtime

import (
	"strings"
	"wechat-agent-daemon/internal/prompt"

	"wechat-agent-daemon/internal/store"
)

func BuildSystemPrompt(persona string, admin bool) string {
	return prompt.BuildSystemPrompt(persona, admin)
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
				sender = prompt.Assistant
			} else {
				sender = prompt.User
			}
		}
		lines = append(lines, prompt.HistoryLine(sender, content))
	}
	return strings.Join(lines, "\n")
}

// BuildTurnPrompt constructs the per-turn prompt text, omitting empty context blocks.
func BuildTurnPrompt(input PromptInput) string {
	return prompt.Turn(input.MemoryContext, input.AdminProfile, input.TurnNotes, input.Text)
}
