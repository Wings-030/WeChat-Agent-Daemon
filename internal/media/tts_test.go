package media

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
	"wechat-agent-daemon/internal/config"
)

func TestSpeechText(t *testing.T) {
	for input, want := range map[string]string{"**你好**[微笑]🐉": "你好", "你好啊": "", "[你好](https://example.com)": "你好", "https://example.com [笑]": "", "<b>好</b>": "好", "🐉！": ""} {
		if got := SpeechText(input, 2); got != want {
			t.Errorf("%q: %q", input, got)
		}
	}
}
func TestFishRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if r.Method != "POST" || r.URL.Path != "/v1/tts" || r.Header.Get("Authorization") != "Bearer mock" || r.Header.Get("model") != "s3-pro" || json.NewDecoder(r.Body).Decode(&body) != nil || body["reference_id"] != "voice" || body["format"] != "mp3" {
			t.Error("invalid Fish request")
		}
		switch body["text"] {
		case "正常":
			w.Write([]byte("ID3mock"))
		case "错误":
			http.Error(w, "secret", 500)
		default:
			w.Write([]byte("invalid"))
		}
	}))
	defer srv.Close()
	c := config.TTSConfig{Enabled: true, BaseURL: srv.URL + "/v1", APIKey: "mock", Model: "s3-pro", ReferenceID: "voice", MaxChars: 100, Timeout: config.Duration(time.Second)}
	for _, input := range []string{"正常", "错误", "无效"} {
		data, err := Synthesize(t.Context(), c, input)
		if input == "正常" {
			if err != nil || string(data) != "ID3mock" {
				t.Fatal(err)
			}
		} else if err != ErrVoiceUnavailable || data != nil {
			t.Fatal(err)
		}
	}
}
