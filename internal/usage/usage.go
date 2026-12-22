// Package usage defines runtime-independent accounting. Nil counts are unknown.
package usage

import "context"

type Counts struct {
	Input  *int64 `json:"inputTokens"`
	Output *int64 `json:"outputTokens"`
	Read   *int64 `json:"cachedReadTokens"`
	Write  *int64 `json:"cachedWriteTokens"`
	Total  *int64 `json:"totalTokens"`
}

// KnownInput returns a denominator only for disjoint, fully reported counters.
func (c Counts) KnownInput() *int64 {
	if c.Input == nil || c.Read == nil || c.Write == nil {
		return nil
	}
	n := *c.Input + *c.Read + *c.Write
	if c.Total != nil && c.Output != nil && *c.Total != n+*c.Output {
		return nil
	}
	return &n
}

type Target struct {
	Channel, Account, Chat, ChatType, Task string
}
type Step struct {
	Index int64
	Model string
	Counts
}
type Cursor struct {
	Offset, LastStep int64
	Generation       string
}
type Turn struct {
	ID, Trace, Engine, Model, Purpose, Session, Mode, Status string
	Target
	Started, Finished, Elapsed, Tools int64
	Reused                            bool
	Counts
	Reported, StepTotal *int64
	Source, Quality     string
	Steps               []Step
	Cursor              *Cursor `json:"-"`
}

type Sink interface{ Record(Turn) }
type Writer interface {
	SaveUsage(context.Context, []Turn) error
}
