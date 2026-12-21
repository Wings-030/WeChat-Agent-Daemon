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

// BuildSystemPrompt assembles the stable persona prompt, memory isolation
// boundary, tool rules, and active profile note. Per-turn context is added by
// BuildTurnPrompt so unchanged sessions never invalidate the prompt hash.
func BuildSystemPrompt(personaPrompt string, admin bool) string {
	var parts []string

	if p := strings.TrimSpace(personaPrompt); p != "" {
		parts = append(parts, p)
	}

	parts = append(parts, Text("memory"))

	parts = append(parts, Text("voice"))
	parts = append(parts, Text("progress"))
	parts = append(parts, Text("tools"))
	if admin {
		parts = append(parts, Text("admin"))
	} else {
		parts = append(parts, Text("public"))
	}

	return strings.Join(parts, "\n\n")
}
