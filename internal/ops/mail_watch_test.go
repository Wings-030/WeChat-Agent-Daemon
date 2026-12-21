package ops

import (
	"errors"
	"testing"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/channel/native"
	"wechat-agent-daemon/internal/config"
)

func TestNativeHealth(t *testing.T) {
	for _, tc := range []struct {
		stream, auth, logged bool
		state                string
		err                  error
		online, immediate    bool
	}{
		{true, false, true, "connected", nil, true, false},
		{true, false, false, "auth_required", nil, false, true},
		{true, false, false, "reconnecting", nil, false, false},
		{true, false, true, "offline", nil, false, false},
		{false, false, true, "online", nil, false, false},
		{true, false, false, "", errors.New("timeout"), false, false},
		{false, true, false, "", errors.New("timeout"), false, true},
	} {
		online, auth := nativeHealth(channel.HealthStatus{Connected: tc.stream, AuthRequired: tc.auth}, native.AccountStatus{Authenticated: tc.logged, Connection: tc.state}, tc.err)
		if online != tc.online || auth != tc.immediate {
			t.Errorf("%+v: got %v %v", tc, online, auth)
		}
	}
}

func TestNativeMailTransitions(t *testing.T) {
	var o outage
	c := config.Default().Mail
	c.Enabled = true
	start := time.Now()
	account := "one"
	check := func(minute int, online, auth bool, want string) {
		t.Helper()
		got := ""
		err := o.check(start.Add(time.Duration(minute)*time.Minute), c, account, online, auth, func(n mailNotice) error {
			if n.Account != account || n.Time == "" {
				t.Fatal(n)
			}
			got += n.Title
			return nil
		})
		if err != nil || got != want {
			t.Fatalf("at %d: %q %v, want %q", minute, got, err, want)
		}
	}
	check(0, false, false, "")
	check(2, true, false, "")
	check(3, false, false, "")
	check(5, false, false, "")
	check(6, false, false, "微信账号离线")
	check(80, false, false, "")
	check(81, true, false, "微信已恢复在线")
	check(82, true, false, "")
	check(83, false, true, "微信账号离线")
	c.RepeatMinutes = 10
	check(92, false, true, "")
	check(93, false, true, "微信账号离线")
	account = "two"
	check(94, true, false, "")
	check(95, false, true, "微信账号离线")
	c.Recovery = false
	check(96, true, false, "")
	c.Enabled = false
	check(97, false, true, "")
}

func TestNativeMailFailure(t *testing.T) {
	for _, failure := range []error{errRejected, errUncertain} {
		var o outage
		c := config.Default().Mail
		c.Enabled = true
		attempts := 0
		for _, m := range []int64{0, 1, 5} {
			_ = o.check(time.Unix(m*60, 0), c, "wx", false, true, func(mailNotice) error { attempts++; return failure })
		}
		if failure == errRejected && attempts != 2 || failure == errUncertain && attempts != 1 {
			t.Fatal(failure, attempts)
		}
	}
}
