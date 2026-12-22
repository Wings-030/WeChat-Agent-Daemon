package webui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/prompt"
)

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg := s.cfgMgr.Get()
		masked, flags := maskConfigSecrets(cfg)
		yamlBytes, err := yaml.Marshal(masked)
		if err != nil {
			writeDynamicError(w, http.StatusInternalServerError, "读取配置序列化失败", err.Error())
			return
		}
		var generic map[string]any
		if err := yaml.Unmarshal(yamlBytes, &generic); err != nil {
			writeDynamicError(w, http.StatusInternalServerError, "读取配置解析失败", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"config":          generic,
			"secrets":         flags,
			"builtinCommands": config.BuiltinCommands(),
			"promptDefaults":  prompt.Defaults(),
			"promptFormats":   prompt.ContextFormats(),
			"promptTools":     prompt.ToolDefaults(),
		})

	case http.MethodPut:
		var body struct {
			Config map[string]any `json:"config"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil || body.Config == nil {
			writeJSONError(w, http.StatusBadRequest, "无效的配置 JSON 请求")
			return
		}
		yamlBytes, err := yaml.Marshal(body.Config)
		if err != nil {
			writeDynamicError(w, http.StatusBadRequest, "配置序列化失败", fmt.Sprintf("配置序列化失败: %v", err))
			return
		}

		next := config.Default()
		dec := yaml.NewDecoder(bytes.NewReader(yamlBytes))
		dec.KnownFields(true)
		if err := dec.Decode(next); err != nil && !errors.Is(err, io.EOF) {
			writeDynamicError(w, http.StatusBadRequest, "配置字段解析失败", fmt.Sprintf("配置字段解析失败: %v", err))
			return
		}

		s.configMu.Lock()
		defer s.configMu.Unlock()
		current := s.cfgMgr.Get()
		// The account and its owner are updated together only by QR login.
		next.Admins.MemoryOwner = current.Admins.MemoryOwner
		next.Admins.WeixinOCIDs = current.Admins.WeixinOCIDs
		next.Channels.WeixinOC = current.Channels.WeixinOC
		next.Runtime.Agy.BinaryPath = current.Runtime.Agy.BinaryPath
		next.Daemon.MediaSandboxDir = current.Daemon.MediaSandboxDir
		next.Daemon.DataDir = current.Daemon.DataDir
		next.Daemon.DBPath = current.Daemon.DBPath
		next.Daemon.MemoryDBPath = current.Daemon.MemoryDBPath
		// The native account and its credential are managed outside the form,
		// but the send confirmation timeout is an ordinary form field.
		native := current.Channels.Native
		if rawChannels, ok := body.Config["channels"].(map[string]any); ok {
			if rawNative, ok := rawChannels["native"].(map[string]any); ok {
				if _, ok := rawNative["send_confirm_timeout"]; ok {
					native.SendConfirmTimeout = next.Channels.Native.SendConfirmTimeout
				}
			}
		}
		next.Channels.Native = native
		if _, ok := body.Config["mail"]; !ok {
			next.Mail = current.Mail
		}
		// Never forward an existing credential to a newly selected SMTP host.
		if current.Mail.SMTP.Password != "" && next.Mail.SMTP.Password == "" && next.Mail.SMTP.Host != current.Mail.SMTP.Host {
			writeJSONError(w, 400, "更换 SMTP 服务器时请重新输入授权码")
			return
		}
		if err := restoreBlankSecrets(next, current); err != nil {
			writeDynamicError(w, http.StatusBadRequest, "恢复配置凭证失败", err.Error())
			return
		}
		if _, err := s.cfgMgr.SaveAndReload(next); err != nil {
			writeDynamicError(w, http.StatusBadRequest, "配置校验或保存失败", fmt.Sprintf("配置校验或保存失败: %v", err))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"saved": true})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func maskConfigSecrets(src *config.Config) (*config.Config, map[string]bool) {
	cp := cloneConfig(src)
	flags := map[string]bool{
		"smtp_password":      cp.Mail.SMTP.Password != "",
		"resend_api_key":     cp.Mail.Resend.APIKey != "",
		"native_token":       strings.TrimSpace(cp.Channels.Native.Token) != "",
		"weixinoc_bot_token": strings.TrimSpace(cp.Channels.WeixinOC.BotToken) != "",
		"embedding_api_key":  strings.TrimSpace(cp.Peripherals.Embedding.APIKey) != "",
		"tts_api_key":        strings.TrimSpace(cp.Peripherals.TTS.APIKey) != "",
		"webui_password":     cp.WebUI.AdminPasswordHash != "",
	}
	cp.Channels.Native.Token = ""
	cp.Mail.SMTP.Password = ""
	cp.Mail.Resend.APIKey = ""
	cp.Channels.WeixinOC.BotToken = ""
	cp.Peripherals.Embedding.APIKey = ""
	cp.Peripherals.TTS.APIKey = ""
	cp.WebUI.AdminToken = ""
	cp.WebUI.AdminPasswordHash = ""
	return cp, flags
}

// Compare effective origins even when a provider is temporarily disabled.
func sameProvider(a, b string) bool {
	if a == b {
		return true
	}
	origin := func(raw string) string {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return ""
		}
		port := u.Port()
		if port == "" {
			port = "443"
			if u.Scheme == "http" {
				port = "80"
			}
		}
		return u.Scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port)
	}
	first := origin(a)
	return first != "" && first == origin(b)
}

func restoreBlankSecrets(dst, cur *config.Config) error {
	if dst == nil || cur == nil {
		return errors.New("缺少配置")
	}
	if strings.TrimSpace(dst.Channels.Native.Token) == "" {
		dst.Channels.Native.Token = cur.Channels.Native.Token
	}
	if dst.Mail.SMTP.Password == "" {
		dst.Mail.SMTP.Password = cur.Mail.SMTP.Password
	}
	if dst.Mail.Resend.APIKey == "" {
		dst.Mail.Resend.APIKey = cur.Mail.Resend.APIKey
	}
	if strings.TrimSpace(dst.Channels.WeixinOC.BotToken) == "" {
		dst.Channels.WeixinOC.BotToken = cur.Channels.WeixinOC.BotToken
	}
	if strings.TrimSpace(dst.Peripherals.Embedding.APIKey) == "" {
		if cur.Peripherals.Embedding.APIKey != "" && !sameProvider(cur.Peripherals.Embedding.BaseURL, dst.Peripherals.Embedding.BaseURL) {
			return errors.New("Embedding 服务地址已更改，请重新输入 API Key")
		}
		dst.Peripherals.Embedding.APIKey = cur.Peripherals.Embedding.APIKey
	}
	if strings.TrimSpace(dst.Peripherals.TTS.APIKey) == "" {
		if cur.Peripherals.TTS.APIKey != "" && !sameProvider(cur.Peripherals.TTS.BaseURL, dst.Peripherals.TTS.BaseURL) {
			return errors.New("TTS 服务地址已更改，请重新输入 API Key")
		}
		dst.Peripherals.TTS.APIKey = cur.Peripherals.TTS.APIKey
	}
	dst.WebUI.AdminToken = cur.WebUI.AdminToken
	dst.WebUI.AdminUsername = cur.WebUI.AdminUsername
	dst.WebUI.AdminPasswordHash = cur.WebUI.AdminPasswordHash
	return nil
}

func cloneConfig(src *config.Config) *config.Config {
	raw, _ := yaml.Marshal(src)
	cp, err := config.Parse(raw)
	if err != nil {
		c := *src
		return &c
	}
	return cp
}
