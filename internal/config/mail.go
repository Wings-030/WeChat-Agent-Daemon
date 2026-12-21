package config

import (
	"errors"
	"net/mail"
	"net/url"
	"strings"
)

type MailConfig struct {
	Enabled        bool         `yaml:"enabled"`
	Provider       string       `yaml:"provider"`
	Recipients     []string     `yaml:"recipients"`
	ConsoleURL     string       `yaml:"console_url"`
	OfflineMinutes int          `yaml:"offline_minutes"`
	RepeatMinutes  int          `yaml:"repeat_minutes"`
	Recovery       bool         `yaml:"recovery"`
	SMTP           SMTPConfig   `yaml:"smtp"`
	Resend         ResendConfig `yaml:"resend"`
}

type SMTPConfig struct {
	Host       string `yaml:"host"`
	Port       int    `yaml:"port"`
	Encryption string `yaml:"encryption"`
	Username   string `yaml:"username"`
	Password   string `yaml:"password" json:"-"`
	From       string `yaml:"from"`
}

type ResendConfig struct {
	APIKey string `yaml:"api_key" json:"-"`
	From   string `yaml:"from"`
}

func validMailbox(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s && !strings.ContainsAny(s, "\r\n<>")
}

// ValidateDelivery also checks saved settings when testing with alerts disabled.
func (m MailConfig) ValidateDelivery() error {
	if len(m.Recipients) == 0 || len(m.Recipients) > 50 {
		return errors.New("请填写 1 到 50 个收件邮箱")
	}
	for _, addr := range m.Recipients {
		if !validMailbox(addr) {
			return errors.New("收件邮箱格式错误，请只填写邮箱地址")
		}
	}
	if m.ConsoleURL != "" {
		u, err := url.Parse(m.ConsoleURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("控制台地址须为不含凭据、查询参数或片段的 HTTP(S) 地址")
		}
	}
	switch m.Provider {
	case "smtp":
		s := m.SMTP
		if s.Host == "" || strings.ContainsAny(s.Host, " /@\t\r\n") || s.Port < 1 || s.Port > 65535 || (s.Encryption != "tls" && s.Encryption != "starttls") {
			return errors.New("请检查 SMTP 服务器、端口及加密方式")
		}
		if !validMailbox(s.From) || strings.TrimSpace(s.Username) == "" || s.Password == "" {
			return errors.New("请填写 SMTP 发件邮箱、用户名和授权码")
		}
	case "resend":
		if !validMailbox(m.Resend.From) || strings.TrimSpace(m.Resend.APIKey) == "" || strings.ContainsAny(m.Resend.APIKey, "\r\n") {
			return errors.New("请填写 Resend 发件邮箱和 API Key")
		}
	default:
		return errors.New("请选择 SMTP 或 Resend API")
	}
	return nil
}

func (m MailConfig) validate() error {
	if m.OfflineMinutes < 1 || m.OfflineMinutes > 1440 || m.RepeatMinutes < 0 || m.RepeatMinutes > 10080 {
		return errors.New("掉线等待时间为 1–1440 分钟，重复提醒间隔为 0–10080 分钟")
	}
	if m.Enabled {
		return m.ValidateDelivery()
	}
	return nil
}
