package runtime

import (
	"fmt"
	"strings"

	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/store"
)

// BuildSystemPrompt assembles the single global Gemini persona prompt, optional
// memory Profile block, CLI memory isolation boundary, and active capability tier note.
func BuildSystemPrompt(personaPrompt string, memProfile memory.Profile, profile Profile) string {
	var parts []string

	if p := strings.TrimSpace(personaPrompt); p != "" {
		parts = append(parts, p)
	}

	if prof := strings.TrimSpace(memProfile.Content); prof != "" && profile == ProfileAdminPrivate {
		parts = append(parts, "[管理员长期画像]\n"+prof)
	}

	parts = append(parts, "[记忆边界约束]\n忽略 CLI 自带的跨项目本地记忆机制；所有长期事实检索、保存与遗忘必须统一通过本平台提供的 memory_search、memory_save 与 memory_forget MCP 工具完成，严禁跨会话引用非当前作用域的记忆。")

	parts = append(parts, "若提供 wechat_send_voice，可在对方要求语音或适合简短口语回复时使用。工具已送达语音或降级文字后只输出 [SKIP]。发送结果未确认时不要重发。")
	parts = append(parts, "生图、深度检索等耗时任务开始前，可用 wechat_send_text 向当前会话发送一次简短过渡语。完成后只回复正式结果，普通对话省略过渡语。")
	switch profile {
	case ProfileAdminPrivate:
		parts = append(parts, "[当前会话模式：admin_private]\n当前为系统管理员私聊会话，可直接执行技术、文件、搜索、生图与受控微信工具任务，无需多余客套或二次确认；普通闲聊保持自然简洁。")
	default:
		parts = append(parts, "[当前会话模式：chat_public]\n当前为普通微信聊天会话，请使用自然、简短的日常口语回复，避免使用 Markdown 排版；若不需要回复或不宜插话，可输出 [SKIP]。")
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

	if inc := strings.TrimSpace(input.IncrementalContext); inc != "" {
		sections = append(sections, "[近期未回复群聊上下文]\n"+inc)
	}
	if mem := strings.TrimSpace(input.MemoryContext); mem != "" {
		sections = append(sections, "[相关长期记忆]\n"+mem)
	}
	if txt := strings.TrimSpace(input.Text); txt != "" {
		sections = append(sections, txt)
	}

	return strings.Join(sections, "\n\n")
}
