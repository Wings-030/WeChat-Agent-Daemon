package runtime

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

// QuotaHold describes temporary backoff after an upstream rejection.
type QuotaHold struct {
	Group, Model, Reason string
	Until                int64
}

type Monitor struct {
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
