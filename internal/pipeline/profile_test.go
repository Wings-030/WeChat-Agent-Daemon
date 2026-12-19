package pipeline

import (
	"testing"

	"wechat-agent-daemon/internal/memory"
)

func TestAdminProfileContextOnlyForAdministrators(t *testing.T) {
	ms, err := memory.Open(t.Context(), ":memory:", memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ms.UpdateProfile(t.Context(), memory.OwnerAccess("admin"), "prefers brief replies", "admin"); err != nil {
		t.Fatal(err)
	}
	e := &Engine{memory: ms}
	if got := e.adminProfileContext(t.Context(), true); got != "prefers brief replies" {
		t.Fatalf("unexpected admin profile context: %q", got)
	}
	if got := e.adminProfileContext(t.Context(), false); got != "" {
		t.Fatalf("public session leaked admin profile context: %q", got)
	}
	if got := (&Engine{}).adminProfileContext(t.Context(), true); got != "" {
		t.Fatalf("missing memory store returned %q", got)
	}
}
