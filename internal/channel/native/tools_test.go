package native

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
)

func TestStickerTools(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.RequestURI(), "/v1/accounts/a/") {
		case "sticker-packs?membership=added", "sticker-packs/p/stickers", "custom-stickers":
			io.WriteString(w, `{"items":[{"id":"s","original":{"path":"secret"}}]}`)
		case "sticker-preparations/j":
			io.WriteString(w, `{"id":"j","state":"succeeded","result":{"id":"prepared"}}`)
		case "sends":
			data, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(data), `"preparationId":"prepared"`) {
				t.Error(string(data))
			}
			io.WriteString(w, `{"id":"m","state":"succeeded"}`)
		default:
			t.Error(r.URL)
		}
	}))
	defer srv.Close()
	a := New(Options{Config: config.NativeChannelConfig{AccountID: "a", BaseURL: srv.URL}})
	for _, r := range []mcp.NativeRequest{{Tool: "wechat_list_stickers"}, {Tool: "wechat_list_stickers", Pack: "p"}, {Tool: "wechat_list_sticker_packs"}, {Tool: "wechat_prepare_sticker", Job: "j"}} {
		out, err := a.NativeAction(t.Context(), r)
		raw, _ := json.Marshal(out)
		if err != nil || strings.Contains(string(raw), "secret") {
			t.Fatal(out, err)
		}
	}
	if _, err := a.SendSticker(t.Context(), mcp.SendStickerRequest{ChatID: "chat", SourceKind: "prepared", PreparedID: "prepared"}); err != nil {
		t.Fatal(err)
	}
}
