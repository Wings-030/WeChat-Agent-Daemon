package runtime

import (
	"fmt"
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
