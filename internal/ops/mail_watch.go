package ops

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/channel/native"
	"wechat-agent-daemon/internal/config"
)

// The gateway's event stream can stay open even when WeChat has logged out.
func nativeHealth(s channel.HealthStatus, account native.AccountStatus, err error) (online, authRequired bool) {
	if s.AuthRequired || account.Connection == "auth_required" {
		return false, true
	}
	if err != nil {
		return false, false
	}
	switch account.Connection {
	case "reconnecting", "connecting":
		return false, false
	case "online", "connected", "renewed", "":
		return s.Connected && account.Authenticated, !account.Authenticated
	default:
		return false, false
	}
}

type outage struct {
	account              string
	since, last, retryAt time.Time
	notified             bool
}

func (o *outage) check(now time.Time, c config.MailConfig, account string, online, auth bool, send func(mailNotice) error) error {
	if !c.Enabled || o.account != account {
		*o = outage{account: account}
	}
	if !c.Enabled {
		return nil
	}
	if online {
		notify := o.notified && c.Recovery
		since := o.since
		*o = outage{}
		if notify {
			return send(mailNotice{Title: "微信已恢复在线", Account: account, Time: "恢复时间 · " + mailTime(now), Detail: "微信已重新连接。离线开始时间为 " + mailTime(since) + "。"})
		}
		return nil
	}
	if o.since.IsZero() {
		o.since = now
	}
	if now.Before(o.retryAt) {
		return nil
	}
	if !o.last.IsZero() {
		if c.RepeatMinutes == 0 || now.Sub(o.last) < time.Duration(c.RepeatMinutes)*time.Minute {
			return nil
		}
	} else if !auth && now.Sub(o.since) < time.Duration(c.OfflineMinutes)*time.Minute {
		return nil
	}
	n := mailNotice{Title: "微信账号离线", Account: account, Time: "首次检测 · " + mailTime(o.since), Detail: "Native 微信连接中断，请在控制台检查账号及 Agent WeChat 服务状态。"}
	if auth {
		n.Detail = "微信账号需要重新认证，请在控制台检查登录状态并重新扫码。"
	}
	err := send(n)
	if errors.Is(err, errRejected) {
		o.retryAt = now.Add(5 * time.Minute)
	} else {
		// A lost acknowledgement is not a reason to replay a send.
		o.last = now
		o.notified = o.notified || err == nil
	}
	return err
}

func WatchNativeMail(ctx context.Context, logger *slog.Logger, get func() *config.Config, registry *channel.Registry) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	var state outage
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cfg := get()
			binding := cfg.Channels.Native
			if !cfg.Mail.Enabled || !binding.Enabled {
				state = outage{}
				continue
			}
			ch, _ := registry.Get("native")
			a, ok := ch.(*native.Adapter)
			if !ok || a.Status().AccountID != binding.AccountID {
				continue
			}
			probe, cancel := context.WithTimeout(ctx, 5*time.Second)
			account, err := a.Account(probe)
			cancel()
			status := a.Status()
			if ctx.Err() != nil || cfg != get() || status.Detail == "stopped" {
				continue
			}
			online, auth := nativeHealth(status, account, err)
			err = state.check(time.Now(), cfg.Mail, binding.AccountID, online, auth, func(n mailNotice) error {
				return sendMail(ctx, cfg.Mail, n)
			})
			if err != nil && ctx.Err() == nil {
				logger.Warn("native mail notification failed", "error", err)
			}
		}
	}
}
