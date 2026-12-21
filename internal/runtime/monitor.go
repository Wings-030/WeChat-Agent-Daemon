package runtime

import "context"

type QuotaBucket struct {
	Group, Window string
	Remaining     float64
	Reset         string
}
type ModelOption struct {
	ID   string
	Name string
}

// UsageBucket contains aggregate counters only, never prompt text or chat IDs.
type UsageBucket struct {
	Purpose, Model                                       string
	Calls, Failures, Reused, ElapsedMS                   int64
	Reported, Input, Output, Total, CacheReports, Cached int64
}

// QuotaGate is optional. Each runtime owns its account and model grouping.
// Callers pass the model selected for this operation.
type QuotaGate interface {
	QuotaBlocked(model string) bool
}

// QuotaControl exposes administrator actions for a runtime with quota tracking.
type QuotaControl interface {
	RefreshQuota(context.Context) error
	ReleaseQuota(group, model string) error
}

// Until is the expected reset, CheckAt the scheduled verification (Unix ms).
type QuotaHold struct {
	Windows              []string
	CheckAt              int64
	Group, Model, Reason string
	Until                int64
}

type Monitor struct {
	QuotaDisabled                              bool
	Released                                   []string
	DefaultBlocked                             bool
	Holds                                      []QuotaHold
	Usage                                      []UsageBucket
	Sampled                                    int64
	Stale                                      bool
	Buckets                                    []QuotaBucket
	Models                                     []string
	ModelOptions                               []ModelOption
	Calls, Failures, Tokens, ElapsedMS, Active int64
}
type Monitored interface{ Monitor() Monitor }
