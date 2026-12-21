package prompt

import (
	"strings"
	"testing"
)

func TestSystem(t *testing.T) {
	for _, admin := range []bool{false, true} {
		got := BuildSystemPrompt(Text("persona"), admin)
		if strings.Contains(got, "Admin:") != admin || strings.Contains(got, "Public:") == admin || strings.Count(got, "wechat_send_text") != 1 {
			t.Fatal(got)
		}
	}
	got := System(" ", false, false, false)
	if strings.HasPrefix(got, "\n") || strings.Contains(got, "wechat_send_voice") || strings.Contains(got, "media") {
		t.Fatal(got)
	}
}
