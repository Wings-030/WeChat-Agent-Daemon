package prompt

import (
	"embed"
	"strings"
)

//go:embed templates/*.tmpl
var templates embed.FS

// Text reads a built-in template, normalizing Windows checkouts.
func Text(name string) string {
	b, err := templates.ReadFile("templates/" + name + ".tmpl")
	if err != nil {
		panic(err)
	}
	return strings.TrimSuffix(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
}

// BuildSystemPrompt includes the full capability set for standalone turns.
func BuildSystemPrompt(persona string, admin bool) string {
	return System(persona, admin, true, true)
}
func System(persona string, admin, voice, media bool) string {
	role := "public"
	if admin {
		role = "admin"
	}
	capabilities := []string{Text("listen")}
	if voice {
		capabilities = append(capabilities, Text("voice"))
	}
	if media {
		capabilities = append(capabilities, Text("media"))
	}
	return Join(persona, Text("core")+"\n"+Text("memory"), strings.Join(capabilities, " "), Text(role))
}
func StickerAnalysis(categories []string) string {
	return Text("sticker_request") + " " + Text("sticker") + " " + strings.Join(categories, ", ")
}

// StickerGuidance describes the active strategy without exposing unavailable choices.
func StickerGuidance(mode, tendency string, available []string) string {
	frequency := map[string]string{
		"low":    "Use stickers sparingly, for strong reactions.",
		"normal": "Use a sticker when it naturally adds to the conversation.",
		"high":   "Often consider a sticker in casual conversation. Keep serious replies appropriate.",
	}[tendency]
	switch mode {
	case "exact":
		return Join(frequency, "Call wechat_list_stickers, choose by description or caption and call wechat_send_sticker with source_kind=saved and the matching sticker_id.")
	case "category":
		if len(available) == 0 {
			return "No saved categories available for this chat. Reply without a sticker."
		}
		return Join(frequency, "Call wechat_react_sticker with one exact category label. Available categories and counts: "+strings.Join(available, ", "))
	case "random":
		return Join(frequency, "Call wechat_react_sticker without hints for a random sticker.")
	default:
		return Join(frequency, "Call wechat_react_sticker with a brief Simplified Chinese emotion and scene. Omit category. Prioritize the feeling over character or appearance.")
	}
}

func Join(parts ...string) string {
	var result []string
	for _, part := range parts {
		if s := strings.TrimSpace(part); s != "" {
			result = append(result, s)
		}
	}
	return strings.Join(result, "\n\n")
}

// Defaults returns a fresh copy for the authenticated settings panel.
func Defaults() map[string]string {
	result := map[string]string{}
	entries, err := templates.ReadDir("templates")
	if err != nil {
		panic(err)
	}
	for _, entry := range entries {
		key := strings.TrimSuffix(entry.Name(), ".tmpl")
		result[key] = Text(key)
	}
	return result
}
