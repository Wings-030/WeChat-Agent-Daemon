package runtime

type QuotaBucket struct {
	Group, Window string
	Remaining     float64
	Reset         string
}
type Monitor struct {
	Sampled                                    int64
	Stale                                      bool
	Buckets                                    []QuotaBucket
	Models                                     []string
	Calls, Failures, Tokens, ElapsedMS, Active int64
}
type Monitored interface{ Monitor() Monitor }
