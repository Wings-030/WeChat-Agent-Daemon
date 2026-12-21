package ops

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"mime"
	"net"
	"net/http"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"wechat-agent-daemon/internal/config"
)

// Keep all provider responses, credentials and recipient addresses out of logs and API errors.
var (
	errRejected  = errors.New("发信失败，请检查服务连接、凭据、发件域名和收件地址")
	errUncertain = errors.New("未收到发信确认，请检查收件箱和服务商记录，系统不会自动重试本次发送")
)

type mailNotice struct {
	Title, Account, Detail, Time, Console string
}

var mailTemplate = template.Must(template.New("notice").Parse(`<!doctype html>
<html lang="zh-CN"><meta name="viewport" content="width=device-width,initial-scale=1">
<body style="background:#f5f5f5;padding:16px;font:16px/1.65 sans-serif;color:#191919">
<div style="max-width:520px;margin:auto;background:white;border-radius:12px;padding:24px;overflow-wrap:anywhere">
<div style="color:#686868">wxagd &nbsp; / &nbsp; Native 微信</div>
<h2 style="margin:12px 0">{{.Title}}</h2>
{{if .Account}}<div>微信账号 · {{.Account}}</div>{{end}}
<div>{{.Time}}</div><p>{{.Detail}}</p>
{{if .Console}}<a style="display:inline-block;padding:10px 18px;border-radius:6px;background:#242424;color:white;text-decoration:none" href="{{.Console}}">打开管理控制台 →</a>{{end}}
</div></body></html>`))

func TestMail(ctx context.Context, c config.MailConfig) error {
	return sendMail(ctx, c, mailNotice{Title: "邮件通知测试", Detail: "这是一封测试邮件。收到此邮件说明当前发信方式可用。", Time: mailTime(time.Now())})
}

func mailTime(t time.Time) string { return t.Format("2006-01-02 15:04:05 -07:00") }

func sendMail(ctx context.Context, c config.MailConfig, n mailNotice) error {
	if err := c.ValidateDelivery(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	n.Console = c.ConsoleURL
	var html bytes.Buffer
	if err := mailTemplate.Execute(&html, n); err != nil {
		return errRejected
	}
	subject := "wxagd · " + n.Title
	if c.Provider == "resend" {
		return sendResend(ctx, c, subject, html.String(), http.DefaultTransport)
	}
	return sendSMTP(ctx, c, subject, html.Bytes(), &tls.Config{ServerName: c.SMTP.Host, MinVersion: tls.VersionTLS12})
}

func sendResend(ctx context.Context, c config.MailConfig, subject, html string, transport http.RoundTripper) error {
	data, err := json.Marshal(map[string]any{"from": c.Resend.From, "to": c.Recipients, "subject": subject, "html": html})
	if err != nil {
		return errRejected
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.resend.com/emails", bytes.NewReader(data))
	if err != nil {
		return errRejected
	}
	req.Header.Set("Authorization", "Bearer "+c.Resend.APIKey)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return errRejected
		}
		return errUncertain
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		return nil
	}
	if resp.StatusCode/100 == 4 && resp.StatusCode != 408 {
		return errRejected
	}
	return errUncertain
}

func sendSMTP(ctx context.Context, c config.MailConfig, subject string, html []byte, secure *tls.Config) error {
	s := c.SMTP
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(s.Host, strconv.Itoa(s.Port)))
	if err != nil {
		return errRejected
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if until, ok := ctx.Deadline(); ok {
		conn.SetDeadline(until)
	}
	var wire net.Conn = conn
	if s.Encryption == "tls" {
		wire = tls.Client(conn, secure)
	}
	client, err := smtp.NewClient(wire, s.Host)
	if err != nil {
		return errRejected
	}
	if s.Encryption == "starttls" {
		if err := client.StartTLS(secure); err != nil {
			return errRejected
		}
	}
	if client.Auth(smtp.PlainAuth("", s.Username, s.Password, s.Host)) != nil || client.Mail(s.From) != nil {
		return errRejected
	}
	for _, addr := range c.Recipients {
		if client.Rcpt(addr) != nil {
			return errRejected
		}
	}
	w, err := client.Data()
	if err != nil {
		return errRejected
	}
	headers := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/html; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n", s.From, strings.Join(c.Recipients, ",\r\n "), mime.BEncoding.Encode("UTF-8", subject), time.Now().Format(time.RFC1123Z))
	if _, err := w.Write([]byte(headers)); err != nil {
		return errRejected
	}
	encoded := base64.StdEncoding.EncodeToString(html)
	for len(encoded) > 0 {
		size := min(76, len(encoded))
		if _, err := w.Write([]byte(encoded[:size] + "\r\n")); err != nil {
			return errRejected
		}
		encoded = encoded[size:]
	}
	if err := w.Close(); err != nil {
		var reply *textproto.Error
		if errors.As(err, &reply) {
			return errRejected
		}
		return errUncertain
	}
	// DATA has been accepted. A failed QUIT cannot undo delivery.
	_ = client.Quit()
	return nil
}
