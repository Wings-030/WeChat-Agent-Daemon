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
type Monitor struct {
	Sampled                                    int64
	Stale                                      bool
	Buckets                                    []QuotaBucket
	Models                                     []string
	ModelOptions                               []ModelOption
	Calls, Failures, Tokens, ElapsedMS, Active int64
}
type Monitored interface{ Monitor() Monitor }
