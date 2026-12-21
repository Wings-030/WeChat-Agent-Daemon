package prompt

import (
	"fmt"
	"strings"
	"testing"
	"unicode"
)

func TestBuiltInWording(t *testing.T) {
	check := func(name, text string) {
		t.Helper()
		if strings.TrimSpace(text) == "" || strings.IndexFunc(text, func(r rune) bool { return unicode.Is(unicode.Han, r) }) >= 0 {
			t.Errorf("empty or untranslated wording in %s: %q", name, text)
		}
	}
	for name, text := range Defaults() {
		check(name, text)
	}
	for name, text := range ContextFormats() {
		check(name, text)
	}
	for name, doc := range ToolDefaults() {
		// These are literal user commands, not translated instructions.
		clean := func(text string) string {
			if name == "memory_save" {
				return strings.ReplaceAll(text, CorrectionPrefix, "")
			}
			if name == "memory_forget" {
				return strings.ReplaceAll(text, ForgetPrefix, "")
			}
			return text
		}
		check(name, clean(doc.Description))
		for key, text := range doc.Parameters {
			check(name+"."+key, clean(text))
		}
	}
	check("tool failure", ToolFailure)
	check("tool denial", ToolDenied)
	check("unknown tool", ToolUnknown)
}

func TestToolCatalogCopies(t *testing.T) {
	docs := ToolDefaults()
	docs["wechat_pat"].Parameters["user_id"] = "replaced"
	delete(docs, "wechat_send_text")
	if Tool("wechat_send_text") == "" || ToolParameter("wechat_pat", "user_id") != "Participant ID" {
		t.Fatal("mutable prompt catalog")
	}
}

func TestRenderedTemplates(t *testing.T) {
	for key, args := range map[string][]any{"pat_event": {"peer"}, "pat_context": {"body"}, "stickers": {"normal", "exact", 1}} {
		if got := fmt.Sprintf(Text(key), args...); strings.Contains(got, "%!") {
			t.Errorf("%s: %s", key, got)
		}
	}
}
