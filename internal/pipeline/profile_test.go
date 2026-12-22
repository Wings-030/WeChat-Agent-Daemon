package pipeline

import (
	"testing"

	"wechat-agent-daemon/internal/config"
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

func TestReversibleOwnerRecall(t *testing.T) {
	ctx := t.Context()
	path := t.TempDir() + "/memory.db"
	s, err := memory.Open(ctx, path, memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			s.Close()
		}
	}()
	cfg := config.Default()
	cfg.Channels.Native.AccountID = "n"
	cfg.Channels.WeixinOC.BotID = "o"
	cfg.Admins.NativeIDs = []string{"alice", "other"}
	cfg.Admins.WeixinOCIDs = []string{"bob"}
	pair := [4]string{"n", "alice", "o", "bob"}
	native := func() memory.Audience { return audience(cfg, "native", "n", "alice", "alice", false, true) }
	oc := func() memory.Audience { return audience(cfg, "weixinoc", "o", "bob", "bob", false, true) }
	put := func(a memory.Audience, id string) {
		a.Source = id
		a.Text = "orchid " + id
		if _, err := s.Remember(ctx, a, a.Text); err != nil {
			t.Fatal(err)
		}
	}
	check := func(a memory.Audience, want int) {
		t.Helper()
		r, err := s.Search(ctx, a.Access(), memory.SearchRequest{Query: "orchid", Preview: true})
		if err != nil || len(r.Hits) != want {
			t.Fatal(r, err, want)
		}
	}
	put(native(), "native")
	put(oc(), "oc")
	old := native()
	old.Admin = false
	put(old, "contact")
	check(native(), 2)
	check(oc(), 1)
	cfg.Admins.MemoryOwner = pair
	check(native(), 3)
	check(oc(), 3)
	put(oc(), "new")
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = memory.Open(ctx, path, memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	check(native(), 4)
	check(audience(cfg, "native", "n", "g@chatroom", "alice", true, true), 0)
	check(audience(cfg, "native", "n", "other", "other", false, true), 0)
	cfg.Admins.MemoryOwner = [4]string{}
	check(native(), 2)
	check(oc(), 1)
	cfg.Admins.MemoryOwner = pair
	check(oc(), 4)
	// Replacing the Native endpoint cannot inherit either the old endpoint or the former pair.
	cfg.Admins.MemoryOwner[1] = "other"
	check(oc(), 1)
	check(native(), 2)
	check(audience(cfg, "native", "n", "other", "other", false, true), 1)
	cfg.Admins.MemoryOwner = pair
	cfg.Admins.WeixinOCIDs = nil
	check(native(), 2)
	cfg.Admins.WeixinOCIDs = []string{"bob"}
	cfg.Channels.WeixinOC.BotID = "changed"
	check(native(), 2)
}
