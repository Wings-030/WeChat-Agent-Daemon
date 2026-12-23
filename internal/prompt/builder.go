package prompt

import (
	"embed"
	"fmt"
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
	return Text("sticker") + " " + strings.Join(categories, ", ")
}

const StickersUnavailable = "[Sticker: unavailable]"

func StickerGuidance(mode, tendency string, limit int, available []string) string {
	state := fmt.Sprintf("[Sticker: %s, %s, max=%d]", mode, tendency, limit)
	if mode != "category" {
		return state
	}
	if len(available) == 0 {
		return StickersUnavailable
	}
	return state + "\nAvailable: " + strings.Join(available, ", ")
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
