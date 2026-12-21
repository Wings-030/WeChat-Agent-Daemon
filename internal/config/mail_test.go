package config

import (
	"slices"
	"testing"
)

func TestMailValidation(t *testing.T) {
	c := Default()
	if c.Mail.Enabled || c.Mail.OfflineMinutes != 3 || c.Mail.RepeatMinutes != 0 || !c.Mail.Recovery {
		t.Fatal("unexpected defaults")
	}
	m := &c.Mail
	m.Enabled = true
	m.Provider = "resend"
	m.Resend = ResendConfig{From: "wx@example.org", APIKey: "resend-secret"}
	m.Recipients = []string{"me@example.net"}
	m.SMTP.Password = "smtp-secret"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(c.Secrets(), m.SMTP.Password) || !slices.Contains(c.Secrets(), m.Resend.APIKey) {
		t.Fatal("missing mail log filters")
	}
	for _, change := range []func(*MailConfig){
		func(m *MailConfig) { m.ConsoleURL = "javascript:alert(1)" },
		func(m *MailConfig) { m.ConsoleURL = "https://user:password@example.net" },
		func(m *MailConfig) { m.Recipients = []string{"me@example.net\r\nBcc: stranger@example.net"} },
		func(m *MailConfig) { m.Recipients = nil },
		func(m *MailConfig) { m.RepeatMinutes = -1 },
		func(m *MailConfig) { m.Provider = "smtp" },
		func(m *MailConfig) { m.Resend.APIKey = "" },
	} {
		invalid := *m
		change(&invalid)
		if invalid.validate() == nil {
			t.Fatal("invalid mail settings accepted")
		}
	}
	m.Provider = "smtp"
	m.SMTP = SMTPConfig{Host: "smtp.example.org", Port: 587, Username: "wx", Password: "test", From: "wx@example.org", Encryption: "starttls"}
	if err := m.ValidateDelivery(); err != nil {
		t.Fatal(err)
	}
	m.SMTP.Encryption = "none"
	if m.ValidateDelivery() == nil {
		t.Fatal("accepted unencrypted SMTP")
	}
}
