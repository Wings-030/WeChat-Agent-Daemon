package memory

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type mockEmbedder struct {
	model   string
	vectors map[string][]float32
	err     error
}

func (m *mockEmbedder) Model() string { return m.model }

func (m *mockEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	if m.err != nil {
		return nil, m.err
	}
	out := make([][]float32, len(texts))
	for i, t := range texts {
		if v, ok := m.vectors[t]; ok {
			out[i] = v
			continue
		}
		out[i] = []float32{0, 0, 1}
	}
	return out, nil
}

func newDiscardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestMemoryScopeIsolationStrict(t *testing.T) {
	ctx := context.Background()
	emb := &mockEmbedder{
		model: "mock-v1",
		vectors: map[string][]float32{
			"Chat A likes green matcha": {1, 0, 0},
			"Admin SSH root secret":     {1, 0, 0},
			"Global bot likes stars":    {1, 0, 0},
			"matcha secret stars":       {1, 0, 0},
		},
	}

	s, err := Open(ctx, ":memory:", Options{
		Embedder: emb,
		Logger:   newDiscardLogger(),
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer s.Close()

	chatA := PublicChatAccess("chatA")
	chatB := PublicChatAccess("chatB")
	admin := AdminPrivateAccess("adminDM")

	memA, err := s.Save(ctx, chatA, SaveRequest{
		Scope:   ChatScope("chatA"),
		Content: "Chat A likes green matcha",
	})
	if err != nil {
		t.Fatalf("Save chatA failed: %v", err)
	}
	memAdmin, err := s.Save(ctx, admin, SaveRequest{
		Scope:   ScopeAdminPrivate,
		Content: "Admin SSH root secret",
	})
	if err != nil {
		t.Fatalf("Save admin_private failed: %v", err)
	}
	if _, err := s.Save(ctx, admin, SaveRequest{
		Scope:   ScopeGlobal,
		Content: "Global bot likes stars",
	}); err != nil {
		t.Fatalf("Save global failed: %v", err)
	}

	// Chat B cannot see Chat A or admin_private (even with identical embedding vector & keywords).
	resB, err := s.Search(ctx, chatB, SearchRequest{Query: "matcha secret stars", Limit: 10})
	if err != nil {
		t.Fatalf("Search chatB failed: %v", err)
	}
	if resB.Mode != searchModeHybrid {
		t.Fatalf("expected hybrid mode, got %s", resB.Mode)
	}
	if len(resB.Hits) != 1 || resB.Hits[0].Memory.Scope != ScopeGlobal {
		t.Fatalf("chatB should only see global memory, got %+v", resB.Hits)
	}

	// Chat A sees global + chat:chatA, never admin_private.
	resA, err := s.Search(ctx, chatA, SearchRequest{Query: "matcha secret stars", Limit: 10})
	if err != nil {
		t.Fatalf("Search chatA failed: %v", err)
	}
	if len(resA.Hits) != 2 {
		t.Fatalf("chatA should see 2 memories (global + chatA), got %d", len(resA.Hits))
	}
	for _, h := range resA.Hits {
		if h.Memory.Scope == ScopeAdminPrivate {
			t.Fatalf("chatA leaked admin_private memory!")
		}
	}

	// Chat B attempting to request chat:chatA or admin_private explicitly still gets 0 hits.
	resBForced, err := s.Search(ctx, chatB, SearchRequest{
		Query:  "matcha secret",
		Scopes: []string{ChatScope("chatA"), ScopeAdminPrivate},
	})
	if err != nil {
		t.Fatalf("Search chatB forced scopes failed: %v", err)
	}
	if len(resBForced.Hits) != 0 {
		t.Fatalf("expected 0 hits when requesting unauthorized scopes, got %+v", resBForced.Hits)
	}

	// Public chat cannot write to global, admin_private, or another chat.
	for _, forbiddenScope := range []string{ScopeGlobal, ScopeAdminPrivate, ChatScope("chatB")} {
		if _, err := s.Save(ctx, chatA, SaveRequest{Scope: forbiddenScope, Content: "hack"}); !errors.Is(err, ErrScopeForbidden) {
			t.Fatalf("expected ErrScopeForbidden writing %s from chatA, got %v", forbiddenScope, err)
		}
	}

	// Public chat cannot delete another chat's or admin's memory.
	if err := s.Delete(ctx, chatB, memA.ID, "chatB"); !errors.Is(err, ErrScopeForbidden) {
		t.Fatalf("expected ErrScopeForbidden deleting chatA memory from chatB, got %v", err)
	}
	if err := s.Delete(ctx, chatA, memAdmin.ID, "chatA"); !errors.Is(err, ErrScopeForbidden) {
		t.Fatalf("expected ErrScopeForbidden deleting admin_private memory from chatA, got %v", err)
	}

	// Chat A can delete its own memory.
	if err := s.Delete(ctx, chatA, memA.ID, "chatA"); err != nil {
		t.Fatalf("expected chatA to delete own memory, got %v", err)
	}
}

func TestMemoryChineseAndHostileFTSQueries(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, ":memory:", Options{Logger: newDiscardLogger()})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer s.Close()

	admin := AdminAllAccess()
	if _, err := s.Save(ctx, admin, SaveRequest{
		Scope:   ScopeGlobal,
		Content: "小王喜欢在周末喝乌龙茶和写Go代码",
	}); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	if _, err := s.Save(ctx, admin, SaveRequest{
		Scope:   ScopeGlobal,
		Content: "猫",
	}); err != nil {
		t.Fatalf("Save single-char CJK failed: %v", err)
	}

	// Multi-char Chinese + English query.
	res, err := s.Search(ctx, PublicChatAccess("u1"), SearchRequest{Query: "乌龙茶 Go"})
	if err != nil {
		t.Fatalf("Search Chinese+English failed: %v", err)
	}
	if res.Mode != searchModeFTSOnly || len(res.Hits) != 1 {
		t.Fatalf("expected 1 fts_only hit, got mode=%s hits=%d", res.Mode, len(res.Hits))
	}

	// Single-char CJK query.
	resSingle, err := s.Search(ctx, PublicChatAccess("u1"), SearchRequest{Query: "猫"})
	if err != nil {
		t.Fatalf("Search single-char CJK failed: %v", err)
	}
	if len(resSingle.Hits) != 1 {
		t.Fatalf("expected 1 single-char CJK hit, got %d", len(resSingle.Hits))
	}

	// Hostile FTS5 syntax characters must not trigger SQL/FTS errors.
	resHostile, err := s.Search(ctx, PublicChatAccess("u1"), SearchRequest{
		Query: `"hello" OR NOT * (foo:bar) NEAR/3 ^$ []`,
	})
	if err != nil {
		t.Fatalf("hostile FTS query should not error, got: %v", err)
	}
	if FormatContextBlock(resHostile.Hits) != "" {
		t.Fatalf("expected empty FormatContextBlock on zero hits")
	}
}

func TestMemoryHybridAndEmbeddingFallback(t *testing.T) {
	ctx := context.Background()
	emb := &mockEmbedder{
		model: "text-embedding-v3",
		vectors: map[string][]float32{
			"prefers dark espresso": {0.9, 0.1, 0},
			"coffee habit":          {0.9, 0.1, 0},
		},
	}

	s, err := Open(ctx, ":memory:", Options{
		Embedder: emb,
		Logger:   newDiscardLogger(),
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer s.Close()

	admin := AdminPrivateAccess("dm1")
	if _, err := s.Save(ctx, admin, SaveRequest{
		Scope:   ScopeAdminPrivate,
		Content: "prefers dark espresso",
	}); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	// Semantic-only match (no keyword overlap between "coffee habit" and "prefers dark espresso").
	res, err := s.Search(ctx, admin, SearchRequest{Query: "coffee habit"})
	if err != nil {
		t.Fatalf("hybrid search failed: %v", err)
	}
	if res.Mode != searchModeHybrid || len(res.Hits) != 1 {
		t.Fatalf("expected 1 hybrid hit, got mode=%s hits=%d", res.Mode, len(res.Hits))
	}

	// Simulate embedding API outage: Save and Search must gracefully fall back to FTS5.
	s.SetEmbedder(&mockEmbedder{
		model: "text-embedding-v3",
		err:   errors.New("upstream 503"),
	})
	if _, err := s.Save(ctx, admin, SaveRequest{
		Scope:   ScopeAdminPrivate,
		Content: "backup server runs on debian",
	}); err != nil {
		t.Fatalf("Save should succeed even when embedder fails: %v", err)
	}

	fallbackRes, err := s.Search(ctx, admin, SearchRequest{Query: "debian"})
	if err != nil {
		t.Fatalf("fallback search should not return error: %v", err)
	}
	if fallbackRes.Mode != searchModeFTSFallback || len(fallbackRes.Hits) != 1 {
		t.Fatalf("expected 1 fts_fallback hit, got mode=%s hits=%d", fallbackRes.Mode, len(fallbackRes.Hits))
	}
	block := FormatContextBlock(fallbackRes.Hits)
	if !strings.Contains(block, "[admin_private/fact] backup server runs on debian") {
		t.Fatalf("unexpected FormatContextBlock: %q", block)
	}
}

func TestMemoryProfileAndAudit(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, ":memory:", Options{Logger: newDiscardLogger()})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer s.Close()

	if err := s.UpdateProfile(ctx, PublicChatAccess("u1"), "hijack", "u1"); !errors.Is(err, ErrScopeForbidden) {
		t.Fatalf("expected ErrScopeForbidden for public profile update, got %v", err)
	}

	admin := AdminPrivateAccess("dm1")
	if err := s.UpdateProfile(ctx, admin, "Likes concise replies.", "admin"); err != nil {
		t.Fatalf("UpdateProfile failed: %v", err)
	}
	prof, err := s.GetProfile(ctx)
	if err != nil || prof.Content != "Likes concise replies." {
		t.Fatalf("GetProfile unexpected: %+v err=%v", prof, err)
	}

	if _, err := s.ListAudit(ctx, PublicChatAccess("u1"), 10); !errors.Is(err, ErrScopeForbidden) {
		t.Fatalf("expected ErrScopeForbidden for public ListAudit, got %v", err)
	}
	entries, err := s.ListAudit(ctx, admin, 10)
	if err != nil || len(entries) != 1 || entries[0].Action != "update_profile" {
		t.Fatalf("unexpected audit entries: %+v err=%v", entries, err)
	}
}

func TestOpenAICompatEmbedderHTTP(t *testing.T) {
	var seenAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/v1/embeddings" {
			http.Error(w, "bad path", http.StatusNotFound)
			return
		}
		var req embeddingRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// Return out-of-order indices to verify sorting by index.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"index": 1, "embedding": []float32{0, 1}},
				{"index": 0, "embedding": []float32{1, 0}},
			},
		})
	}))
	defer srv.Close()

	client := NewOpenAICompatEmbedder(srv.URL+"/v1", "test-embed-secret", "text-embedding-v3", 2*time.Second)
	vecs, err := client.Embed(context.Background(), []string{"first", "second"})
	if err != nil {
		t.Fatalf("Embed failed: %v", err)
	}
	if seenAuth != "Bearer test-embed-secret" {
		t.Fatalf("unexpected auth header: %q", seenAuth)
	}
	if len(vecs) != 2 || vecs[0][0] != 1 || vecs[1][1] != 1 {
		t.Fatalf("unexpected ordered vectors: %+v", vecs)
	}

	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	}))
	defer errSrv.Close()

	errClient := NewOpenAICompatEmbedder(errSrv.URL, "secret-must-not-leak", "text-embedding-v3", 2*time.Second)
	_, err = errClient.Embed(context.Background(), []string{"x"})
	if err == nil {
		t.Fatalf("expected error on 429")
	}
	if strings.Contains(err.Error(), "secret-must-not-leak") {
		t.Fatalf("error leaked API key: %v", err)
	}
}

func TestStrongerFTSMatchRanksFirst(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	access := PublicChatAccess("a")
	for _, text := range []string{"matcha matcha matcha", "matcha green drink", "one two three", "four five six", "foo bar baz", "apple pear plum", "cat dog bird"} {
		if _, err := s.Save(ctx, access, SaveRequest{Scope: ChatScope("a"), Content: text}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.Search(ctx, access, SearchRequest{Query: "matcha"})
	if err != nil || len(res.Hits) != 2 || res.Hits[0].Memory.Content != "matcha matcha matcha" {
		t.Fatalf("ranking: %+v %v", res.Hits, err)
	}
}
