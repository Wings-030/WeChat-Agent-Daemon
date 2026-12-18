package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"wechat-agent-daemon/internal/config"
)

var (
	unreadable          = regexp.MustCompile("(?is)```.*?```|https?://[^\\s)）。，！？]+|www\\.[^\\s)）。，！？]+|<[^>]*>|\\[[^\\]\\n]*\\]")
	linkLabel           = regexp.MustCompile(`!?\[([^\]]+)\]\([^)]+\)`)
	ErrVoiceUnavailable = errors.New("voice synthesis unavailable")
)

// SpeechText strips markup and emoji before counting Unicode code points.
func SpeechText(text string, limit int) string {
	text = linkLabel.ReplaceAllString(text, "$1")
	text = unreadable.ReplaceAllString(text, " ")
	text = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsLetter(r) || unicode.IsNumber(r) || strings.ContainsRune("，。？！、：；,.!?;:'-…", r):
			return r
		}
		return -1
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(text) > limit || strings.IndexFunc(text, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) < 0 {
		return ""
	}
	return text
}

// Synthesize returns a bounded MP3 without exposing provider responses or credentials.
func Synthesize(ctx context.Context, c config.TTSConfig, text string) ([]byte, error) {
	if !c.Enabled || text == "" || c.Timeout <= 0 || c.ReferenceID == "" || c.APIKey == "" || utf8.RuneCountInString(text) > c.MaxChars {
		return nil, ErrVoiceUnavailable
	}
	body, err := json.Marshal(map[string]string{"text": text, "format": "mp3", "reference_id": c.ReferenceID})
	if err != nil {
		return nil, ErrVoiceUnavailable
	}
	base := strings.TrimSuffix(strings.TrimRight(c.BaseURL, "/"), "/v1")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/tts", bytes.NewReader(body))
	if err != nil {
		return nil, ErrVoiceUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("model", c.Model)
	client := http.Client{Timeout: c.Timeout.Std(), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return nil, ErrVoiceUnavailable
	}
	defer res.Body.Close()
	const maxAudio = 4 << 20
	if res.StatusCode != http.StatusOK || res.ContentLength > maxAudio {
		return nil, ErrVoiceUnavailable
	}
	audio, err := io.ReadAll(io.LimitReader(res.Body, maxAudio+1))
	if err != nil || len(audio) < 4 || len(audio) > maxAudio || !(bytes.HasPrefix(audio, []byte("ID3")) || audio[0] == 0xff && audio[1]&0xe0 == 0xe0) {
		return nil, ErrVoiceUnavailable
	}
	return audio, nil
}
