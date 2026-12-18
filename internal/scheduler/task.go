package scheduler

import (
	"errors"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

type Target struct{ Channel, Account, Chat, Owner, Profile string }
type Task struct {
	Target
	ID, Prompt, Cron, Status, Source string
	Next                             int64
	Paused                           bool
}

func Next(now time.Time, at, expr string) (int64, error) {
	invalid := errors.New("use a future RFC3339 timestamp or five-field cron")
	if (at == "") == (expr == "") {
		return 0, invalid
	}
	var t time.Time
	if at != "" {
		var err error
		t, err = time.Parse(time.RFC3339, at)
		if err != nil {
			return 0, invalid
		}
	} else {
		if len(strings.Fields(expr)) != 5 || len(expr) > 150 {
			return 0, invalid
		}
		plan, err := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow).Parse(expr)
		if err != nil {
			return 0, invalid
		}
		t = plan.Next(now)
	}
	if t.UnixMilli() <= now.UnixMilli() {
		return 0, invalid
	}
	return t.UnixMilli(), nil
}
