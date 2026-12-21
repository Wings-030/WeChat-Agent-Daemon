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
type Monitor struct {
	Usage                                      []UsageBucket
	Sampled                                    int64
	Stale                                      bool
	Buckets                                    []QuotaBucket
	Models                                     []string
	ModelOptions                               []ModelOption
	Calls, Failures, Tokens, ElapsedMS, Active int64
}
type Monitored interface{ Monitor() Monitor }
