package pipeline

import (
	"testing"

	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/runtime"
)

func TestAdminProfileContextOnlyForAdminPrivate(t *testing.T) {
	ms, err := memory.Open(t.Context(), ":memory:", memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ms.UpdateProfile(t.Context(), memory.AdminPrivateAccess("admin"), "prefers brief replies", "admin"); err != nil {
		t.Fatal(err)
	}
	e := &Engine{memory: ms}
	if got := e.adminProfileContext(t.Context(), runtime.ProfileAdminPrivate); got != "prefers brief replies" {
		t.Fatalf("unexpected admin profile context: %q", got)
	}
	for _, profile := range []runtime.Profile{runtime.ProfileChatPublic, runtime.ProfileAdminGroup} {
		if got := e.adminProfileContext(t.Context(), profile); got != "" {
			t.Fatalf("profile %s leaked admin profile context: %q", profile, got)
		}
	}
	if got := (&Engine{}).adminProfileContext(t.Context(), runtime.ProfileAdminPrivate); got != "" {
		t.Fatalf("missing memory store returned %q", got)
	}
}
