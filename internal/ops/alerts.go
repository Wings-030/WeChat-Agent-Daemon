package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/runtime"
)

func Alerts(states []channel.HealthStatus, m runtime.Monitor, native, oc bool) []string {
	var out []string
	for _, item := range []struct {
		name    string
		enabled bool
	}{{"native", native}, {"weixinoc", oc}} {
		if !item.enabled {
			continue
		}
		online := false
		for _, s := range states {
			if s.Channel == item.name && s.Connected {
				online = true
			}
		}
		if !online {
			out = append(out, item.name+" 渠道离线")
		}
	}
	if m.Stale {
		out = append(out, "agy 额度查询不可用")
	} else {
		for _, b := range m.Buckets {
			if b.Remaining <= 0.15 {
				out = append(out, "agy 额度剩余不超过 15%")
				break
			}
		}
	}
	return out
}

// Only fixed status labels are sent. Never log a webhook URL or its response.
func Notify(ctx context.Context, endpoint, text string) error {
	if endpoint == "" {
		return nil
	}
	failed := errors.New("alert delivery failed")
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return failed
	}
	data, err := json.Marshal(map[string]string{"text": "wxagd · " + text})
	if err != nil {
		return failed
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return failed
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return failed
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return failed
	}
	return nil
}

func Watch(ctx context.Context, logger *slog.Logger, endpoint string, sample func() []string) {
	timer := time.NewTicker(time.Minute)
	defer timer.Stop()
	last := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		now := strings.Join(sample(), " · ")
		if now == last {
			continue
		}
		last = now
		message := now
		if message == "" {
			message = "运行状态已恢复"
			logger.Info(message)
		} else {
			logger.Warn("health alert", "status", message)
		}
		if err := Notify(ctx, endpoint, message); err != nil {
			logger.Warn("alert delivery failed")
		}
	}
}
